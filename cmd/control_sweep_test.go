package cmd

// The control-character sweep (#1118). Each case runs a command through the
// function that takes its dependencies, with hostileText in the values the
// command reads from the API, git or .gh-pmu.json, and with color off. The
// tool then adds no control sequences of its own, so any control character but
// newline and tab in captured output came from a value.
//
// A command added to the root command needs a case here, or an entry in
// sweepExemptions: TestControlCharacterSweep_ListsEveryCommand fails without
// one.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	"github.com/spf13/cobra"
)

// sweepRun runs a command with cmd's writers.
type sweepRun func(t *testing.T, cmd *cobra.Command) error

// sweepCase is one run of one command.
type sweepCase struct {
	command string // the command path below "gh pmu", as the command tree spells it
	variant string
	fails   bool     // the run returns an error
	want    []string // markers that must be printed, so that a case cannot pass by printing nothing
	needsJQ bool     // the run starts the jq program
	// checksError also checks the returned error's own text, for an error
	// whose values the command strips before the root command does.
	checksError bool
	run         sweepRun
}

// skipWithoutJQ skips a case that needs jq on a machine that has none.
func skipWithoutJQ(t *testing.T, needsJQ bool) {
	t.Helper()
	if !needsJQ {
		return
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("Skipping: jq not on PATH")
	}
}

// sweepExemptions names the commands the sweep does not run, each with the
// reason: a command is exempt only when it prints no API, git or .gh-pmu.json
// value.
var sweepExemptions = map[string]string{}

// hostile marks a value so that a case can see it was printed.
func hostile(marker string) string { return marker + "-" + hostileText }

// captureSweep runs one case and returns what reached the command's writers and
// the process's os.Stdout and os.Stderr.
func captureSweep(t *testing.T, run sweepRun) (map[string]string, error) {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(3) // termenv.Ascii
	defer lipgloss.SetColorProfile(profile)

	dir := t.TempDir()
	create := func(name string) *os.File {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("failed to create capture file: %v", err)
		}
		return f
	}
	stdout, stderr := create("stdout"), create("stderr")

	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	runErr := func() error {
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = stdout, stderr
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
		return run(t, cmd)
	}()

	streams := map[string]string{"the command's writer": out.String(), "the command's error writer": errOut.String()}
	for name, f := range map[string]*os.File{"os.Stdout": stdout, "os.Stderr": stderr} {
		if err := f.Close(); err != nil {
			t.Fatalf("failed to close capture file: %v", err)
		}
		data, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatalf("failed to read capture file: %v", err)
		}
		streams[name] = string(data)
	}
	return streams, runErr
}

func TestControlCharacterSweep(t *testing.T) {
	for _, c := range sweepCases() {
		t.Run(c.command+"/"+c.variant, func(t *testing.T) {
			// Without a marker a case passes when the command prints nothing.
			if !slices.ContainsFunc(c.want, func(marker string) bool { return strings.HasSuffix(marker, "-") }) {
				t.Errorf("the case must name a hostile value it prints; want: %q", c.want)
			}
			skipWithoutJQ(t, c.needsJQ)
			streams, err := captureSweep(t, c.run)
			if c.fails != (err != nil) {
				t.Fatalf("want error %v, got: %v", c.fails, err)
			}
			if c.checksError {
				streams["the returned error"] = err.Error()
			}
			var all strings.Builder
			for name, text := range streams {
				all.WriteString(text)
				for _, line := range strings.SplitAfter(text, "\n") {
					if controls := controlRunes(line); controls != "" {
						t.Errorf("control characters %q reached %s in line %q", controls, name, line)
						break
					}
				}
			}
			for _, marker := range c.want {
				if !strings.Contains(all.String(), marker) {
					t.Errorf("the case must print %q to check it; output: %q", marker, all.String())
				}
			}
		})
	}
}

func TestControlCharacterSweep_ListsEveryCommand(t *testing.T) {
	swept := make(map[string]bool)
	for _, c := range sweepCases() {
		swept[c.command] = true
	}
	var missing []string
	known := make(map[string]bool)
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
			// A command that only groups others prints nothing but its help.
			if !sub.Runnable() {
				continue
			}
			path := strings.TrimPrefix(sub.CommandPath(), c.Root().CommandPath()+" ")
			known[path] = true
			if !swept[path] && sweepExemptions[path] == "" {
				missing = append(missing, path)
			}
		}
	}
	walk(NewRootCommand())

	if len(missing) > 0 {
		t.Errorf("no sweep case and no exemption for: %s", strings.Join(missing, ", "))
	}
	for path := range swept {
		if !known[path] {
			t.Errorf("the sweep has a case for %q, which is not a command", path)
		}
	}
	for path, reason := range sweepExemptions {
		switch {
		case !known[path]:
			t.Errorf("the sweep exempts %q, which is not a command", path)
		case swept[path]:
			t.Errorf("%q has both a case and an exemption", path)
		case reason == "":
			t.Errorf("the exemption of %q states no reason", path)
		}
	}
}

// controlRunes returns the control characters in s other than newline and tab,
// and U+FFFD for a byte that is not valid UTF-8, which a terminal may read as a
// C1 control.
func controlRunes(s string) string {
	var found strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || (r != '\n' && r != '\t' && unicode.IsControl(r)) {
			found.WriteRune(r)
		}
		i += size
	}
	return found.String()
}

// sweepCases lists every case of the sweep.
func sweepCases() []sweepCase {
	var cases []sweepCase
	for _, group := range [][]sweepCase{
		acceptSweepCases(),
		boardSweepCases(),
		branchSweepCases(),
		closeSweepCases(),
		commentAndEditSweepCases(),
		createSweepCases(),
		fieldSweepCases(),
		filterSweepCases(),
		intakeSweepCases(),
		labelSweepCases(),
		listSweepCases(),
		moveSweepCases(),
		splitSweepCases(),
		statusSweepCases(),
		subSweepCases(),
		historySweepCases(),
		initSweepCases(),
		configSweepCases(),
		triageSweepCases(),
		viewSweepCases(),
	} {
		cases = append(cases, group...)
	}
	return cases
}

// sweepChdirConfig makes the working directory a new one holding cfg, for a
// command that reads or writes .gh-pmu.json there.
func sweepChdirConfig(t *testing.T, cfg *config.Config) string {
	t.Helper()
	dir := t.TempDir()
	writeTestConfig(t, dir, cfg)
	chdirTemp(t, dir)
	return dir
}

// sweepRepoConfig holds hostileText in the project owner and the repository.
// The repository drops its carriage return: one holding whitespace is refused
// before anything is printed (#1132).
func sweepRepoConfig() *config.Config {
	return &config.Config{
		Project:      config.Project{Owner: hostile("projectowner"), Number: 1},
		Repositories: []string{strings.ReplaceAll(hostile("owner")+"/"+hostile("repo"), "\r", "")},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{
				"backlog": hostile("backlog"), "in_progress": hostile("inprogress"),
				"done": hostile("done"), "x": hostile("aliased"),
			}},
		},
	}
}

// sweepHistoryConfig is sweepRepoConfig with a repository history accepts: it
// refuses one that is not a valid GitHub name before printing anything (#1175).
func sweepHistoryConfig() *config.Config {
	cfg := sweepRepoConfig()
	cfg.Repositories = []string{"owner/repo"}
	return cfg
}

// sweepOn attaches cmd's writers to command, which carries the flags the
// command's function reads.
func sweepOn(command, cmd *cobra.Command) *cobra.Command {
	command.SetOut(cmd.OutOrStdout())
	command.SetErr(cmd.ErrOrStderr())
	return command
}

// ----------------------------------------------------------------------------
// Output that keeps its bytes: --json, --jq and view --body-stdout
// ----------------------------------------------------------------------------

// jsonCase is one run of one command that writes JSON.
type jsonCase struct {
	command string
	variant string
	keeps   []string // values the decoded output must hold unchanged
	compact bool     // the output is one line, not indented
	needsJQ bool     // the run starts the jq program
	run     sweepRun
}

// jsonStrings decodes every JSON value in output and returns the strings they
// hold.
func jsonStrings(t *testing.T, output string) []string {
	t.Helper()
	var found []string
	var walk func(v any)
	walk = func(v any) {
		switch value := v.(type) {
		case string:
			found = append(found, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	decoder := json.NewDecoder(strings.NewReader(output))
	for decoder.More() {
		var v any
		if err := decoder.Decode(&v); err != nil {
			t.Fatalf("output is not JSON: %v: %q", err, output)
		}
		walk(v)
	}
	return found
}

func jsonCases() []jsonCase {
	in := hostileInFile
	view := func(opts viewOptions, args ...string) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := hostileViewClient()
			mock.issue.Title = in("title")
			mock.issues = map[int]*api.Issue{42: mock.issue, 43: {Number: 43, Title: in("second")}}
			run := opts
			return runViewWithConfig(cmd, args, &run, baseConfig(), func() (viewProjectClient, error) {
				return sweepViewClient{mockViewClient: mock}, nil
			})
		}
	}
	board := func(t *testing.T, cmd *cobra.Command) error {
		mock := newMockBoardClient()
		mock.boardItems = []api.BoardItem{{Number: 1, Title: in("title"), Status: in("backlog")}}
		cfg := sweepRepoConfig()
		cfg.Repositories = nil
		cfg.Fields["status"].Values["backlog"] = in("backlog")
		return runBoardWithDeps(cmd, &boardOptions{limit: 10, json: true}, cfg, mock)
	}
	branchCurrent := func(t *testing.T, cmd *cobra.Command) error {
		mock := sweepBranchClient()
		mock.openIssues[0].Title = "Branch: " + in("version")
		mock.subIssues[0].Title = in("child")
		return runBranchCurrentWithDeps(cmd, &branchCurrentOptions{jsonSet: true, jsonFlag: "name,issues"}, sweepBranchConfig(), mock)
	}

	return []jsonCase{
		{command: "board", variant: "json", keeps: []string{in("title")}, run: board},
		{command: "branch current", variant: "json", keeps: []string{in("version"), in("child")}, compact: true, run: branchCurrent},
		{command: "config verify", variant: "json", keeps: []string{in("priorityfield")},
			run: sweepVerify(configVerifyOptions{json: true}, hostileInFile, nil, nil)},
		{command: "filter", variant: "json", keeps: []string{in("title"), in("state"), in("label"), in("assignee")},
			run: sweepFilter(filterOptions{json: true}, in)},
		{command: "history", variant: "json", keeps: []string{in("comment"), in("commenter")},
			run: sweepHistory(historyOptions{json: true}, "src/file.txt", nil)},
		{command: "intake", variant: "json", keeps: []string{in("title"), in("state")},
			run: sweepIntake(intakeOptions{list: true, json: true}, "", in, nil)},
		{command: "intake", variant: "nothing untracked as json",
			run: sweepIntake(intakeOptions{list: true, json: true}, "", in, func(m *mockIntakeClient) {
				m.repositoryIssues = nil
			})},
		{command: "list", variant: "json", keeps: []string{in("title"), in("assignee"), in("status")},
			run: sweepList(listOptions{jsonFields: "title,assignees,fieldValues"}, in, nil)},
		{command: "list", variant: "jq", keeps: []string{in("title")}, needsJQ: true,
			run: sweepList(listOptions{jsonFields: "title", jq: ".items[].title"}, in, nil)},
		{command: "split", variant: "json", keeps: []string{in("parent"), in("child")},
			run: sweepSplit(splitOptions{from: "body", json: true}, in, nil)},
		{command: "split", variant: "dry run as json", keeps: []string{in("parent"), in("task")},
			run: sweepSplit(splitOptions{from: "body", dryRun: true, json: true}, in, nil)},
		{command: "sub list", variant: "json", keeps: []string{hostileInFile("sub")},
			run: sweepSubList(subListOptions{relation: "all", json: true}, "15")},
		{command: "triage", variant: "json", keeps: []string{in("title")},
			run: sweepTriage(triageOptions{query: "repo:other/other", json: true, dryRun: true}, nil, in, func(m *mockTriageClient) {
				m.issues[0].State = "OPEN"
			})},
		{command: "triage", variant: "list json", keeps: []string{in("applied")},
			run: sweepTriage(triageOptions{list: true, json: true}, nil, in, nil)},
		{command: "triage", variant: "no configs as json",
			run: func(t *testing.T, cmd *cobra.Command) error {
				return runTriageWithDeps(sweepOn(newTriageCommand(), cmd), nil, &triageOptions{list: true, json: true}, sweepRepoConfig(), &mockTriageClient{})
			}},
		{command: "view", variant: "json", keeps: []string{in("title")},
			run: view(viewOptions{jsonFields: "title,author,comments"}, "42")},
		{command: "view", variant: "several as json", keeps: []string{in("title"), in("second")},
			run: view(viewOptions{jsonFields: "title"}, "42", "43")},
		{command: "view", variant: "jq", keeps: []string{in("title")}, needsJQ: true,
			run: view(viewOptions{jsonFields: "title", jq: ".title"}, "42")},
	}
}

func TestControlCharacterSweep_JSONKeepsValues(t *testing.T) {
	covered := make(map[string]bool)
	for _, c := range jsonCases() {
		covered[c.command] = true
		t.Run(c.command+"/"+c.variant, func(t *testing.T) {
			skipWithoutJQ(t, c.needsJQ)
			streams, err := captureSweep(t, c.run)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			// --jq output that goes to no terminal is the bytes jq wrote, in
			// jq's own layout. Otherwise the values are remote text, so DEL and
			// the C1 controls in them must reach the output as escapes.
			if !c.needsJQ {
				for name, text := range streams {
					for _, line := range strings.SplitAfter(text, "\n") {
						if controls := controlRunes(line); controls != "" {
							t.Errorf("control characters %q reached %s in line %q", controls, name, line)
							break
						}
					}
				}
				assertJSONLayout(t, streams["the command's writer"]+streams["os.Stdout"], c.compact)
			}
			values := jsonStrings(t, streams["the command's writer"])
			values = append(values, jsonStrings(t, streams["os.Stdout"])...)
			for _, want := range c.keeps {
				found := false
				for _, value := range values {
					found = found || strings.Contains(value, want)
				}
				if !found {
					t.Errorf("JSON output must keep %q unchanged; strings: %q", want, values)
				}
			}
		})
	}

	// Every command with --json has a case above.
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
			path := strings.TrimPrefix(sub.CommandPath(), c.Root().CommandPath()+" ")
			if sub.Flags().Lookup("json") != nil && !covered[path] {
				t.Errorf("%q has --json and no JSON case", path)
			}
		}
	}
	walk(NewRootCommand())
}

// assertJSONLayout checks that output is one JSON value, indented by two spaces
// or on one line, and ends in one newline.
func assertJSONLayout(t *testing.T, output string, compact bool) {
	t.Helper()
	var want bytes.Buffer
	if err := json.Compact(&want, []byte(output)); err != nil {
		t.Errorf("output is not one JSON value: %v: %q", err, output)
		return
	}
	if !compact {
		oneLine := want.String()
		want.Reset()
		if err := json.Indent(&want, []byte(oneLine), "", "  "); err != nil {
			t.Fatalf("failed to indent the output: %v", err)
		}
	}
	want.WriteByte('\n')
	if output != want.String() {
		t.Errorf("JSON layout differs:\n%q\nwant:\n%q", output, want.String())
	}
}

// writeJSON changes only DEL and the C1 controls: the rest of its output is
// what an encoding/json Encoder writes, in the same key order.
func TestWriteJSON_WritesWhatAnEncoderWrites(t *testing.T) {
	value := struct {
		Zulu  string            `json:"zulu"`
		Alpha map[string]string `json:"alpha"`
	}{Zulu: "<a href='x'>&</a> \u00e9 \u2028", Alpha: map[string]string{"b": "2", "a": "1"}}

	for _, indent := range []string{"", "  "} {
		var got, want bytes.Buffer
		encoder := json.NewEncoder(&want)
		encoder.SetIndent("", indent)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("failed to encode: %v", err)
		}
		if err := writeJSON(&got, value, indent); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.String() != want.String() {
			t.Errorf("indent %q: got %q, want %q", indent, got.String(), want.String())
		}
	}
}

func TestWriteJSON_EscapesDELAndC1InKeysAndValues(t *testing.T) {
	var got bytes.Buffer
	if err := writeJSON(&got, map[string]string{"k\x7f": "~\x7f\u0080\u009f\u00a0"}, ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The tilde and U+00A0 are the characters either side of the range.
	want := `{"k\u007f":"~\u007f\u0080\u009f` + "\u00a0" + `"}` + "\n"
	if got.String() != want {
		t.Errorf("got %q, want %q", got.String(), want)
	}
}

// refusingWriter fails every write.
type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errors.New("refused") }

func TestWriteJSON_ReportsFailures(t *testing.T) {
	var got bytes.Buffer
	if err := writeJSON(&got, func() {}, ""); err == nil || got.Len() != 0 {
		t.Errorf("a value JSON cannot hold must fail and write nothing: error %v, output %q", err, got.String())
	}
	if err := writeJSON(refusingWriter{}, "value", ""); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("a failed write must be reported, got: %v", err)
	}
}

func TestRunIntake_NothingUntrackedReportsFailedJSONWrite(t *testing.T) {
	mock := sweepIntakeClient(hostile)
	mock.repositoryIssues = nil
	command := newIntakeCommand()
	command.SetOut(refusingWriter{})

	err := runIntakeWithDeps(command, &intakeOptions{list: true, json: true}, sweepRepoConfig(), mock)

	if err == nil || !strings.Contains(err.Error(), "failed to write JSON") {
		t.Errorf("a failed write must be reported, got: %v", err)
	}
}

// jsonWriter is the function every command writes its --json output through.
const jsonWriter = "view.go: writeJSON"

// jsonEncoderExemptions names the other functions that may encode JSON, each
// with the reason: none of them writes to stdout.
var jsonEncoderExemptions = map[string]string{
	"init.go: FieldMapping.MarshalJSON": "encodes an entry of .gh-pmu.json",
	"init.go: writeConfig":              "writes .gh-pmu.json",
	"init.go: writeConfigWithMetadata":  "writes .gh-pmu.json",
}

// jsonEncoderUses returns the functions in the sources of dir that use an
// encoding/json encoder, each as "file: function".
func jsonEncoderUses(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no Go sources in %q: %v", dir, err)
	}
	var uses []string
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatalf("failed to parse %s: %v", path, err)
		}
		imported := ""
		for _, spec := range file.Imports {
			if value, err := strconv.Unquote(spec.Path.Value); err == nil && value == "encoding/json" {
				imported = "json"
				if spec.Name != nil {
					imported = spec.Name.Name
				}
			}
		}
		if imported == "" {
			continue
		}
		if imported == "." {
			t.Errorf("%s dot-imports encoding/json, which hides its encoder calls from this test", path)
		}
		for _, decl := range file.Decls {
			name := "package level"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
				if fn.Recv != nil {
					receiver := fn.Recv.List[0].Type
					if star, ok := receiver.(*ast.StarExpr); ok {
						receiver = star.X
					}
					if ident, ok := receiver.(*ast.Ident); ok {
						name = ident.Name + "." + name
					}
				}
			}
			use := filepath.Base(path) + ": " + name
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := selector.X.(*ast.Ident)
				if !ok || pkg.Name != imported {
					return true
				}
				switch selector.Sel.Name {
				case "Marshal", "MarshalIndent", "NewEncoder":
					if !slices.Contains(uses, use) {
						uses = append(uses, use)
					}
				}
				return true
			})
		}
	}
	return uses
}

// A command that encoded its own --json output would write DEL and the C1
// controls raw, so only writeJSON may encode JSON for stdout.
func TestControlCharacterSweep_OneJSONWriter(t *testing.T) {
	uses := jsonEncoderUses(t, ".")
	for _, use := range uses {
		if use != jsonWriter && jsonEncoderExemptions[use] == "" {
			t.Errorf("%s encodes JSON itself: write --json output with writeJSON, or add an exemption saying why it does not reach stdout", use)
		}
	}
	if !slices.Contains(uses, jsonWriter) {
		t.Errorf("%s encodes no JSON", jsonWriter)
	}
	for use, reason := range jsonEncoderExemptions {
		if !slices.Contains(uses, use) {
			t.Errorf("%q is exempt and encodes no JSON", use)
		}
		if reason == "" {
			t.Errorf("the exemption of %q states no reason", use)
		}
	}
}

func TestControlCharacterSweep_FindsJSONEncoders(t *testing.T) {
	dir := t.TempDir()
	source := `package cmd

import enc "encoding/json"

type report struct{}

func (r *report) write() { _ = enc.NewEncoder(os.Stdout).Encode(r) }

func printLine() { b, _ := enc.Marshal(1); fmt.Println(string(b)) }

var indented = enc.MarshalIndent

func decode() { _ = enc.Unmarshal(nil, nil) }
`
	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte(source), 0o600); err != nil {
		t.Fatalf("failed to write the source: %v", err)
	}
	want := []string{"new.go: report.write", "new.go: printLine", "new.go: package level"}
	if got := jsonEncoderUses(t, dir); !slices.Equal(got, want) {
		t.Errorf("encoder uses: got %q, want %q", got, want)
	}
}

func TestControlCharacterSweep_ViewBodyStdoutKeepsBody(t *testing.T) {
	mock := hostileViewClient()
	streams, err := captureSweep(t, func(t *testing.T, cmd *cobra.Command) error {
		return runViewWithConfig(cmd, []string{"42"}, &viewOptions{bodyStdout: true}, baseConfig(), func() (viewProjectClient, error) {
			return sweepViewClient{mockViewClient: mock}, nil
		})
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := streams["the command's writer"]; got != mock.issue.Body {
		t.Errorf("--body-stdout must write the body as is, got %q, want %q", got, mock.issue.Body)
	}
}

// ----------------------------------------------------------------------------
// Columns
// ----------------------------------------------------------------------------

// commitHash matches the short hash history prints, which differs between two
// commits whose messages differ.
var commitHash = regexp.MustCompile(`\b[0-9a-f]{7}\b`)

// A table that pads or truncates a value must measure what it prints. Each
// table is run with hostile text and again with the same text already stripped,
// and the two outputs must be identical.
func TestControlCharacterSweep_ColumnsLineUp(t *testing.T) {
	// short is padded in every column; long is truncated.
	short := "a\x1bb\u009bc\x7fd"
	long := strings.Repeat(short, 20)

	tables := []struct {
		name    string
		columns []string // the markers the table pads or truncates
		run     func(value func(marker string) string) sweepRun
	}{
		{name: "board", columns: []string{"title", "backlog"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				mock := newMockBoardClient()
				mock.boardItems = []api.BoardItem{{Number: 1, Title: value("title"), Status: value("backlog")}}
				cfg := sweepRepoConfig()
				cfg.Repositories = nil
				cfg.Fields["status"].Values["backlog"] = value("backlog")
				return runBoardWithDeps(cmd, &boardOptions{limit: 10}, cfg, mock)
			}
		}},
		{name: "branch list", columns: []string{"version", "codename"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				mock := setupMockForBranch()
				mock.openIssues = []api.Issue{{ID: "T1", Number: 9, Title: "Branch: " + value("version")}}
				mock.closedIssues = []api.Issue{{ID: "T2", Number: 8, Title: "Branch: v1 (" + value("codename") + ")"}}
				return runBranchListWithDeps(cmd, &branchListOptions{}, sweepBranchConfig(), mock)
			}
		}},
		{name: "critical config alert", columns: []string{"owner"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				// config verify passes a writer that strips, so the box must
				// be measured from the stripped line.
				writeCriticalAlert(controlStripper{cmd.OutOrStdout()}, "HEAD", ".gh-pmu.json", []criticalFieldChange{
					{Field: "project.owner", OldValue: value("owner"), NewValue: value("owner")},
				})
				return nil
			}
		}},
		{name: "missing default options alert", columns: []string{"priorityfield"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				// The field name, from .gh-pmu.json, is in two rows.
				writeMissingDefaultOptionsAlert(controlStripper{cmd.OutOrStdout()}, []defaultOptionAdvisory{
					{Field: value("priorityfield"), Missing: []string{"P3"}, Repairable: true, Remedy: remedyConfigVerifyFix},
					{Field: value("priorityfield"), Missing: []string{"P3"}, Remedy: remedyOrgSettings},
				})
				return nil
			}
		}},
		{name: "filter", columns: []string{"title"}, run: func(value func(string) string) sweepRun {
			return sweepFilter(filterOptions{}, value)
		}},
		{name: "history", columns: []string{"author", "subject"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				t.Setenv("GIT_AUTHOR_DATE", "2026-01-02T03:04:05Z")
				t.Setenv("GIT_COMMITTER_DATE", "2026-01-02T03:04:05Z")
				sweepHistoryRepo(t, value)
				// A directory gets the table; one file gets the detailed view.
				return runHistoryWithDeps(cmd, []string{"src"}, &historyOptions{limit: 10}, sweepHistoryConfig(), func() (commitCommentFetcher, error) {
					return &fakeCommentClient{respond: func(string) ([]commitCommentAPI, error) { return nil, nil }}, nil
				})
			}
		}},
		{name: "intake", columns: []string{"title", "owner", "repo", "state"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				// The repository column is the configured one.
				cfg := sweepRepoConfig()
				cfg.Repositories = []string{value("owner") + "/" + value("repo")}
				mock := sweepIntakeClient(value)
				mock.repositoryIssues = append(mock.repositoryIssues, api.Issue{ID: "I2", Number: 2, Title: "a-longer-plain-title", State: "OPEN"})
				return runIntakeWithDeps(sweepOn(newIntakeCommand(), cmd), &intakeOptions{list: true}, cfg, mock)
			}
		}},
		{name: "label list", columns: []string{"name", "color"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				mock := newMockLabelClient()
				mock.allLabels = []api.RepoLabel{{Name: value("name"), Color: value("color")}, {Name: "a-longer-plain-name", Color: "00ff00"}}
				return runLabelListWithDeps(cmd, &labelListOptions{repo: "owner/repo"}, mock)
			}
		}},
		{name: "list", columns: []string{"title", "status", "priority"}, run: func(value func(string) string) sweepRun {
			return sweepList(listOptions{}, value, nil)
		}},
		{name: "status update", columns: []string{"option"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				cfg := baseConfig()
				cfg.Fields = map[string]config.Field{"status": {Field: "Status"}}
				dir := sweepChdirConfig(t, cfg)
				mock := &mockStatusClient{fields: []api.ProjectField{{ID: "F1", Name: "Status", DataType: "SINGLE_SELECT",
					Options: []api.FieldOption{{ID: "O1", Name: value("option"), Color: "GRAY"}}}}}
				return runStatusUpdateWithDeps(cmd, cfg, dir, mock)
			}
		}},
		{name: "triage", columns: []string{"title", "state", "label"}, run: func(value func(string) string) sweepRun {
			return sweepTriage(triageOptions{query: "state:all", dryRun: true}, nil, value, nil)
		}},
		{name: "triage list", columns: []string{"name", "query"}, run: func(value func(string) string) sweepRun {
			return func(t *testing.T, cmd *cobra.Command) error {
				cfg := sweepRepoConfig()
				// One config: the table lists a map, in no fixed order.
				cfg.Triage = map[string]config.Triage{value("name"): {Query: value("query")}}
				return runTriageWithDeps(sweepOn(newTriageCommand(), cmd), nil, &triageOptions{list: true}, cfg, &mockTriageClient{})
			}
		}},
	}

	for _, table := range tables {
		for length, text := range map[string]string{"padded": short, "truncated": long} {
			t.Run(table.name+"/"+length, func(t *testing.T) {
				output := func(cell string) string {
					value := func(marker string) string {
						if slices.Contains(table.columns, marker) {
							return cell
						}
						return marker
					}
					streams, err := captureSweep(t, table.run(value))
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					return commitHash.ReplaceAllString(streams["the command's writer"]+streams["os.Stdout"], "HASH")
				}
				got := output(strings.ToValidUTF8(text, "\uFFFD"))
				want := output(stripControlChars(text))
				if !strings.Contains(want, "abcd") {
					t.Fatalf("the table must print the values, got: %q", want)
				}
				if got != want {
					t.Errorf("columns differ from those of stripped text:\n%q\nwant:\n%q", got, want)
				}
			})
		}
	}
}

// ----------------------------------------------------------------------------
// accept
// ----------------------------------------------------------------------------

func acceptSweepCases() []sweepCase {
	return []sweepCase{{
		command: "accept", variant: "git user name",
		want: []string{"user-"},
		run: func(t *testing.T, cmd *cobra.Command) error {
			dir := sweepChdirConfig(t, baseConfig())
			gitConfig := filepath.Join(dir, "gitconfig")
			if out, err := exec.Command("git", "config", "--file", gitConfig, "user.name", hostile("user")).CombinedOutput(); err != nil {
				t.Fatalf("git config failed: %v: %s", err, out)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			return runAccept(cmd, &acceptOptions{yes: true, dir: dir})
		},
	}}
}

// ----------------------------------------------------------------------------
// board
// ----------------------------------------------------------------------------

func boardSweepCases() []sweepCase {
	board := func(opts boardOptions) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			cfg := sweepRepoConfig()
			cfg.Repositories = nil
			mock := newMockBoardClient()
			mock.boardItems = []api.BoardItem{
				{Number: 1, Title: hostile("title"), Status: hostile("backlog"), Priority: hostile("priority"), FieldValuesTruncated: true},
			}
			return runBoardWithDeps(cmd, &opts, cfg, mock)
		}
	}
	return []sweepCase{
		{command: "board", variant: "box", want: []string{"title-"}, run: board(boardOptions{limit: 10})},
		{command: "board", variant: "simple", want: []string{"title-"}, run: board(boardOptions{limit: 10, noBorder: true})},
	}
}

// ----------------------------------------------------------------------------
// branch
// ----------------------------------------------------------------------------

func sweepBranchConfig() *config.Config {
	cfg := sweepRepoConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cfg.Fields["status"].Values["parking_lot"] = "Parking Lot"
	return cfg
}

// sweepBranchClient has one active and one closed tracker, and an issue with a
// sub-issue in the active branch.
func sweepBranchClient() *mockBranchClient {
	mock := setupMockForBranch()
	mock.project.Title = hostile("project")
	mock.openIssues = []api.Issue{{ID: "TRACKER_1", Number: 9, Title: "Branch: release/" + hostile("version")}}
	mock.closedIssues = []api.Issue{
		{ID: "TRACKER_2", Number: 8, Title: "Branch: v1 (" + hostile("codename") + ")"},
		{ID: "TRACKER_3", Number: 7, Title: "Branch: " + hostile("reopened")},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_5", Number: 5, Title: hostile("issue"), State: "OPEN"}
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_5", Number: 5, Title: hostile("child"), State: "OPEN"}}
	mock.projectItemID = "ITEM_5"
	mock.projectItemFieldValue = "release/" + hostile("version")
	return mock
}

// sweepTagFailure is a branch client whose git refuses to tag.
type sweepTagFailure struct{ *mockBranchClient }

func (sweepTagFailure) GitTag(tag, message string) error { return errors.New(hostile("tag")) }

func branchSweepCases() []sweepCase {
	branch := func(setup func(*mockBranchClient), run func(*cobra.Command, *config.Config, *mockBranchClient) error) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepBranchClient()
			if setup != nil {
				setup(mock)
			}
			return run(cmd, sweepBranchConfig(), mock)
		}
	}
	start := func(opts branchStartOptions) func(*cobra.Command, *config.Config, *mockBranchClient) error {
		return func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
			return runBranchStartWithDeps(cmd, &opts, cfg, mock)
		}
	}
	add := func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
		return runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 5}, cfg, mock)
	}
	remove := func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
		return runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 5}, cfg, mock)
	}
	closeBranch := func(opts branchCloseOptions) func(*cobra.Command, *config.Config, *mockBranchClient) error {
		return func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
			opts.branchName = "release/" + hostile("version")
			return runBranchCloseWithDeps(cmd, &opts, cfg, mock)
		}
	}
	noActive := func(m *mockBranchClient) { m.openIssues = nil }
	// A step that fails after the git branch exists names the branch in the
	// recovery advice.
	startFailed := func(variant string, fail func(*mockBranchClient)) sweepCase {
		return sweepCase{
			command: "branch start", variant: variant, fails: true,
			want: []string{"Partial state", "next-"},
			run: branch(func(m *mockBranchClient) {
				noActive(m)
				fail(m)
			}, start(branchStartOptions{branchName: hostile("next")})),
		}
	}
	twoActive := func(m *mockBranchClient) {
		m.openIssues = append(m.openIssues, api.Issue{ID: "TRACKER_4", Number: 10, Title: "Branch: " + hostile("second")})
	}

	return []sweepCase{
		{
			command: "branch start", variant: "already active", fails: true, checksError: true,
			want: []string{"version-"},
			run:  branch(nil, start(branchStartOptions{branchName: "next"})),
		},
		{
			command: "branch current", variant: "several active", fails: true, checksError: true,
			want: []string{"version-", "second-"},
			run: branch(twoActive, func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
				return runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, cfg, mock)
			}),
		},
		{
			command: "branch close", variant: "no such branch", fails: true, checksError: true,
			want: []string{"missing-"},
			run: branch(nil, func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
				return runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: hostile("missing"), yes: true}, cfg, mock)
			}),
		},
		{
			command: "branch close", variant: "failed tag", fails: true, checksError: true,
			want: []string{"tag-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				return runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/" + hostile("version"), yes: true, tag: true},
					sweepBranchConfig(), sweepTagFailure{sweepBranchClient()})
			},
		},
		{
			command: "branch close", variant: "failed label only", fails: true, checksError: true,
			want: []string{"closed branch release/version-"},
			run: branch(func(m *mockBranchClient) {
				m.removeLabelErr = errors.New("refused")
			}, closeBranch(branchCloseOptions{yes: true})),
		},
		{
			command: "branch start", variant: "dry run",
			want: []string{"next-", "project-", "owner-", "inprogress-"},
			run:  branch(noActive, start(branchStartOptions{branchName: hostile("next"), dryRun: true})),
		},
		{
			command: "branch start", variant: "started",
			want: []string{"next-"},
			run:  branch(noActive, start(branchStartOptions{branchName: hostile("next")})),
		},
		startFailed("failed tracker", func(m *mockBranchClient) { m.createIssueErr = errors.New("refused") }),
		startFailed("failed project lookup", func(m *mockBranchClient) { m.getProjectErr = errors.New("refused") }),
		startFailed("failed project add", func(m *mockBranchClient) { m.addToProjectErr = errors.New("refused") }),
		startFailed("failed status", func(m *mockBranchClient) { m.setFieldErr = errors.New("refused") }),
		{
			command: "branch add", variant: "added",
			want: []string{"version-"},
			run:  branch(nil, add),
		},
		{
			command: "branch remove", variant: "removed",
			want: []string{"version-"},
			run:  branch(nil, remove),
		},
		{
			command: "branch remove", variant: "failed unlink and label",
			want: []string{"unlink-", "label-"},
			run: branch(func(m *mockBranchClient) {
				m.removeSubIssueErr = errors.New(hostile("unlink"))
				m.removeLabelErr = errors.New(hostile("label"))
			}, remove),
		},
		{
			command: "branch current", variant: "text",
			want: []string{"version-"},
			run: branch(nil, func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
				return runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, cfg, mock)
			}),
		},
		{
			command: "branch close", variant: "dry run",
			want: []string{"version-", "child-"},
			run:  branch(nil, closeBranch(branchCloseOptions{dryRun: true, tag: true})),
		},
		{
			command: "branch close", variant: "closed",
			want: []string{"version-", "child-"},
			run:  branch(nil, closeBranch(branchCloseOptions{yes: true, tag: true})),
		},
		{
			command: "branch close", variant: "failed writes", fails: true,
			want: []string{"write-", "label-"},
			run: branch(func(m *mockBranchClient) {
				m.setFieldErr = errors.New(hostile("write"))
				m.removeLabelErr = errors.New(hostile("label"))
			}, closeBranch(branchCloseOptions{yes: true})),
		},
		{
			command: "branch close", variant: "failed status read", fails: true,
			want: []string{"read-"},
			run: branch(func(m *mockBranchClient) {
				m.getProjectItemFieldErr = errors.New(hostile("read"))
			}, closeBranch(branchCloseOptions{yes: true})),
		},
		{
			command: "branch close", variant: "failed item lookup", fails: true,
			want: []string{"item-"},
			run: branch(func(m *mockBranchClient) {
				m.getProjectItemErr = errors.New(hostile("item"))
			}, closeBranch(branchCloseOptions{yes: true})),
		},
		{
			command: "branch reopen", variant: "reopened",
			want: []string{"reopened-"},
			run: branch(noActive, func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
				return runBranchReopenWithDeps(cmd, hostile("reopened"), cfg, mock)
			}),
		},
		{
			command: "branch list", variant: "table",
			want: []string{"version-", "codename-"},
			run: branch(nil, func(cmd *cobra.Command, cfg *config.Config, mock *mockBranchClient) error {
				return runBranchListWithDeps(cmd, &branchListOptions{}, cfg, mock)
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// close
// ----------------------------------------------------------------------------

func closeSweepCases() []sweepCase {
	closeIssue := func(setup func(*mockCloseClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			cfg := sweepRepoConfig()
			cfg.Framework = "IDPF"
			cfg.CheckboxGateMarkers = []string{"→ QA: #N"}
			mock := newMockCloseClient()
			mock.issue.Body = "- [ ] " + hostile("gate") + " → QA: #11"
			if setup != nil {
				setup(mock)
			}
			updateStatus := func() error {
				return updateStatusToDoneWithDeps(42, "owner/repo", cfg, mock, os.Stdout)
			}
			return runCloseWithDeps(cmd, mock, "owner", "repo", 42, "completed", "", updateStatus)
		}
	}
	return []sweepCase{
		{
			command: "close", variant: "status updated",
			want: []string{"done-", "gate-"},
			run:  closeIssue(nil),
		},
		{
			command: "close", variant: "failed status update", fails: true,
			want: []string{"write-"},
			run: closeIssue(func(m *mockCloseClient) {
				m.setProjectItemFieldErr = errors.New(hostile("write"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// comment and edit
// ----------------------------------------------------------------------------

func commentAndEditSweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "comment", variant: "added",
			want: []string{"url-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				mock := newMockCommentClient()
				mock.issue.URL = hostile("url")
				return runCommentWithDeps(cmd, &commentOptions{issueNumber: 42, body: "Text"}, mock, "owner", "repo", strings.NewReader(""))
			},
		},
		{
			command: "edit", variant: "updated",
			want: []string{"url-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				mock := setupMockForEdit()
				mock.issue.URL = hostile("url")
				return runEditWithDeps(cmd, &editOptions{issueNumber: 123, title: "New"}, testEditConfig(), mock, "owner", "repo")
			},
		},
	}
}

// ----------------------------------------------------------------------------
// create
// ----------------------------------------------------------------------------

// sweepCreateConfig holds hostileText in the values create takes from
// .gh-pmu.json.
func sweepCreateConfig() *config.Config {
	return &config.Config{
		Project:  config.Project{Owner: hostile("owner"), Number: 1},
		Defaults: config.Defaults{Status: "ready", Priority: "p1", Labels: []string{hostile("label")}},
		Fields: map[string]config.Field{
			"status":   {Field: "Status", Values: map[string]string{"ready": hostile("status")}},
			"priority": {Field: "Priority", Values: map[string]string{"p1": hostile("priority")}},
		},
	}
}

func sweepCreateClient() *mockCreateClient {
	mock := newMockCreateClient()
	mock.project.Title = hostile("project")
	mock.createdIssue.URL = hostile("url")
	mock.issuesByLabel = []api.Issue{{Number: 9, Title: "Branch: " + hostile("branch")}}
	return mock
}

func createSweepCases() []sweepCase {
	create := func(opts createOptions, setup func(*mockCreateClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepCreateClient()
			if setup != nil {
				setup(mock)
			}
			return runCreateWithDeps(sweepOn(newCreateCommand(), cmd), &opts, sweepCreateConfig(), mock, "owner", "repo")
		}
	}
	return []sweepCase{
		{
			command: "create", variant: "dry run",
			want: []string{"owner-", "project-", "title-", "label-", "status-", "priority-", "branch-"},
			run:  create(createOptions{title: hostile("title"), release: "current", dryRun: true}, nil),
		},
		{
			command: "create", variant: "dry run on another project",
			want: []string{"left unset", "owner-"},
			run:  create(createOptions{title: "Test", project: "7", dryRun: true}, nil),
		},
		{
			command: "create", variant: "created on another project",
			want: []string{"left unset", "owner-"},
			run:  create(createOptions{title: "Test", project: "7"}, nil),
		},
		{
			command: "create", variant: "dry run from a file",
			want: []string{"owner-", "label-", "status-", "priority-", "assignee-", "milestone-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				path := filepath.Join(t.TempDir(), "issue.json")
				data, err := json.Marshal(map[string]any{"title": "From file",
					"assignees": []string{hostile("assignee")}, "milestone": hostile("milestone")})
				if err != nil {
					t.Fatalf("failed to marshal the issue file: %v", err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatalf("failed to write the issue file: %v", err)
				}
				return create(createOptions{fromFile: path, dryRun: true}, nil)(t, cmd)
			},
		},
		{
			command: "create", variant: "created",
			want: []string{"title-", "url-"},
			run:  create(createOptions{title: hostile("title")}, nil),
		},
		{
			command: "create", variant: "failed field writes", fails: true,
			want: []string{"write-"},
			run: create(createOptions{title: "Test"}, func(m *mockCreateClient) {
				m.setProjectItemFieldErr = errors.New(hostile("write"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// field
// ----------------------------------------------------------------------------

func sweepFieldClient() *mockFieldClient {
	return &mockFieldClient{
		project: &api.Project{ID: "PVT_1", Number: 1, Title: hostile("project")},
		fields: []api.ProjectField{{ID: "F1", Name: hostile("field"), DataType: hostile("type"),
			Options: []api.FieldOption{{ID: "O1", Name: hostile("option")}}}},
		createdField: &api.ProjectField{ID: "F2", Name: hostile("created"), DataType: hostile("datatype")},
	}
}

func fieldSweepCases() []sweepCase {
	createField := func(opts fieldCreateOptions) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			sweepChdirConfig(t, baseConfig())
			return runFieldCreateWithDeps(cmd, "Estimate", &opts, baseConfig(), sweepFieldClient())
		}
	}
	return []sweepCase{
		{
			command: "field create", variant: "preview", fails: true,
			want: []string{"project-"},
			run:  createField(fieldCreateOptions{fieldType: "text"}),
		},
		{
			command: "field create", variant: "created",
			want: []string{"created-", "datatype-"},
			run:  createField(fieldCreateOptions{fieldType: "text", yes: true}),
		},
		{
			command: "field list", variant: "table",
			want: []string{"field-", "option-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				return runFieldListWithDeps(cmd, baseConfig(), sweepFieldClient())
			},
		},
		{
			command: "field list", variant: "organization issue field",
			want: []string{"orgfield-", "orgtype-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				client := sweepFieldClient()
				client.fields = []api.ProjectField{{ID: "F3", Name: hostile("orgfield"),
					IssueField: &api.IssueFieldInfo{ID: "IF_1", DataType: hostile("orgtype")}}}
				return runFieldListWithDeps(cmd, baseConfig(), client)
			},
		},
	}
}

// ----------------------------------------------------------------------------
// filter
// ----------------------------------------------------------------------------

// sweepFilter runs filter over one piped issue whose text is value.
func sweepFilter(opts filterOptions, value func(marker string) string) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		input, err := json.Marshal([]FilterInput{{
			Number: 1, Title: value("title"), State: value("state"), URL: value("url"),
			Labels: []Label{{Name: value("label")}}, Assignees: []User{{Login: value("assignee")}},
		}})
		if err != nil {
			t.Fatalf("failed to marshal the input: %v", err)
		}
		path := filepath.Join(t.TempDir(), "input.json")
		if err := os.WriteFile(path, input, 0o600); err != nil {
			t.Fatalf("failed to write the input: %v", err)
		}
		stdin, err := os.Open(path)
		if err != nil {
			t.Fatalf("failed to open the input: %v", err)
		}
		defer func() { _ = stdin.Close() }()

		mock := newMockFilterClient()
		mock.projectItems = []api.ProjectItem{{ID: "item-1", Issue: &api.Issue{
			Number: 1, Repository: api.Repository{Owner: "test-owner", Name: "test-repo"}}}}
		return runFilterWithDeps(sweepOn(newFilterCommand(), cmd), &opts, baseConfig(), mock, stdin)
	}
}

func filterSweepCases() []sweepCase {
	return []sweepCase{{
		command: "filter", variant: "table",
		want: []string{"title-", "state-"},
		run:  sweepFilter(filterOptions{}, hostile),
	}}
}

// ----------------------------------------------------------------------------
// intake
// ----------------------------------------------------------------------------

func sweepIntakeClient(value func(marker string) string) *mockIntakeClient {
	mock := newMockIntakeClient()
	mock.repositoryIssues = []api.Issue{{ID: "I1", Number: 1, Title: value("title"), State: value("state"), URL: value("url"),
		Repository: api.Repository{Owner: value("owner"), Name: value("repo")},
		Labels:     []api.Label{{Name: value("label")}}}}
	return mock
}

// sweepIntake runs intake; apply, when not empty, is the --apply value.
func sweepIntake(opts intakeOptions, apply string, value func(marker string) string, setup func(*mockIntakeClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		mock := sweepIntakeClient(value)
		if setup != nil {
			setup(mock)
		}
		command := sweepOn(newIntakeCommand(), cmd)
		if apply != "" {
			if err := command.Flags().Set("apply", apply); err != nil {
				t.Fatalf("failed to set --apply: %v", err)
			}
			opts.apply = apply
		}
		return runIntakeWithDeps(command, &opts, sweepRepoConfig(), mock)
	}
}

func intakeSweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "intake", variant: "list",
			want: []string{"title-", "state-"},
			run:  sweepIntake(intakeOptions{list: true}, "", hostile, nil),
		},
		{
			command: "intake", variant: "dry run",
			want: []string{"title-", "state-"},
			run:  sweepIntake(intakeOptions{dryRun: true}, "", hostile, nil),
		},
		{
			command: "intake", variant: "failed search", fails: true,
			want: []string{"search-"},
			run: sweepIntake(intakeOptions{list: true}, "", hostile, func(m *mockIntakeClient) {
				m.searchRepositoryIssuesErr = errors.New(hostile("search"))
			}),
		},
		{
			command: "intake", variant: "unknown membership",
			want: []string{"more than 20 projects", "owner-"},
			run: sweepIntake(intakeOptions{list: true}, "", hostile, func(m *mockIntakeClient) {
				m.unknownMembership = map[string]bool{"I1": true}
			}),
		},
		{
			command: "intake", variant: "failed field update", fails: true,
			want: []string{"update-"},
			run: sweepIntake(intakeOptions{}, "status:x", hostile, func(m *mockIntakeClient) {
				m.updateFailures = map[string]string{"item-I1": hostile("update")}
			}),
		},
		{
			command: "intake", variant: "failed add", fails: true,
			want: []string{"add-"},
			run: sweepIntake(intakeOptions{}, "status:x", hostile, func(m *mockIntakeClient) {
				m.addFailures = map[string]string{"I1": hostile("add")}
			}),
		},
		{
			command: "intake", variant: "failed batch update", fails: true,
			want: []string{"batch-"},
			run: sweepIntake(intakeOptions{}, "status:x", hostile, func(m *mockIntakeClient) {
				m.batchFailure = hostile("batch")
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// label
// ----------------------------------------------------------------------------

// sweepLabelClient holds every standard label with a hostile color and
// description, so that sync --update finds each one changed.
func sweepLabelClient(t *testing.T) *mockLabelClient {
	t.Helper()
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("failed to load defaults: %v", err)
	}
	mock := newMockLabelClient()
	for _, def := range defs.Labels {
		mock.labels[def.Name] = &api.RepoLabel{Name: def.Name, Color: hostile("color"), Description: hostile("description")}
	}
	mock.labels[hostile("mine")] = &api.RepoLabel{Name: hostile("mine"), Color: hostile("color"), Description: hostile("description")}
	mock.allLabels = []api.RepoLabel{{Name: hostile("name"), Color: hostile("color"), Description: hostile("description")}}
	return mock
}

func labelSweepCases() []sweepCase {
	label := func(run func(*cobra.Command, *mockLabelClient) error, setup func(*mockLabelClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepLabelClient(t)
			if setup != nil {
				setup(mock)
			}
			return run(cmd, mock)
		}
	}
	sync := func(opts labelSyncOptions) func(*cobra.Command, *mockLabelClient) error {
		return func(cmd *cobra.Command, mock *mockLabelClient) error {
			opts.repo = "owner/repo"
			return runLabelSyncWithDeps(cmd, &opts, mock)
		}
	}
	return []sweepCase{
		{
			command: "label sync", variant: "dry run of updates",
			want: []string{"color-"},
			run:  label(sync(labelSyncOptions{dryRun: true, update: true}), nil),
		},
		{
			command: "label sync", variant: "failed checks", fails: true,
			want: []string{"check-"},
			run: label(sync(labelSyncOptions{update: true}), func(m *mockLabelClient) {
				m.getLabelErr = errors.New(hostile("check"))
			}),
		},
		{
			command: "label list", variant: "table",
			want: []string{"name-", "color-", "description-"},
			run: label(func(cmd *cobra.Command, mock *mockLabelClient) error {
				return runLabelListWithDeps(cmd, &labelListOptions{repo: "owner/repo"}, mock)
			}, nil),
		},
		{
			command: "label add", variant: "created",
			want: []string{"Created label", "mine-"},
			run: label(func(cmd *cobra.Command, mock *mockLabelClient) error {
				return runLabelAddWithDeps(cmd, []string{hostile("mine")}, &labelAddOptions{repo: "owner/repo", color: "ff0000"}, mock)
			}, nil),
		},
		{
			command: "label update", variant: "updated",
			want: []string{"Updated label", "mine-"},
			run: label(func(cmd *cobra.Command, mock *mockLabelClient) error {
				return runLabelUpdateWithDeps(sweepOn(newLabelUpdateCommand(), cmd), []string{hostile("mine")}, &labelUpdateOptions{repo: "owner/repo"}, mock)
			}, nil),
		},
		{
			command: "label delete", variant: "deleted",
			want: []string{"Deleted label", "mine-"},
			run: label(func(cmd *cobra.Command, mock *mockLabelClient) error {
				return runLabelDeleteWithDeps(cmd, []string{hostile("mine")}, &labelDeleteOptions{repo: "owner/repo"}, mock)
			}, nil),
		},
	}
}

// ----------------------------------------------------------------------------
// list
// ----------------------------------------------------------------------------

// sweepList runs list over one project item whose text is value.
func sweepList(opts listOptions, value func(marker string) string, setup func(*mockListClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		mock := newMockListClient()
		mock.projectItems = []api.ProjectItem{{
			ID: "item-1",
			Issue: &api.Issue{Number: 1, Title: value("title"), State: "OPEN", URL: value("url"),
				Repository: api.Repository{Owner: value("owner"), Name: value("repo")},
				Assignees:  []api.Actor{{Login: value("assignee")}}},
			FieldValues: []api.FieldValue{{Field: "Status", Value: value("status")}, {Field: "Priority", Value: value("priority")}},
		}}
		if setup != nil {
			setup(mock)
		}
		cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
		return runListWithDeps(sweepOn(newListCommand(), cmd), &opts, cfg, mock)
	}
}

func listSweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "list", variant: "table",
			want: []string{"title-", "status-", "priority-", "assignee-"},
			run:  sweepList(listOptions{}, hostile, nil),
		},
		{
			command: "list", variant: "failed sub-issue counts",
			want: []string{"counts-", "owner-"},
			run: sweepList(listOptions{hasSubIssues: true}, hostile, func(m *mockListClient) {
				m.getSubIssueCountsErr = errors.New(hostile("counts"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// split
// ----------------------------------------------------------------------------

func sweepSplit(opts splitOptions, value func(marker string) string, setup func(*mockSplitClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		mock := newMockSplitClient()
		mock.issue = &api.Issue{ID: "P", Number: 1, Title: value("parent"), Body: "- [ ] " + value("task"), URL: value("url")}
		mock.createdIssues = []*api.Issue{{ID: "C", Number: 2, Title: value("child"), URL: value("childurl")}}
		if setup != nil {
			setup(mock)
		}
		return runSplitWithDeps(sweepOn(newSplitCommand(), cmd), []string{"1"}, &opts, mock, "owner", "repo", 1)
	}
}

func splitSweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "split", variant: "dry run",
			want: []string{"parent-", "task-"},
			run:  sweepSplit(splitOptions{from: "body", dryRun: true}, hostile, nil),
		},
		{
			command: "split", variant: "created",
			want: []string{"child-"},
			run:  sweepSplit(splitOptions{from: "body"}, hostile, nil),
		},
		{
			command: "split", variant: "failed create", fails: true,
			want: []string{"create-"},
			run: sweepSplit(splitOptions{from: "body"}, hostile, func(m *mockSplitClient) {
				m.createIssueErr = errors.New(hostile("create"))
			}),
		},
		{
			command: "split", variant: "failed link", fails: true,
			want: []string{"link-"},
			run: sweepSplit(splitOptions{from: "body"}, hostile, func(m *mockSplitClient) {
				m.addSubIssueErr = errors.New(hostile("link"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// status
// ----------------------------------------------------------------------------

// sweepStatusClient is mockStatusClient with a project title of the sweep's own.
type sweepStatusClient struct{ *mockStatusClient }

func (c sweepStatusClient) GetProject(owner string, number int) (*api.Project, error) {
	return &api.Project{ID: "PVT_1", Title: hostile("project")}, nil
}

// sweepUnchangedStatus runs status --update on a field that already has every
// required value in its default color.
func sweepUnchangedStatus(t *testing.T, cmd *cobra.Command) error {
	var options []api.FieldOption
	for i, def := range canonicalStatusDefs(t) {
		options = append(options, api.FieldOption{ID: fmt.Sprintf("O%d", i), Name: def.Name, Color: def.Color, Description: def.Description})
	}
	cfg := baseConfig()
	cfg.Fields = map[string]config.Field{"status": {Field: hostile("field")}}
	dir := sweepChdirConfig(t, cfg)
	mock := &mockStatusClient{fields: []api.ProjectField{{ID: "F1", Name: hostile("field"), DataType: "SINGLE_SELECT", Options: options}}}
	return runStatusUpdateWithDeps(cmd, cfg, dir, sweepStatusClient{mock})
}

func statusSweepCases() []sweepCase {
	return []sweepCase{{
		command: "status", variant: "already up to date",
		want: []string{"already has the required values", "field-", "project-"},
		run:  sweepUnchangedStatus,
	}, {
		command: "status", variant: "update",
		want: []string{"field-", "option-"},
		run: func(t *testing.T, cmd *cobra.Command) error {
			cfg := baseConfig()
			cfg.Fields = map[string]config.Field{"status": {Field: hostile("field")}}
			dir := sweepChdirConfig(t, cfg)
			mock := &mockStatusClient{fields: []api.ProjectField{{ID: "F1", Name: hostile("field"), DataType: "SINGLE_SELECT",
				Options: []api.FieldOption{{ID: "O1", Name: hostile("option"), Color: "GRAY"}}}}}
			return runStatusUpdateWithDeps(cmd, cfg, dir, mock)
		},
	}}
}

// ----------------------------------------------------------------------------
// sub
// ----------------------------------------------------------------------------

// sweepSubClient answers every sub command. Issue 10 is the parent; any other
// number is a child of it.
type sweepSubClient struct {
	getErr     map[int]error
	addErr     error
	removeErr  error
	projectErr error
	itemErr    error
	batchErr   string // the error of every link in a batch
	sameRepo   bool   // the sub-issues are in the repository of their parent
}

func (c sweepSubClient) issue(owner, repo string, number int) *api.Issue {
	marker := "child"
	if number == 10 {
		marker = "parent"
	}
	return &api.Issue{
		ID: fmt.Sprintf("I%d", number), Number: number, Title: hostile(marker), State: hostile("state"), URL: hostile("url"),
		Repository: api.Repository{Owner: owner, Name: repo},
		Assignees:  []api.Actor{{Login: hostile("assignee")}},
		Labels:     []api.Label{{Name: hostile("inherited")}},
		Milestone:  &api.Milestone{Title: hostile("milestone")},
	}
}

func (c sweepSubClient) GetIssue(owner, repo string, number int) (*api.Issue, error) {
	if err := c.getErr[number]; err != nil {
		return nil, err
	}
	return c.issue(owner, repo, number), nil
}

func (c sweepSubClient) GetParentIssue(owner, repo string, number int) (*api.Issue, error) {
	return c.issue(owner, repo, 10), nil
}

func (c sweepSubClient) GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error) {
	sub := func(n int, state string) api.SubIssue {
		return api.SubIssue{ID: fmt.Sprintf("I%d", n), Number: n, Title: hostile("sub"), State: state, URL: hostile("url"),
			Repository: api.Repository{Owner: hostile("subowner"), Name: hostile("subrepo")}}
	}
	subs := []api.SubIssue{sub(11, "OPEN"), sub(12, "CLOSED")}
	if c.sameRepo {
		for i := range subs {
			subs[i].Repository = api.Repository{Owner: owner, Name: repo}
		}
	}
	return subs, nil
}

func (c sweepSubClient) AddSubIssue(parentID, childID string) error { return c.addErr }

func (c sweepSubClient) RemoveSubIssue(parentID, childID string) error { return c.removeErr }

func (c sweepSubClient) BatchAddSubIssues(parentID string, childIDs []string) ([]api.BatchSubIssueResult, error) {
	results := make([]api.BatchSubIssueResult, len(childIDs))
	for i, id := range childIDs {
		results[i] = api.BatchSubIssueResult{ChildID: id, Success: c.batchErr == "", Error: c.batchErr}
	}
	return results, nil
}

func (c sweepSubClient) ResolveAssignees(logins []string) ([]string, error) { return logins, nil }

func (c sweepSubClient) CreateIssueWithOptions(owner, repo, title, body string, labels, assignees []string, milestone string) (*api.Issue, error) {
	issue := &api.Issue{ID: "I13", Number: 13, Title: title, URL: hostile("url")}
	if milestone != "" {
		issue.Milestone = &api.Milestone{Title: milestone}
	}
	return issue, nil
}

func (c sweepSubClient) GetProject(owner string, number int) (*api.Project, error) {
	if c.projectErr != nil {
		return nil, c.projectErr
	}
	return &api.Project{ID: "PVT_1", Title: hostile("project")}, nil
}

func (c sweepSubClient) AddIssueToProject(projectID, issueID string) (string, error) {
	return "item-13", c.itemErr
}

// sweepSubConfig adds a hostile default label to sweepRepoConfig.
func sweepSubConfig() *config.Config {
	cfg := sweepRepoConfig()
	cfg.Defaults.Labels = []string{hostile("default")}
	return cfg
}

func sweepSubAdd(client sweepSubClient, args ...string) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		return runSubAddWithDeps(cmd, args, &subAddOptions{}, sweepSubConfig(), func() (subAddCommandClient, error) { return client, nil })
	}
}

func sweepSubCreate(opts subCreateOptions, client sweepSubClient) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		run := opts // runSubCreateWithDeps writes to its options
		run.parent = "10"
		return runSubCreateWithDeps(cmd, &run, sweepSubConfig(), func() (subCreateClient, error) { return client, nil })
	}
}

func sweepSubList(opts subListOptions, number string) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		run := opts
		run.state = "all"
		return runSubListWithDeps(cmd, []string{number}, &run, sweepSubConfig(), func() (subListClient, error) { return sweepSubClient{}, nil })
	}
}

func sweepSubRemove(client sweepSubClient, args ...string) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		return runSubRemoveWithDeps(cmd, args, &subRemoveOptions{}, sweepSubConfig(), func() (subRemoveClient, error) { return client, nil })
	}
}

func subSweepCases() []sweepCase {
	inheriting := subCreateOptions{title: hostile("title"), inheritLabels: true, inheritAssign: true, inheritMilestone: true, project: "7"}
	preview := inheriting
	preview.dryRun = true

	return []sweepCase{
		{
			command: "sub add", variant: "linked",
			want: []string{"parent-", "child-"},
			run:  sweepSubAdd(sweepSubClient{}, "10", "15"),
		},
		{
			command: "sub add", variant: "linked across repositories",
			want: []string{"parent-", "child-", "owner-"},
			run:  sweepSubAdd(sweepSubClient{}, "10", "other/repo#15"),
		},
		{
			command: "sub add", variant: "several, one unresolved", fails: true,
			want: []string{"parent-", "child-", "lookup-"},
			run:  sweepSubAdd(sweepSubClient{getErr: map[int]error{16: errors.New(hostile("lookup"))}}, "10", "15", "16"),
		},
		{
			command: "sub add", variant: "several, links refused", fails: true,
			want: []string{"refused-"},
			run:  sweepSubAdd(sweepSubClient{batchErr: hostile("refused")}, "10", "15", "16"),
		},
		{
			command: "sub create", variant: "created",
			want: []string{"title-", "parent-", "default-", "inherited-", "assignee-", "milestone-", "url-"},
			run:  sweepSubCreate(inheriting, sweepSubClient{}),
		},
		{
			command: "sub create", variant: "dry run",
			want: []string{"title-", "parent-", "default-", "inherited-", "assignee-", "milestone-", "project-", "projectowner-"},
			run:  sweepSubCreate(preview, sweepSubClient{}),
		},
		{
			command: "sub create", variant: "failed link", fails: true,
			want: []string{"title-", "url-"},
			run:  sweepSubCreate(inheriting, sweepSubClient{addErr: errors.New(hostile("link"))}),
		},
		{
			command: "sub create", variant: "failed project lookup", fails: true,
			want: []string{"lookup-"},
			run:  sweepSubCreate(inheriting, sweepSubClient{projectErr: errors.New(hostile("lookup"))}),
		},
		{
			command: "sub create", variant: "failed project add", fails: true,
			want: []string{"item-"},
			run:  sweepSubCreate(inheriting, sweepSubClient{itemErr: errors.New(hostile("item"))}),
		},
		{
			command: "sub list", variant: "all relations",
			want: []string{"sub-", "parent-", "child-"},
			run:  sweepSubList(subListOptions{relation: "all"}, "15"),
		},
		{
			command: "sub list", variant: "children",
			want: []string{"sub-", "parent-"},
			run:  sweepSubList(subListOptions{relation: "children"}, "10"),
		},
		{
			command: "sub create", variant: "created in another repository",
			want: []string{"owner-", "repo-"},
			run:  sweepSubCreate(subCreateOptions{title: "Test", repo: "other/repo"}, sweepSubClient{}),
		},
		{
			command: "sub list", variant: "one repository",
			want: []string{"sub-", "parent-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				return runSubListWithDeps(cmd, []string{"10"}, &subListOptions{relation: "children", state: "all"}, sweepSubConfig(),
					func() (subListClient, error) { return sweepSubClient{sameRepo: true}, nil })
			},
		},
		{
			// No command calls this table now, so it is run directly.
			command: "sub list", variant: "table without relations",
			want: []string{"sub-", "parent-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				// Sub-issues of another repository, then of the parent's own.
				for _, client := range []sweepSubClient{{}, {sameRepo: true}} {
					subs, err := client.GetSubIssues("owner", "repo", 10)
					if err != nil {
						return err
					}
					if err := outputSubListTable(cmd.OutOrStdout(), subs, client.issue("owner", "repo", 10)); err != nil {
						return err
					}
				}
				return nil
			},
		},
		{
			command: "sub remove", variant: "removed",
			want: []string{"parent-"},
			run:  sweepSubRemove(sweepSubClient{}, "10", "15"),
		},
		{
			command: "sub remove", variant: "failed", fails: true,
			want: []string{"unlink-"},
			run:  sweepSubRemove(sweepSubClient{removeErr: errors.New(hostile("unlink"))}, "10", "15"),
		},
		{
			command: "sub remove", variant: "several, one unresolved", fails: true,
			want: []string{"parent-", "child-", "lookup-"},
			run:  sweepSubRemove(sweepSubClient{getErr: map[int]error{16: errors.New(hostile("lookup"))}}, "10", "15", "16"),
		},
	}
}

// ----------------------------------------------------------------------------
// history
// ----------------------------------------------------------------------------

// sweepHistoryRepo makes the working directory a git repository whose one
// commit, of src/file.txt, has a hostile author, subject and body.
func sweepHistoryRepo(t *testing.T, value func(marker string) string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o750); err != nil {
		t.Fatalf("failed to make the source directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "file.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatalf("failed to write the source file: %v", err)
	}
	// The user's own git settings must not sign, hook or rewrite the commit.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", value("author"))
	t.Setenv("GIT_AUTHOR_EMAIL", "author@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Committer")
	t.Setenv("GIT_COMMITTER_EMAIL", "committer@example.com")
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"commit", "-q", "-m", "fix: " + value("subject") + " #1", "-m", value("body")},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %s failed: %v: %s", args[0], err, out)
		}
	}
	chdirTemp(t, dir)
}

// sweepHistory runs history over path. err, when not nil, fails every comments
// request.
func sweepHistory(opts historyOptions, path string, err error) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		sweepHistoryRepo(t, hostile)
		comments := &fakeCommentClient{respond: func(request string) ([]commitCommentAPI, error) {
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(request, "&page=1") {
				return nil, nil
			}
			comment := commitCommentAPI{ID: 1, Body: hostile("comment"), CreatedAt: hostile("created")}
			comment.User.Login = hostile("commenter")
			return []commitCommentAPI{comment}, nil
		}}
		cfg := sweepHistoryConfig()
		run := opts
		run.limit = 10
		return runHistoryWithDeps(cmd, []string{path}, &run, cfg, func() (commitCommentFetcher, error) { return comments, nil })
	}
}

// sweepNoComments is a comment client that finds none.
func sweepNoComments() (commitCommentFetcher, error) {
	return &fakeCommentClient{respond: func(string) ([]commitCommentAPI, error) { return nil, nil }}, nil
}

func historySweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "history", variant: "one file",
			want: []string{"author-", "subject-", "body-", "comment-", "commenter-", "created-"},
			run:  sweepHistory(historyOptions{}, "src/file.txt", nil),
		},
		{
			command: "history", variant: "a directory",
			want: []string{"author-", "subject-"},
			run:  sweepHistory(historyOptions{files: true}, "src", nil),
		},
		{
			command: "history", variant: "failed comments", fails: true,
			want: []string{"comments-"},
			run:  sweepHistory(historyOptions{}, "src/file.txt", errors.New(hostile("comments"))),
		},
		{
			// An excluding pathspec is a path that names every other file.
			command: "history", variant: "one excluded path",
			want: []string{"path-", "subject-"},
			run:  sweepHistory(historyOptions{}, ":!"+hostile("path"), nil),
		},
		{
			command: "history", variant: "a directory and an excluded path",
			want: []string{"path-", "subject-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				sweepHistoryRepo(t, hostile)
				return runHistoryWithDeps(cmd, []string{"src", ":!" + hostile("path")}, &historyOptions{limit: 10}, sweepHistoryConfig(), sweepNoComments)
			},
		},
		{
			// With core.quotepath off, git prints a C1 control as it is.
			command: "history", variant: "a file name holding a control character",
			want: []string{"c1name-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				sweepHistoryRepo(t, hostile)
				if err := os.WriteFile(filepath.Join("src", "c1name-\u009b2J.txt"), []byte("two\n"), 0o600); err != nil {
					t.Fatalf("failed to write the source file: %v", err)
				}
				for _, args := range [][]string{
					{"config", "core.quotepath", "false"},
					{"add", "."},
					{"commit", "-q", "-m", "add: a file"},
				} {
					if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
						t.Fatalf("git %s failed: %v: %s", args[0], err, out)
					}
				}
				return runHistoryWithDeps(cmd, []string{"src"}, &historyOptions{limit: 10, files: true}, sweepHistoryConfig(), sweepNoComments)
			},
		},
		{
			command: "history", variant: "failed comment client", fails: true,
			want: []string{"client-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				sweepHistoryRepo(t, hostile)
				return runHistoryWithDeps(cmd, []string{"src/file.txt"}, &historyOptions{limit: 10}, sweepHistoryConfig(),
					func() (commitCommentFetcher, error) { return nil, errors.New(hostile("client")) })
			},
		},
		{
			// The report's file name is made from the paths, and keeps their
			// DEL and C1 controls.
			command: "history", variant: "markdown report",
			want: []string{"History written to", "path-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				sweepHistoryRepo(t, hostile)
				// hostileInFile, because a file name must be valid UTF-8 on
				// some systems.
				return runHistoryWithDeps(cmd, []string{"src", ":!" + hostileInFile("path")}, &historyOptions{limit: 10, output: true}, sweepHistoryConfig(), sweepNoComments)
			},
		},
	}
}

// ----------------------------------------------------------------------------
// init
// ----------------------------------------------------------------------------

// sweepInitClient is a fakeInitClient that also answers the calls made before
// and after the project is set up.
type sweepInitClient struct {
	*fakeInitClient
	repoErr  error
	linkErr  error
	noLabels bool // the repository has none of the labels
}

func (c sweepInitClient) LabelExists(owner, repo, name string) (bool, error) {
	if c.noLabels {
		return false, nil
	}
	return c.fakeInitClient.LabelExists(owner, repo, name)
}

func (c sweepInitClient) GetOwnerID(owner string) (string, error) { return "O_1", nil }

func (c sweepInitClient) GetProject(owner string, number int) (*api.Project, error) {
	return &api.Project{ID: "PVT_1", Number: number, Title: hostile("project")}, nil
}

func (c sweepInitClient) CopyProjectFromTemplate(ownerID, sourceProjectID, title string) (*api.Project, error) {
	return &api.Project{ID: "PVT_2", Number: 9, Title: hostile("project")}, nil
}

func (c sweepInitClient) GetRepositoryID(owner, repo string) (string, error) { return "R_1", c.repoErr }

func (c sweepInitClient) LinkProjectToRepository(projectID, repositoryID string) error {
	return c.linkErr
}

func (c sweepInitClient) FetchFieldsByNames(projectID string, names []string) ([]api.ProjectField, []string) {
	return nil, names
}

// sweepInitFields are the fields the IDPF framework requires, with a hostile
// option added to Status and a hostile field beside them.
func sweepInitFields(t *testing.T) []api.ProjectField {
	t.Helper()
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("failed to load defaults: %v", err)
	}
	fields := []api.ProjectField{{ID: "F_x", Name: hostile("extra"), DataType: "TEXT"}}
	for i, required := range defs.Fields.Required {
		field := api.ProjectField{ID: fmt.Sprintf("F%d", i), Name: required.Name, DataType: required.Type}
		for j, name := range required.Options {
			field.Options = append(field.Options, api.FieldOption{ID: fmt.Sprintf("O%d", j), Name: name, Color: "GRAY"})
		}
		if required.Name == "Status" {
			field.Options = []api.FieldOption{{ID: "O_x", Name: hostile("option"), Color: "GRAY"}}
			for j, option := range required.OptionDefs[1:] {
				field.Options = append(field.Options, api.FieldOption{ID: fmt.Sprintf("O%d", j), Name: option.Name, Color: "GRAY"})
			}
		}
		fields = append(fields, field)
	}
	return fields
}

// sweepInitConfig makes the working directory one holding a config that a
// re-init replaces, with hostile settings to carry over and to drop.
func sweepInitConfig(t *testing.T) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"project":      map[string]any{"owner": "owner", "number": 46},
		"repositories": []string{"owner/repo", hostile("badrepo")},
		"fields": map[string]any{
			hostile("alias"): map[string]any{"field": hostile("nofield")},
			"status":         map[string]any{"field": "Status", "values": map[string]string{hostile("key"): hostile("gone"), "done": hostile("stale")}},
		},
		"triage": map[string]any{hostile("badtriage"): 5},
	})
	if err != nil {
		t.Fatalf("failed to marshal the config: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), data, 0o600); err != nil {
		t.Fatalf("failed to write the config: %v", err)
	}
	chdirTemp(t, dir)
}

// sweepInit runs init; setup prepares the client.
func sweepInit(opts initOptions, setup func(*testing.T, *sweepInitClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		sweepInitConfig(t)
		client := &sweepInitClient{fakeInitClient: &fakeInitClient{}}
		if setup != nil {
			setup(t, client)
		}
		run := opts
		run.repo, run.yes, run.force = "owner/repo", true, true
		return runInitWithDeps(sweepOn(newInitCommand(), cmd), nil, &run, func() (initClient, error) { return client, nil })
	}
}

// sweepInitFieldsComplete are sweepInitFields with every required Status value
// present and a Priority field lacking P3, which init then adds.
func sweepInitFieldsComplete(t *testing.T) []api.ProjectField {
	t.Helper()
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("failed to load defaults: %v", err)
	}
	fields := sweepInitFields(t)
	for i := range fields {
		if fields[i].Name != "Status" {
			continue
		}
		for _, required := range defs.Fields.Required {
			if required.Name == "Status" {
				fields[i].Options = append(fields[i].Options,
					api.FieldOption{ID: "O_first", Name: required.OptionDefs[0].Name, Color: "GRAY"})
			}
		}
	}
	priority := api.ProjectField{ID: "F_priority", Name: "Priority", DataType: "SINGLE_SELECT"}
	for _, name := range []string{"P0", "P1", "P2"} {
		priority.Options = append(priority.Options, api.FieldOption{ID: "O_" + name, Name: name, Color: "GRAY"})
	}
	return append(fields, priority)
}

func initSweepCases() []sweepCase {
	failingWrites := func(t *testing.T, c *sweepInitClient) {
		c.getFieldsResult = sweepInitFields(t)
		c.missingFields = map[string]bool{"Priority": true, "Branch": true, "PR": true}
		c.createFieldErr = errors.New(hostile("create"))
		c.refetchFieldsErr = errors.New(hostile("refetch"))
	}
	return []sweepCase{
		{
			command: "init", variant: "existing project, carried-over settings",
			want: []string{"project-", "badrepo-", "alias-", "nofield-", "badtriage-", "link-"},
			run: sweepInit(initOptions{project: 7, framework: "none"}, func(t *testing.T, c *sweepInitClient) {
				c.linkErr = errors.New(hostile("link"))
			}),
		},
		{
			command: "init", variant: "existing project, failed writes",
			want: []string{"repository-", "create-", "refetch-"},
			run: sweepInit(initOptions{project: 7}, func(t *testing.T, c *sweepInitClient) {
				failingWrites(t, c)
				c.repoErr = errors.New(hostile("repository"))
			}),
		},
		{
			command: "init", variant: "new project",
			want: []string{"project-", "labels-"},
			run: sweepInit(initOptions{sourceProject: 5}, func(t *testing.T, c *sweepInitClient) {
				c.getFieldsResult = sweepInitFields(t)
				c.labelExistsErr = errors.New(hostile("labels"))
				c.repoErr = errors.New(hostile("repository"))
			}),
		},
		{
			command: "init", variant: "existing project, aliases without options",
			want: []string{"gone-", "stale-", "exists-"},
			run: sweepInit(initOptions{project: 7}, func(t *testing.T, c *sweepInitClient) {
				c.getFieldsResult = sweepInitFields(t)
				c.fieldExistsErr = errors.New(hostile("exists"))
			}),
		},
		{
			command: "init", variant: "new project, failed link and labels", fails: true,
			want: []string{"link-", "createlabel-", "refetch-"},
			run: sweepInit(initOptions{sourceProject: 5}, func(t *testing.T, c *sweepInitClient) {
				c.getFieldsResult = sweepInitFields(t)
				c.noLabels = true
				c.createLabelErr = errors.New(hostile("createlabel"))
				c.refetchFieldsErr = errors.New(hostile("refetch"))
				c.linkErr = errors.New(hostile("link"))
			}),
		},
		{
			command: "init", variant: "new project, failed priority update",
			want: []string{"Priority", "update-"},
			run: sweepInit(initOptions{sourceProject: 5}, func(t *testing.T, c *sweepInitClient) {
				c.getFieldsResult = sweepInitFieldsComplete(t)
				c.updateOptionsErr = errors.New(hostile("update"))
			}),
		},
		{
			command: "init", variant: "new project rolled back", fails: true,
			want: []string{"delete-"},
			run: sweepInit(initOptions{sourceProject: 5}, func(t *testing.T, c *sweepInitClient) {
				c.getFieldsErr = errors.New(hostile("fields"))
				c.deleteProjectErr = errors.New(hostile("delete"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// config verify
// ----------------------------------------------------------------------------

// sweepResolver answers --resolve-view.
type sweepResolver struct{ err error }

func (r sweepResolver) ResolveBacklogViewNumber(owner string, number int) (int, bool, error) {
	return 0, false, r.err
}

// sweepVerifyConfig is a .gh-pmu.json whose owner, repository and Priority
// field name are value's, mapping the alias p3 to another value of it.
func sweepVerifyConfig(value func(marker string) string) *config.Config {
	return &config.Config{
		Project:      config.Project{Owner: value("owner"), Number: 1},
		Repositories: []string{value("owner") + "/" + value("repo")},
		Fields: map[string]config.Field{
			"status":   {Field: "Status", Values: map[string]string{"done": "Done"}},
			"priority": {Field: value("priorityfield"), Values: map[string]string{"p3": value("taken")}},
		},
	}
}

// sweepVerifyDir makes the working directory a git repository whose committed
// config differs from the local one, sweepVerifyConfig(value).
func sweepVerifyDir(t *testing.T, value func(marker string) string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	writeTestConfig(t, dir, baseConfig())
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "config"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	writeTestConfig(t, dir, sweepVerifyConfig(value))
	chdirTemp(t, dir)
	return dir
}

// hostileInFile is hostile as a JSON file holds it: a byte that is not valid
// UTF-8 is read back as U+FFFD.
func hostileInFile(marker string) string { return strings.ToValidUTF8(hostile(marker), "\uFFFD") }

// sweepVerify runs config verify with a project whose Priority field, named as
// the config names it, holds one option of value's.
func sweepVerify(opts configVerifyOptions, value func(marker string) string, resolverErr error, setup func(*fakeConfigFixClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		sweepVerifyDir(t, value)
		client := &fakeConfigFixClient{fields: []api.ProjectField{{ID: "F1", Name: value("priorityfield"), DataType: "SINGLE_SELECT",
			Options: []api.FieldOption{{ID: "O1", Name: value("option"), Color: "GRAY"}}}}}
		if setup != nil {
			setup(client)
		}
		run := opts
		return runConfigVerifyWithDeps(cmd, &run,
			func() (backlogViewResolver, error) { return sweepResolver{err: resolverErr}, nil },
			func() (configFixClient, error) { return client, nil })
	}
}

// sweepVerifyKeys makes origin/main hold the committed config with a hostile
// key, and the local file add another to it.
func sweepVerifyKeys(t *testing.T, cmd *cobra.Command) error {
	dir := sweepVerifyDir(t, hostileInFile)
	path := filepath.Join(dir, config.ConfigFileName)
	addKey := func(key string) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read the config: %v", err)
		}
		var settings map[string]any
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatalf("failed to unmarshal the config: %v", err)
		}
		settings[key] = true
		if data, err = json.Marshal(settings); err != nil {
			t.Fatalf("failed to marshal the config: %v", err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("failed to write the config: %v", err)
		}
	}
	addKey(hostileInFile("samekey"))
	for _, args := range [][]string{
		{"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "keys"},
		{"update-ref", "refs/remotes/origin/main", "HEAD"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	addKey(hostileInFile("addedkey"))
	return runConfigVerifyWithDeps(cmd, &configVerifyOptions{remote: true}, nil, nil)
}

func configSweepCases() []sweepCase {
	return []sweepCase{
		{
			command: "config verify", variant: "drift in keys, local and remote",
			want: []string{"addedkey-", "samekey-", "Remote: local config differs"},
			run:  sweepVerifyKeys,
		},
		{
			command: "config verify", variant: "stored checksum",
			want: []string{"checksum-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				dir := sweepVerifyDir(t, hostileInFile)
				path := filepath.Join(dir, integrity.ChecksumFileName)
				if err := os.WriteFile(path, []byte(hostile("checksum")), 0o600); err != nil {
					t.Fatalf("failed to write the checksum: %v", err)
				}
				return runConfigVerifyWithDeps(cmd, &configVerifyOptions{}, nil, nil)
			},
		},
		{
			command: "config verify", variant: "no view client",
			want: []string{"resolver-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				sweepVerifyDir(t, hostileInFile)
				return runConfigVerifyWithDeps(cmd, &configVerifyOptions{resolveView: true},
					func() (backlogViewResolver, error) { return nil, errors.New(hostile("resolver")) }, nil)
			},
		},
		{
			command: "config verify", variant: "fix without a priority field",
			want: []string{"Nothing to fix", "priorityfield-"},
			run: sweepVerify(configVerifyOptions{fix: true}, hostileInFile, nil, func(c *fakeConfigFixClient) {
				c.fields = nil
			}),
		},
		{
			command: "config verify", variant: "fix of an organization issue field",
			want: []string{"skipped", "priorityfield-"},
			run: sweepVerify(configVerifyOptions{fix: true}, hostileInFile, nil, func(c *fakeConfigFixClient) {
				c.fields[0].IssueField = &api.IssueFieldInfo{ID: "IF_1", DataType: "SINGLE_SELECT"}
			}),
		},
		{
			command: "config verify", variant: "drift",
			want: []string{"owner-", "repo-", "priorityfield-"},
			run:  sweepVerify(configVerifyOptions{remote: true}, hostileInFile, nil, nil),
		},
		{
			command: "config verify", variant: "unresolved view",
			want: []string{"view-"},
			run:  sweepVerify(configVerifyOptions{resolveView: true}, hostileInFile, errors.New(hostile("view")), nil),
		},
		{
			command: "config verify", variant: "no view",
			want: []string{"no Backlog board view", "owner-"},
			run:  sweepVerify(configVerifyOptions{resolveView: true}, hostileInFile, nil, nil),
		},
		{
			command: "config verify", variant: "fix",
			want: []string{"priorityfield-", "taken-"},
			run:  sweepVerify(configVerifyOptions{fix: true}, hostileInFile, nil, nil),
		},
		{
			// The option is added before the board is read again, so the line
			// naming the field is printed before the command fails.
			command: "config verify", variant: "failed fix", fails: true,
			want: []string{"priorityfield-", "added"},
			run: sweepVerify(configVerifyOptions{fix: true}, hostileInFile, nil, func(c *fakeConfigFixClient) {
				c.fieldsErr, c.fieldsErrOnCall = errors.New("refused"), 2
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// triage
// ----------------------------------------------------------------------------

// sweepTriageConfig names a triage config "mine" whose query and actions hold
// value. The query's repo: qualifier is not applied, and triage says so.
func sweepTriageConfig(value func(marker string) string) *config.Config {
	cfg := sweepRepoConfig()
	cfg.Triage = map[string]config.Triage{"mine": {
		Query: "repo:" + value("queried") + "/x",
		Apply: config.TriageApply{Labels: []string{value("applied")}, Fields: map[string]string{"status": "x"}},
	}}
	return cfg
}

func sweepTriage(opts triageOptions, args []string, value func(marker string) string, setup func(*mockTriageClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		mock := &mockTriageClient{
			project: &api.Project{ID: "PVT_1", Title: value("project")},
			issues: []api.Issue{{ID: "I1", Number: 1, Title: value("title"), State: value("state"), URL: value("url"),
				Labels: []api.Label{{Name: value("label")}}}},
			addToProjectItemID: "item-1",
		}
		if setup != nil {
			setup(mock)
		}
		return runTriageWithDeps(sweepOn(newTriageCommand(), cmd), args, &opts, sweepTriageConfig(value), mock)
	}
}

func triageSweepCases() []sweepCase {
	mine := []string{"mine"}
	return []sweepCase{
		{
			command: "triage", variant: "list of configs",
			want: []string{"queried-", "applied-"},
			run:  sweepTriage(triageOptions{list: true}, nil, hostile, nil),
		},
		{
			command: "triage", variant: "dry run",
			want: []string{"title-", "applied-", "aliased-"},
			run:  sweepTriage(triageOptions{dryRun: true}, mine, hostile, nil),
		},
		{
			command: "triage", variant: "ad-hoc dry run",
			want: []string{"title-", "aliased-"},
			run:  sweepTriage(triageOptions{query: "repo:other/other", apply: "status:x", dryRun: true}, nil, hostile, nil),
		},
		{
			command: "triage", variant: "processed",
			want: []string{"title-"},
			run:  sweepTriage(triageOptions{}, mine, hostile, nil),
		},
		{
			command: "triage", variant: "dry run of every state",
			want: []string{"title-", "state-"},
			run:  sweepTriage(triageOptions{query: "state:all", dryRun: true}, nil, hostile, nil),
		},
		{
			command: "triage", variant: "failed writes", fails: true,
			want: []string{"write-"},
			run: sweepTriage(triageOptions{}, mine, hostile, func(m *mockTriageClient) {
				m.setFieldError = errors.New(hostile("write"))
				m.addLabelError = errors.New(hostile("labelling"))
			}),
		},
		{
			// A query of state alone falls back to listing the repository.
			command: "triage", variant: "failed search and listing", fails: true,
			want: []string{"listing-"},
			run: sweepTriage(triageOptions{query: "state:open", apply: "status:x"}, nil, hostile, func(m *mockTriageClient) {
				m.searchIssuesError = errors.New("refused")
				m.issuesError = errors.New(hostile("listing"))
			}),
		},
		{
			command: "triage", variant: "failed search", fails: true,
			want: []string{"search-"},
			run: sweepTriage(triageOptions{}, mine, hostile, func(m *mockTriageClient) {
				m.searchIssuesError = errors.New(hostile("search"))
				m.issuesError = errors.New(hostile("search"))
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// view
// ----------------------------------------------------------------------------

// sweepViewClient is a mockViewClient that also answers the project lookup.
type sweepViewClient struct {
	*mockViewClient
	projectErr error
}

func (c sweepViewClient) GetProject(owner string, number int) (*api.Project, error) {
	if c.projectErr != nil {
		return nil, c.projectErr
	}
	return &api.Project{ID: "PVT_1"}, nil
}

func viewSweepCases() []sweepCase {
	view := func(opts viewOptions, args []string, client func() sweepViewClient) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			return runViewWithConfig(cmd, args, &opts, baseConfig(), func() (viewProjectClient, error) {
				return client(), nil
			})
		}
	}
	return []sweepCase{
		{
			command: "view", variant: "table", want: []string{"title-", "comment-"},
			run: view(viewOptions{comments: true}, []string{"42"}, func() sweepViewClient {
				return sweepViewClient{mockViewClient: hostileViewClient()}
			}),
		},
		{
			command: "view", variant: "failed project lookup", want: []string{"lookup-"},
			run: view(viewOptions{}, []string{"42"}, func() sweepViewClient {
				return sweepViewClient{mockViewClient: hostileViewClient(), projectErr: errors.New(hostile("lookup"))}
			}),
		},
		{
			// jq's error message quotes the value it could not work with.
			command: "view", variant: "failed jq filter", fails: true, want: []string{"cannot be added", "ti-"}, needsJQ: true,
			run: view(viewOptions{jsonFields: "title", jq: ".title + 1"}, []string{"42"}, func() sweepViewClient {
				mock := hostileViewClient()
				mock.issue.Title = "ti-\u009b2J\x7f"
				return sweepViewClient{mockViewClient: mock}
			}),
		},
		{
			command: "view", variant: "several issues, one failing", fails: true, want: []string{"title-", "load-", "badref-"},
			run: view(viewOptions{}, []string{"42", "43", hostile("badref")}, func() sweepViewClient {
				mock := hostileViewClient()
				mock.issues = map[int]*api.Issue{42: mock.issue}
				mock.issueErrors = map[int]error{43: errors.New(hostile("load"))}
				return sweepViewClient{mockViewClient: mock}
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// move
// ----------------------------------------------------------------------------

// sweepMoveConfig is an IDPF config whose Status, Priority and cleared field
// names all hold hostileText.
func sweepMoveConfig() *config.Config {
	cfg := gateMarkerMoveConfig()
	cfg.Fields["status"].Values["in_progress"] = hostile("status")
	cfg.Fields["status"].Values["done"] = hostile("done")
	cfg.Fields["priority"] = config.Field{Field: "Priority", Values: map[string]string{"high": hostile("priority")}}
	cfg.Fields["estimate"] = config.Field{Field: hostile("cleared")}
	return cfg
}

func sweepMoveClient() *mockMoveClient {
	mock := setupMockWithIssueAndBody(42, hostile("title"), "## AC\n- [ ] "+hostile("gate")+" → QA: #11", "item-42")
	mock.projectItems[0].Issue.Title = hostile("title")
	mock.projectItems[0].Issue.ID = "issue-42"
	mock.projectFields = []api.ProjectField{{ID: "F1", Name: hostile("cleared"), DataType: "TEXT"}}
	mock.openIssuesByLabel["branch"] = []api.Issue{{ID: "B1", Number: 100, Title: "Branch: " + hostile("branch"), State: "OPEN"}}
	return mock
}

func moveSweepCases() []sweepCase {
	move := func(opts moveOptions, args []string, setup func(*mockMoveClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepMoveClient()
			if setup != nil {
				setup(mock)
			}
			return runMoveWithDeps(cmd, args, &opts, sweepMoveConfig(), mock)
		}
	}
	// Only work started from the backlog needs an active branch.
	backlog := func(m *mockMoveClient) {
		m.projectItems[0].FieldValues = []api.FieldValue{{Field: "Status", Value: "Backlog"}}
	}
	return []sweepCase{
		{
			command: "move", variant: "update",
			want: []string{"title-", "status-", "priority-", "cleared-", "branch-"},
			run:  move(moveOptions{status: "in_progress", priority: "high", branch: "current", clear: []string{"estimate"}}, []string{"42"}, nil),
		},
		{
			command: "move", variant: "dry run",
			want: []string{"title-", "status-", "priority-", "cleared-"},
			run:  move(moveOptions{status: "in_progress", priority: "high", clear: []string{"estimate"}, dryRun: true}, []string{"42"}, nil),
		},
		{
			command: "move", variant: "dry run with a failing check",
			want: []string{"done-", "gate-"},
			run:  move(moveOptions{status: "done", dryRun: true}, []string{"42"}, nil),
		},
		{
			command: "move", variant: "forced dry run",
			want: []string{"PASS with --force", "title-"},
			run: move(moveOptions{status: "done", dryRun: true, force: true}, []string{"42"}, func(m *mockMoveClient) {
				m.issues["testowner/testrepo#42"].Body = "- [ ] not done"
				m.projectItems[0].Issue.Body = "- [ ] not done"
			}),
		},
		{
			command: "move", variant: "gate waiver",
			want: []string{"done-", "gate-"},
			run:  move(moveOptions{status: "done"}, []string{"42"}, nil),
		},
		{
			command: "move", variant: "failed batch and writes", fails: true,
			want: []string{"batch-", "write-"},
			run: move(moveOptions{priority: "high"}, []string{"42"}, func(m *mockMoveClient) {
				m.batchUpdateErr = errors.New(hostile("batch"))
				m.setProjectItemErr = errors.New(hostile("write"))
			}),
		},
		{
			command: "move", variant: "failed batch results", fails: true,
			want: []string{"result-"},
			run: move(moveOptions{priority: "high"}, []string{"42"}, func(m *mockMoveClient) {
				m.batchUpdateResults = []api.BatchUpdateResult{{ItemID: "item-42", FieldName: hostile("field"), Error: hostile("result")}}
			}),
		},
		{
			command: "move", variant: "failed clear", fails: true,
			want: []string{"cleared-", "clear-"},
			run: move(moveOptions{clear: []string{"estimate"}}, []string{"42"}, func(m *mockMoveClient) {
				m.clearErrFor = map[string]error{"item-42": errors.New(hostile("clear"))}
			}),
		},
		{
			command: "move", variant: "failed label", fails: true,
			want: []string{"label-"},
			run: move(moveOptions{branch: "current"}, []string{"42"}, func(m *mockMoveClient) {
				m.addLabelErr = errors.New(hostile("label"))
			}),
		},
		{
			command: "move", variant: "unparsed argument", fails: true,
			want: []string{"badref-"},
			run:  move(moveOptions{priority: "high"}, []string{"42", hostile("badref")}, nil),
		},
		{
			command: "move", variant: "unknown branch", fails: true, checksError: true,
			want: []string{"nobranch-", "Available branches: branch-"},
			run:  move(moveOptions{branch: hostile("nobranch"), status: "in_progress"}, []string{"42"}, backlog),
		},
		{
			command: "move", variant: "dry run with an unknown branch",
			want: []string{"Validation would FAIL", "nobranch-"},
			run:  move(moveOptions{branch: hostile("nobranch"), status: "in_progress", dryRun: true}, []string{"42"}, backlog),
		},
		{
			command: "move", variant: "failed label removal", fails: true,
			want: []string{"unlabel-"},
			run: move(moveOptions{backlog: true}, []string{"42"}, func(m *mockMoveClient) {
				m.removeLabelErr = errors.New(hostile("unlabel"))
			}),
		},
		{
			command: "move", variant: "failed whole batch",
			want: []string{"whole-"},
			run: move(moveOptions{priority: "high"}, []string{"42"}, func(m *mockMoveClient) {
				m.batchUpdateResults = []api.BatchUpdateResult{{ItemID: "item-42", BatchFailed: true, Error: hostile("whole")}}
			}),
		},
		{
			command: "move", variant: "failed sub-issue lookup", fails: true,
			want: []string{"subissues-"},
			run: move(moveOptions{status: "in_progress", recursive: true, yes: true, depth: 3}, []string{"42"}, func(m *mockMoveClient) {
				m.getSubIssuesErr = errors.New(hostile("subissues"))
				m.getSubIssuesBatchErr = errors.New(hostile("subissues"))
			}),
		},
		{
			// The lookup of the named issues falls back to the whole project,
			// the lookup of their sub-issues warns.
			command: "move", variant: "failed sub-issue enrichment", fails: true,
			want: []string{"enrich-"},
			run: move(moveOptions{status: "in_progress", recursive: true, yes: true, depth: 3}, []string{"42"}, func(m *mockMoveClient) {
				m.subIssues["testowner/testrepo#42"] = []api.SubIssue{{Number: 43, Title: hostile("child"),
					Repository: api.Repository{Owner: "testowner", Name: "testrepo"}}}
				m.getProjectItemsByIssuesErr = errors.New(hostile("enrich"))
			}),
		},
	}
}

// git formats the dates itself, so no sweep case reaches this warning.
func TestControlCharacterSweep_UnparsedCommitDateWarning(t *testing.T) {
	streams, err := captureSweep(t, func(*testing.T, *cobra.Command) error {
		parseCommitLog("abc1234\x00Author\x00" + hostile("date") + "\x00subject")
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(streams["os.Stderr"], "date-") {
		t.Fatalf("expected the warning naming the date, got: %q", streams["os.Stderr"])
	}
	assertNoControlChars(t, streams["os.Stderr"])
}

// The triage config table cuts a long query short, and must not cut a rune in
// two: the byte left over can be a C1 control to a terminal.
func TestControlCharacterSweep_TriageQueryCutKeepsRunesWhole(t *testing.T) {
	cfg := sweepRepoConfig()
	// U+00DB is the bytes C3 9B, and the cut after 37 bytes falls between them.
	cfg.Triage = map[string]config.Triage{"mine": {Query: strings.Repeat("a", 36) + "\u00db" + strings.Repeat("b", 10)}}
	streams, err := captureSweep(t, func(t *testing.T, cmd *cobra.Command) error {
		return runTriageWithDeps(sweepOn(newTriageCommand(), cmd), nil, &triageOptions{list: true}, cfg, &mockTriageClient{})
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	table := streams["the command's writer"]
	if !strings.Contains(table, "aaaa") {
		t.Fatalf("expected the query in the table, got: %q", table)
	}
	if !utf8.ValidString(table) {
		t.Errorf("the table holds part of a rune: %q", table)
	}
}

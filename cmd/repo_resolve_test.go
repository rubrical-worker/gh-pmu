package cmd

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

func TestResolveRepoDefaults(t *testing.T) {
	tests := []struct {
		name      string
		cfg       *config.Config
		repoFlag  string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{"flag valid", nil, "o/r", "o", "r", false},
		{"flag empty owner", nil, "/r", "", "", true},
		{"flag empty repo", nil, "o/", "", "", true},
		{"flag too many parts", nil, "o/r/x", "", "", true},
		{"config fallback", &config.Config{Repositories: []string{"co/cr"}}, "", "co", "cr", false},
		{"config malformed empty component", &config.Config{Repositories: []string{"co/"}}, "", "", "", true},
		{"no flag no config", &config.Config{}, "", "", "", true},
		{"flag takes precedence over config", &config.Config{Repositories: []string{"co/cr"}}, "fo/fr", "fo", "fr", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owner, repo, err := resolveRepoDefaults(tt.cfg, tt.repoFlag)
			if (err != nil) != tt.wantErr {
				t.Fatalf("resolveRepoDefaults(%q) err=%v, wantErr=%v", tt.repoFlag, err, tt.wantErr)
			}
			if !tt.wantErr && (owner != tt.wantOwner || repo != tt.wantRepo) {
				t.Errorf("resolveRepoDefaults() = %s/%s, want %s/%s", owner, repo, tt.wantOwner, tt.wantRepo)
			}
		})
	}
}

func TestApplyRepoDefaults(t *testing.T) {
	tests := []struct {
		name                string
		refOwner, refRepo   string
		defOwner, defRepo   string
		wantOwner, wantRepo string
	}{
		{"ref has both", "ro", "rr", "do", "dr", "ro", "rr"},
		{"ref empty owner uses defaults", "", "rr", "do", "dr", "do", "dr"},
		{"ref empty repo uses defaults", "ro", "", "do", "dr", "do", "dr"},
		{"ref empty both uses defaults", "", "", "do", "dr", "do", "dr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owner, repo := applyRepoDefaults(tt.refOwner, tt.refRepo, tt.defOwner, tt.defRepo)
			if owner != tt.wantOwner || repo != tt.wantRepo {
				t.Errorf("applyRepoDefaults() = %s/%s, want %s/%s", owner, repo, tt.wantOwner, tt.wantRepo)
			}
		})
	}
}

// malformedRepos are the shapes every command refuses: an empty owner, an empty
// name and an extra component.
var malformedRepos = []string{"owner/", "/repo", "owner/repo/extra"}

// repoFlagCommands holds, for each command that takes --repo, arguments that
// are otherwise complete enough to reach the API.
var repoFlagCommands = map[string][]string{
	"board":        {"board"},
	"close":        {"close", "1"},
	"comment":      {"comment", "1", "--body", "x"},
	"create":       {"create", "--title", "x"},
	"edit":         {"edit", "1", "--title", "x"},
	"init":         {"init", "--source-project", "1", "--yes", "--force"},
	"label add":    {"label", "add", "bug", "--color", "ff0000"},
	"label delete": {"label", "delete", "bug"},
	"label list":   {"label", "list"},
	"label sync":   {"label", "sync"},
	"label update": {"label", "update", "bug", "--color", "ff0000"},
	"list":         {"list", "--assignee", "@me"},
	"move":         {"move", "1", "--status", "done"},
	"split":        {"split", "1", "task"},
	"sub add":      {"sub", "add", "1", "2"},
	"sub create":   {"sub", "create", "--parent", "o/r#1", "--title", "x"},
	"sub list":     {"sub", "list", "1"},
	"sub remove":   {"sub", "remove", "1", "2"},
	"triage":       {"triage", "--query", "is:open"},
	"view":         {"view", "1"},
}

// recordingTransport counts the API requests a command makes and refuses each.
type recordingTransport struct{ requests []string }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.requests = append(r.requests, req.Method+" "+req.URL.String())
	return nil, errors.New("the test makes no API calls")
}

// runRecorded runs args through the root command in a directory holding cfg and
// returns the API requests it made and the command's error.
func runRecorded(t *testing.T, cfg *config.Config, args ...string) ([]string, error) {
	t.Helper()
	dir := t.TempDir()
	writeTestConfig(t, dir, cfg)
	chdirTemp(t, dir)

	transport := &recordingTransport{}
	api.SetTestTransport(transport)
	api.SetTestAuthToken("test-token")
	t.Cleanup(func() {
		api.SetTestTransport(nil)
		api.SetTestAuthToken("")
	})

	root := NewRootCommand()
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(args)
	err := root.Execute()
	return transport.requests, err
}

// A command that gains --repo has to join the table above, so that it is held
// to the same rejection as the rest.
func TestRepoFlagCommands_ListsEveryCommandWithTheFlag(t *testing.T) {
	var found []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Flags().Lookup("repo") != nil {
			found = append(found, strings.TrimPrefix(c.CommandPath(), c.Root().CommandPath()+" "))
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCommand())

	for _, name := range found {
		if _, ok := repoFlagCommands[name]; !ok {
			t.Errorf("%q takes --repo and is missing from repoFlagCommands", name)
		}
	}
	for name := range repoFlagCommands {
		if !slices.Contains(found, name) {
			t.Errorf("repoFlagCommands lists %q, which takes no --repo flag", name)
		}
	}
}

func TestRepoFlag_MalformedValueIsRejectedBeforeAnyAPICall(t *testing.T) {
	for name, args := range repoFlagCommands {
		for _, value := range malformedRepos {
			t.Run(name+" "+value, func(t *testing.T) {
				requests, err := runRecorded(t, baseConfig(), append(slices.Clone(args), "--repo", value)...)
				if err == nil || !strings.Contains(err.Error(), "invalid --repo format") {
					t.Errorf("error = %v, want one naming --repo", err)
				}
				if len(requests) != 0 {
					t.Errorf("made API requests before rejecting --repo: %v", requests)
				}
			})
		}
	}
}

// configuredRepoCommands holds every command that reads the configured
// repository to resolve its target.
var configuredRepoCommands = [][]string{
	{"board"},
	{"branch", "add", "1"},
	{"branch", "close"},
	{"branch", "current"},
	{"branch", "list"},
	{"branch", "remove", "1"},
	{"branch", "reopen", "release/v1.0.0"},
	{"branch", "start", "--name", "release/v1.0.0"},
	{"close", "1"},
	{"comment", "1", "--body", "x"},
	{"create", "--title", "x"},
	{"edit", "1", "--title", "x"},
	{"filter"},
	{"history", "file.txt"},
	{"intake", "--list"},
	{"label", "add", "bug", "--color", "ff0000"},
	{"label", "delete", "bug"},
	{"label", "list"},
	{"label", "sync"},
	{"label", "update", "bug", "--color", "ff0000"},
	{"list"},
	{"move", "1", "--status", "done"},
	{"split", "1", "task"},
	{"sub", "add", "1", "2"},
	{"sub", "create", "--parent", "o/r#1", "--title", "x"},
	{"sub", "list", "1"},
	{"sub", "remove", "1", "2"},
	{"triage", "--query", "is:open"},
	{"view", "1"},
}

// pipeStdin replaces os.Stdin with a pipe holding input, which filter requires.
func pipeStdin(t *testing.T, input string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatalf("write pipe: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	original := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = original
		_ = r.Close()
	})
}

// A command that validates the config first answers with that error, which
// names the configuration; one that does not names the configured repository.
func TestConfiguredRepo_MalformedValueIsRejectedBeforeAnyAPICall(t *testing.T) {
	for _, args := range configuredRepoCommands {
		for _, value := range malformedRepos {
			t.Run(strings.Join(args, " ")+" "+value, func(t *testing.T) {
				cfg := baseConfig()
				cfg.Repositories = []string{value}
				pipeStdin(t, `[{"number":1}]`)

				requests, err := runRecorded(t, cfg, args...)
				if err == nil || (!strings.Contains(err.Error(), "invalid configuration: invalid repository format") &&
					!strings.Contains(err.Error(), "invalid configured repository format")) {
					t.Errorf("error = %v, want one naming the configured repository", err)
				}
				if len(requests) != 0 {
					t.Errorf("made API requests before rejecting the configured repository: %v", requests)
				}
			})
		}
	}
}

// slashSplit is a line that takes a string apart on "/".
type slashSplit struct {
	file string // file name within cmd/
	line string // the source line, without surrounding space
}

// slashSplitAllowed lists the lines outside repo_resolve.go that split on "/"
// without parsing an owner/repo value, each with the reason. An entry covers
// one line.
var slashSplitAllowed = []struct {
	slashSplit
	reason string
}{
	{slashSplit{"branch.go", `v1 = v1[strings.LastIndex(v1, "/")+1:]`}, "version comparison: drops a branch prefix"},
	{slashSplit{"branch.go", `v2 = v2[strings.LastIndex(v2, "/")+1:]`}, "version comparison: drops a branch prefix"},
	{slashSplit{"branch.go", `parts := strings.SplitN(remainder, "/", 2)`}, "tracker title: track/version"},
	{slashSplit{"create.go", `if o, n, ok := strings.Cut(ref, "/"); ok {`}, "--project reference: owner/number"},
	{slashSplit{"filter.go", `parts := strings.Split(url, "/")`}, "issue URL"},
	{slashSplit{"view.go", `parts := strings.Split(url, "/")`}, "issue URL"},
	{slashSplit{"view.go", `if slashIdx := strings.Index(repoRef, "/"); slashIdx > 0 {`}, "issue reference owner/repo#number, not covered by #1132"},
}

// findSlashSplits returns the calls in src to strings.Split, SplitN, Cut, Index
// or LastIndex whose separator is the literal "/".
func findSlashSplits(t *testing.T, file string, src []byte) []slashSplit {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}

	pkg := "" // the name the file imports "strings" under
	for _, imp := range parsed.Imports {
		if imp.Path.Value == `"strings"` {
			pkg = "strings"
			if imp.Name != nil {
				pkg = imp.Name.Name
			}
		}
	}

	lines := strings.Split(string(src), "\n")
	var found []slashSplit
	ast.Inspect(parsed, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != pkg {
			return true
		}
		if !slices.Contains([]string{"Split", "SplitN", "Cut", "Index", "LastIndex"}, sel.Sel.Name) {
			return true
		}
		lit, ok := call.Args[1].(*ast.BasicLit)
		if !ok {
			return true
		}
		if sep, err := strconv.Unquote(lit.Value); err == nil && sep == "/" {
			line := strings.TrimSpace(lines[fset.Position(call.Pos()).Line-1])
			found = append(found, slashSplit{file, line})
		}
		return true
	})
	return found
}

// matchSlashSplits pairs each found line with one allow-list entry. It returns
// the lines no entry covers and the entries no line matched.
func matchSlashSplits(found, allowed []slashSplit) (unlisted, stale []slashSplit) {
	stale = slices.Clone(allowed)
	for _, f := range found {
		if i := slices.Index(stale, f); i >= 0 {
			stale = slices.Delete(stale, i, i+1)
			continue
		}
		unlisted = append(unlisted, f)
	}
	return unlisted, stale
}

// Every owner/repo value goes through splitOwnerRepo: a hand-rolled split is
// how commands came to accept "owner/" and "owner/repo/extra" (#1132).
func TestNoHandRolledRepoSplit(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list cmd/: %v", err)
	}
	var found []slashSplit
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "repo_resolve.go" {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		found = append(found, findSlashSplits(t, file, src)...)
	}

	allowed := make([]slashSplit, len(slashSplitAllowed))
	for i, entry := range slashSplitAllowed {
		allowed[i] = entry.slashSplit
	}
	unlisted, stale := matchSlashSplits(found, allowed)
	for _, u := range unlisted {
		t.Errorf("%s splits on \"/\": %s\nparse an owner/repo value with splitOwnerRepo (repo_resolve.go), or add the line to slashSplitAllowed with a reason", u.file, u.line)
	}
	for _, s := range stale {
		t.Errorf("slashSplitAllowed entry matches no line, remove it: %s: %s", s.file, s.line)
	}
}

// The scan passes on a clean tree, so its detection is shown on a sample.
func TestFindAndMatchSlashSplits(t *testing.T) {
	src := []byte(`package sample

import s "strings"

func f(v string) {
	_ = s.Split(v, "/")
	_ = s.SplitN(v, "/", 2)
	_, _, _ = s.Cut(v, "/")
	_ = s.Index(v, ` + "`/`" + `)
	_ = s.LastIndex(v, "/")
	_ = s.Split(v, ".")
	_ = s.Contains(v, "/")
	// s.Split(v, "/") in a comment is not a call
}
`)
	found := findSlashSplits(t, "sample.go", src)
	if len(found) != 5 {
		t.Fatalf("found %d calls, want the five splits on a slash: %v", len(found), found)
	}

	gone := slashSplit{"sample.go", `_ = s.Split(gone, "/")`}
	unlisted, stale := matchSlashSplits(append(found, found[0]), append(slices.Clone(found), gone))
	if !slices.Equal(unlisted, found[:1]) {
		t.Errorf("a second copy of an allowed line must be unlisted, got %v", unlisted)
	}
	if !slices.Equal(stale, []slashSplit{gone}) {
		t.Errorf("an entry matching no line must be stale, got %v", stale)
	}
}

// config.Validate rejects whitespace in a configured repository, so the shared
// parser does too: a --repo value and a command that skips Validate get the
// same answer (#1132).
func TestSplitOwnerRepo_RejectsWhitespace(t *testing.T) {
	for _, value := range []string{"own er/repo", "owner/re po", "owner/repo\t", "owner\r/repo", "owner/repo\n"} {
		_, _, err := splitOwnerRepo(value, "--repo")
		if err == nil {
			t.Errorf("splitOwnerRepo(%q) accepted a value containing whitespace", value)
			continue
		}
		if !strings.Contains(err.Error(), "invalid --repo format") {
			t.Errorf("splitOwnerRepo(%q) error = %v, want it to name --repo", value, err)
		}
	}
}

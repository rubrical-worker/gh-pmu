package cmd

// The control-character sweep (#1118). Each case runs a command through the
// function that takes its dependencies, with hostileText in the values the
// command reads from the API, git or .gh-pmu.json, and with color off. The
// tool then adds no control sequences of its own, so any control character but
// newline and tab in captured output came from a value.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// sweepCase is one run of one command.
type sweepCase struct {
	command string // the command path below "gh pmu", as the command tree spells it
	variant string
	fails   bool     // the run returns an error
	want    []string // markers that must be printed, so that a case cannot pass by printing nothing
	run     func(t *testing.T, cmd *cobra.Command) error
}

// hostile marks a value so that a case can see it was printed.
func hostile(marker string) string { return marker + "-" + hostileText }

// captureSweep runs one case and returns what reached the command's writers and
// the process's os.Stdout and os.Stderr.
func captureSweep(t *testing.T, run func(t *testing.T, cmd *cobra.Command) error) (map[string]string, error) {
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
			streams, err := captureSweep(t, c.run)
			if c.fails != (err != nil) {
				t.Fatalf("want error %v, got: %v", c.fails, err)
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
	cases = append(cases, moveSweepCases()...)
	cases = append(cases, createSweepCases()...)
	return cases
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
	move := func(opts moveOptions, args []string, setup func(*mockMoveClient)) func(*testing.T, *cobra.Command) error {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepMoveClient()
			if setup != nil {
				setup(mock)
			}
			return runMoveWithDeps(cmd, args, &opts, sweepMoveConfig(), mock)
		}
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
			command: "move", variant: "failed sub-issue lookup", fails: true,
			want: []string{"subissues-"},
			run: move(moveOptions{status: "in_progress", recursive: true, yes: true, depth: 3}, []string{"42"}, func(m *mockMoveClient) {
				m.getSubIssuesErr = errors.New(hostile("subissues"))
				m.getSubIssuesBatchErr = errors.New(hostile("subissues"))
			}),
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
	create := func(opts createOptions, setup func(*mockCreateClient)) func(*testing.T, *cobra.Command) error {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := sweepCreateClient()
			if setup != nil {
				setup(mock)
			}
			command := newCreateCommand()
			command.SetOut(cmd.OutOrStdout())
			command.SetErr(cmd.ErrOrStderr())
			return runCreateWithDeps(command, &opts, sweepCreateConfig(), mock, "owner", "repo")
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
			want: []string{"owner-", "label-", "status-", "priority-"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				path := filepath.Join(t.TempDir(), "issue.json")
				if err := os.WriteFile(path, []byte(`{"title":"From file"}`), 0o600); err != nil {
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

package cmd

// The partial-failure sweep (#1133). Each case runs a command through the
// function that takes its dependencies, with one step of its work failing: one
// of several targets, or a step after a write. The command must return an
// error.
//
// A command added to the root command needs a case here, or an entry in
// partialExemptions: TestPartialFailureSweep_ListsEveryCommand fails without
// one.
//
// A case covers one failing step. These other steps are best effort by design,
// warn and leave the exit code at 0, so no case fails them: a checksum refresh,
// view's project lookup, list's sub-issue counts, branch remove's unlink and
// label removal, and the repository link, labels and optional fields of init.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/ui"
	"github.com/spf13/cobra"
)

// errSweepStep is the failure a case injects.
var errSweepStep = errors.New("sweep step refused")

// partialCase is one run of one command with one step of its work failing.
type partialCase struct {
	command string // the command path below "gh pmu", as the command tree spells it
	variant string
	// cause is text the error must hold, so that a case cannot pass on an
	// unrelated error. Empty means errSweepStep's text.
	cause string
	// done, when set, is what the command completed before or beside the
	// failure: the error must be an api.PartialSuccessError naming each.
	done []string
	run  sweepRun
}

func TestPartialFailureSweep(t *testing.T) {
	for _, c := range partialCases() {
		t.Run(c.command+"/"+c.variant, func(t *testing.T) {
			_, err := captureSweep(t, c.run)
			if err == nil {
				t.Fatal("a step of the command's work failed, and it returned no error")
			}
			cause := c.cause
			if cause == "" {
				cause = errSweepStep.Error()
			}
			if !strings.Contains(err.Error(), cause) {
				t.Errorf("the error must report %q, got: %v", cause, err)
			}
			if len(c.done) > 0 && !api.IsPartialSuccess(err) {
				t.Errorf("work was done, so the error must be a PartialSuccessError, got: %v", err)
			}
			for _, done := range c.done {
				if !strings.Contains(err.Error(), done) {
					t.Errorf("the error must name %q as done, got: %v", done, err)
				}
			}
		})
	}
}

// partialExemptions names the commands the sweep does not run, each with the
// reason.
var partialExemptions = map[string]string{
	"accept":         "one write, the acceptance; the checksum refresh after it warns and is best effort",
	"board":          "reads only: every read is needed for the board, so a failed one fails the command",
	"branch current": "reads only",
	"branch list":    "reads only",
	"branch remove": "the steps after its write, unlinking the sub-issue and removing the 'assigned' label, " +
		"are best effort by design: each warns and the command succeeds",
	"branch reopen": "one write",
	"comment":       "one write",
	"field list":    "reads only",
	"filter":        "reads only",
	"label add":     "one write",
	"label delete":  "one write",
	"label list":    "reads only",
	"label update":  "one write",
	"list": "reads only; when the sub-issue counts of --has-sub-issues cannot be read, " +
		"the items are shown unfiltered with a warning, by design",
	"sub list": "reads only",
}

func TestPartialFailureSweep_ListsEveryCommand(t *testing.T) {
	swept := make(map[string]bool)
	for _, c := range partialCases() {
		swept[c.command] = true
	}
	var missing []string
	known := make(map[string]bool)
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
			// A command that only groups others does no work of its own.
			if !sub.Runnable() {
				continue
			}
			path := strings.TrimPrefix(sub.CommandPath(), c.Root().CommandPath()+" ")
			known[path] = true
			if !swept[path] && partialExemptions[path] == "" {
				missing = append(missing, path)
			}
		}
	}
	walk(NewRootCommand())

	if len(missing) > 0 {
		t.Errorf("no sweep case and no stated reason for: %s", strings.Join(missing, ", "))
	}
	for path := range swept {
		if !known[path] {
			t.Errorf("the sweep has a case for %q, which is not a command", path)
		}
	}
	for path, reason := range partialExemptions {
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

// partialCases lists every case of the sweep.
func partialCases() []partialCase {
	var cases []partialCase
	for _, group := range [][]partialCase{
		branchPartialCases(),
		closePartialCases(),
		configPartialCases(),
		createPartialCases(),
		editPartialCases(),
		fieldPartialCases(),
		historyPartialCases(),
		initPartialCases(),
		intakePartialCases(),
		labelPartialCases(),
		movePartialCases(),
		splitPartialCases(),
		statusPartialCases(),
		subPartialCases(),
		triagePartialCases(),
		viewPartialCases(),
	} {
		cases = append(cases, group...)
	}
	return cases
}

// ----------------------------------------------------------------------------
// branch
// ----------------------------------------------------------------------------

// sweepBranchRefusal is a branch client that fails the steps mockBranchClient
// cannot.
type sweepBranchRefusal struct {
	*mockBranchClient
	tagErr   error
	closeErr error
	// assigned answers the query for the issues carrying the 'assigned'
	// label, which mockBranchClient answers with its trackers.
	assigned    []api.Issue
	assignedErr error
	noStatus    bool // the Status field cannot be set
}

func (c sweepBranchRefusal) GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error) {
	if label == "assigned" {
		return c.assigned, c.assignedErr
	}
	return c.mockBranchClient.GetOpenIssuesByLabel(owner, repo, label)
}

func (c sweepBranchRefusal) SetProjectItemField(projectID, itemID, fieldName, value string) error {
	if c.noStatus && fieldName == "Status" {
		return errSweepStep
	}
	return c.mockBranchClient.SetProjectItemField(projectID, itemID, fieldName, value)
}

func (c sweepBranchRefusal) GitTag(tag, message string) error {
	if c.tagErr != nil {
		return c.tagErr
	}
	return c.mockBranchClient.GitTag(tag, message)
}

func (c sweepBranchRefusal) CloseIssue(issueID, reason string) error {
	if c.closeErr != nil {
		return c.closeErr
	}
	return c.mockBranchClient.CloseIssue(issueID, reason)
}

func branchPartialCases() []partialCase {
	branchConfig := func() *config.Config {
		cfg := testBranchConfig()
		cfg.Fields["branch"] = config.Field{Field: "Branch"}
		return cfg
	}
	start := func(fail func(*mockBranchClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := setupMockForBranch()
			fail(mock)
			return runBranchStartWithDeps(cmd, &branchStartOptions{branchName: "next"}, branchConfig(), mock)
		}
	}
	// active is one branch with one incomplete issue.
	active := func() *mockBranchClient {
		mock := setupMockForBranch()
		mock.openIssues = []api.Issue{{ID: "T1", Number: 9, Title: "Branch: v1"}}
		mock.issueByNumber = &api.Issue{ID: "I5", Number: 5, State: "OPEN"}
		mock.subIssues = []api.SubIssue{{ID: "I5", Number: 5, State: "OPEN"}}
		mock.projectItemID = "ITEM_5"
		return mock
	}
	closeBranch := func(client func() branchClient) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			return runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1", yes: true, tag: true}, branchConfig(), client())
		}
	}

	return []partialCase{
		{
			command: "branch start", variant: "failed tracker",
			done: []string{"created git branch next", "create the tracker issue"},
			run:  start(func(m *mockBranchClient) { m.createIssueErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed project lookup",
			done: []string{"created git branch next and tracker issue #100", "get the project"},
			run:  start(func(m *mockBranchClient) { m.getProjectErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed project add",
			done: []string{"created git branch next and tracker issue #100", "add the tracker to the project"},
			run:  start(func(m *mockBranchClient) { m.addToProjectErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed status",
			done: []string{"created git branch next and tracker issue #100 on the project", "set the status"},
			run:  start(func(m *mockBranchClient) { m.setFieldErr = errSweepStep }),
		},
		{
			command: "branch add", variant: "failed sub-issue link",
			done: []string{"set the Branch field of #5 to v1", "link #5"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				mock := active()
				mock.addSubIssueErr = errSweepStep
				return runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 5}, branchConfig(), mock)
			},
		},
		{
			command: "branch close", variant: "failed field writes",
			done: []string{"closed branch v1", "move #5 to backlog"},
			run: closeBranch(func() branchClient {
				mock := active()
				mock.setFieldErr = errSweepStep
				return mock
			}),
		},
		{
			command: "branch close", variant: "failed tracker close after half a move",
			done: []string{"updated 1 issue(s) in part", "move #5 to backlog", "close tracker issue #9"},
			run: closeBranch(func() branchClient {
				return sweepBranchRefusal{mockBranchClient: active(), closeErr: errSweepStep, noStatus: true}
			}),
		},
		{
			command: "branch close", variant: "failed tag after the moves",
			done: []string{"moved 1 issue(s) to backlog", "removed the 'assigned' label from 1 issue(s)", "create git tag"},
			run: closeBranch(func() branchClient {
				return sweepBranchRefusal{mockBranchClient: active(), tagErr: errSweepStep,
					assigned: []api.Issue{{ID: "I5", Number: 5}}}
			}),
		},
		{
			command: "branch close", variant: "failed tracker close",
			done: []string{"moved 1 issue(s) to backlog", "created tag v1", "close tracker issue #9"},
			run: closeBranch(func() branchClient {
				return sweepBranchRefusal{mockBranchClient: active(), closeErr: errSweepStep}
			}),
		},
		{
			command: "branch close", variant: "failed tracker close, nothing to move",
			done: []string{"created tag v1", "close tracker issue #9"},
			run: closeBranch(func() branchClient {
				mock := active()
				mock.subIssues = nil
				return sweepBranchRefusal{mockBranchClient: mock, closeErr: errSweepStep}
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// edit
// ----------------------------------------------------------------------------

// sweepEditLabel is an edit client that refuses one label.
type sweepEditLabel struct {
	*mockEditClient
	refuse string
}

func (c sweepEditLabel) AddLabelToIssue(owner, repo, issueID, labelName string) error {
	if labelName == c.refuse {
		return errSweepStep
	}
	return c.mockEditClient.AddLabelToIssue(owner, repo, issueID, labelName)
}

func (c sweepEditLabel) RemoveLabelFromIssue(owner, repo, issueID, labelName string) error {
	if labelName == c.refuse {
		return errSweepStep
	}
	return c.mockEditClient.RemoveLabelFromIssue(owner, repo, issueID, labelName)
}

func editPartialCases() []partialCase {
	edit := func(opts editOptions, refuse string, setup func(*mockEditClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := setupMockForEdit()
			if setup != nil {
				setup(mock)
			}
			run := opts
			run.issueNumber = 123
			return runEditWithDeps(cmd, &run, testEditConfig(), sweepEditLabel{mock, refuse}, "owner", "repo")
		}
	}
	refuseBody := func(m *mockEditClient) { m.updateBodyErr = errSweepStep }

	return []partialCase{
		{
			command: "edit", variant: "failed body after the title",
			done: []string{"updated issue #123: title", "update body"},
			run:  edit(editOptions{title: "New", body: "Text"}, "", refuseBody),
		},
		{
			command: "edit", variant: "unreadable body file after the title",
			cause: "failed to read body file",
			done:  []string{"updated issue #123: title"},
			run:   edit(editOptions{title: "New", bodyFile: "no-such-file.md"}, "", nil),
		},
		{
			command: "edit", variant: "empty body file after the title",
			cause: "produced empty content",
			done:  []string{"updated issue #123: title"},
			run: func(t *testing.T, cmd *cobra.Command) error {
				path := filepath.Join(t.TempDir(), "body.md")
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatalf("failed to write the body file: %v", err)
				}
				return edit(editOptions{title: "New", bodyFile: path}, "", nil)(t, cmd)
			},
		},
		{
			command: "edit", variant: "failed label after the body",
			done: []string{"updated issue #123: body", `add label "bug"`},
			run:  edit(editOptions{body: "Text", addLabels: []string{"bug"}}, "bug", nil),
		},
		{
			command: "edit", variant: "one of several labels failing",
			done: []string{"updated issue #123: 1 label(s) added", `add label "bug"`},
			run:  edit(editOptions{addLabels: []string{"docs", "bug"}}, "bug", nil),
		},
		{
			command: "edit", variant: "failed label removal after a label",
			done: []string{"updated issue #123: 1 label(s) added", `remove label "bug"`},
			run:  edit(editOptions{addLabels: []string{"docs"}, removeLabels: []string{"bug"}}, "bug", nil),
		},
		{
			command: "edit", variant: "one of several label removals failing",
			done: []string{"updated issue #123: 1 label(s) removed", `remove label "bug"`},
			run: edit(editOptions{removeLabels: []string{"docs", "bug"}}, "bug", func(m *mockEditClient) {
				m.issue.Labels = []api.Label{{Name: "docs"}, {Name: "bug"}}
			}),
		},
	}
}

// Adding a label an issue has, and removing one it lacks, succeed and change
// nothing, so edit names a label change only when it was one. The label "bug"
// is refused in every case.
func TestPartialFailureSweep_EditNamesOnlyLabelChanges(t *testing.T) {
	// As many labels as GetIssue reads: the issue may have more.
	var many []string
	for i := range 20 {
		many = append(many, fmt.Sprintf("label-%d", i))
	}
	cases := []struct {
		name string
		has  []string
		opts editOptions
		done string // empty: nothing was changed, so the error is plain
	}{
		{name: "removal of an absent label",
			opts: editOptions{removeLabels: []string{"docs", "bug"}}},
		{name: "removal of a carried label, spelled in another case", has: []string{"Docs", "bug"},
			opts: editOptions{removeLabels: []string{"docs", "bug"}},
			done: "1 label(s) removed"},
		{name: "addition of a carried label", has: []string{"Docs"},
			opts: editOptions{addLabels: []string{"docs", "bug"}}},
		{name: "one label added twice",
			opts: editOptions{addLabels: []string{"docs", "docs", "bug"}},
			done: "1 label(s) added"},
		{name: "removal of an absent label after the title",
			opts: editOptions{title: "New", removeLabels: []string{"docs", "bug"}},
			done: "title"},
		{name: "removal of a label that may be beyond those read", has: many,
			opts: editOptions{removeLabels: []string{"docs", "bug"}},
			done: "may have removed 1 label(s)"},
		{name: "addition of a label that may be beyond those read", has: many,
			opts: editOptions{addLabels: []string{"docs", "bug"}},
			done: "may have added 1 label(s)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := captureSweep(t, func(t *testing.T, cmd *cobra.Command) error {
				mock := setupMockForEdit()
				for _, name := range c.has {
					mock.issue.Labels = append(mock.issue.Labels, api.Label{Name: name})
				}
				run := c.opts
				run.issueNumber = 123
				return runEditWithDeps(cmd, &run, testEditConfig(), sweepEditLabel{mock, "bug"}, "owner", "repo")
			})
			if err == nil || !strings.Contains(err.Error(), errSweepStep.Error()) {
				t.Fatalf("expected the refused label to fail, got: %v", err)
			}
			if c.done == "" {
				if api.IsPartialSuccess(err) {
					t.Errorf("nothing was changed, so the error must be plain, got: %v", err)
				}
				return
			}
			want := "partial success: updated issue #123: " + c.done + ", but"
			if !api.IsPartialSuccess(err) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("expected %q, got: %v", want, err)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// move
// ----------------------------------------------------------------------------

func movePartialCases() []partialCase {
	move := func(opts moveOptions, args []string, setup func(*mockMoveClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := setupMockWithIssueAndBody(42, "Title", "Body", "item-42")
			if setup != nil {
				setup(mock)
			}
			run := opts
			return runMoveWithDeps(cmd, args, &run, gateMarkerMoveConfig(), mock)
		}
	}
	return []partialCase{
		{
			command: "move", variant: "dry run with an unresolved argument",
			cause: `parse "abc"`,
			done:  []string{"previewed 1 issue(s)"},
			run:   move(moveOptions{status: "in_progress", dryRun: true}, []string{"42", "abc"}, nil),
		},
		{
			command: "move", variant: "dry run with an issue outside the project",
			cause: "not in project",
			done:  []string{"previewed 1 issue(s)"},
			run:   move(moveOptions{status: "in_progress", dryRun: true}, []string{"42", "43"}, nil),
		},
		{
			command: "move", variant: "one unresolved argument",
			cause: `parse "abc"`,
			done:  []string{"updated 1 issue(s)"},
			run:   move(moveOptions{status: "in_progress", yes: true}, []string{"42", "abc"}, nil),
		},
		{
			command: "move", variant: "failed label after the field writes",
			done: []string{"updated 1 issue(s)", "add 'assigned' label to #42"},
			run: move(moveOptions{branch: "release/v1"}, []string{"42"}, func(m *mockMoveClient) {
				m.projectItems[0].Issue.ID = "issue-42"
				m.addLabelErr = errSweepStep
			}),
		},
	}
}

// A removal of the 'assigned' label succeeds whether or not the issue had it,
// so branch close names a removal only for an issue that carried the label. The
// one issue here is in the Parking Lot: the label is all the close can change
// before the tracker.
func TestPartialFailureSweep_BranchCloseNamesOnlyRemovedLabels(t *testing.T) {
	cases := []struct {
		name     string
		assigned []api.Issue
		lookup   error
		done     string // empty: nothing was changed, so the error is plain
	}{
		{name: "carried the label", assigned: []api.Issue{{ID: "I5", Number: 5}},
			done: "partial success: removed the 'assigned' label from 1 issue(s), but"},
		{name: "did not carry the label"},
		{name: "label lookup failed", lookup: errors.New("lookup refused"),
			done: "partial success: may have removed the 'assigned' label from 1 issue(s), but"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := captureSweep(t, func(t *testing.T, cmd *cobra.Command) error {
				mock := setupMockForBranch()
				mock.openIssues = []api.Issue{{ID: "T1", Number: 9, Title: "Branch: v1"}}
				mock.subIssues = []api.SubIssue{{ID: "I5", Number: 5, State: "OPEN"}}
				mock.projectItemID = "ITEM_5"
				mock.projectItemFieldValue = "Parking Lot"
				client := sweepBranchRefusal{mockBranchClient: mock, closeErr: errSweepStep,
					assigned: c.assigned, assignedErr: c.lookup}
				return runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1", yes: true}, testBranchConfig(), client)
			})
			if !errors.Is(err, errSweepStep) {
				t.Fatalf("expected the tracker close to fail, got: %v", err)
			}
			if c.done == "" {
				if api.IsPartialSuccess(err) || strings.Contains(err.Error(), "label") {
					t.Errorf("nothing was changed, so the error must be plain, got: %v", err)
				}
				return
			}
			if !api.IsPartialSuccess(err) || !strings.HasPrefix(err.Error(), c.done) {
				t.Errorf("expected %q, got: %v", c.done, err)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// close
// ----------------------------------------------------------------------------

func closePartialCases() []partialCase {
	closeIssue := func(updateStatus func() error, setup func(*mockCloseClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := newMockCloseClient()
			if setup != nil {
				setup(mock)
			}
			return runCloseWithDeps(cmd, mock, "owner", "repo", 42, "completed", "", updateStatus)
		}
	}
	return []partialCase{
		{
			command: "close", variant: "failed status update",
			done: []string{"closed issue #42", "move #42 to done"},
			run:  closeIssue(func() error { return errSweepStep }, nil),
		},
		{
			// A failed close is a plain error that names the move, by design
			// (#980).
			command: "close", variant: "failed close after the status update",
			run: closeIssue(func() error { return nil }, func(m *mockCloseClient) {
				m.closeIssueErr = errSweepStep
			}),
		},
	}
}

// ----------------------------------------------------------------------------
// config verify
// ----------------------------------------------------------------------------

func configPartialCases() []partialCase {
	plain := func(marker string) string { return marker }
	return []partialCase{{
		// The option is added before the board is read again.
		command: "config verify", variant: "failed read after a fix",
		run: sweepVerify(configVerifyOptions{fix: true}, plain, nil, func(c *fakeConfigFixClient) {
			c.fieldsErr, c.fieldsErrOnCall = errSweepStep, 2
		}),
	}}
}

// ----------------------------------------------------------------------------
// create
// ----------------------------------------------------------------------------

func createPartialCases() []partialCase {
	return []partialCase{{
		command: "create", variant: "failed field write",
		done: []string{"created issue #42", "set status"},
		run: func(t *testing.T, cmd *cobra.Command) error {
			mock := newMockCreateClient()
			mock.setProjectItemFieldErr = errSweepStep
			return runCreateWithDeps(sweepOn(newCreateCommand(), cmd), &createOptions{title: "Title", status: "ready"},
				baseConfig(), mock, "owner", "repo")
		},
	}}
}

// ----------------------------------------------------------------------------
// field create
// ----------------------------------------------------------------------------

func fieldPartialCases() []partialCase {
	return []partialCase{{
		// There is no config file to record the created field in.
		command: "field create", variant: "failed config update",
		cause: "update .gh-pmu.json metadata",
		done:  []string{`created field "Estimate"`},
		run: func(t *testing.T, cmd *cobra.Command) error {
			chdirTemp(t, t.TempDir())
			mock := &mockFieldClient{
				project:      &api.Project{ID: "PVT_1"},
				createdField: &api.ProjectField{ID: "F2", Name: "Estimate", DataType: "TEXT"},
			}
			return runFieldCreateWithDeps(cmd, "Estimate", &fieldCreateOptions{fieldType: "text", yes: true}, baseConfig(), mock)
		},
	}}
}

// ----------------------------------------------------------------------------
// history
// ----------------------------------------------------------------------------

func historyPartialCases() []partialCase {
	return []partialCase{{
		command: "history", variant: "failed comments",
		done: []string{"showed 1 commits"},
		run:  sweepHistory(historyOptions{}, "src/file.txt", errSweepStep),
	}}
}

// ----------------------------------------------------------------------------
// init
// ----------------------------------------------------------------------------

func initPartialCases() []partialCase {
	return []partialCase{{
		command: "init", variant: "failed field refetch after the project is created",
		done: []string{"created project #9"},
		run: sweepInit(initOptions{sourceProject: 5}, func(t *testing.T, c *sweepInitClient) {
			c.getFieldsResult = sweepInitFields(t)
			c.refetchFieldsErr = errSweepStep
		}),
	}}
}

// ----------------------------------------------------------------------------
// intake
// ----------------------------------------------------------------------------

func intakePartialCases() []partialCase {
	plain := func(marker string) string { return marker }
	return []partialCase{{
		command: "intake", variant: "one of two issues not added",
		done: []string{"added 1 issue(s) to project", "add #2"},
		run: sweepIntake(intakeOptions{}, "status:x", plain, func(m *mockIntakeClient) {
			m.repositoryIssues = append(m.repositoryIssues, api.Issue{ID: "I2", Number: 2, Title: "Two", State: "OPEN"})
			m.addFailures = map[string]string{"I2": errSweepStep.Error()}
		}),
	}}
}

// ----------------------------------------------------------------------------
// label sync
// ----------------------------------------------------------------------------

func labelPartialCases() []partialCase {
	return []partialCase{{
		command: "label sync", variant: "one of several labels not created",
		done: []string{"synced 1 label(s)", "create two label"},
		run: func(t *testing.T, cmd *cobra.Command) error {
			mock := newMockLabelClient()
			mock.createErrFor = map[string]error{"two": errSweepStep}
			return SyncLabels(cmd.OutOrStdout(), ui.New(cmd.OutOrStdout()), mock, "owner", "repo",
				[]defaults.LabelDef{{Name: "one"}, {Name: "two"}}, false, false)
		},
	}}
}

// ----------------------------------------------------------------------------
// split
// ----------------------------------------------------------------------------

func splitPartialCases() []partialCase {
	split := func(setup func(*mockSplitClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := newMockSplitClient()
			setup(mock)
			return runSplitWithDeps(sweepOn(newSplitCommand(), cmd), []string{"42"}, &splitOptions{from: "body"}, mock, "owner", "repo", 42)
		}
	}
	return []partialCase{
		{
			command: "split", variant: "one of several issues not created",
			done: []string{"created 1 sub-issue(s) under #42", `create sub-issue "Task 2"`},
			run: split(func(m *mockSplitClient) {
				m.createErrFor = map[string]error{"Task 2": errSweepStep}
			}),
		},
		{
			command: "split", variant: "failed link after the create",
			done: []string{"created 2 sub-issue(s) under #42", "link #100 to #42"},
			run:  split(func(m *mockSplitClient) { m.addSubIssueErr = errSweepStep }),
		},
	}
}

// ----------------------------------------------------------------------------
// status
// ----------------------------------------------------------------------------

func statusPartialCases() []partialCase {
	return []partialCase{{
		// The options are written before the config, whose directory is missing.
		// The error is plain and names the write.
		command: "status", variant: "failed config save after the field update",
		cause: "status field updated but .gh-pmu.json could not be saved",
		run: func(t *testing.T, cmd *cobra.Command) error {
			cfg := baseConfig()
			cfg.Fields = map[string]config.Field{"status": {Field: "Status"}}
			mock := &mockStatusClient{fields: []api.ProjectField{{ID: "F1", Name: "Status", DataType: "SINGLE_SELECT"}}}
			return runStatusUpdateWithDeps(cmd, cfg, filepath.Join(t.TempDir(), "missing"), mock)
		},
	}}
}

// ----------------------------------------------------------------------------
// sub
// ----------------------------------------------------------------------------

func subPartialCases() []partialCase {
	unresolved := sweepSubClient{getErr: map[int]error{16: errSweepStep}}
	create := subCreateOptions{title: "Title", project: "7"}
	return []partialCase{
		{
			// The error is plain and counts the failures; the lines printed
			// before it say which were linked.
			command: "sub add", variant: "one of several unresolved",
			cause: "1 of 2 links failed",
			run:   sweepSubAdd(unresolved, "10", "15", "16"),
		},
		{
			// As for sub add.
			command: "sub remove", variant: "one of several unresolved",
			cause: "1 of 2 removals failed",
			run:   sweepSubRemove(unresolved, "10", "15", "16"),
		},
		{
			command: "sub create", variant: "failed project add",
			done: []string{"created sub-issue #13", "add to project 7"},
			run:  sweepSubCreate(create, sweepSubClient{itemErr: errSweepStep}),
		},
		{
			// The error is plain and names the issue that was created.
			command: "sub create", variant: "failed link",
			cause: "issue #13 created but failed to link as sub-issue",
			run:   sweepSubCreate(create, sweepSubClient{addErr: errSweepStep}),
		},
	}
}

// ----------------------------------------------------------------------------
// triage
// ----------------------------------------------------------------------------

// sweepRepoSearch is a triage client whose search of one repository fails.
type sweepRepoSearch struct {
	*mockTriageClient
	failRepo string
}

func (c sweepRepoSearch) SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error) {
	if repo == c.failRepo {
		return nil, errSweepStep
	}
	return c.mockTriageClient.SearchRepositoryIssues(owner, repo, filters, limit)
}

// sweepTriageRun runs triage over two repositories. The query has a label, so
// the repository listing cannot stand in for a failed search.
func sweepTriageRun(opts triageOptions, args []string, failRepo string, setup func(*mockTriageClient)) sweepRun {
	return func(t *testing.T, cmd *cobra.Command) error {
		cfg := &config.Config{
			Project:      config.Project{Owner: "owner", Number: 1},
			Repositories: []string{"owner/one", "owner/two"},
			Triage: map[string]config.Triage{"mine": {
				Query: "is:open label:bug",
				Apply: config.TriageApply{Labels: []string{"triaged"}},
			}},
		}
		mock := &mockTriageClient{
			project:            &api.Project{ID: "PVT_1"},
			addToProjectItemID: "item-1",
			issues:             []api.Issue{{ID: "I1", Number: 1, Title: "Title", State: "OPEN", Labels: []api.Label{{Name: "bug"}}}},
		}
		if setup != nil {
			setup(mock)
		}
		run := opts
		return runTriageWithDeps(sweepOn(newTriageCommand(), cmd), args, &run, cfg, sweepRepoSearch{mock, failRepo})
	}
}

func triagePartialCases() []partialCase {
	mine := []string{"mine"}
	adHoc := triageOptions{query: "is:open label:bug", apply: "status:backlog"}
	adHocDryRun := adHoc
	adHocDryRun.dryRun = true
	noMatch := func(m *mockTriageClient) { m.issues = nil }
	refuseLabel := func(m *mockTriageClient) { m.addLabelError = errSweepStep }

	return []partialCase{
		{
			command: "triage", variant: "failed search of one repository",
			cause: "search owner/two",
			done:  []string{"triaged 1 issue(s)"},
			run:   sweepTriageRun(triageOptions{}, mine, "two", nil),
		},
		{
			command: "triage", variant: "failed search, ad-hoc",
			cause: "search owner/two",
			done:  []string{"triaged 1 issue(s)"},
			run:   sweepTriageRun(adHoc, nil, "two", nil),
		},
		{
			command: "triage", variant: "failed search, dry run",
			cause: "search owner/two",
			done:  []string{"searched 1 of 2 repositories"},
			run:   sweepTriageRun(triageOptions{dryRun: true}, mine, "two", nil),
		},
		{
			command: "triage", variant: "failed search, ad-hoc dry run",
			cause: "search owner/two",
			done:  []string{"searched 1 of 2 repositories"},
			run:   sweepTriageRun(adHocDryRun, nil, "two", nil),
		},
		{
			command: "triage", variant: "failed search, no match",
			cause: "search owner/two",
			done:  []string{"searched 1 of 2 repositories"},
			run:   sweepTriageRun(triageOptions{}, mine, "two", noMatch),
		},
		{
			command: "triage", variant: "failed search, ad-hoc with no match",
			cause: "search owner/two",
			done:  []string{"searched 1 of 2 repositories"},
			run:   sweepTriageRun(adHoc, nil, "two", noMatch),
		},
		{
			// A query of state alone falls back to listing the repository.
			command: "triage", variant: "failed search and listing of one repository",
			cause: "search owner/two",
			done:  []string{"triaged 1 issue(s)"},
			run: sweepTriageRun(triageOptions{query: "is:open", apply: "status:backlog"}, nil, "two",
				func(m *mockTriageClient) { m.issuesError = errSweepStep }),
		},
		{
			command: "triage", variant: "failed label",
			done: []string{"triaged 2 issue(s)"},
			run:  sweepTriageRun(triageOptions{}, mine, "", refuseLabel),
		},
	}
}

// Every --json document of a run that failed a step no issue failed on says
// "partial", as the exit code does (#1004).
func TestPartialFailureSweep_TriageJSONStatus(t *testing.T) {
	mine := []string{"mine"}
	adHoc := triageOptions{json: true, query: "is:open label:bug", apply: "status:backlog"}
	adHocDryRun := adHoc
	adHocDryRun.dryRun = true
	noMatch := func(m *mockTriageClient) { m.issues = nil }
	cases := map[string]sweepRun{
		"failed label": sweepTriageRun(triageOptions{json: true}, mine, "",
			func(m *mockTriageClient) { m.addLabelError = errSweepStep }),
		"failed search":                       sweepTriageRun(triageOptions{json: true}, mine, "two", nil),
		"failed search, no match":             sweepTriageRun(triageOptions{json: true}, mine, "two", noMatch),
		"failed search, dry run":              sweepTriageRun(triageOptions{json: true, dryRun: true}, mine, "two", nil),
		"failed search, ad-hoc with no match": sweepTriageRun(adHoc, nil, "two", noMatch),
		"failed search, ad-hoc dry run":       sweepTriageRun(adHocDryRun, nil, "two", nil),
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			streams, err := captureSweep(t, run)
			if !api.IsPartialSuccess(err) {
				t.Fatalf("expected a PartialSuccessError, got: %v", err)
			}
			if out := streams["the command's writer"]; !strings.Contains(out, `"status": "partial"`) {
				t.Errorf("expected the status partial, got: %s", out)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// view
// ----------------------------------------------------------------------------

func viewPartialCases() []partialCase {
	view := func(args []string, setup func(*mockViewClient)) sweepRun {
		return func(t *testing.T, cmd *cobra.Command) error {
			mock := &mockViewClient{issues: map[int]*api.Issue{
				1: {Number: 1, Title: "One"}, 2: {Number: 2, Title: "Two"},
			}}
			if setup != nil {
				setup(mock)
			}
			return runViewWithConfig(cmd, args, &viewOptions{}, baseConfig(), func() (viewProjectClient, error) {
				return sweepViewClient{mockViewClient: mock}, nil
			})
		}
	}
	return []partialCase{
		{
			command: "view", variant: "unparsable argument",
			cause: `parse "abc"`,
			done:  []string{"showed 1 of 2 issues"},
			run:   view([]string{"1", "abc"}, nil),
		},
		{
			command: "view", variant: "one of several failing to load",
			done: []string{"showed 1 of 2 issues"},
			run: view([]string{"1", "2"}, func(m *mockViewClient) {
				m.issueErrors = map[int]error{2: errSweepStep}
			}),
		},
	}
}

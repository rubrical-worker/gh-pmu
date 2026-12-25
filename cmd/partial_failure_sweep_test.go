package cmd

// The partial-failure sweep (#1133). Each case runs a command through the
// function that takes its dependencies, with one step of its work failing: one
// of several targets, or a step after a write. The command must return an
// error.

import (
	"errors"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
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

// partialCases lists every case of the sweep.
func partialCases() []partialCase {
	var cases []partialCase
	for _, group := range [][]partialCase{
		branchPartialCases(),
		editPartialCases(),
		movePartialCases(),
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
			run: start(func(m *mockBranchClient) { m.createIssueErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed project lookup",
			run: start(func(m *mockBranchClient) { m.getProjectErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed project add",
			run: start(func(m *mockBranchClient) { m.addToProjectErr = errSweepStep }),
		},
		{
			command: "branch start", variant: "failed status",
			run: start(func(m *mockBranchClient) { m.setFieldErr = errSweepStep }),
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
			command: "branch close", variant: "failed tag after the moves",
			done: []string{"moved 1 issue(s) to backlog", "removed the 'assigned' label from 1 issue(s)", "create git tag"},
			run: closeBranch(func() branchClient {
				return sweepBranchRefusal{mockBranchClient: active(), tagErr: errSweepStep}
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
			run:  edit(editOptions{removeLabels: []string{"docs", "bug"}}, "bug", nil),
		},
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
			command: "triage", variant: "failed label",
			done: []string{"triaged 2 issue(s)"},
			run:  sweepTriageRun(triageOptions{}, mine, "", refuseLabel),
		},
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

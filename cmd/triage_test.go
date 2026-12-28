package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

func TestSearchIssuesForTriage_AllReposFail_ReturnsError(t *testing.T) {
	// #871 finding 1: when every targeted repo fails, the function must return an
	// error rather than an empty result with nil error.
	mock := &mockTriageClient{
		searchIssuesError: fmt.Errorf("search unavailable"),
		issuesError:       fmt.Errorf("api unavailable"),
	}
	cfg := &config.Config{Repositories: []string{"o/r1", "o/r2"}}

	_, err := searchIssuesForTriage(mock, cfg, "is:open", "")
	if err == nil {
		t.Fatal("expected error when all targeted repos fail, got nil")
	}
}

func TestSearchIssuesForTriage_Succeeds_NoError(t *testing.T) {
	mock := &mockTriageClient{issues: []api.Issue{{Number: 1, State: "OPEN"}}}
	cfg := &config.Config{Repositories: []string{"o/r"}}

	if _, err := searchIssuesForTriage(mock, cfg, "is:open", ""); err != nil {
		t.Fatalf("unexpected error when a repo succeeds: %v", err)
	}
}

func TestApplyTriageRules_LabelFailureWarnsButDoesNotFail(t *testing.T) {
	// #871 finding 2: an AddLabelToIssue failure (after retries) must emit a stderr
	// warning ("Log but don't fail" previously logged nothing) yet not abort triage.
	mock := &mockTriageClient{
		addToProjectItemID: "item-1",
		addLabelError:      fmt.Errorf("label API failure"),
	}
	cfg := &config.Config{}
	project := &api.Project{ID: "proj-1"}
	issue := &api.Issue{ID: "i1", Number: 5, Repository: api.Repository{Owner: "o", Name: "r"}}
	tc := &config.Triage{Apply: config.TriageApply{Labels: []string{"bug"}}}

	oldErr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	err := applyTriageRules(mock, cfg, project, issue, tc)
	_ = w.Close()
	os.Stderr = oldErr
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("applyTriageRules must not fail on a label error, got: %v", err)
	}
	if !strings.Contains(strings.ToLower(buf.String()), "label") {
		t.Errorf("expected a stderr warning naming the failed label operation, got: %q", buf.String())
	}
}

// mockTriageClient implements triageClient interface for testing
type mockTriageClient struct {
	issues       []api.Issue
	searchIssues []api.Issue
	// searchFunc, when set, answers SearchRepositoryIssues from the filters it
	// was given, so a test can stand in for the Search API applying them.
	searchFunc         func(filters api.SearchFilters) []api.Issue
	issuesError        error
	searchIssuesError  error
	project            *api.Project
	projectError       error
	addToProjectItemID string
	addToProjectError  error
	addToProjectErrFor map[string]error // issueID -> error, for per-issue failures
	addLabelError      error
	setFieldError      error
	getIssuesCalled    bool
	searchIssuesCalled bool
	lastState          string
	lastSearchFilters  api.SearchFilters
	getProjectCalled   bool
	addToProjectCalled bool
	addLabelCalls      []string
	setFieldCalls      []struct{ field, value string }
	// projectFields is the project's fields. When nil, the project takes any
	// value for a status or priority field under either spelling of its name.
	projectFields    []api.ProjectField
	projectFieldsErr error
}

func (m *mockTriageClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	if m.projectFieldsErr != nil {
		return nil, m.projectFieldsErr
	}
	if m.projectFields != nil {
		return m.projectFields, nil
	}
	return anyValueFields("Status", "status", "Priority", "priority"), nil
}

// anyValueFields is project fields that accept every value.
func anyValueFields(names ...string) []api.ProjectField {
	fields := make([]api.ProjectField, 0, len(names))
	for _, name := range names {
		fields = append(fields, api.ProjectField{ID: "F_" + name, Name: name, DataType: "TEXT"})
	}
	return fields
}

func (m *mockTriageClient) GetRepositoryIssues(owner, repo, state string) ([]api.Issue, error) {
	m.getIssuesCalled = true
	m.lastState = state
	return m.issues, m.issuesError
}

func (m *mockTriageClient) SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error) {
	m.searchIssuesCalled = true
	m.lastSearchFilters = filters
	if m.searchIssuesError != nil {
		return nil, m.searchIssuesError
	}
	if m.searchFunc != nil {
		return m.searchFunc(filters), nil
	}
	// Return searchIssues if set, otherwise fall back to issues
	if m.searchIssues != nil {
		return m.searchIssues, nil
	}
	return m.issues, nil
}

func (m *mockTriageClient) GetProject(owner string, number int) (*api.Project, error) {
	m.getProjectCalled = true
	return m.project, m.projectError
}

func (m *mockTriageClient) AddIssueToProject(projectID, issueID string) (string, error) {
	m.addToProjectCalled = true
	if err, ok := m.addToProjectErrFor[issueID]; ok {
		return "", err
	}
	return m.addToProjectItemID, m.addToProjectError
}

func (m *mockTriageClient) AddLabelToIssue(owner, repo, issueID, labelName string) error {
	m.addLabelCalls = append(m.addLabelCalls, labelName)
	return m.addLabelError
}

func (m *mockTriageClient) SetProjectItemField(projectID, itemID, fieldName, value string) error {
	m.setFieldCalls = append(m.setFieldCalls, struct{ field, value string }{fieldName, value})
	return m.setFieldError
}

func TestTriageCommand(t *testing.T) {
	t.Run("has correct command structure", func(t *testing.T) {
		cmd := newTriageCommand()

		if cmd.Use != "triage [config-name]" {
			t.Errorf("expected Use to be 'triage [config-name]', got %s", cmd.Use)
		}

		if cmd.Short == "" {
			t.Error("expected Short description to be set")
		}
	})

	t.Run("has required flags", func(t *testing.T) {
		cmd := newTriageCommand()

		// Check --dry-run flag
		dryRunFlag := cmd.Flags().Lookup("dry-run")
		if dryRunFlag == nil {
			t.Error("expected --dry-run flag")
		}

		// Verify --interactive flag was removed
		interactiveFlag := cmd.Flags().Lookup("interactive")
		if interactiveFlag != nil {
			t.Error("--interactive flag should have been removed")
		}

		// Check --json flag
		jsonFlag := cmd.Flags().Lookup("json")
		if jsonFlag == nil {
			t.Error("expected --json flag")
		}

		// Check --list flag
		listFlag := cmd.Flags().Lookup("list")
		if listFlag == nil {
			t.Error("expected --list flag")
		}

		// Check --repo flag
		repoFlag := cmd.Flags().Lookup("repo")
		if repoFlag == nil {
			t.Fatal("expected --repo flag")
		}
		if repoFlag.Shorthand != "R" {
			t.Errorf("expected --repo shorthand to be 'R', got %q", repoFlag.Shorthand)
		}

		// Check --query flag
		queryFlag := cmd.Flags().Lookup("query")
		if queryFlag == nil {
			t.Fatal("expected --query flag")
		}
		if queryFlag.Shorthand != "q" {
			t.Errorf("expected --query shorthand to be 'q', got %q", queryFlag.Shorthand)
		}

		// Check --apply flag
		applyFlag := cmd.Flags().Lookup("apply")
		if applyFlag == nil {
			t.Fatal("expected --apply flag")
		}
		if applyFlag.Shorthand != "a" {
			t.Errorf("expected --apply shorthand to be 'a', got %q", applyFlag.Shorthand)
		}
	})

	t.Run("command is registered in root", func(t *testing.T) {
		root := NewRootCommand()
		buf := new(bytes.Buffer)
		root.SetOut(buf)
		root.SetArgs([]string{"triage", "--help"})
		err := root.Execute()
		if err != nil {
			t.Errorf("triage command not registered: %v", err)
		}
	})
}

func TestParseTriageApplyFields(t *testing.T) {
	t.Run("parses single field", func(t *testing.T) {
		result, err := parseTriageApplyFields("status:backlog")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(result) != 1 {
			t.Errorf("Expected 1 field, got %d", len(result))
		}
		if result["status"] != "backlog" {
			t.Errorf("Expected status=backlog, got %s", result["status"])
		}
	})

	t.Run("parses multiple fields", func(t *testing.T) {
		result, err := parseTriageApplyFields("status:backlog,priority:p1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(result) != 2 {
			t.Errorf("Expected 2 fields, got %d", len(result))
		}
		if result["status"] != "backlog" {
			t.Errorf("Expected status=backlog, got %s", result["status"])
		}
		if result["priority"] != "p1" {
			t.Errorf("Expected priority=p1, got %s", result["priority"])
		}
	})

	t.Run("handles empty string", func(t *testing.T) {
		result, err := parseTriageApplyFields("")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(result) != 0 {
			t.Errorf("Expected 0 fields, got %d", len(result))
		}
	})

	t.Run("handles whitespace", func(t *testing.T) {
		result, err := parseTriageApplyFields(" status : backlog , priority : p1 ")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result["status"] != "backlog" {
			t.Errorf("Expected status=backlog, got %s", result["status"])
		}
		if result["priority"] != "p1" {
			t.Errorf("Expected priority=p1, got %s", result["priority"])
		}
	})

	t.Run("refuses invalid pairs", func(t *testing.T) {
		if _, err := parseTriageApplyFields("status:backlog,invalid,priority:p1"); err == nil {
			t.Error("Expected an error for a pair without a colon")
		}
	})
}

// #1158: a field update triage could not write, whether from --apply or from a
// triage config, is refused before anything is written.
func TestRunTriageWithDeps_RefusedApplyWritesNothing(t *testing.T) {
	cases := map[string]struct {
		apply       string            // ad-hoc --apply
		configApply map[string]string // fields of the named config
		want        string
	}{
		"equals instead of colon": {apply: "status=done", want: `invalid --apply pair "status=done"`},
		"no value":                {apply: "priority", want: `invalid --apply pair "priority"`},
		"empty value":             {apply: "status:", want: `invalid --apply pair "status:"`},
		"empty key":               {apply: "status:done,:p1", want: `invalid --apply pair ":p1"`},
		"unknown field":           {apply: "Nope:1", want: `field "Nope" not found in project`},
		"unknown option":          {apply: "status:nosuch", want: `option "nosuch" not found for field "Status"`},
		"unknown option in config": {
			configApply: map[string]string{"status": "nosuch"},
			want:        `option "nosuch" not found for field "Status"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mock := &mockTriageClient{
				project:            &api.Project{ID: "proj-1"},
				issues:             []api.Issue{{ID: "i1", Number: 1, Title: "One", State: "OPEN"}},
				addToProjectItemID: "item-1",
				projectFields: []api.ProjectField{
					{ID: "f1", Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{ID: "o1", Name: "done"}}},
				},
			}
			cfg := &config.Config{
				Project:      config.Project{Owner: "owner", Number: 1},
				Repositories: []string{"owner/repo"},
				Fields:       map[string]config.Field{"status": {Field: "Status"}},
				Triage: map[string]config.Triage{"mine": {
					Query: "is:open",
					Apply: config.TriageApply{Labels: []string{"triaged"}, Fields: tc.configApply},
				}},
			}
			opts, args := &triageOptions{}, []string{"mine"}
			if tc.apply != "" {
				opts, args = &triageOptions{query: "is:open", apply: tc.apply}, nil
			}
			cmd := newTriageCommand()
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(new(bytes.Buffer))

			err := runTriageWithDeps(cmd, args, opts, cfg, mock)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if mock.addToProjectCalled || len(mock.addLabelCalls) != 0 || len(mock.setFieldCalls) != 0 {
				t.Errorf("writes were made: added=%v labels=%v fields=%v", mock.addToProjectCalled, mock.addLabelCalls, mock.setFieldCalls)
			}
		})
	}
}

// #1158: a config name brings its own query and actions, so --apply or --query
// beside it is refused rather than one of the two being ignored.
func TestRunTriageWithDeps_ConflictingSourcesError(t *testing.T) {
	cases := map[string]struct {
		opts triageOptions
		want string
	}{
		"apply with a config name": {triageOptions{apply: "status:done"}, "cannot use --apply with a triage config name"},
		"config name with query":   {triageOptions{query: "is:open"}, "cannot use --query with a triage config name"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mock := &mockTriageClient{
				project:            &api.Project{ID: "proj-1"},
				issues:             []api.Issue{{ID: "i1", Number: 1, Title: "One", State: "OPEN"}},
				addToProjectItemID: "item-1",
			}
			cfg := &config.Config{
				Project:      config.Project{Owner: "owner", Number: 1},
				Repositories: []string{"owner/repo"},
				Triage: map[string]config.Triage{"mine": {
					Query: "is:open",
					Apply: config.TriageApply{Labels: []string{"triaged"}},
				}},
			}
			cmd := newTriageCommand()
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(new(bytes.Buffer))
			opts := tc.opts

			err := runTriageWithDeps(cmd, []string{"mine"}, &opts, cfg, mock)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if mock.addToProjectCalled || len(mock.addLabelCalls) != 0 || len(mock.setFieldCalls) != 0 {
				t.Errorf("writes were made: added=%v labels=%v fields=%v", mock.addToProjectCalled, mock.addLabelCalls, mock.setFieldCalls)
			}
		})
	}
}

// #1158: fields that cannot be fetched cannot be checked, so nothing is
// written.
func TestRunTriageWithDeps_ProjectFieldsErrorWritesNothing(t *testing.T) {
	mock := &mockTriageClient{
		project:          &api.Project{ID: "proj-1"},
		issues:           []api.Issue{{ID: "i1", Number: 1, Title: "One", State: "OPEN"}},
		projectFieldsErr: errors.New("fields unavailable"),
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "owner", Number: 1},
		Repositories: []string{"owner/repo"},
	}
	cmd := newTriageCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runTriageWithDeps(cmd, nil, &triageOptions{query: "is:open", apply: "status:done"}, cfg, mock)

	if err == nil || !strings.Contains(err.Error(), "failed to get project fields: fields unavailable") {
		t.Errorf("error = %v, want the project fields failure", err)
	}
	if mock.addToProjectCalled || len(mock.setFieldCalls) != 0 {
		t.Errorf("writes were made: added=%v fields=%v", mock.addToProjectCalled, mock.setFieldCalls)
	}
}

// #1158: a triage config that clears a date field with an empty value still
// runs.
func TestRunTriageWithDeps_ConfigEmptyDateClearsField(t *testing.T) {
	mock := &mockTriageClient{
		project:            &api.Project{ID: "proj-1"},
		issues:             []api.Issue{{ID: "i1", Number: 1, Title: "One", State: "OPEN"}},
		addToProjectItemID: "item-1",
		projectFields:      []api.ProjectField{{ID: "f1", Name: "due", DataType: "DATE"}},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "owner", Number: 1},
		Repositories: []string{"owner/repo"},
		Triage: map[string]config.Triage{"mine": {
			Query: "is:open",
			Apply: config.TriageApply{Fields: map[string]string{"due": ""}},
		}},
	}
	cmd := newTriageCommand()
	cmd.SetOut(new(bytes.Buffer))

	if err := runTriageWithDeps(cmd, []string{"mine"}, &triageOptions{}, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mock.setFieldCalls) != 1 || mock.setFieldCalls[0].field != "due" || mock.setFieldCalls[0].value != "" {
		t.Errorf("field writes = %v, want due cleared", mock.setFieldCalls)
	}
}

func TestMatchesTriageQuery(t *testing.T) {
	tests := []struct {
		name   string
		issue  api.Issue
		query  string
		expect bool
	}{
		{
			name: "label exclusion - issue has excluded label",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{{Name: "bug"}},
			},
			query:  "-label:bug",
			expect: false,
		},
		{
			name: "label exclusion - issue does not have excluded label",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{{Name: "enhancement"}},
			},
			query:  "-label:bug",
			expect: true,
		},
		{
			name: "label inclusion - issue has required label",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{{Name: "enhancement"}},
			},
			query:  "label:enhancement",
			expect: true,
		},
		{
			name: "label inclusion - issue missing required label",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{{Name: "bug"}},
			},
			query:  "label:enhancement",
			expect: false,
		},
		{
			name: "state filter - is:open matches OPEN issue",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{},
			},
			query:  "is:open",
			expect: true,
		},
		{
			name: "state filter - is:open does not match CLOSED issue",
			issue: api.Issue{
				State:  "CLOSED",
				Labels: []api.Label{},
			},
			query:  "is:open",
			expect: false,
		},
		{
			name: "state filter - is:closed matches CLOSED issue",
			issue: api.Issue{
				State:  "CLOSED",
				Labels: []api.Label{},
			},
			query:  "is:closed",
			expect: true,
		},
		{
			name: "combined query - label and state",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{{Name: "triaged"}},
			},
			query:  "is:open -label:triaged",
			expect: false,
		},
		{
			name: "no labels - empty labels slice",
			issue: api.Issue{
				State:  "OPEN",
				Labels: []api.Label{},
			},
			query:  "-label:bug",
			expect: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := matchesTriageQuery(tt.issue, tt.query)
			if result != tt.expect {
				t.Errorf("matchesTriageQuery() = %v, want %v for query %q", result, tt.expect, tt.query)
			}
		})
	}
}

func TestDescribeActions(t *testing.T) {
	tests := []struct {
		name   string
		triage config.Triage
		expect string
	}{
		{
			name: "labels only",
			triage: config.Triage{
				Apply: config.TriageApply{
					Labels: []string{"triaged", "bug"},
				},
			},
			expect: "labels: triaged, bug",
		},
		{
			name: "fields only",
			triage: config.Triage{
				Apply: config.TriageApply{
					Fields: map[string]string{"priority": "p1"},
				},
			},
			expect: "priority: p1",
		},
		{
			name: "labels and fields combined",
			triage: config.Triage{
				Apply: config.TriageApply{
					Labels: []string{"triaged"},
					Fields: map[string]string{"priority": "p1"},
				},
			},
			expect: "labels: triaged; priority: p1",
		},
		{
			name:   "empty - no actions",
			triage: config.Triage{},
			expect: "none",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := describeActions(&tt.triage)
			if result != tt.expect {
				t.Errorf("describeActions() = %q, want %q", result, tt.expect)
			}
		})
	}
}

func TestDescribeTriageActions(t *testing.T) {
	tests := []struct {
		name     string
		cfg      *config.Config
		triage   config.Triage
		contains []string
	}{
		{
			name: "shows labels to add",
			cfg:  &config.Config{},
			triage: config.Triage{
				Apply: config.TriageApply{
					Labels: []string{"triaged", "bug"},
				},
			},
			contains: []string{"Add labels:", "triaged, bug"},
		},
		{
			name: "shows fields to set",
			cfg: &config.Config{
				Fields: map[string]config.Field{
					"priority": {Field: "Priority", Values: map[string]string{"p1": "P1"}},
				},
			},
			triage: config.Triage{
				Apply: config.TriageApply{
					Fields: map[string]string{"priority": "p1"},
				},
			},
			contains: []string{"Set priority:"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := new(bytes.Buffer)
			cmd := newTriageCommand()
			cmd.SetOut(buf)

			describeTriageActions(cmd, tt.cfg, &tt.triage)

			output := buf.String()
			for _, substr := range tt.contains {
				if !bytes.Contains([]byte(output), []byte(substr)) {
					t.Errorf("output should contain %q, got:\n%s", substr, output)
				}
			}
		})
	}
}

// severalTriageFields is a triage rule with enough fields that an order taken
// from map iteration shows.
func severalTriageFields() *config.Triage {
	return &config.Triage{Apply: config.TriageApply{Fields: map[string]string{
		"status":    "Ready",
		"priority":  "P1",
		"size":      "M",
		"area":      "CLI",
		"team":      "Core",
		"iteration": "Now",
	}}}
}

// Which fields are written before a failure, and how they are listed and
// described, must not depend on map iteration (#1159).
func TestApplyTriageRules_SetsFieldsInTheSameOrderOnEveryRun(t *testing.T) {
	want := []string{"area", "iteration", "priority", "size", "status", "team"}

	for run := 1; run <= 50; run++ {
		mock := &mockTriageClient{addToProjectItemID: "item-1"}
		err := applyTriageRules(mock, &config.Config{}, &api.Project{ID: "proj-1"}, &api.Issue{ID: "i1"}, severalTriageFields())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		var got []string
		for _, call := range mock.setFieldCalls {
			got = append(got, call.field)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d: fields set in order %v, want %v", run, got, want)
		}
	}
}

func TestDescribeActions_ListsFieldsInTheSameOrderOnEveryRun(t *testing.T) {
	const want = "area: CLI; iteration: Now; priority: P1; size: M; status: Ready; team: Core"

	for run := 1; run <= 50; run++ {
		if got := describeActions(severalTriageFields()); got != want {
			t.Fatalf("run %d: describeActions = %q, want %q", run, got, want)
		}
	}
}

func TestDescribeTriageActions_DescribesFieldsInTheSameOrderOnEveryRun(t *testing.T) {
	const want = "Actions to apply:\n" +
		"  • Set area: CLI\n" +
		"  • Set iteration: Now\n" +
		"  • Set priority: P1\n" +
		"  • Set size: M\n" +
		"  • Set status: Ready\n" +
		"  • Set team: Core\n"

	for run := 1; run <= 50; run++ {
		var out bytes.Buffer
		cmd := newTriageCommand()
		cmd.SetOut(&out)

		describeTriageActions(cmd, &config.Config{}, severalTriageFields())

		if got := out.String(); got != want {
			t.Fatalf("run %d: output = %q, want %q", run, got, want)
		}
	}
}

func TestListTriageConfigs_SameOrderOnEveryRun(t *testing.T) {
	want := []string{"estimate", "intake", "orphans", "stale", "tracked", "untriaged"}
	cfg := &config.Config{Triage: map[string]config.Triage{}}
	for _, name := range want {
		cfg.Triage[name] = config.Triage{Query: "is:open"}
	}

	for _, jsonOutput := range []bool{false, true} {
		for run := 1; run <= 50; run++ {
			var out bytes.Buffer
			cmd := newTriageCommand()
			cmd.SetOut(&out)
			if err := listTriageConfigs(cmd, cfg, jsonOutput); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var got []string
			if jsonOutput {
				var doc struct {
					Configs []struct {
						Name string `json:"name"`
					} `json:"configs"`
				}
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
					t.Fatalf("invalid JSON %q: %v", out.String(), err)
				}
				for _, c := range doc.Configs {
					got = append(got, c.Name)
				}
			} else {
				// The first line is the header.
				for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
					got = append(got, strings.Fields(line)[0])
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("json=%v, run %d: configs listed as %v, want %v", jsonOutput, run, got, want)
			}
		}
	}
}

func TestListTriageConfigs(t *testing.T) {
	t.Run("table output with configs writes the table to the command writer", func(t *testing.T) {
		cfg := &config.Config{
			Triage: map[string]config.Triage{
				"tracked": {
					Query: "is:open -label:triaged",
					Apply: config.TriageApply{
						Labels: []string{"triaged"},
					},
				},
				"estimate": {
					Query: "is:open -has:estimate",
				},
			},
		}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)
		err := listTriageConfigs(cmd, cfg, false)
		if err != nil {
			t.Fatalf("listTriageConfigs() error = %v", err)
		}

		output := buf.String()
		for _, want := range []string{"NAME", "QUERY", "ACTIONS", "tracked", "estimate"} {
			if !strings.Contains(output, want) {
				t.Errorf("command writer output should contain %q, got:\n%s", want, output)
			}
		}
	})

	t.Run("json output writes configs to the command writer", func(t *testing.T) {
		cfg := &config.Config{
			Triage: map[string]config.Triage{
				"tracked": {
					Query: "is:open -label:triaged",
					Apply: config.TriageApply{
						Labels: []string{"triaged"},
					},
				},
			},
		}

		buf := new(bytes.Buffer)
		command := newTriageCommand()
		command.SetOut(buf)
		err := listTriageConfigs(command, cfg, true)
		if err != nil {
			t.Fatalf("listTriageConfigs() error = %v", err)
		}

		var got struct {
			Configs []struct {
				Name  string `json:"name"`
				Query string `json:"query"`
			} `json:"configs"`
		}
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatalf("command output is not valid JSON: %v\noutput:\n%s", err, buf.String())
		}
		if len(got.Configs) != 1 || got.Configs[0].Name != "tracked" || got.Configs[0].Query != "is:open -label:triaged" {
			t.Errorf("configs = %+v, want one entry named %q with query %q", got.Configs, "tracked", "is:open -label:triaged")
		}
	})

	t.Run("empty configs json output writes an empty configs array to the command writer", func(t *testing.T) {
		cfg := &config.Config{
			Triage: map[string]config.Triage{},
		}

		buf := new(bytes.Buffer)
		command := newTriageCommand()
		command.SetOut(buf)
		err := listTriageConfigs(command, cfg, true)
		if err != nil {
			t.Fatalf("listTriageConfigs() error = %v", err)
		}

		var got map[string][]interface{}
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Fatalf("command output is not valid JSON: %v\noutput:\n%s", err, buf.String())
		}
		configs, ok := got["configs"]
		if !ok || configs == nil || len(configs) != 0 {
			t.Errorf("output = %s, want {\"configs\": []}", buf.String())
		}
	})

	t.Run("empty configs", func(t *testing.T) {
		cfg := &config.Config{
			Triage: map[string]config.Triage{},
		}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)

		err := listTriageConfigs(cmd, cfg, false)
		if err != nil {
			t.Fatalf("listTriageConfigs() error = %v", err)
		}

		output := buf.String()
		if !strings.Contains(output, "No triage configurations") {
			t.Errorf("output should indicate no configs, got:\n%s", output)
		}
	})
}

func TestOutputTriageTable(t *testing.T) {
	t.Run("formats issues correctly", func(t *testing.T) {
		issues := []api.Issue{
			{
				Number: 1,
				Title:  "First issue",
				State:  "OPEN",
				Labels: []api.Label{{Name: "bug"}},
			},
			{
				Number: 2,
				Title:  "Second issue with a very long title that should be truncated",
				State:  "CLOSED",
				Labels: []api.Label{{Name: "enhancement"}, {Name: "help-wanted"}},
			},
		}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)
		err := outputTriageTable(cmd, issues)
		if err != nil {
			t.Fatalf("outputTriageTable() error = %v", err)
		}

		output := buf.String()
		for _, want := range []string{
			"NUMBER", "TITLE", "STATE", "LABELS",
			"#1", "First issue", "OPEN", "bug",
			"#2", "Second issue with a very long title that s...", "CLOSED", "enhancement, help-wanted",
		} {
			if !strings.Contains(output, want) {
				t.Errorf("command writer output should contain %q, got:\n%s", want, output)
			}
		}
		if strings.Contains(output, "should be truncated") {
			t.Errorf("long title should be truncated, got:\n%s", output)
		}
	})

	t.Run("handles empty issues", func(t *testing.T) {
		issues := []api.Issue{}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)
		err := outputTriageTable(cmd, issues)
		if err != nil {
			t.Fatalf("outputTriageTable() error = %v", err)
		}

		lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
		if len(lines) != 1 || !strings.Contains(lines[0], "NUMBER") {
			t.Errorf("command writer output should be the header row only, got:\n%s", buf.String())
		}
	})

	t.Run("handles issues with no labels", func(t *testing.T) {
		issues := []api.Issue{
			{
				Number: 1,
				Title:  "No labels issue",
				State:  "OPEN",
				Labels: []api.Label{},
			},
		}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)
		err := outputTriageTable(cmd, issues)
		if err != nil {
			t.Fatalf("outputTriageTable() error = %v", err)
		}

		output := buf.String()
		var row string
		for _, line := range strings.Split(output, "\n") {
			if strings.HasPrefix(line, "#1") {
				row = line
			}
		}
		if row == "" || !strings.Contains(row, "No labels issue") || !strings.HasSuffix(strings.TrimSpace(row), "-") {
			t.Errorf("command writer output should hold row #1 with \"-\" for labels, got:\n%s", output)
		}
	})
}

func TestSearchIssuesForTriage(t *testing.T) {
	t.Run("returns matching issues from repository with labels via Search API", func(t *testing.T) {
		mock := &mockTriageClient{
			searchIssues: []api.Issue{
				{Number: 1, Title: "Bug fix", State: "OPEN", Labels: []api.Label{{Name: "bug"}}},
			},
		}

		cfg := &config.Config{
			Repositories: []string{"owner/repo"},
		}

		issues, err := searchIssuesForTriage(mock, cfg, "is:open label:bug", "")
		if err != nil {
			t.Fatalf("searchIssuesForTriage() error = %v", err)
		}

		// With label filter, Search API should be used
		if !mock.searchIssuesCalled {
			t.Error("expected SearchRepositoryIssues to be called when query has label filter")
		}

		// Should only return issue #1 with "bug" label
		if len(issues) != 1 {
			t.Errorf("expected 1 issue, got %d", len(issues))
		}
		if len(issues) > 0 && issues[0].Number != 1 {
			t.Errorf("expected issue #1, got #%d", issues[0].Number)
		}
	})

	t.Run("handles multiple repositories", func(t *testing.T) {
		mock := &mockTriageClient{
			issues: []api.Issue{
				{Number: 1, Title: "Issue 1", State: "OPEN"},
			},
		}

		cfg := &config.Config{
			Repositories: []string{"owner/repo1", "owner/repo2"},
		}

		issues, err := searchIssuesForTriage(mock, cfg, "is:open", "")
		if err != nil {
			t.Fatalf("searchIssuesForTriage() error = %v", err)
		}

		// Should return issues from both repos (mock returns same issues for each)
		if len(issues) != 2 {
			t.Errorf("expected 2 issues (one from each repo), got %d", len(issues))
		}
	})

	t.Run("fails on a configured repository entry with no slash before any search", func(t *testing.T) {
		// #1063: a malformed entry is rejected input, like a repository the
		// validators reject (#1029). It fails the command, naming the entry,
		// and no repository is searched, not even a valid one listed first.
		for _, repos := range [][]string{
			{"invalid-format", "owner/repo"},
			{"owner/repo", "invalid-format"},
		} {
			mock := &mockTriageClient{
				issues: []api.Issue{
					{Number: 1, Title: "Issue 1", State: "OPEN"},
				},
			}
			cfg := &config.Config{Repositories: repos}

			issues, err := searchIssuesForTriage(mock, cfg, "is:open", "")
			if !errors.Is(err, api.ErrInvalidInput) {
				t.Fatalf("repos %v: expected an error matching api.ErrInvalidInput, got %v", repos, err)
			}
			if !strings.Contains(err.Error(), `"invalid-format"`) {
				t.Errorf("repos %v: expected the error to name the entry, got %q", repos, err.Error())
			}
			if len(issues) != 0 {
				t.Errorf("repos %v: expected no issues, got %d", repos, len(issues))
			}
			if mock.searchIssuesCalled {
				t.Errorf("repos %v: expected no search call", repos)
			}
		}
	})

	t.Run("handles API error gracefully", func(t *testing.T) {
		mock := &mockTriageClient{
			searchIssuesError: fmt.Errorf("search API error"),
			issuesError:       fmt.Errorf("API error"),
		}

		cfg := &config.Config{
			Repositories: []string{"owner/repo"},
		}

		// #871 finding 1: a total API failure must be surfaced, not swallowed.
		if _, err := searchIssuesForTriage(mock, cfg, "is:open", ""); err == nil {
			t.Fatal("expected error when the only targeted repo fails, got nil")
		}
	})

	t.Run("detects closed state from query", func(t *testing.T) {
		mock := &mockTriageClient{
			issues: []api.Issue{
				{Number: 1, Title: "Closed issue", State: "CLOSED"},
			},
		}

		cfg := &config.Config{
			Repositories: []string{"owner/repo"},
		}

		issues, err := searchIssuesForTriage(mock, cfg, "is:closed", "")
		if err != nil {
			t.Fatalf("searchIssuesForTriage() error = %v", err)
		}

		if len(issues) != 1 {
			t.Errorf("expected 1 issue, got %d", len(issues))
		}
	})

	t.Run("--repo flag overrides config repositories", func(t *testing.T) {
		callCount := 0
		mock := &mockTriageClient{
			issues: []api.Issue{
				{Number: 1, Title: "Issue 1", State: "OPEN"},
			},
		}
		// Override GetRepositoryIssues to track calls
		originalGetIssues := mock.GetRepositoryIssues
		_ = originalGetIssues // suppress unused warning

		cfg := &config.Config{
			Repositories: []string{"owner/repo1", "owner/repo2", "owner/repo3"},
		}

		// Pass target repo - should only search that one
		issues, err := searchIssuesForTriage(mock, cfg, "is:open", "target/specific-repo")
		if err != nil {
			t.Fatalf("searchIssuesForTriage() error = %v", err)
		}

		// Mock is called once for the target repo only
		// Since mock returns same issues, we should get 1 issue
		if len(issues) != 1 {
			t.Errorf("expected 1 issue from target repo, got %d", len(issues))
		}
		_ = callCount // suppress unused warning
	})

	t.Run("--repo flag with invalid format returns error", func(t *testing.T) {
		mock := &mockTriageClient{}

		cfg := &config.Config{
			Repositories: []string{"owner/repo"},
		}

		_, err := searchIssuesForTriage(mock, cfg, "is:open", "invalid-no-slash")
		if err == nil {
			t.Error("expected error for invalid repo format")
		}
		if !strings.Contains(err.Error(), "invalid --repo format") {
			t.Errorf("expected 'invalid --repo format' error, got: %v", err)
		}
	})

	t.Run("--repo flag allows repo not in config", func(t *testing.T) {
		mock := &mockTriageClient{
			issues: []api.Issue{
				{Number: 99, Title: "External Issue", State: "OPEN"},
			},
		}

		cfg := &config.Config{
			Repositories: []string{"owner/repo1"}, // target repo not in config
		}

		issues, err := searchIssuesForTriage(mock, cfg, "is:open", "other-owner/other-repo")
		if err != nil {
			t.Fatalf("searchIssuesForTriage() error = %v", err)
		}

		// Should search the specified repo even though it's not in config
		if len(issues) != 1 {
			t.Errorf("expected 1 issue, got %d", len(issues))
		}
		if len(issues) > 0 && issues[0].Number != 99 {
			t.Errorf("expected issue #99, got #%d", issues[0].Number)
		}
	})
}

func TestApplyTriageRules(t *testing.T) {
	t.Run("applies labels and fields", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectItemID: "item-123",
		}

		cfg := &config.Config{
			Fields: map[string]config.Field{
				"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
			},
		}

		project := &api.Project{ID: "proj-1"}
		issue := &api.Issue{ID: "issue-1", Number: 1}
		triage := &config.Triage{
			Apply: config.TriageApply{
				Labels: []string{"triaged"},
				Fields: map[string]string{"status": "backlog"},
			},
		}

		err := applyTriageRules(mock, cfg, project, issue, triage)
		if err != nil {
			t.Fatalf("applyTriageRules() error = %v", err)
		}

		if !mock.addToProjectCalled {
			t.Error("expected AddIssueToProject to be called")
		}

		if len(mock.addLabelCalls) != 1 || mock.addLabelCalls[0] != "triaged" {
			t.Errorf("expected label 'triaged' to be added, got %v", mock.addLabelCalls)
		}

		if len(mock.setFieldCalls) != 1 {
			t.Errorf("expected 1 field call, got %d", len(mock.setFieldCalls))
		}
	})

	t.Run("returns error on add to project failure", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectError: fmt.Errorf("add to project failed"),
		}

		cfg := &config.Config{}
		project := &api.Project{ID: "proj-1"}
		issue := &api.Issue{ID: "issue-1", Number: 1}
		triage := &config.Triage{}

		err := applyTriageRules(mock, cfg, project, issue, triage)
		if err == nil {
			t.Error("expected error when add to project fails")
		}
	})

	t.Run("returns error on set field failure", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectItemID: "item-123",
			setFieldError:      fmt.Errorf("set field failed"),
		}

		cfg := &config.Config{
			Fields: map[string]config.Field{
				"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
			},
		}

		project := &api.Project{ID: "proj-1"}
		issue := &api.Issue{ID: "issue-1", Number: 1}
		triage := &config.Triage{
			Apply: config.TriageApply{
				Fields: map[string]string{"status": "backlog"},
			},
		}

		err := applyTriageRules(mock, cfg, project, issue, triage)
		if err == nil {
			t.Error("expected error when set field fails")
		}
	})

	t.Run("continues on label error", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectItemID: "item-123",
			addLabelError:      fmt.Errorf("label already exists"),
		}

		cfg := &config.Config{}
		project := &api.Project{ID: "proj-1"}
		issue := &api.Issue{ID: "issue-1", Number: 1}
		triage := &config.Triage{
			Apply: config.TriageApply{
				Labels: []string{"label1", "label2"},
			},
		}

		err := applyTriageRules(mock, cfg, project, issue, triage)
		if err != nil {
			t.Errorf("applyTriageRules() should not error on label failure, got %v", err)
		}

		// Should still try both labels
		if len(mock.addLabelCalls) != 2 {
			t.Errorf("expected 2 label calls, got %d", len(mock.addLabelCalls))
		}
	})
}

func TestEnsureIssueInProject(t *testing.T) {
	t.Run("returns item ID on success", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectItemID: "item-456",
		}

		itemID, err := ensureIssueInProject(mock, "proj-1", "issue-1")
		if err != nil {
			t.Fatalf("ensureIssueInProject() error = %v", err)
		}

		if itemID != "item-456" {
			t.Errorf("expected item ID 'item-456', got %q", itemID)
		}

		if !mock.addToProjectCalled {
			t.Error("expected AddIssueToProject to be called")
		}
	})

	t.Run("returns error on failure", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectError: fmt.Errorf("failed to add"),
		}

		_, err := ensureIssueInProject(mock, "proj-1", "issue-1")
		if err == nil {
			t.Error("expected error")
		}
	})

	t.Run("returns error for already exists message", func(t *testing.T) {
		mock := &mockTriageClient{
			addToProjectError: fmt.Errorf("item already exists in project"),
		}

		_, err := ensureIssueInProject(mock, "proj-1", "issue-1")
		if err == nil {
			t.Error("expected error for already exists")
		}
	})
}

// TestSearchIssuesForTriage_QueryParsing verifies that the real
// searchIssuesForTriage translates the is:open/is:closed/is:all query tokens
// into the state it passes to the API client. Every query takes the Search API
// path, with or without labels (#1028), so the state lands in
// SearchFilters.State. Asserting on what the client received means a
// regression in state detection fails this test.
func TestSearchIssuesForTriage_QueryParsing(t *testing.T) {
	tests := []struct {
		query         string
		expectedState string
	}{
		{"is:open -label:bug", "open"},
		{"is:closed label:done", "closed"},
		{"is:all", "all"},
		{"label:bug", "open"}, // default to open
		{"", "open"},          // no tokens at all: default to open
		{"is:closed", "closed"},
	}

	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			client := &mockTriageClient{}
			cfg := &config.Config{Repositories: []string{"owner/repo"}}

			if _, err := searchIssuesForTriage(client, cfg, tt.query, ""); err != nil {
				t.Fatalf("searchIssuesForTriage() error = %v", err)
			}

			if !client.searchIssuesCalled {
				t.Fatalf("query %q: expected the Search API path to be used", tt.query)
			}
			if client.getIssuesCalled {
				t.Errorf("query %q: GetRepositoryIssues called although the search succeeded", tt.query)
			}
			if client.lastSearchFilters.State != tt.expectedState {
				t.Errorf("query %q: SearchFilters.State = %q, want %q",
					tt.query, client.lastSearchFilters.State, tt.expectedState)
			}
		})
	}
}

// triageSearchHonoringAssignee stands in for the Search API: it returns the
// issues whose assignees include the login named by a whole assignee:<login>
// token in SearchFilters.Search, and every issue when there is no such token.
func triageSearchHonoringAssignee(all []api.Issue) func(api.SearchFilters) []api.Issue {
	return func(filters api.SearchFilters) []api.Issue {
		login := ""
		for _, token := range strings.Fields(filters.Search) {
			if strings.HasPrefix(token, "assignee:") {
				login = strings.TrimPrefix(token, "assignee:")
			}
		}
		if login == "" {
			return all
		}
		var matched []api.Issue
		for _, issue := range all {
			for _, a := range issue.Assignees {
				if a.Login == login {
					matched = append(matched, issue)
					break
				}
			}
		}
		return matched
	}
}

// #1028: every qualifier but is:, label: and -label: was dropped, so
// "is:open assignee:alice" selected every open issue, whoever it was assigned
// to, and triage then changed all of them.
func TestSearchIssuesForTriage_AssigneeQualifierDoesNotSelectIssuesAssignedToOthers(t *testing.T) {
	all := []api.Issue{
		{Number: 1, Title: "Alice's", State: "OPEN", Assignees: []api.Actor{{Login: "alice"}}},
		{Number: 2, Title: "Bob's", State: "OPEN", Assignees: []api.Actor{{Login: "bob"}}},
		{Number: 3, Title: "Nobody's", State: "OPEN"},
	}
	mock := &mockTriageClient{issues: all, searchFunc: triageSearchHonoringAssignee(all)}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	issues, err := searchIssuesForTriage(mock, cfg, "is:open assignee:alice", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	var got []int
	for _, issue := range issues {
		got = append(got, issue.Number)
	}
	if len(got) != 1 || got[0] != 1 {
		t.Errorf("is:open assignee:alice selected issues %v, want only #1 (alice's): #2 is bob's and #3 is unassigned", got)
	}
}

// #1028: the parts of a query triage does not evaluate itself reach the Search
// API as written, in order, free text and quoted phrases included.
func TestSearchIssuesForTriage_UnevaluatedQueryPartsReachSearchUnchanged(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantSearch string
		wantLabels []string
	}{
		{
			// Forwarding -has:estimate is safe: checked live, read-only, on
			// 2026-12-06 during the review of #1028, GitHub issue search (REST
			// search/issues and GraphQL search) returned the same count, 35,
			// for "is:issue is:open", "is:issue is:open -has:estimate" and
			// "is:issue is:open has:estimate". It accepts the qualifier
			// without error and ignores it, so this query selects what it
			// selected before it was forwarded.
			name:       "the default query init writes",
			query:      "is:issue is:open -has:estimate",
			wantSearch: "is:issue -has:estimate",
		},
		{
			name:       "assignee qualifier",
			query:      "is:open assignee:alice",
			wantSearch: "assignee:alice",
		},
		{
			name:       "several qualifiers keep their order",
			query:      "author:bob is:closed milestone:v1 no:assignee",
			wantSearch: "author:bob milestone:v1 no:assignee",
		},
		{
			name:       "free text",
			query:      "is:open crash on login",
			wantSearch: "crash on login",
		},
		{
			name:       "quoted phrase keeps its inner whitespace",
			query:      `is:open "crash  on login" in:title`,
			wantSearch: `"crash  on login" in:title`,
		},
		{
			name:       "qualifiers alongside labels",
			query:      "label:bug -label:wontfix assignee:alice",
			wantSearch: "-label:wontfix assignee:alice",
			wantLabels: []string{"bug"},
		},
		{
			name:       "quoted label is left to the Search API whole",
			query:      `is:open label:"good first issue"`,
			wantSearch: `label:"good first issue"`,
		},
		{
			name:       "comma-separated label list is left to the Search API",
			query:      "label:bug,enhancement",
			wantSearch: "label:bug,enhancement",
		},
		{
			name:       "state token only",
			query:      "is:open",
			wantSearch: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := &mockTriageClient{}
			cfg := &config.Config{Repositories: []string{"owner/repo"}}

			if _, err := searchIssuesForTriage(mock, cfg, tt.query, ""); err != nil {
				t.Fatalf("searchIssuesForTriage() error = %v", err)
			}

			if !mock.searchIssuesCalled {
				t.Fatalf("query %q never reached the Search API", tt.query)
			}
			if mock.lastSearchFilters.Search != tt.wantSearch {
				t.Errorf("query %q: SearchFilters.Search = %q, want %q", tt.query, mock.lastSearchFilters.Search, tt.wantSearch)
			}
			if strings.Join(mock.lastSearchFilters.Labels, "|") != strings.Join(tt.wantLabels, "|") {
				t.Errorf("query %q: SearchFilters.Labels = %v, want %v", tt.query, mock.lastSearchFilters.Labels, tt.wantLabels)
			}
		})
	}
}

// A label the Search API matched through a quoted or comma-separated label:
// token is not re-checked client-side against a mangled name: the issues the
// search returned are the result.
func TestSearchIssuesForTriage_QuotedLabelResultsAreKept(t *testing.T) {
	mock := &mockTriageClient{
		searchIssues: []api.Issue{
			{Number: 4, State: "OPEN", Labels: []api.Label{{Name: "good first issue"}}},
		},
	}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	issues, err := searchIssuesForTriage(mock, cfg, `is:open label:"good first issue"`, "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}
	if len(issues) != 1 || issues[0].Number != 4 {
		t.Errorf("expected the search result #4 to be kept, got %v", issues)
	}
}

// #1028: when the search fails, listing the repository cannot stand in for a
// query with a part only the Search API evaluates — it would select the issues
// that part excludes. The repository is reported as failed instead.
func TestSearchIssuesForTriage_SearchErrorWithUnevaluatedPartDoesNotFallBackToListing(t *testing.T) {
	mock := &mockTriageClient{
		searchIssuesError: fmt.Errorf("search API error"),
		issues: []api.Issue{
			{Number: 2, Title: "Bob's", State: "OPEN", Assignees: []api.Actor{{Login: "bob"}}},
		},
	}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	oldErr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	issues, err := searchIssuesForTriage(mock, cfg, "is:open assignee:alice", "")
	_ = w.Close()
	os.Stderr = oldErr
	var stderr bytes.Buffer
	_, _ = io.Copy(&stderr, r)

	if err == nil {
		t.Fatalf("expected an error when the only repository's search fails, got issues %v", issues)
	}
	if mock.getIssuesCalled {
		t.Error("GetRepositoryIssues was called: the listing cannot apply assignee:alice")
	}
	if !strings.Contains(stderr.String(), "owner/repo") || !strings.Contains(stderr.String(), "search API error") {
		t.Errorf("expected a stderr warning naming the repository and the search error, got %q", stderr.String())
	}
}

// captureTriageStderr runs fn with os.Stderr redirected and returns what it
// wrote there.
func captureTriageStderr(t *testing.T, fn func()) string {
	t.Helper()
	oldErr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	os.Stderr = w
	defer func() { os.Stderr = oldErr }()
	fn()
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

// #1029: the repository listing returns issues without their labels, so it
// cannot evaluate -label:X — every listed issue would pass the filter. When
// the search fails for such a query, no issue may reach the mutation calls.
func TestRunTriageWithDeps_SearchErrorWithNegatedLabelMutatesNoIssue(t *testing.T) {
	mock := &mockTriageClient{
		project:            &api.Project{ID: "proj-1"},
		addToProjectItemID: "item-1",
		searchIssuesError:  fmt.Errorf("search API error"),
		// What GetRepositoryIssues returns for real: no labels. #1 carries
		// "triaged" on GitHub, which the listing does not show.
		issues: []api.Issue{
			{ID: "issue-1", Number: 1, Title: "Already triaged", State: "OPEN"},
			{ID: "issue-2", Number: 2, Title: "Untriaged", State: "OPEN"},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}
	opts := &triageOptions{query: "is:open -label:triaged", apply: "status:backlog"}
	cmd := newTriageCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))

	var err error
	stderr := captureTriageStderr(t, func() {
		err = runTriageWithDeps(cmd, nil, opts, cfg, mock)
	})

	if err == nil {
		t.Error("expected an error when the only repository's search fails, got nil")
	}
	if mock.getIssuesCalled {
		t.Error("GetRepositoryIssues was called: the listing has no labels to evaluate -label:triaged against")
	}
	if mock.addToProjectCalled {
		t.Error("AddIssueToProject was called: an issue was selected without its labels having been evaluated")
	}
	if len(mock.setFieldCalls) != 0 {
		t.Errorf("SetProjectItemField was called %d time(s) on issues whose labels were never evaluated", len(mock.setFieldCalls))
	}
	if !strings.Contains(stderr, "test-owner/test-repo") || !strings.Contains(stderr, "search API error") {
		t.Errorf("expected a stderr warning naming the repository and the search error, got %q", stderr)
	}
}

// #1029: label:X fares no better on the listing — with no labels to read, it
// would report "no issues match" for a repository that was never searched.
func TestSearchIssuesForTriage_SearchErrorWithLabelDoesNotFallBackToListing(t *testing.T) {
	mock := &mockTriageClient{
		searchIssuesError: fmt.Errorf("search API error"),
		issues:            []api.Issue{{Number: 1, Title: "Bug", State: "OPEN"}},
	}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	var issues []api.Issue
	var err error
	captureTriageStderr(t, func() {
		issues, err = searchIssuesForTriage(mock, cfg, "is:open label:bug", "")
	})

	if err == nil {
		t.Errorf("expected an error when the only repository's search fails, got issues %v", issues)
	}
	if mock.getIssuesCalled {
		t.Error("GetRepositoryIssues was called: the listing has no labels to evaluate label:bug against")
	}
}

// #1029: a state-only query still falls back to the listing, which can
// evaluate it, but the search error that caused the fallback is reported.
func TestSearchIssuesForTriage_FallbackReportsTheSearchError(t *testing.T) {
	mock := &mockTriageClient{
		searchIssuesError: fmt.Errorf("search API error"),
		issues:            []api.Issue{{Number: 1, Title: "Open", State: "OPEN"}},
	}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	var issues []api.Issue
	var err error
	stderr := captureTriageStderr(t, func() {
		issues, err = searchIssuesForTriage(mock, cfg, "is:open", "")
	})

	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}
	if len(issues) != 1 {
		t.Errorf("expected the 1 listed issue from the fallback, got %d", len(issues))
	}
	if !strings.Contains(stderr, "owner/repo") || !strings.Contains(stderr, "search API error") {
		t.Errorf("expected a stderr warning naming the repository and the search error, got %q", stderr)
	}
}

// #1029: input the search rejects is not an outage to route around. The
// validation error is returned as it is, for every query shape, with no
// listing call — also when another repository could have been searched.
func TestSearchIssuesForTriage_ValidationErrorIsReturnedWithoutFallback(t *testing.T) {
	queries := map[string]string{
		"state only":    "is:open",
		"label":         "is:open label:bug",
		"negated label": "is:open -label:triaged",
		"search only":   "is:open assignee:alice",
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			validationErr := fmt.Errorf("filters.Labels[0]: %w", api.ErrInvalidInput)
			mock := &mockTriageClient{
				searchIssuesError: validationErr,
				issues:            []api.Issue{{Number: 1, Title: "Open", State: "OPEN"}},
			}
			cfg := &config.Config{Repositories: []string{"owner/repo", "owner/other"}}

			var issues []api.Issue
			var err error
			captureTriageStderr(t, func() {
				issues, err = searchIssuesForTriage(mock, cfg, query, "")
			})

			if !errors.Is(err, api.ErrInvalidInput) {
				t.Errorf("expected the validation error to be returned, got err %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "owner/repo") {
				t.Errorf("expected the error to name the repository, got %v", err)
			}
			if len(issues) != 0 {
				t.Errorf("expected no issues alongside a validation error, got %v", issues)
			}
			if mock.getIssuesCalled {
				t.Error("GetRepositoryIssues was called after the search rejected its input")
			}
		})
	}
}

func TestSearchIssuesForTriage_NegatedLabelReachesSearchFilters(t *testing.T) {
	client := &mockTriageClient{}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	if _, err := searchIssuesForTriage(client, cfg, "is:open -label:wontfix", ""); err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !strings.Contains(client.lastSearchFilters.Search, "-label:wontfix") {
		t.Errorf("expected negated label in SearchFilters.Search, got %q", client.lastSearchFilters.Search)
	}
}

func TestSearchIssuesForTriage_InvalidTargetRepo(t *testing.T) {
	client := &mockTriageClient{}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	_, err := searchIssuesForTriage(client, cfg, "is:open", "no-slash")
	if err == nil {
		t.Fatal("expected error for repository without a slash")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

// A --repo value with no slash is malformed input, like a configured entry
// with no slash: both fail with api.ErrInvalidInput, so a caller using
// errors.Is sees the two cases the same way (#1071).
func TestSearchIssuesForTriage_InvalidTargetRepoWrapsErrInvalidInput(t *testing.T) {
	client := &mockTriageClient{}
	cfg := &config.Config{Repositories: []string{"owner/repo"}}

	_, err := searchIssuesForTriage(client, cfg, "is:open", "no-slash")
	if !errors.Is(err, api.ErrInvalidInput) {
		t.Errorf("expected an error matching api.ErrInvalidInput for --repo %q, got %v", "no-slash", err)
	}
}

func TestOutputTriageJSON(t *testing.T) {
	t.Run("outputs valid JSON", func(t *testing.T) {
		issues := []api.Issue{
			{
				Number: 1,
				Title:  "First issue",
				State:  "OPEN",
				URL:    "https://github.com/test/repo/issues/1",
				Labels: []api.Label{{Name: "bug"}},
			},
		}

		// outputTriageJSON writes through cmd.OutOrStdout() (#1004), so the
		// document can be captured and decoded.
		cmd := newTriageCommand()
		out := new(bytes.Buffer)
		cmd.SetOut(out)
		if err := outputTriageJSON(cmd, issues, "dry-run", "tracked"); err != nil {
			t.Fatalf("outputTriageJSON() error = %v", err)
		}

		var doc map[string]interface{}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out.String())
		}
		if doc["status"] != "dry-run" || doc["configName"] != "tracked" || doc["count"] != float64(1) {
			t.Errorf("unexpected header fields: %v", doc)
		}
		issuesOut, ok := doc["issues"].([]interface{})
		if !ok || len(issuesOut) != 1 {
			t.Fatalf("issues = %v, want one entry", doc["issues"])
		}
		first := issuesOut[0].(map[string]interface{})
		if first["number"] != float64(1) || first["title"] != "First issue" ||
			first["url"] != "https://github.com/test/repo/issues/1" {
			t.Errorf("unexpected issue entry: %v", first)
		}
		if labels, _ := first["labels"].([]interface{}); len(labels) != 1 || labels[0] != "bug" {
			t.Errorf("labels = %v, want [bug]", first["labels"])
		}
		// The post-run fields belong to the completion summary only.
		for _, key := range []string{"processedCount", "failedCount", "failed"} {
			if _, present := doc[key]; present {
				t.Errorf("dry-run document must omit %q, got %v", key, doc[key])
			}
		}
	})

	t.Run("handles empty issues", func(t *testing.T) {
		issues := []api.Issue{}

		cmd := newTriageCommand()
		out := new(bytes.Buffer)
		cmd.SetOut(out)
		if err := outputTriageJSON(cmd, issues, "no-matches", "estimate"); err != nil {
			t.Fatalf("outputTriageJSON() error = %v", err)
		}

		var doc map[string]interface{}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out.String())
		}
		if doc["status"] != "no-matches" || doc["count"] != float64(0) {
			t.Errorf("unexpected header fields: %v", doc)
		}
		// issues is an empty array, not null.
		if issuesOut, ok := doc["issues"].([]interface{}); !ok || len(issuesOut) != 0 {
			t.Errorf("issues = %v, want []", doc["issues"])
		}
	})

	t.Run("handles different status values", func(t *testing.T) {
		issues := []api.Issue{
			{Number: 1, Title: "Test", State: "OPEN"},
		}

		for _, status := range []string{"dry-run", "no-matches"} {
			cmd := newTriageCommand()
			out := new(bytes.Buffer)
			cmd.SetOut(out)
			if err := outputTriageJSON(cmd, issues, status, "config"); err != nil {
				t.Errorf("outputTriageJSON() with status %q error = %v", status, err)
				continue
			}
			var doc struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatalf("invalid JSON for %q: %v\n%s", status, err, out.String())
			}
			if doc.Status != status {
				t.Errorf("status = %q, want %q", doc.Status, status)
			}
		}
	})
}

func TestRunTriageWithDeps(t *testing.T) {
	// Helper to create a valid config
	makeConfig := func() *config.Config {
		return &config.Config{
			Project: config.Project{
				Owner:  "test-owner",
				Number: 1,
			},
			Repositories: []string{"test-owner/test-repo"},
			Triage: map[string]config.Triage{
				"tracked": {
					Query: "is:open -label:triaged",
					Apply: config.TriageApply{
						Labels: []string{"triaged"},
					},
				},
			},
			Fields: map[string]config.Field{
				"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
			},
		}
	}

	t.Run("list mode returns configs", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{}
		opts := &triageOptions{list: true}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)

		err := runTriageWithDeps(cmd, []string{}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}
	})

	t.Run("requires config name when not in list mode", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{}
		opts := &triageOptions{}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{}, opts, cfg, mock)
		if err == nil {
			t.Error("expected error when config name is missing")
		}
		if !strings.Contains(err.Error(), "triage config name is required") {
			t.Errorf("expected 'config name is required' error, got: %v", err)
		}
	})

	t.Run("returns error for unknown config name", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{}
		opts := &triageOptions{}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{"unknown-config"}, opts, cfg, mock)
		if err == nil {
			t.Error("expected error for unknown config")
		}
		if !strings.Contains(err.Error(), "not found") {
			t.Errorf("expected 'not found' error, got: %v", err)
		}
	})

	t.Run("returns error when GetProject fails", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			projectError: fmt.Errorf("project not found"),
		}
		opts := &triageOptions{}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err == nil {
			t.Error("expected error when GetProject fails")
		}
		if !strings.Contains(err.Error(), "failed to get project") {
			t.Errorf("expected 'failed to get project' error, got: %v", err)
		}
	})

	t.Run("dry run shows issues without changes", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project: &api.Project{ID: "proj-1"},
			issues: []api.Issue{
				{Number: 1, Title: "Test Issue", State: "OPEN", Labels: []api.Label{}},
			},
		}
		opts := &triageOptions{dryRun: true}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}

		output := buf.String()
		if !strings.Contains(output, "Would process") {
			t.Errorf("expected 'Would process' in dry run output, got:\n%s", output)
		}

		// Should not apply any changes
		if mock.addToProjectCalled {
			t.Error("dry run should not call AddIssueToProject")
		}
	})

	t.Run("dry run with json output", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project: &api.Project{ID: "proj-1"},
			issues: []api.Issue{
				{Number: 1, Title: "Test Issue", State: "OPEN", Labels: []api.Label{}},
			},
		}
		opts := &triageOptions{dryRun: true, json: true}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}
	})

	t.Run("no matching issues shows message", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project: &api.Project{ID: "proj-1"},
			issues:  []api.Issue{}, // No issues
		}
		opts := &triageOptions{}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}

		output := buf.String()
		if !strings.Contains(output, "No issues match") {
			t.Errorf("expected 'No issues match' message, got:\n%s", output)
		}
	})

	t.Run("no matching issues with json output", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project: &api.Project{ID: "proj-1"},
			issues:  []api.Issue{},
		}
		opts := &triageOptions{json: true}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}
	})

	t.Run("processes issues successfully", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project:            &api.Project{ID: "proj-1"},
			addToProjectItemID: "item-123",
			issues: []api.Issue{
				{ID: "issue-1", Number: 1, Title: "Test Issue", State: "OPEN", Labels: []api.Label{}},
			},
		}
		opts := &triageOptions{}

		buf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}

		output := buf.String()
		if !strings.Contains(output, "Processed #1") {
			t.Errorf("expected 'Processed #1' in output, got:\n%s", output)
		}
		if !strings.Contains(output, "1 processed") {
			t.Errorf("expected '1 processed' in summary, got:\n%s", output)
		}

		// Verify API calls
		if !mock.addToProjectCalled {
			t.Error("expected AddIssueToProject to be called")
		}
		if len(mock.addLabelCalls) != 1 || mock.addLabelCalls[0] != "triaged" {
			t.Errorf("expected label 'triaged' to be added, got %v", mock.addLabelCalls)
		}
	})

	t.Run("handles processing errors gracefully", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project:           &api.Project{ID: "proj-1"},
			addToProjectError: fmt.Errorf("failed to add to project"),
			issues: []api.Issue{
				{ID: "issue-1", Number: 1, Title: "Test Issue", State: "OPEN", Labels: []api.Label{}},
				{ID: "issue-2", Number: 2, Title: "Test Issue 2", State: "OPEN", Labels: []api.Label{}},
			},
		}
		opts := &triageOptions{}

		buf := new(bytes.Buffer)
		errBuf := new(bytes.Buffer)
		cmd := newTriageCommand()
		cmd.SetOut(buf)
		cmd.SetErr(errBuf)

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		// Every issue failed, so the run is a failure, not a partial success (#980).
		if err == nil || api.IsPartialSuccess(err) {
			t.Fatalf("expected a non-partial failure when every issue fails, got: %v", err)
		}

		output := buf.String()
		if !strings.Contains(output, "2 failed") {
			t.Errorf("expected '2 failed' in summary, got:\n%s", output)
		}
	})

	t.Run("json output after processing", func(t *testing.T) {
		cfg := makeConfig()
		mock := &mockTriageClient{
			project:            &api.Project{ID: "proj-1"},
			addToProjectItemID: "item-123",
			issues: []api.Issue{
				{ID: "issue-1", Number: 1, Title: "Test Issue", State: "OPEN", Labels: []api.Label{}},
			},
		}
		opts := &triageOptions{json: true}

		cmd := newTriageCommand()

		err := runTriageWithDeps(cmd, []string{"tracked"}, opts, cfg, mock)
		if err != nil {
			t.Fatalf("runTriageWithDeps() error = %v", err)
		}
	})
}

// ============================================================================
// parseTriageQuery Tests
// ============================================================================

func TestParseTriageQuery(t *testing.T) {
	tests := []struct {
		name           string
		query          string
		expectedState  string
		expectedLabels []string
		expectedNeg    []string
	}{
		{
			name:           "simple positive label",
			query:          "label:bug",
			expectedState:  "open",
			expectedLabels: []string{"bug"},
			expectedNeg:    []string{},
		},
		{
			name:           "simple negative label",
			query:          "-label:triaged",
			expectedState:  "open",
			expectedLabels: []string{},
			expectedNeg:    []string{"triaged"},
		},
		{
			name:           "multiple positive labels",
			query:          "label:bug label:urgent",
			expectedState:  "open",
			expectedLabels: []string{"bug", "urgent"},
			expectedNeg:    []string{},
		},
		{
			name:           "mixed positive and negative labels",
			query:          "label:bug -label:triaged",
			expectedState:  "open",
			expectedLabels: []string{"bug"},
			expectedNeg:    []string{"triaged"},
		},
		{
			name:           "with is:closed state",
			query:          "is:closed label:done",
			expectedState:  "closed",
			expectedLabels: []string{"done"},
			expectedNeg:    []string{},
		},
		{
			name:           "with is:all state",
			query:          "is:all label:needs-review",
			expectedState:  "all",
			expectedLabels: []string{"needs-review"},
			expectedNeg:    []string{},
		},
		{
			name:           "no labels - state only",
			query:          "is:open",
			expectedState:  "open",
			expectedLabels: []string{},
			expectedNeg:    []string{},
		},
		{
			name:           "complex query",
			query:          "is:open label:bug label:p0 -label:triaged -label:wontfix",
			expectedState:  "open",
			expectedLabels: []string{"bug", "p0"},
			expectedNeg:    []string{"triaged", "wontfix"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseTriageQuery(tt.query)

			if result.state != tt.expectedState {
				t.Errorf("state = %q, want %q", result.state, tt.expectedState)
			}

			if len(result.labels) != len(tt.expectedLabels) {
				t.Errorf("labels count = %d, want %d", len(result.labels), len(tt.expectedLabels))
			} else {
				for i, label := range tt.expectedLabels {
					if result.labels[i] != label {
						t.Errorf("labels[%d] = %q, want %q", i, result.labels[i], label)
					}
				}
			}

			if len(result.negatedLabels) != len(tt.expectedNeg) {
				t.Errorf("negatedLabels count = %d, want %d", len(result.negatedLabels), len(tt.expectedNeg))
			} else {
				for i, label := range tt.expectedNeg {
					if result.negatedLabels[i] != label {
						t.Errorf("negatedLabels[%d] = %q, want %q", i, result.negatedLabels[i], label)
					}
				}
			}
		})
	}
}

// #1028: state was read with strings.Contains over the whole query, so a
// token that merely contains "is:closed" or "is:all" changed the state.
func TestParseTriageQuery_StateIsReadFromWholeTokens(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantState  string
		wantSearch string
	}{
		{"negated closed is open, not closed", "-is:closed", "open", ""},
		{"longer token starting with is:closed", "is:closedish", "open", "is:closedish"},
		{"longer token starting with is:all", "is:allowed", "open", "is:allowed"},
		{"state text inside another qualifier", "author:is:all", "open", "author:is:all"},
		{"state text inside a quoted phrase", `"regression is:closed twice"`, "open", `"regression is:closed twice"`},
		{"whole is:closed token", "label:bug is:closed", "closed", ""},
		{"whole is:all token", "is:all", "all", ""},
		{"whole is:open token", "is:open", "open", ""},
		{"state:closed is the same state", "state:closed", "closed", ""},
		{"state:open is the same state", "state:open", "open", ""},
		{"no state token defaults to open", "assignee:alice", "open", "assignee:alice"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseTriageQuery(tt.query)

			if result.state != tt.wantState {
				t.Errorf("parseTriageQuery(%q).state = %q, want %q", tt.query, result.state, tt.wantState)
			}
			if got := strings.Join(result.search, " "); got != tt.wantSearch {
				t.Errorf("parseTriageQuery(%q) search tokens = %q, want %q", tt.query, got, tt.wantSearch)
			}
		})
	}
}

// #1051: a double quote with no closing partner swallowed the rest of the
// query into one token, so the state and label tokens after it were never
// evaluated and the fragment went to the Search API with its stray quote,
// where it could open a phrase over the qualifiers the search appends. An
// unterminated quote is dropped and the query after it is split as usual.
func TestParseTriageQuery_UnterminatedQuoteDoesNotSwallowTheRest(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantState  string
		wantLabels string
		wantSearch string
	}{
		{"stray quote at the start", `"crash is:closed label:bug`, "closed", "bug", "crash"},
		{"stray quote inside a qualifier", `label:"good first is:closed`, "closed", "good", "first"},
		{"stray quote after a closed phrase", `"login crash" is:all "oops label:bug`, "all", "bug", `"login crash" oops`},
		{"lone stray quote", `is:closed "`, "closed", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseTriageQuery(tt.query)

			if result.state != tt.wantState {
				t.Errorf("parseTriageQuery(%q).state = %q, want %q", tt.query, result.state, tt.wantState)
			}
			if got := strings.Join(result.labels, " "); got != tt.wantLabels {
				t.Errorf("parseTriageQuery(%q) labels = %q, want %q", tt.query, got, tt.wantLabels)
			}
			if got := strings.Join(result.search, " "); got != tt.wantSearch {
				t.Errorf("parseTriageQuery(%q) search tokens = %q, want %q", tt.query, got, tt.wantSearch)
			}
		})
	}
}

// SearchRepositoryIssues adds its own is:open / is:closed from
// SearchFilters.State, so a state token that reached SearchFilters.Search as
// well would contradict it ("is:open -is:open" matches nothing). Every
// spelling of a state — negated, upper-case, state: — is resolved into State
// and never forwarded.
func TestSearchIssuesForTriage_StateTokensSetStateAndAreNotForwarded(t *testing.T) {
	tests := []struct {
		query      string
		wantState  string
		wantSearch string
	}{
		{"-is:open", "closed", ""},
		{"-is:closed", "open", ""},
		{"-state:open", "closed", ""},
		{"-state:closed", "open", ""},
		{"is:CLOSED", "closed", ""},
		{"IS:Open", "open", ""},
		{"State:Closed", "closed", ""},
		{"state:all", "all", ""},
		{"Is:All", "all", ""},
		{"-is:open assignee:alice", "closed", "assignee:alice"},
		{"is:open is:closed", "closed", ""}, // the last state token wins
	}

	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			mock := &mockTriageClient{}
			cfg := &config.Config{Repositories: []string{"owner/repo"}}

			if _, err := searchIssuesForTriage(mock, cfg, tt.query, ""); err != nil {
				t.Fatalf("searchIssuesForTriage() error = %v", err)
			}

			if mock.lastSearchFilters.State != tt.wantState {
				t.Errorf("query %q: SearchFilters.State = %q, want %q", tt.query, mock.lastSearchFilters.State, tt.wantState)
			}
			if mock.lastSearchFilters.Search != tt.wantSearch {
				t.Errorf("query %q: SearchFilters.Search = %q, want %q", tt.query, mock.lastSearchFilters.Search, tt.wantSearch)
			}
		})
	}
}

// SearchRepositoryIssues adds repo:<owner>/<name> for the repository being
// searched, and GitHub reads two repo: qualifiers as "either". A repo: token
// in the query is therefore not forwarded — the configured repositories are
// the ones searched — and stderr says so instead of dropping it silently.
func TestSearchIssuesForTriage_RepoQualifierIsNotForwardedAndIsReported(t *testing.T) {
	for _, token := range []string{"repo:other/thing", "-repo:other/thing", "REPO:other/thing"} {
		t.Run(token, func(t *testing.T) {
			mock := &mockTriageClient{
				issues: []api.Issue{{Number: 1, State: "OPEN", Labels: []api.Label{{Name: "bug"}}}},
			}
			cfg := &config.Config{Repositories: []string{"owner/one", "owner/two"}}

			oldErr := os.Stderr
			r, w, _ := os.Pipe()
			os.Stderr = w
			issues, err := searchIssuesForTriage(mock, cfg, "is:open "+token+" label:bug", "")
			_ = w.Close()
			os.Stderr = oldErr
			var stderr bytes.Buffer
			_, _ = io.Copy(&stderr, r)

			if err != nil {
				t.Fatalf("searchIssuesForTriage() error = %v", err)
			}
			if mock.lastSearchFilters.Search != "" {
				t.Errorf("SearchFilters.Search = %q, want it empty: the repo: token must not be forwarded", mock.lastSearchFilters.Search)
			}
			if len(issues) != 2 {
				t.Errorf("expected one issue from each of the two configured repositories, got %d", len(issues))
			}

			out := stderr.String()
			for _, want := range []string{token, "not applied", "owner/one", "owner/two"} {
				if !strings.Contains(out, want) {
					t.Errorf("stderr should contain %q, got %q", want, out)
				}
			}
			if n := strings.Count(out, "not applied"); n != 1 {
				t.Errorf("expected the repo: notice once, not once per repository; got %d in %q", n, out)
			}
		})
	}
}

// org:, user: and owner: scope a search the way repo: does, and GitHub reads
// them beside the repo:<owner>/<name> SearchRepositoryIssues adds as "either"
// too, so forwarding one would select issues from repositories outside the
// configured ones (#1054). Like repo:, they are withheld and reported.
func TestSearchIssuesForTriage_ScopeQualifierIsNotForwardedAndIsReported(t *testing.T) {
	for _, token := range []string{"org:other", "-org:other", "ORG:other", "user:someone", "-user:someone", "owner:someone", "-OWNER:someone"} {
		t.Run(token, func(t *testing.T) {
			mock := &mockTriageClient{
				issues: []api.Issue{{Number: 1, State: "OPEN", Labels: []api.Label{{Name: "bug"}}}},
			}
			cfg := &config.Config{Repositories: []string{"owner/one", "owner/two"}}

			oldErr := os.Stderr
			r, w, _ := os.Pipe()
			os.Stderr = w
			issues, err := searchIssuesForTriage(mock, cfg, "is:open "+token+" label:bug", "")
			_ = w.Close()
			os.Stderr = oldErr
			var stderr bytes.Buffer
			_, _ = io.Copy(&stderr, r)

			if err != nil {
				t.Fatalf("searchIssuesForTriage() error = %v", err)
			}
			if strings.Contains(strings.ToLower(mock.lastSearchFilters.Search), strings.ToLower(strings.TrimPrefix(token, "-"))) {
				t.Errorf("SearchFilters.Search = %q: the scope token %q must not be forwarded", mock.lastSearchFilters.Search, token)
			}
			if len(issues) != 2 {
				t.Errorf("expected one issue from each of the two configured repositories, got %d", len(issues))
			}

			out := stderr.String()
			for _, want := range []string{token, "not applied", "owner/one", "owner/two"} {
				if !strings.Contains(out, want) {
					t.Errorf("stderr should contain %q, got %q", want, out)
				}
			}
		})
	}
}

// The client-side check reads state from whole tokens too: "-is:closed" asks
// for issues that are not closed, so an open issue matches.
func TestMatchesTriageQuery_StateIsReadFromWholeTokens(t *testing.T) {
	tests := []struct {
		name   string
		state  string
		query  string
		expect bool
	}{
		{"open issue, negated closed", "OPEN", "-is:closed", true},
		{"closed issue, negated open", "CLOSED", "-is:open", true},
		{"open issue, token starting with is:closed", "OPEN", "is:closedish", true},
		{"closed issue, whole is:open", "CLOSED", "is:open", false},
		{"open issue, whole is:closed", "OPEN", "is:closed", false},
		{"open issue, state:closed", "OPEN", "state:closed", false},
		{"closed issue, is:all", "CLOSED", "is:all", true},
		{"open issue, negated open", "OPEN", "-is:open", false},
		{"closed issue, negated closed", "CLOSED", "-is:closed", false},
		{"open issue, upper-case is:CLOSED", "OPEN", "is:CLOSED", false},
		{"closed issue, state:all", "CLOSED", "state:all", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issue := api.Issue{State: tt.state}
			if got := matchesTriageQuery(issue, tt.query); got != tt.expect {
				t.Errorf("matchesTriageQuery(state %s, %q) = %v, want %v", tt.state, tt.query, got, tt.expect)
			}
		})
	}
}

// ============================================================================
// Search API Optimization Tests
// ============================================================================

func TestSearchIssuesForTriage_UsesSearchAPIWithLabels(t *testing.T) {
	mock := &mockTriageClient{
		searchIssues: []api.Issue{
			{Number: 1, Title: "Bug fix", State: "OPEN", Labels: []api.Label{{Name: "bug"}}},
		},
	}

	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	// Query with label should use Search API
	issues, err := searchIssuesForTriage(mock, cfg, "is:open label:bug", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !mock.searchIssuesCalled {
		t.Error("expected SearchRepositoryIssues to be called when query has labels")
	}

	if mock.getIssuesCalled {
		t.Error("GetRepositoryIssues should not be called when Search API is used")
	}

	// Verify search filters were set correctly
	if len(mock.lastSearchFilters.Labels) != 1 || mock.lastSearchFilters.Labels[0] != "bug" {
		t.Errorf("expected Labels=[bug], got %v", mock.lastSearchFilters.Labels)
	}

	if len(issues) != 1 {
		t.Errorf("expected 1 issue, got %d", len(issues))
	}
}

func TestSearchIssuesForTriage_UsesSearchAPIWithNegatedLabels(t *testing.T) {
	mock := &mockTriageClient{
		searchIssues: []api.Issue{
			{Number: 1, Title: "Untriaged Issue", State: "OPEN", Labels: []api.Label{}},
		},
	}

	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	// Query with negated label should use Search API
	issues, err := searchIssuesForTriage(mock, cfg, "is:open -label:triaged", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !mock.searchIssuesCalled {
		t.Error("expected SearchRepositoryIssues to be called when query has negated labels")
	}

	// Verify negated labels were passed in Search field
	if !strings.Contains(mock.lastSearchFilters.Search, "-label:triaged") {
		t.Errorf("expected Search to contain '-label:triaged', got %q", mock.lastSearchFilters.Search)
	}

	if len(issues) != 1 {
		t.Errorf("expected 1 issue, got %d", len(issues))
	}
}

func TestSearchIssuesForTriage_UsesSearchAPIWithoutLabels(t *testing.T) {
	mock := &mockTriageClient{
		issues: []api.Issue{
			{Number: 1, Title: "Open Issue", State: "OPEN"},
		},
	}

	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	// A query without labels uses the Search API too (#1028)
	issues, err := searchIssuesForTriage(mock, cfg, "is:open", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !mock.searchIssuesCalled {
		t.Error("expected SearchRepositoryIssues to be called for a query without labels")
	}

	if mock.getIssuesCalled {
		t.Error("GetRepositoryIssues should not be called when the search succeeds")
	}

	if len(issues) != 1 {
		t.Errorf("expected 1 issue, got %d", len(issues))
	}
}

func TestSearchIssuesForTriage_FallsBackOnSearchAPIError(t *testing.T) {
	mock := &mockTriageClient{
		searchIssuesError: fmt.Errorf("search API error"),
		issues: []api.Issue{
			{Number: 1, Title: "Open Issue", State: "OPEN"},
		},
	}

	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	// A state-only query falls back to GetRepositoryIssues on Search API
	// error; a query with a label filter does not (#1029).
	issues, err := searchIssuesForTriage(mock, cfg, "is:open", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !mock.searchIssuesCalled {
		t.Error("expected SearchRepositoryIssues to be attempted")
	}

	if !mock.getIssuesCalled {
		t.Error("expected GetRepositoryIssues to be called as fallback")
	}

	// Should return the issue from fallback
	if len(issues) != 1 {
		t.Errorf("expected 1 issue from fallback, got %d", len(issues))
	}
}

func TestSearchIssuesForTriage_SearchAPIWithClosedState(t *testing.T) {
	mock := &mockTriageClient{
		searchIssues: []api.Issue{
			{Number: 1, Title: "Closed Bug", State: "CLOSED", Labels: []api.Label{{Name: "bug"}}},
		},
	}

	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	issues, err := searchIssuesForTriage(mock, cfg, "is:closed label:bug", "")
	if err != nil {
		t.Fatalf("searchIssuesForTriage() error = %v", err)
	}

	if !mock.searchIssuesCalled {
		t.Error("expected SearchRepositoryIssues to be called")
	}

	// Verify state was passed correctly
	if mock.lastSearchFilters.State != "closed" {
		t.Errorf("expected State=closed, got %q", mock.lastSearchFilters.State)
	}

	if len(issues) != 1 {
		t.Errorf("expected 1 issue, got %d", len(issues))
	}
}

// ============================================================================
// matchesTriageQuery Tests
// ============================================================================

func TestMatchesTriageQuery_PositiveLabel(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "bug"}}}
	if !matchesTriageQuery(issue, "label:bug") {
		t.Error("Expected match for issue with label:bug")
	}
}

func TestMatchesTriageQuery_PositiveLabelMissing(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "enhancement"}}}
	if matchesTriageQuery(issue, "label:bug") {
		t.Error("Expected no match for issue without label:bug")
	}
}

func TestMatchesTriageQuery_NegativeLabel(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "triaged"}}}
	if matchesTriageQuery(issue, "-label:triaged") {
		t.Error("Expected no match for issue with excluded label")
	}
}

func TestMatchesTriageQuery_MixedLabels(t *testing.T) {
	// Regression: both positive and negative labels must be checked independently
	issue := api.Issue{Labels: []api.Label{{Name: "bug"}}}
	if !matchesTriageQuery(issue, "label:bug -label:triaged") {
		t.Error("Expected match: has 'bug', doesn't have 'triaged'")
	}
}

func TestMatchesTriageQuery_MixedLabels_PositiveMissing(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{}}
	if matchesTriageQuery(issue, "label:bug -label:triaged") {
		t.Error("Expected no match: missing required 'bug' label")
	}
}

func TestMatchesTriageQuery_MixedLabels_NegativePresent(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "bug"}, {Name: "triaged"}}}
	if matchesTriageQuery(issue, "label:bug -label:triaged") {
		t.Error("Expected no match: has excluded 'triaged' label")
	}
}

// GitHub's label: qualifier matches label names case-insensitively, so the
// Search API returns an issue labelled 'bug' for 'label:Bug'; the cross-check
// must not then discard it (#1052).
func TestMatchesTriageQuery_PositiveLabelMatchesIgnoringCase(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "bug"}}}
	if !matchesTriageQuery(issue, "label:Bug") {
		t.Error("Expected match: 'label:Bug' names the issue's 'bug' label, ignoring case as GitHub does")
	}
}

// Likewise -label:Triaged excludes an issue labelled 'triaged' (#1052).
func TestMatchesTriageQuery_NegativeLabelMatchesIgnoringCase(t *testing.T) {
	issue := api.Issue{Labels: []api.Label{{Name: "triaged"}}}
	if matchesTriageQuery(issue, "-label:Triaged") {
		t.Error("Expected no match: '-label:Triaged' names the issue's 'triaged' label, ignoring case as GitHub does")
	}
}

// Triage reported per-issue failures on stderr and returned nil, so a run that
// failed some or all of its issues exited 0 (#980). Some failing is a partial
// success; all failing is a failure.
func TestRunTriageWithDeps_PerIssueFailuresSetExitCode(t *testing.T) {
	makeConfig := func() *config.Config {
		return &config.Config{
			Project:      config.Project{Owner: "test-owner", Number: 1},
			Repositories: []string{"test-owner/test-repo"},
			Triage: map[string]config.Triage{
				"tracked": {Query: "is:open", Apply: config.TriageApply{Labels: []string{"triaged"}}},
			},
		}
	}
	modes := map[string]struct {
		args []string
		opts *triageOptions
	}{
		"config": {args: []string{"tracked"}, opts: &triageOptions{}},
		"ad-hoc": {args: nil, opts: &triageOptions{query: "is:open", apply: "status:backlog"}},
	}
	failures := map[string]struct {
		failFor     map[string]error
		wantPartial bool
	}{
		"some issues fail":  {failFor: map[string]error{"issue-2": fmt.Errorf("add failed")}, wantPartial: true},
		"every issue fails": {failFor: map[string]error{"issue-1": fmt.Errorf("add failed"), "issue-2": fmt.Errorf("add failed")}, wantPartial: false},
	}
	for modeName, mode := range modes {
		for failName, fc := range failures {
			t.Run(modeName+"/"+failName, func(t *testing.T) {
				mock := &mockTriageClient{
					project:            &api.Project{ID: "proj-1"},
					addToProjectItemID: "item-1",
					addToProjectErrFor: fc.failFor,
					issues: []api.Issue{
						{ID: "issue-1", Number: 1, Title: "One", State: "OPEN"},
						{ID: "issue-2", Number: 2, Title: "Two", State: "OPEN"},
					},
				}
				cmd := newTriageCommand()
				cmd.SetOut(new(bytes.Buffer))
				cmd.SetErr(new(bytes.Buffer))

				err := runTriageWithDeps(cmd, mode.args, mode.opts, makeConfig(), mock)

				if err == nil {
					t.Fatal("expected an error when issues fail, got nil")
				}
				if got := api.IsPartialSuccess(err); got != fc.wantPartial {
					t.Errorf("IsPartialSuccess = %v, want %v; err: %v", got, fc.wantPartial, err)
				}
				if !strings.Contains(err.Error(), "#2") {
					t.Errorf("expected the error to name the failed issue #2, got: %v", err)
				}
			})
		}
	}
}

// triage --json reported status "completed" with every matched issue even
// when some or all of them failed, contradicting the exit code (#1004). The
// summary now reports partial/failed, names the failed numbers and lists
// only the issues that were processed.
func TestRunTriageWithDeps_JSONSummaryReflectsPerIssueFailures(t *testing.T) {
	makeConfig := func() *config.Config {
		return &config.Config{
			Project:      config.Project{Owner: "test-owner", Number: 1},
			Repositories: []string{"test-owner/test-repo"},
			Triage: map[string]config.Triage{
				"tracked": {Query: "is:open", Apply: config.TriageApply{Labels: []string{"triaged"}}},
			},
		}
	}
	modes := map[string]struct {
		args []string
		opts func() *triageOptions
	}{
		"config": {args: []string{"tracked"}, opts: func() *triageOptions { return &triageOptions{json: true} }},
		"ad-hoc": {args: nil, opts: func() *triageOptions {
			return &triageOptions{json: true, query: "is:open", apply: "status:backlog"}
		}},
	}
	cases := map[string]struct {
		failFor       map[string]error
		wantStatus    string
		wantFailed    []int
		wantIssues    []int
		wantProcessed int
		wantErr       bool
	}{
		"no issue fails": {
			failFor:    nil,
			wantStatus: "completed", wantFailed: []int{}, wantIssues: []int{1, 2}, wantProcessed: 2,
		},
		"some issues fail": {
			failFor:    map[string]error{"issue-2": fmt.Errorf("add failed")},
			wantStatus: "partial", wantFailed: []int{2}, wantIssues: []int{1}, wantProcessed: 1, wantErr: true,
		},
		"every issue fails": {
			failFor:    map[string]error{"issue-1": fmt.Errorf("add failed"), "issue-2": fmt.Errorf("add failed")},
			wantStatus: "failed", wantFailed: []int{1, 2}, wantIssues: []int{}, wantProcessed: 0, wantErr: true,
		},
	}
	for modeName, mode := range modes {
		for caseName, tc := range cases {
			t.Run(modeName+"/"+caseName, func(t *testing.T) {
				mock := &mockTriageClient{
					project:            &api.Project{ID: "proj-1"},
					addToProjectItemID: "item-1",
					addToProjectErrFor: tc.failFor,
					issues: []api.Issue{
						{ID: "issue-1", Number: 1, Title: "One", State: "OPEN"},
						{ID: "issue-2", Number: 2, Title: "Two", State: "OPEN"},
					},
				}
				cmd := newTriageCommand()
				out := new(bytes.Buffer)
				cmd.SetOut(out)
				cmd.SetErr(new(bytes.Buffer))

				err := runTriageWithDeps(cmd, mode.args, mode.opts(), makeConfig(), mock)
				if (err != nil) != tc.wantErr {
					t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
				}

				// The JSON document is the indented object on the out writer.
				raw := out.String()
				start := strings.Index(raw, "{\n")
				if start < 0 {
					t.Fatalf("no JSON document in output:\n%s", raw)
				}
				var doc struct {
					Status         string `json:"status"`
					Count          int    `json:"count"`
					ProcessedCount *int   `json:"processedCount"`
					FailedCount    *int   `json:"failedCount"`
					Failed         []int  `json:"failed"`
					Issues         []struct {
						Number int `json:"number"`
					} `json:"issues"`
				}
				if err := json.Unmarshal([]byte(raw[start:]), &doc); err != nil {
					t.Fatalf("invalid JSON: %v\n%s", err, raw[start:])
				}

				if doc.Status != tc.wantStatus {
					t.Errorf("status = %q, want %q", doc.Status, tc.wantStatus)
				}
				if doc.FailedCount == nil || *doc.FailedCount != len(tc.wantFailed) {
					t.Errorf("failedCount = %v, want %d", doc.FailedCount, len(tc.wantFailed))
				}
				if doc.ProcessedCount == nil || *doc.ProcessedCount != tc.wantProcessed {
					t.Errorf("processedCount = %v, want %d", doc.ProcessedCount, tc.wantProcessed)
				}
				if doc.Failed == nil {
					t.Errorf("failed must be emitted as an array, got null or missing")
				}
				if fmt.Sprint(doc.Failed) != fmt.Sprint(tc.wantFailed) {
					t.Errorf("failed = %v, want %v", doc.Failed, tc.wantFailed)
				}
				gotIssues := make([]int, 0, len(doc.Issues))
				for _, i := range doc.Issues {
					gotIssues = append(gotIssues, i.Number)
				}
				if fmt.Sprint(gotIssues) != fmt.Sprint(tc.wantIssues) {
					t.Errorf("issues = %v, want only processed %v", gotIssues, tc.wantIssues)
				}
				if doc.Count != len(tc.wantIssues) {
					t.Errorf("count = %d, want %d", doc.Count, len(tc.wantIssues))
				}
			})
		}
	}
}

// With --json, stdout carries the JSON document and nothing else: the
// per-issue "Processed #N" progress lines must not precede it (#963).
func TestRunTriageWithDeps_JSONWithMatchesWritesOnlyJSONToStdout(t *testing.T) {
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
		Triage: map[string]config.Triage{
			"tracked": {Query: "is:open", Apply: config.TriageApply{Labels: []string{"triaged"}}},
		},
	}
	modes := map[string]struct {
		args []string
		opts *triageOptions
	}{
		"config": {args: []string{"tracked"}, opts: &triageOptions{json: true}},
		"ad-hoc": {args: nil, opts: &triageOptions{json: true, query: "is:open", apply: "status:backlog"}},
	}
	for name, mode := range modes {
		t.Run(name, func(t *testing.T) {
			mock := &mockTriageClient{
				project:            &api.Project{ID: "proj-1"},
				addToProjectItemID: "item-1",
				issues: []api.Issue{
					{ID: "issue-1", Number: 1, Title: "One", State: "OPEN"},
					{ID: "issue-2", Number: 2, Title: "Two", State: "OPEN"},
				},
			}
			cmd := newTriageCommand()
			out := new(bytes.Buffer)
			cmd.SetOut(out)
			cmd.SetErr(new(bytes.Buffer))

			if err := runTriageWithDeps(cmd, mode.args, mode.opts, cfg, mock); err != nil {
				t.Fatalf("runTriageWithDeps() error = %v", err)
			}

			var doc map[string]interface{}
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Errorf("stdout is not a single JSON document: %v\n%s", err, out.String())
			}
		})
	}
}

// #1111: issue titles are text other users can write.
func runTriageTableFor(t *testing.T, title string) string {
	t.Helper()
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := outputTriageTable(cmd, []api.Issue{{Number: 1, Title: title, State: "OPEN"}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return buf.String()
}

func TestOutputTriageTable_StripsControlCharsFromTitle(t *testing.T) {
	out := runTriageTableFor(t, hostileTitle)

	assertStrippedOutput(t, out, hostileTitleStripped+"  ")
}

// The title is stripped before it is truncated, so what is removed does not
// count toward the width, and truncation leaves no part of a rune behind.
func TestOutputTriageTable_TruncatesTheStrippedTitle(t *testing.T) {
	out := runTriageTableFor(t, "\x1b\u009b\x7f"+strings.Repeat("x", 43))
	assertStrippedOutput(t, out, strings.Repeat("x", 43)+"  ")

	out = runTriageTableFor(t, strings.Repeat("x", 41)+"日"+strings.Repeat("y", 10))
	assertStrippedOutput(t, out, strings.Repeat("x", 41)+"...")
}

func TestProcessTriageIssues_StripsControlCharsFromTitle(t *testing.T) {
	mock := &mockTriageClient{addToProjectItemID: "item-1"}
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)

	err := processTriageIssues(cmd, &triageOptions{}, &config.Config{}, mock, &api.Project{ID: "proj-1"},
		[]api.Issue{{ID: "i1", Number: 1, Title: hostileTitle}}, "ad-hoc", &config.Triage{})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertStrippedOutput(t, buf.String(), "Processed #1: "+hostileTitleStripped+"\n")
}

func TestOutputTriageJSON_KeepsTitleAsReceived(t *testing.T) {
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := outputTriageJSON(cmd, []api.Issue{{Number: 1, Title: hostileTitle}}, "dry-run", "ad-hoc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got triageJSONOutput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, buf.String())
	}
	if len(got.Issues) != 1 || got.Issues[0].Title != hostileTitle {
		t.Errorf("JSON title changed: %q", buf.String())
	}
}

// #1113: label names are text other users can write.
func hostileLabelIssue() []api.Issue {
	return []api.Issue{{Number: 1, Title: "T", State: "OPEN",
		Labels: []api.Label{{Name: "a" + hostileTitle}, {Name: "b" + hostileTitle}}}}
}

func TestOutputTriageTable_StripsControlCharsFromLabels(t *testing.T) {
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	if err := outputTriageTable(cmd, hostileLabelIssue()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "a"+hostileTitleStripped+", b"+hostileTitleStripped+"\n")
}

func TestOutputTriageJSON_KeepsLabelNamesAsReceived(t *testing.T) {
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := outputTriageJSON(cmd, hostileLabelIssue(), "dry-run", "ad-hoc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got triageJSONOutput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, buf.String())
	}
	want := []string{"a" + hostileTitle, "b" + hostileTitle}
	if len(got.Issues) != 1 || !reflect.DeepEqual(got.Issues[0].Labels, want) {
		t.Errorf("JSON labels changed: %q", buf.String())
	}
}

// #1160: the title limit is in terminal columns, two for a CJK character or an
// emoji, not in bytes.
func TestOutputTriageTable_TruncatesTitlesByDisplayWidth(t *testing.T) {
	tests := []struct{ name, title, want string }{
		{"CJK within the limit", strings.Repeat("漢", 22), strings.Repeat("漢", 22)},
		{"CJK over the limit", strings.Repeat("漢", 23), strings.Repeat("漢", 21) + "..."},
		{"emoji over the limit", "a" + strings.Repeat("🚀", 40), "a" + strings.Repeat("🚀", 20) + "..."},
		{"combining mark stays with its letter", strings.Repeat("e\u0301", 60), strings.Repeat("e\u0301", 42) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runTriageTableFor(t, tt.title)

			assertStrippedOutput(t, out, "  "+tt.want+"  ")
		})
	}
}

// #1160: a wide title takes two columns a character, so the columns after it are
// padded by display width. A tab in a title would move them too, and is shown as
// a space.
func TestOutputTriageTable_AlignsColumnsAfterWideTitles(t *testing.T) {
	cmd := newTriageCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := outputTriageTable(cmd, []api.Issue{
		{Number: 1, Title: "漢字🚀", State: "OPEN"},
		{Number: 2, Title: "a\tb", State: "OPEN"},
		// Every cell is kept to its line, not only the title.
		{Number: 3, Title: "c\nd", State: "OPEN", Labels: []api.Label{{Name: "e\tf\ng"}}},
		// An emoji written as a symbol and U+FE0F takes two columns.
		{Number: 4, Title: "\u26a0\ufe0f", State: "OPEN"},
		// A half-width katakana voiced mark takes a column of its own.
		{Number: 5, Title: "\uff83\uff9e", State: "OPEN"},
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "NUMBER  TITLE   STATE  LABELS\n" +
		"#1      漢字🚀  OPEN   -\n" +
		"#2      a b     OPEN   -\n" +
		"#3      c d     OPEN   e f g\n" +
		"#4      \u26a0\ufe0f      OPEN   -\n" +
		"#5      \uff83\uff9e      OPEN   -\n"
	if got := buf.String(); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

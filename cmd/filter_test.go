package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// Repositories the mock project items live in; the API reports one on every item.
var (
	testOrgRepo = api.Repository{Owner: "test-org", Name: "repo"}
	ownerRepo   = api.Repository{Owner: "owner", Name: "repo"}
)

// mockFilterClient implements filterClient for testing
type mockFilterClient struct {
	fakeAssigneeResolver
	project      *api.Project
	projectItems []api.ProjectItem

	// GetProjectFields answer
	projectFields         []api.ProjectField
	getProjectFieldsErr   error
	getProjectFieldsCalls int

	// Call tracking
	getProjectItemsCalls         int
	getProjectItemsByIssuesCalls int
	lastIssueRefs                []api.IssueRef

	// Error injection
	getProjectErr              error
	getProjectItemsErr         error
	getProjectItemsByIssuesErr error

	// GetRepositoryID answers: renamedTo maps an old "owner/repo" to the name
	// the repository has now, so both get one ID. missingRepo marks names no
	// repository answers to, repoIDErr names whose lookup fails.
	getRepoIDCalls int
	renamedTo      map[string]string
	missingRepo    map[string]bool
	repoIDErr      map[string]error
}

func (m *mockFilterClient) GetRepositoryID(owner, repo string) (string, error) {
	m.getRepoIDCalls++
	name := strings.ToLower(owner + "/" + repo)
	if err := m.repoIDErr[name]; err != nil {
		return "", err
	}
	if m.missingRepo[name] {
		return "", fmt.Errorf("failed to get repository ID: Could not resolve to a Repository with the name '%s'.", name)
	}
	if current, ok := m.renamedTo[name]; ok {
		name = current
	}
	return "R_" + name, nil
}

func newMockFilterClient() *mockFilterClient {
	return &mockFilterClient{
		project: &api.Project{
			ID:    "proj-1",
			Title: "Test Project",
		},
		projectItems: []api.ProjectItem{},
	}
}

func (m *mockFilterClient) GetProject(owner string, number int) (*api.Project, error) {
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockFilterClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	m.getProjectFieldsCalls++
	return m.projectFields, m.getProjectFieldsErr
}

func (m *mockFilterClient) GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error) {
	m.getProjectItemsCalls++
	if m.getProjectItemsErr != nil {
		return nil, m.getProjectItemsErr
	}
	return m.projectItems, nil
}

func (m *mockFilterClient) GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error) {
	m.getProjectItemsByIssuesCalls++
	m.lastIssueRefs = refs
	if m.getProjectItemsByIssuesErr != nil {
		return nil, m.getProjectItemsByIssuesErr
	}
	// Return only items matching the refs
	var result []api.ProjectItem
	refSet := make(map[int]bool)
	for _, ref := range refs {
		refSet[ref.Number] = true
	}
	for _, item := range m.projectItems {
		if item.Issue != nil && refSet[item.Issue.Number] {
			result = append(result, item)
		}
	}
	return result, nil
}

func TestFilterCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"filter", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("filter command should exist: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "filter") {
		t.Error("Expected help output to mention 'filter'")
	}
}

func TestFilterCommand_HasStatusFlag(t *testing.T) {
	cmd := NewRootCommand()
	filterCmd, _, err := cmd.Find([]string{"filter"})
	if err != nil {
		t.Fatalf("filter command not found: %v", err)
	}

	flag := filterCmd.Flags().Lookup("status")
	if flag == nil {
		t.Fatal("Expected --status flag to exist")
	}
	if flag.Shorthand != "s" {
		t.Errorf("Expected shorthand 's', got '%s'", flag.Shorthand)
	}
}

func TestFilterCommand_HasPriorityFlag(t *testing.T) {
	cmd := NewRootCommand()
	filterCmd, _, err := cmd.Find([]string{"filter"})
	if err != nil {
		t.Fatalf("filter command not found: %v", err)
	}

	flag := filterCmd.Flags().Lookup("priority")
	if flag == nil {
		t.Fatal("Expected --priority flag to exist")
	}
	if flag.Shorthand != "p" {
		t.Errorf("Expected shorthand 'p', got '%s'", flag.Shorthand)
	}
}

func TestFilterCommand_HasAssigneeFlag(t *testing.T) {
	cmd := NewRootCommand()
	filterCmd, _, err := cmd.Find([]string{"filter"})
	if err != nil {
		t.Fatalf("filter command not found: %v", err)
	}

	flag := filterCmd.Flags().Lookup("assignee")
	if flag == nil {
		t.Fatal("Expected --assignee flag to exist")
	}
	if flag.Shorthand != "a" {
		t.Errorf("Expected shorthand 'a', got '%s'", flag.Shorthand)
	}
}

func TestFilterCommand_HasLabelFlag(t *testing.T) {
	cmd := NewRootCommand()
	filterCmd, _, err := cmd.Find([]string{"filter"})
	if err != nil {
		t.Fatalf("filter command not found: %v", err)
	}

	flag := filterCmd.Flags().Lookup("label")
	if flag == nil {
		t.Fatal("Expected --label flag to exist")
	}
	if flag.Shorthand != "l" {
		t.Errorf("Expected shorthand 'l', got '%s'", flag.Shorthand)
	}
}

func TestFilterCommand_HasJSONFlag(t *testing.T) {
	cmd := NewRootCommand()
	filterCmd, _, err := cmd.Find([]string{"filter"})
	if err != nil {
		t.Fatalf("filter command not found: %v", err)
	}

	flag := filterCmd.Flags().Lookup("json")
	if flag == nil {
		t.Fatal("Expected --json flag to exist")
	}
	if flag.Value.Type() != "bool" {
		t.Errorf("Expected --json to be bool, got %s", flag.Value.Type())
	}
}

func TestFilterCommand_HelpText(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"filter", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("filter help failed: %v", err)
	}

	output := buf.String()

	// Should mention piping from gh issue list
	if !strings.Contains(output, "gh issue list") {
		t.Error("Expected help to mention 'gh issue list'")
	}

	// Should have example usage
	if !strings.Contains(output, "Example") {
		t.Error("Expected help to have Example section")
	}
}

// An input issue is matched in the repository its url names, so an example that
// pipes another repository's issues has to request url (#1143).
func TestFilterExamples_OtherRepositoryRequestsURL(t *testing.T) {
	docs, err := os.ReadFile("../docs/commands.md")
	if err != nil {
		t.Fatal(err)
	}
	otherRepo := regexp.MustCompile(`gh issue list .*(-R|--repo)[ =].*\| *gh pmu filter`)
	jsonFields := regexp.MustCompile(`gh issue list [^|]*--json[ =](\S+)`)

	for source, text := range map[string]string{
		"filter help":      newFilterCommand().Long,
		"docs/commands.md": string(docs),
	} {
		examples := 0
		for _, line := range strings.Split(text, "\n") {
			if !otherRepo.MatchString(line) {
				continue
			}
			examples++
			fields := jsonFields.FindStringSubmatch(line)
			if fields == nil || !slices.Contains(strings.Split(fields[1], ","), "url") {
				t.Errorf("%s: example does not request url: %s", source, strings.TrimSpace(line))
			}
		}
		if examples == 0 {
			t.Errorf("%s: no example pipes another repository's issues", source)
		}
	}
}

// ============================================================================
// hasFieldValue Tests
// ============================================================================

func TestHasFieldValue_Filter(t *testing.T) {
	tests := []struct {
		name      string
		item      api.ProjectItem
		fieldName string
		value     string
		want      bool
	}{
		{
			name: "exact match",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "In Progress"},
				},
			},
			fieldName: "Status",
			value:     "In Progress",
			want:      true,
		},
		{
			name: "case insensitive field",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "Ready"},
				},
			},
			fieldName: "status",
			value:     "Ready",
			want:      true,
		},
		{
			name: "case insensitive value",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "In Progress"},
				},
			},
			fieldName: "Status",
			value:     "in progress",
			want:      true,
		},
		{
			name: "no match",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "Done"},
				},
			},
			fieldName: "Status",
			value:     "Ready",
			want:      false,
		},
		{
			name:      "empty field values",
			item:      api.ProjectItem{},
			fieldName: "Status",
			value:     "Ready",
			want:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hasFieldValue(tt.item, tt.fieldName, tt.value)
			if got != tt.want {
				t.Errorf("hasFieldValue() = %v, want %v", got, tt.want)
			}
		})
	}
}

// ============================================================================
// hasAssignee Tests
// ============================================================================

func TestHasAssignee(t *testing.T) {
	tests := []struct {
		name     string
		issue    FilterInput
		assignee string
		want     bool
	}{
		{
			name: "exact match",
			issue: FilterInput{
				Assignees: []User{{Login: "user1"}},
			},
			assignee: "user1",
			want:     true,
		},
		{
			name: "case insensitive",
			issue: FilterInput{
				Assignees: []User{{Login: "User1"}},
			},
			assignee: "user1",
			want:     true,
		},
		{
			name: "multiple assignees",
			issue: FilterInput{
				Assignees: []User{{Login: "user1"}, {Login: "user2"}},
			},
			assignee: "user2",
			want:     true,
		},
		{
			name: "no match",
			issue: FilterInput{
				Assignees: []User{{Login: "user1"}},
			},
			assignee: "user3",
			want:     false,
		},
		{
			name:     "empty assignees",
			issue:    FilterInput{},
			assignee: "user1",
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hasAssignee(tt.issue, tt.assignee)
			if got != tt.want {
				t.Errorf("hasAssignee() = %v, want %v", got, tt.want)
			}
		})
	}
}

// ============================================================================
// hasLabel Tests
// ============================================================================

func TestHasLabel(t *testing.T) {
	tests := []struct {
		name  string
		issue FilterInput
		label string
		want  bool
	}{
		{
			name: "exact match",
			issue: FilterInput{
				Labels: []Label{{Name: "bug"}},
			},
			label: "bug",
			want:  true,
		},
		{
			name: "case insensitive",
			issue: FilterInput{
				Labels: []Label{{Name: "Bug"}},
			},
			label: "bug",
			want:  true,
		},
		{
			name: "multiple labels",
			issue: FilterInput{
				Labels: []Label{{Name: "bug"}, {Name: "enhancement"}},
			},
			label: "enhancement",
			want:  true,
		},
		{
			name: "no match",
			issue: FilterInput{
				Labels: []Label{{Name: "bug"}},
			},
			label: "feature",
			want:  false,
		},
		{
			name:  "empty labels",
			issue: FilterInput{},
			label: "bug",
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hasLabel(tt.issue, tt.label)
			if got != tt.want {
				t.Errorf("hasLabel() = %v, want %v", got, tt.want)
			}
		})
	}
}

// ============================================================================
// outputFilterTable Tests
// ============================================================================

func TestOutputFilterTable_EmptyIssues(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	err := outputFilterTable(cmd, []FilterInput{})
	if err != nil {
		t.Fatalf("outputFilterTable() error = %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No matching issues found") {
		t.Errorf("Expected 'No matching issues found', got: %s", output)
	}
}

func TestOutputFilterTable_WithIssues(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	issues := []FilterInput{
		{
			Number: 42,
			Title:  "Test Issue",
			State:  "open",
		},
		{
			Number: 43,
			Title:  "Another Issue",
			State:  "closed",
		},
	}

	err := outputFilterTable(cmd, issues)
	if err != nil {
		t.Fatalf("outputFilterTable() error = %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "NUMBER\tTITLE\tSTATE") {
		t.Errorf("expected table header, got: %s", output)
	}
	for _, want := range []string{"#42", "Test Issue", "open", "#43", "Another Issue", "closed"} {
		if !strings.Contains(output, want) {
			t.Errorf("expected output to contain %q, got: %s", want, output)
		}
	}
}

func TestOutputFilterTable_TitleTruncation(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	longTitle := "This is a very long title that exceeds fifty characters and should be truncated by the table output"
	issues := []FilterInput{
		{
			Number: 42,
			Title:  longTitle,
			State:  "open",
		},
	}

	err := outputFilterTable(cmd, issues)
	if err != nil {
		t.Fatalf("outputFilterTable() error = %v", err)
	}

	output := buf.String()
	wantTruncated := longTitle[:47] + "..."
	if !strings.Contains(output, wantTruncated) {
		t.Errorf("expected truncated title %q, got: %s", wantTruncated, output)
	}
	if strings.Contains(output, longTitle) {
		t.Errorf("expected full title to be truncated, but found it in full: %s", output)
	}
}

// ============================================================================
// outputFilterJSON Tests
// ============================================================================

func TestOutputFilterJSON_EmptyIssues(t *testing.T) {
	cmd := &cobra.Command{}
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := outputFilterJSON(cmd, []FilterInput{})
	if err != nil {
		t.Fatalf("outputFilterJSON() error = %v", err)
	}
}

func TestOutputFilterJSON_WithIssues(t *testing.T) {
	cmd := &cobra.Command{}
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	issues := []FilterInput{
		{
			Number: 42,
			Title:  "Test Issue",
			State:  "open",
			URL:    "https://github.com/owner/repo/issues/42",
		},
	}

	err := outputFilterJSON(cmd, issues)
	if err != nil {
		t.Fatalf("outputFilterJSON() error = %v", err)
	}
}

// ============================================================================
// runFilterWithDeps Tests
// ============================================================================

// createTempStdin creates a temp file with the given content for use as stdin
func createTempStdin(t *testing.T, content string) *os.File {
	t.Helper()
	tmpfile, err := os.CreateTemp("", "stdin-*.json")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if _, err := tmpfile.Seek(0, 0); err != nil {
		t.Fatalf("Failed to seek temp file: %v", err)
	}
	return tmpfile
}

func TestRunFilterWithDeps_GetProjectError(t *testing.T) {
	mock := newMockFilterClient()
	mock.getProjectErr = errors.New("project not found")
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("expected 'failed to get project' error, got: %v", err)
	}
}

func TestRunFilterWithDeps_GetProjectItemsError_OnFallback(t *testing.T) {
	mock := newMockFilterClient()
	mock.getProjectItemsByIssuesErr = errors.New("targeted query failed")
	mock.getProjectItemsErr = errors.New("items not found")
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"owner/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to get project items") {
		t.Errorf("expected 'failed to get project items' error, got: %v", err)
	}
}

// #1158: a status or priority the configuration does not list is refused, as
// move refuses it, rather than matching no issue.
func TestRunFilterWithDeps_UnknownFieldValue(t *testing.T) {
	cases := map[string]struct {
		opts filterOptions
		want string
	}{
		"status":   {filterOptions{status: "redy"}, `invalid status value "redy"`},
		"priority": {filterOptions{priority: "p9"}, `invalid priority value "p9"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{
				Project:      config.Project{Owner: "test-org", Number: 1},
				Repositories: []string{"test-org/repo"},
				Fields: map[string]config.Field{
					"status":   {Field: "Status", Values: map[string]string{"ready": "Ready"}},
					"priority": {Field: "Priority", Values: map[string]string{"p1": "P1"}},
				},
			}
			stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
			defer func() { _ = os.Remove(stdin.Name()) }()
			defer func() { _ = stdin.Close() }()

			cmd := newFilterCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)
			opts := tc.opts

			err := runFilterWithDeps(cmd, &opts, cfg, newMockFilterClient(), stdin)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("a refused call printed output: %q", out.String())
			}
		})
	}
}

// #1158: the board's own name for a configured value is matched as the alias
// is, so it is accepted, in any letter case.
func TestRunFilterWithDeps_BoardNameAccepted(t *testing.T) {
	cases := map[string]filterOptions{
		"alias":                 {status: "in_progress", priority: "high", json: true},
		"board names":           {status: "In progress", priority: "P1", json: true},
		"board names, any case": {status: "in PROGRESS", priority: "p1", json: true},
		"alias in another case": {status: "In_Progress", priority: "HIGH", json: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{
				Project:      config.Project{Owner: "test-org", Number: 1},
				Repositories: []string{"owner/repo"},
				Fields: map[string]config.Field{
					"status":   {Field: "Status", Values: map[string]string{"in_progress": "In progress"}},
					"priority": {Field: "Priority", Values: map[string]string{"high": "P1"}},
				},
			}
			mock := newMockFilterClient()
			mock.projectItems = []api.ProjectItem{{
				ID:    "item-1",
				Issue: &api.Issue{Number: 1, Repository: ownerRepo},
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "In progress"},
					{Field: "Priority", Value: "P1"},
				},
			}}
			stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
			defer func() { _ = os.Remove(stdin.Name()) }()
			defer func() { _ = stdin.Close() }()

			cmd := newFilterCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			if err := runFilterWithDeps(cmd, &opts, cfg, mock, stdin); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got []FilterInput
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON: %v: %q", err, out.String())
			}
			if len(got) != 1 || got[0].Number != 1 {
				t.Errorf("filtered = %+v, want issue 1", got)
			}
		})
	}
}

// #1158: an option the board has but the config does not list, as one added
// after init, still filters; only a value known nowhere is refused.
func TestRunFilterWithDeps_UnlistedValue(t *testing.T) {
	boardFields := []api.ProjectField{
		{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Ready"}, {Name: "Blocked"}}},
		{Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "P1"}, {Name: "P9"}}},
	}
	cases := map[string]struct {
		opts      filterOptions
		fields    []api.ProjectField
		fieldsErr error
		want      int // issues filtered in, when wantErr is empty
		wantErr   string
	}{
		"board option an issue has":   {opts: filterOptions{status: "blocked"}, fields: boardFields, want: 1},
		"board option no issue has":   {opts: filterOptions{priority: "p9"}, fields: boardFields, want: 0},
		"value only the items show":   {opts: filterOptions{status: "Blocked"}, want: 1},
		"status known nowhere":        {opts: filterOptions{status: "blokced"}, fields: boardFields, wantErr: `invalid status value "blokced"`},
		"priority known nowhere":      {opts: filterOptions{priority: "p7"}, fields: boardFields, wantErr: `invalid priority value "p7"`},
		"project fields not readable": {opts: filterOptions{priority: "p9"}, fieldsErr: errors.New("502"), wantErr: "failed to get project fields: 502"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{
				Project:      config.Project{Owner: "test-org", Number: 1},
				Repositories: []string{"owner/repo"},
				Fields: map[string]config.Field{
					"status":   {Field: "Status", Values: map[string]string{"ready": "Ready"}},
					"priority": {Field: "Priority", Values: map[string]string{"p1": "P1"}},
				},
			}
			mock := newMockFilterClient()
			mock.projectFields, mock.getProjectFieldsErr = tc.fields, tc.fieldsErr
			mock.projectItems = []api.ProjectItem{{
				ID:    "item-1",
				Issue: &api.Issue{Number: 1, Repository: ownerRepo},
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "Blocked"},
					{Field: "Priority", Value: "P1"},
				},
			}}
			stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
			defer func() { _ = os.Remove(stdin.Name()) }()
			defer func() { _ = stdin.Close() }()

			cmd := newFilterCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)
			opts := tc.opts
			opts.json = true

			err := runFilterWithDeps(cmd, &opts, cfg, mock, stdin)

			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %v, want %q", err, tc.wantErr)
				}
				if out.Len() != 0 {
					t.Errorf("a refused call printed output: %q", out.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			var got []FilterInput
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON: %v: %q", err, out.String())
			}
			if len(got) != tc.want {
				t.Errorf("filtered %d issue(s), want %d", len(got), tc.want)
			}
		})
	}
}

// A value the config lists needs no look at the project's fields.
func TestRunFilterWithDeps_ListedValueFetchesNoFields(t *testing.T) {
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"owner/repo"},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{"ready": "Ready"}},
		},
	}
	mock := newMockFilterClient()
	stdin := createTempStdin(t, `[{"number": 1, "title": "Test"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	cmd.SetOut(new(bytes.Buffer))

	if err := runFilterWithDeps(cmd, &filterOptions{status: "ready"}, cfg, mock, stdin); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.getProjectFieldsCalls != 0 {
		t.Errorf("GetProjectFields called %d time(s) for a configured value", mock.getProjectFieldsCalls)
	}
}

func TestRunFilterWithDeps_EmptyInput(t *testing.T) {
	mock := newMockFilterClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, "")
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	if err == nil {
		t.Fatal("expected error for empty input")
	}
	if !strings.Contains(err.Error(), "empty input") {
		t.Errorf("expected 'empty input' error, got: %v", err)
	}
}

func TestRunFilterWithDeps_InvalidJSON(t *testing.T) {
	mock := newMockFilterClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, "not valid json")
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if !strings.Contains(err.Error(), "failed to parse JSON") {
		t.Errorf("expected 'failed to parse JSON' error, got: %v", err)
	}
}

func TestRunFilterWithDeps_NoMatchingIssues(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 99, Repository: testOrgRepo}, // Different issue number
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Ready"},
			},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Test Issue", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &filterOptions{}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No matching issues found") {
		t.Errorf("expected 'No matching issues found', got: %s", output)
	}
}

func TestRunFilterWithDeps_FilterByStatus(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 1, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Ready"},
			},
		},
		{
			Issue: &api.Issue{Number: 2, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "In Progress"},
			},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"ready": "Ready"},
			},
		},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}, {"number": 2, "title": "Issue 2", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{status: "ready"}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") || !strings.Contains(output, "Issue 1") {
		t.Errorf("expected matching issue #1 in output, got: %s", output)
	}
	if strings.Contains(output, "#2") || strings.Contains(output, "Issue 2") {
		t.Errorf("expected non-matching issue #2 (In Progress) to be filtered out, got: %s", output)
	}
}

func TestRunFilterWithDeps_FilterByPriority(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 1, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Priority", Value: "P1"},
			},
		},
		{
			Issue: &api.Issue{Number: 2, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Priority", Value: "P2"},
			},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
		Fields: map[string]config.Field{
			"priority": {
				Field:  "Priority",
				Values: map[string]string{"p1": "P1", "p2": "P2"},
			},
		},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}, {"number": 2, "title": "Issue 2", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{priority: "p1"}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") || !strings.Contains(output, "Issue 1") {
		t.Errorf("expected matching issue #1 (P1) in output, got: %s", output)
	}
	if strings.Contains(output, "#2") || strings.Contains(output, "Issue 2") {
		t.Errorf("expected non-matching issue #2 (P2) to be filtered out, got: %s", output)
	}
}

// On a board whose status/priority fields carry other names, filter reads the
// field the config maps, as list does (#1056), not the literal "Status"/"Priority".
func TestRunFilterWithDeps_FilterByStatus_UsesMappedFieldName(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 1, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Workflow Stage", Value: "Ready"},
			},
		},
		{
			Issue: &api.Issue{Number: 2, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Workflow Stage", Value: "In Progress"},
			},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Workflow Stage",
				Values: map[string]string{"ready": "Ready"},
			},
		},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}, {"number": 2, "title": "Issue 2", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{status: "ready"}
	if err := runFilterWithDeps(cmd, opts, cfg, mock, stdin); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") {
		t.Errorf("expected issue #1 (Workflow Stage=Ready) selected via the mapped status field, got: %s", output)
	}
	if strings.Contains(output, "#2") {
		t.Errorf("expected issue #2 (Workflow Stage=In Progress) to be filtered out, got: %s", output)
	}
}

func TestRunFilterWithDeps_FilterByPriority_UsesMappedFieldName(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 1, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Urgency", Value: "P1"},
			},
		},
		{
			Issue: &api.Issue{Number: 2, Repository: testOrgRepo},
			FieldValues: []api.FieldValue{
				{Field: "Urgency", Value: "P2"},
			},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
		Fields: map[string]config.Field{
			"priority": {
				Field:  "Urgency",
				Values: map[string]string{"p1": "P1", "p2": "P2"},
			},
		},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}, {"number": 2, "title": "Issue 2", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{priority: "p1"}
	if err := runFilterWithDeps(cmd, opts, cfg, mock, stdin); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") {
		t.Errorf("expected issue #1 (Urgency=P1) selected via the mapped priority field, got: %s", output)
	}
	if strings.Contains(output, "#2") {
		t.Errorf("expected issue #2 (Urgency=P2) to be filtered out, got: %s", output)
	}
}

func TestRunFilterWithDeps_FilterByAssignee(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{Issue: &api.Issue{Number: 1, Repository: testOrgRepo}},
		{Issue: &api.Issue{Number: 2, Repository: testOrgRepo}},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open", "assignees": [{"login": "user1"}]}, {"number": 2, "title": "Issue 2", "state": "open", "assignees": [{"login": "user2"}]}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{assignee: "user1"}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") || !strings.Contains(output, "Issue 1") {
		t.Errorf("expected matching issue #1 (assignee user1) in output, got: %s", output)
	}
	if strings.Contains(output, "#2") || strings.Contains(output, "Issue 2") {
		t.Errorf("expected non-matching issue #2 (assignee user2) to be filtered out, got: %s", output)
	}
}

func TestRunFilterWithDeps_FilterByLabel(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{Issue: &api.Issue{Number: 1, Repository: testOrgRepo}},
		{Issue: &api.Issue{Number: 2, Repository: testOrgRepo}},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open", "labels": [{"name": "bug"}]}, {"number": 2, "title": "Issue 2", "state": "open", "labels": [{"name": "enhancement"}]}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{label: "bug"}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "#1") || !strings.Contains(output, "Issue 1") {
		t.Errorf("expected matching issue #1 (label bug) in output, got: %s", output)
	}
	if strings.Contains(output, "#2") || strings.Contains(output, "Issue 2") {
		t.Errorf("expected non-matching issue #2 (label enhancement) to be filtered out, got: %s", output)
	}
}

func TestRunFilterWithDeps_JSONOutput(t *testing.T) {
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{
			Issue: &api.Issue{Number: 1, Repository: testOrgRepo},
		},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &filterOptions{json: true}
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got []FilterInput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("expected valid JSON output, got parse error %v for: %s", err, buf.String())
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 issue in JSON output, got %d: %s", len(got), buf.String())
	}
	if got[0].Number != 1 || got[0].Title != "Issue 1" {
		t.Errorf("expected JSON issue #1 'Issue 1', got #%d %q", got[0].Number, got[0].Title)
	}
}

// ============================================================================
// Targeted Query Optimization Tests (Issue #545)
// ============================================================================

func TestRunFilterWithDeps_UsesTargetedQuery_WithURL(t *testing.T) {
	// ARRANGE - Input with URL should use targeted query
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{Issue: &api.Issue{Number: 1, Repository: ownerRepo}},
		{Issue: &api.Issue{Number: 2, Repository: ownerRepo}},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}

	// Input with URLs allows targeted query
	stdin := createTempStdin(t, `[
		{"number": 1, "title": "Issue 1", "state": "open", "url": "https://github.com/owner/repo/issues/1"},
		{"number": 2, "title": "Issue 2", "state": "open", "url": "https://github.com/owner/repo/issues/2"}
	]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}

	// ACT
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	// ASSERT
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// Should use targeted query, not full fetch
	if mock.getProjectItemsByIssuesCalls != 1 {
		t.Errorf("Expected 1 GetProjectItemsByIssues call, got %d", mock.getProjectItemsByIssuesCalls)
	}
	if mock.getProjectItemsCalls != 0 {
		t.Errorf("Expected 0 GetProjectItems calls (should use targeted), got %d", mock.getProjectItemsCalls)
	}
	// Should have built refs from URLs
	if len(mock.lastIssueRefs) != 2 {
		t.Errorf("Expected 2 issue refs, got %d", len(mock.lastIssueRefs))
	}
}

func TestRunFilterWithDeps_UsesTargetedQuery_WithConfigRepo(t *testing.T) {
	// ARRANGE - Input without URL falls back to config repo
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{Issue: &api.Issue{Number: 1, Repository: api.Repository{Owner: "fallback-owner", Name: "fallback-repo"}}},
	}
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"fallback-owner/fallback-repo"},
	}

	// Input without URLs - should fall back to config repo
	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}

	// ACT
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	// ASSERT
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// Should use targeted query with fallback repo
	if mock.getProjectItemsByIssuesCalls != 1 {
		t.Errorf("Expected 1 GetProjectItemsByIssues call, got %d", mock.getProjectItemsByIssuesCalls)
	}
	if len(mock.lastIssueRefs) != 1 {
		t.Errorf("Expected 1 issue ref, got %d", len(mock.lastIssueRefs))
	}
	if mock.lastIssueRefs[0].Owner != "fallback-owner" {
		t.Errorf("Expected owner 'fallback-owner', got %s", mock.lastIssueRefs[0].Owner)
	}
}

func TestRunFilterWithDeps_FallsBackToFullFetch_OnTargetedError(t *testing.T) {
	// ARRANGE - Targeted query fails, should fall back to full fetch
	mock := newMockFilterClient()
	mock.projectItems = []api.ProjectItem{
		{Issue: &api.Issue{Number: 1, Repository: ownerRepo}},
	}
	mock.getProjectItemsByIssuesErr = errors.New("targeted query failed")
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"owner/repo"},
	}

	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}

	// ACT
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	// ASSERT
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// Should have tried targeted first, then fallen back
	if mock.getProjectItemsByIssuesCalls != 1 {
		t.Errorf("Expected 1 GetProjectItemsByIssues call, got %d", mock.getProjectItemsByIssuesCalls)
	}
	if mock.getProjectItemsCalls != 1 {
		t.Errorf("Expected 1 GetProjectItems call (fallback), got %d", mock.getProjectItemsCalls)
	}
}

func TestRunFilterWithDeps_ErrorsWhenNoRefsBuilt(t *testing.T) {
	// ARRANGE - No URL and no config repo - should error (not silently fall back)
	mock := newMockFilterClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{}, // No repos configured
	}

	// No URL in input
	stdin := createTempStdin(t, `[{"number": 1, "title": "Issue 1", "state": "open"}]`)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	cmd := newFilterCommand()
	opts := &filterOptions{}

	// ACT
	err := runFilterWithDeps(cmd, opts, cfg, mock, stdin)

	// ASSERT - should return error instead of silently falling back to full scan
	if err == nil {
		t.Fatal("Expected error when no issue refs can be built")
	}
	if !strings.Contains(err.Error(), "no repositories configured") {
		t.Errorf("Expected 'no repositories configured' error, got: %v", err)
	}
	// Should NOT have called GetProjectItems (no silent fallback)
	if mock.getProjectItemsCalls != 0 {
		t.Errorf("Expected 0 GetProjectItems calls (no silent fallback), got %d", mock.getProjectItemsCalls)
	}
}

func TestParseRepoFromURL(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		wantOwner string
		wantRepo  string
	}{
		{
			name:      "standard URL",
			url:       "https://github.com/owner/repo/issues/123",
			wantOwner: "owner",
			wantRepo:  "repo",
		},
		{
			name:      "HTTP URL",
			url:       "http://github.com/owner/repo/issues/123",
			wantOwner: "owner",
			wantRepo:  "repo",
		},
		{
			name:      "empty URL",
			url:       "",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "invalid URL",
			url:       "not-a-url",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "Enterprise host URL",
			url:       "https://github.example.com/owner/repo/issues/123",
			wantOwner: "owner",
			wantRepo:  "repo",
		},
		{
			name:      "pull request URL",
			url:       "https://github.example.com/owner/repo/pull/123",
			wantOwner: "owner",
			wantRepo:  "repo",
		},
		{
			name:      "REST API URL is not read as a web path",
			url:       "https://api.github.com/repos/owner/repo/issues/123",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "Enterprise REST API URL is not read as a web path",
			url:       "https://github.example.com/api/v3/repos/owner/repo/issues/123",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "REST API URL of a repository named issues",
			url:       "https://api.github.com/repos/owner/issues/issues/5",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "REST API URL of a repository named pull",
			url:       "https://api.github.com/repos/owner/pull/issues/5",
			wantOwner: "",
			wantRepo:  "",
		},
		{
			name:      "web URL of a repository named issues",
			url:       "https://github.com/owner/issues/issues/5",
			wantOwner: "owner",
			wantRepo:  "issues",
		},
		{
			name:      "URL with a comment anchor",
			url:       "https://github.com/owner/repo/issues/5#issuecomment-1",
			wantOwner: "owner",
			wantRepo:  "repo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotOwner, gotRepo := parseRepoFromURL(tt.url)
			if gotOwner != tt.wantOwner {
				t.Errorf("parseRepoFromURL() owner = %v, want %v", gotOwner, tt.wantOwner)
			}
			if gotRepo != tt.wantRepo {
				t.Errorf("parseRepoFromURL() repo = %v, want %v", gotRepo, tt.wantRepo)
			}
		})
	}
}

func TestBuildIssueRefsFromInput(t *testing.T) {
	tests := []struct {
		name     string
		issues   []FilterInput
		cfg      *config.Config
		wantLen  int
		wantRepo string
	}{
		{
			name: "with URL",
			issues: []FilterInput{
				{Number: 1, URL: "https://github.com/url-owner/url-repo/issues/1"},
			},
			cfg:      &config.Config{Repositories: []string{"config-owner/config-repo"}},
			wantLen:  1,
			wantRepo: "url-repo",
		},
		{
			name: "fallback to config",
			issues: []FilterInput{
				{Number: 1, URL: ""},
			},
			cfg:      &config.Config{Repositories: []string{"config-owner/config-repo"}},
			wantLen:  1,
			wantRepo: "config-repo",
		},
		{
			name: "no repo available",
			issues: []FilterInput{
				{Number: 1, URL: ""},
			},
			cfg:      &config.Config{Repositories: []string{}},
			wantLen:  0,
			wantRepo: "",
		},
		{
			name: "skip zero number",
			issues: []FilterInput{
				{Number: 0, URL: "https://github.com/owner/repo/issues/0"},
			},
			cfg:      &config.Config{Repositories: []string{"owner/repo"}},
			wantLen:  0,
			wantRepo: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refs := buildIssueRefsFromInput(tt.issues, tt.cfg)
			if len(refs) != tt.wantLen {
				t.Errorf("buildIssueRefsFromInput() len = %v, want %v", len(refs), tt.wantLen)
			}
			if tt.wantLen > 0 && refs[0].Repo != tt.wantRepo {
				t.Errorf("buildIssueRefsFromInput() repo = %v, want %v", refs[0].Repo, tt.wantRepo)
			}
		})
	}
}

// ============================================================================
// hasPipedInput Tests
// ============================================================================

func TestHasPipedInput_NilFile(t *testing.T) {
	// Simulates os.Stdin.Stat() returning error (nil stat)
	result := hasPipedInput(nil)
	if result != false {
		t.Error("Expected false for nil file (graceful fallback)")
	}
}

func TestHasPipedInput_RegularFile(t *testing.T) {
	// A temp file is not a character device, so it simulates piped input
	tmpfile, err := os.CreateTemp("", "test-stdin-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	defer func() { _ = tmpfile.Close() }()

	if _, err := tmpfile.WriteString("test data"); err != nil {
		t.Fatal(err)
	}
	if _, err := tmpfile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}

	result := hasPipedInput(tmpfile)
	if result != true {
		t.Error("Expected true for regular file (piped input)")
	}
}

// ============================================================================
// Streaming JSON parse equivalence tests
// ============================================================================

func TestStreamingJSONParse_ValidArray(t *testing.T) {
	jsonData := `[{"number":1,"title":"Test","url":"https://github.com/o/r/issues/1"},{"number":2,"title":"Test2","url":"https://github.com/o/r/issues/2"}]`

	stdin := createTempStdin(t, jsonData)
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	mock := newMockFilterClient()
	mock.project = &api.Project{ID: "proj-1", Title: "Test"}
	cfg := &config.Config{
		Project:      config.Project{Owner: "o", Number: 1},
		Repositories: []string{"o/r"},
	}
	opts := &filterOptions{status: "backlog"}

	// Should parse without error — validates streaming decoder handles valid JSON
	err := runFilterWithDeps(newFilterCommand(), opts, cfg, mock, stdin)
	// May error on "no items matched" but should NOT error on JSON parse
	if err != nil && strings.Contains(err.Error(), "failed to parse JSON") {
		t.Errorf("Streaming JSON parse failed: %v", err)
	}
}

func TestStreamingJSONParse_EmptyStdin(t *testing.T) {
	stdin := createTempStdin(t, "")
	defer func() { _ = os.Remove(stdin.Name()) }()
	defer func() { _ = stdin.Close() }()

	mock := newMockFilterClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "o", Number: 1},
		Repositories: []string{"o/r"},
	}
	opts := &filterOptions{}

	err := runFilterWithDeps(newFilterCommand(), opts, cfg, mock, stdin)
	if err == nil {
		t.Fatal("Expected error for empty stdin")
	}
	if !strings.Contains(err.Error(), "empty input") {
		t.Errorf("Expected 'empty input' error, got: %v", err)
	}
}

// #1111: issue titles are text other users can write.
func runFilterTableFor(t *testing.T, title string) string {
	t.Helper()
	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := outputFilterTable(cmd, []FilterInput{{Number: 1, Title: title, State: "OPEN"}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return buf.String()
}

func TestOutputFilterTable_StripsControlCharsFromTitle(t *testing.T) {
	out := runFilterTableFor(t, hostileTitle)

	assertStrippedOutput(t, out, "#1\t"+hostileTitleStripped+"\tOPEN\n")
}

// Stripped before truncating, and truncation leaves no part of a rune behind.
func TestOutputFilterTable_TruncatesTheStrippedTitle(t *testing.T) {
	out := runFilterTableFor(t, "\x1b\u009b\x7f"+strings.Repeat("x", 48))
	assertStrippedOutput(t, out, "\t"+strings.Repeat("x", 48)+"\t")

	out = runFilterTableFor(t, strings.Repeat("x", 45)+"\u26db"+strings.Repeat("y", 10))
	assertStrippedOutput(t, out, "\t"+strings.Repeat("x", 45)+"...\t")
}

func TestOutputFilterJSON_KeepsTitleAsReceived(t *testing.T) {
	cmd := newFilterCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := outputFilterJSON(cmd, []FilterInput{{Number: 1, Title: hostileTitle}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got []FilterInput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, buf.String())
	}
	if len(got) != 1 || got[0].Title != hostileTitle {
		t.Errorf("JSON title changed: %q", buf.String())
	}
}

// An issue with no URL takes the configured repository. A malformed one yields
// no reference, not one with a slash inside the repository name (#1132).
func TestBuildIssueRefsFromInput_MalformedConfiguredRepository(t *testing.T) {
	cfg := &config.Config{Repositories: []string{"owner/repo/extra"}}

	refs := buildIssueRefsFromInput([]FilterInput{{Number: 1}}, cfg)

	if len(refs) != 0 {
		t.Errorf("expected no references, got %+v", refs)
	}
}

// ============================================================================
// Same-numbered issues from different repositories (#1137)
// ============================================================================

// boardItem is a project item for one issue with the given status.
func boardItem(owner, repo string, number int, status string) api.ProjectItem {
	return api.ProjectItem{
		Issue:       &api.Issue{Number: number, Repository: api.Repository{Owner: owner, Name: repo}},
		FieldValues: []api.FieldValue{{Field: "Status", Value: status}},
	}
}

func TestRunFilterWithDeps_MatchesIssuesByRepositoryAndNumber(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		configRepo string
		items      []api.ProjectItem
		fullFetch  bool
		want       []string // titles of the issues kept
	}{
		{
			name: "input naming two repositories",
			input: `[{"number": 1, "title": "a1", "url": "https://github.com/owner/a/issues/1"},
				{"number": 1, "title": "b1", "url": "https://github.com/owner/b/issues/1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("owner", "a", 1, "Ready"), boardItem("owner", "b", 1, "Done")},
			want:       []string{"a1"},
		},
		{
			name:       "full fetch returns another repository's same number",
			input:      `[{"number": 1, "title": "a1", "url": "https://github.com/owner/a/issues/1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("owner", "a", 1, "Ready"), boardItem("owner", "b", 1, "Done")},
			fullFetch:  true,
			want:       []string{"a1"},
		},
		{
			name:       "no url, only another repository has the number",
			input:      `[{"number": 1, "title": "a1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("owner", "b", 1, "Ready")},
			fullFetch:  true,
			want:       nil,
		},
		{
			name:       "no url takes the configured repository",
			input:      `[{"number": 1, "title": "a1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("owner", "a", 1, "Ready"), boardItem("owner", "b", 1, "Done")},
			fullFetch:  true,
			want:       []string{"a1"},
		},
		{
			name:       "owner and repository compared ignoring case",
			input:      `[{"number": 1, "title": "a1", "url": "https://github.com/OWNER/A/issues/1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("Owner", "a", 1, "Ready"), boardItem("owner", "b", 1, "Done")},
			fullFetch:  true,
			want:       []string{"a1"},
		},
		{
			name:       "url on another host names the repository",
			input:      `[{"number": 1, "title": "b1", "url": "https://github.example.com/owner/b/issues/1"}]`,
			configRepo: "owner/a",
			items:      []api.ProjectItem{boardItem("owner", "a", 1, "Done"), boardItem("owner", "b", 1, "Ready")},
			fullFetch:  true,
			want:       []string{"b1"},
		},
		{
			name: "input resolving to no repository matches nothing",
			input: `[{"number": 1, "title": "a1", "url": "https://github.com/owner/a/issues/1"},
				{"number": 2, "title": "nowhere"}]`,
			items:     []api.ProjectItem{boardItem("owner", "a", 1, "Ready"), boardItem("owner", "b", 2, "Ready")},
			fullFetch: true,
			want:      []string{"a1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockFilterClient()
			mock.projectItems = tt.items
			if tt.fullFetch {
				mock.getProjectItemsByIssuesErr = errors.New("targeted query failed")
			}
			cfg := &config.Config{Project: config.Project{Owner: "owner", Number: 1}}
			if tt.configRepo != "" {
				cfg.Repositories = []string{tt.configRepo}
			}

			stdin := createTempStdin(t, tt.input)
			defer func() { _ = os.Remove(stdin.Name()) }()
			defer func() { _ = stdin.Close() }()

			cmd := newFilterCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			opts := &filterOptions{status: "Ready", json: true}
			if err := runFilterWithDeps(cmd, opts, cfg, mock, stdin); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var got []FilterInput
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON: %v: %q", err, buf.String())
			}
			var titles []string
			for _, issue := range got {
				titles = append(titles, issue.Title)
			}
			if strings.Join(titles, ",") != strings.Join(tt.want, ",") {
				t.Errorf("kept %v, want %v", titles, tt.want)
			}
		})
	}
}

// A renamed or transferred repository answers to its old name, while its items
// carry the current one (#1137). Two names are one repository when they have
// one ID; lookups are per repository, never per input issue.
func TestRunFilterWithDeps_RepositoryKnownByAnOldName(t *testing.T) {
	const oldNameInput = `[{"number": 1, "title": "a1"}]`
	const threeIssues = `[{"number": 1, "title": "a1"}, {"number": 2, "title": "a2"}, {"number": 3, "title": "a3"}]`
	board := []api.ProjectItem{boardItem("owner", "new", 1, "Ready"), boardItem("owner", "new", 2, "Ready")}
	renamed := map[string]string{"owner/old": "owner/new"}

	tests := []struct {
		name        string
		input       string
		items       []api.ProjectItem
		renamedTo   map[string]string
		missingRepo map[string]bool
		repoIDErr   map[string]error
		fullFetch   bool
		want        []string // titles of the issues kept
		wantLookups int
		wantErr     string
	}{
		{
			name:        "configured under its old name",
			input:       oldNameInput,
			items:       board,
			renamedTo:   renamed,
			want:        []string{"a1"},
			wantLookups: 2,
		},
		{
			name:        "full fetch",
			input:       oldNameInput,
			items:       board,
			renamedTo:   renamed,
			fullFetch:   true,
			want:        []string{"a1"},
			wantLookups: 2,
		},
		{
			name:        "input URL under the old name",
			input:       `[{"number": 1, "title": "a1", "url": "https://github.com/Owner/Old/issues/1"}]`,
			items:       board,
			renamedTo:   renamed,
			want:        []string{"a1"},
			wantLookups: 2,
		},
		{
			name:        "lookups do not grow with the input",
			input:       threeIssues,
			items:       board,
			renamedTo:   renamed,
			want:        []string{"a1", "a2"},
			wantLookups: 2,
		},
		{
			name:        "same number in a different repository",
			input:       oldNameInput,
			items:       board,
			fullFetch:   true,
			want:        nil,
			wantLookups: 2,
		},
		{
			// As when one issue was moved out of a repository that remains.
			name:        "one lookup pair for every number in a different repository",
			input:       threeIssues,
			items:       board,
			fullFetch:   true,
			want:        nil,
			wantLookups: 2,
		},
		{
			name:        "mistyped configured repository",
			input:       threeIssues,
			items:       board,
			missingRepo: map[string]bool{"owner/old": true},
			fullFetch:   true,
			want:        nil,
			wantLookups: 1,
		},
		{
			name:  "no lookup when the items carry the name",
			input: `[{"number": 1, "title": "a1"}, {"number": 3, "title": "off board"}]`,
			items: []api.ProjectItem{boardItem("owner", "old", 1, "Ready")},
			want:  []string{"a1"},
		},
		{
			name:  "no lookup when no other repository has the number",
			input: `[{"number": 7, "title": "off board"}]`,
			items: board,
		},
		{
			name:        "failed lookup of the input repository is reported",
			input:       oldNameInput,
			items:       board,
			repoIDErr:   map[string]error{"owner/old": errors.New("connection reset")},
			fullFetch:   true,
			wantLookups: 1,
			wantErr:     "failed to check whether owner/old was renamed: connection reset",
		},
		{
			name:        "failed lookup of the items' repository is reported",
			input:       oldNameInput,
			items:       board,
			repoIDErr:   map[string]error{"owner/new": errors.New("connection reset")},
			fullFetch:   true,
			wantLookups: 2,
			wantErr:     "failed to check whether owner/old was renamed: connection reset",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockFilterClient()
			mock.projectItems = tt.items
			mock.renamedTo = tt.renamedTo
			mock.missingRepo = tt.missingRepo
			mock.repoIDErr = tt.repoIDErr
			if tt.fullFetch {
				mock.getProjectItemsByIssuesErr = errors.New("targeted query failed")
			}
			cfg := &config.Config{
				Project:      config.Project{Owner: "owner", Number: 1},
				Repositories: []string{"owner/old"},
			}

			stdin := createTempStdin(t, tt.input)
			defer func() { _ = os.Remove(stdin.Name()) }()
			defer func() { _ = stdin.Close() }()

			cmd := newFilterCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			err := runFilterWithDeps(cmd, &filterOptions{status: "Ready", json: true}, cfg, mock, stdin)

			if calls := mock.getRepoIDCalls; calls != tt.wantLookups {
				t.Errorf("lookups = %d, want %d", calls, tt.wantLookups)
			}
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var got []FilterInput
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON: %v: %q", err, buf.String())
			}
			var titles []string
			for _, issue := range got {
				titles = append(titles, issue.Title)
			}
			if strings.Join(titles, ",") != strings.Join(tt.want, ",") {
				t.Errorf("kept %v, want %v", titles, tt.want)
			}
		})
	}
}

// Several repositories can hold the number; only the one the old name leads to
// decides.
func TestRunFilterWithDeps_RenamedRepositoryTakesItsOwnItem(t *testing.T) {
	for _, tt := range []struct{ own, other, want string }{
		{own: "Ready", other: "Done", want: "#1"},
		{own: "Done", other: "Ready", want: "No matching issues found"},
	} {
		mock := newMockFilterClient()
		mock.renamedTo = map[string]string{"owner/old": "owner/new"}
		mock.projectItems = []api.ProjectItem{
			boardItem("owner", "first", 1, tt.other),
			boardItem("owner", "new", 1, tt.own),
			boardItem("owner", "last", 1, tt.other),
		}
		mock.getProjectItemsByIssuesErr = errors.New("targeted query failed")
		cfg := &config.Config{
			Project:      config.Project{Owner: "owner", Number: 1},
			Repositories: []string{"owner/old"},
		}

		stdin := createTempStdin(t, `[{"number": 1, "title": "a1"}]`)
		defer func() { _ = os.Remove(stdin.Name()) }()
		defer func() { _ = stdin.Close() }()

		cmd := newFilterCommand()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		if err := runFilterWithDeps(cmd, &filterOptions{status: "Ready"}, cfg, mock, stdin); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), tt.want) {
			t.Errorf("own status %s: got %q, want %q", tt.own, buf.String(), tt.want)
		}
	}
}

// runFilterJSON runs filter --json on input with a board holding no issue but
// those in items, and returns what it printed.
func runFilterJSON(t *testing.T, input string, items ...api.ProjectItem) string {
	t.Helper()
	mock := newMockFilterClient()
	mock.projectItems = items
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	stdin := createTempStdin(t, input)
	t.Cleanup(func() { _ = os.Remove(stdin.Name()) })
	t.Cleanup(func() { _ = stdin.Close() })

	cmd := newFilterCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runFilterWithDeps(cmd, &filterOptions{json: true}, cfg, mock, stdin); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return out.String()
}

// #1149: a script reading the result with jq '.[]' needs an array.
func TestRunFilterWithDeps_JSONNothingMatchesIsAnEmptyArray(t *testing.T) {
	got := runFilterJSON(t, `[{"number": 1, "title": "Not on the board"}]`)

	if got != "[]\n" {
		t.Errorf("got %q, want %q", got, "[]\n")
	}
}

// #1149: any field gh issue list was asked for reaches the output, and a field
// it was not asked for is not made up.
func TestRunFilterWithDeps_JSONKeepsTheFieldsOfMatchedObjects(t *testing.T) {
	input := `[
		{"number": 1, "title": "Kept", "milestone": {"title": "v1", "number": 3}, "createdAt": "2026-01-02T03:04:05Z"},
		{"number": 2, "title": "Not on the board", "milestone": null}
	]`
	item := api.ProjectItem{ID: "item-1", Issue: &api.Issue{Number: 1, Repository: testOrgRepo}}

	got := runFilterJSON(t, input, item)

	var objects []map[string]any
	if err := json.Unmarshal([]byte(got), &objects); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, got)
	}
	want := []map[string]any{{
		"number":    float64(1),
		"title":     "Kept",
		"milestone": map[string]any{"title": "v1", "number": float64(3)},
		"createdAt": "2026-01-02T03:04:05Z",
	}}
	if !reflect.DeepEqual(objects, want) {
		t.Errorf("got %v, want %v", objects, want)
	}
}

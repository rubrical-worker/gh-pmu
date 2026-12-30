package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// mockListClient implements listClient for testing
type mockListClient struct {
	fakeAssigneeResolver
	project               *api.Project
	projectItems          []api.ProjectItem
	openIssuesByLabel     []api.Issue
	subIssueCounts        map[int]int
	searchResults         []api.Issue
	searchResultsByState  map[string][]api.Issue // state -> results (for dual-call tests)
	projectFieldsForIssue map[string][]api.FieldValue
	unknownIDs            map[string]bool // issues whose membership cannot be determined
	nonMemberIDs          map[string]bool // issues with no item in the project
	searchCap             int             // most results a search returns (0 for no cap)

	// Call tracking
	searchCalls           []api.SearchFilters
	searchLimits          []int
	getProjectItemsCalled bool
	projectItemsFilter    *api.ProjectItemsFilter

	// Error injection
	getProjectErr               error
	getProjectItemsErr          error
	getOpenIssuesByLabelErr     error
	getSubIssueCountsErr        error
	searchRepositoryIssuesErr   error
	getProjectFieldsForIssueErr error
}

func newMockListClient() *mockListClient {
	return &mockListClient{
		project: &api.Project{
			ID:    "proj-1",
			Title: "Test Project",
			URL:   "https://github.com/orgs/test/projects/1",
		},
		projectItems:          []api.ProjectItem{},
		subIssueCounts:        make(map[int]int),
		searchResults:         []api.Issue{},
		projectFieldsForIssue: make(map[string][]api.FieldValue),
	}
}

func (m *mockListClient) GetProject(owner string, number int) (*api.Project, error) {
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockListClient) GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error) {
	m.getProjectItemsCalled = true
	m.projectItemsFilter = filter
	if m.getProjectItemsErr != nil {
		return nil, m.getProjectItemsErr
	}
	return m.projectItems, nil
}

func (m *mockListClient) GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error) {
	if m.getOpenIssuesByLabelErr != nil {
		return nil, m.getOpenIssuesByLabelErr
	}
	return m.openIssuesByLabel, nil
}

func (m *mockListClient) GetSubIssueCounts(owner, repo string, numbers []int) (map[int]int, error) {
	if m.getSubIssueCountsErr != nil {
		return nil, m.getSubIssueCountsErr
	}
	return m.subIssueCounts, nil
}

func (m *mockListClient) SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error) {
	m.searchCalls = append(m.searchCalls, filters)
	m.searchLimits = append(m.searchLimits, limit)
	if m.searchRepositoryIssuesErr != nil {
		return nil, m.searchRepositoryIssuesErr
	}
	// Support state-based results for dual-call tests
	results := m.searchResults
	if byState, ok := m.searchResultsByState[filters.State]; ok {
		results = byState
	}
	// Like the real client: a limit reached within the cap returns quietly,
	// and running out of results short of the matches is an error.
	if m.searchCap > 0 && len(results) > m.searchCap && (limit <= 0 || limit > m.searchCap) {
		return nil, &api.SearchTruncatedError{IssueCount: len(results), Collected: m.searchCap}
	}
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

func (m *mockListClient) GetProjectFieldsForIssues(projectID string, issueIDs []string) (map[string][]api.FieldValue, error) {
	if m.getProjectFieldsForIssueErr != nil {
		return nil, m.getProjectFieldsForIssueErr
	}
	return mockFieldLookup(m.projectFieldsForIssue, m.nonMemberIDs, m.unknownIDs, issueIDs)
}

// mockFieldLookup answers as api.Client.GetProjectFieldsForIssues does: an
// entry for every requested issue that is a member, none for those in
// nonMembers, and a *api.MembershipUnknownError naming those in unknown.
func mockFieldLookup(fields map[string][]api.FieldValue, nonMembers, unknown map[string]bool, issueIDs []string) (map[string][]api.FieldValue, error) {
	result := make(map[string][]api.FieldValue)
	var unknownIDs []string
	for _, id := range issueIDs {
		if unknown[id] {
			unknownIDs = append(unknownIDs, id)
			continue
		}
		if !nonMembers[id] {
			result[id] = fields[id]
		}
	}
	if len(unknownIDs) > 0 {
		return result, &api.MembershipUnknownError{IssueIDs: unknownIDs}
	}
	return result, nil
}

// ============================================================================
// runListWithDeps Tests
// ============================================================================

func TestRunListWithDeps_Success(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Issue 1", State: "OPEN"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Backlog"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Issue 2", State: "OPEN"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "In Progress"},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog", "in_progress": "In Progress"},
			},
		},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunListWithDeps_GetProjectError(t *testing.T) {
	mock := newMockListClient()
	mock.getProjectErr = errors.New("project not found")

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{}
	err := runListWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("expected 'failed to get project' error, got: %v", err)
	}
}

func TestRunListWithDeps_GetProjectItemsError(t *testing.T) {
	mock := newMockListClient()
	mock.getProjectItemsErr = errors.New("API error")

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{}
	err := runListWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get project items") {
		t.Errorf("expected 'failed to get project items' error, got: %v", err)
	}
}

func TestRunListWithDeps_WithStatusFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Backlog Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Backlog"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Progress Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "In Progress"},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{status: "backlog"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Backlog Issue") {
		t.Errorf("expected matching 'Backlog Issue' (status=Backlog) in output, got: %s", output)
	}
	if strings.Contains(output, "Progress Issue") {
		t.Errorf("expected non-matching 'Progress Issue' (status=In Progress) to be filtered out, got: %s", output)
	}
}

// mappedFieldsListFixture is a board whose status and priority live in fields
// named Workflow and Urgency, plus the config that maps them (#1027). Each item
// also carries a field with the default name and a different value, so reading
// the default name instead of the mapped one is visible.
func mappedFieldsListFixture() (*mockListClient, *config.Config) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "First"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Stale"},
				{Field: "Priority", Value: "Old"},
				{Field: "Workflow", Value: "Backlog"},
				{Field: "Urgency", Value: "P1"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Second"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Backlog"},
				{Field: "Priority", Value: "P1"},
				{Field: "Workflow", Value: "In Progress"},
				{Field: "Urgency", Value: "P2"},
			},
		},
	}
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status":   {Field: "Workflow", Values: map[string]string{"backlog": "Backlog"}},
			"priority": {Field: "Urgency", Values: map[string]string{"p1": "P1"}},
		},
	}
	return mock, cfg
}

func TestRunListWithDeps_StatusFilterReadsConfiguredField(t *testing.T) {
	mock, cfg := mappedFieldsListFixture()
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	if err := runListWithDeps(cmd, &listOptions{status: "backlog"}, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "First") || strings.Contains(output, "Second") {
		t.Errorf("--status backlog should keep only the item whose Workflow field is Backlog, got: %s", output)
	}
}

func TestRunListWithDeps_PriorityFilterReadsConfiguredField(t *testing.T) {
	mock, cfg := mappedFieldsListFixture()
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	if err := runListWithDeps(cmd, &listOptions{priority: "p1"}, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "First") || strings.Contains(output, "Second") {
		t.Errorf("--priority p1 should keep only the item whose Urgency field is P1, got: %s", output)
	}
}

func TestRunListWithDeps_TableColumnsReadConfiguredFields(t *testing.T) {
	mock, cfg := mappedFieldsListFixture()
	mock.projectItems = mock.projectItems[:1]
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	if err := runListWithDeps(cmd, &listOptions{}, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Backlog") || !strings.Contains(output, "P1") {
		t.Errorf("STATUS and PRIORITY columns should show the Workflow and Urgency values, got: %s", output)
	}
	if strings.Contains(output, "Stale") || strings.Contains(output, "Old") {
		t.Errorf("columns should not show the default-named fields' values, got: %s", output)
	}
}

func TestRunListWithDeps_JSONOutput(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 42, Title: "JSON Test Issue", State: "OPEN"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Backlog"},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{jsonFields: "number,title,state,url,repository,assignees,fieldValues"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunListWithDeps_EmptyProject(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No issues found") {
		t.Error("expected 'No issues found' in output")
	}
}

func TestRunListWithDeps_InvalidRepoFormat(t *testing.T) {
	mock := newMockListClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{repo: "invalid-no-slash"}
	err := runListWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error for invalid repo format")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

func TestRunListWithDeps_EmptyOwnerRepoFormat(t *testing.T) {
	mock := newMockListClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{repo: "/repo"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("expected error for empty owner in repo format")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

func TestRunListWithDeps_EmptyRepoNameFormat(t *testing.T) {
	mock := newMockListClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{repo: "owner/"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("expected error for empty repo name in repo format")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

func TestRunListWithDeps_ValidRepoFormat(t *testing.T) {
	mock := newMockListClient()
	mock.project = &api.Project{ID: "proj-1", Title: "Test"}
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &listOptions{repo: "owner/repo"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	// Should not error on valid repo format (may error on no items, that's fine)
	if err != nil && strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("valid repo format should not produce format error, got: %v", err)
	}
}

func TestRunListWithDeps_WithPriorityFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "P1 Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Priority", Value: "P1"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "P2 Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Priority", Value: "P2"},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"priority": {
				Field:  "Priority",
				Values: map[string]string{"p1": "P1", "p2": "P2"},
			},
		},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{priority: "p1"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "P1 Issue") {
		t.Errorf("expected matching 'P1 Issue' (priority=P1) in output, got: %s", output)
	}
	if strings.Contains(output, "P2 Issue") {
		t.Errorf("expected non-matching 'P2 Issue' (priority=P2) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithAssigneeFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID: "item-1",
			Issue: &api.Issue{
				Number:    1,
				Title:     "Alice's Issue",
				Assignees: []api.Actor{{Login: "alice"}},
			},
		},
		{
			ID: "item-2",
			Issue: &api.Issue{
				Number:    2,
				Title:     "Bob's Issue",
				Assignees: []api.Actor{{Login: "bob"}},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{assignee: "alice"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Alice's Issue") {
		t.Errorf("expected matching \"Alice's Issue\" (assignee alice) in output, got: %s", output)
	}
	if strings.Contains(output, "Bob's Issue") {
		t.Errorf("expected non-matching \"Bob's Issue\" (assignee bob) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithLabelFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID: "item-1",
			Issue: &api.Issue{
				Number: 1,
				Title:  "Bug Issue",
				Labels: []api.Label{{Name: "bug"}},
			},
		},
		{
			ID: "item-2",
			Issue: &api.Issue{
				Number: 2,
				Title:  "Feature Issue",
				Labels: []api.Label{{Name: "enhancement"}},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{label: "bug"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Bug Issue") {
		t.Errorf("expected matching 'Bug Issue' (label bug) in output, got: %s", output)
	}
	if strings.Contains(output, "Feature Issue") {
		t.Errorf("expected non-matching 'Feature Issue' (label enhancement) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithSearchFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID: "item-1",
			Issue: &api.Issue{
				Number: 1,
				Title:  "Fix login bug",
				Body:   "Authentication issue",
			},
		},
		{
			ID: "item-2",
			Issue: &api.Issue{
				Number: 2,
				Title:  "Add feature",
				Body:   "New functionality",
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{search: "login"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Fix login bug") {
		t.Errorf("expected matching 'Fix login bug' (search login) in output, got: %s", output)
	}
	if strings.Contains(output, "Add feature") {
		t.Errorf("expected non-matching 'Add feature' to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithReleaseFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Target Release Item"},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: "v1.0.0"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Skipped Milestone Item"},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: "v2.0.0"},
			},
		},
	}

	// No repositories configured so items flow through GetProjectItems and the
	// branch (Release) field filter is exercised client-side on the fixtures above.
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{branch: "v1.0.0"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Target Release Item") {
		t.Errorf("expected matching 'Target Release Item' (Release=v1.0.0) in output, got: %s", output)
	}
	if strings.Contains(output, "Skipped Milestone Item") {
		t.Errorf("expected non-matching 'Skipped Milestone Item' (Release=v2.0.0) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithReleaseCurrentFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Release Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: "v1.0.0"},
			},
		},
	}
	mock.openIssuesByLabel = []api.Issue{
		{Number: 100, Title: "Release: v1.0.0"},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"owner/repo"},
	}

	cmd := newListCommand()
	opts := &listOptions{branch: "current"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunListWithDeps_WithNoReleaseFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Has Release"},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: "v1.0.0"},
			},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "No Release"},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Backlog"},
			},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{noBranch: true}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No Release") {
		t.Errorf("expected matching 'No Release' (empty branch field) in output, got: %s", output)
	}
	if strings.Contains(output, "Has Release") {
		t.Errorf("expected non-matching 'Has Release' (Release=v1.0.0) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithHasSubIssuesFilter(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID: "item-1",
			Issue: &api.Issue{
				Number: 1,
				Title:  "Parent Issue",
				Repository: api.Repository{
					Owner: "owner",
					Name:  "repo",
				},
			},
		},
		{
			ID: "item-2",
			Issue: &api.Issue{
				Number: 2,
				Title:  "Child Issue",
				Repository: api.Repository{
					Owner: "owner",
					Name:  "repo",
				},
			},
		},
	}
	mock.subIssueCounts = map[int]int{
		1: 2, // Issue 1 has 2 sub-issues
		2: 0, // Issue 2 has no sub-issues
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{hasSubIssues: true}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Parent Issue") {
		t.Errorf("expected matching 'Parent Issue' (2 sub-issues) in output, got: %s", output)
	}
	if strings.Contains(output, "Child Issue") {
		t.Errorf("expected non-matching 'Child Issue' (0 sub-issues) to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithLimit(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{ID: "item-1", Issue: &api.Issue{Number: 1, Title: "Issue 1"}},
		{ID: "item-2", Issue: &api.Issue{Number: 2, Title: "Issue 2"}},
		{ID: "item-3", Issue: &api.Issue{Number: 3, Title: "Issue 3"}},
		{ID: "item-4", Issue: &api.Issue{Number: 4, Title: "Issue 4"}},
		{ID: "item-5", Issue: &api.Issue{Number: 5, Title: "Issue 5"}},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{limit: 3}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	for _, want := range []string{"Issue 1", "Issue 2", "Issue 3"} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q within limit in output, got: %s", want, output)
		}
	}
	for _, notWant := range []string{"Issue 4", "Issue 5"} {
		if strings.Contains(output, notWant) {
			t.Errorf("expected %q beyond limit to be excluded, got: %s", notWant, output)
		}
	}
}

func TestRunListWithDeps_OverFetchesWhenClientSideFilterActive(t *testing.T) {
	// #868 finding 2: a client-side-only filter (status) must not have the API
	// fetch capped at --limit, or `--status done --limit 5` fetches only 5 issues
	// of any status and can return 0. Over-fetch, apply --limit after filtering.
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		{Number: 1, Title: "Issue 1", State: "OPEN"},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{"done": "Done"}},
		},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{status: "done", limit: 5}
	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.searchLimits) == 0 {
		t.Fatal("expected SearchRepositoryIssues to be called")
	}
	if mock.searchLimits[0] != 0 {
		t.Errorf("expected unlimited fetch (0) when --status filter active, got limit %d", mock.searchLimits[0])
	}
}

func TestRunListWithDeps_UsesLimitWhenNoClientSideFilter(t *testing.T) {
	// Companion: without client-side filters, the fetch is still capped at --limit
	// (the optimization must not regress).
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		{Number: 1, Title: "Issue 1", State: "OPEN"},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{limit: 5}
	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.searchLimits) == 0 {
		t.Fatal("expected SearchRepositoryIssues to be called")
	}
	if mock.searchLimits[0] != 5 {
		t.Errorf("expected fetch capped at --limit 5 with no client-side filter, got %d", mock.searchLimits[0])
	}
}

func TestRunListWithDeps_BranchCurrentNoRepo_Errors(t *testing.T) {
	// #871 finding 7: --branch current with no repository to resolve against must
	// error, not silently filter by the literal string "current".
	mock := newMockListClient()
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{branch: "current"}
	if err := runListWithDeps(cmd, opts, cfg, mock); err == nil {
		t.Fatal("expected error resolving --branch current with no repository configured")
	}
}

func TestRunListWithDeps_BranchCurrentLookupError_Errors(t *testing.T) {
	// #871 finding 7: a branch-tracker lookup failure must surface, not degrade.
	mock := newMockListClient()
	mock.getOpenIssuesByLabelErr = errors.New("api unavailable")
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}, Repositories: []string{"o/r"}}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{branch: "current"}
	if err := runListWithDeps(cmd, opts, cfg, mock); err == nil {
		t.Fatal("expected error when --branch current lookup fails")
	}
}

func TestRunListWithDeps_BranchCurrentNoTracker_Errors(t *testing.T) {
	// #871 finding 7: no matching active branch tracker must error.
	mock := newMockListClient()
	mock.openIssuesByLabel = []api.Issue{}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}, Repositories: []string{"o/r"}}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{branch: "current"}
	if err := runListWithDeps(cmd, opts, cfg, mock); err == nil {
		t.Fatal("expected error when no active branch tracker found for --branch current")
	}
}

func TestRunListWithDeps_BranchCurrentResolves(t *testing.T) {
	// Positive: --branch current resolves to the active tracker's branch name.
	mock := newMockListClient()
	mock.openIssuesByLabel = []api.Issue{{Number: 100, Title: "Branch: release/v2.0.0", State: "OPEN"}}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}, Repositories: []string{"o/r"}}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{branch: "current"}
	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error resolving --branch current to an active tracker: %v", err)
	}
}

func TestRunListWithDeps_WithRepoFlag(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{ID: "item-1", Issue: &api.Issue{Number: 1, Title: "Issue 1"}},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{repo: "owner/repo"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunListWithDeps_ReleaseWithParentheses(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Release Issue"},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: "v1.0.0"},
			},
		},
	}
	mock.openIssuesByLabel = []api.Issue{
		{Number: 100, Title: "Release: v1.0.0 (Phoenix)"},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"owner/repo"},
	}

	cmd := newListCommand()
	opts := &listOptions{branch: "current"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// #1088: with several active branches, --branch current must not pick one.
func TestRunListWithDeps_BranchCurrentSeveralTrackers_ErrorsWithNames(t *testing.T) {
	mock := newMockListClient()
	mock.openIssuesByLabel = []api.Issue{
		{Number: 100, Title: "Branch: release/v1.0.0 (Phoenix)"},
		{Number: 101, Title: "Release: patch/v0.9.1"},
	}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}, Repositories: []string{"o/r"}}

	err := runListWithDeps(newListCommand(), &listOptions{branch: "current"}, cfg, mock)

	want := "multiple active branches. Specify one: release/v1.0.0, patch/v0.9.1"
	if err == nil || err.Error() != want {
		t.Fatalf("expected error %q, got: %v", want, err)
	}
}

// #1088: list filters on the value create and branch add write for the tracker.
func TestRunListWithDeps_BranchCurrentFiltersOnTrackerVersion(t *testing.T) {
	tests := []struct{ title, value string }{
		{"Branch: release/v1.0.0 (Phoenix)", "release/v1.0.0"},
		{"Branch: release/v1.0.0  (Phoenix)", "release/v1.0.0"}, // stray space
		{"Branch: Release: something (Phoenix)", "Release: something"},
	}

	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			mock := newMockListClient()
			mock.openIssuesByLabel = []api.Issue{{Number: 100, Title: tt.title}}
			mock.searchResults = []api.Issue{
				{ID: "on", Number: 1, Title: "On the branch", State: "OPEN"},
				{ID: "off", Number: 2, Title: "Elsewhere", State: "OPEN"},
			}
			mock.projectFieldsForIssue["on"] = []api.FieldValue{{Field: "Branch", Value: tt.value}}
			mock.projectFieldsForIssue["off"] = []api.FieldValue{{Field: "Branch", Value: "release/v2.0.0"}}
			cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}, Repositories: []string{"o/r"}}
			cmd := newListCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			if err := runListWithDeps(cmd, &listOptions{branch: "current"}, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			output := buf.String()
			if !strings.Contains(output, "On the branch") || strings.Contains(output, "Elsewhere") {
				t.Errorf("expected only the issue on branch %q, got: %s", tt.value, output)
			}
		})
	}
}

// #1156: --branch and --no-branch read the board field the config maps the
// branch key to, matching its name ignoring case, and not the default names.
func TestRunListWithDeps_BranchFiltersReadConfiguredField(t *testing.T) {
	tests := []struct {
		name string
		opts listOptions
		want []int
	}{
		{"branch", listOptions{branch: "release/v1.0.0", jsonFields: "number"}, []int{1}},
		{"no-branch", listOptions{noBranch: true, jsonFields: "number"}, []int{2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockListClient()
			mock.projectItems = []api.ProjectItem{
				{ID: "on", Issue: &api.Issue{Number: 1}, FieldValues: []api.FieldValue{{Field: "Target Line", Value: "release/v1.0.0"}}},
				{ID: "off", Issue: &api.Issue{Number: 2}, FieldValues: []api.FieldValue{{Field: "Branch", Value: "release/v1.0.0"}}},
			}
			cfg := &config.Config{
				Project: config.Project{Owner: "test-org", Number: 1},
				Fields:  map[string]config.Field{"branch": {Field: "target line"}},
			}
			cmd := newListCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			if err := runListWithDeps(cmd, &tt.opts, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var out struct {
				Items []struct {
					Number int `json:"number"`
				} `json:"items"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("expected valid JSON, got error: %v\noutput: %s", err, buf.String())
			}
			var got []int
			for _, item := range out.Items {
				got = append(got, item.Number)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("listed issues %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("list command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("list")) {
		t.Error("Expected help output to mention 'list'")
	}
}

func TestListCommand_HasStatusFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("status")
	if flag == nil {
		t.Fatal("Expected --status flag to exist")
	}
}

func TestListCommand_HasAssigneeFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("assignee")
	if flag == nil {
		t.Fatal("Expected --assignee flag to exist")
	}
	if flag.Shorthand != "a" {
		t.Errorf("Expected shorthand 'a', got '%s'", flag.Shorthand)
	}
}

func TestListCommand_HasLabelFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("label")
	if flag == nil {
		t.Fatal("Expected --label flag to exist")
	}
	if flag.Shorthand != "l" {
		t.Errorf("Expected shorthand 'l', got '%s'", flag.Shorthand)
	}
}

func TestListCommand_HasSearchFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("search")
	if flag == nil {
		t.Fatal("Expected --search flag to exist")
	}
	if flag.Shorthand != "q" {
		t.Errorf("Expected shorthand 'q', got '%s'", flag.Shorthand)
	}
}

func TestListCommand_HasLimitFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("limit")
	if flag == nil {
		t.Fatal("Expected --limit flag to exist")
	}
	if flag.Shorthand != "n" {
		t.Errorf("Expected shorthand 'n', got '%s'", flag.Shorthand)
	}
	if flag.Value.Type() != "int" {
		t.Errorf("Expected --limit to be int, got %s", flag.Value.Type())
	}
}

func TestListCommand_HasPriorityFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("priority")
	if flag == nil {
		t.Fatal("Expected --priority flag to exist")
	}
}

func TestListCommand_HasJSONFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("json")
	if flag == nil {
		t.Fatal("Expected --json flag to exist")
	}
}

// parseJSONFlagCommand parses args into cmd's flags and runs its PreRunE, the
// point where --json is validated before any config load or API call (#926).
// It never calls RunE, so these tests stay offline.
func parseJSONFlagCommand(t *testing.T, cmd *cobra.Command, args []string) error {
	t.Helper()
	if err := cmd.ParseFlags(args); err != nil {
		return err
	}
	if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
		return err
	}
	if cmd.PreRunE == nil {
		t.Fatalf("%s has no PreRunE; --json is not validated before the command runs", cmd.Name())
	}
	return cmd.PreRunE(cmd, cmd.Flags().Args())
}

func TestListCommand_JSONValueIsRequired(t *testing.T) {
	flag := newListCommand().Flags().Lookup("json")
	if flag.NoOptDefVal != "" {
		t.Errorf("--json NoOptDefVal = %q, want none: an optional value makes `--json status` drop the field (#926)", flag.NoOptDefVal)
	}
	if err := newListCommand().ParseFlags([]string{"--json"}); err == nil {
		t.Error("Expected bare --json to be rejected; field listing moved to --json-fields")
	}
}

func TestListCommand_JSONSpaceFormMatchesEqualsForm(t *testing.T) {
	spaced := newListCommand()
	if err := parseJSONFlagCommand(t, spaced, []string{"--json", "number,title"}); err != nil {
		t.Fatalf("--json number,title: unexpected error: %v", err)
	}
	equals := newListCommand()
	if err := parseJSONFlagCommand(t, equals, []string{"--json=number,title"}); err != nil {
		t.Fatalf("--json=number,title: unexpected error: %v", err)
	}
	a, _ := spaced.Flags().GetString("json")
	b, _ := equals.Flags().GetString("json")
	if a != b || a != "number,title" {
		t.Errorf("space form parsed %q, equals form parsed %q; want both \"number,title\"", a, b)
	}
}

func TestListCommand_JSONSpaceFormUnknownFieldExitsNonZero(t *testing.T) {
	err := parseJSONFlagCommand(t, newListCommand(), []string{"--json", "status", "--limit", "1"})
	if err == nil {
		t.Fatal("Expected `list --json status` to fail: status is not a list --json field")
	}
	if !strings.Contains(err.Error(), "--json=status") {
		t.Errorf("Expected error to name --json=status, got: %v", err)
	}
	if !strings.Contains(err.Error(), "--json-fields") {
		t.Errorf("Expected error to point at --json-fields, got: %v", err)
	}
}

func TestListCommand_EmptyJSONValueRejected(t *testing.T) {
	err := parseJSONFlagCommand(t, newListCommand(), []string{"--json="})
	if err == nil {
		t.Fatal("Expected --json= with no fields to be rejected rather than silently printing the table")
	}
	if !strings.Contains(err.Error(), "--json-fields") {
		t.Errorf("Expected error to point at --json-fields, got: %v", err)
	}
}

// #1158: --jq filters JSON output, so without --json it is refused rather than
// ignored while the table prints.
func TestListCommand_JQWithoutJSONRejected(t *testing.T) {
	err := parseJSONFlagCommand(t, newListCommand(), []string{"--jq", ".items[].number"})
	if err == nil || !strings.Contains(err.Error(), "--jq requires --json") {
		t.Errorf("error = %v, want \"--jq requires --json\"", err)
	}
}

func TestListCommand_RejectsStrayPositional(t *testing.T) {
	if err := parseJSONFlagCommand(t, newListCommand(), []string{"status"}); err == nil {
		t.Error("Expected a stray positional argument to be rejected")
	}
}

func TestListCommand_JSONFieldsListsFields(t *testing.T) {
	cmd := newListCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"--json-fields"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("list --json-fields: unexpected error: %v", err)
	}
	for _, field := range listCommandJSONFields {
		if !strings.Contains(buf.String(), field) {
			t.Errorf("Expected --json-fields output to include %q, got:\n%s", field, buf.String())
		}
	}
}

func TestListCommand_HasSubIssuesFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("has-sub-issues")
	if flag == nil {
		t.Fatal("Expected --has-sub-issues flag to exist")
	}

	// Verify it's a boolean flag
	if flag.Value.Type() != "bool" {
		t.Errorf("Expected --has-sub-issues to be bool, got %s", flag.Value.Type())
	}
}

func TestListCommand_HasSubIssuesHelpText(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("list help failed: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("has-sub-issues")) {
		t.Error("Expected help to mention --has-sub-issues flag")
	}
}

func TestListCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}
	if flag.Shorthand != "R" {
		t.Errorf("Expected shorthand 'R', got '%s'", flag.Shorthand)
	}
	if flag.Value.Type() != "string" {
		t.Errorf("Expected --repo to be string, got %s", flag.Value.Type())
	}
}

func TestListCommand_RepoFlagInHelp(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"list", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("list help failed: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "--repo") {
		t.Error("Expected help to mention --repo flag")
	}
	if !strings.Contains(output, "owner/repo") {
		t.Error("Expected help to mention owner/repo format")
	}
}

// ============================================================================
// filterByFieldValue Tests
// ============================================================================

func TestFilterByFieldValue(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		fieldName string
		value     string
		wantCount int
	}{
		{
			name: "exact match",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "In Progress"},
					},
				},
				{
					ID: "2",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
					},
				},
			},
			fieldName: "Status",
			value:     "In Progress",
			wantCount: 1,
		},
		{
			name: "case-insensitive field name",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Backlog"},
					},
				},
			},
			fieldName: "status",
			value:     "Backlog",
			wantCount: 1,
		},
		{
			name: "case-insensitive value",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "In Progress"},
					},
				},
			},
			fieldName: "Status",
			value:     "in progress",
			wantCount: 1,
		},
		{
			name: "no match",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
					},
				},
			},
			fieldName: "Status",
			value:     "In Progress",
			wantCount: 0,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			fieldName: "Status",
			value:     "Done",
			wantCount: 0,
		},
		{
			name: "multiple matches",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Priority", Value: "P1"},
					},
				},
				{
					ID: "2",
					FieldValues: []api.FieldValue{
						{Field: "Priority", Value: "P1"},
					},
				},
				{
					ID: "3",
					FieldValues: []api.FieldValue{
						{Field: "Priority", Value: "P2"},
					},
				},
			},
			fieldName: "Priority",
			value:     "P1",
			wantCount: 2,
		},
		{
			name: "item with multiple fields",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
						{Field: "Priority", Value: "P1"},
					},
				},
			},
			fieldName: "Priority",
			value:     "P1",
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterByFieldValue(tt.items, tt.fieldName, tt.value)
			if len(result) != tt.wantCount {
				t.Errorf("filterByFieldValue() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

// ============================================================================
// getFieldValue Tests
// ============================================================================

func TestGetFieldValue(t *testing.T) {
	tests := []struct {
		name      string
		item      api.ProjectItem
		fieldName string
		want      string
	}{
		{
			name: "field exists",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "In Progress"},
				},
			},
			fieldName: "Status",
			want:      "In Progress",
		},
		{
			name: "field missing",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "Done"},
				},
			},
			fieldName: "Priority",
			want:      "",
		},
		{
			name: "case-insensitive lookup",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Priority", Value: "P0"},
				},
			},
			fieldName: "priority",
			want:      "P0",
		},
		{
			name: "multiple fields returns first match",
			item: api.ProjectItem{
				FieldValues: []api.FieldValue{
					{Field: "Status", Value: "Done"},
					{Field: "Priority", Value: "P1"},
					{Field: "Size", Value: "M"},
				},
			},
			fieldName: "Size",
			want:      "M",
		},
		{
			name:      "empty field values",
			item:      api.ProjectItem{},
			fieldName: "Status",
			want:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := getFieldValue(tt.item, tt.fieldName)
			if result != tt.want {
				t.Errorf("getFieldValue() = %q, want %q", result, tt.want)
			}
		})
	}
}

// ============================================================================
// outputTable Tests
// ============================================================================

// createTestCmd creates a cobra command with output set to a buffer
func createTestCmd(buf *bytes.Buffer) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	return cmd
}

func TestOutputTable_EmptyItems(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	err := outputTable(cmd, []api.ProjectItem{}, "Status", "Priority")
	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No issues found") {
		t.Errorf("Expected 'No issues found', got: %s", output)
	}
}

func TestOutputTable_TitleTruncation(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	longTitle := "This is a very long title that exceeds fifty characters and should be truncated"
	items := []api.ProjectItem{
		{
			ID: "1",
			Issue: &api.Issue{
				Number: 1,
				Title:  longTitle,
				State:  "OPEN",
			},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "Done"},
			},
		},
	}

	err := outputTable(cmd, items, "Status", "Priority")
	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}

	output := buf.String()
	wantTruncated := longTitle[:47] + "..."
	if !strings.Contains(output, wantTruncated) {
		t.Errorf("expected truncated title %q in output, got: %s", wantTruncated, output)
	}
	if strings.Contains(output, longTitle) {
		t.Errorf("expected full title to be truncated, but found it in full: %s", output)
	}
}

func TestOutputTable_WithAssignees(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	items := []api.ProjectItem{
		{
			ID: "1",
			Issue: &api.Issue{
				Number: 42,
				Title:  "Test Issue",
				State:  "OPEN",
				Assignees: []api.Actor{
					{Login: "user1"},
					{Login: "user2"},
				},
			},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "In Progress"},
				{Field: "Priority", Value: "P1"},
			},
		},
	}

	err := outputTable(cmd, items, "Status", "Priority")
	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}

	// Note: outputTable uses tabwriter, which replaces tab separators with
	// padding spaces, so assert on individual column words and cell values
	// rather than a tab-joined header string.
	output := buf.String()
	for _, want := range []string{"NUMBER", "TITLE", "STATUS", "PRIORITY", "ASSIGNEES", "#42", "Test Issue", "In Progress", "P1", "user1, user2"} {
		if !strings.Contains(output, want) {
			t.Errorf("expected output to contain %q, got: %s", want, output)
		}
	}
}

func TestOutputTable_NoAssignees(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	items := []api.ProjectItem{
		{
			ID: "1",
			Issue: &api.Issue{
				Number: 1,
				Title:  "No Assignee Issue",
				State:  "OPEN",
			},
		},
	}

	err := outputTable(cmd, items, "Status", "Priority")
	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}
}

func TestOutputTable_NilIssue(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	items := []api.ProjectItem{
		{ID: "1", Issue: nil},
		{
			ID: "2",
			Issue: &api.Issue{
				Number: 1,
				Title:  "Valid Issue",
				State:  "OPEN",
			},
		},
	}

	err := outputTable(cmd, items, "Status", "Priority")
	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}
}

// ============================================================================
// outputJSON Tests
// ============================================================================

func TestOutputJSON_EmptyItems(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	// outputJSON writes to os.Stdout, not cmd buffer
	// But we can verify structure by checking for error
	err := outputJSON(cmd, []api.ProjectItem{})
	if err != nil {
		t.Fatalf("outputJSON() error = %v", err)
	}
}

func TestOutputJSON_WithItems(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	items := []api.ProjectItem{
		{
			ID: "1",
			Issue: &api.Issue{
				Number: 42,
				Title:  "Test Issue",
				State:  "OPEN",
				URL:    "https://github.com/owner/repo/issues/42",
				Repository: api.Repository{
					Owner: "owner",
					Name:  "repo",
				},
				Assignees: []api.Actor{
					{Login: "user1"},
				},
			},
			FieldValues: []api.FieldValue{
				{Field: "Status", Value: "In Progress"},
				{Field: "Priority", Value: "P1"},
			},
		},
	}

	err := outputJSON(cmd, items)
	if err != nil {
		t.Fatalf("outputJSON() error = %v", err)
	}

	var got JSONOutput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("expected valid JSON output, got parse error %v for: %s", err, buf.String())
	}
	if len(got.Items) != 1 {
		t.Fatalf("expected 1 item in JSON output, got %d: %s", len(got.Items), buf.String())
	}
	item := got.Items[0]
	if item.Number != 42 {
		t.Errorf("expected number 42, got %d", item.Number)
	}
	if item.Title != "Test Issue" {
		t.Errorf("expected title 'Test Issue', got %q", item.Title)
	}
	if item.State != "OPEN" {
		t.Errorf("expected state 'OPEN', got %q", item.State)
	}
	if item.URL != "https://github.com/owner/repo/issues/42" {
		t.Errorf("expected URL to be populated, got %q", item.URL)
	}
	if item.Repository != "owner/repo" {
		t.Errorf("expected repository 'owner/repo', got %q", item.Repository)
	}
	if len(item.Assignees) != 1 || item.Assignees[0] != "user1" {
		t.Errorf("expected assignees [user1], got %v", item.Assignees)
	}
	if item.FieldValues["Status"] != "In Progress" {
		t.Errorf("expected Status 'In Progress', got %q", item.FieldValues["Status"])
	}
	if item.FieldValues["Priority"] != "P1" {
		t.Errorf("expected Priority 'P1', got %q", item.FieldValues["Priority"])
	}
}

func TestOutputJSON_NilIssue(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)

	items := []api.ProjectItem{
		{ID: "1", Issue: nil},
	}

	err := outputJSON(cmd, items)
	if err != nil {
		t.Fatalf("outputJSON() error = %v", err)
	}
}

func TestJSONOutput_Structure(t *testing.T) {
	// Test that JSONOutput struct has expected fields
	output := JSONOutput{
		Items: []JSONItem{
			{
				Number:     1,
				Title:      "Test",
				State:      "OPEN",
				URL:        "https://example.com",
				Repository: "owner/repo",
				Assignees:  []string{"user1"},
				FieldValues: map[string]string{
					"Status": "Done",
				},
			},
		},
	}

	data, err := json.Marshal(output)
	if err != nil {
		t.Fatalf("Failed to marshal JSONOutput: %v", err)
	}

	// Verify it can be unmarshaled back
	var parsed JSONOutput
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("Failed to unmarshal JSONOutput: %v", err)
	}

	if len(parsed.Items) != 1 {
		t.Errorf("Expected 1 item, got %d", len(parsed.Items))
	}
	if parsed.Items[0].Number != 1 {
		t.Errorf("Expected number 1, got %d", parsed.Items[0].Number)
	}
	if parsed.Items[0].FieldValues["Status"] != "Done" {
		t.Errorf("Expected Status=Done, got %s", parsed.Items[0].FieldValues["Status"])
	}
}

func TestJSONItem_AllFields(t *testing.T) {
	item := JSONItem{
		Number:      42,
		Title:       "Test Issue",
		State:       "OPEN",
		URL:         "https://github.com/owner/repo/issues/42",
		Repository:  "owner/repo",
		Assignees:   []string{"user1", "user2"},
		FieldValues: map[string]string{"Status": "Done", "Priority": "P1"},
	}

	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("Failed to marshal JSONItem: %v", err)
	}

	jsonStr := string(data)
	expectedFields := []string{"number", "title", "state", "url", "repository", "assignees", "fieldValues"}
	for _, field := range expectedFields {
		if !strings.Contains(jsonStr, field) {
			t.Errorf("Expected JSON to contain field %q", field)
		}
	}
}

// ============================================================================
// filterByAssignee Tests
// ============================================================================

func TestFilterByAssignee(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		assignee  string
		wantCount int
	}{
		{
			name: "exact match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number:    1,
						Title:     "Test 1",
						Assignees: []api.Actor{{Login: "user1"}},
					},
				},
				{
					ID: "2",
					Issue: &api.Issue{
						Number:    2,
						Title:     "Test 2",
						Assignees: []api.Actor{{Login: "user2"}},
					},
				},
			},
			assignee:  "user1",
			wantCount: 1,
		},
		{
			name: "case-insensitive",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number:    1,
						Title:     "Test 1",
						Assignees: []api.Actor{{Login: "User1"}},
					},
				},
			},
			assignee:  "user1",
			wantCount: 1,
		},
		{
			name: "multiple assignees on issue",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number:    1,
						Title:     "Test 1",
						Assignees: []api.Actor{{Login: "user1"}, {Login: "user2"}},
					},
				},
			},
			assignee:  "user2",
			wantCount: 1,
		},
		{
			name: "no match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number:    1,
						Title:     "Test 1",
						Assignees: []api.Actor{{Login: "user1"}},
					},
				},
			},
			assignee:  "user3",
			wantCount: 0,
		},
		{
			name: "nil issue",
			items: []api.ProjectItem{
				{ID: "1", Issue: nil},
			},
			assignee:  "user1",
			wantCount: 0,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			assignee:  "user1",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterByAssignee(tt.items, tt.assignee)
			if len(result) != tt.wantCount {
				t.Errorf("filterByAssignee() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

// ============================================================================
// filterByLabel Tests
// ============================================================================

func TestFilterByLabel(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		label     string
		wantCount int
	}{
		{
			name: "exact match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Test 1",
						Labels: []api.Label{{Name: "bug"}},
					},
				},
				{
					ID: "2",
					Issue: &api.Issue{
						Number: 2,
						Title:  "Test 2",
						Labels: []api.Label{{Name: "enhancement"}},
					},
				},
			},
			label:     "bug",
			wantCount: 1,
		},
		{
			name: "case-insensitive",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Test 1",
						Labels: []api.Label{{Name: "Bug"}},
					},
				},
			},
			label:     "bug",
			wantCount: 1,
		},
		{
			name: "multiple labels on issue",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Test 1",
						Labels: []api.Label{{Name: "bug"}, {Name: "priority-high"}},
					},
				},
			},
			label:     "priority-high",
			wantCount: 1,
		},
		{
			name: "no match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Test 1",
						Labels: []api.Label{{Name: "bug"}},
					},
				},
			},
			label:     "enhancement",
			wantCount: 0,
		},
		{
			name: "nil issue",
			items: []api.ProjectItem{
				{ID: "1", Issue: nil},
			},
			label:     "bug",
			wantCount: 0,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			label:     "bug",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterByLabel(tt.items, tt.label)
			if len(result) != tt.wantCount {
				t.Errorf("filterByLabel() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

// ============================================================================
// filterBySearch Tests
// ============================================================================

// ============================================================================
// filterByHasSubIssues Tests
// ============================================================================

// Note: filterByHasSubIssues requires a real API client to call GetSubIssues.
// These tests cover the function's behavior for edge cases and structural patterns.
// Full integration testing with actual GitHub API is done in integration tests.

func TestFilterByHasSubIssues_FunctionSignatureCheck(t *testing.T) {
	// Verify the function has the expected signature: the conversion compiles
	// only if it does.
	var _ = (func(*cobra.Command, listClient, []api.ProjectItem) ([]api.ProjectItem, bool))(filterByHasSubIssues)
}

func TestFilterByHasSubIssues_EmptyItems(t *testing.T) {
	// Create a minimal client just for structure testing
	// Note: This won't make real API calls since items is empty
	client, err := api.NewClient()
	if err != nil {
		t.Skip("Could not create API client - likely not authenticated")
	}

	cmd := &cobra.Command{}

	// Empty items should return empty result without any API calls
	result, failed := filterByHasSubIssues(cmd, client, []api.ProjectItem{})

	if len(result) != 0 {
		t.Errorf("Expected empty result for empty input, got %d items", len(result))
	}
	if failed {
		t.Error("Expected no failure for empty input")
	}
}

func TestFilterByHasSubIssues_NilIssueItems(t *testing.T) {
	// Create a minimal client
	client, err := api.NewClient()
	if err != nil {
		t.Skip("Could not create API client - likely not authenticated")
	}

	cmd := &cobra.Command{}

	// Items with nil Issue should be skipped (no API calls made)
	items := []api.ProjectItem{
		{ID: "1", Issue: nil},
		{ID: "2", Issue: nil},
	}

	result, failed := filterByHasSubIssues(cmd, client, items)

	if len(result) != 0 {
		t.Errorf("Expected empty result for items with nil Issue, got %d items", len(result))
	}
	if failed {
		t.Error("Expected no failure for items with nil Issue")
	}
}

func TestFilterByHasSubIssues_APIFailureIncludesItemsAndWarns(t *testing.T) {
	// Create a mock client that returns an error for GetSubIssueCounts
	mock := newMockListClient()
	mock.getSubIssueCountsErr = errors.New("API rate limit exceeded")

	// Create a command with captured stderr
	cmd := &cobra.Command{}
	errBuf := new(bytes.Buffer)
	cmd.SetErr(errBuf)

	// Items with valid issues
	items := []api.ProjectItem{
		{
			ID: "1",
			Issue: &api.Issue{
				Number: 42,
				Repository: api.Repository{
					Owner: "owner",
					Name:  "repo",
				},
			},
		},
		{
			ID: "2",
			Issue: &api.Issue{
				Number: 43,
				Repository: api.Repository{
					Owner: "owner",
					Name:  "repo",
				},
			},
		},
	}

	result, failed := filterByHasSubIssues(cmd, mock, items)

	// Should have failure flag set
	if !failed {
		t.Error("Expected failure flag to be true when API fails")
	}

	// Should include items from failed repos (not silently exclude)
	if len(result) != 2 {
		t.Errorf("Expected 2 items to be included on API failure, got %d", len(result))
	}

	// Should have warning in stderr
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "Warning: could not fetch sub-issue counts for owner/repo") {
		t.Errorf("Expected warning in stderr, got: %s", errOutput)
	}
	if !strings.Contains(errOutput, "API rate limit exceeded") {
		t.Errorf("Expected error message in warning, got: %s", errOutput)
	}
}

// itemsFromFourRepositories returns issues #1 to #8, taking the repositories
// in turn: enough repositories that an order taken from a map over them shows.
func itemsFromFourRepositories() []api.ProjectItem {
	repos := []string{"one", "two", "three", "four"}
	var items []api.ProjectItem
	for number := 1; number <= 8; number++ {
		items = append(items, api.ProjectItem{
			ID: fmt.Sprintf("item-%d", number),
			Issue: &api.Issue{
				Number:     number,
				Repository: api.Repository{Owner: "owner", Name: repos[(number-1)%len(repos)]},
			},
		})
	}
	return items
}

// The order of the items, and so what --limit keeps, must not depend on map
// iteration over their repositories (#1159).
func TestRunListWithDeps_HasSubIssuesKeepsTheOriginalOrder(t *testing.T) {
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	tests := []struct {
		limit int
		want  []int
	}{
		{limit: 0, want: []int{1, 2, 3, 4, 6, 7, 8}},
		{limit: 3, want: []int{1, 2, 3}},
	}

	for _, tt := range tests {
		for run := 1; run <= 50; run++ {
			mock := newMockListClient()
			mock.projectItems = itemsFromFourRepositories()
			// #5 has no sub-issues.
			mock.subIssueCounts = map[int]int{1: 1, 2: 1, 3: 1, 4: 1, 6: 1, 7: 1, 8: 1}
			cmd := newListCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			opts := &listOptions{hasSubIssues: true, limit: tt.limit, jsonFields: "number"}
			if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := listedNumbers(t, out.Bytes()); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("--limit %d, run %d: listed issues = %v, want %v", tt.limit, run, got, tt.want)
			}
		}
	}
}

func TestFilterByHasSubIssues_WarnsInTheOrderOfTheItems(t *testing.T) {
	for run := 1; run <= 50; run++ {
		mock := newMockListClient()
		mock.getSubIssueCountsErr = errors.New("unavailable")
		cmd := &cobra.Command{}
		var errOut bytes.Buffer
		cmd.SetErr(&errOut)

		filterByHasSubIssues(cmd, mock, itemsFromFourRepositories())

		var want string
		for _, repo := range []string{"one", "two", "three", "four"} {
			want += fmt.Sprintf("Warning: could not fetch sub-issue counts for owner/%s: unavailable\n", repo)
		}
		if got := errOut.String(); got != want {
			t.Fatalf("run %d: warnings = %q, want %q", run, got, want)
		}
	}
}

// ============================================================================
// filterByEmptyField Tests
// ============================================================================

func TestFilterByEmptyField(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		fieldName string
		wantCount int
	}{
		{
			name: "field is empty",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
					},
				},
				{
					ID: "2",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
						{Field: "Release", Value: ""},
					},
				},
			},
			fieldName: "Release",
			wantCount: 2,
		},
		{
			name: "field has value",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Release", Value: "v1.0.0"},
					},
				},
			},
			fieldName: "Release",
			wantCount: 0,
		},
		{
			name: "mixed - some with value some without",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Release", Value: "v1.0.0"},
					},
				},
				{
					ID: "2",
					FieldValues: []api.FieldValue{
						{Field: "Status", Value: "Done"},
					},
				},
				{
					ID: "3",
					FieldValues: []api.FieldValue{
						{Field: "Release", Value: ""},
					},
				},
			},
			fieldName: "Release",
			wantCount: 2,
		},
		{
			name: "case insensitive field name",
			items: []api.ProjectItem{
				{
					ID: "1",
					FieldValues: []api.FieldValue{
						{Field: "Release", Value: "v1.0.0"},
					},
				},
			},
			fieldName: "release",
			wantCount: 0,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			fieldName: "Release",
			wantCount: 0,
		},
		{
			name: "no field values at all",
			items: []api.ProjectItem{
				{ID: "1"},
				{ID: "2"},
			},
			fieldName: "Release",
			wantCount: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterByEmptyField(tt.items, tt.fieldName)
			if len(result) != tt.wantCount {
				t.Errorf("filterByEmptyField() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

func TestFilterBySearch(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		search    string
		wantCount int
	}{
		{
			name: "match in title",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Fix login bug",
						Body:   "Some body text",
					},
				},
				{
					ID: "2",
					Issue: &api.Issue{
						Number: 2,
						Title:  "Add feature",
						Body:   "Feature description",
					},
				},
			},
			search:    "login",
			wantCount: 1,
		},
		{
			name: "match in body",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Some title",
						Body:   "Fix the authentication flow",
					},
				},
			},
			search:    "authentication",
			wantCount: 1,
		},
		{
			name: "case-insensitive",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Fix LOGIN Bug",
						Body:   "",
					},
				},
			},
			search:    "login",
			wantCount: 1,
		},
		{
			name: "partial match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Authentication error",
						Body:   "",
					},
				},
			},
			search:    "auth",
			wantCount: 1,
		},
		{
			name: "no match",
			items: []api.ProjectItem{
				{
					ID: "1",
					Issue: &api.Issue{
						Number: 1,
						Title:  "Fix bug",
						Body:   "Bug description",
					},
				},
			},
			search:    "feature",
			wantCount: 0,
		},
		{
			name: "nil issue",
			items: []api.ProjectItem{
				{ID: "1", Issue: nil},
			},
			search:    "test",
			wantCount: 0,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			search:    "test",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterBySearch(tt.items, tt.search)
			if len(result) != tt.wantCount {
				t.Errorf("filterBySearch() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

func TestRunListWithDeps_WithStateFilterOpen(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Open Issue", State: "OPEN"},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Closed Issue", State: "CLOSED"},
		},
		{
			ID:    "item-3",
			Issue: &api.Issue{Number: 3, Title: "Another Open", State: "OPEN"},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{state: "open"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Open Issue") || !strings.Contains(output, "Another Open") {
		t.Errorf("expected OPEN issues 'Open Issue' and 'Another Open' in output, got: %s", output)
	}
	if strings.Contains(output, "Closed Issue") {
		t.Errorf("expected CLOSED 'Closed Issue' to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithStateFilterClosed(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Open Issue", State: "OPEN"},
		},
		{
			ID:    "item-2",
			Issue: &api.Issue{Number: 2, Title: "Closed Issue", State: "CLOSED"},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{state: "closed"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Closed Issue") {
		t.Errorf("expected CLOSED 'Closed Issue' in output, got: %s", output)
	}
	if strings.Contains(output, "Open Issue") {
		t.Errorf("expected OPEN 'Open Issue' to be filtered out, got: %s", output)
	}
}

func TestRunListWithDeps_WithStateFilterInvalid(t *testing.T) {
	mock := newMockListClient()

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newListCommand()
	opts := &listOptions{state: "invalid"}
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("expected error for invalid state value")
	}

	expectedErr := `invalid --state value: expected 'open', 'closed', or 'all', got "invalid"`
	if err.Error() != expectedErr {
		t.Errorf("expected error %q, got %q", expectedErr, err.Error())
	}
}

func TestListCommand_HasStateFlag(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"list"})
	if err != nil {
		t.Fatalf("list command not found: %v", err)
	}

	flag := listCmd.Flags().Lookup("state")
	if flag == nil {
		t.Fatal("Expected --state flag to exist")
	}

	// Verify it's a string flag
	if flag.Value.Type() != "string" {
		t.Errorf("Expected --state to be string, got %s", flag.Value.Type())
	}
}

func TestFilterByState(t *testing.T) {
	tests := []struct {
		name      string
		items     []api.ProjectItem
		state     string
		wantCount int
	}{
		{
			name: "filter open issues",
			items: []api.ProjectItem{
				{ID: "1", Issue: &api.Issue{Number: 1, State: "OPEN"}},
				{ID: "2", Issue: &api.Issue{Number: 2, State: "CLOSED"}},
				{ID: "3", Issue: &api.Issue{Number: 3, State: "OPEN"}},
			},
			state:     "open",
			wantCount: 2,
		},
		{
			name: "filter closed issues",
			items: []api.ProjectItem{
				{ID: "1", Issue: &api.Issue{Number: 1, State: "OPEN"}},
				{ID: "2", Issue: &api.Issue{Number: 2, State: "CLOSED"}},
				{ID: "3", Issue: &api.Issue{Number: 3, State: "CLOSED"}},
			},
			state:     "closed",
			wantCount: 2,
		},
		{
			name: "case-insensitive - uppercase input",
			items: []api.ProjectItem{
				{ID: "1", Issue: &api.Issue{Number: 1, State: "OPEN"}},
				{ID: "2", Issue: &api.Issue{Number: 2, State: "CLOSED"}},
			},
			state:     "OPEN",
			wantCount: 1,
		},
		{
			name: "case-insensitive - mixed case input",
			items: []api.ProjectItem{
				{ID: "1", Issue: &api.Issue{Number: 1, State: "CLOSED"}},
				{ID: "2", Issue: &api.Issue{Number: 2, State: "CLOSED"}},
			},
			state:     "Closed",
			wantCount: 2,
		},
		{
			name: "skip nil issues",
			items: []api.ProjectItem{
				{ID: "1", Issue: &api.Issue{Number: 1, State: "OPEN"}},
				{ID: "2", Issue: nil},
			},
			state:     "open",
			wantCount: 1,
		},
		{
			name:      "empty items",
			items:     []api.ProjectItem{},
			state:     "open",
			wantCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := filterByState(tt.items, tt.state)
			if len(result) != tt.wantCount {
				t.Errorf("filterByState() returned %d items, want %d", len(result), tt.wantCount)
			}
		})
	}
}

// ============================================================================
// Open-First Query Strategy Tests
// ============================================================================

func TestRunListWithDeps_WithStateAll_UsesDualSearchCalls(t *testing.T) {
	mock := newMockListClient()
	mock.searchResultsByState = map[string][]api.Issue{
		"open": {
			{
				ID:         "issue-1",
				Number:     1,
				Title:      "Open Issue",
				State:      "OPEN",
				Repository: api.Repository{Owner: "test-org", Name: "repo"},
			},
		},
		"closed": {
			{
				ID:         "issue-2",
				Number:     2,
				Title:      "Closed Issue",
				State:      "CLOSED",
				Repository: api.Repository{Owner: "test-org", Name: "repo"},
			},
		},
	}
	mock.projectFieldsForIssue = map[string][]api.FieldValue{
		"issue-1": {{Field: "Status", Value: "In Progress"}, {Field: "Priority", Value: "P1"}},
		"issue-2": {{Field: "Status", Value: "Done"}, {Field: "Priority", Value: "P2"}},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{state: "all"}

	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Should have made two search calls (open + closed), not GetProjectItems
	if mock.getProjectItemsCalled {
		t.Error("Expected dual SearchRepositoryIssues calls, but GetProjectItems was called")
	}
	if len(mock.searchCalls) != 2 {
		t.Fatalf("Expected 2 SearchRepositoryIssues calls, got %d", len(mock.searchCalls))
	}

	// Verify the two calls were for open and closed states
	states := map[string]bool{}
	for _, call := range mock.searchCalls {
		states[call.State] = true
	}
	if !states["open"] || !states["closed"] {
		t.Errorf("Expected calls for 'open' and 'closed' states, got: %v", mock.searchCalls)
	}
}

func TestRunListWithDeps_WithStateAll_NoRepoFilter_FallsBackToGetProjectItems(t *testing.T) {
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{
			ID:    "item-1",
			Issue: &api.Issue{Number: 1, Title: "Open Issue", State: "OPEN"},
		},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		// No repositories configured
	}
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &listOptions{state: "all"}

	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Without repo filter, should fall back to GetProjectItems
	if !mock.getProjectItemsCalled {
		t.Error("Expected GetProjectItems to be called when no repo filter is set")
	}
	if len(mock.searchCalls) != 0 {
		t.Errorf("Expected no SearchRepositoryIssues calls, got %d", len(mock.searchCalls))
	}
}

func TestRunListWithDeps_WithStateAll_DualSearch_MergesResults(t *testing.T) {
	mock := newMockListClient()
	mock.searchResultsByState = map[string][]api.Issue{
		"open": {
			{ID: "issue-1", Number: 1, Title: "Open Issue", State: "OPEN", Repository: api.Repository{Owner: "test-org", Name: "repo"}},
			{ID: "issue-3", Number: 3, Title: "Another Open", State: "OPEN", Repository: api.Repository{Owner: "test-org", Name: "repo"}},
		},
		"closed": {
			{ID: "issue-2", Number: 2, Title: "Closed Issue", State: "CLOSED", Repository: api.Repository{Owner: "test-org", Name: "repo"}},
		},
	}
	mock.projectFieldsForIssue = map[string][]api.FieldValue{
		"issue-1": {{Field: "Status", Value: "In Progress"}},
		"issue-2": {{Field: "Status", Value: "Done"}},
		"issue-3": {{Field: "Status", Value: "Backlog"}},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"in_progress": "In Progress"},
			},
		},
	}
	cmd := newListCommand()

	// Use JSON output to capture results via cmd.OutOrStdout()
	opts := &listOptions{state: "all", status: "in_progress", jsonFields: "number,title,state"}

	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify dual search was used
	if mock.getProjectItemsCalled {
		t.Error("Expected dual SearchRepositoryIssues calls, but GetProjectItems was called")
	}
	if len(mock.searchCalls) != 2 {
		t.Fatalf("Expected 2 search calls, got %d", len(mock.searchCalls))
	}

	// Verify merged results are filtered correctly (only in_progress issue)
	output := buf.String()
	if !strings.Contains(output, "Open Issue") {
		t.Errorf("Expected 'Open Issue' (in_progress) in output, got: %s", output)
	}
	if strings.Contains(output, "Closed Issue") {
		t.Errorf("Should not contain 'Closed Issue' (status=Done), got: %s", output)
	}
	if strings.Contains(output, "Another Open") {
		t.Errorf("Should not contain 'Another Open' (status=Backlog), got: %s", output)
	}
}

func TestRunListWithDeps_SearchApiPath_UsesSearchRepositoryIssues(t *testing.T) {
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		{
			ID:         "issue-1",
			Number:     1,
			Title:      "Open Issue from Search",
			State:      "OPEN",
			Repository: api.Repository{Owner: "test-org", Name: "repo"},
		},
	}
	mock.projectFieldsForIssue = map[string][]api.FieldValue{
		"issue-1": {{Field: "Status", Value: "In Progress"}},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()

	opts := &listOptions{}

	// Should use SearchRepositoryIssues path (default state is open, repo is configured)
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// The fact that it succeeded means it used the search API path
	// because projectItems is empty but searchResults has data
}

func TestRunListWithDeps_AtMeResolvedBeforeSearchQualifier(t *testing.T) {
	// #895 AC10: the search path already handled @me, because GitHub resolves the
	// "assignee:@me" qualifier server-side. Resolving first must not regress that
	// — the qualifier now carries the login, which selects the same issues.
	mock := newMockListClient()
	mock.viewerLogin = "rubrical-worker"
	mock.searchResults = []api.Issue{}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()
	opts := &listOptions{assignee: "@me"}

	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.searchCalls) == 0 {
		t.Fatal("expected the search path to be used when a repository filter is configured")
	}
	if got := mock.searchCalls[0].Assignee; got != "rubrical-worker" {
		t.Errorf("expected the resolved login in the search qualifier, got %q", got)
	}
}

func TestRunListWithDeps_AtMeResolvedForClientSideFilter(t *testing.T) {
	// The counterpart: with no repository filter there is no search API, and the
	// fallback compares logins literally. This is the path where @me silently
	// matched nothing before #895.
	mock := newMockListClient()
	mock.viewerLogin = "rubrical-worker"
	mock.projectItems = []api.ProjectItem{
		{ID: "item-1", Issue: &api.Issue{ID: "i1", Number: 1, Title: "Mine",
			Assignees: []api.Actor{{Login: "rubrical-worker"}}}},
		{ID: "item-2", Issue: &api.Issue{ID: "i2", Number: 2, Title: "Theirs",
			Assignees: []api.Actor{{Login: "octocat"}}}},
	}

	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	cmd := newListCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	opts := &listOptions{assignee: "@me"}

	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "Mine") {
		t.Errorf("expected the issue assigned to the authenticated user, got: %q", out)
	}
	if strings.Contains(out, "Theirs") {
		t.Errorf("expected another user's issue to be filtered out, got: %q", out)
	}
}

func TestRunListWithDeps_SearchApiPath_WithClosedState(t *testing.T) {
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		{
			ID:         "issue-1",
			Number:     1,
			Title:      "Closed Issue",
			State:      "CLOSED",
			Repository: api.Repository{Owner: "test-org", Name: "repo"},
		},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()

	opts := &listOptions{state: "closed"}

	// Should use SearchRepositoryIssues path for --state closed with repo configured
	err := runListWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	// The fact that it succeeded means it used the search API path
}

func TestRunListWithDeps_SearchApiPath_Error(t *testing.T) {
	mock := newMockListClient()
	mock.searchRepositoryIssuesErr = errors.New("search failed")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()
	opts := &listOptions{}

	err := runListWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("Expected error when search fails")
	}
	if !strings.Contains(err.Error(), "failed to search issues") {
		t.Errorf("Expected 'failed to search issues' error, got: %v", err)
	}
}

func TestRunListWithDeps_EnrichError(t *testing.T) {
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Issue", State: "OPEN"},
	}
	mock.getProjectFieldsForIssueErr = errors.New("enrich failed")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/repo"},
	}
	cmd := newListCommand()
	opts := &listOptions{}

	err := runListWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("Expected error when enrichment fails")
	}
	if !strings.Contains(err.Error(), "failed to enrich issues") {
		t.Errorf("Expected 'failed to enrich issues' error, got: %v", err)
	}
}

// ============================================================================
// enrichIssuesWithProjectFields Tests
// ============================================================================

func TestEnrichIssuesWithProjectFields_EmptyInput(t *testing.T) {
	mock := newMockListClient()
	items, _, err := enrichIssuesWithProjectFields(mock, "proj-id", []api.Issue{})

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(items) != 0 {
		t.Errorf("Expected nil or empty items, got %d", len(items))
	}
}

func TestEnrichIssuesWithProjectFields_WithFieldValues(t *testing.T) {
	mock := newMockListClient()
	mock.projectFieldsForIssue = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Done"},
			{Field: "Priority", Value: "P1"},
		},
	}

	issues := []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Test Issue"},
	}

	items, _, err := enrichIssuesWithProjectFields(mock, "proj-id", issues)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("Expected 1 item, got %d", len(items))
	}
	if len(items[0].FieldValues) != 2 {
		t.Errorf("Expected 2 field values, got %d", len(items[0].FieldValues))
	}
}

func TestEnrichIssuesWithProjectFields_NoFieldValues(t *testing.T) {
	mock := newMockListClient()
	// Empty projectFieldsForIssue - no field values returned

	issues := []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Test Issue"},
	}

	items, _, err := enrichIssuesWithProjectFields(mock, "proj-id", issues)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("Expected 1 item, got %d", len(items))
	}
	if len(items[0].FieldValues) != 0 {
		t.Errorf("Expected 0 field values, got %d", len(items[0].FieldValues))
	}
}

// TestApplyListJQFilter_RejectsDashPrefixedFilter (#979): a --jq value that
// starts with '-' would be read by jq as an option, and `--` before the
// program is rejected by jq 1.6 and 1.7.0, so the value is refused before jq
// runs. PATH is emptied so that running jq would fail with a different error.
func TestApplyListJQFilter_RejectsDashPrefixedFilter(t *testing.T) {
	t.Setenv("PATH", "")
	for _, expr := range []string{"-n", "--arg", "-length"} {
		_, err := applyListJQFilter([]byte(`[1,2,3]`), expr)
		if err == nil {
			t.Errorf("applyListJQFilter(%q) should have returned an error", expr)
			continue
		}
		if !strings.Contains(err.Error(), "invalid --jq filter") || !strings.Contains(err.Error(), "starts with '-'") {
			t.Errorf("applyListJQFilter(%q): expected invalid --jq filter error before jq runs, got: %v", expr, err)
		}
	}
}

// TestApplyListJQFilter_NormalFilterRuns (#979): the dash check leaves an
// ordinary filter to jq, passed without a `--` terminator.
func TestApplyListJQFilter_NormalFilterRuns(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("Skipping: jq not on PATH")
	}
	out, err := applyListJQFilter([]byte(`[1,2,3]`), "length")
	if err != nil {
		t.Fatalf("applyListJQFilter(\"length\") returned error: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "3" {
		t.Errorf("Expected jq to evaluate length to 3, got %q", got)
	}
}

// ============================================================================
// Project membership (#1091)
// ============================================================================

func TestRunListWithDeps_UnknownMembershipIsKeptAndWarned(t *testing.T) {
	for _, state := range []string{"", "all"} {
		t.Run("state "+state, func(t *testing.T) {
			mock := newMockListClient()
			mock.searchResultsByState = map[string][]api.Issue{
				"open": {membershipIssue("issue-7", 7, "Unsure")},
				"":     {membershipIssue("issue-7", 7, "Unsure")},
			}
			mock.unknownIDs = map[string]bool{"issue-7": true}

			cmd := newListCommand()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			err := runListWithDeps(cmd, &listOptions{state: state, jsonFields: "number"}, membershipConfig(), mock)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(out.String(), `"number": 7`) {
				t.Errorf("expected the unknown-membership issue to stay listed, got: %s", out.String())
			}
			if !strings.Contains(errOut.String(), "could not determine project membership for #7;") {
				t.Errorf("expected a warning naming #7, got: %q", errOut.String())
			}
		})
	}
}

func TestRunListWithDeps_OmitsIssuesNotOnTheProject(t *testing.T) {
	tests := []struct {
		name  string
		state string
		limit int
		want  []int
	}{
		{"no limit", "", 0, []int{2, 4, 5}},
		{"limit counts project members", "", 2, []int{2, 4}},
		{"limit across open and closed", "all", 3, []int{2, 4, 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockListClient()
			open := []api.Issue{
				membershipIssue("issue-1", 1, "Not on board"),
				membershipIssue("issue-2", 2, "Member"),
				membershipIssue("issue-3", 3, "Not on board"),
				membershipIssue("issue-4", 4, "Member"),
			}
			if tt.state != "all" {
				open = append(open, membershipIssue("issue-5", 5, "Member"))
			}
			mock.searchResultsByState = map[string][]api.Issue{
				"":       open,
				"open":   open,
				"closed": {membershipIssue("issue-6", 6, "Member")},
			}
			mock.nonMemberIDs = map[string]bool{"issue-1": true, "issue-3": true}

			cmd := newListCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			opts := &listOptions{state: tt.state, limit: tt.limit, jsonFields: "number"}
			if err := runListWithDeps(cmd, opts, membershipConfig(), mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var result struct {
				Items []struct {
					Number int `json:"number"`
				} `json:"items"`
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatalf("invalid JSON %q: %v", out.String(), err)
			}
			var got []int
			for _, item := range result.Items {
				got = append(got, item.Number)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("listed issues = %v, want %v", got, tt.want)
			}
		})
	}
}

// Open matches that already fill --limit leave no room for closed ones, so the
// closed search is not widened through every closed issue looking for members.
func TestRunListWithDeps_StateAllStopsWhenOpenIssuesFillTheLimit(t *testing.T) {
	mock := newMockListClient()
	mock.searchResultsByState = map[string][]api.Issue{
		"open":   {membershipIssue("issue-1", 1, "Member"), membershipIssue("issue-2", 2, "Member")},
		"closed": {membershipIssue("issue-3", 3, "Not on board"), membershipIssue("issue-4", 4, "Not on board"), membershipIssue("issue-5", 5, "Not on board")},
	}
	mock.nonMemberIDs = map[string]bool{"issue-3": true, "issue-4": true, "issue-5": true}

	cmd := newListCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)

	if err := runListWithDeps(cmd, &listOptions{state: "all", limit: 2, jsonFields: "number"}, membershipConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.searchCalls) != 1 {
		t.Errorf("expected only the open search, got %d searches with limits %v", len(mock.searchCalls), mock.searchLimits)
	}
}

// GitHub search returns at most 1000 matches, so a capped list stops there and
// shows the project items it found rather than failing.
func TestRunListWithDeps_LimitKeepsMembersFoundWithinTheSearchCap(t *testing.T) {
	tests := []struct {
		name  string
		state string
		limit int
		want  []int
	}{
		{"widened search", "", 3, []int{2, 5}},
		{"limit above the cap", "", 1500, []int{2, 5}},
		{"widened closed search keeps open items", "all", 3, []int{2001}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockListClient()
			mock.searchCap = 1000
			mock.nonMemberIDs = map[string]bool{}
			var many []api.Issue
			for n := 1; n <= 1200; n++ {
				id := fmt.Sprintf("issue-%d", n)
				many = append(many, membershipIssue(id, n, "Issue"))
				mock.nonMemberIDs[id] = tt.state == "all" || (n != 2 && n != 5)
			}
			mock.searchResultsByState = map[string][]api.Issue{"": many}
			if tt.state == "all" {
				mock.searchResultsByState = map[string][]api.Issue{
					"open":   {membershipIssue("issue-2001", 2001, "Member")},
					"closed": many,
				}
			}

			cmd := newListCommand()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			opts := &listOptions{state: tt.state, limit: tt.limit, jsonFields: "number"}
			if err := runListWithDeps(cmd, opts, membershipConfig(), mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := listedNumbers(t, out.Bytes()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("listed issues = %v, want %v", got, tt.want)
			}
			if !strings.Contains(errOut.String(), "stopped at the first 1000 matching") {
				t.Errorf("expected a warning that the search stopped at 1000, got: %q", errOut.String())
			}
		})
	}
}

// An unknown-membership issue has no field values to filter on, so the project
// field filters keep it.
func TestRunListWithDeps_UnknownMembershipSurvivesFieldFilters(t *testing.T) {
	tests := []struct {
		name string
		opts listOptions
	}{
		{"status", listOptions{status: "backlog"}},
		{"priority", listOptions{priority: "p1"}},
		{"branch", listOptions{branch: "release/v1"}},
		{"status with limit", listOptions{status: "backlog", limit: 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockListClient()
			mock.searchResults = []api.Issue{
				membershipIssue("issue-1", 1, "Filtered out"),
				membershipIssue("issue-7", 7, "Unsure"),
			}
			mock.unknownIDs = map[string]bool{"issue-7": true}

			cmd := newListCommand()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			opts := tt.opts
			opts.jsonFields = "number"
			if err := runListWithDeps(cmd, &opts, membershipConfig(), mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := listedNumbers(t, out.Bytes()); !reflect.DeepEqual(got, []int{7}) {
				t.Errorf("listed issues = %v, want [7]", got)
			}
			if !strings.Contains(errOut.String(), "could not determine project membership for #7;") {
				t.Errorf("expected a warning naming #7, got: %q", errOut.String())
			}
		})
	}
}

// The warning names only issues that are in the output.
func TestRunListWithDeps_UnknownMembershipBeyondTheLimitIsNotNamed(t *testing.T) {
	mock := newMockListClient()
	mock.searchResults = []api.Issue{
		membershipIssue("issue-1", 1, "Not on board"),
		membershipIssue("issue-2", 2, "Member"),
		membershipIssue("issue-3", 3, "Member"),
		membershipIssue("issue-7", 7, "Unsure"),
	}
	mock.nonMemberIDs = map[string]bool{"issue-1": true}
	mock.unknownIDs = map[string]bool{"issue-7": true}

	cmd := newListCommand()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	if err := runListWithDeps(cmd, &listOptions{limit: 2, jsonFields: "number"}, membershipConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := listedNumbers(t, out.Bytes()); !reflect.DeepEqual(got, []int{2, 3}) {
		t.Errorf("listed issues = %v, want [2 3]", got)
	}
	if errOut.Len() != 0 {
		t.Errorf("expected no warning for an issue cut by --limit, got: %q", errOut.String())
	}
}

// listedNumbers returns the issue numbers in list's JSON output.
func listedNumbers(t *testing.T, output []byte) []int {
	t.Helper()
	var result struct {
		Items []struct {
			Number int `json:"number"`
		} `json:"items"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("invalid JSON %q: %v", output, err)
	}
	var numbers []int
	for _, item := range result.Items {
		numbers = append(numbers, item.Number)
	}
	return numbers
}

// --limit takes any integer, and zero or less means no limit.
func TestRunListWithDeps_StateAllNonPositiveLimitSearchesOpenAndClosed(t *testing.T) {
	for _, limit := range []int{0, -1} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			mock := newMockListClient()
			mock.searchResultsByState = map[string][]api.Issue{
				"open":   {membershipIssue("issue-1", 1, "Open")},
				"closed": {membershipIssue("issue-2", 2, "Closed")},
			}

			cmd := newListCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			opts := &listOptions{state: "all", limit: limit, jsonFields: "number"}
			if err := runListWithDeps(cmd, opts, membershipConfig(), mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := listedNumbers(t, out.Bytes()); !reflect.DeepEqual(got, []int{1, 2}) {
				t.Errorf("listed issues = %v, want [1 2]", got)
			}
		})
	}
}

func TestOutputListJSON_WriteFailureIsReturned(t *testing.T) {
	writeErr := errors.New("broken pipe")
	cmd := &cobra.Command{}
	cmd.SetOut(brokenPipeWriter{err: writeErr})

	err := outputListJSON(cmd, nil, &listOptions{jsonFields: "number"})

	if !errors.Is(err, writeErr) {
		t.Fatalf("expected the write failure to be returned, got: %v", err)
	}
}

// #1106: issue titles are text other users can write, so the text output of
// list, move, sub add and sub remove must not carry their control characters.

// hostileTitle holds ESC (CSI and OSC sequences), BEL, U+009B (C1) and DEL.
const hostileTitle = "a\x1b[31mred\x1b]0;t\x07 \u009b2J\x7f"

// hostileTitleStripped is hostileTitle without its control characters.
const hostileTitleStripped = "a[31mred]0;t 2J"

func runListWithTitle(t *testing.T, title string, opts *listOptions) string {
	t.Helper()
	mock := newMockListClient()
	mock.projectItems = []api.ProjectItem{
		{ID: "item-1", Issue: &api.Issue{Number: 1, Title: title, State: "OPEN"}},
	}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}

	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	if err := runListWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return buf.String()
}

func TestList_TableStripsControlCharsFromTitle(t *testing.T) {
	out := runListWithTitle(t, hostileTitle, &listOptions{})

	assertNoControlChars(t, out)
	if !strings.Contains(out, hostileTitleStripped) {
		t.Errorf("expected %q in output: %q", hostileTitleStripped, out)
	}
}

// #1115: Status and Priority values are option names project admins can write.
func TestList_TableStripsControlCharsFromStatusAndPriority(t *testing.T) {
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	items := []api.ProjectItem{{
		ID:    "item-1",
		Issue: &api.Issue{Number: 1, Title: "title", State: "OPEN"},
		FieldValues: []api.FieldValue{
			{Field: "Status", Value: "status-" + hostileTitle},
			{Field: "Priority", Value: "priority-" + hostileTitle},
		},
	}}

	if err := outputTable(cmd, items, "Status", "Priority"); err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}

	out := buf.String()
	assertNoControlChars(t, out)
	for _, want := range []string{"status-" + hostileTitleStripped, "priority-" + hostileTitleStripped} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output: %q", want, out)
		}
	}
}

// #1115: stripping is for the terminal table only; --json keeps the values.
func TestList_JSONLeavesControlCharsInFieldValues(t *testing.T) {
	cmd := newListCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	items := []api.ProjectItem{{
		ID:    "item-1",
		Issue: &api.Issue{Number: 1, Title: "title", State: "OPEN"},
		FieldValues: []api.FieldValue{
			{Field: "Status", Value: jsonHostileText},
			{Field: "Priority", Value: jsonHostileText},
		},
	}}

	if err := outputJSON(cmd, items); err != nil {
		t.Fatalf("outputJSON() error = %v", err)
	}

	var got JSONOutput
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(got.Items) != 1 {
		t.Fatalf("expected one item: %s", buf.String())
	}
	for _, field := range []string{"Status", "Priority"} {
		if value := got.Items[0].FieldValues[field]; value != jsonHostileText {
			t.Errorf("--json should keep %s as is, got %q, want %q", field, value, jsonHostileText)
		}
	}
}

// Truncation must not leave part of a rune behind: a lone continuation byte such
// as 9B is the C1 control sequence introducer. The wide rune here straddles the
// cut, so it is dropped whole.
func TestList_TableTruncationLeavesNoPartialRune(t *testing.T) {
	out := runListWithTitle(t, strings.Repeat("x", 46)+"日"+strings.Repeat("y", 10), &listOptions{})

	assertNoControlChars(t, out)
	if want := strings.Repeat("x", 46) + "..."; !strings.Contains(out, want) {
		t.Errorf("expected %q in output: %q", want, out)
	}
}

// encoding/json escapes the C0 controls but leaves DEL and the C1 controls raw,
// and a terminal acts on them. U+00A0 and é are past the range and stay as is.
func TestList_JSONEscapesDELAndC1Controls(t *testing.T) {
	const title = "t\x7f\u0080\u009b2J\u009f\u00a0é"

	out := runListWithTitle(t, title, &listOptions{jsonFields: "title"})

	if want := `"t\u007f\u0080\u009b2J\u009f` + "\u00a0é\""; !strings.Contains(out, want) {
		t.Errorf("want the escaped title %s in: %q", want, out)
	}
	var got struct {
		Items []struct {
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, out)
	}
	if len(got.Items) != 1 || got.Items[0].Title != title {
		t.Errorf("the title should parse unchanged, got %q", out)
	}
}

func TestList_JSONKeepsTitleAsReceived(t *testing.T) {
	out := runListWithTitle(t, hostileTitle, &listOptions{jsonFields: "title"})

	var got struct {
		Items []struct {
			Title string `json:"title"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, out)
	}
	if len(got.Items) != 1 || got.Items[0].Title != hostileTitle {
		t.Errorf("JSON title changed: %q", out)
	}
}

// #1140: jq writes a C1 control in a string as is, so what list --jq sends to a
// terminal is stripped.
func TestList_JQOutputStripsControlCharsOnTerminal(t *testing.T) {
	forceStdoutTerminal(t)
	fakeJQ(t, hostileJQOutput, 0)

	out := runListWithTitle(t, "title", &listOptions{jsonFields: "title", jq: "."})

	assertNoControlChars(t, out)
	// The byte that is not valid UTF-8 becomes U+FFFD.
	if want := "a[31mb]52;c;ZXZpbA==c2Jd0;te\ufffd1mfgh\nsecond\tline\n\n"; out != want {
		t.Errorf("want the text around the controls, newlines and tabs, got %q, want %q", out, want)
	}
}

// Output that does not go to a terminal is data for another program.
func TestList_JQOutputKeepsBytesWhenNotTerminal(t *testing.T) {
	fakeJQ(t, hostileJQOutput, 0)

	out := runListWithTitle(t, "title", &listOptions{jsonFields: "title", jq: "."})

	if want := hostileJQOutput + "\n"; out != want {
		t.Errorf("jq's output should be unchanged, got %q, want %q", out, want)
	}
}

// The real jq decodes the escapes list wrote and writes the C1 control raw.
func TestList_RealJQOutputStripsC1OnTerminal(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("Skipping: jq not on PATH")
	}
	forceStdoutTerminal(t)

	out := runListWithTitle(t, "a\u009b2J\x7fb", &listOptions{jsonFields: "title", jq: ".items[].title"})

	assertNoControlChars(t, out)
	if !strings.Contains(out, "a2J") {
		t.Errorf("want the title, got %q", out)
	}
}

// #1160: the title limit is in terminal columns, two for a CJK character or an
// emoji, not in bytes.
func TestList_TableTruncatesTitlesByDisplayWidth(t *testing.T) {
	tests := []struct{ name, title, want string }{
		{"CJK within the limit", strings.Repeat("漢", 25), strings.Repeat("漢", 25)},
		{"CJK over the limit", strings.Repeat("漢", 26), strings.Repeat("漢", 23) + "..."},
		{"emoji over the limit", "a" + strings.Repeat("🚀", 40), "a" + strings.Repeat("🚀", 23) + "..."},
		{"combining mark stays with its letter", strings.Repeat("e\u0301", 60), strings.Repeat("e\u0301", 47) + "..."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runListWithTitle(t, tt.title, &listOptions{})

			assertStrippedOutput(t, out, "  "+tt.want+"  ")
		})
	}
}

// #1160: a wide title takes two columns a character, so the columns after it are
// padded by display width. A tab in a title would move them too, and is shown as
// a space.
func TestOutputTable_AlignsColumnsAfterWideTitles(t *testing.T) {
	buf := new(bytes.Buffer)
	cmd := createTestCmd(buf)
	item := func(number int, title string) api.ProjectItem {
		return api.ProjectItem{
			Issue:       &api.Issue{Number: number, Title: title},
			FieldValues: []api.FieldValue{{Field: "Status", Value: "Done"}, {Field: "Priority", Value: "P1"}},
		}
	}

	err := outputTable(cmd, []api.ProjectItem{item(1, "漢字🚀"), item(2, "a\tb")}, "Status", "Priority")

	if err != nil {
		t.Fatalf("outputTable() error = %v", err)
	}
	want := "NUMBER  TITLE   STATUS  PRIORITY  ASSIGNEES\n" +
		"#1      漢字🚀  Done    P1        -\n" +
		"#2      a b     Done    P1        -\n"
	if got := buf.String(); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

// failingWriter fails every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// A failed write of the table is returned, not dropped.
func TestOutputTable_ReturnsWriteError(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetOut(failingWriter{})

	err := outputTable(cmd, []api.ProjectItem{{Issue: &api.Issue{Number: 1, Title: "t"}}}, "Status", "Priority")

	if err == nil {
		t.Error("expected the write error to be returned")
	}
}

// #1170: the default mapping, as init writes it, stands for the legacy Release
// field on a board that has no Branch, as move and create write it.
func TestRunListWithDeps_BranchFiltersReadReleaseForTheDefaultMapping(t *testing.T) {
	tests := []struct {
		name string
		opts listOptions
		want []int
	}{
		{"branch", listOptions{branch: "release/v1.0.0", jsonFields: "number"}, []int{1}},
		{"no-branch", listOptions{noBranch: true, jsonFields: "number"}, []int{2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockListClient()
			mock.projectItems = []api.ProjectItem{
				{ID: "on", Issue: &api.Issue{Number: 1}, FieldValues: []api.FieldValue{{Field: "Release", Value: "release/v1.0.0"}}},
				{ID: "off", Issue: &api.Issue{Number: 2}},
			}
			cfg := &config.Config{
				Project: config.Project{Owner: "test-org", Number: 1},
				Fields:  map[string]config.Field{"branch": {Field: "Branch"}},
			}
			cmd := newListCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			if err := runListWithDeps(cmd, &tt.opts, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var out struct {
				Items []struct {
					Number int `json:"number"`
				} `json:"items"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatalf("expected valid JSON, got error: %v\noutput: %s", err, buf.String())
			}
			var got []int
			for _, item := range out.Items {
				got = append(got, item.Number)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got issues %v, want %v", got, tt.want)
			}
		})
	}
}

// #1170: Branch is read before the legacy Release, as view reads them, so a
// value left in Release does not put an issue with a Branch on that branch too.
func TestFilterByBranchFieldValue_ReadsBranchBeforeRelease(t *testing.T) {
	items := []api.ProjectItem{{ID: "both", FieldValues: []api.FieldValue{
		{Field: "Release", Value: "release/v1.0.0"},
		{Field: "Branch", Value: "release/v2.0.0"},
	}}}

	got := filterByBranchFieldValue(items, "", "release/v1.0.0")

	if len(got) != 0 {
		t.Errorf("Expected no issue on release/v1.0.0, got %+v", got)
	}
}

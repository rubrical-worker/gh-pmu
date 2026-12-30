package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

// mockCloseClient implements closeClient for testing
type mockCloseClient struct {
	project *api.Project
	itemID  string

	// Error injection
	getProjectErr          error
	getProjectItemIDErr    error
	setProjectItemFieldErr error
	getIssueErr            error
	getIssueErrOnce        error // fails the first GetIssue only
	closeIssueErr          error
	addIssueCommentErr     error

	// Tracking
	issue          *api.Issue
	closedIssueID  string
	closedReason   string
	commentIssueID string
	commentBody    string
	setFieldCalls  []closeSetFieldCall
}

type closeSetFieldCall struct {
	fieldName string
	value     string
}

func newMockCloseClient() *mockCloseClient {
	return &mockCloseClient{
		project: &api.Project{
			ID:    "proj-1",
			Title: "Test Project",
		},
		itemID: "item-123",
		issue: &api.Issue{
			ID:     "issue-node-123",
			Number: 42,
			Title:  "Test Issue",
		},
	}
}

func (m *mockCloseClient) GetProject(owner string, number int) (*api.Project, error) {
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockCloseClient) GetProjectItemIDForIssue(projectID, owner, repo string, number int) (string, error) {
	if m.getProjectItemIDErr != nil {
		return "", m.getProjectItemIDErr
	}
	return m.itemID, nil
}

func (m *mockCloseClient) SetProjectItemField(projectID, itemID, fieldName, value string) error {
	m.setFieldCalls = append(m.setFieldCalls, closeSetFieldCall{fieldName: fieldName, value: value})
	return m.setProjectItemFieldErr
}

func (m *mockCloseClient) GetIssue(owner, repo string, number int) (*api.Issue, error) {
	if err := m.getIssueErrOnce; err != nil {
		m.getIssueErrOnce = nil
		return nil, err
	}
	if m.getIssueErr != nil {
		return nil, m.getIssueErr
	}
	return m.issue, nil
}

func (m *mockCloseClient) CloseIssue(issueID string, stateReason string) error {
	m.closedIssueID = issueID
	m.closedReason = stateReason
	return m.closeIssueErr
}

func (m *mockCloseClient) AddIssueComment(issueID, body string) (*api.Comment, error) {
	m.commentIssueID = issueID
	m.commentBody = body
	if m.addIssueCommentErr != nil {
		return nil, m.addIssueCommentErr
	}
	return &api.Comment{ID: "comment-1", Body: body}, nil
}

// ============================================================================
// updateStatusToDoneWithDeps Tests
// ============================================================================

func TestUpdateStatusToDoneWithDeps_Success(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"done": "Done"},
			},
		},
	}

	// Create a temp file to capture output
	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Read output
	_, _ = stdout.Seek(0, 0)
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(stdout)
	output := buf.String()

	if !strings.Contains(output, "#42") {
		t.Error("expected issue number in output")
	}
	if !strings.Contains(output, "Done") {
		t.Error("expected 'Done' status in output")
	}
}

// #863 AC2: --update-status resolves the status field NAME from config rather
// than hardcoding "Status", matching branch.go.
func TestUpdateStatusToDoneWithDeps_UsesConfiguredFieldName(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Workflow",
				Values: map[string]string{"done": "Shipped"},
			},
		},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	if err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mock.setFieldCalls) != 1 {
		t.Fatalf("expected 1 SetProjectItemField call, got %d", len(mock.setFieldCalls))
	}
	if mock.setFieldCalls[0].fieldName != "Workflow" {
		t.Errorf("expected field name 'Workflow', got %q", mock.setFieldCalls[0].fieldName)
	}
	if mock.setFieldCalls[0].value != "Shipped" {
		t.Errorf("expected value 'Shipped', got %q", mock.setFieldCalls[0].value)
	}
}

// #863 AC2: absent status mapping falls back to the capitalized default name.
func TestUpdateStatusToDoneWithDeps_FieldNameFallback(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields:       map[string]config.Field{}, // no status mapping
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	if err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mock.setFieldCalls) != 1 || mock.setFieldCalls[0].fieldName != "Status" {
		t.Errorf("expected fallback field name 'Status', got %+v", mock.setFieldCalls)
	}
}

func TestUpdateStatusToDoneWithDeps_WithRepoOverride(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"done": "Done"},
			},
		},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "other-org/other-repo", cfg, mock, stdout)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUpdateStatusToDoneWithDeps_InvalidRepoFormat(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "invalid-format", cfg, mock, stdout)
	if err == nil {
		t.Fatal("expected error for invalid repo format")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

func TestUpdateStatusToDoneWithDeps_NoRepoConfigured(t *testing.T) {
	mock := newMockCloseClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	if err == nil {
		t.Fatal("expected error when no repo configured")
	}
	if !strings.Contains(err.Error(), "no repository specified") {
		t.Errorf("expected 'no repository specified' error, got: %v", err)
	}
}

func TestUpdateStatusToDoneWithDeps_GetProjectError(t *testing.T) {
	mock := newMockCloseClient()
	mock.getProjectErr = errors.New("project not found")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("expected 'failed to get project' error, got: %v", err)
	}
}

func TestUpdateStatusToDoneWithDeps_IssueNotInProject(t *testing.T) {
	mock := newMockCloseClient()
	mock.getProjectItemIDErr = errors.New("issue not found in project")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to find issue in project") {
		t.Errorf("expected 'failed to find issue in project' error, got: %v", err)
	}
}

func TestUpdateStatusToDoneWithDeps_SetFieldError(t *testing.T) {
	mock := newMockCloseClient()
	mock.setProjectItemFieldErr = errors.New("API error")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"done": "Done"},
			},
		},
	}

	stdout, _ := os.CreateTemp("", "stdout")
	defer func() { _ = os.Remove(stdout.Name()) }()

	err := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to update status") {
		t.Errorf("expected 'failed to update status' error, got: %v", err)
	}
}

func TestNormalizeCloseReason(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		expected  string
		expectErr bool
	}{
		// not_planned variations
		{
			name:     "underscore not_planned",
			input:    "not_planned",
			expected: "not planned",
		},
		{
			name:     "space not planned",
			input:    "not planned",
			expected: "not planned",
		},
		{
			name:     "uppercase NOT_PLANNED",
			input:    "NOT_PLANNED",
			expected: "not planned",
		},
		{
			name:     "mixed case Not_Planned",
			input:    "Not_Planned",
			expected: "not planned",
		},
		{
			name:     "notplanned no separator",
			input:    "notplanned",
			expected: "not planned",
		},

		// completed variations
		{
			name:     "completed",
			input:    "completed",
			expected: "completed",
		},
		{
			name:     "COMPLETED uppercase",
			input:    "COMPLETED",
			expected: "completed",
		},
		{
			name:     "complete shorthand",
			input:    "complete",
			expected: "completed",
		},
		{
			name:     "done alias",
			input:    "done",
			expected: "completed",
		},

		// empty
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "whitespace only",
			input:    "  ",
			expected: "",
		},

		// invalid
		{
			name:      "invalid reason",
			input:     "invalid",
			expectErr: true,
		},
		{
			name:      "wontfix invalid",
			input:     "wontfix",
			expectErr: true,
		},
		{
			name:      "cancelled invalid",
			input:     "cancelled",
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := normalizeCloseReason(tt.input)

			if tt.expectErr {
				if err == nil {
					t.Errorf("expected error for input %q, got nil", tt.input)
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error for input %q: %v", tt.input, err)
				return
			}

			if result != tt.expected {
				t.Errorf("normalizeCloseReason(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestNewCloseCommand(t *testing.T) {
	cmd := newCloseCommand()

	// Verify command basics
	if cmd.Use != "close <issue-number>" {
		t.Errorf("unexpected Use: %s", cmd.Use)
	}

	if cmd.Short == "" {
		t.Error("Short description should not be empty")
	}

	// Verify flags exist
	flags := []struct {
		name      string
		shorthand string
	}{
		{"reason", "r"},
		{"comment", "c"},
		{"update-status", ""},
	}

	for _, f := range flags {
		flag := cmd.Flags().Lookup(f.name)
		if flag == nil {
			t.Errorf("flag --%s not found", f.name)
			continue
		}
		if f.shorthand != "" && flag.Shorthand != f.shorthand {
			t.Errorf("flag --%s shorthand = %q, want %q", f.name, flag.Shorthand, f.shorthand)
		}
	}
}

func TestNewCloseCommand_RequiresArg(t *testing.T) {
	cmd := newCloseCommand()

	// Command requires exactly 1 argument
	err := cmd.Args(cmd, []string{})
	if err == nil {
		t.Error("expected error when no arguments provided")
	}

	err = cmd.Args(cmd, []string{"123"})
	if err != nil {
		t.Errorf("unexpected error with one argument: %v", err)
	}

	err = cmd.Args(cmd, []string{"123", "456"})
	if err == nil {
		t.Error("expected error when too many arguments provided")
	}
}

// ============================================================================
// runCloseWithClient Tests
// ============================================================================

func TestRunCloseWithClient_BasicClose(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.closedIssueID != "issue-node-123" {
		t.Errorf("expected closedIssueID 'issue-node-123', got %q", mock.closedIssueID)
	}
	if mock.closedReason != "" {
		t.Errorf("expected empty reason, got %q", mock.closedReason)
	}
}

func TestRunCloseWithClient_WithCompletedReason(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "completed", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.closedReason != "COMPLETED" {
		t.Errorf("expected reason 'COMPLETED', got %q", mock.closedReason)
	}
}

func TestRunCloseWithClient_WithNotPlannedReason(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "not planned", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.closedReason != "NOT_PLANNED" {
		t.Errorf("expected reason 'NOT_PLANNED', got %q", mock.closedReason)
	}
}

func TestRunCloseWithClient_WithComment(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "", "Fixed in v1.0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.commentIssueID != "issue-node-123" {
		t.Errorf("expected comment on issue-node-123, got %q", mock.commentIssueID)
	}
	if mock.commentBody != "Fixed in v1.0" {
		t.Errorf("expected comment body 'Fixed in v1.0', got %q", mock.commentBody)
	}
	if mock.closedIssueID != "issue-node-123" {
		t.Errorf("expected issue closed after comment")
	}
}

func TestRunCloseWithClient_WithReasonAndComment(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "not planned", "Duplicate of #100")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.closedReason != "NOT_PLANNED" {
		t.Errorf("expected reason 'NOT_PLANNED', got %q", mock.closedReason)
	}
	if mock.commentBody != "Duplicate of #100" {
		t.Errorf("expected comment body, got %q", mock.commentBody)
	}
}

func TestRunCloseWithClient_GetIssueError(t *testing.T) {
	mock := newMockCloseClient()
	mock.getIssueErr = errors.New("issue not found")
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 999, "", "")
	if err == nil {
		t.Fatal("expected error when issue not found")
	}
	if !strings.Contains(err.Error(), "failed to get issue #999") {
		t.Errorf("expected 'failed to get issue' error, got: %v", err)
	}
}

func TestRunCloseWithClient_CloseError(t *testing.T) {
	mock := newMockCloseClient()
	mock.closeIssueErr = errors.New("mutation failed")
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "", "")
	if err == nil {
		t.Fatal("expected error when close fails")
	}
	if !strings.Contains(err.Error(), "failed to close issue #42") {
		t.Errorf("expected 'failed to close issue' error, got: %v", err)
	}
}

func TestRunCloseWithClient_CommentError(t *testing.T) {
	mock := newMockCloseClient()
	mock.addIssueCommentErr = errors.New("comment failed")
	cmd := newCloseCommand()

	err := runCloseWithClient(cmd, mock, "test-org", "test-repo", 42, "", "some comment")
	if err == nil {
		t.Fatal("expected error when comment fails")
	}
	if !strings.Contains(err.Error(), "failed to add closing comment") {
		t.Errorf("expected 'failed to add closing comment' error, got: %v", err)
	}
	// Issue should NOT be closed if comment failed
	if mock.closedIssueID != "" {
		t.Error("issue should not be closed when comment fails")
	}
}

// ============================================================================
// reasonToGraphQL Tests
// ============================================================================

func TestReasonToGraphQL(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"completed", "COMPLETED"},
		{"not planned", "NOT_PLANNED"},
		{"", ""},
		{"unknown", ""},
	}

	for _, tt := range tests {
		result := reasonToGraphQL(tt.input)
		if result != tt.expected {
			t.Errorf("reasonToGraphQL(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

// TestRunClose_InvalidIssueNumber verifies that close parses its issue-number
// argument strictly: "not-a-number", "123abc", "0" and "-1" fail with the
// invalid-issue-number error. runClose returns that error before resolving the
// repository or creating an API client, so no API call is made (#1019).
// The test runs from an empty temp directory, so a regression fails at
// config load instead of reaching the API.
func TestRunClose_InvalidIssueNumber(t *testing.T) {
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("failed to chdir to temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	for _, arg := range []string{"not-a-number", "123abc", "0", "-1"} {
		t.Run(arg, func(t *testing.T) {
			cmd := newCloseCommand()
			opts := &closeOptions{}

			err := runClose(cmd, []string{arg}, opts)
			if err == nil {
				t.Fatalf("expected error for issue number %q, got nil", arg)
			}
			want := "invalid issue number: " + arg
			if err.Error() != want {
				t.Errorf("expected error %q, got %q", want, err.Error())
			}
		})
	}
}

// TestCloseCommand_RejectsZeroAndNegativeIssueNumber drives the cobra command
// with "--" so "-1" reaches close as an argument rather than a flag (#1019).
// It runs from an empty temp directory, so a valid number fails at config
// load inside runClose rather than reaching the API.
func TestCloseCommand_RejectsZeroAndNegativeIssueNumber(t *testing.T) {
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("failed to chdir to temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	for _, arg := range []string{"0", "-1"} {
		t.Run(arg, func(t *testing.T) {
			root := NewRootCommand()
			root.SetArgs([]string{"close", "--", arg})
			root.SetOut(&bytes.Buffer{})
			root.SetErr(&bytes.Buffer{})
			err := root.Execute()
			if err == nil {
				t.Fatalf("expected error for issue number %q, got nil", arg)
			}
			want := "invalid issue number: " + arg
			if err.Error() != want {
				t.Errorf("expected error %q, got %q", want, err.Error())
			}
		})
	}

	t.Run("valid number reaches config load", func(t *testing.T) {
		root := NewRootCommand()
		root.SetArgs([]string{"close", "123"})
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		err := root.Execute()
		if err == nil {
			t.Fatal("expected config load error from runClose in an empty directory, got nil")
		}
		if !strings.Contains(err.Error(), "failed to load configuration") {
			t.Errorf("expected runClose's config load error, got %q", err.Error())
		}
	})
}

func TestRunClose_InvalidReason(t *testing.T) {
	cmd := newCloseCommand()
	opts := &closeOptions{
		reason: "invalid_reason",
	}

	err := runClose(cmd, []string{"123"}, opts)
	if err == nil {
		t.Error("expected error for invalid close reason")
	}
}

// close --update-status warned when the status move failed and exited 0 (#980).
// The status move failing alone is a partial success (the issue is closed);
// the status move and the close both failing is a failure.
func TestRunCloseWithDeps_UpdateStatusFailureSetsExitCode(t *testing.T) {
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}
	cases := map[string]struct {
		closeErr    error
		wantPartial bool
	}{
		"status move fails":          {closeErr: nil, wantPartial: true},
		"status move and close fail": {closeErr: errors.New("mutation failed"), wantPartial: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mock := newMockCloseClient()
			mock.setProjectItemFieldErr = errors.New("field update failed")
			mock.closeIssueErr = tc.closeErr
			cmd := newCloseCommand()
			cmd.SetOut(new(bytes.Buffer))

			oldErr := os.Stderr
			_, w, _ := os.Pipe()
			os.Stderr = w
			err := runCloseWithDeps(cmd, mock, "test-org", "test-repo", 42, "completed", "", func() error {
				return updateStatusToDoneWithDeps(42, "", cfg, mock, w)
			})
			_ = w.Close()
			os.Stderr = oldErr

			if err == nil {
				t.Fatal("expected an error when the status move fails, got nil")
			}
			if got := api.IsPartialSuccess(err); got != tc.wantPartial {
				t.Errorf("IsPartialSuccess = %v, want %v; err: %v", got, tc.wantPartial, err)
			}
			if tc.wantPartial && !strings.Contains(err.Error(), "#42") {
				t.Errorf("expected the error to name #42, got: %v", err)
			}
		})
	}
}

func TestRunCloseWithDeps_UpdateStatusSucceeds(t *testing.T) {
	mock := newMockCloseClient()
	cmd := newCloseCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCloseWithDeps(cmd, mock, "test-org", "test-repo", 42, "", "", func() error { return nil })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.closedIssueID != "issue-node-123" {
		t.Errorf("expected the issue to be closed, got %q", mock.closedIssueID)
	}
}

// ============================================================================
// close --update-status done-transition validation (#1093)
// ============================================================================

func idpfCloseConfig() *config.Config {
	return &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Framework:    "IDPF",
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"done": "Done"},
			},
		},
	}
}

// runCloseUpdateStatus runs close --update-status on issue #42 against mock and
// returns what was written to stdout by the status move, and the error.
func runCloseUpdateStatus(t *testing.T, cfg *config.Config, mock *mockCloseClient, comment string) (string, error) {
	t.Helper()
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer func() { _ = stdout.Close() }()

	cmd := newCloseCommand()
	cmd.SetOut(new(bytes.Buffer))
	runErr := runCloseWithDeps(cmd, mock, "test-org", "test-repo", 42, "completed", comment, func() error {
		return updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)
	})

	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatalf("failed to read output: %v", err)
	}
	return string(output), runErr
}

func TestRunCloseWithDeps_UpdateStatusRefusedLeavesIssueUntouched(t *testing.T) {
	cases := map[string]struct {
		body        string
		wantMessage string
	}{
		"empty body":         {body: "  \n", wantMessage: "Empty body"},
		"unchecked criteria": {body: "## AC\n- [x] one\n- [ ] two\n", wantMessage: "1 unchecked checkbox(es)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mock := newMockCloseClient()
			mock.issue.Body = tc.body

			_, err := runCloseUpdateStatus(t, idpfCloseConfig(), mock, "closing comment")

			if err == nil {
				t.Fatal("expected the close to be refused, got nil error")
			}
			if !strings.Contains(err.Error(), tc.wantMessage) {
				t.Errorf("expected error containing %q, got: %v", tc.wantMessage, err)
			}
			if api.IsPartialSuccess(err) {
				t.Errorf("a refusal must not be a partial success: %v", err)
			}
			if len(mock.setFieldCalls) != 0 {
				t.Errorf("status must not be written, got %+v", mock.setFieldCalls)
			}
			if mock.closedIssueID != "" {
				t.Errorf("issue must stay open, closed %q", mock.closedIssueID)
			}
			if mock.commentIssueID != "" {
				t.Errorf("no comment must be posted, got %q", mock.commentBody)
			}
		})
	}
}

func TestRunCloseWithDeps_CloseFailureAfterStatusMoveSaysIssueWasMoved(t *testing.T) {
	mock := newMockCloseClient()
	mock.issue.Body = "- [x] one\n"
	mock.closeIssueErr = errors.New("mutation failed")

	_, err := runCloseUpdateStatus(t, idpfCloseConfig(), mock, "")

	if err == nil {
		t.Fatal("expected an error when the close fails, got nil")
	}
	want := "issue #42 was moved to done but not closed"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("expected error containing %q, got: %v", want, err)
	}
	if !errors.Is(err, mock.closeIssueErr) {
		t.Errorf("expected the close error to be wrapped, got: %v", err)
	}
	if api.IsPartialSuccess(err) {
		t.Errorf("a failed close must not be a partial success: %v", err)
	}
}

// close has no --force, so a refusal it could bypass must name the move that
// can, against the repository the close targeted.
func TestRunCloseWithDeps_CheckboxRefusalNamesMoveForce(t *testing.T) {
	mock := newMockCloseClient()
	mock.issue.Body = "- [ ] two\n"
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer func() { _ = stdout.Close() }()

	err = updateStatusToDoneWithDeps(42, "other-org/other-repo", idpfCloseConfig(), mock, stdout)

	if err == nil {
		t.Fatal("expected a refusal, got nil error")
	}
	want := "gh pmu move 42 --status done --force --repo other-org/other-repo"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("expected error containing %q, got: %v", want, err)
	}
}

// Lines accepted by a configured gate marker are reported, as move reports
// them, so a pass is never silent about what it accepted (#923).
func TestRunCloseWithDeps_UpdateStatusReportsGateWaivers(t *testing.T) {
	mock := newMockCloseClient()
	mock.issue.Body = "- [x] one\n- [ ] ship it (post-merge)\n"
	cfg := idpfCloseConfig()
	cfg.CheckboxGateMarkers = []string{"(post-merge)"}

	output, err := runCloseUpdateStatus(t, cfg, mock, "")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "#42: 1 unchecked AC line(s) accepted as gates:"
	if !strings.Contains(output, want) {
		t.Errorf("expected output containing %q, got: %q", want, output)
	}
}

// The rules apply to the done transition, whatever option name the project
// maps "done" to.
func TestUpdateStatusToDoneWithDeps_RefusesUnderRenamedDoneValue(t *testing.T) {
	mock := newMockCloseClient()
	cfg := idpfCloseConfig()
	cfg.Fields["status"] = config.Field{Field: "Status", Values: map[string]string{"done": "Shipped"}}

	_, err := runCloseUpdateStatus(t, cfg, mock, "")

	var refusal *ValidationError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected a validation refusal, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 {
		t.Errorf("status must not be written, got %+v", mock.setFieldCalls)
	}
}

// assertCloseStopped checks that close neither wrote anything nor reported a
// partial success.
func assertCloseStopped(t *testing.T, mock *mockCloseClient, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected the close to be stopped, got nil error")
	}
	if api.IsPartialSuccess(err) {
		t.Errorf("a stopped close must not be a partial success: %v", err)
	}
	if len(mock.setFieldCalls) != 0 {
		t.Errorf("status must not be written, got %+v", mock.setFieldCalls)
	}
	if mock.closedIssueID != "" {
		t.Errorf("issue must stay open, closed %q", mock.closedIssueID)
	}
	if mock.commentIssueID != "" {
		t.Errorf("no comment must be posted, got %q", mock.commentBody)
	}
}

// A body that cannot be read cannot be validated, so the issue is not closed
// even when the next fetch would have succeeded.
func TestRunCloseWithDeps_UnreadableBodyLeavesIssueOpen(t *testing.T) {
	mock := newMockCloseClient()
	fetchErr := errors.New("api unavailable")
	mock.getIssueErrOnce = fetchErr

	_, err := runCloseUpdateStatus(t, idpfCloseConfig(), mock, "closing comment")

	assertCloseStopped(t, mock, err)
	if !errors.Is(err, fetchErr) {
		t.Errorf("expected the fetch error to be wrapped, got: %v", err)
	}
}

// A project lookup that fails must not let an issue close unchecked.
func TestRunCloseWithDeps_ProjectLookupFailureStillValidates(t *testing.T) {
	cases := map[string]func(*mockCloseClient){
		"project":      func(m *mockCloseClient) { m.getProjectErr = errors.New("project unavailable") },
		"project item": func(m *mockCloseClient) { m.getProjectItemIDErr = errors.New("lookup failed") },
	}
	for name, inject := range cases {
		t.Run(name, func(t *testing.T) {
			mock := newMockCloseClient()
			inject(mock)

			_, err := runCloseUpdateStatus(t, idpfCloseConfig(), mock, "")

			assertCloseStopped(t, mock, err)
		})
	}
}

// A configuration that is there but cannot be used stops before the rules can
// be checked, so it stops the close too. --repo gets close past its own config
// read, so these reach the status move.
func TestRunCloseWithDeps_UnusableConfigLeavesIssueOpen(t *testing.T) {
	cases := map[string]struct {
		config string
		want   string
	}{
		"IDPF without project.number": {
			config: `{"framework":"IDPF","project":{"owner":"test-org"},"repositories":["test-org/test-repo"]}`,
			want:   "invalid configuration",
		},
		"unparseable": {
			config: `{"framework":"IDPF",`,
			want:   "failed to load configuration",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			origDir, err := os.Getwd()
			if err != nil {
				t.Fatalf("failed to get working directory: %v", err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), []byte(tc.config), 0o600); err != nil {
				t.Fatalf("failed to write config: %v", err)
			}
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("failed to chdir to temp dir: %v", err)
			}
			t.Cleanup(func() { _ = os.Chdir(origDir) })

			mock := newMockCloseClient()
			cmd := newCloseCommand()
			cmd.SetOut(new(bytes.Buffer))

			err = runCloseWithDeps(cmd, mock, "test-org", "test-repo", 42, "", "", func() error {
				return updateStatusToDone(42, "test-org/test-repo")
			})

			assertCloseStopped(t, mock, err)
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}

// A config link that is not followed is a config that is there, and may be an
// IDPF one, so it stops the close like any other that cannot be used (#1181).
func TestRunCloseWithDeps_ConfigLinkToAnotherShareLeavesIssueOpen(t *testing.T) {
	dir := t.TempDir()
	shipConfigLinkToShare(t, dir)
	chdirTemp(t, dir)
	mock := newMockCloseClient()
	cmd := newCloseCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCloseWithDeps(cmd, mock, "test-org", "test-repo", 42, "", "", func() error {
		return updateStatusToDone(42, "test-org/test-repo")
	})

	assertCloseStopped(t, mock, err)
	if !errors.Is(err, config.ErrLinkRootRefused) {
		t.Errorf("expected the refusal of the link, got: %v", err)
	}
}

// The body suggestion must edit the issue in the repository the close targeted.
func TestRunCloseWithDeps_EmptyBodyRefusalNamesRepo(t *testing.T) {
	mock := newMockCloseClient()
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer func() { _ = stdout.Close() }()

	err = updateStatusToDoneWithDeps(42, "other-org/other-repo", idpfCloseConfig(), mock, stdout)

	if err == nil {
		t.Fatal("expected a refusal, got nil error")
	}
	want := `gh issue edit 42 --body "<description>" --repo other-org/other-repo`
	if !strings.Contains(err.Error(), want) {
		t.Errorf("expected error containing %q, got: %v", want, err)
	}
}

// #1113: checkbox lines come from issue bodies, which other users can write.
// runUpdateStatusWithBody runs close's move to done on an IDPF project for an
// issue with this body, and returns what it printed and its error.
func runUpdateStatusWithBody(t *testing.T, body string) (string, error) {
	t.Helper()
	mock := newMockCloseClient()
	mock.issue.Body = body
	cfg := &config.Config{
		Framework:           "IDPF",
		Project:             config.Project{Owner: "test-org", Number: 1},
		Repositories:        []string{"test-org/test-repo"},
		CheckboxGateMarkers: []string{"→ QA: #N"},
	}
	stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatalf("failed to create output file: %v", err)
	}
	defer func() { _ = stdout.Close() }()

	runErr := updateStatusToDoneWithDeps(42, "", cfg, mock, stdout)

	out, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatalf("failed to read output file: %v", err)
	}
	return string(out), runErr
}

func TestUpdateStatusToDoneWithDeps_RefusalStripsControlChars(t *testing.T) {
	_, err := runUpdateStatusWithBody(t, "- [ ] "+hostileTitle)

	if err == nil {
		t.Fatal("expected the unchecked box to be refused")
	}
	assertStrippedOutput(t, err.Error(), "  [ ] "+hostileTitleStripped+"\n")
}

func TestUpdateStatusToDoneWithDeps_GateWaiverReportStripsControlChars(t *testing.T) {
	out, err := runUpdateStatusWithBody(t, "- [ ] "+hostileTitle+" → QA: #12")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertStrippedOutput(t, out, "\n    "+hostileTitleStripped+" → QA: #12\n")
}

// The status move parses the repository itself, so it holds the same rule as
// close does (#1132).
func TestUpdateStatusToDoneWithDeps_MalformedRepository(t *testing.T) {
	tests := []struct {
		name, repoFlag, configured, want string
	}{
		{"flag", "owner/", "owner/repo", "invalid --repo format"},
		{"configured", "", "owner/repo/extra", "invalid configured repository format"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newMockCloseClient()
			client.getProjectErr = errors.New("API called")
			client.getIssueErr = errors.New("API called")
			cfg := &config.Config{Repositories: []string{tt.configured}}

			err := updateStatusToDoneWithDeps(42, tt.repoFlag, cfg, client, os.Stdout)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

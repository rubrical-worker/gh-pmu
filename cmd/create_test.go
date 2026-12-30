package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

// mockCreateClient implements createClient for testing
type mockCreateClient struct {
	createdIssue  *api.Issue
	project       *api.Project
	projectFields []api.ProjectField
	itemID        string
	issuesByLabel []api.Issue

	// Capture for verification
	lastBody      string
	lastLabels    []string
	lastAssignees []string
	lastMilestone string
	setFieldCalls []createSetFieldCall
	createCalls   int

	getProjectCalls   int
	lastProjectOwner  string
	lastProjectNumber int

	// Error injection
	createIssueErr          error
	getProjectErr           error
	getProjectFieldsErr     error
	addIssueToProjectErr    error
	setProjectItemFieldErr  error
	getOpenIssuesByLabelErr error
}

func newMockCreateClient() *mockCreateClient {
	return &mockCreateClient{
		createdIssue: &api.Issue{
			ID:     "issue-1",
			Number: 42,
			Title:  "New Issue",
			URL:    "https://github.com/owner/repo/issues/42",
		},
		project: &api.Project{
			ID:    "proj-1",
			Title: "Test Project",
		},
		projectFields: []api.ProjectField{
			{ID: "STATUS_FIELD", Name: "Status", DataType: "SINGLE_SELECT"},
			{ID: "BRANCH_FIELD", Name: "Branch", DataType: "TEXT"},
		},
		itemID: "item-123",
	}
}

func (m *mockCreateClient) CreateIssueWithOptions(owner, repo, title, body string, labels, assignees []string, milestone string) (*api.Issue, error) {
	m.createCalls++
	if m.createIssueErr != nil {
		return nil, m.createIssueErr
	}
	m.lastBody = body
	m.lastLabels = labels
	m.lastAssignees = assignees
	m.lastMilestone = milestone
	issue := m.createdIssue
	issue.Title = title
	return issue, nil
}

func (m *mockCreateClient) GetProject(owner string, number int) (*api.Project, error) {
	m.getProjectCalls++
	m.lastProjectOwner, m.lastProjectNumber = owner, number
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockCreateClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	if m.getProjectFieldsErr != nil {
		return nil, m.getProjectFieldsErr
	}
	return m.projectFields, nil
}

func (m *mockCreateClient) AddIssueToProject(projectID, issueID string) (string, error) {
	if m.addIssueToProjectErr != nil {
		return "", m.addIssueToProjectErr
	}
	return m.itemID, nil
}

func (m *mockCreateClient) SetProjectItemField(projectID, itemID, fieldName, value string) error {
	m.setFieldCalls = append(m.setFieldCalls, createSetFieldCall{fieldName: fieldName, value: value})
	return m.setProjectItemFieldErr
}

type createSetFieldCall struct {
	fieldName string
	value     string
}

func (m *mockCreateClient) GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error) {
	if m.getOpenIssuesByLabelErr != nil {
		return nil, m.getOpenIssuesByLabelErr
	}
	return m.issuesByLabel, nil
}

// ============================================================================
// #924: --project override
// ============================================================================

func TestParseProjectRef(t *testing.T) {
	tests := []struct {
		in        string
		wantOwner string
		wantNum   int
		wantErr   bool
	}{
		{"other-org/7", "other-org", 7, false},
		{"12", "local-owner", 12, false},
		{" other-org/7 ", "other-org", 7, false},
		{"", "", 0, true},
		{"other-org/x", "", 0, true},
		{"other-org/0", "", 0, true},
		{"a/b/3", "", 0, true},
		{"/7", "", 0, true},
	}
	for _, tt := range tests {
		owner, num, err := parseProjectRef(tt.in, "local-owner")
		if (err != nil) != tt.wantErr {
			t.Errorf("parseProjectRef(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if !tt.wantErr && (owner != tt.wantOwner || num != tt.wantNum) {
			t.Errorf("parseProjectRef(%q) = %q, %d; want %q, %d", tt.in, owner, num, tt.wantOwner, tt.wantNum)
		}
	}
}

func projectOverrideCfg() *config.Config {
	return &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"owner/repo", "owner/second"},
	}
}

func TestRunCreateWithDeps_ProjectOverrideAddsToNamedProject(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T", repo: "other-org/target", project: "other-org/7"}, projectOverrideCfg(), client, "other-org", "target")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if client.lastProjectOwner != "other-org" || client.lastProjectNumber != 7 {
		t.Errorf("project = %s #%d, want other-org #7", client.lastProjectOwner, client.lastProjectNumber)
	}
	if client.createCalls != 1 {
		t.Errorf("createCalls = %d, want 1", client.createCalls)
	}
}

func TestRunCreateWithDeps_UnconfiguredRepoWithoutProjectRefuses(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T", repo: "other-org/target"}, projectOverrideCfg(), client, "other-org", "target")

	if err == nil || !strings.Contains(err.Error(), "--project") {
		t.Fatalf("Expected refusal naming --project, got: %v", err)
	}
	if client.createCalls != 0 || client.getProjectCalls != 0 {
		t.Errorf("refusal must create nothing and touch no project: createCalls=%d getProjectCalls=%d", client.createCalls, client.getProjectCalls)
	}
}

func TestRunCreateWithDeps_UnconfiguredRepoFromFileWithoutProjectRefuses(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))
	opts := &createOptions{repo: "other-org/target", fromFile: "issue.yml", parsedFile: &issueFromFile{Title: "T"}}

	err := runCreateWithDeps(cmd, opts, projectOverrideCfg(), client, "other-org", "target")

	if err == nil || !strings.Contains(err.Error(), "--project") || client.createCalls != 0 {
		t.Fatalf("Expected --from-file to refuse the same way, got err=%v createCalls=%d", err, client.createCalls)
	}
}

func TestRunCreateWithDeps_ConfiguredRepoKeepsLocalProject(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T", repo: "Owner/Second"}, projectOverrideCfg(), client, "Owner", "Second")

	if err != nil {
		t.Fatalf("Configured repository (any listed, case-insensitive) must not refuse: %v", err)
	}
	if client.lastProjectOwner != "test-owner" || client.lastProjectNumber != 1 {
		t.Errorf("project = %s #%d, want local test-owner #1", client.lastProjectOwner, client.lastProjectNumber)
	}
}

func TestRunCreateWithDeps_InvalidProjectRefIsRejectedBeforeCreate(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T", repo: "other-org/target", project: "other-org/nope"}, projectOverrideCfg(), client, "other-org", "target")

	if err == nil || client.createCalls != 0 {
		t.Fatalf("Expected invalid --project rejected before create, got err=%v createCalls=%d", err, client.createCalls)
	}
}

func TestRunCreateWithDeps_DryRunShowsOverrideProject(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	err := runCreateWithDeps(cmd, &createOptions{title: "T", repo: "other-org/target", project: "other-org/7", dryRun: true}, projectOverrideCfg(), client, "other-org", "target")

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !strings.Contains(buf.String(), "(other-org #7)") {
		t.Errorf("Expected dry run to name the override project, got: %s", buf.String())
	}
	if client.createCalls != 0 {
		t.Errorf("dry run created an issue")
	}
}

func overrideTargets(fields []api.ProjectField) *createTargets {
	return &createTargets{
		project:      &api.Project{ID: "proj-7", Title: "Other"},
		projectOwner: "other-org", projectNumber: 7, overridden: true,
		fields: fields,
	}
}

// #950: on a --project override the dry run makes the same check the real run
// does, so a status or priority the target board cannot take is shown as left
// unset with its reason, not as a value that will be written.
func TestPrintCreateDryRun_OverrideShowsUnresolvableFieldsAsUnset(t *testing.T) {
	fields := []api.ProjectField{
		{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Backlog"}}},
	}
	cfg := &config.Config{Defaults: config.Defaults{Priority: "P1"}}
	cmd := newCreateCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	printCreateDryRun(cmd, cfg, overrideTargets(fields), createPreview{repo: "other-org/target", title: "T", status: "Todo"})

	out := buf.String()
	wantStatus := `Status:     (will be left unset: "Todo" is not an option of Status)`
	wantPriority := `Priority:   (will be left unset: the project has no Priority field)`
	if !strings.Contains(out, wantStatus) || !strings.Contains(out, wantPriority) {
		t.Errorf("expected unresolvable status and priority shown as left unset:\nwant %q\nand  %q\ngot:\n%s", wantStatus, wantPriority, out)
	}
}

func TestPrintCreateDryRun_OverrideShowsResolvableFieldValues(t *testing.T) {
	fields := []api.ProjectField{
		{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Backlog"}}},
		{Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "P1"}}},
	}
	cfg := &config.Config{Defaults: config.Defaults{Priority: "P1"}}
	cmd := newCreateCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	printCreateDryRun(cmd, cfg, overrideTargets(fields), createPreview{repo: "other-org/target", title: "T", status: "Backlog"})

	out := buf.String()
	if !strings.Contains(out, "Status:     Backlog\n") || !strings.Contains(out, "Priority:   P1 (config default)\n") {
		t.Errorf("expected resolvable values printed as before, got:\n%s", out)
	}
}

func TestPrintCreateDryRun_WithoutOverrideOutputUnchanged(t *testing.T) {
	// Without --project nothing is pre-checked, matching setCreateFields: the
	// values print as resolved even when the fetched fields lack them.
	targets := &createTargets{project: &api.Project{ID: "proj-1", Title: "Local"}, projectOwner: "o", projectNumber: 1,
		fields: []api.ProjectField{{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Backlog"}}}}}
	cfg := &config.Config{Defaults: config.Defaults{Priority: "P1"}}
	cmd := newCreateCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)

	printCreateDryRun(cmd, cfg, targets, createPreview{repo: "o/r", title: "T", milestone: "", status: "Todo"})

	want := "Dry run: no issue will be created.\n" +
		"  Repository: o/r\n" +
		"  Project:    Local (o #1)\n" +
		"  Title:      T\n" +
		"  Body:       \n" +
		"  Labels:     (none)\n" +
		"  Assignees:  (none)\n" +
		"  Milestone:  (none)\n" +
		"  Status:     Todo\n" +
		"  Priority:   P1 (config default)\n" +
		"  Branch:     (none)\n"
	if buf.String() != want {
		t.Errorf("dry-run output without override changed:\nwant:\n%s\ngot:\n%s", want, buf.String())
	}
}

func TestSetCreateFields_OverrideResolvesAgainstSelectedProject(t *testing.T) {
	client := newMockCreateClient()
	fields := []api.ProjectField{
		{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Backlog"}, {Name: "Done"}}},
		{Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "P0"}, {Name: "P1"}}},
	}

	failed, unset, err := setCreateFields(client, &config.Config{}, overrideTargets(fields), "item-1", "Backlog", "P9")

	if err != nil || len(failed) != 0 {
		t.Fatalf("an absent alias must not fail the creation: failed=%v err=%v", failed, err)
	}
	if len(client.setFieldCalls) != 1 || client.setFieldCalls[0].fieldName != "Status" || client.setFieldCalls[0].value != "Backlog" {
		t.Errorf("setFieldCalls = %+v, want only Status=Backlog", client.setFieldCalls)
	}
	if len(unset) != 1 || !strings.Contains(unset[0], "Priority") || !strings.Contains(unset[0], "P9") || !strings.Contains(unset[0], "other-org #7") {
		t.Errorf("unset = %v, want Priority P9 reported by name against other-org #7", unset)
	}
}

func TestSetCreateFields_OverrideMissingFieldReportedUnset(t *testing.T) {
	client := newMockCreateClient()
	fields := []api.ProjectField{{Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "Backlog"}}}}

	failed, unset, err := setCreateFields(client, &config.Config{}, overrideTargets(fields), "item-1", "", "P1")

	if err != nil || len(failed) != 0 || len(client.setFieldCalls) != 0 {
		t.Fatalf("missing field must be skipped, not attempted: failed=%v err=%v calls=%+v", failed, err, client.setFieldCalls)
	}
	if len(unset) != 1 || !strings.Contains(unset[0], "Priority") {
		t.Errorf("unset = %v, want the missing Priority field named", unset)
	}
}

func TestSetCreateFields_ConfiguredProjectBehaviorUnchanged(t *testing.T) {
	// Without --project nothing is pre-checked: the write decides, as before.
	client := newMockCreateClient()
	targets := &createTargets{project: &api.Project{ID: "proj-1"}, projectOwner: "o", projectNumber: 1,
		fields: []api.ProjectField{{Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{Name: "P0"}}}}}

	_, unset, _ := setCreateFields(client, &config.Config{}, targets, "item-1", "", "P9")

	if len(unset) != 0 || len(client.setFieldCalls) != 1 {
		t.Errorf("configured project: unset=%v calls=%+v, want the write attempted and nothing pre-skipped", unset, client.setFieldCalls)
	}
}

func TestCreateCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("create command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("create")) {
		t.Error("Expected help output to mention 'create'")
	}
}

func TestCreateCommand_HasTitleFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("title")
	if flag == nil {
		t.Fatal("Expected --title flag to exist")
	}
}

func TestCreateCommand_HasBodyFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("body")
	if flag == nil {
		t.Fatal("Expected --body flag to exist")
	}
}

func TestCreateCommand_HasStatusFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("status")
	if flag == nil {
		t.Fatal("Expected --status flag to exist")
	}
}

func TestCreateCommand_HasPriorityFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("priority")
	if flag == nil {
		t.Fatal("Expected --priority flag to exist")
	}
}

func TestCreateCommand_HasLabelFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("label")
	if flag == nil {
		t.Fatal("Expected --label flag to exist")
	}
}

func TestCreateCommand_HasAssigneeFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("assignee")
	if flag == nil {
		t.Fatal("Expected --assignee flag to exist")
	}
	if flag.Shorthand != "a" {
		t.Errorf("Expected shorthand 'a', got '%s'", flag.Shorthand)
	}
	if flag.Value.Type() != "stringArray" {
		t.Errorf("Expected --assignee to be stringArray, got %s", flag.Value.Type())
	}
}

func TestCreateCommand_HasMilestoneFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("milestone")
	if flag == nil {
		t.Fatal("Expected --milestone flag to exist")
	}
	if flag.Shorthand != "m" {
		t.Errorf("Expected shorthand 'm', got '%s'", flag.Shorthand)
	}
}

func TestCreateCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("repo")
	if flag == nil {
		t.Fatal("Expected --repo flag to exist")
	}
	if flag.Shorthand != "R" {
		t.Errorf("Expected shorthand 'R', got '%s'", flag.Shorthand)
	}
}

func TestCreateCommand_HasFromFileFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("from-file")
	if flag == nil {
		t.Fatal("Expected --from-file flag to exist")
	}
	if flag.Shorthand != "f" {
		t.Errorf("Expected shorthand 'f', got '%s'", flag.Shorthand)
	}
}

// =============================================================================
// REQ-006: Integration with Create Command
// =============================================================================

func TestCreateCommand_RequiresTitleInNonInteractiveMode(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--body", "test body"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when title not provided with --body")
	}
}

// ============================================================================
// Label Merging Logic Tests
//
// These exercise the real merge in runCreateWithDeps (create.go:256-257) and
// assert on the labels the mock client actually received, so a regression in
// the merge — dropped config defaults, dropped CLI labels, or wrong order —
// fails the test.
// ============================================================================

// runCreateForLabels invokes the real create path with the given config default
// labels and CLI labels, returning the labels that reached the API client.
func runCreateForLabels(t *testing.T, configLabels, cliLabels []string) []string {
	t.Helper()

	client := newMockCreateClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"owner/repo"},
		Defaults:     config.Defaults{Labels: configLabels},
	}
	opts := &createOptions{title: "Test Issue", labels: cliLabels}

	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))

	if err := runCreateWithDeps(cmd, opts, cfg, client, "owner", "repo"); err != nil {
		t.Fatalf("runCreateWithDeps failed: %v", err)
	}
	return client.lastLabels
}

func TestLabelMerging_EmptyDefaults(t *testing.T) {
	labels := runCreateForLabels(t, []string{}, []string{"bug", "urgent"})

	if len(labels) != 2 {
		t.Fatalf("Expected 2 labels, got %d: %v", len(labels), labels)
	}
	if labels[0] != "bug" || labels[1] != "urgent" {
		t.Errorf("Expected [bug urgent], got %v", labels)
	}
}

func TestLabelMerging_WithDefaults(t *testing.T) {
	labels := runCreateForLabels(t, []string{"enhancement"}, []string{"bug", "urgent"})

	if len(labels) != 3 {
		t.Fatalf("Expected 3 labels, got %d: %v", len(labels), labels)
	}
	// Config defaults must precede CLI labels.
	if labels[0] != "enhancement" || labels[1] != "bug" || labels[2] != "urgent" {
		t.Errorf("Expected [enhancement bug urgent], got %v", labels)
	}
}

func TestLabelMerging_NoCLILabels(t *testing.T) {
	labels := runCreateForLabels(t, []string{"enhancement", "auto-created"}, nil)

	if len(labels) != 2 {
		t.Fatalf("Expected 2 labels, got %d: %v", len(labels), labels)
	}
	if labels[0] != "enhancement" || labels[1] != "auto-created" {
		t.Errorf("Expected [enhancement auto-created], got %v", labels)
	}
}

func TestLabelMerging_BothEmpty(t *testing.T) {
	labels := runCreateForLabels(t, []string{}, nil)

	if len(labels) != 0 {
		t.Errorf("Expected 0 labels, got %d: %v", len(labels), labels)
	}
}

func TestLabelMerging_PassesAssigneesAndMilestone(t *testing.T) {
	client := newMockCreateClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"owner/repo"},
		Defaults:     config.Defaults{Labels: []string{"enhancement"}},
	}
	opts := &createOptions{
		title:     "Test Issue",
		labels:    []string{"bug"},
		assignees: []string{"octocat"},
		milestone: "v1.0.0",
	}

	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))

	if err := runCreateWithDeps(cmd, opts, cfg, client, "owner", "repo"); err != nil {
		t.Fatalf("runCreateWithDeps failed: %v", err)
	}

	if len(client.lastAssignees) != 1 || client.lastAssignees[0] != "octocat" {
		t.Errorf("Expected assignees [octocat], got %v", client.lastAssignees)
	}
	if client.lastMilestone != "v1.0.0" {
		t.Errorf("Expected milestone 'v1.0.0', got %q", client.lastMilestone)
	}
}

func TestCreateFromFile_MergesAssigneesForResolution(t *testing.T) {
	// #895 AC11: assignees named in a --from-file payload must reach the same
	// resolution path as flag-supplied ones. They are concatenated before the
	// create call, so both sets land in one slice that CreateIssueWithOptions
	// resolves — file entries first, flags after.
	dir := t.TempDir()
	path := filepath.Join(dir, "issue.yml")
	body := "title: From File\nbody: filled in\nassignees:\n  - hubot\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}

	client := newMockCreateClient()
	cfg := &config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"owner/repo"},
	}
	opts := &createOptions{
		fromFile:  path,
		assignees: []string{"@me"},
	}

	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))

	if err := runCreateFromFileWithDeps(cmd, opts, cfg, client, "owner", "repo"); err != nil {
		t.Fatalf("runCreateFromFileWithDeps failed: %v", err)
	}

	want := []string{"hubot", "@me"}
	if !reflect.DeepEqual(client.lastAssignees, want) {
		t.Errorf("expected %v to reach the resolver, got %v", want, client.lastAssignees)
	}
}

// ============================================================================
// Error Message Tests
// ============================================================================

func TestCreateCommand_TitleRequiredErrorMessage(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Expected error when no title provided")
	}

	// The error should mention title is required
	errStr := err.Error()
	if !strings.Contains(errStr, "title") && !strings.Contains(errStr, "configuration") {
		t.Errorf("Expected error about title or config, got: %v", err)
	}
}

func TestCreateCommand_FlagShortcuts(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	tests := []struct {
		longFlag  string
		shortFlag string
	}{
		{"title", "t"},
		{"body", "b"},
		{"status", "s"},
		{"priority", "p"},
		{"label", "l"},
	}

	for _, tt := range tests {
		t.Run(tt.longFlag, func(t *testing.T) {
			flag := createCmd.Flags().Lookup(tt.longFlag)
			if flag == nil {
				t.Fatalf("Flag --%s not found", tt.longFlag)
			}
			if flag.Shorthand != tt.shortFlag {
				t.Errorf("Expected shorthand -%s for --%s, got -%s", tt.shortFlag, tt.longFlag, flag.Shorthand)
			}
		})
	}
}

func TestCreateCommand_LabelFlagIsArray(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("label")
	if flag == nil {
		t.Fatal("Expected --label flag to exist")
	}

	// Check that it's a stringArray type (can be specified multiple times)
	if flag.Value.Type() != "stringArray" {
		t.Errorf("Expected --label to be stringArray, got %s", flag.Value.Type())
	}
}

// ============================================================================
// runCreate Integration Tests (with temp config files)
// ============================================================================

// createTempConfig creates a temporary directory with a .gh-pmu.json config file
// and returns the directory path. Caller should defer os.RemoveAll(dir).
func createTempConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}
	return dir
}

func TestRunCreate_NoConfigFile_ReturnsError(t *testing.T) {
	// ARRANGE: Empty temp directory (no config)
	dir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when no config file exists")
	}
	if !strings.Contains(err.Error(), "configuration") {
		t.Errorf("Expected error about configuration, got: %v", err)
	}
}

func TestRunCreate_InvalidConfig_ReturnsError(t *testing.T) {
	// ARRANGE: Config missing required fields
	config := `{"project":{"owner":"","number":0},"repositories":[]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for invalid config")
	}
	if !strings.Contains(err.Error(), "invalid configuration") {
		t.Errorf("Expected 'invalid configuration' error, got: %v", err)
	}
}

func TestRunCreate_NoRepositories_ReturnsError(t *testing.T) {
	// ARRANGE: Config with no repositories
	config := `{"project":{"owner":"test-owner","number":1},"repositories":[]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for missing repositories")
	}
	// Either "invalid configuration" (validation) or "no repository" error
	errStr := err.Error()
	if !strings.Contains(errStr, "repository") && !strings.Contains(errStr, "configuration") {
		t.Errorf("Expected error about repositories, got: %v", err)
	}
}

func TestRunCreate_InvalidRepositoryFormat_ReturnsError(t *testing.T) {
	// ARRANGE: Config with invalid repository format (missing slash)
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["invalid-repo-no-slash"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for invalid repository format")
	}
	if !strings.Contains(err.Error(), "invalid repository format") {
		t.Errorf("Expected 'invalid repository format' error, got: %v", err)
	}
}

func TestRunCreate_NoTitle_ReturnsError(t *testing.T) {
	// ARRANGE: Valid config but no title provided
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create"}) // No --title

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when no title provided")
	}
	if !strings.Contains(err.Error(), "--title is required") {
		t.Errorf("Expected '--title is required' error, got: %v", err)
	}
}

func TestRunCreate_ValidConfigWithTitle_AttemptsAPICall(t *testing.T) {
	// ARRANGE: Valid config with title provided
	// This test verifies that we get past config validation and into API calls
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue", "--body", "Test body"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: We expect an API error (since we're not authenticated in tests)
	// The key thing is we got PAST the config validation phase
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Should be an API-related error, not a config error
	errStr := err.Error()
	if strings.Contains(errStr, "configuration") || strings.Contains(errStr, "--title is required") {
		t.Errorf("Expected API error after passing config validation, got: %v", err)
	}
}

func TestRunCreate_WithAllFlags_ParsesFlagsCorrectly(t *testing.T) {
	// ARRANGE: Valid config with all flags
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"],"fields":{"status":{"field":"Status","values":{"todo":"Todo","in_progress":"In Progress"}},"priority":{"field":"Priority","values":{"p1":"P1","p2":"P2"}}},"defaults":{"labels":["auto-label"]}}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--title", "Test Issue",
		"--body", "Test body",
		"--status", "in_progress",
		"--priority", "p1",
		"--label", "bug",
		"--label", "urgent",
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: We should get past flag parsing to API calls
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a flag parsing error
	errStr := err.Error()
	if strings.Contains(errStr, "unknown flag") || strings.Contains(errStr, "flag needs") {
		t.Errorf("Expected to pass flag parsing, got: %v", err)
	}
}

func TestRunCreate_ConfigWithDefaults_MergesLabels(t *testing.T) {
	// ARRANGE: Config with default labels
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"],"defaults":{"labels":["enhancement","auto-created"],"status":"todo","priority":"p2"}}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--title", "Test Issue"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: Should reach API call phase (past config loading and defaults)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we got past config validation
	errStr := err.Error()
	if strings.Contains(errStr, "configuration") {
		t.Errorf("Expected to pass config validation with defaults, got: %v", err)
	}
}

// ============================================================================
// Issue #325: Additional gh issue create options
// ============================================================================

func TestCreateCommand_HasBodyFileFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("body-file")
	if flag == nil {
		t.Fatal("Expected --body-file flag to exist")
	}
	if flag.Shorthand != "F" {
		t.Errorf("Expected shorthand 'F', got '%s'", flag.Shorthand)
	}
}

func TestCreateCommand_EditorFlagRemoved(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("editor")
	if flag != nil {
		t.Error("--editor flag should have been removed")
	}
}

func TestCreateCommand_HasTemplateFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("template")
	if flag == nil {
		t.Fatal("Expected --template flag to exist")
	}
	if flag.Shorthand != "T" {
		t.Errorf("Expected shorthand 'T', got '%s'", flag.Shorthand)
	}
}

// ============================================================================
// readBodyFile Tests
// ============================================================================

func TestReadBodyFile_ReadsFileContent(t *testing.T) {
	// Create a temp file with content
	tmpfile, err := os.CreateTemp("", "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	content := "This is the issue body.\n\nWith multiple lines."
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}

	// Read it back
	result, err := readBodyFile(tmpfile.Name())
	if err != nil {
		t.Fatalf("readBodyFile failed: %v", err)
	}

	if result != content {
		t.Errorf("Expected %q, got %q", content, result)
	}
}

func TestReadBodyFile_FileNotFound(t *testing.T) {
	_, err := readBodyFile("/nonexistent/path/to/file.md")
	if err == nil {
		t.Error("Expected error for nonexistent file")
	}
}

// ============================================================================
// extractTemplateBody Tests
// ============================================================================

func TestExtractTemplateBody_NoFrontmatter(t *testing.T) {
	content := "This is the template body.\n\nWith multiple lines."
	result := extractTemplateBody(content)
	if result != content {
		t.Errorf("Expected %q, got %q", content, result)
	}
}

func TestExtractTemplateBody_WithYAMLFrontmatter(t *testing.T) {
	content := `---
name: Bug Report
about: Create a report to help us improve
---

## Description
Describe the bug here.

## Steps to Reproduce
1. Step 1
2. Step 2`

	expected := `## Description
Describe the bug here.

## Steps to Reproduce
1. Step 1
2. Step 2`

	result := extractTemplateBody(content)
	if result != expected {
		t.Errorf("Expected:\n%q\n\nGot:\n%q", expected, result)
	}
}

func TestExtractTemplateBody_EmptyContent(t *testing.T) {
	result := extractTemplateBody("")
	if result != "" {
		t.Errorf("Expected empty string, got %q", result)
	}
}

func TestExtractTemplateBody_OnlyFrontmatter(t *testing.T) {
	content := `---
name: Bug Report
about: Create a report
---`

	result := extractTemplateBody(content)
	if result != "" {
		t.Errorf("Expected empty string, got %q", result)
	}
}

// ============================================================================
// Mutual Exclusivity Tests
// ============================================================================

func TestRunCreate_BodyAndBodyFileMutuallyExclusive(t *testing.T) {
	// ARRANGE: Valid config
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create a temp body file
	tmpfile, err := os.CreateTemp(dir, "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	if _, err := tmpfile.WriteString("Body from file"); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--title", "Test Issue",
		"--body", "Body from flag",
		"--body-file", tmpfile.Name(),
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err = cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when using --body and --body-file together")
	}
	if !strings.Contains(err.Error(), "cannot use --body and --body-file together") {
		t.Errorf("Expected mutual exclusivity error, got: %v", err)
	}
}

func TestRunCreate_TemplateWithBodyFlagError(t *testing.T) {
	// ARRANGE: Valid config
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--title", "Test Issue",
		"--body", "Body from flag",
		"--template", "bug",
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when using --template with --body")
	}
	if !strings.Contains(err.Error(), "cannot use --template with --body") {
		t.Errorf("Expected mutual exclusivity error, got: %v", err)
	}
}

func TestRunCreate_BodyFileReadsContent(t *testing.T) {
	// ARRANGE: Valid config with body file
	config := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, config)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create a temp body file
	tmpfile, err := os.CreateTemp(dir, "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	if _, err := tmpfile.WriteString("Body content from file"); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--title", "Test Issue",
		"--body-file", tmpfile.Name(),
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err = cmd.Execute()

	// ASSERT: Should reach API call phase (past body file reading)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a body file reading error
	errStr := err.Error()
	if strings.Contains(errStr, "failed to read body file") {
		t.Errorf("Expected to successfully read body file, got: %v", err)
	}
}

// ============================================================================
// REQ-370: Create Validation Tests
// ============================================================================

func TestValidateCreateOptions_ReadyWithoutRelease(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "Ready", "Issue body content", "")
	if err == nil {
		t.Fatal("Expected error for Ready status without release")
	}

	if !strings.Contains(err.Error(), "--branch") {
		t.Errorf("Expected error to mention --branch flag, got: %v", err)
	}
}

func TestValidateCreateOptions_InProgressWithoutRelease(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "In Progress", "Issue body content", "")
	if err == nil {
		t.Fatal("Expected error for In Progress status without release")
	}
}

func TestValidateCreateOptions_ReadyWithRelease(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "Ready", "Issue body content", "v1.0.0")
	if err != nil {
		t.Errorf("Expected no error for Ready with release, got: %v", err)
	}
}

func TestValidateCreateOptions_InReviewWithoutBody(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "In Review", "", "")
	if err == nil {
		t.Fatal("Expected error for In Review without body")
	}

	if !strings.Contains(err.Error(), "without body") {
		t.Errorf("Expected error about body content, got: %v", err)
	}
}

func TestValidateCreateOptions_DoneWithoutBody(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "Done", "", "")
	if err == nil {
		t.Fatal("Expected error for Done without body")
	}
}

func TestValidateCreateOptions_DoneWithBodyWithoutBranch(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "Done", "Issue completed", "")
	if err == nil {
		t.Fatal("Expected error for Done without branch")
	}

	if !strings.Contains(err.Error(), "--branch") {
		t.Errorf("Expected error about branch, got: %v", err)
	}
}

func TestValidateCreateOptions_DoneWithBodyWithBranch(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "Done", "Issue completed", "v1.0.0")
	if err != nil {
		t.Errorf("Expected no error for Done with body and branch, got: %v", err)
	}
}

func TestValidateCreateOptions_DoneWithUncheckedBoxes(t *testing.T) {
	body := `Task list:
- [x] First task
- [ ] Unchecked task`

	err := validateCreateOptions(&config.Config{}, "Done", body, "")
	if err == nil {
		t.Fatal("Expected error for Done with unchecked boxes")
	}

	if !strings.Contains(err.Error(), "unchecked") {
		t.Errorf("Expected error about unchecked boxes, got: %v", err)
	}
}

func TestValidateCreateOptions_DoneWithAllChecked(t *testing.T) {
	body := `Task list:
- [x] First task
- [x] Second task`

	err := validateCreateOptions(&config.Config{}, "Done", body, "v1.0.0")
	if err != nil {
		t.Errorf("Expected no error for Done with all checked and branch, got: %v", err)
	}
}

func TestValidateCreateOptions_InReviewWithoutBranch(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "In Review", "Issue body", "")
	if err == nil {
		t.Fatal("Expected error for In Review without branch")
	}

	if !strings.Contains(err.Error(), "--branch") {
		t.Errorf("Expected error about branch, got: %v", err)
	}
}

func TestValidateCreateOptions_InReviewWithBranch(t *testing.T) {
	err := validateCreateOptions(&config.Config{}, "In Review", "Issue body", "v1.0.0")
	if err != nil {
		t.Errorf("Expected no error for In Review with body and branch, got: %v", err)
	}
}

func TestValidateCreateOptions_BacklogNoRequirements(t *testing.T) {
	// Backlog has no validation requirements
	err := validateCreateOptions(&config.Config{}, "Backlog", "", "")
	if err != nil {
		t.Errorf("Expected no error for Backlog, got: %v", err)
	}
}

func TestValidateCreateOptions_CaseInsensitive(t *testing.T) {
	// Test various case combinations
	err := validateCreateOptions(&config.Config{}, "READY", "body", "")
	if err == nil {
		t.Error("Expected error for READY without release")
	}

	err = validateCreateOptions(&config.Config{}, "ready", "body", "v1.0")
	if err != nil {
		t.Errorf("Expected no error for ready with release, got: %v", err)
	}

	err = validateCreateOptions(&config.Config{}, "in_progress", "body", "")
	if err == nil {
		t.Error("Expected error for in_progress without release")
	}
}

// ============================================================================
// stripBranchPrefix Tests
// ============================================================================

func TestStripBranchPrefix_BranchPrefix(t *testing.T) {
	result := stripBranchPrefix("Branch: v1.0.0")
	if result != "v1.0.0" {
		t.Errorf("Expected 'v1.0.0', got '%s'", result)
	}
}

func TestStripBranchPrefix_ReleasePrefix(t *testing.T) {
	result := stripBranchPrefix("Release: v1.0.0")
	if result != "v1.0.0" {
		t.Errorf("Expected 'v1.0.0', got '%s'", result)
	}
}

func TestStripBranchPrefix_DoublePrefix_OnlyStripsFirst(t *testing.T) {
	// Regression: "Branch: Release: something" must strip only "Branch: "
	result := stripBranchPrefix("Branch: Release: something")
	if result != "Release: something" {
		t.Errorf("Expected 'Release: something', got '%s'", result)
	}
}

func TestStripBranchPrefix_NoPrefix(t *testing.T) {
	result := stripBranchPrefix("Some other title")
	if result != "Some other title" {
		t.Errorf("Expected 'Some other title', got '%s'", result)
	}
}

// ============================================================================
// decodeBase64Content Tests
// ============================================================================

func TestDecodeBase64Content_ValidBase64(t *testing.T) {
	// "Hello, World!" encoded in base64
	encoded := "SGVsbG8sIFdvcmxkIQ=="
	result, err := decodeBase64Content(encoded)
	if err != nil {
		t.Fatalf("decodeBase64Content failed: %v", err)
	}
	if result != "Hello, World!" {
		t.Errorf("Expected 'Hello, World!', got %q", result)
	}
}

func TestDecodeBase64Content_WithNewlines(t *testing.T) {
	// GitHub API includes newlines in base64 content
	encoded := "SGVs\nbG8s\nIFdv\ncmxk\nIQ=="
	result, err := decodeBase64Content(encoded)
	if err != nil {
		t.Fatalf("decodeBase64Content failed: %v", err)
	}
	if result != "Hello, World!" {
		t.Errorf("Expected 'Hello, World!', got %q", result)
	}
}

func TestDecodeBase64Content_EmptyString(t *testing.T) {
	result, err := decodeBase64Content("")
	if err != nil {
		t.Fatalf("decodeBase64Content failed: %v", err)
	}
	if result != "" {
		t.Errorf("Expected empty string, got %q", result)
	}
}

func TestDecodeBase64Content_InvalidBase64(t *testing.T) {
	// Invalid base64 characters
	encoded := "This is not valid base64!!!"
	_, err := decodeBase64Content(encoded)
	if err == nil {
		t.Error("Expected error for invalid base64")
	}
}

func TestDecodeBase64Content_MultilineContent(t *testing.T) {
	// Multi-line markdown content
	content := "## Title\n\nParagraph text.\n\n- Item 1\n- Item 2"
	encoded := "IyMgVGl0bGUKClBhcmFncmFwaCB0ZXh0LgoKLSBJdGVtIDEKLSBJdGVtIDI="
	result, err := decodeBase64Content(encoded)
	if err != nil {
		t.Fatalf("decodeBase64Content failed: %v", err)
	}
	if result != content {
		t.Errorf("Expected:\n%q\n\nGot:\n%q", content, result)
	}
}

// ============================================================================
// runCreateFromFile Tests
// ============================================================================

func TestRunCreateFromFile_YAMLParsing(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create YAML issue file
	yamlContent := `
title: "Test Issue from YAML"
body: "This is the body from YAML file"
labels:
  - bug
  - urgent
status: "backlog"
priority: "p1"
`
	yamlFile := filepath.Join(dir, "issue.yaml")
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write YAML file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", yamlFile})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: Should reach API call phase (past file parsing)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a YAML parsing error
	errStr := err.Error()
	if strings.Contains(errStr, "failed to parse YAML") {
		t.Errorf("Expected to successfully parse YAML, got: %v", err)
	}
}

func TestRunCreateFromFile_JSONParsing(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create JSON issue file
	jsonContent := `{
  "title": "Test Issue from JSON",
  "body": "This is the body from JSON file",
  "labels": ["bug", "urgent"],
  "status": "backlog",
  "priority": "p1"
}`
	jsonFile := filepath.Join(dir, "issue.json")
	if err := os.WriteFile(jsonFile, []byte(jsonContent), 0644); err != nil {
		t.Fatalf("Failed to write JSON file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", jsonFile})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: Should reach API call phase (past file parsing)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a JSON parsing error
	errStr := err.Error()
	if strings.Contains(errStr, "failed to parse JSON") {
		t.Errorf("Expected to successfully parse JSON, got: %v", err)
	}
}

func TestRunCreateFromFile_MissingTitleError(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create YAML issue file WITHOUT title
	yamlContent := `
body: "This is the body but no title"
labels:
  - bug
`
	yamlFile := filepath.Join(dir, "issue-no-title.yaml")
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write YAML file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", yamlFile})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for missing title in file")
	}
	if !strings.Contains(err.Error(), "title is required in file") {
		t.Errorf("Expected 'title is required in file' error, got: %v", err)
	}
}

func TestRunCreateFromFile_CLIFlagOverrides(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create YAML issue file with values
	yamlContent := `
title: "Title from file"
body: "Body from file"
status: "backlog"
priority: "p2"
`
	yamlFile := filepath.Join(dir, "issue.yaml")
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write YAML file: %v", err)
	}

	// Use CLI flags to override
	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--from-file", yamlFile,
		"--body", "Body from CLI override",
		"--status", "in_progress",
		"--priority", "p1",
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: Should reach API call phase (past file parsing and merging)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a parsing or merge error
	errStr := err.Error()
	if strings.Contains(errStr, "failed to parse") || strings.Contains(errStr, "title is required") {
		t.Errorf("Expected to pass parsing and merge phase, got: %v", err)
	}
}

func TestRunCreateFromFile_FileNotFound(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", "nonexistent.yaml"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for nonexistent file")
	}
	if !strings.Contains(err.Error(), "failed to read file") {
		t.Errorf("Expected 'failed to read file' error, got: %v", err)
	}
}

func TestRunCreateFromFile_InvalidYAML(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create invalid YAML file
	invalidYAML := `
title: "Test Issue"
body: this is invalid yaml because
  of: bad indentation
    that: doesn't work
`
	yamlFile := filepath.Join(dir, "invalid.yaml")
	if err := os.WriteFile(yamlFile, []byte(invalidYAML), 0644); err != nil {
		t.Fatalf("Failed to write YAML file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", yamlFile})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for invalid YAML")
	}
	if !strings.Contains(err.Error(), "failed to parse YAML") {
		t.Errorf("Expected 'failed to parse YAML' error, got: %v", err)
	}
}

func TestRunCreateFromFile_InvalidJSON(t *testing.T) {
	// ARRANGE: Create config
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"]}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create invalid JSON file
	invalidJSON := `{
  "title": "Test Issue",
  "body": "Missing closing brace"
`
	jsonFile := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(jsonFile, []byte(invalidJSON), 0644); err != nil {
		t.Fatalf("Failed to write JSON file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"create", "--from-file", jsonFile})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for invalid JSON")
	}
	if !strings.Contains(err.Error(), "failed to parse JSON") {
		t.Errorf("Expected 'failed to parse JSON' error, got: %v", err)
	}
}

func TestRunCreateFromFile_LabelsFromFileAndCLI(t *testing.T) {
	// ARRANGE: Create config with default labels
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["owner/repo"],"defaults":{"labels":["default-label"]}}`
	dir := createTempConfig(t, configContent)
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	// Create YAML with labels
	yamlContent := `
title: "Test Issue"
labels:
  - "file-label"
`
	yamlFile := filepath.Join(dir, "issue.yaml")
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write YAML file: %v", err)
	}

	cmd := NewRootCommand()
	cmd.SetArgs([]string{
		"create",
		"--from-file", yamlFile,
		"--label", "cli-label",
	})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	// ACT
	err := cmd.Execute()

	// ASSERT: Should reach API call phase (labels should be merged)
	if err == nil {
		t.Skip("Skipping: API call succeeded (authenticated environment)")
	}

	// Verify we didn't get a parsing error - labels should be merged correctly
	errStr := err.Error()
	if strings.Contains(errStr, "failed to parse") || strings.Contains(errStr, "title is required") {
		t.Errorf("Expected to pass label merging phase, got: %v", err)
	}
}

// ============================================================================
// runCreateWithDeps Tests
// ============================================================================

func TestRunCreateWithDeps_Success(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()

	opts := &createOptions{title: "Test Issue", body: "Test body"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Output goes to os.Stdout via fmt.Printf - verified by running successfully
}

func TestRunCreateWithDeps_NoTitle(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{body: "Test body"} // No title
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for missing title")
	}
	if !strings.Contains(err.Error(), "--title is required") {
		t.Errorf("expected '--title is required' error, got: %v", err)
	}
}

func TestRunCreateWithDeps_CreateIssueError(t *testing.T) {
	mock := newMockCreateClient()
	mock.createIssueErr = errors.New("API error")
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to create issue") {
		t.Errorf("expected 'failed to create issue' error, got: %v", err)
	}
}

func TestRunCreateWithDeps_GetProjectError(t *testing.T) {
	mock := newMockCreateClient()
	mock.getProjectErr = errors.New("project not found")
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("expected 'failed to get project' error, got: %v", err)
	}
}

// #929: every lookup create needs runs before the issue is created, on both the
// flag path and the --from-file path, so a failed lookup writes nothing.
func TestRunCreate_LookupFailureCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	issueFile := filepath.Join(dir, "issue.yml")
	if err := os.WriteFile(issueFile, []byte("title: From File\nbody: body\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := map[string]func() *createOptions{
		"flag path":      func() *createOptions { return &createOptions{title: "Test Issue", release: "current"} },
		"from-file path": func() *createOptions { return &createOptions{fromFile: issueFile, release: "current"} },
	}
	failures := map[string]struct {
		inject  func(m *mockCreateClient)
		wantErr string
	}{
		"get project":        {func(m *mockCreateClient) { m.getProjectErr = errors.New("boom") }, "failed to get project"},
		"get project fields": {func(m *mockCreateClient) { m.getProjectFieldsErr = errors.New("boom") }, "failed to get project fields"},
		"branch lookup":      {func(m *mockCreateClient) { m.getOpenIssuesByLabelErr = errors.New("boom") }, "failed to get branch issues"},
		"no active branch":   {func(m *mockCreateClient) { m.issuesByLabel = nil }, "no active branch found"},
	}

	for pathName, newOpts := range paths {
		for failName, f := range failures {
			t.Run(pathName+"/"+failName, func(t *testing.T) {
				mock := newMockCreateClient()
				f.inject(mock)
				cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}

				err := runCreateWithDeps(newCreateCommand(), newOpts(), cfg, mock, "owner", "repo")
				if err == nil || !strings.Contains(err.Error(), f.wantErr) {
					t.Fatalf("expected error containing %q, got: %v", f.wantErr, err)
				}
				if mock.createCalls != 0 {
					t.Errorf("expected no issue to be created when the %s lookup fails; CreateIssueWithOptions called %d time(s)", failName, mock.createCalls)
				}
			})
		}
	}
}

// #929: once the issue exists, a later failure is a partial success — the error
// names the new issue, its URL and the failed step, and maps to exit 6 — so a
// caller does not retry and file a duplicate. Covers both creation paths.
func TestRunCreate_PostCreateFailureIsPartialSuccess(t *testing.T) {
	dir := t.TempDir()
	issueFile := filepath.Join(dir, "issue.yml")
	if err := os.WriteFile(issueFile, []byte("title: From File\nbody: body\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := map[string]func() *createOptions{
		"flag path":      func() *createOptions { return &createOptions{title: "Test Issue", status: "todo", priority: "p1"} },
		"from-file path": func() *createOptions { return &createOptions{fromFile: issueFile, status: "todo", priority: "p1"} },
	}
	failures := map[string]struct {
		inject    func(m *mockCreateClient)
		wantSteps []string
	}{
		"add to project": {func(m *mockCreateClient) { m.addIssueToProjectErr = errors.New("add failed") }, []string{"add to project"}},
		"field updates":  {func(m *mockCreateClient) { m.setProjectItemFieldErr = errors.New("field failed") }, []string{"set status", "set priority"}},
	}

	for pathName, newOpts := range paths {
		for failName, f := range failures {
			t.Run(pathName+"/"+failName, func(t *testing.T) {
				mock := newMockCreateClient()
				f.inject(mock)
				cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}

				err := runCreateWithDeps(newCreateCommand(), newOpts(), cfg, mock, "owner", "repo")
				if err == nil {
					t.Fatal("expected a partial-success error")
				}
				var partial *api.PartialSuccessError
				if !errors.As(err, &partial) {
					t.Fatalf("expected *api.PartialSuccessError (exit %d), got %T: %v", api.ExitCodePartialSuccess, err, err)
				}
				msg := err.Error()
				for _, want := range append([]string{"issue #42", "https://github.com/owner/repo/issues/42"}, f.wantSteps...) {
					if !strings.Contains(msg, want) {
						t.Errorf("expected %q in error, got: %s", want, msg)
					}
				}
			})
		}
	}
}

// #929: --dry-run resolves everything create would use and prints it, on both
// creation paths, without creating the issue or writing any field.
func TestRunCreate_DryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	issueFile := filepath.Join(dir, "issue.yml")
	if err := os.WriteFile(issueFile, []byte("title: From File\nbody: body\nlabels: [bug]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bodyFile := filepath.Join(dir, "body.md")
	if err := os.WriteFile(bodyFile, []byte("Body from file"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		opts *createOptions
		want []string
	}{
		"flag path": {
			opts: &createOptions{title: "Dry Issue", bodyFile: bodyFile, status: "todo", priority: "p1", release: "current", labels: []string{"enhancement"}, dryRun: true},
			want: []string{"Dry run", "owner/repo", "Test Project", "Dry Issue", "--body-file " + bodyFile, "Todo", "P1", "v2.0.0", "enhancement"},
		},
		"from-file path": {
			opts: &createOptions{fromFile: issueFile, dryRun: true},
			want: []string{"Dry run", "owner/repo", "Test Project", "From File", "--from-file " + issueFile, "bug"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			mock := newMockCreateClient()
			mock.issuesByLabel = []api.Issue{{Number: 9, Title: "Branch: release/v2.0.0", Labels: []api.Label{{Name: "branch"}, {Name: "active"}}}}
			cfg := &config.Config{
				Project: config.Project{Owner: "test-org", Number: 1},
				Fields: map[string]config.Field{
					"status":   {Field: "Status", Values: map[string]string{"todo": "Todo"}},
					"priority": {Field: "Priority", Values: map[string]string{"p1": "P1"}},
				},
			}
			cmd := newCreateCommand()
			buf := new(bytes.Buffer)
			cmd.SetOut(buf)

			if err := runCreateWithDeps(cmd, tt.opts, cfg, mock, "owner", "repo"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if mock.createCalls != 0 || len(mock.setFieldCalls) != 0 {
				t.Errorf("dry run wrote: %d create call(s), %d field write(s)", mock.createCalls, len(mock.setFieldCalls))
			}
			for _, w := range tt.want {
				if !strings.Contains(buf.String(), w) {
					t.Errorf("expected %q in dry-run output, got:\n%s", w, buf.String())
				}
			}
		})
	}
}

func TestCreateCommand_HasDryRunFlag(t *testing.T) {
	if newCreateCommand().Flags().Lookup("dry-run") == nil {
		t.Fatal("Expected create to define --dry-run")
	}
}

// #929: total failure — nothing was created — stays a plain error (exit 1).
func TestRunCreateWithDeps_CreateFailureIsNotPartialSuccess(t *testing.T) {
	mock := newMockCreateClient()
	mock.createIssueErr = errors.New("API error")
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}

	err := runCreateWithDeps(newCreateCommand(), &createOptions{title: "Test Issue"}, cfg, mock, "owner", "repo")
	if err == nil || api.IsPartialSuccess(err) {
		t.Fatalf("expected a plain error when creation itself fails, got: %v", err)
	}
}

func TestRunCreateWithDeps_AddIssueToProjectError(t *testing.T) {
	mock := newMockCreateClient()
	mock.addIssueToProjectErr = errors.New("add failed")
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "failed to add issue to project") {
		t.Errorf("expected 'failed to add issue to project' error, got: %v", err)
	}
}

func TestRunCreateWithDeps_WithStatus(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"todo": "Todo"},
			},
		},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", status: "todo"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunCreateWithDeps_WithPriority(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"priority": {
				Field:  "Priority",
				Values: map[string]string{"p1": "P1"},
			},
		},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", priority: "p1"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// #863 AC1: create resolves the status/priority field NAMES from cfg.Fields
// rather than hardcoding "Status"/"Priority".
func TestRunCreateWithDeps_UsesConfiguredFieldNames(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status":   {Field: "Workflow", Values: map[string]string{"todo": "Todo"}},
			"priority": {Field: "Urgency", Values: map[string]string{"p1": "P1"}},
		},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", status: "todo", priority: "p1"}
	if err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var sawWorkflow, sawUrgency bool
	for _, c := range mock.setFieldCalls {
		if c.fieldName == "Status" || c.fieldName == "Priority" {
			t.Errorf("expected configured field names, got hardcoded %q", c.fieldName)
		}
		if c.fieldName == "Workflow" {
			sawWorkflow = true
		}
		if c.fieldName == "Urgency" {
			sawUrgency = true
		}
	}
	if !sawWorkflow {
		t.Errorf("expected status written to 'Workflow' field; calls=%+v", mock.setFieldCalls)
	}
	if !sawUrgency {
		t.Errorf("expected priority written to 'Urgency' field; calls=%+v", mock.setFieldCalls)
	}
}

// #863 AC1: absent field mapping falls back to the capitalized default names.
func TestRunCreateWithDeps_FieldNameFallbacks(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields:  map[string]config.Field{}, // no status/priority mapping
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", status: "todo", priority: "p1"}
	if err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var sawStatus, sawPriority bool
	for _, c := range mock.setFieldCalls {
		if c.fieldName == "Status" {
			sawStatus = true
		}
		if c.fieldName == "Priority" {
			sawPriority = true
		}
	}
	if !sawStatus || !sawPriority {
		t.Errorf("expected fallback 'Status'/'Priority' field names; calls=%+v", mock.setFieldCalls)
	}
}

func TestRunCreateWithDeps_WithRelease(t *testing.T) {
	mock := newMockCreateClient()
	mock.issuesByLabel = []api.Issue{
		{Number: 100, Title: "Release: v1.0.0"},
	}
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", release: "current"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunCreateWithDeps_NoActiveRelease(t *testing.T) {
	mock := newMockCreateClient()
	mock.issuesByLabel = []api.Issue{} // No releases
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue", release: "current"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for no active branch")
	}
	if !strings.Contains(err.Error(), "no active branch found") {
		t.Errorf("expected 'no active branch found' error, got: %v", err)
	}
}

// #1088: with several active branches, --branch current must not pick one.
func TestRunCreate_BranchCurrentSeveralTrackers_RefusesAndCreatesNothing(t *testing.T) {
	mock := newMockCreateClient()
	mock.issuesByLabel = []api.Issue{
		{Number: 100, Title: "Branch: release/v1.0.0 (Phoenix)"},
		{Number: 101, Title: "Release: patch/v0.9.1"},
	}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}

	opts := &createOptions{title: "Test Issue", release: "current"}
	err := runCreateWithDeps(newCreateCommand(), opts, cfg, mock, "owner", "repo")

	want := "multiple active branches. Specify one: release/v1.0.0, patch/v0.9.1"
	if err == nil || err.Error() != want {
		t.Fatalf("expected error %q, got: %v", want, err)
	}
	if mock.createCalls != 0 {
		t.Errorf("expected no issue to be created, CreateIssueWithOptions called %d time(s)", mock.createCalls)
	}
}

// #1088: create and branch add must stamp the same Branch value for one tracker.
func TestRunCreate_BranchCurrentCodenameTracker_WritesWhatBranchAddWrites(t *testing.T) {
	// The second title has a stray space before the codename.
	for _, title := range []string{"Branch: release/v1.0.0 (Phoenix)", "Branch: release/v1.0.0  (Phoenix)"} {
		t.Run(title, func(t *testing.T) {
			tracker := api.Issue{ID: "TRACKER", Number: 100, Title: title}

			addMock := setupMockForBranch()
			addMock.openIssues = []api.Issue{tracker}
			addMock.issueByNumber = &api.Issue{ID: "ISSUE_42", Number: 42}
			addMock.projectItemID = "ITEM_42"
			addCfg := testBranchConfig()
			addCfg.Fields["branch"] = config.Field{Field: "Branch"}
			addCmd, _ := newTestBranchCmd()
			if err := runBranchAddWithDeps(addCmd, &branchAddOptions{issueNumber: 42}, addCfg, addMock); err != nil {
				t.Fatalf("branch add: %v", err)
			}
			if len(addMock.setFieldCalls) != 1 {
				t.Fatalf("expected branch add to write one field, got %+v", addMock.setFieldCalls)
			}

			createMock := newMockCreateClient()
			createMock.issuesByLabel = []api.Issue{tracker}
			cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
			opts := &createOptions{title: "Test Issue", release: "current"}
			if err := runCreateWithDeps(newCreateCommand(), opts, cfg, createMock, "owner", "repo"); err != nil {
				t.Fatalf("create: %v", err)
			}

			want := []createSetFieldCall{{fieldName: "Branch", value: addMock.setFieldCalls[0].value}}
			if !reflect.DeepEqual(createMock.setFieldCalls, want) {
				t.Errorf("create wrote %+v, want %+v", createMock.setFieldCalls, want)
			}
		})
	}
}

// #756: only one tracker prefix is stripped from the value create writes.
func TestRunCreate_BranchCurrentStripsOneTrackerPrefix(t *testing.T) {
	tests := []struct{ title, want string }{
		{"Branch: v1.0.0", "v1.0.0"},
		{"Release: v1.0.0 (Phoenix)", "v1.0.0"},
		{"Branch: release/v1.0.0  (Phoenix)", "release/v1.0.0"}, // stray space: must match what list filters on
		{"Branch: Release: something (Phoenix)", "Release: something"},
	}

	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			mock := newMockCreateClient()
			mock.issuesByLabel = []api.Issue{{Number: 100, Title: tt.title}}
			cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
			opts := &createOptions{title: "Test Issue", release: "current"}
			if err := runCreateWithDeps(newCreateCommand(), opts, cfg, mock, "owner", "repo"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			want := []createSetFieldCall{{fieldName: "Branch", value: tt.want}}
			if !reflect.DeepEqual(mock.setFieldCalls, want) {
				t.Errorf("create wrote %+v, want %+v", mock.setFieldCalls, want)
			}
		})
	}
}

func TestRunCreateWithDeps_BodyAndBodyFileMutuallyExclusiveInDeps(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	// Create a temp file for body-file
	tmpfile, err := os.CreateTemp("", "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	if _, err := tmpfile.WriteString("Body from file"); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := newCreateCommand()
	opts := &createOptions{
		title:    "Test Issue",
		body:     "Body from flag",
		bodyFile: tmpfile.Name(),
	}
	err = runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for mutually exclusive flags")
	}
	if !strings.Contains(err.Error(), "cannot use --body and --body-file together") {
		t.Errorf("expected mutual exclusivity error, got: %v", err)
	}
}

func TestRunCreateWithDeps_DefaultsApplied(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Defaults: config.Defaults{
			Status:   "backlog",
			Priority: "p2",
			Labels:   []string{"auto-label"},
		},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
			"priority": {
				Field:  "Priority",
				Values: map[string]string{"p2": "P2"},
			},
		},
	}

	cmd := newCreateCommand()
	opts := &createOptions{title: "Test Issue"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// ============================================================================
// runCreateFromFileWithDeps Tests
// ============================================================================

func TestRunCreateFromFileWithDeps_Success(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	// Create YAML file
	tmpfile, err := os.CreateTemp("", "issue-*.yaml")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	yamlContent := `title: "Test Issue from YAML"
body: "Test body"
`
	if _, err := tmpfile.WriteString(yamlContent); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := newCreateCommand()

	opts := &createOptions{fromFile: tmpfile.Name()}
	err = runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Output goes to os.Stdout via fmt.Printf - verified by running successfully
}

func TestRunCreateFromFileWithDeps_JSONFile(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	// Create JSON file
	tmpfile, err := os.CreateTemp("", "issue-*.json")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	jsonContent := `{"title": "Test Issue from JSON", "body": "Test body"}`
	if _, err := tmpfile.WriteString(jsonContent); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := newCreateCommand()
	opts := &createOptions{fromFile: tmpfile.Name()}
	err = runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunCreateFromFileWithDeps_FileNotFound(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{fromFile: "/nonexistent/file.yaml"}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
	if !strings.Contains(err.Error(), "failed to read file") {
		t.Errorf("expected 'failed to read file' error, got: %v", err)
	}
}

func TestRunCreateFromFileWithDeps_MissingTitle(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	// Create YAML file without title
	tmpfile, err := os.CreateTemp("", "issue-*.yaml")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	yamlContent := `body: "Test body without title"`
	if _, err := tmpfile.WriteString(yamlContent); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := newCreateCommand()
	opts := &createOptions{fromFile: tmpfile.Name()}
	err = runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for missing title")
	}
	if !strings.Contains(err.Error(), "title is required in file") {
		t.Errorf("expected 'title is required in file' error, got: %v", err)
	}
}

// ============================================================================
// #864: --from-file honors flags, validates, and parses once
// ============================================================================

// writeTempIssueFile writes content to a temp file with the given extension and
// returns its path (cleaned up by t.Cleanup).
func writeTempIssueFile(t *testing.T, ext, content string) string {
	t.Helper()
	f, err := os.CreateTemp("", "issue-*"+ext)
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("WriteString: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	return f.Name()
}

// AC3: unsupported body-source flags are rejected (not silently ignored).
func TestValidateCreateFromFileFlags_RejectsUnsupportedFlags(t *testing.T) {
	file := writeTempIssueFile(t, ".yaml", "title: From File\n")
	cases := []struct {
		name string
		opts *createOptions
		want string
	}{
		{"template", &createOptions{fromFile: file, template: "bug"}, "--template"},
		{"body-file", &createOptions{fromFile: file, bodyFile: "b.md"}, "--body-file"},
		{"body-stdin", &createOptions{fromFile: file, bodyStdin: true}, "--body-stdin"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCreateFromFileFlags(tc.opts)
			if err == nil {
				t.Fatalf("expected rejection error for %s, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "--from-file") {
				t.Errorf("expected error naming %s and --from-file, got: %v", tc.want, err)
			}
		})
	}
}

// AC3: --title is honored — it can supply a title missing from the file.
func TestValidateCreateFromFileFlags_TitleFlagSuppliesMissingTitle(t *testing.T) {
	file := writeTempIssueFile(t, ".yaml", "body: no title here\n")
	opts := &createOptions{fromFile: file, title: "CLI Title"}
	if err := validateCreateFromFileFlags(opts); err != nil {
		t.Fatalf("expected --title to satisfy title requirement, got: %v", err)
	}
	if opts.parsedFile == nil {
		t.Fatal("expected parsedFile to be stashed for single-parse reuse")
	}
}

// AC3/AC5: --title overrides the file title.
func TestRunCreateFromFileWithDeps_TitleFlagOverridesFile(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{Project: config.Project{Owner: "o", Number: 1}}
	file := writeTempIssueFile(t, ".yaml", "title: File Title\nbody: b\n")

	opts := &createOptions{fromFile: file, title: "Overridden Title"}
	if err := runCreateFromFileWithDeps(newCreateCommand(), opts, cfg, mock, "o", "r"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.createdIssue.Title != "Overridden Title" {
		t.Errorf("expected CLI --title to win, got %q", mock.createdIssue.Title)
	}
}

// AC2: --branch is honored in from-file mode (was silently ignored).
func TestRunCreateFromFileWithDeps_HonorsBranchFlag(t *testing.T) {
	mock := newMockCreateClient()
	mock.issuesByLabel = []api.Issue{{Number: 100, Title: "Branch: v1.0.0"}}
	cfg := &config.Config{Project: config.Project{Owner: "o", Number: 1}}
	file := writeTempIssueFile(t, ".yaml", "title: T\nbody: b\n")

	opts := &createOptions{fromFile: file, release: "current"}
	if err := runCreateFromFileWithDeps(newCreateCommand(), opts, cfg, mock, "o", "r"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var branchSet bool
	for _, c := range mock.setFieldCalls {
		if c.fieldName == "Branch" && c.value == "v1.0.0" {
			branchSet = true
		}
	}
	if !branchSet {
		t.Errorf("expected Branch field set to 'v1.0.0'; calls=%+v", mock.setFieldCalls)
	}
}

// AC1: IDPF validation runs on merged values — creating as 'done' with unchecked
// boxes is rejected in from-file mode, just like the normal path.
func TestRunCreateFromFileWithDeps_RunsIDPFValidation(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project:   config.Project{Owner: "o", Number: 1},
		Framework: "IDPF",
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{"done": "Done"}},
		},
	}
	file := writeTempIssueFile(t, ".yaml", "title: T\nstatus: done\nbody: \"- [ ] unchecked\"\n")

	opts := &createOptions{fromFile: file}
	err := runCreateFromFileWithDeps(newCreateCommand(), opts, cfg, mock, "o", "r")
	if err == nil {
		t.Fatal("expected IDPF validation to reject done+unchecked, got nil")
	}
	if !strings.Contains(err.Error(), "unchecked") {
		t.Errorf("expected unchecked-checkbox validation error, got: %v", err)
	}
}

// AC4: file is parsed once — a stashed parsedFile is reused, so execution does not
// re-read the (here nonexistent) path.
func TestRunCreateFromFileWithDeps_ReusesPreParsedFile(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{Project: config.Project{Owner: "o", Number: 1}}

	opts := &createOptions{
		fromFile:   "/nonexistent/should-not-be-read.yaml",
		parsedFile: &issueFromFile{Title: "Pre-parsed", Body: "b"},
	}
	if err := runCreateFromFileWithDeps(newCreateCommand(), opts, cfg, mock, "o", "r"); err != nil {
		t.Fatalf("expected reuse of parsedFile (no re-read), got: %v", err)
	}
	if mock.createdIssue.Title != "Pre-parsed" {
		t.Errorf("expected pre-parsed title, got %q", mock.createdIssue.Title)
	}
}

// AC5: CLI --status/--body/--priority take precedence over file values.
func TestRunCreateFromFileWithDeps_FlagsOverrideFileValues(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "o", Number: 1},
		Fields: map[string]config.Field{
			"status":   {Field: "Status", Values: map[string]string{"in_progress": "In progress"}},
			"priority": {Field: "Priority", Values: map[string]string{"p1": "P1"}},
		},
	}
	file := writeTempIssueFile(t, ".yaml", "title: T\nbody: file body\nstatus: backlog\npriority: p3\n")

	opts := &createOptions{fromFile: file, body: "cli body", status: "in_progress", priority: "p1"}
	if err := runCreateFromFileWithDeps(newCreateCommand(), opts, cfg, mock, "o", "r"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if mock.lastBody != "cli body" {
		t.Errorf("expected CLI body to win, got %q", mock.lastBody)
	}
	var sawInProgress, sawP1 bool
	for _, c := range mock.setFieldCalls {
		if c.fieldName == "Status" && c.value == "In progress" {
			sawInProgress = true
		}
		if c.fieldName == "Priority" && c.value == "P1" {
			sawP1 = true
		}
	}
	if !sawInProgress {
		t.Errorf("expected CLI --status to win (In progress); calls=%+v", mock.setFieldCalls)
	}
	if !sawP1 {
		t.Errorf("expected CLI --priority to win (P1); calls=%+v", mock.setFieldCalls)
	}
}

// ============================================================================
// Issue #491: --body-stdin Tests
// ============================================================================

func TestCreateCommand_HasBodyStdinFlag(t *testing.T) {
	cmd := NewRootCommand()
	createCmd, _, err := cmd.Find([]string{"create"})
	if err != nil {
		t.Fatalf("create command not found: %v", err)
	}

	flag := createCmd.Flags().Lookup("body-stdin")
	if flag == nil {
		t.Fatal("Expected --body-stdin flag to exist")
	}
	if flag.Value.Type() != "bool" {
		t.Errorf("Expected --body-stdin to be bool, got %s", flag.Value.Type())
	}
}

func TestRunCreateWithDeps_BodyStdinAndBodyMutuallyExclusive(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newCreateCommand()
	opts := &createOptions{
		title:     "Test Issue",
		body:      "Body from flag",
		bodyStdin: true,
	}
	err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for mutually exclusive flags")
	}
	if !strings.Contains(err.Error(), "cannot use --body and --body-stdin together") {
		t.Errorf("expected mutual exclusivity error, got: %v", err)
	}
}

func TestRunCreateWithDeps_BodyStdinAndBodyFileMutuallyExclusive(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	// Create a temp file for body-file
	tmpfile, err := os.CreateTemp("", "body-*.md")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	if _, err := tmpfile.WriteString("Body from file"); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	if err := tmpfile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}
	defer func() { _ = os.Remove(tmpfile.Name()) }()

	cmd := newCreateCommand()
	opts := &createOptions{
		title:     "Test Issue",
		bodyFile:  tmpfile.Name(),
		bodyStdin: true,
	}
	err = runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo")

	if err == nil {
		t.Fatal("expected error for mutually exclusive flags")
	}
	if !strings.Contains(err.Error(), "cannot use --body-file and --body-stdin together") {
		t.Errorf("expected mutual exclusivity error, got: %v", err)
	}
}

func TestLoadIssueTemplate_LocalFile(t *testing.T) {
	// Create a temp dir with a local template
	dir := t.TempDir()
	templateDir := filepath.Join(dir, ".github", "ISSUE_TEMPLATE")
	if err := os.MkdirAll(templateDir, 0755); err != nil {
		t.Fatal(err)
	}
	templateContent := "---\nname: Bug\n---\nPlease describe the bug."
	if err := os.WriteFile(filepath.Join(templateDir, "bug.md"), []byte(templateContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Change to temp dir so local paths resolve
	orig, _ := os.Getwd()
	defer func() { _ = os.Chdir(orig) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	content, err := loadIssueTemplate("owner", "repo", "bug", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if content != "Please describe the bug." {
		t.Errorf("unexpected content: %q", content)
	}
}

func TestLoadIssueTemplate_NotFoundReturnsError(t *testing.T) {
	chdirTemp(t, t.TempDir())
	cause := restError(404, "Not Found")
	stubTemplateClient(t, &fakeTemplateClient{err: cause})

	_, err := loadIssueTemplate("owner", "repo", "nonexistent-template", true)

	if err == nil {
		t.Fatal("expected error for nonexistent template")
	}
	if !strings.Contains(err.Error(), "template 'nonexistent-template' not found") {
		t.Errorf("expected 'not found' error, got: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("expected the error to wrap the 404, got: %v", err)
	}
}

// ============================================================================
// #1130: create --template validation and template loading
// ============================================================================

// fakeTemplateClient implements templateFetcher and records the requested paths.
type fakeTemplateClient struct {
	content string
	err     error
	paths   []string
}

func (f *fakeTemplateClient) Get(path string, response interface{}) error {
	f.paths = append(f.paths, path)
	if f.err != nil {
		return f.err
	}
	data, err := json.Marshal(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(f.content))})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, response)
}

// stubTemplateClient replaces the template REST client for the test.
func stubTemplateClient(t *testing.T, fake *fakeTemplateClient) {
	t.Helper()
	orig := newTemplateClient
	newTemplateClient = func() (templateFetcher, error) { return fake, nil }
	t.Cleanup(func() { newTemplateClient = orig })
}

// writeFileAt writes content to dir/name, creating parent directories.
func writeFileAt(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// symlinkAt links dir/name to target, creating parent directories, and skips the
// test where no link can be made.
func symlinkAt(t *testing.T, dir, target, name string) {
	t.Helper()
	link := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.FromSlash(target), link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	// Some Windows environments report success and create nothing.
	if _, err := os.Lstat(link); err != nil {
		t.Skipf("the symlink was not created: %v", err)
	}
}

// createFromTemplate runs create --template against a config whose only
// repository is owner/repo, targeting targetRepo under the same owner.
func createFromTemplate(t *testing.T, mock *mockCreateClient, targetRepo, template string) error {
	t.Helper()
	cfg := &config.Config{Project: config.Project{Owner: "owner", Number: 1}, Repositories: []string{"owner/repo"}}
	opts := &createOptions{title: "From Template", template: template}
	return runCreateWithDeps(newCreateCommand(), opts, cfg, mock, "owner", targetRepo)
}

func TestRunCreate_TemplateNameWithPathOrURLCharactersIsRefused(t *testing.T) {
	names := []string{"../../secret", "sub/bug", `sub\bug`, "..", "bug?ref=x", "bug#x", "bug%2F"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// Bait: the files the unchecked name would read. Some names are not
			// valid file names on every platform, so a failed write is ignored.
			writeFileAt(t, dir, "secret.md", "SECRET")
			templates := filepath.Join(dir, ".github", "ISSUE_TEMPLATE")
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/sub/bug.md", "SECRET")
			_ = os.WriteFile(filepath.Join(templates, name+".md"), []byte("SECRET"), 0644)
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote"}
			stubTemplateClient(t, fake)
			mock := newMockCreateClient()

			err := createFromTemplate(t, mock, "repo", name)

			if err == nil || !strings.Contains(err.Error(), "invalid --template") {
				t.Fatalf("expected an invalid --template error, got %v (body %q)", err, mock.lastBody)
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected no REST request, got %v", fake.paths)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d", mock.createCalls)
			}
		})
	}
}

func TestLoadIssueTemplate_NameWithSpaceIsEscapedInRequest(t *testing.T) {
	chdirTemp(t, t.TempDir())
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)

	content, err := loadIssueTemplate("owner", "repo", "bug report", true)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if content != "remote body" {
		t.Errorf("unexpected content: %q", content)
	}
	want := []string{"repos/owner/repo/contents/.github/ISSUE_TEMPLATE/bug%20report.md"}
	if !reflect.DeepEqual(fake.paths, want) {
		t.Errorf("requested %v, want %v", fake.paths, want)
	}
}

func restError(status int, message string) error {
	return &ghapi.HTTPError{
		StatusCode: status,
		Message:    message,
		RequestURL: &url.URL{Scheme: "https", Host: "api.github.com"},
	}
}

func TestLoadIssueTemplate_RESTFailureReportsItsCause(t *testing.T) {
	causes := map[string]error{
		"authentication": restError(401, "Bad credentials"),
		"rate limit":     restError(403, "API rate limit exceeded"),
		"server":         restError(502, "Server Error"),
		"network":        errors.New("dial tcp: connection refused"),
	}
	for name, cause := range causes {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t, t.TempDir())
			stubTemplateClient(t, &fakeTemplateClient{err: cause})

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			if !errors.Is(err, cause) || !strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("expected the error to wrap %q, got: %v", cause, err)
			}
			if strings.Contains(err.Error(), "template 'bug' not found") {
				t.Errorf("a non-404 failure was reported as not found: %v", err)
			}
		})
	}
}

func TestLoadIssueTemplate_RESTClientFailureIsNotReportedAsNotFound(t *testing.T) {
	chdirTemp(t, t.TempDir())
	cause := errors.New("authentication token not found for host")
	orig := newTemplateClient
	newTemplateClient = func() (templateFetcher, error) { return nil, cause }
	t.Cleanup(func() { newTemplateClient = orig })

	_, err := loadIssueTemplate("owner", "repo", "bug", true)

	if !errors.Is(err, cause) {
		t.Fatalf("expected the error to wrap %q, got: %v", cause, err)
	}
	if strings.Contains(err.Error(), "template 'bug' not found") {
		t.Errorf("a client failure was reported as not found: %v", err)
	}
}

// Both names go into the request path as they are (#1193).
func TestLoadIssueTemplate_InvalidOwnerOrRepoIsRefusedBeforeRequest(t *testing.T) {
	cases := map[string]struct{ owner, repo string }{
		"repository is dot-dot":       {"owner", ".."},
		"repository is a dot":         {"owner", "."},
		"repository holds a query":    {"owner", "repo?x=1"},
		"repository holds a fragment": {"owner", "repo#x"},
		"owner is dot-dot":            {"..", "repo"},
		"owner holds a query":         {"owner?x=1", "repo"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t, t.TempDir())
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			_, err := loadIssueTemplate(tc.owner, tc.repo, "bug", true)

			if !errors.Is(err, api.ErrInvalidInput) {
				t.Errorf("expected an invalid input error, got: %v", err)
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected no REST request, got %v", fake.paths)
			}
		})
	}
}

// An Enterprise Managed Users login holds an underscore (#1194).
func TestLoadIssueTemplate_EnterpriseManagedUserOwnerIsRequested(t *testing.T) {
	chdirTemp(t, t.TempDir())
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)

	_, err := loadIssueTemplate("mona-cat_octo", "repo", "bug", true)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"repos/mona-cat_octo/repo/contents/.github/ISSUE_TEMPLATE/bug.md"}
	if !reflect.DeepEqual(fake.paths, want) {
		t.Errorf("requested %v, want %v", fake.paths, want)
	}
}

func TestRunCreate_TemplateSourceFollowsTargetRepository(t *testing.T) {
	cases := []struct {
		name      string
		repos     []string
		target    string
		wantBody  string
		wantPaths []string
	}{
		{"first configured repository uses the local template", []string{"owner/repo"}, "repo", "local body", nil},
		{"repository names compare without case", []string{"Owner/Repo"}, "repo", "local body", nil},
		{"another repository uses its own template", []string{"owner/repo"}, "other", "remote body",
			[]string{"repos/owner/other/contents/.github/ISSUE_TEMPLATE/bug.md"}},
		{"a later configured repository uses its own template", []string{"owner/repo", "owner/other"}, "other", "remote body",
			[]string{"repos/owner/other/contents/.github/ISSUE_TEMPLATE/bug.md"}},
		{"no configured repository uses the remote template", nil, "repo", "remote body",
			[]string{"repos/owner/repo/contents/.github/ISSUE_TEMPLATE/bug.md"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.md", "local body")
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)
			mock := newMockCreateClient()
			cfg := &config.Config{Project: config.Project{Owner: "owner", Number: 1}, Repositories: tc.repos}
			// --project lets a --repo that the config does not list through (#924).
			opts := &createOptions{title: "From Template", template: "bug", repo: "owner/" + tc.target, project: "owner/1"}

			if err := runCreateWithDeps(newCreateCommand(), opts, cfg, mock, "owner", tc.target); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if mock.lastBody != tc.wantBody {
				t.Errorf("body = %q, want %q", mock.lastBody, tc.wantBody)
			}
			if !reflect.DeepEqual(fake.paths, tc.wantPaths) {
				t.Errorf("requested %v, want %v", fake.paths, tc.wantPaths)
			}
		})
	}
}

func TestRunCreate_UnusableLocalTemplateIsNotReplacedByRemote(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		prepare func(t *testing.T, dir string)
		wantErr string
	}{
		{"over the size limit", "bug.md", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.md", strings.Repeat("a", int(maxBodyFileSize)+1))
		}, "exceeds maximum size"},
		// A directory in the file's place cannot be read on any platform.
		{"cannot be read", "bug.yml", func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, ".github", "ISSUE_TEMPLATE", "bug.yml"), 0755); err != nil {
				t.Fatal(err)
			}
		}, "cannot use local template"},
		{"is a dangling link", "bug.md", func(t *testing.T, dir string) {
			symlinkAt(t, dir, "missing", ".github/ISSUE_TEMPLATE/bug.md")
		}, "cannot use local template"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.prepare(t, dir)
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote"}
			stubTemplateClient(t, fake)
			mock := newMockCreateClient()

			err := createFromTemplate(t, mock, "repo", "bug")

			file := filepath.Join(".github", "ISSUE_TEMPLATE", tc.file)
			if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected an error naming %s with %q, got %v", file, tc.wantErr, err)
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected the remote template not to be requested, got %v", fake.paths)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d", mock.createCalls)
			}
		})
	}
}

// A cloned repository can ship links, so a local template that leads out of
// .github/ISSUE_TEMPLATE would put another file into the issue body (#1138).
func TestRunCreate_LocalTemplateLeadingOutOfTemplateDirectoryIsRefused(t *testing.T) {
	const fileOutside = "it resolves outside .github/ISSUE_TEMPLATE"
	const linkedDir = ".github/ISSUE_TEMPLATE is reached through a link"
	cases := []struct {
		name    string
		file    string
		prepare func(t *testing.T, dir, outside string)
		wantErr string
	}{
		{"link to a file outside the repository", "bug.md", func(t *testing.T, dir, outside string) {
			symlinkAt(t, dir, filepath.Join(outside, "secret"), ".github/ISSUE_TEMPLATE/bug.md")
		}, fileOutside},
		{"link to another file in the repository", "bug.md", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".env", "SECRET")
			symlinkAt(t, dir, "../../.env", ".github/ISSUE_TEMPLATE/bug.md")
		}, fileOutside},
		{"link to the git config", "bug.yml", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".git/config", "SECRET")
			symlinkAt(t, dir, "../../.git/config", ".github/ISSUE_TEMPLATE/bug.yml")
		}, fileOutside},
		{"link to a directory whose name extends the template directory's", "bug.yaml", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE_old/bug.yaml", "SECRET")
			symlinkAt(t, dir, "../ISSUE_TEMPLATE_old/bug.yaml", ".github/ISSUE_TEMPLATE/bug.yaml")
		}, fileOutside},
		{"link that leaves through a second link", "bug.md", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".env", "SECRET")
			symlinkAt(t, dir, "../../.env", ".github/ISSUE_TEMPLATE/other.md")
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
		}, fileOutside},
		{"bare name linked to a folder outside", "bug", func(t *testing.T, dir, outside string) {
			symlinkAt(t, dir, outside, ".github/ISSUE_TEMPLATE/bug")
		}, fileOutside},
		{"link that loops", "bug.md", func(t *testing.T, dir, _ string) {
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
			symlinkAt(t, dir, "bug.md", ".github/ISSUE_TEMPLATE/other.md")
		}, "too many levels of links"},
		{"link through a file", "bug.md", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "other")
			symlinkAt(t, dir, "other.md/bug.md", ".github/ISSUE_TEMPLATE/bug.md")
		}, "not a directory"},
		{"template directory linked outside the repository", "bug", func(t *testing.T, dir, outside string) {
			writeFileAt(t, outside, "bug.md", "SECRET")
			symlinkAt(t, dir, outside, ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{"template directory linked to the repository root", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".env", "SECRET")
			symlinkAt(t, dir, ".env", "bug.md")
			symlinkAt(t, dir, "..", ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{"template directory linked to a directory in the repository", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, "docs/templates/bug.md", "SECRET")
			symlinkAt(t, dir, "../docs/templates", ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{".github linked to a directory in the repository", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, "docs/ISSUE_TEMPLATE/bug.md", "SECRET")
			symlinkAt(t, dir, "docs", ".github")
		}, linkedDir},
		{".github linked outside the repository", "bug", func(t *testing.T, dir, outside string) {
			writeFileAt(t, outside, "ISSUE_TEMPLATE/bug.md", "SECRET")
			symlinkAt(t, dir, outside, ".github")
		}, linkedDir},
		{"template directory linked to one without the template", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, "docs/templates/other.md", "other")
			symlinkAt(t, dir, "../docs/templates", ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{".github linked to a directory without the template", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, "docs/notes.txt", "notes")
			symlinkAt(t, dir, "docs", ".github")
		}, linkedDir},
		{"dangling template directory link", "bug", func(t *testing.T, dir, _ string) {
			symlinkAt(t, dir, "missing", ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{"template directory linked to a file", "bug", func(t *testing.T, dir, _ string) {
			writeFileAt(t, dir, ".env", "SECRET")
			symlinkAt(t, dir, "../.env", ".github/ISSUE_TEMPLATE")
		}, linkedDir},
		{"dangling .github link", "bug", func(t *testing.T, dir, _ string) {
			symlinkAt(t, dir, "missing", ".github")
		}, linkedDir},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			writeFileAt(t, outside, "secret", "SECRET")
			tc.prepare(t, dir, outside)
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote"}
			stubTemplateClient(t, fake)
			mock := newMockCreateClient()

			err := createFromTemplate(t, mock, "repo", "bug")

			file := filepath.Join(".github", "ISSUE_TEMPLATE", tc.file)
			if err == nil || !strings.Contains(err.Error(), "cannot use local template "+file) ||
				!strings.Contains(filepath.ToSlash(err.Error()), tc.wantErr) {
				t.Fatalf("expected an error naming %s with %q, got %v (body %q)", file, tc.wantErr, err, mock.lastBody)
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected the remote template not to be requested, got %v", fake.paths)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d", mock.createCalls)
			}
		})
	}
}

// syscall.ENOTDIR reads as "The system cannot find the path specified" on
// Windows, so the refusal has to say what is wrong itself (#1147).
func TestLoadIssueTemplate_LinkThroughFileIsRefusedInItsOwnWords(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "other")
	symlinkAt(t, dir, "other.md/bug.md", ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, dir)
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err == nil || !strings.Contains(err.Error(), "not a directory") || errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("expected a \"not a directory\" refusal that is not the operating system's, got %v", err)
	}
	if content != "" || len(fake.paths) != 0 {
		t.Errorf("expected no template body to be read, got %q and requests %v", content, fake.paths)
	}
}

func TestLoadIssueTemplate_TemplatesInsideTemplateDirectoryAreLoaded(t *testing.T) {
	cases := []struct {
		name     string
		template string
		prepare  func(t *testing.T, dir string)
	}{
		{"regular file with the bare name", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug", "local body")
		}},
		{"link to another template", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
		}},
		{"link into a folder of the template directory", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/shared/bug.md", "local body")
			symlinkAt(t, dir, "shared/bug.md", ".github/ISSUE_TEMPLATE/bug.md")
		}},
		{"link that climbs out of the template directory and back", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
			symlinkAt(t, dir, "../ISSUE_TEMPLATE/other.md", ".github/ISSUE_TEMPLATE/bug.md")
		}},
		{"link through a linked folder of the template directory", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/shared/bug.md", "local body")
			symlinkAt(t, dir, "shared", ".github/ISSUE_TEMPLATE/alias")
			symlinkAt(t, dir, "alias/bug.md", ".github/ISSUE_TEMPLATE/bug.md")
		}},
		{"absolute link to another template", "bug", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
			symlinkAt(t, dir, filepath.Join(dir, ".github", "ISSUE_TEMPLATE", "other.md"), ".github/ISSUE_TEMPLATE/bug.md")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.prepare(t, dir)
			chdirTemp(t, dir)
			stubTemplateClient(t, &fakeTemplateClient{content: "remote body"})

			content, err := loadIssueTemplate("owner", "repo", tc.template, true)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if content != "local body" {
				t.Errorf("content = %q, want the local template", content)
			}
		})
	}
}

// The shell's $PWD can name the working directory through a link, and os.Getwd
// then returns that name.
func TestLoadIssueTemplate_WorkingDirectoryReachedThroughLinkLoadsTemplate(t *testing.T) {
	dir, links := t.TempDir(), t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.md", "local body")
	symlinkAt(t, links, dir, "repo")
	link := filepath.Join(links, "repo")
	chdirTemp(t, link)
	t.Setenv("PWD", link)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

// denySearch takes away search permission on dir for the test, and skips where
// that has no effect (Windows, or running as root).
func denySearch(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0755) })
	if _, err := os.Lstat(filepath.Join(dir, "probe")); !errors.Is(err, fs.ErrPermission) {
		t.Skip("permissions do not restrict this process")
	}
}

// Only the path below the working directory is walked: the one above it can
// hold what cannot be resolved, such as a Windows junction.
func TestLoadIssueTemplate_PathAboveWorkingDirectoryIsNotWalked(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent")
	dir := filepath.Join(parent, "repo")
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
	symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, dir)
	denySearch(t, parent)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

func TestLoadIssueTemplate_UnreadableTemplateDirectoryIsNotReplacedByRemote(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.md", "local body")
	chdirTemp(t, dir)
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)
	denySearch(t, filepath.Join(dir, ".github"))

	_, err := loadIssueTemplate("owner", "repo", "bug", true)

	if !errors.Is(err, fs.ErrPermission) || len(fake.paths) != 0 {
		t.Fatalf("expected a permission error and no request, got %v and %v", err, fake.paths)
	}
}

// junctionAt makes link a Windows junction to the directory target.
func junctionAt(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("junctions are a Windows feature")
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestLoadIssueTemplate_WorkingDirectoryReachedThroughJunctionLoadsTemplate(t *testing.T) {
	// The junction is the working directory itself, or lies above it.
	for name, below := range map[string]string{"is the junction": "", "is below the junction": "repo"} {
		t.Run(name, func(t *testing.T) {
			dir, links := t.TempDir(), t.TempDir()
			writeFileAt(t, filepath.Join(dir, below), ".github/ISSUE_TEMPLATE/bug.md", "local body")
			junction := filepath.Join(links, "junction")
			junctionAt(t, dir, junction)
			chdirTemp(t, filepath.Join(junction, below))

			content, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err != nil || content != "local body" {
				t.Fatalf("content = %q, err = %v, want the local template", content, err)
			}
		})
	}
}

func TestLoadIssueTemplate_AbsoluteLinkThroughRealJunctionLoadsTemplate(t *testing.T) {
	dir, links := t.TempDir(), t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
	junction := filepath.Join(links, "junction")
	junctionAt(t, dir, junction)
	symlinkAt(t, dir, filepath.Join(junction, ".github", "ISSUE_TEMPLATE", "other.md"), ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, junction)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

func TestLoadIssueTemplate_RealJunctionLeadingOutOfTemplateDirectoryIsRefused(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".github", "ISSUE_TEMPLATE"), 0755); err != nil {
		t.Fatal(err)
	}
	junctionAt(t, outside, filepath.Join(dir, ".github", "ISSUE_TEMPLATE", "bug"))
	chdirTemp(t, dir)
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)

	_, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err == nil || !strings.Contains(err.Error(), "resolves outside") || len(fake.paths) != 0 {
		t.Fatalf("expected the junction to be refused with no request, got %v and %v", err, fake.paths)
	}
}

func TestLoadIssueTemplate_JunctionTemplateDirectoryIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, "docs/bug.md", "SECRET")
	if err := os.MkdirAll(filepath.Join(dir, ".github"), 0755); err != nil {
		t.Fatal(err)
	}
	junctionAt(t, filepath.Join(dir, "docs"), filepath.Join(dir, ".github", "ISSUE_TEMPLATE"))
	chdirTemp(t, dir)

	_, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err == nil || !strings.Contains(err.Error(), "is reached through a link") {
		t.Fatalf("expected the junction to be refused, got %v", err)
	}
}

// irregularFile reports a file as Go reports a Windows junction, and a cloud
// placeholder file: irregular, and not a directory.
type irregularFile struct{ fs.FileInfo }

func (irregularFile) Mode() fs.FileMode { return fs.ModeIrregular | 0666 }
func (irregularFile) IsDir() bool       { return false }

// seenAsIrregular makes the file at path look irregular to the template code.
func seenAsIrregular(t *testing.T, path string) {
	t.Helper()
	marked, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	orig := templateLstat
	templateLstat = func(name string) (fs.FileInfo, error) {
		info, err := orig(name)
		if err == nil && os.SameFile(info, marked) {
			return irregularFile{info}, nil
		}
		return info, err
	}
	t.Cleanup(func() { templateLstat = orig })
}

// A symlink seen as irregular is to the template code what a junction is, on
// every platform: Readlink reads it, and Lstat does not call it a symlink.
func TestLoadIssueTemplate_AbsoluteLinkThroughJunctionLoadsTemplate(t *testing.T) {
	dir, links := t.TempDir(), t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
	junction := filepath.Join(links, "junction")
	symlinkAt(t, links, dir, "junction")
	symlinkAt(t, dir, filepath.Join(junction, ".github", "ISSUE_TEMPLATE", "other.md"), ".github/ISSUE_TEMPLATE/bug.md")
	seenAsIrregular(t, junction)
	chdirTemp(t, dir)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

func TestLoadIssueTemplate_JunctionLeadingOutOfTemplateDirectoryIsRefused(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	symlinkAt(t, dir, outside, ".github/ISSUE_TEMPLATE/bug")
	seenAsIrregular(t, filepath.Join(dir, ".github", "ISSUE_TEMPLATE", "bug"))
	chdirTemp(t, dir)
	fake := &fakeTemplateClient{content: "remote body"}
	stubTemplateClient(t, fake)

	_, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err == nil || !strings.Contains(err.Error(), "resolves outside") || len(fake.paths) != 0 {
		t.Fatalf("expected the junction to be refused with no request, got %v and %v", err, fake.paths)
	}
}

func TestLoadIssueTemplate_JunctionAtTemplateDirectoryIsRefused(t *testing.T) {
	for _, junction := range []string{".github", ".github/ISSUE_TEMPLATE"} {
		t.Run(junction, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			if junction != ".github" {
				if err := os.Mkdir(filepath.Join(dir, ".github"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			symlinkAt(t, dir, outside, junction)
			seenAsIrregular(t, filepath.Join(dir, filepath.FromSlash(junction)))
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err == nil || !strings.Contains(err.Error(), "is reached through a link") || len(fake.paths) != 0 {
				t.Fatalf("expected the junction to be refused with no request, got %v and %v", err, fake.paths)
			}
		})
	}
}

// Readlink answers ENOENT for a reparse point that is neither a symlink nor a
// junction, such as a cloud placeholder: that file is read as it is.
func TestLoadIssueTemplate_IrregularFileThatIsNoLinkIsLoaded(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.md", "local body")
	seenAsIrregular(t, filepath.Join(dir, ".github", "ISSUE_TEMPLATE", "bug.md"))
	orig := templateReadlink
	templateReadlink = func(string) (string, error) { return "", syscall.ENOENT }
	t.Cleanup(func() { templateReadlink = orig })
	chdirTemp(t, dir)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

// stubLinkVolumes stands in for Windows' volume names on every platform: a path
// beginning with one of volumes has it as its volume. A workingVolume that is
// not empty is the working directory's.
func stubLinkVolumes(t *testing.T, workingVolume string, volumes ...string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	orig := templateVolumeName
	templateVolumeName = func(path string) string {
		if path == wd && workingVolume != "" {
			return filepath.FromSlash(workingVolume)
		}
		for _, volume := range volumes {
			if strings.HasPrefix(path, filepath.FromSlash(volume)) {
				return path[:len(volume)]
			}
		}
		return orig(path)
	}
	t.Cleanup(func() { templateVolumeName = orig })
}

// stubLinkTarget makes every local template link lead to target, and returns
// the paths looked up, with forward slashes.
func stubLinkTarget(t *testing.T, target string) *[]string {
	t.Helper()
	origLstat, origReadlink := templateLstat, templateReadlink
	looked := &[]string{}
	templateLstat = func(name string) (fs.FileInfo, error) {
		*looked = append(*looked, filepath.ToSlash(name))
		return origLstat(name)
	}
	templateReadlink = func(string) (string, error) { return target, nil }
	t.Cleanup(func() { templateLstat, templateReadlink = origLstat, origReadlink })
	return looked
}

// Looking a path up on a share sends a request to its host, which the repository
// that shipped the link chose, so the refusal has to come first (#1142).
func TestLoadIssueTemplate_LinkToAnotherShareOrDeviceIsRefusedWithoutLookup(t *testing.T) {
	cases := []struct{ name, volume string }{
		{"share", "//host/share"},
		{"long form of a share", "//?/UNC/host/share"},
		{"device form of a share", "//./UNC/host/share"},
		{"object manager form of a share", "/??/UNC/host/share"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
			chdirTemp(t, dir)
			stubLinkVolumes(t, "", tc.volume, "//host/share")
			looked := stubLinkTarget(t, tc.volume+"/x")
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err == nil || !strings.Contains(err.Error(), "it resolves outside .github/ISSUE_TEMPLATE") {
				t.Errorf("expected the link to be refused as leading outside, got %v", err)
			}
			for _, path := range *looked {
				if strings.Contains(path, "host/share") {
					t.Errorf("expected nothing to be looked up on the share, got %s", path)
				}
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected the remote template not to be requested, got %v", fake.paths)
			}
		})
	}
}

// stubDriveShares maps each drive letter in shares to its share, leaves any
// other unmapped, and returns the drives asked about.
func stubDriveShares(t *testing.T, shares map[string]string, shareErr error) *[]string {
	t.Helper()
	orig := templateDriveShare
	asked := &[]string{}
	templateDriveShare = func(drive string) (string, error) {
		*asked = append(*asked, drive)
		return filepath.FromSlash(shares[drive]), shareErr
	}
	t.Cleanup(func() { templateDriveShare = orig })
	return asked
}

// On a mapped drive the working directory's share goes by the drive's name, so a
// link naming that share by its host has not left it.
func TestLoadIssueTemplate_LinkToTheShareOfTheMappedWorkingDriveIsLoaded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a local directory cannot stand in for a share")
	}
	dir := t.TempDir()
	writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
	symlinkAt(t, dir, "/"+dir+"/.github/ISSUE_TEMPLATE/other.md", ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, dir)
	share := "/" + strings.Join(strings.SplitN(dir, "/", 4)[:3], "/")
	stubLinkVolumes(t, "Z:", share, strings.ToUpper(share))
	stubDriveShares(t, map[string]string{"Z:": strings.ToUpper(share)}, nil)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err != nil || content != "local body" {
		t.Fatalf("content = %q, err = %v, want the local template", content, err)
	}
}

// Only the drive is asked about: nothing reaches the host the link names unless
// that host's share is shown to be the working directory's.
func TestLoadIssueTemplate_LinkNotShownToBeOnTheMappedDriveShareIsRefusedWithoutLookup(t *testing.T) {
	cases := []struct {
		name, share string
		shareErr    error
		wantErr     string
	}{
		{"drive mapped to another share", "//server/share", nil, "it resolves outside"},
		{"drive not mapped", "", nil, "it resolves outside"},
		{"share of the drive unknown", "", errors.New("no network"), "drive Z: is unknown: no network"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
			chdirTemp(t, dir)
			stubLinkVolumes(t, "Z:", "//server/share", "//host/share")
			asked := stubDriveShares(t, map[string]string{"Z:": tc.share}, tc.shareErr)
			looked := stubLinkTarget(t, "//host/share/x")
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected a refusal with %q, got %v", tc.wantErr, err)
			}
			if strings.Join(*asked, " ") != "Z:" {
				t.Errorf("expected only drive Z: to be asked about, got %v", *asked)
			}
			for _, path := range *looked {
				if strings.Contains(path, "host") {
					t.Errorf("expected nothing to be looked up on the other host, got %s", path)
				}
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected the remote template not to be requested, got %v", fake.paths)
			}
		})
	}
}

// A drive letter in a link can be mapped to a share, whose host is looked up like
// any other. A local drive, and the working directory's drive or share, are not
// refused here.
func TestLoadIssueTemplate_LinkToAnotherDriveIsWalkedOnlyWhereNoOtherShareIs(t *testing.T) {
	const own, other = "//server/share", "//host/share"
	cases := []struct {
		name, working string
		shares        map[string]string
		shareErr      error
		wantWalked    bool
	}{
		{"another share from a local drive", "C:", map[string]string{"Y:": other}, nil, false},
		{"another share from a mapped drive", "Z:", map[string]string{"Y:": other, "Z:": own}, nil, false},
		{"another share from a share", own, map[string]string{"Y:": other}, nil, false},
		{"share of the drive unknown", "C:", nil, errors.New("not available"), false},
		{"local drive", "C:", nil, nil, true},
		{"the working drive", "Y:", nil, errors.New("not to be asked"), true},
		{"the share of the mapped working drive", "Z:", map[string]string{"Y:": own, "Z:": own}, nil, true},
		{"the working share", own, map[string]string{"Y:": own}, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
			chdirTemp(t, dir)
			stubLinkVolumes(t, tc.working, "Y:", own, other)
			stubDriveShares(t, tc.shares, tc.shareErr)
			looked := stubLinkTarget(t, "Y:/x")
			stubTemplateClient(t, &fakeTemplateClient{content: "remote body"})

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			walked := false
			for _, path := range *looked {
				walked = walked || strings.HasPrefix(path, "Y:")
			}
			if walked != tc.wantWalked {
				t.Errorf("walked onto the drive = %v, want %v (error %v)", walked, tc.wantWalked, err)
			}
			if !tc.wantWalked && (err == nil || !strings.Contains(err.Error(), "resolves outside .github/ISSUE_TEMPLATE")) {
				t.Errorf("expected the link to be refused, got %v", err)
			}
		})
	}
}

// The real lookup, which only Windows has: the system drive is not a mapped one.
func TestDriveShare_OfALocalDriveIsEmpty(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive letters are a Windows feature")
	}

	share, err := driveShare(os.Getenv("SystemDrive"))

	if err != nil || share != "" {
		t.Fatalf("driveShare of the system drive = %q, %v, want no share and no error", share, err)
	}
}

// The plain form is the one whose volume holds the host and the share, which is
// what keeps ".." inside them.
func TestSplitRoot_NamesAShareInItsPlainForm(t *testing.T) {
	cases := map[string]string{
		"//?/UNC/server/share/x":  "//server/share/x",
		"//./unc/server/share/x":  "//server/share/x",
		"/??/UNC/server/share/x":  "//server/share/x",
		"//server/share/x":        "//server/share/x",
		"//?/Volume{x}/y":         "//?/Volume{x}/y",
		"//?/UNCOMMON/server/sub": "//?/UNCOMMON/server/sub",
	}
	for path, want := range cases {
		root, rest := splitRoot(path)

		if got := filepath.ToSlash(root + rest); got != want {
			t.Errorf("splitRoot(%q) = %q + %q, want the parts of %q", path, root, rest, want)
		}
	}
}

// Go 1.23 names only \\?\UNC as the volume of a long-form share path, the same
// for every host, so a working directory in that form must not let them all in.
func TestLoadIssueTemplate_LongFormWorkingDirectoryRefusesAnotherHostWithoutLookup(t *testing.T) {
	for _, form := range []string{"//?/UNC", "//?/unc"} {
		t.Run(form, func(t *testing.T) {
			dir := t.TempDir()
			symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
			chdirTemp(t, dir)
			stubLinkVolumes(t, "", form, "//server/share", "//host/share")
			origGetwd := templateGetwd
			templateGetwd = func() (string, error) { return filepath.FromSlash(form + "/server/share/repo"), nil }
			t.Cleanup(func() { templateGetwd = origGetwd })
			looked := stubLinkTarget(t, form+"/host/share/x")
			stubTemplateClient(t, &fakeTemplateClient{content: "remote body"})

			_, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err == nil || !strings.Contains(err.Error(), "it resolves outside .github/ISSUE_TEMPLATE") {
				t.Errorf("expected the link to be refused as leading outside, got %v", err)
			}
			for _, path := range *looked {
				if strings.Contains(path, "host") {
					t.Errorf("expected nothing to be looked up on the other host, got %s", path)
				}
			}
		})
	}
}

// A working directory on a share has to load its own absolute links, in either
// form of the share's name. A doubled leading slash makes a temporary directory
// stand in for the share, and Windows compares share names without regard to case.
func TestLoadIssueTemplate_LinkOnTheWorkingDirectoryShareIsLoaded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a local directory cannot stand in for a share")
	}
	for name, prefix := range map[string]string{"plain form": "/", "long form": "//?/UNC"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local body")
			symlinkAt(t, dir, prefix+dir+"/.github/ISSUE_TEMPLATE/other.md", ".github/ISSUE_TEMPLATE/bug.md")
			chdirTemp(t, dir)
			share := "/" + strings.Join(strings.SplitN(dir, "/", 4)[:3], "/")
			stubLinkVolumes(t, strings.ToUpper(share), "//?/UNC", share)

			content, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err != nil || content != "local body" {
				t.Fatalf("content = %q, err = %v, want the local template", content, err)
			}
		})
	}
}

// Readlink returns a volume GUID path for a folder a local volume is mounted on,
// which an absolute link can lead through.
func TestLoadIssueTemplate_LinkToLocalVolumeIsWalked(t *testing.T) {
	const volume = "//?/Volume{00000000-0000-0000-0000-000000000000}"
	dir := t.TempDir()
	symlinkAt(t, dir, "other.md", ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, dir)
	stubLinkVolumes(t, "", volume)
	looked := stubLinkTarget(t, volume+"/x")
	stubTemplateClient(t, &fakeTemplateClient{content: "remote body"})

	_, _ = loadIssueTemplate("owner", "repo", "bug", true)

	if !strings.Contains(strings.Join(*looked, "\n"), "Volume{") {
		t.Errorf("expected the link to be followed onto the volume, looked up %v", *looked)
	}
}

// The name "." makes the template directory's own path a candidate.
func TestLoadIssueTemplate_TemplateDirectoryLinkedToFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, ".env", "SECRET")
	symlinkAt(t, dir, "../.env", ".github/ISSUE_TEMPLATE")
	chdirTemp(t, dir)

	content, err := loadIssueTemplate("owner", "repo", ".", true)

	if err == nil || !strings.Contains(err.Error(), "is reached through a link") {
		t.Fatalf("expected the template directory to be refused, got %v", err)
	}
	if content != "" {
		t.Errorf("expected no content, got %q", content)
	}
}

// A link to .git would make its files templates, so "config" would put
// .git/config into the issue body.
func TestRunCreate_TemplateDirectoryLinkedToGitDirectoryIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, ".git/config", "SECRET")
	symlinkAt(t, dir, "../.git", ".github/ISSUE_TEMPLATE")
	chdirTemp(t, dir)
	fake := &fakeTemplateClient{content: "remote"}
	stubTemplateClient(t, fake)
	mock := newMockCreateClient()

	err := createFromTemplate(t, mock, "repo", "config")

	file := filepath.Join(".github", "ISSUE_TEMPLATE", "config")
	if err == nil || !strings.Contains(err.Error(), "cannot use local template "+file) {
		t.Fatalf("expected an error naming %s, got %v (body %q)", file, err, mock.lastBody)
	}
	if len(fake.paths) != 0 || mock.createCalls != 0 {
		t.Errorf("expected no request and no issue, got %v and %d", fake.paths, mock.createCalls)
	}
}

// The refusal is decided from where the link leads, before the target is read:
// a target over the size limit is refused for its place, not its size.
func TestLoadIssueTemplate_RefusedTargetIsNotRead(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, "big", strings.Repeat("a", int(maxBodyFileSize)+1))
	symlinkAt(t, dir, "../../big", ".github/ISSUE_TEMPLATE/bug.md")
	chdirTemp(t, dir)

	content, err := loadIssueTemplate("owner", "repo", "bug", true)

	if err == nil || !strings.Contains(err.Error(), "resolves outside") {
		t.Fatalf("expected the target to be refused unread, got %v", err)
	}
	if content != "" {
		t.Errorf("expected no content, got %d bytes", len(content))
	}
}

// A name that no file can have is not a local template that cannot be used.
// Windows refuses *, <, >, | and " in a file name with its own error, and
// reads : as a stream separator; every platform refuses an over-long name.
func TestLoadIssueTemplate_NameNoLocalFileCanHaveUsesRemote(t *testing.T) {
	names := map[string]string{
		"over-long":     strings.Repeat("a", 300),
		"colon":         "Bug: crash",
		"asterisk":      "a*b",
		"less than":     "a<b",
		"greater than":  "a>b",
		"pipe":          "a|b",
		"double quotes": `a"b`,
	}
	for label, name := range names {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/other.md", "local")
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			content, err := loadIssueTemplate("owner", "repo", name, true)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if content != "remote body" || len(fake.paths) != 1 {
				t.Errorf("content = %q after %d requests, want the remote template", content, len(fake.paths))
			}
		})
	}
}

// A regular file where a directory of the template path should be means no
// template is there.
func TestLoadIssueTemplate_FileInPlaceOfTemplateDirectoryUsesRemote(t *testing.T) {
	for _, file := range []string{".github", ".github/ISSUE_TEMPLATE"} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, file, "not a directory")
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			content, err := loadIssueTemplate("owner", "repo", "bug", true)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if content != "remote body" || len(fake.paths) != 1 {
				t.Errorf("content = %q after %d requests, want the remote template", content, len(fake.paths))
			}
		})
	}
}

// A folder at the bare-name path is not a template.
func TestLoadIssueTemplate_FolderNamedLikeTemplateUsesRemote(t *testing.T) {
	for _, name := range []string{"bug", "."} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug/notes.txt", "not a template")
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			content, err := loadIssueTemplate("owner", "repo", name, true)

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if content != "remote body" || len(fake.paths) != 1 {
				t.Errorf("content = %q after %d requests, want the remote template", content, len(fake.paths))
			}
		})
	}
}

func TestNoSuchFile(t *testing.T) {
	lstat := func(err error) error { return &fs.PathError{Op: "lstat", Path: "x", Err: err} }
	cases := []struct {
		name string
		goos string
		err  error
		want bool
	}{
		{"no error", "linux", nil, false},
		{"does not exist", "linux", lstat(fs.ErrNotExist), true},
		{"name too long", "linux", lstat(syscall.ENAMETOOLONG), true},
		{"parent is a file", "linux", lstat(syscall.ENOTDIR), true},
		{"symlink loop", "linux", lstat(syscall.ELOOP), false},
		{"invalid name on Windows", "windows", lstat(syscall.Errno(123)), true},
		{"the same number elsewhere", "linux", lstat(syscall.Errno(123)), false},
		{"permission denied", "linux", lstat(fs.ErrPermission), false},
		{"permission denied on Windows", "windows", lstat(fs.ErrPermission), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := noSuchFile(tc.goos, tc.err); got != tc.want {
				t.Errorf("noSuchFile(%q, %v) = %v, want %v", tc.goos, tc.err, got, tc.want)
			}
		})
	}
}

// issueFileOfSize writes a YAML issue file of exactly size bytes.
func issueFileOfSize(t *testing.T, size int) string {
	t.Helper()
	head := "title: Big\nbody: "
	dir := t.TempDir()
	writeFileAt(t, dir, "issue.yaml", head+strings.Repeat("a", size-len(head)))
	return filepath.Join(dir, "issue.yaml")
}

func TestRunCreate_FromFileOverSizeLimitIsRefused(t *testing.T) {
	path := issueFileOfSize(t, int(maxBodyFileSize)+1)
	mock := newMockCreateClient()
	cfg := &config.Config{Project: config.Project{Owner: "owner", Number: 1}}

	err := runCreateWithDeps(newCreateCommand(), &createOptions{fromFile: path}, cfg, mock, "owner", "repo")

	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected a size limit error naming %s, got %v", path, err)
	}
	if mock.createCalls != 0 {
		t.Errorf("expected no issue to be created, got %d", mock.createCalls)
	}
	// Pre-flight validation reads the file first and must refuse it too.
	if err := validateCreateFlags(&createOptions{fromFile: path}); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("expected pre-flight to refuse the file, got %v", err)
	}
}

func TestParseIssueFromFile_AtSizeLimit(t *testing.T) {
	data, err := parseIssueFromFile(issueFileOfSize(t, int(maxBodyFileSize)))
	if err != nil {
		t.Fatalf("a file at the limit should be read, got: %v", err)
	}
	if data.Title != "Big" {
		t.Errorf("title = %q, want Big", data.Title)
	}
}

// roundTripFunc serves HTTP requests from a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// The fakes above stand in for go-gh; this checks what loadIssueTemplate relies
// on in the real client: the path it sends and the error a status returns.
func TestLoadIssueTemplate_GoGHClientContract(t *testing.T) {
	cases := []struct {
		status       int
		wantNotFound bool
	}{
		{http.StatusNotFound, true},
		{http.StatusUnauthorized, false},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			chdirTemp(t, t.TempDir())
			var requested string
			client, err := ghapi.NewRESTClient(ghapi.ClientOptions{
				Host:      "github.com",
				AuthToken: "test-token",
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requested = req.URL.EscapedPath()
					return &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"message":"from the server"}`)),
						Request:    req,
					}, nil
				}),
			})
			if err != nil {
				t.Fatalf("NewRESTClient: %v", err)
			}
			orig := newTemplateClient
			newTemplateClient = func() (templateFetcher, error) { return client, nil }
			t.Cleanup(func() { newTemplateClient = orig })

			_, err = loadIssueTemplate("owner", "repo", "bug report", true)

			if want := "/repos/owner/repo/contents/.github/ISSUE_TEMPLATE/bug%20report.md"; requested != want {
				t.Errorf("requested %q, want %q", requested, want)
			}
			if err == nil || !strings.Contains(err.Error(), "from the server") {
				t.Fatalf("expected the server's message, got: %v", err)
			}
			if got := strings.Contains(err.Error(), "template 'bug report' not found"); got != tc.wantNotFound {
				t.Errorf("not-found wording = %v, want %v: %v", got, tc.wantNotFound, err)
			}
		})
	}
}

// ============================================================================
// readBodyFile size limit tests
// ============================================================================

func TestReadBodyFile_AtLimit(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "at-limit.txt")
	// Create a file exactly at maxBodyFileSize (1MB)
	data := bytes.Repeat([]byte("a"), int(maxBodyFileSize))
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	content, err := readBodyFile(path)
	if err != nil {
		t.Errorf("readBodyFile at limit should succeed, got error: %v", err)
	}
	if len(content) != int(maxBodyFileSize) {
		t.Errorf("expected %d bytes, got %d", maxBodyFileSize, len(content))
	}
}

func TestReadBodyFile_OverLimit(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "over-limit.txt")
	// Create a file exceeding maxBodyFileSize
	data := bytes.Repeat([]byte("a"), int(maxBodyFileSize)+1)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := readBodyFile(path)
	if err == nil {
		t.Fatal("readBodyFile over limit should return error")
	}
	if !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("expected 'exceeds maximum size' error, got: %v", err)
	}
}

// A pipe or device has a stat size of 0, so only the read itself can bound it.
// The source here is finite, so an unbounded read fails the test rather than
// running out of memory.
func TestReadBodyFile_PipeIsNotReadPastLimit(t *testing.T) {
	if _, err := os.Stat("/dev/fd"); err != nil {
		t.Skipf("no /dev/fd to name a pipe by path: %v", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	offered := 8 * int(maxBodyFileSize)
	taken := make(chan int, 1)
	go func() {
		defer func() { _ = w.Close() }()
		chunk := bytes.Repeat([]byte("a"), 64*1024)
		total := 0
		for total < offered {
			n, err := w.Write(chunk)
			total += n
			if err != nil {
				break
			}
		}
		taken <- total
	}()

	_, err = readBodyFile(fmt.Sprintf("/dev/fd/%d", r.Fd()))
	// Closing the last reader releases a writer blocked on a full pipe.
	_ = r.Close()

	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Errorf("expected 'exceeds maximum size' error, got: %v", err)
	}
	// The writer can be ahead of the reader by the pipe's own buffer.
	if got := <-taken; got > 2*int(maxBodyFileSize) {
		t.Errorf("%d bytes were taken from the pipe, want no more than the limit plus its buffer", got)
	}
}

func TestReadBodyFile_EmptyInput(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "empty.txt")
	if err := os.WriteFile(path, []byte{}, 0644); err != nil {
		t.Fatal(err)
	}
	content, err := readBodyFile(path)
	if err != nil {
		t.Errorf("readBodyFile empty should succeed, got error: %v", err)
	}
	if content != "" {
		t.Errorf("expected empty content, got %q", content)
	}
}

// ============================================================================
// #1095: IDPF validation applies to a status taken from defaults.status
// ============================================================================

func idpfDefaultStatusCfg(defaultStatus string) *config.Config {
	return &config.Config{
		Project:   config.Project{Owner: "o", Number: 1},
		Framework: "IDPF",
		Defaults:  config.Defaults{Status: defaultStatus},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{
				"backlog":     "Backlog",
				"ready":       "Ready",
				"in_progress": "In progress",
				"in_review":   "In review",
				"done":        "Done",
			}},
		},
	}
}

// idpfDefaultStatusRefusals are creates that break a rule of their default
// status. Shared by the flag path and the --from-file path.
var idpfDefaultStatusRefusals = []struct {
	name          string
	defaultStatus string
	body          string
	branch        string
	wantErr       string
}{
	{"ready without branch", "ready", "b", "", "without --branch"},
	{"in_progress without branch", "in_progress", "b", "", "without --branch"},
	{"in_review without body", "in_review", "", "release/v1.0.0", "without body content"},
	{"done with unchecked box", "done", "- [ ] unchecked", "release/v1.0.0", "unchecked checkbox"},
	{"in_review with unchecked box", "in_review", "- [ ] unchecked", "release/v1.0.0", "unchecked checkbox"},
}

func TestRunCreateWithDeps_IDPFValidatesDefaultStatus(t *testing.T) {
	for _, tc := range idpfDefaultStatusRefusals {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMockCreateClient()
			opts := &createOptions{title: "T", body: tc.body, release: tc.branch}

			err := runCreateWithDeps(newCreateCommand(), opts, idpfDefaultStatusCfg(tc.defaultStatus), mock, "o", "r")

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected error containing %q, got: %v", tc.wantErr, err)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d create call(s)", mock.createCalls)
			}
		})
	}
}

func TestRunCreateWithDeps_IDPFExplicitStatusOverridesDefault(t *testing.T) {
	mock := newMockCreateClient()
	opts := &createOptions{title: "T", status: "backlog"}

	if err := runCreateWithDeps(newCreateCommand(), opts, idpfDefaultStatusCfg("done"), mock, "o", "r"); err != nil {
		t.Fatalf("expected the --status value to be validated instead of the default, got: %v", err)
	}
}

func TestRunCreateFromFileWithDeps_IDPFValidatesDefaultStatus(t *testing.T) {
	for _, tc := range idpfDefaultStatusRefusals {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMockCreateClient()
			opts := &createOptions{
				fromFile:   "unused.yaml",
				parsedFile: &issueFromFile{Title: "T", Body: tc.body},
				release:    tc.branch,
			}

			err := runCreateFromFileWithDeps(newCreateCommand(), opts, idpfDefaultStatusCfg(tc.defaultStatus), mock, "o", "r")

			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("expected error containing %q, got: %v", tc.wantErr, err)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d create call(s)", mock.createCalls)
			}
		})
	}
}

func TestRunCreateFromFileWithDeps_IDPFFileStatusOverridesDefault(t *testing.T) {
	mock := newMockCreateClient()
	opts := &createOptions{
		fromFile:   "unused.yaml",
		parsedFile: &issueFromFile{Title: "T", Status: "backlog"},
	}

	if err := runCreateFromFileWithDeps(newCreateCommand(), opts, idpfDefaultStatusCfg("done"), mock, "o", "r"); err != nil {
		t.Fatalf("expected the file status to be validated instead of the default, got: %v", err)
	}
}

// ============================================================================
// #1097: create applies the checkbox rule move applies
// ============================================================================

func TestRunCreateWithDeps_IDPFRefusesExplicitInReviewWithUncheckedBox(t *testing.T) {
	mock := newMockCreateClient()
	opts := &createOptions{title: "T", status: "in_review", body: "- [ ] unchecked", release: "release/v1.0.0"}

	err := runCreateWithDeps(newCreateCommand(), opts, idpfDefaultStatusCfg(""), mock, "o", "r")

	want := "cannot create issue as 'In review' with 1 unchecked checkbox(es)"
	if err == nil || err.Error() != want {
		t.Errorf("expected error %q, got: %v", want, err)
	}
	if mock.createCalls != 0 {
		t.Errorf("expected no issue to be created, got %d create call(s)", mock.createCalls)
	}
}

func TestRunCreate_IDPFAcceptsAndReportsUncheckedGateMarkerLines(t *testing.T) {
	const body = "- [x] built\n- [ ] manual check → QA: #12"
	paths := map[string]func(status string) *createOptions{
		"flag path": func(status string) *createOptions {
			return &createOptions{title: "T", status: status, body: body, release: "release/v1.0.0"}
		},
		"from-file path": func(status string) *createOptions {
			return &createOptions{
				fromFile:   "unused.yaml",
				parsedFile: &issueFromFile{Title: "T", Status: status, Body: body},
				release:    "release/v1.0.0",
			}
		},
	}

	for pathName, newOpts := range paths {
		for _, status := range []string{"in_review", "done"} {
			t.Run(pathName+"/"+status, func(t *testing.T) {
				mock := newMockCreateClient()
				cfg := idpfDefaultStatusCfg("")
				cfg.CheckboxGateMarkers = []string{"→ QA: #N"}

				cmd := newCreateCommand()
				out := new(bytes.Buffer)
				cmd.SetOut(out)

				if err := runCreateWithDeps(cmd, newOpts(status), cfg, mock, "o", "r"); err != nil {
					t.Fatalf("expected the gate marker line to be waived, got: %v", err)
				}
				if mock.createCalls != 1 {
					t.Errorf("expected one create call, got %d", mock.createCalls)
				}
				want := "1 unchecked AC line(s) accepted as gates:\n    manual check → QA: #12\n"
				if !strings.Contains(out.String(), want) {
					t.Errorf("expected %q in output, got: %q", want, out.String())
				}
			})
		}
	}
}

func TestRunCreate_IDPFReportsNoGatesForUncheckedStatus(t *testing.T) {
	cfg := idpfDefaultStatusCfg("")
	cfg.CheckboxGateMarkers = []string{"→ QA: #N"}
	cmd := newCreateCommand()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	opts := &createOptions{title: "T", status: "backlog", body: "- [ ] manual check → QA: #12"}

	if err := runCreateWithDeps(cmd, opts, cfg, newMockCreateClient(), "o", "r"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out.String(), "accepted as gates") {
		t.Errorf("backlog does not check boxes, so nothing is waived; got: %q", out.String())
	}
}

// As for move (#951): a dry run lists accepted gates after its banner, once.
func TestRunCreate_IDPFDryRunListsGateWaiversAfterBanner(t *testing.T) {
	const body = "- [ ] manual check → QA: #12"
	paths := map[string]*createOptions{
		"flag path": {title: "T", status: "done", body: body, release: "release/v1.0.0", dryRun: true},
		"from-file path": {
			fromFile:   "unused.yaml",
			parsedFile: &issueFromFile{Title: "T", Status: "done", Body: body},
			release:    "release/v1.0.0",
			dryRun:     true,
		},
	}

	for name, opts := range paths {
		t.Run(name, func(t *testing.T) {
			cfg := idpfDefaultStatusCfg("")
			cfg.CheckboxGateMarkers = []string{"→ QA: #N"}
			cmd := newCreateCommand()
			out := new(bytes.Buffer)
			cmd.SetOut(out)

			if err := runCreateWithDeps(cmd, opts, cfg, newMockCreateClient(), "o", "r"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			output := out.String()
			banner := strings.Index(output, "Dry run: no issue will be created.")
			waiver := strings.Index(output, "1 unchecked AC line(s) accepted as gates:")
			if banner < 0 || waiver < 0 {
				t.Fatalf("expected both the banner and the waiver report, got: %q", output)
			}
			if waiver < banner {
				t.Errorf("expected the waiver report after the dry-run banner, got: %q", output)
			}
			if n := strings.Count(output, "accepted as gates"); n != 1 {
				t.Errorf("expected the waiver report exactly once, got %d in: %q", n, output)
			}
		})
	}
}

// ============================================================================
// #1107: create applies the done and in_review rules when they are renamed
// ============================================================================

// idpfRemappedStatusCfg maps done and in_review to board option names the rules
// do not know by themselves.
func idpfRemappedStatusCfg() *config.Config {
	cfg := idpfDefaultStatusCfg("")
	cfg.Fields["status"].Values["done"] = "Shipped"
	cfg.Fields["status"].Values["in_review"] = "Under test"
	cfg.Fields["status"].Values["ready"] = "Up Next"
	cfg.Fields["status"].Values["in_progress"] = "Doing Now"
	cfg.CheckboxGateMarkers = []string{"→ QA: #N"}
	return cfg
}

// remappedCreatePaths builds the same create for the flag and --from-file paths.
var remappedCreatePaths = map[string]func(status, body, branch string) *createOptions{
	"flag path": func(status, body, branch string) *createOptions {
		return &createOptions{title: "T", status: status, body: body, release: branch}
	},
	"from-file path": func(status, body, branch string) *createOptions {
		return &createOptions{
			fromFile:   "unused.yaml",
			parsedFile: &issueFromFile{Title: "T", Status: status, Body: body},
			release:    branch,
		}
	},
}

// assertRemappedCreateRefused runs one create on both paths and expects a
// refusal containing wantErr, with no issue created.
func assertRemappedCreateRefused(t *testing.T, status, body, branch, wantErr string) {
	t.Helper()
	for pathName, newOpts := range remappedCreatePaths {
		t.Run(pathName, func(t *testing.T) {
			mock := newMockCreateClient()

			err := runCreateWithDeps(newCreateCommand(), newOpts(status, body, branch), idpfRemappedStatusCfg(), mock, "o", "r")

			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Errorf("expected error containing %q, got: %v", wantErr, err)
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d create call(s)", mock.createCalls)
			}
		})
	}
}

// assertRemappedCreateReportsGates runs one create on both paths and expects the
// gate marker line to be accepted and reported.
func assertRemappedCreateReportsGates(t *testing.T, status string) {
	t.Helper()
	const body = "- [x] built\n- [ ] manual check → QA: #12"
	for pathName, newOpts := range remappedCreatePaths {
		t.Run(pathName, func(t *testing.T) {
			mock := newMockCreateClient()
			cmd := newCreateCommand()
			out := new(bytes.Buffer)
			cmd.SetOut(out)

			err := runCreateWithDeps(cmd, newOpts(status, body, "release/v1.0.0"), idpfRemappedStatusCfg(), mock, "o", "r")

			if err != nil {
				t.Fatalf("expected the gate marker line to be waived, got: %v", err)
			}
			if mock.createCalls != 1 {
				t.Errorf("expected one create call, got %d", mock.createCalls)
			}
			want := "1 unchecked AC line(s) accepted as gates:\n    manual check → QA: #12\n"
			if !strings.Contains(out.String(), want) {
				t.Errorf("expected %q in output, got: %q", want, out.String())
			}
		})
	}
}

func TestRunCreate_IDPFRemappedDoneRefusesEmptyBody(t *testing.T) {
	assertRemappedCreateRefused(t, "done", "  \n", "release/v1.0.0",
		"cannot create issue with status 'Shipped' without body content")
}

func TestRunCreate_IDPFRemappedDoneRefusesUncheckedBox(t *testing.T) {
	assertRemappedCreateRefused(t, "done", "- [ ] two\n- [ ] ok → QA: #12", "release/v1.0.0",
		"cannot create issue as 'Shipped' with 1 unchecked checkbox(es)")
}

// The suggested command names the workflow status, which the config resolves; a
// board option name can hold spaces.
func TestRunCreate_IDPFRemappedDoneRefusesMissingBranch(t *testing.T) {
	assertRemappedCreateRefused(t, "done", "b", "",
		"cannot create issue with status 'Shipped' without --branch flag\nUse: gh pmu create --status done --branch")
}

func TestRunCreate_IDPFRemappedDoneReportsGateMarkerLines(t *testing.T) {
	assertRemappedCreateReportsGates(t, "done")
}

func TestRunCreate_IDPFRemappedInReviewRefusesEmptyBody(t *testing.T) {
	assertRemappedCreateRefused(t, "in_review", "  \n", "release/v1.0.0",
		"cannot create issue with status 'Under test' without body content")
}

func TestRunCreate_IDPFRemappedInReviewRefusesUncheckedBox(t *testing.T) {
	assertRemappedCreateRefused(t, "in_review", "- [ ] two\n- [ ] ok → QA: #12", "release/v1.0.0",
		"cannot create issue as 'Under test' with 1 unchecked checkbox(es)")
}

func TestRunCreate_IDPFRemappedInReviewRefusesMissingBranch(t *testing.T) {
	assertRemappedCreateRefused(t, "in_review", "b", "",
		"cannot create issue with status 'Under test' without --branch flag\nUse: gh pmu create --status in_review --branch")
}

func TestRunCreate_IDPFRemappedInReviewReportsGateMarkerLines(t *testing.T) {
	assertRemappedCreateReportsGates(t, "in_review")
}

// #1109: the branch rule reads a renamed ready and in_progress through the
// config mapping, whether the status is given as the workflow status or as the
// board option.
func TestRunCreate_IDPFRemappedReadyRefusesMissingBranch(t *testing.T) {
	for _, status := range []string{"ready", "Up Next"} {
		t.Run(status, func(t *testing.T) {
			assertRemappedCreateRefused(t, status, "b", "",
				"cannot create issue with status 'Up Next' without --branch flag\nUse: gh pmu create --status ready --branch")
		})
	}
}

func TestRunCreate_IDPFRemappedInProgressRefusesMissingBranch(t *testing.T) {
	for _, status := range []string{"in_progress", "Doing Now"} {
		t.Run(status, func(t *testing.T) {
			assertRemappedCreateRefused(t, status, "b", "",
				"cannot create issue with status 'Doing Now' without --branch flag\nUse: gh pmu create --status in_progress --branch")
		})
	}
}

// assertRemappedCreateAccepted runs one create on both paths and expects one
// issue to be created with the board option written as its status.
func assertRemappedCreateAccepted(t *testing.T, cfg *config.Config, status, branch, wantStatus string) {
	t.Helper()
	for pathName, newOpts := range remappedCreatePaths {
		t.Run(pathName, func(t *testing.T) {
			mock := newMockCreateClient()

			err := runCreateWithDeps(newCreateCommand(), newOpts(status, "b", branch), cfg, mock, "o", "r")

			if err != nil {
				t.Fatalf("expected the create to be accepted, got: %v", err)
			}
			var written string
			for _, c := range mock.setFieldCalls {
				if c.fieldName == "Status" {
					written = c.value
				}
			}
			if mock.createCalls != 1 || written != wantStatus {
				t.Errorf("expected one create with status %q, got %d create(s) with status %q", wantStatus, mock.createCalls, written)
			}
		})
	}
}

func TestRunCreate_IDPFRemappedReadyAcceptsBranch(t *testing.T) {
	assertRemappedCreateAccepted(t, idpfRemappedStatusCfg(), "ready", "release/v1.0.0", "Up Next")
}

func TestRunCreate_IDPFRemappedInProgressAcceptsBranch(t *testing.T) {
	assertRemappedCreateAccepted(t, idpfRemappedStatusCfg(), "in_progress", "release/v1.0.0", "Doing Now")
}

// A board with fewer columns maps ready to the backlog option, which is not
// leaving backlog.
func TestRunCreate_IDPFReadySharingBacklogOptionNeedsNoBranch(t *testing.T) {
	cfg := idpfRemappedStatusCfg()
	cfg.Fields["status"].Values["ready"] = "Backlog"

	assertRemappedCreateAccepted(t, cfg, "ready", "", "Backlog")
}

// A board with fewer columns maps in_review to the in_progress option. The
// refusal still suggests in_review, the status whose rules it applies.
func TestValidateCreateOptions_SharedReviewOptionSuggestsInReview(t *testing.T) {
	cfg := idpfRemappedStatusCfg()
	cfg.Fields["status"].Values["in_review"] = "Doing Now"

	err := validateCreateOptions(cfg, "Doing Now", "body", "")

	if err == nil || !strings.Contains(err.Error(), "--status in_review --branch") {
		t.Errorf("expected the refusal to suggest in_review, got: %v", err)
	}
}

// With no mapping the suggestion keeps the name as given, because the board
// write matches case, and quotes it so the shell reads one argument.
func TestValidateCreateOptions_SuggestedStatusWithSpaceIsQuoted(t *testing.T) {
	for _, status := range []string{"In Progress", "In Review"} {
		t.Run(status, func(t *testing.T) {
			err := validateCreateOptions(&config.Config{}, status, "body", "")

			want := `--status "` + status + `" --branch`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("expected error containing %q, got: %v", want, err)
			}
		})
	}
}

// #1111: --branch current takes the name from a tracker title, which other
// users can write.
func TestRunCreateWithDeps_DryRunStripsControlCharsFromBranch(t *testing.T) {
	mock := newMockCreateClient()
	mock.issuesByLabel = []api.Issue{{Number: 9, Title: "Branch: " + hostileTitle}}
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	cmd := newCreateCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &createOptions{title: "Test", release: "current", dryRun: true}
	if err := runCreateWithDeps(cmd, opts, cfg, mock, "owner", "repo"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "  Branch:     "+hostileTitleStripped+" (Branch field)\n")
}

// create reports the new issue with fmt.Printf, so its output is read from
// os.Stdout.
func TestRunCreateWithDeps_CreatedLineStripsControlCharsFromTitle(t *testing.T) {
	mock := newMockCreateClient()
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatalf("failed to create capture file: %v", err)
	}
	defer func() { _ = file.Close() }()
	oldStdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = oldStdout }()

	runErr := runCreateWithDeps(newCreateCommand(), &createOptions{title: hostileTitle}, cfg, mock, "owner", "repo")

	os.Stdout = oldStdout
	if runErr != nil {
		t.Fatalf("unexpected error: %v", runErr)
	}
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatalf("failed to read capture file: %v", err)
	}
	assertStrippedOutput(t, string(out), "Created issue #42: "+hostileTitleStripped+"\n")
}

func TestRunCreateWithDeps_DryRunStripsControlCharsFromProjectTitle(t *testing.T) {
	mock := newMockCreateClient()
	mock.project.Title = "Board " + hostileTitle
	cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
	cmd := newCreateCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	if err := runCreateWithDeps(cmd, &createOptions{title: "Test", dryRun: true}, cfg, mock, "owner", "repo"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertStrippedOutput(t, buf.String(), "  Project:    Board "+hostileTitleStripped+" (test-org #1)\n")
}

// The dry run's Title line takes its text from --title or the --from-file
// document.
func TestRunCreateWithDeps_DryRunStripsControlCharsFromTitle(t *testing.T) {
	data, err := json.Marshal(issueFromFile{Title: hostileTitle})
	if err != nil {
		t.Fatalf("failed to marshal the issue file: %v", err)
	}
	file := filepath.Join(t.TempDir(), "issue.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatalf("failed to write the issue file: %v", err)
	}
	cases := map[string]*createOptions{
		"--title":     {title: hostileTitle, dryRun: true},
		"--from-file": {fromFile: file, dryRun: true},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{Project: config.Project{Owner: "test-org", Number: 1}}
			cmd := newCreateCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			if err := runCreateWithDeps(cmd, opts, cfg, newMockCreateClient(), "owner", "repo"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			assertStrippedOutput(t, buf.String(), "  Title:      "+hostileTitleStripped+"\n")
		})
	}
}

// #1113: create reports the gate lines of a body the caller may have taken from
// elsewhere, on a real run and on a dry run.
func TestRunCreate_GateWaiverReportStripsControlChars(t *testing.T) {
	for pathName, newOpts := range remappedCreatePaths {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s dryRun=%t", pathName, dryRun), func(t *testing.T) {
				cmd := newCreateCommand()
				out := new(bytes.Buffer)
				cmd.SetOut(out)
				opts := newOpts("done", "- [ ] "+hostileTitle+" → QA: #12", "release/v1.0.0")
				opts.dryRun = dryRun

				err := runCreateWithDeps(cmd, opts, idpfRemappedStatusCfg(), newMockCreateClient(), "o", "r")

				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				assertStrippedOutput(t, out.String(), "\n    "+hostileTitleStripped+" → QA: #12\n")
			})
		}
	}
}

// #1113: with no mapping, the suggested --status value is used as given, and
// the board write matches case.
func TestRunCreate_IDPFUnmappedStatusSuggestionIsWritable(t *testing.T) {
	suggestion := regexp.MustCompile(`--status (?:"([^"]*)"|(\S+)) --branch`)
	for _, status := range []string{"Ready", "Done", "DONE", "In_review", "In progress", "In Review"} {
		t.Run(status, func(t *testing.T) {
			cfg := &config.Config{Framework: "IDPF", Project: config.Project{Owner: "o", Number: 1}}

			err := runCreateWithDeps(newCreateCommand(), &createOptions{title: "T", body: "b", status: status}, cfg, newMockCreateClient(), "o", "r")

			if err == nil {
				t.Fatal("expected a missing branch to be refused")
			}
			m := suggestion.FindStringSubmatch(err.Error())
			if m == nil {
				t.Fatalf("no suggested --status value in: %v", err)
			}
			assertRemappedCreateAccepted(t, cfg, m[1]+m[2], "release/v1.0.0", status)
		})
	}
}

// A YAML issue form describes the fields of a web form, so its source is not an
// issue body (#1157).
func TestRunCreate_IssueFormTemplateIsNotPostedAsBody(t *testing.T) {
	const form = "name: Bug\nbody:\n  - type: textarea\n"
	cases := []struct {
		name     string
		template string
		file     string // the candidate the error names
		prepare  func(t *testing.T, dir string)
	}{
		{"yml found by name", "bug", "bug.yml", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.yml", form)
		}},
		{"yaml found by name", "bug", "bug.yaml", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.yaml", form)
		}},
		{"named with its extension", "bug.yml", "bug.yml", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.yml", form)
		}},
		{"extension in capitals", "bug.YAML", "bug.YAML", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/bug.YAML", form)
		}},
		{"markdown name linked to a form", "bug", "bug.md", func(t *testing.T, dir string) {
			writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/form.yml", form)
			symlinkAt(t, dir, "form.yml", ".github/ISSUE_TEMPLATE/bug.md")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.prepare(t, dir)
			chdirTemp(t, dir)
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)
			mock := newMockCreateClient()

			err := createFromTemplate(t, mock, "repo", tc.template)

			file := filepath.Join(".github", "ISSUE_TEMPLATE", tc.file)
			if err == nil || !strings.Contains(err.Error(), "cannot use local template "+file) ||
				!strings.Contains(err.Error(), "issue form") {
				t.Fatalf("expected %s to be refused as an issue form, got %v (body %q)", file, err, mock.lastBody)
			}
			if len(fake.paths) != 0 || mock.createCalls != 0 {
				t.Errorf("expected no request and no issue, got %v and %d", fake.paths, mock.createCalls)
			}
		})
	}
}

// Frontmatter ends at a second ---. Without one there is none to strip, and
// dropping the lines after the first would leave nothing (#1157).
func TestExtractTemplateBody_UnterminatedFrontmatterIsKeptWhole(t *testing.T) {
	cases := map[string]string{
		"no closing line":     "---\nname: Bug\n\n## Description",
		"thematic break only": "---\n## Description\n",
		"CRLF line endings":   "---\r\nname: Bug\r\n## Description\r\n",
		"first line only":     "---",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if got := extractTemplateBody(content); got != content {
				t.Errorf("extractTemplateBody(%q) = %q, want the content unchanged", content, got)
			}
		})
	}
}

// A name ending in .md is already the file name, so the repository is asked for
// that file (#1157).
func TestLoadIssueTemplate_MarkdownFileNameIsRequestedAsIs(t *testing.T) {
	for _, name := range []string{"bug.md", "bug.MD"} {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t, t.TempDir())
			fake := &fakeTemplateClient{content: "remote body"}
			stubTemplateClient(t, fake)

			if _, err := loadIssueTemplate("owner", "repo", name, true); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			want := []string{"repos/owner/repo/contents/.github/ISSUE_TEMPLATE/" + name}
			if !reflect.DeepEqual(fake.paths, want) {
				t.Errorf("requested %v, want %v", fake.paths, want)
			}
		})
	}
}

// Locally a name ending in .md has to mean the same file as it does in the
// repository, whatever else has a longer name (#1157).
func TestLoadIssueTemplate_MarkdownFileNameResolvesThatLocalFile(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"beside a longer .md name", map[string]string{"bug.md": "named file", "bug.md.md": "other"}, "named file"},
		{"only longer names exist", map[string]string{"bug.md.md": "other", "bug.md.yml": "other"}, "remote body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for file, content := range tc.files {
				writeFileAt(t, dir, ".github/ISSUE_TEMPLATE/"+file, content)
			}
			chdirTemp(t, dir)
			stubTemplateClient(t, &fakeTemplateClient{content: "remote body"})

			content, err := loadIssueTemplate("owner", "repo", "bug.md", true)

			if err != nil || content != tc.want {
				t.Fatalf("content = %q, err = %v, want %q", content, err, tc.want)
			}
		})
	}
}

// A misspelled key would otherwise create the issue without that metadata and
// say nothing (#1157).
func TestRunCreate_FromFileUnknownKeyIsReported(t *testing.T) {
	cases := []struct {
		name, file, content string
		wantKeys            []string
	}{
		{"YAML", "issue.yaml", "title: T\nlabel:\n  - bug\n", []string{"label"}},
		{"YAML names every unknown key", "issue.yml", "title: T\nlabel: bug\nassignee: me\n", []string{"label", "assignee"}},
		{"JSON", "issue.json", `{"title": "T", "assignee": "me"}`, []string{"assignee"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, tc.file, tc.content)
			mock := newMockCreateClient()
			cfg := &config.Config{Project: config.Project{Owner: "owner", Number: 1}}

			err := runCreateWithDeps(newCreateCommand(), &createOptions{fromFile: filepath.Join(dir, tc.file)}, cfg, mock, "owner", "repo")

			if err == nil {
				t.Fatalf("expected an error naming %v, got none", tc.wantKeys)
			}
			for _, key := range tc.wantKeys {
				if !regexp.MustCompile(`field "?` + key + `\b`).MatchString(err.Error()) {
					t.Errorf("expected the error to name the key %q, got: %v", key, err)
				}
			}
			if mock.createCalls != 0 {
				t.Errorf("expected no issue to be created, got %d", mock.createCalls)
			}
		})
	}
}

// Rejecting unknown keys must not change what else a file may hold.
func TestParseIssueFromFile_EmptyYAMLFileHasNoFields(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "comment only": "# nothing yet\n"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, "issue.yaml", content)

			data, err := parseIssueFromFile(filepath.Join(dir, "issue.yaml"))

			if err != nil || !reflect.DeepEqual(*data, issueFromFile{}) {
				t.Fatalf("data = %+v, err = %v, want no fields and no error", data, err)
			}
		})
	}
}

func TestParseIssueFromFile_DataAfterJSONValueIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeFileAt(t, dir, "issue.json", `{"title": "T"} {"labels": ["bug"]}`)

	if _, err := parseIssueFromFile(filepath.Join(dir, "issue.json")); err == nil {
		t.Fatal("expected data after the JSON value to be refused")
	}
}

// Only one document of an issue file is used, so keys in a later one would be
// dropped unread (#1157).
func TestParseIssueFromFile_ContentInASecondYAMLDocumentIsRefused(t *testing.T) {
	cases := map[string]string{
		"second document":      "title: T\n---\nlabel: bug\n",
		"after an empty one":   "title: T\n---\n---\nlabels: [bug]\n",
		"unreadable after one": "title: T\n---\n\tlabel: [\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, "issue.yaml", content)

			if data, err := parseIssueFromFile(filepath.Join(dir, "issue.yaml")); err == nil {
				t.Fatalf("expected the file to be refused, got %+v", data)
			}
		})
	}
}

func TestParseIssueFromFile_DocumentMarkersWithoutContentAreAccepted(t *testing.T) {
	cases := map[string]string{
		"leading marker":  "---\ntitle: T\n",
		"trailing marker": "title: T\n---\n",
		"end marker":      "title: T\n...\n",
		"trailing note":   "title: T\n---\n# nothing more\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFileAt(t, dir, "issue.yaml", content)

			data, err := parseIssueFromFile(filepath.Join(dir, "issue.yaml"))

			if err != nil || data.Title != "T" {
				t.Fatalf("data = %+v, err = %v, want the title T", data, err)
			}
		})
	}
}

// Some editors start a file with a byte order mark, which is not part of the
// opening --- (#1157).
func TestExtractTemplateBody_FrontmatterAfterByteOrderMarkIsStripped(t *testing.T) {
	got := extractTemplateBody("\ufeff---\nname: Bug\n---\n## Description")

	if got != "## Description" {
		t.Errorf("extractTemplateBody = %q, want the body without the frontmatter", got)
	}
}

// Only .md templates are fetched, so a form named by its file is refused for
// what it is, not reported as not found (#1157).
func TestLoadIssueTemplate_IssueFormFileNameIsRefusedWithoutLocalFile(t *testing.T) {
	for _, name := range []string{"bug.yml", "bug.yaml"} {
		t.Run(name, func(t *testing.T) {
			chdirTemp(t, t.TempDir())
			fake := &fakeTemplateClient{err: restError(404, "Not Found")}
			stubTemplateClient(t, fake)

			_, err := loadIssueTemplate("owner", "repo", name, true)

			if err == nil || !strings.Contains(err.Error(), "issue form") {
				t.Fatalf("expected %s to be refused as an issue form, got %v", name, err)
			}
			if len(fake.paths) != 0 {
				t.Errorf("expected no REST request, got %v", fake.paths)
			}
		})
	}
}

// ============================================================================
// #1162: the config-mapped branch field
// ============================================================================

// mappedBranchCreateCfg maps the branch field to field.
func mappedBranchCreateCfg(field string) *config.Config {
	cfg := projectOverrideCfg()
	cfg.Fields = map[string]config.Field{"branch": {Field: field}}
	return cfg
}

func TestRunCreateWithDeps_BranchWritesGoToMappedField(t *testing.T) {
	// The second mapping differs from the board's name only in case.
	for _, mapping := range []string{"Target Line", "target line"} {
		t.Run(mapping, func(t *testing.T) {
			client := newMockCreateClient()
			client.projectFields = append(client.projectFields, api.ProjectField{ID: "TARGET_FIELD", Name: "Target Line", DataType: "TEXT"})
			cmd := NewRootCommand()
			cmd.SetOut(new(bytes.Buffer))

			err := runCreateWithDeps(cmd, &createOptions{title: "T", release: "release/v1"}, mappedBranchCreateCfg(mapping), client, "owner", "repo")

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := []createSetFieldCall{{fieldName: "Target Line", value: "release/v1"}}
			if !reflect.DeepEqual(client.setFieldCalls, want) {
				t.Errorf("field writes = %+v, want %+v", client.setFieldCalls, want)
			}
		})
	}
}

// A board without the mapped field is refused before the issue exists, as move
// refuses it: a branch write failing afterwards would leave an issue behind, and
// a re-run would create a second one.
func TestRunCreateWithDeps_MissingMappedBranchFieldRefusesBeforeCreating(t *testing.T) {
	for name, opts := range map[string]createOptions{
		"configured board": {title: "T", release: "release/v1"},
		"--project board":  {title: "T", release: "release/v1", project: "other-org/7"},
		"from-file":        {fromFile: "issue.yml", parsedFile: &issueFromFile{Title: "T"}, release: "release/v1"},
		"--dry-run":        {title: "T", release: "release/v1", dryRun: true},
	} {
		t.Run(name, func(t *testing.T) {
			client := newMockCreateClient()
			cmd := NewRootCommand()
			out := new(bytes.Buffer)
			cmd.SetOut(out)

			err := runCreateWithDeps(cmd, &opts, mappedBranchCreateCfg("Target Line"), client, "owner", "repo")

			want := `--branch: no field named "Target Line" in the project`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("want an error containing %q, got: %v", want, err)
			}
			if client.createCalls != 0 || len(client.setFieldCalls) != 0 {
				t.Errorf("want nothing created or written, got %d issue(s) and writes %+v", client.createCalls, client.setFieldCalls)
			}
			if out.Len() != 0 {
				t.Errorf("want no preview, got %q", out.String())
			}
		})
	}
}

// The default mapping is refused too, as move refuses it, when the board has
// neither Branch nor the legacy Release.
func TestRunCreateWithDeps_DefaultBranchMappingOnBoardWithoutBranchFieldRefuses(t *testing.T) {
	client := newMockCreateClient()
	client.projectFields = boardWithTextFields(nil)
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T", release: "release/v1", project: "other-org/7"}, mappedBranchCreateCfg("Branch"), client, "owner", "repo")

	want := `--branch: no field named "Branch" in the project`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("want an error containing %q, got: %v", want, err)
	}
	if client.createCalls != 0 || len(client.setFieldCalls) != 0 {
		t.Errorf("want nothing created or written, got %d issue(s) and writes %+v", client.createCalls, client.setFieldCalls)
	}
}

// Without --branch there is no branch write, so the missing field refuses nothing.
func TestRunCreateWithDeps_MissingMappedBranchFieldAllowsCreateWithoutBranch(t *testing.T) {
	client := newMockCreateClient()
	cmd := NewRootCommand()
	cmd.SetOut(new(bytes.Buffer))

	err := runCreateWithDeps(cmd, &createOptions{title: "T"}, mappedBranchCreateCfg("Target Line"), client, "owner", "repo")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.createCalls != 1 {
		t.Errorf("createCalls = %d, want 1", client.createCalls)
	}
}

func TestRunCreateWithDeps_UnmappedBranchUsesBranchOrLegacyRelease(t *testing.T) {
	for _, board := range unmappedBranchBoards {
		t.Run(board.name, func(t *testing.T) {
			client := newMockCreateClient()
			client.projectFields = boardWithTextFields(board.fields)
			cmd := NewRootCommand()
			cmd.SetOut(new(bytes.Buffer))

			err := runCreateWithDeps(cmd, &createOptions{title: "T", release: "release/v1"}, projectOverrideCfg(), client, "owner", "repo")

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := []createSetFieldCall{{fieldName: board.want, value: "release/v1"}}
			if !reflect.DeepEqual(client.setFieldCalls, want) {
				t.Errorf("field writes = %+v, want %+v", client.setFieldCalls, want)
			}
		})
	}
}

func TestRunCreateWithDeps_DefaultBranchMappingUsesLegacyReleaseOnOverrideBoard(t *testing.T) {
	for _, mapping := range []string{"Branch", "branch"} {
		t.Run(mapping, func(t *testing.T) {
			client := newMockCreateClient()
			client.projectFields = boardWithTextFields([]string{"Release"})
			cmd := NewRootCommand()
			cmd.SetOut(new(bytes.Buffer))

			err := runCreateWithDeps(cmd, &createOptions{title: "T", release: "release/v1", project: "other-org/7"}, mappedBranchCreateCfg(mapping), client, "owner", "repo")

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := []createSetFieldCall{{fieldName: "Release", value: "release/v1"}}
			if !reflect.DeepEqual(client.setFieldCalls, want) {
				t.Errorf("field writes = %+v, want %+v", client.setFieldCalls, want)
			}
		})
	}
}

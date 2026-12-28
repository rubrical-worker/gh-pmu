package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// mockBoardClient implements boardClient for testing
type mockBoardClient struct {
	project       *api.Project
	boardItems    []api.BoardItem
	issues        []api.Issue
	issuesByState map[string][]api.Issue // state -> results (for dual-call tests)
	fieldsByID    map[string][]api.FieldValue
	unknownIDs    map[string]bool // issues whose membership cannot be determined
	nonMemberIDs  map[string]bool // issues with no item in the project

	// Call tracking
	searchCalls                 []api.SearchFilters
	getBoardItemsForBoardCalled bool
	// boardItemsFilter is the filter of the last GetProjectItemsForBoard call.
	boardItemsFilter *api.BoardItemsFilter

	// Error injection
	getProjectErr      error
	getBoardItemsErr   error
	searchIssuesErr    error
	getFieldsForIssues error
}

func newMockBoardClient() *mockBoardClient {
	return &mockBoardClient{
		project: &api.Project{
			ID:    "proj-1",
			Title: "Test Project",
			URL:   "https://github.com/orgs/test/projects/1",
		},
		boardItems: []api.BoardItem{},
	}
}

func (m *mockBoardClient) GetProject(owner string, number int) (*api.Project, error) {
	if m.getProjectErr != nil {
		return nil, m.getProjectErr
	}
	return m.project, nil
}

func (m *mockBoardClient) GetProjectItemsForBoard(projectID string, filter *api.BoardItemsFilter) ([]api.BoardItem, error) {
	m.getBoardItemsForBoardCalled = true
	m.boardItemsFilter = filter
	if m.getBoardItemsErr != nil {
		return nil, m.getBoardItemsErr
	}
	return m.boardItems, nil
}

func (m *mockBoardClient) SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error) {
	m.searchCalls = append(m.searchCalls, filters)
	if m.searchIssuesErr != nil {
		return nil, m.searchIssuesErr
	}
	if m.issuesByState != nil {
		if results, ok := m.issuesByState[filters.State]; ok {
			return results, nil
		}
	}
	return m.issues, nil
}

func (m *mockBoardClient) GetProjectFieldsForIssues(projectID string, issueIDs []string) (map[string][]api.FieldValue, error) {
	if m.getFieldsForIssues != nil {
		return nil, m.getFieldsForIssues
	}
	return mockFieldLookup(m.fieldsByID, m.nonMemberIDs, m.unknownIDs, issueIDs)
}

// ============================================================================
// runBoardWithDeps Tests
// ============================================================================

func TestRunBoardWithDeps_Success(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "Test Issue 1", Status: "Backlog"},
		{Number: 2, Title: "Test Issue 2", Status: "In Progress"},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"in_progress": "In Progress",
				},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Backlog") {
		t.Error("expected Backlog in output")
	}
}

func TestRunBoardWithDeps_GetProjectError(t *testing.T) {
	mock := newMockBoardClient()
	mock.getProjectErr = errors.New("project not found")

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newBoardCommand()
	opts := &boardOptions{}
	err := runBoardWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get project") {
		t.Errorf("expected 'failed to get project' error, got: %v", err)
	}
}

func TestRunBoardWithDeps_GetProjectItemsError(t *testing.T) {
	mock := newMockBoardClient()
	mock.getBoardItemsErr = errors.New("API error")

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newBoardCommand()
	opts := &boardOptions{}
	err := runBoardWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get project items") {
		t.Errorf("expected 'failed to get project items' error, got: %v", err)
	}
}

func TestRunBoardWithDeps_WithStatusFilter(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "Backlog Issue", Status: "Backlog"},
		{Number: 2, Title: "In Progress Issue", Status: "In Progress"},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"in_progress": "In Progress",
				},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{status: "backlog"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	// Should only show Backlog column
	if !strings.Contains(output, "Backlog") {
		t.Error("expected Backlog in output")
	}
}

func TestRunBoardWithDeps_InvalidStateErrors(t *testing.T) {
	// #868 finding 1b: an invalid --state must fail loudly rather than silently
	// producing an empty board.
	mock := newMockBoardClient()
	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{state: "bogus"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err == nil {
		t.Fatal("expected error for invalid --state, got nil")
	}
	if !strings.Contains(err.Error(), "state") {
		t.Errorf("expected error to mention 'state', got: %v", err)
	}
}

func TestRunBoardWithDeps_SurfacesUnrecognizedStatus(t *testing.T) {
	// #868 finding 1a: items whose status is not a configured column must not be
	// silently dropped from output.
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "Backlog Issue", Status: "Backlog"},
		{Number: 3, Title: "Weird Issue", Status: "Weird Status"},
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

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{noBorder: true}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Weird Status") {
		t.Errorf("expected unrecognized status 'Weird Status' to be surfaced, got: %s", output)
	}
	if !strings.Contains(output, "#3") {
		t.Errorf("expected unrecognized-status issue #3 to appear, got: %s", output)
	}
}

func TestRunBoardWithDeps_WithPriorityFilter(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "P1 Issue", Status: "Backlog", Priority: "P1"},
		{Number: 2, Title: "P2 Issue", Status: "Backlog", Priority: "P2"},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
			"priority": {
				Field:  "Priority",
				Values: map[string]string{"p1": "P1", "p2": "P2"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{priority: "p1"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "P1 Issue") {
		t.Error("expected P1 Issue in output")
	}
	if strings.Contains(output, "P2 Issue") {
		t.Error("P2 Issue should be filtered out")
	}
}

func TestRunBoardWithDeps_JSONOutput(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 42, Title: "JSON Test Issue", Status: "Backlog"},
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

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{json: true}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, `"number": 42`) {
		t.Error("expected issue number in JSON output")
	}
	if !strings.Contains(output, `"status": "Backlog"`) {
		t.Error("expected status in JSON output")
	}
}

func TestRunBoardWithDeps_EmptyProject(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	// Should show empty columns
	if !strings.Contains(output, "(empty)") && !strings.Contains(output, "Backlog (0)") {
		t.Error("expected empty indicator in output")
	}
}

// An item whose field values were truncated may show an empty Status or
// Priority; the board must say so rather than present it as unset (#934).
func TestRunBoardWithDeps_WarnsOnTruncatedFieldValues(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 7, Title: "Many fields", Status: "Backlog", FieldValuesTruncated: true},
		{Number: 8, Title: "Few fields", Status: "Backlog"},
	}

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
		},
	}

	cmd := newBoardCommand()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	if err := runBoardWithDeps(cmd, &boardOptions{}, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	warning := errOut.String()
	if !strings.Contains(warning, "#7") || !strings.Contains(strings.ToLower(warning), "truncated") {
		t.Errorf("expected a truncation warning naming #7 on stderr, got: %q", warning)
	}
	if strings.Contains(warning, "#8") {
		t.Errorf("warning should not name #8, got: %q", warning)
	}
	if strings.Contains(out.String(), "truncated") {
		t.Errorf("warning belongs on stderr, not stdout")
	}
}

func TestNewBoardCommand(t *testing.T) {
	cmd := newBoardCommand()

	// Verify command basics
	if cmd.Use != "board" {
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
		{"status", "s"},
		{"priority", "p"},
		{"state", ""},
		{"limit", "n"},
		{"no-border", ""},
		{"json", ""},
		{"repo", "R"},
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

func TestGetStatusColumns_FromConfig(t *testing.T) {
	cfg := &config.Config{
		Fields: map[string]config.Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"in_progress": "In progress",
					"done":        "Done",
				},
			},
		},
	}

	columns := getStatusColumns(cfg)

	// Should have 3 columns
	if len(columns) != 3 {
		t.Errorf("expected 3 columns, got %d", len(columns))
	}

	// Verify order follows preferredOrder
	expectedOrder := []string{"backlog", "in_progress", "done"}
	for i, expected := range expectedOrder {
		if i >= len(columns) {
			break
		}
		if columns[i].alias != expected {
			t.Errorf("column %d: expected alias %q, got %q", i, expected, columns[i].alias)
		}
	}
}

// Column order, and the JSON order that follows it, must not depend on map
// iteration (#1159).
func TestGetStatusColumns_SameOrderOnEveryRun(t *testing.T) {
	cfg := &config.Config{
		Fields: map[string]config.Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":  "Backlog",
					"done":     "Done",
					"wont_do":  "Won't do",
					"triage":   "Triage",
					"blocked":  "Blocked",
					"parked":   "Parked",
					"qa":       "QA",
					"archived": "Archived",
				},
			},
		},
	}
	// The preferred statuses first, then the others sorted by alias.
	const want = "backlog,done,archived,blocked,parked,qa,triage,wont_do"

	for run := 1; run <= 50; run++ {
		var aliases []string
		for _, col := range getStatusColumns(cfg) {
			aliases = append(aliases, col.alias)
		}
		if got := strings.Join(aliases, ","); got != want {
			t.Fatalf("run %d: column order = %s, want %s", run, got, want)
		}
	}
}

func TestGetStatusColumns_Fallback(t *testing.T) {
	cfg := &config.Config{
		Fields: map[string]config.Field{},
	}

	columns := getStatusColumns(cfg)

	// Should have default fallback columns
	if len(columns) == 0 {
		t.Error("expected fallback columns, got none")
	}

	// Check that backlog is first
	if columns[0].alias != "backlog" {
		t.Errorf("expected first column to be 'backlog', got %q", columns[0].alias)
	}
}

func TestGroupBoardItemsByStatus(t *testing.T) {
	columns := []statusColumn{
		{alias: "backlog", value: "Backlog"},
		{alias: "done", value: "Done"},
	}

	items := []api.BoardItem{
		{Number: 1, Title: "Issue 1", Status: "Backlog"},
		{Number: 2, Title: "Issue 2", Status: "Done"},
		{Number: 3, Title: "Issue 3", Status: "Backlog"},
	}

	grouped := groupBoardItemsByStatus(items, columns)

	if len(grouped["Backlog"]) != 2 {
		t.Errorf("expected 2 items in Backlog, got %d", len(grouped["Backlog"]))
	}

	if len(grouped["Done"]) != 1 {
		t.Errorf("expected 1 item in Done, got %d", len(grouped["Done"]))
	}
}

func TestGroupBoardItemsByStatus_EmptyStatus(t *testing.T) {
	columns := []statusColumn{
		{alias: "backlog", value: "Backlog"},
	}

	items := []api.BoardItem{
		{Number: 1, Title: "Issue 1", Status: ""}, // empty status goes to "(none)"
		{Number: 2, Title: "Issue 2", Status: "Backlog"},
	}

	grouped := groupBoardItemsByStatus(items, columns)

	if len(grouped["Backlog"]) != 1 {
		t.Errorf("expected 1 item in Backlog, got %d", len(grouped["Backlog"]))
	}

	if len(grouped["(none)"]) != 1 {
		t.Errorf("expected 1 item in (none), got %d", len(grouped["(none)"]))
	}
}

func TestTruncateString(t *testing.T) {
	tests := []struct {
		input    string
		maxLen   int
		expected string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"this is a long string", 10, "this is..."},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"", 5, ""},
	}

	for _, tt := range tests {
		result := truncateString(tt.input, tt.maxLen)
		if result != tt.expected {
			t.Errorf("truncateString(%q, %d) = %q, want %q", tt.input, tt.maxLen, result, tt.expected)
		}
	}
}

func TestTruncateString_Runes(t *testing.T) {
	// #868 finding 1c: truncation must count runes, not bytes, so multi-byte
	// UTF-8 titles are not sliced mid-rune.
	tests := []struct {
		name     string
		input    string
		maxLen   int
		expected string
	}{
		{"multibyte under limit unchanged", "café", 10, "café"},
		{"multibyte exactly at limit", "café", 4, "café"},
		{"multibyte truncated by rune", "café latte here", 8, "café ..."},
		{"cjk under limit unchanged", "日本語", 6, "日本語"},
		{"cjk truncated by width", "日本語のテスト", 5, "日..."},
		{"cjk not split at an odd limit", "日本語のテスト", 8, "日本..."},
		{"cjk with no room for the ellipsis", "日本語", 3, "日"},
		{"flag counted as two columns", "🇺🇸🇫🇷", 3, "🇺🇸"},
		{"flags under limit unchanged", "🇺🇸🇫🇷", 4, "🇺🇸🇫🇷"},
		{"flags truncated whole", strings.Repeat("🇺🇸", 10), 10, "🇺🇸🇺🇸🇺🇸..."},
		// U+FE0F asks for the emoji picture of a one-column symbol.
		{"emoji selector counted as two columns", "\u26a0\ufe0f\U0001f6e0\ufe0f", 3, "\u26a0\ufe0f"},
		{"emoji selector under limit unchanged", "\u26a0\ufe0f\u2764\ufe0f", 4, "\u26a0\ufe0f\u2764\ufe0f"},
		{"emoji selector truncated whole", strings.Repeat("\u26a0\ufe0f", 10), 10, strings.Repeat("\u26a0\ufe0f", 3) + "..."},
		{"keycap counted as two columns", "1\ufe0f\u20e32\ufe0f\u20e3", 3, "1\ufe0f\u20e3"},
		{"skin tone counted as two columns", "\u261d\U0001f3fd\u261d\U0001f3fd", 3, "\u261d\U0001f3fd"},
		{"symbol without a selector stays one column", "\u26a0\u26a0\u26a0\u26a0", 4, "\u26a0\u26a0\u26a0\u26a0"},
		{"text selector stays one column", strings.Repeat("\u26a0\ufe0e", 4), 4, strings.Repeat("\u26a0\ufe0e", 4)},
		// A rune that a terminal draws in its own column counts, although it is
		// part of the character before or after it.
		{"katakana voiced mark under limit unchanged", strings.Repeat("\uff83\uff9e", 2), 4, strings.Repeat("\uff83\uff9e", 2)},
		{"katakana voiced mark truncated whole", strings.Repeat("\uff83\uff9e", 10), 10, strings.Repeat("\uff83\uff9e", 3) + "..."},
		{"katakana semi-voiced mark counted", strings.Repeat("\uff8a\uff9f", 2), 3, "\uff8a\uff9f"},
		{"Thai sara am counted", strings.Repeat("\u0e01\u0e33", 4), 5, "\u0e01\u0e33..."},
		{"Lao sara am counted", strings.Repeat("\u0e81\u0eb3", 4), 5, "\u0e81\u0eb3..."},
		{"Bengali vowel sign counted", strings.Repeat("\u0995\u09be", 4), 5, "\u0995\u09be..."},
		{"every spacing mark of a character counted", strings.Repeat("\u0915\u093e\u0903", 3), 8, "\u0915\u093e\u0903..."},
		{"prepended letter counted", strings.Repeat("\u0d4e\u0d15", 4), 5, "\u0d4e\u0d15..."},
		{"digit after a prepended sign counted", strings.Repeat("\u0600\u0661", 4), 5, "\u0600\u0661..."},
		// A decomposed Hangul syllable's vowel and final take no column.
		{"decomposed Hangul under limit unchanged", strings.Repeat("\u1112\u1161\u11ab", 2), 4, strings.Repeat("\u1112\u1161\u11ab", 2)},
		{"Hangul syllable with a final jamo unchanged", strings.Repeat("\ud55c\u11ab", 2), 4, strings.Repeat("\ud55c\u11ab", 2)},
		// A joined emoji is one picture, its parts are not added up.
		{"joined emoji stays two columns", strings.Repeat("\U0001f642\u200d\u2194\ufe0f", 2), 4, strings.Repeat("\U0001f642\u200d\u2194\ufe0f", 2)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := truncateString(tt.input, tt.maxLen)
			if result != tt.expected {
				t.Errorf("truncateString(%q, %d) = %q, want %q", tt.input, tt.maxLen, result, tt.expected)
			}
		})
	}
}

func TestOutputBoardSimple(t *testing.T) {
	columns := []statusColumn{
		{alias: "backlog", value: "Backlog"},
		{alias: "done", value: "Done"},
	}

	grouped := map[string][]api.BoardItem{
		"Backlog": {
			{Number: 1, Title: "Test Issue", Status: "Backlog"},
		},
		"Done": {},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := outputBoardSimple(cmd, grouped, columns, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()

	// Check that headers are present
	if !strings.Contains(output, "## Backlog (1)") {
		t.Error("expected Backlog header with count")
	}

	if !strings.Contains(output, "## Done (0)") {
		t.Error("expected Done header with count")
	}

	// Check that issue is listed
	if !strings.Contains(output, "#1 Test Issue") {
		t.Error("expected issue #1 in output")
	}

	// Check that empty column shows (empty)
	if !strings.Contains(output, "(empty)") {
		t.Error("expected (empty) for Done column")
	}
}

func TestOutputBoardJSON(t *testing.T) {
	columns := []statusColumn{
		{alias: "backlog", value: "Backlog"},
	}

	grouped := map[string][]api.BoardItem{
		"Backlog": {
			{Number: 42, Title: "JSON Test", Status: "Backlog", Priority: "P1"},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := outputBoardJSON(cmd, grouped, columns, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()

	// Check JSON structure
	if !strings.Contains(output, `"status": "Backlog"`) {
		t.Error("expected status in JSON")
	}

	if !strings.Contains(output, `"number": 42`) {
		t.Error("expected issue number in JSON")
	}

	if !strings.Contains(output, `"title": "JSON Test"`) {
		t.Error("expected issue title in JSON")
	}

	if !strings.Contains(output, `"priority": "P1"`) {
		t.Error("expected priority in JSON")
	}
}

func TestOutputBoardBox(t *testing.T) {
	columns := []statusColumn{
		{alias: "backlog", value: "Backlog"},
	}

	grouped := map[string][]api.BoardItem{
		"Backlog": {
			{Number: 1, Title: "Box Test", Status: "Backlog"},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	err := outputBoardBox(cmd, grouped, columns, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()

	// Check box characters are present
	if !strings.Contains(output, "┌") {
		t.Error("expected top-left corner")
	}

	if !strings.Contains(output, "┐") {
		t.Error("expected top-right corner")
	}

	if !strings.Contains(output, "└") {
		t.Error("expected bottom-left corner")
	}

	if !strings.Contains(output, "┘") {
		t.Error("expected bottom-right corner")
	}

	// Check content
	if !strings.Contains(output, "Backlog") {
		t.Error("expected Backlog header")
	}

	if !strings.Contains(output, "#1") {
		t.Error("expected issue #1")
	}
}

// ============================================================================
// Search API Optimization Tests
// ============================================================================

func TestRunBoardWithDeps_UsesSearchAPIWhenRepoConfigured(t *testing.T) {
	mock := newMockBoardClient()
	// Set up issues for Search API path
	mock.issues = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Search Issue", State: "OPEN"},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Backlog"},
			{Field: "Priority", Value: "P1"},
		},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	// state defaults to "open", so Search API should be used
	opts := &boardOptions{state: "open"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Search Issue") {
		t.Error("expected Search Issue in output from Search API path")
	}
}

func TestRunBoardWithDeps_StateAll_UsesDualSearchCalls(t *testing.T) {
	mock := newMockBoardClient()
	mock.issuesByState = map[string][]api.Issue{
		"open": {
			{ID: "issue-1", Number: 1, Title: "Open Issue", State: "OPEN", Repository: api.Repository{Owner: "test-org", Name: "test-repo"}},
		},
		"closed": {
			{ID: "issue-2", Number: 2, Title: "Closed Issue", State: "CLOSED", Repository: api.Repository{Owner: "test-org", Name: "test-repo"}},
		},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {{Field: "Status", Value: "Backlog"}, {Field: "Priority", Value: "P1"}},
		"issue-2": {{Field: "Status", Value: "Done"}, {Field: "Priority", Value: "P2"}},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog", "done": "Done"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{state: "all"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should use dual search calls, NOT GetProjectItemsForBoard
	if mock.getBoardItemsForBoardCalled {
		t.Error("Expected dual SearchRepositoryIssues calls, but GetProjectItemsForBoard was called")
	}
	if len(mock.searchCalls) != 2 {
		t.Fatalf("Expected 2 SearchRepositoryIssues calls, got %d", len(mock.searchCalls))
	}

	states := map[string]bool{}
	for _, call := range mock.searchCalls {
		states[call.State] = true
	}
	if !states["open"] || !states["closed"] {
		t.Errorf("Expected calls for 'open' and 'closed' states, got: %v", mock.searchCalls)
	}

	output := buf.String()
	if !strings.Contains(output, "Open Issue") {
		t.Errorf("Expected 'Open Issue' in output, got: %s", output)
	}
	if !strings.Contains(output, "Closed Issue") {
		t.Errorf("Expected 'Closed Issue' in output, got: %s", output)
	}
}

func TestRunBoardWithDeps_StateAll_NoRepoFilter_FallsBack(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "Fallback Issue", Status: "Backlog", State: "OPEN"},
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

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	opts := &boardOptions{state: "all"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Without repo, should fall back to GetProjectItemsForBoard
	if !mock.getBoardItemsForBoardCalled {
		t.Error("Expected GetProjectItemsForBoard when no repo filter is set")
	}
	if len(mock.searchCalls) != 0 {
		t.Errorf("Expected no search calls, got %d", len(mock.searchCalls))
	}
}

func TestRunBoardWithDeps_StateFilterInFallbackPath(t *testing.T) {
	mock := newMockBoardClient()
	// No repo configured - forces fallback path
	mock.boardItems = []api.BoardItem{
		{Number: 1, Title: "Open Issue", Status: "Backlog", State: "OPEN"},
		{Number: 2, Title: "Closed Issue", Status: "Backlog", State: "CLOSED"},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{}, // No repo - forces fallback
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	// state=open in fallback path should filter client-side
	opts := &boardOptions{state: "open"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Open Issue") {
		t.Error("expected Open Issue in output")
	}
	if strings.Contains(output, "Closed Issue") {
		t.Error("Closed Issue should be filtered out when state=open")
	}
}

// mixedCaseStates lists --state values in other letter cases, with the states
// each one must select.
var mixedCaseStates = []struct {
	state      string
	wantStates []string
}{
	{"Open", []string{"open"}},
	{"OPEN", []string{"open"}},
	{"Closed", []string{"closed"}},
	{"cLOSED", []string{"closed"}},
	{"All", []string{"open", "closed"}},
	{"ALL", []string{"open", "closed"}},
}

// assertBoardShowsStates fails unless the output holds exactly the issues of
// the wanted states.
func assertBoardShowsStates(t *testing.T, output string, wantStates []string) {
	t.Helper()
	for state, title := range map[string]string{"open": "Open Issue", "closed": "Closed Issue"} {
		want := slices.Contains(wantStates, state)
		if got := strings.Contains(output, title); got != want {
			t.Errorf("%q shown = %v, want %v; output:\n%s", title, got, want, output)
		}
	}
}

func TestRunBoardWithDeps_StateIgnoresCaseInSearchPath(t *testing.T) {
	for _, tt := range mixedCaseStates {
		t.Run(tt.state, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.issuesByState = map[string][]api.Issue{
				"open":   {membershipIssue("issue-1", 1, "Open Issue")},
				"closed": {membershipIssue("issue-2", 2, "Closed Issue")},
			}
			mock.fieldsByID = map[string][]api.FieldValue{
				"issue-1": {{Field: "Status", Value: "Backlog"}},
				"issue-2": {{Field: "Status", Value: "Backlog"}},
			}

			cmd := newBoardCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			err := runBoardWithDeps(cmd, &boardOptions{state: tt.state, noBorder: true}, membershipConfig(), mock)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			var searched []string
			for _, call := range mock.searchCalls {
				searched = append(searched, call.State)
			}
			if !slices.Equal(searched, tt.wantStates) {
				t.Errorf("searched states = %q, want %q", searched, tt.wantStates)
			}
			assertBoardShowsStates(t, buf.String(), tt.wantStates)
		})
	}
}

func TestRunBoardWithDeps_StateIgnoresCaseInFallbackPath(t *testing.T) {
	for _, tt := range mixedCaseStates {
		t.Run(tt.state, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.boardItems = []api.BoardItem{
				{Number: 1, Title: "Open Issue", Status: "Backlog", State: "OPEN"},
				{Number: 2, Title: "Closed Issue", Status: "Backlog", State: "CLOSED"},
			}
			cfg := membershipConfig()
			cfg.Repositories = nil // no repository: the full project scan

			cmd := newBoardCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			err := runBoardWithDeps(cmd, &boardOptions{state: tt.state, noBorder: true}, cfg, mock)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !mock.getBoardItemsForBoardCalled {
				t.Error("expected GetProjectItemsForBoard when no repository is set")
			}
			assertBoardShowsStates(t, buf.String(), tt.wantStates)
		})
	}
}

func TestRunBoardWithDeps_SearchAPIError(t *testing.T) {
	mock := newMockBoardClient()
	mock.searchIssuesErr = errors.New("search API error")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}

	cmd := newBoardCommand()
	opts := &boardOptions{state: "open"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to search issues") {
		t.Errorf("expected 'failed to search issues' error, got: %v", err)
	}
}

func TestRunBoardWithDeps_EnrichError(t *testing.T) {
	mock := newMockBoardClient()
	mock.issues = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Test", State: "OPEN"},
	}
	mock.getFieldsForIssues = errors.New("enrich error")

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
	}

	cmd := newBoardCommand()
	opts := &boardOptions{state: "open"}
	err := runBoardWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to enrich issues") {
		t.Errorf("expected 'failed to enrich issues' error, got: %v", err)
	}
}

func TestFilterBoardItemsByState(t *testing.T) {
	items := []api.BoardItem{
		{Number: 1, Title: "Open 1", State: "OPEN"},
		{Number: 2, Title: "Closed 1", State: "CLOSED"},
		{Number: 3, Title: "Open 2", State: "OPEN"},
	}

	tests := []struct {
		state         string
		expectedCount int
	}{
		{"open", 2},
		{"OPEN", 2},
		{"closed", 1},
		{"CLOSED", 1},
	}

	for _, tt := range tests {
		filtered := filterBoardItemsByState(items, tt.state)
		if len(filtered) != tt.expectedCount {
			t.Errorf("filterBoardItemsByState(state=%q): got %d items, want %d", tt.state, len(filtered), tt.expectedCount)
		}
	}
}

func TestEnrichIssuesToBoardItems(t *testing.T) {
	mock := newMockBoardClient()
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "In Progress"},
			{Field: "Priority", Value: "P0"},
		},
		"issue-2": {
			{Field: "Status", Value: "Done"},
		},
	}

	issues := []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Issue One", State: "OPEN"},
		{ID: "issue-2", Number: 2, Title: "Issue Two", State: "CLOSED"},
	}

	items, _, err := enrichIssuesToBoardItems(mock, "proj-1", issues, "test-org/test-repo", "Status", "Priority")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}

	// Check first item
	if items[0].Number != 1 {
		t.Errorf("item 0 number = %d, want 1", items[0].Number)
	}
	if items[0].Status != "In Progress" {
		t.Errorf("item 0 status = %q, want 'In Progress'", items[0].Status)
	}
	if items[0].Priority != "P0" {
		t.Errorf("item 0 priority = %q, want 'P0'", items[0].Priority)
	}
	if items[0].Repository != "test-org/test-repo" {
		t.Errorf("item 0 repository = %q, want 'test-org/test-repo'", items[0].Repository)
	}

	// Check second item
	if items[1].Status != "Done" {
		t.Errorf("item 1 status = %q, want 'Done'", items[1].Status)
	}
	if items[1].Priority != "" {
		t.Errorf("item 1 priority = %q, want empty", items[1].Priority)
	}
}

// mappedFieldsBoardConfig maps status and priority to board fields named
// Workflow and Urgency (#1027).
func mappedFieldsBoardConfig() *config.Config {
	return &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
		Fields: map[string]config.Field{
			"status":   {Field: "Workflow", Values: map[string]string{"backlog": "Backlog", "done": "Done"}},
			"priority": {Field: "Urgency", Values: map[string]string{"p1": "P1"}},
		},
	}
}

// Without a repository the board reads items through GetProjectItemsForBoard,
// which must be told the configured field names.
func TestRunBoardWithDeps_FallbackPassesConfiguredFieldNames(t *testing.T) {
	mock := newMockBoardClient()
	mock.boardItems = []api.BoardItem{{Number: 1, Title: "Fallback Issue", Status: "Backlog", State: "OPEN"}}

	cmd := newBoardCommand()
	cmd.SetOut(new(bytes.Buffer))
	if err := runBoardWithDeps(cmd, &boardOptions{state: "open"}, mappedFieldsBoardConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	filter := mock.boardItemsFilter
	if filter == nil {
		t.Fatal("GetProjectItemsForBoard got no filter, so it reads the default Status and Priority fields")
	}
	if filter.StatusField != "Workflow" || filter.PriorityField != "Urgency" {
		t.Errorf("filter field names = %q/%q, want the configured Workflow/Urgency", filter.StatusField, filter.PriorityField)
	}
}

// With a repository the board enriches searched issues; status and priority
// must come from the configured fields, not from fields that happen to carry
// the default names.
func TestRunBoardWithDeps_SearchPathReadsConfiguredFields(t *testing.T) {
	mock := newMockBoardClient()
	mock.issues = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Mapped Issue", State: "OPEN"},
		{ID: "issue-2", Number: 2, Title: "Decoy Issue", State: "OPEN"},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Done"}, {Field: "Priority", Value: "P3"},
			{Field: "Workflow", Value: "Backlog"}, {Field: "Urgency", Value: "P1"},
		},
		"issue-2": {
			{Field: "Status", Value: "Backlog"}, {Field: "Priority", Value: "P1"},
			{Field: "Workflow", Value: "Done"}, {Field: "Urgency", Value: "P3"},
		},
	}
	cfg := mappedFieldsBoardConfig()
	cfg.Repositories = []string{"test-org/test-repo"}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &boardOptions{state: "open", status: "backlog", priority: "p1"}
	if err := runBoardWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Mapped Issue") {
		t.Errorf("the issue whose Workflow is Backlog and Urgency is P1 should be shown, got: %s", output)
	}
	if strings.Contains(output, "Decoy Issue") {
		t.Errorf("the issue matching only through its default-named fields should not be shown, got: %s", output)
	}
}

// --state all takes the dual-call branch, which must read the configured
// fields too.
func TestRunBoardWithDeps_StateAllReadsConfiguredFields(t *testing.T) {
	mock := newMockBoardClient()
	mock.issuesByState = map[string][]api.Issue{
		"open":   {{ID: "issue-1", Number: 1, Title: "Mapped Open", State: "OPEN"}},
		"closed": {{ID: "issue-2", Number: 2, Title: "Decoy Closed", State: "CLOSED"}},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Done"}, {Field: "Priority", Value: "P3"},
			{Field: "Workflow", Value: "Backlog"}, {Field: "Urgency", Value: "P1"},
		},
		"issue-2": {
			{Field: "Status", Value: "Backlog"}, {Field: "Priority", Value: "P1"},
			{Field: "Workflow", Value: "Done"}, {Field: "Urgency", Value: "P3"},
		},
	}
	cfg := mappedFieldsBoardConfig()
	cfg.Repositories = []string{"test-org/test-repo"}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	opts := &boardOptions{state: "all", status: "backlog", priority: "p1"}
	if err := runBoardWithDeps(cmd, opts, cfg, mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Mapped Open") {
		t.Errorf("the issue whose Workflow is Backlog and Urgency is P1 should be shown, got: %s", output)
	}
	if strings.Contains(output, "Decoy Closed") {
		t.Errorf("the issue matching only through its default-named fields should not be shown, got: %s", output)
	}
}

func TestEnrichIssuesToBoardItems_ReadsNamedFields(t *testing.T) {
	mock := newMockBoardClient()
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Stale"}, {Field: "Priority", Value: "Old"},
			{Field: "Workflow", Value: "In Progress"}, {Field: "Urgency", Value: "P0"},
		},
	}
	issues := []api.Issue{{ID: "issue-1", Number: 1, Title: "Issue One", State: "OPEN"}}

	items, _, err := enrichIssuesToBoardItems(mock, "proj-1", issues, "test-org/test-repo", "Workflow", "Urgency")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].Status != "In Progress" {
		t.Errorf("status = %q, want the Workflow field's value In Progress", items[0].Status)
	}
	if items[0].Priority != "P0" {
		t.Errorf("priority = %q, want the Urgency field's value P0", items[0].Priority)
	}
}

func TestEnrichIssuesToBoardItems_EmptyInput(t *testing.T) {
	mock := newMockBoardClient()

	items, _, err := enrichIssuesToBoardItems(mock, "proj-1", []api.Issue{}, "test-org/test-repo", "Status", "Priority")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if items != nil {
		t.Errorf("expected nil for empty input, got %v", items)
	}
}

// ============================================================================
// --repo Flag Tests
// ============================================================================

func TestRunBoardWithDeps_RepoFlagOverridesConfig(t *testing.T) {
	mock := newMockBoardClient()
	// Set up issues for Search API path
	mock.issues = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "Repo Flag Issue", State: "OPEN"},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Backlog"},
		},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/config-repo"}, // Config repo
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	// Use --repo flag to override config
	opts := &boardOptions{
		repo:  "other-org/other-repo",
		state: "open",
	}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Repo Flag Issue") {
		t.Error("expected Repo Flag Issue in output")
	}
}

func TestRunBoardWithDeps_RepoFlagInvalidFormat(t *testing.T) {
	mock := newMockBoardClient()

	cfg := &config.Config{
		Project: config.Project{Owner: "test-org", Number: 1},
	}

	cmd := newBoardCommand()
	opts := &boardOptions{
		repo: "invalid-format", // Missing owner/repo format
	}
	err := runBoardWithDeps(cmd, opts, cfg, mock)

	if err == nil {
		t.Fatal("expected error for invalid repo format, got nil")
	}
	if !strings.Contains(err.Error(), "invalid --repo format") {
		t.Errorf("expected 'invalid --repo format' error, got: %v", err)
	}
}

func TestRunBoardWithDeps_RepoFlagWithNoConfigRepo(t *testing.T) {
	mock := newMockBoardClient()
	// Set up issues for Search API path
	mock.issues = []api.Issue{
		{ID: "issue-1", Number: 1, Title: "No Config Repo Issue", State: "OPEN"},
	}
	mock.fieldsByID = map[string][]api.FieldValue{
		"issue-1": {
			{Field: "Status", Value: "Backlog"},
		},
	}

	cfg := &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{}, // No repo in config
		Fields: map[string]config.Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{"backlog": "Backlog"},
			},
		},
	}

	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	// Use --repo flag when no config repo exists
	opts := &boardOptions{
		repo:  "flag-org/flag-repo",
		state: "open",
	}
	err := runBoardWithDeps(cmd, opts, cfg, mock)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "No Config Repo Issue") {
		t.Error("expected No Config Repo Issue in output")
	}
}

func TestSafeFdToInt(t *testing.T) {
	tests := []struct {
		name string
		fd   uintptr
		want int
		ok   bool
	}{
		{"zero", 0, 0, true},
		{"normal fd", 1, 1, true},
		{"typical fd", 42, 42, true},
		{"max safe value", uintptr(math.MaxInt), math.MaxInt, true},
		{"overflow", uintptr(math.MaxInt) + 1, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := safeFdToInt(tt.fd)
			if ok != tt.ok {
				t.Errorf("safeFdToInt(%d) ok = %v, want %v", tt.fd, ok, tt.ok)
			}
			if ok && got != tt.want {
				t.Errorf("safeFdToInt(%d) = %d, want %d", tt.fd, got, tt.want)
			}
		})
	}
}

// ============================================================================
// Project membership (#1091)
// ============================================================================

// membershipIssue is a search result for the membership tests.
func membershipIssue(id string, number int, title string) api.Issue {
	return api.Issue{ID: id, Number: number, Title: title, State: "OPEN", Repository: api.Repository{Owner: "test-org", Name: "test-repo"}}
}

// membershipConfig configures a repository, which selects the search path.
func membershipConfig() *config.Config {
	return &config.Config{
		Project:      config.Project{Owner: "test-org", Number: 1},
		Repositories: []string{"test-org/test-repo"},
		Fields: map[string]config.Field{
			"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
		},
	}
}

func TestRunBoardWithDeps_UnknownMembershipIsKeptAndWarned(t *testing.T) {
	for _, state := range []string{"open", "all"} {
		t.Run(state, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.issuesByState = map[string][]api.Issue{
				"open": {membershipIssue("issue-7", 7, "Unsure")},
			}
			mock.unknownIDs = map[string]bool{"issue-7": true}

			cmd := newBoardCommand()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			err := runBoardWithDeps(cmd, &boardOptions{state: state, noBorder: true}, membershipConfig(), mock)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(out.String(), "#7 Unsure") {
				t.Errorf("expected the unknown-membership issue to stay on the board, got: %s", out.String())
			}
			if !strings.Contains(errOut.String(), "could not determine project membership for #7;") {
				t.Errorf("expected a warning naming #7, got: %q", errOut.String())
			}
		})
	}
}

func TestRunBoardWithDeps_OmitsIssuesNotOnTheProject(t *testing.T) {
	for _, state := range []string{"open", "all"} {
		t.Run(state, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.issuesByState = map[string][]api.Issue{
				"open": {
					membershipIssue("issue-1", 1, "Not on board"),
					membershipIssue("issue-2", 2, "No status"),
				},
			}
			mock.nonMemberIDs = map[string]bool{"issue-1": true}

			cmd := newBoardCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			err := runBoardWithDeps(cmd, &boardOptions{state: state, noBorder: true}, membershipConfig(), mock)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if strings.Contains(out.String(), "Not on board") {
				t.Errorf("expected the issue with no project item to be omitted, got: %s", out.String())
			}
			if !strings.Contains(out.String(), "## (none) (1)\n  #2 No status") {
				t.Errorf("expected the project item with an empty status under (none), got: %s", out.String())
			}
		})
	}
}

func TestRunBoardWithDeps_UnknownMembershipSurvivesFilters(t *testing.T) {
	tests := []struct {
		name string
		opts boardOptions
	}{
		{"status", boardOptions{status: "backlog"}},
		{"priority", boardOptions{priority: "p1"}},
		{"status and priority", boardOptions{status: "backlog", priority: "p1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.issues = []api.Issue{
				membershipIssue("issue-1", 1, "No status"),
				membershipIssue("issue-7", 7, "Unsure"),
			}
			mock.unknownIDs = map[string]bool{"issue-7": true}

			cmd := newBoardCommand()
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)

			opts := tt.opts
			opts.state, opts.noBorder = "open", true
			if err := runBoardWithDeps(cmd, &opts, membershipConfig(), mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !strings.Contains(out.String(), "## (none) (1)\n  #7 Unsure") {
				t.Errorf("expected only the unknown-membership issue under (none), got: %s", out.String())
			}
			if strings.Contains(out.String(), "#1 No status") {
				t.Errorf("expected the filters to still drop the member, got: %s", out.String())
			}
			if !strings.Contains(errOut.String(), "could not determine project membership for #7;") {
				t.Errorf("expected a warning naming #7, got: %q", errOut.String())
			}
		})
	}
}

// The warning names only issues that are in the output.
func TestRunBoardWithDeps_UnknownMembershipBeyondTheLimitIsNotNamed(t *testing.T) {
	mock := newMockBoardClient()
	mock.issues = []api.Issue{
		membershipIssue("issue-1", 1, "No status"),
		membershipIssue("issue-7", 7, "Unsure"),
	}
	mock.unknownIDs = map[string]bool{"issue-7": true}

	cmd := newBoardCommand()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)

	if err := runBoardWithDeps(cmd, &boardOptions{state: "open", noBorder: true, limit: 1}, membershipConfig(), mock); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if strings.Contains(out.String(), "#7") {
		t.Fatalf("expected #7 to be cut by the column limit, got: %s", out.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("expected no warning for an issue cut by --limit, got: %q", errOut.String())
	}
}

// #1150: --limit cuts what a column shows, not what it counts.
func TestRunBoardWithDeps_CountsEveryIssueInAColumnBeyondTheLimit(t *testing.T) {
	tests := []struct {
		name string
		opts boardOptions
		want string // the column's count as the layout writes it
	}{
		{"box", boardOptions{limit: 2}, "Backlog (3)"},
		{"simple", boardOptions{limit: 2, noBorder: true}, "## Backlog (3)\n"},
		{"json", boardOptions{limit: 2, json: true}, `"count": 3`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.boardItems = []api.BoardItem{
				{Number: 101, Title: "first", Status: "Backlog"},
				{Number: 102, Title: "second", Status: "Backlog"},
				{Number: 103, Title: "third", Status: "Backlog"},
			}
			cfg := &config.Config{
				Project: config.Project{Owner: "test-org", Number: 1},
				Fields: map[string]config.Field{
					"status": {Field: "Status", Values: map[string]string{"backlog": "Backlog"}},
				},
			}
			cmd := newBoardCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			opts := tt.opts
			if err := runBoardWithDeps(cmd, &opts, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !strings.Contains(out.String(), tt.want) {
				t.Errorf("expected the column to count all 3 issues (%q), got:\n%s", tt.want, out.String())
			}
			if !strings.Contains(out.String(), "102") || strings.Contains(out.String(), "103") {
				t.Errorf("expected --limit 2 to show #101 and #102 only, got:\n%s", out.String())
			}
		})
	}
}

// #1150: status names are read ignoring case, both by --status and when items
// are grouped into columns.
func TestRunBoardWithDeps_StatusFindsItemsInAnyCasing(t *testing.T) {
	tests := []struct {
		name   string
		status string // --status
		onItem string // the status as the board spells it
	}{
		{"board cased unlike the config", "in_progress", "In progress"},
		{"--status cased unlike both", "IN PROGRESS", "In progress"},
		{"--status naming no configured column", "on hold", "On Hold"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockBoardClient()
			mock.boardItems = []api.BoardItem{{Number: 101, Title: "found", Status: tt.onItem}}
			cfg := &config.Config{
				Project: config.Project{Owner: "test-org", Number: 1},
				Fields: map[string]config.Field{
					"status": {Field: "Status", Values: map[string]string{"in_progress": "In Progress"}},
				},
			}
			cmd := newBoardCommand()
			var out bytes.Buffer
			cmd.SetOut(&out)

			if err := runBoardWithDeps(cmd, &boardOptions{status: tt.status, noBorder: true}, cfg, mock); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if !strings.Contains(out.String(), "(1)\n  #101 found\n") {
				t.Errorf("expected the column to hold #101, got:\n%s", out.String())
			}
		})
	}
}

// ============================================================================
// Terminal control character stripping (#1101)
// ============================================================================

// printBoard returns what layout prints for a single column holding items.
func printBoard(t *testing.T, layout func(*cobra.Command, map[string][]api.BoardItem, []statusColumn) error, items ...api.BoardItem) string {
	t.Helper()
	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)

	columns := []statusColumn{{alias: "backlog", value: "Backlog"}}
	if err := layout(cmd, map[string][]api.BoardItem{"Backlog": items}, columns); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return buf.String()
}

func boxLayout(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn) error {
	return outputBoardBox(cmd, grouped, columns, 10)
}

func simpleLayout(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn) error {
	return outputBoardSimple(cmd, grouped, columns, 10)
}

func jsonLayout(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn) error {
	return outputBoardJSON(cmd, grouped, columns, 10)
}

func TestOutputBoardSimple_StripsControlCharactersFromTitles(t *testing.T) {
	output := printBoard(t, simpleLayout, api.BoardItem{Number: 1, Title: hostileText})

	assertNoControlChars(t, output)
	if want := "  #1 " + strippedHostileText + "\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

func TestOutputBoardBox_StripsControlCharactersFromTitles(t *testing.T) {
	output := printBoard(t, boxLayout, api.BoardItem{Number: 1, Title: hostileText})

	assertNoControlChars(t, output)
	if want := "#1 " + strippedHostileText[:10]; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// Control characters take no column, so the box truncates and pads what is left
// once they are gone: a title that fits without them is shown whole, and every
// line stays as wide as the border.
func TestOutputBoardBox_TruncatesAndPadsTheStrippedTitle(t *testing.T) {
	output := printBoard(t, boxLayout,
		api.BoardItem{Number: 1, Title: strings.Repeat("\x1b", 40) + "real title"},
		api.BoardItem{Number: 2, Title: "\x1b\u009b\x7fshort"},
	)

	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	width := utf8.RuneCountInString(lines[0])
	for _, line := range lines {
		if got := utf8.RuneCountInString(line); got != width {
			t.Errorf("line is %d runes wide, the border is %d: %q", got, width, line)
		}
	}
	for _, want := range []string{"│ #1 real title ", "│ #2 short "} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in the output: %q", want, output)
		}
	}
}

func TestOutputBoardJSON_LeavesControlCharactersInTitles(t *testing.T) {
	output := printBoard(t, jsonLayout, api.BoardItem{Number: 1, Title: jsonHostileText})

	var got []struct {
		Issues []struct {
			Title string `json:"title"`
		} `json:"issues"`
	}
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(got) != 1 || len(got[0].Issues) != 1 {
		t.Fatalf("expected one column holding one issue: %s", output)
	}
	if title := got[0].Issues[0].Title; title != jsonHostileText {
		t.Errorf("--json should keep the title as is, got %q, want %q", title, jsonHostileText)
	}
}

// #1115: a column header for a status the config does not name is the board's
// own option name, which project admins can write.
func TestOutputBoard_StripsControlCharsFromColumnHeaders(t *testing.T) {
	layouts := map[string]func(*cobra.Command, map[string][]api.BoardItem, []statusColumn) error{
		"bordered": boxLayout,
		"simple":   simpleLayout,
	}
	for name, layout := range layouts {
		t.Run(name, func(t *testing.T) {
			// The leading ESCs would use up the header's width if it were
			// truncated before they were stripped.
			status := strings.Repeat("\x1b", 40) + hostileTitle
			cmd := newBoardCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)
			grouped := map[string][]api.BoardItem{status: {{Number: 1, Title: "title"}}}

			if err := layout(cmd, grouped, []statusColumn{{alias: status, value: status}}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			output := buf.String()
			assertNoControlChars(t, output)
			if want := hostileTitleStripped + " (1)"; !strings.Contains(output, want) {
				t.Errorf("expected %q in the output: %q", want, output)
			}
		})
	}
}

// #1115: stripping is for the column layouts only; --json keeps the values.
func TestOutputBoardJSON_LeavesControlCharactersInStatusAndPriority(t *testing.T) {
	cmd := newBoardCommand()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	grouped := map[string][]api.BoardItem{jsonHostileText: {{Number: 1, Title: "title", Priority: jsonHostileText}}}

	if err := jsonLayout(cmd, grouped, []statusColumn{{alias: jsonHostileText, value: jsonHostileText}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var got []struct {
		Status string `json:"status"`
		Issues []struct {
			Priority string `json:"priority"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(got) != 1 || len(got[0].Issues) != 1 {
		t.Fatalf("expected one column holding one issue: %s", buf.String())
	}
	if got[0].Status != jsonHostileText {
		t.Errorf("--json should keep the status as is, got %q, want %q", got[0].Status, jsonHostileText)
	}
	if got[0].Issues[0].Priority != jsonHostileText {
		t.Errorf("--json should keep the priority as is, got %q, want %q", got[0].Issues[0].Priority, jsonHostileText)
	}
}

// boardLines returns the lines of a one-column box, 30 columns inside its
// borders, holding the given header and rows. Each is written with its padding,
// so every line takes the 32 columns of the borders.
func boardLines(header string, rows ...string) string {
	rule := strings.Repeat("─", 30)
	lines := []string{"┌" + rule + "┐", "│" + header + "│", "├" + rule + "┤"}
	for _, row := range rows {
		lines = append(lines, "│"+row+"│")
	}
	return strings.Join(append(lines, "└"+rule+"┘"), "\n") + "\n"
}

// #1160: a CJK character or an emoji takes two columns, so box rows are cut and
// padded by display width, not rune count.
func TestOutputBoardBox_KeepsRowsAsWideAsTheBordersWithWideTitles(t *testing.T) {
	output := printBoard(t, boxLayout,
		api.BoardItem{Number: 1, Title: "漢字🚀"},
		api.BoardItem{Number: 2, Title: strings.Repeat("漢", 40)},
		api.BoardItem{Number: 10, Title: strings.Repeat("漢", 40)},
		api.BoardItem{Number: 3, Title: "a\tb"},
		api.BoardItem{Number: 4, Title: "🇺🇸"},
		api.BoardItem{Number: 5, Title: "\u26a0\ufe0f1\ufe0f\u20e3"},
		api.BoardItem{Number: 6, Title: strings.Repeat("\uff83\uff9e", 40)},
	)

	want := boardLines(" Backlog (7)"+strings.Repeat(" ", 18),
		" #1 漢字🚀"+strings.Repeat(" ", 20),
		" #2 "+strings.Repeat("漢", 11)+"... ",
		// One column short: the next character would take two.
		" #10 "+strings.Repeat("漢", 10)+"...  ",
		" #3 a b"+strings.Repeat(" ", 23),
		" #4 🇺🇸"+strings.Repeat(" ", 24),
		" #5 \u26a0\ufe0f1\ufe0f\u20e3"+strings.Repeat(" ", 22),
		" #6 "+strings.Repeat("\uff83\uff9e", 11)+"... ",
	)
	if output != want {
		t.Errorf("got:\n%s\nwant:\n%s", output, want)
	}
}

func TestOutputBoardBox_KeepsTheHeaderAsWideAsTheBordersWithWideStatuses(t *testing.T) {
	tests := []struct{ name, status, header string }{
		{"within the limit", "進行中", " 進行中 (0)" + strings.Repeat(" ", 19)},
		{"over the limit", strings.Repeat("漢", 20), " " + strings.Repeat("漢", 12) + "...  "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newBoardCommand()
			var buf bytes.Buffer
			cmd.SetOut(&buf)

			err := boxLayout(cmd, nil, []statusColumn{{alias: tt.status, value: tt.status}})

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, want := buf.String(), boardLines(tt.header); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// The box-drawing borders are counted one column each, so an ambiguous-width
// character is too, even where the locale would make it two.
func TestOutputBoardBox_CountsAmbiguousWidthAsOneInAnEastAsianLocale(t *testing.T) {
	eastAsian := runewidth.DefaultCondition.EastAsianWidth
	runewidth.DefaultCondition.EastAsianWidth = true
	t.Cleanup(func() { runewidth.DefaultCondition.EastAsianWidth = eastAsian })

	output := printBoard(t, boxLayout, api.BoardItem{Number: 1, Title: "é±α"})

	want := boardLines(" Backlog (1)"+strings.Repeat(" ", 18), " #1 é±α"+strings.Repeat(" ", 23))
	if output != want {
		t.Errorf("got:\n%s\nwant:\n%s", output, want)
	}
}

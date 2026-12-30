package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

func TestNewHistoryCommand(t *testing.T) {
	cmd := newHistoryCommand()

	if cmd.Use != "history <path> [path...]" {
		t.Errorf("unexpected Use: %s", cmd.Use)
	}

	if cmd.Short == "" {
		t.Error("expected Short description")
	}
}

func TestHistoryCommand_HasFlags(t *testing.T) {
	cmd := newHistoryCommand()

	tests := []struct {
		flagName     string
		defaultValue string
	}{
		{"since", ""},
		{"limit", "50"},
		{"output", "false"},
		{"force", "false"},
		{"json", "false"},
		{"compact", "false"},
		{"browser", "false"},
		{"files", "false"},
	}

	for _, tt := range tests {
		t.Run(tt.flagName, func(t *testing.T) {
			flag := cmd.Flags().Lookup(tt.flagName)
			if flag == nil {
				t.Errorf("expected flag --%s to exist", tt.flagName)
				return
			}
			if flag.DefValue != tt.defaultValue {
				t.Errorf("expected default %s, got %s", tt.defaultValue, flag.DefValue)
			}
		})
	}
}

func TestInferChangeType(t *testing.T) {
	tests := []struct {
		subject  string
		expected string
	}{
		// Fix variations
		{"fix: handle empty values", "Fix"},
		{"Fix: handle empty values", "Fix"},
		{"fix(api): handle empty values", "Fix"},
		{"bug: fix null pointer", "Fix"},

		// Add variations
		{"add: new feature", "Add"},
		{"Add: new feature", "Add"},
		{"feat: implement login", "Add"},
		{"feat(auth): implement login", "Add"},
		{"feature: new dashboard", "Add"},

		// Update variations
		{"update: improve performance", "Update"},
		{"enhance: add caching", "Update"},

		// Remove variations
		{"remove: deprecated function", "Remove"},
		{"delete: old files", "Remove"},

		// Refactor
		{"refactor: extract method", "Refactor"},
		{"refactor(core): simplify logic", "Refactor"},

		// Docs
		{"docs: update readme", "Docs"},
		{"doc: add examples", "Docs"},

		// Test
		{"test: add unit tests", "Test"},
		{"test(api): improve coverage", "Test"},

		// Chore
		{"chore: update deps", "Chore"},
		{"build: fix makefile", "Chore"},
		{"ci: update workflow", "Chore"},

		// Unknown - fallback to Change
		{"Some random commit message", "Change"},
		{"Updated the thing", "Change"},
		{"v1.0.0 release", "Change"},
	}

	for _, tt := range tests {
		t.Run(tt.subject, func(t *testing.T) {
			result := inferChangeType(tt.subject)
			if result != tt.expected {
				t.Errorf("inferChangeType(%q) = %q, want %q", tt.subject, result, tt.expected)
			}
		})
	}
}

func TestParseCommitReferences(t *testing.T) {
	tests := []struct {
		name          string
		subject       string
		defaultOwner  string
		defaultRepo   string
		expectedCount int
		checkFirst    *IssueReference // optional: check first reference details
	}{
		{
			name:          "simple hash reference",
			subject:       "Fix bug #123",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 1,
			checkFirst: &IssueReference{
				Number: 123,
				Owner:  "owner",
				Repo:   "repo",
				Type:   "related",
				URL:    "https://github.com/owner/repo/issues/123",
			},
		},
		{
			name:          "fixes prefix",
			subject:       "fixes #456",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 1,
			checkFirst: &IssueReference{
				Number: 456,
				Owner:  "owner",
				Repo:   "repo",
				Type:   "fixes",
				URL:    "https://github.com/owner/repo/issues/456",
			},
		},
		{
			name:          "closes prefix",
			subject:       "closes #789",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 1,
			checkFirst: &IssueReference{
				Number: 789,
				Owner:  "owner",
				Repo:   "repo",
				Type:   "closes",
				URL:    "https://github.com/owner/repo/issues/789",
			},
		},
		{
			name:          "cross-repo reference",
			subject:       "See other-owner/other-repo#42",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 1,
			checkFirst: &IssueReference{
				Number: 42,
				Owner:  "other-owner",
				Repo:   "other-repo",
				Type:   "related",
				URL:    "https://github.com/other-owner/other-repo/issues/42",
			},
		},
		{
			name:          "multiple references",
			subject:       "Fix #1, closes #2, related to #3",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 3,
		},
		{
			name:          "no references",
			subject:       "Just a regular commit message",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 0,
		},
		{
			name:          "duplicate references deduplicated",
			subject:       "Fix #123, also #123 again",
			defaultOwner:  "owner",
			defaultRepo:   "repo",
			expectedCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refs := parseCommitReferences(tt.subject, tt.defaultOwner, tt.defaultRepo)

			if len(refs) != tt.expectedCount {
				t.Errorf("expected %d references, got %d", tt.expectedCount, len(refs))
				return
			}

			if tt.checkFirst != nil && len(refs) > 0 {
				got := refs[0]
				if got.Number != tt.checkFirst.Number {
					t.Errorf("Number: expected %d, got %d", tt.checkFirst.Number, got.Number)
				}
				if got.Owner != tt.checkFirst.Owner {
					t.Errorf("Owner: expected %s, got %s", tt.checkFirst.Owner, got.Owner)
				}
				if got.Repo != tt.checkFirst.Repo {
					t.Errorf("Repo: expected %s, got %s", tt.checkFirst.Repo, got.Repo)
				}
				if got.Type != tt.checkFirst.Type {
					t.Errorf("Type: expected %s, got %s", tt.checkFirst.Type, got.Type)
				}
				if got.URL != tt.checkFirst.URL {
					t.Errorf("URL: expected %s, got %s", tt.checkFirst.URL, got.URL)
				}
			}
		})
	}
}

func TestParseCommitReferences_KeywordTypeLabels(t *testing.T) {
	tests := []struct {
		keyword      string
		expectedType string
	}{
		{"fix", "fixes"},
		{"fixes", "fixes"},
		{"fixed", "fixes"},
		{"Fix", "fixes"},
		{"Fixes", "fixes"},
		{"Fixed", "fixes"},
		{"close", "closes"},
		{"closes", "closes"},
		{"closed", "closes"},
		{"Close", "closes"},
		{"Closes", "closes"},
		{"Closed", "closes"},
		{"resolve", "resolves"},
		{"resolves", "resolves"},
		{"resolved", "resolves"},
		{"Resolve", "resolves"},
		{"Resolves", "resolves"},
		{"Resolved", "resolves"},
	}

	for _, tt := range tests {
		t.Run(tt.keyword, func(t *testing.T) {
			subject := fmt.Sprintf("%s #42", tt.keyword)
			refs := parseCommitReferences(subject, "owner", "repo")
			if len(refs) == 0 {
				t.Fatalf("No references found for keyword %q", tt.keyword)
			}
			if refs[0].Type != tt.expectedType {
				t.Errorf("Keyword %q: expected type %q, got %q", tt.keyword, tt.expectedType, refs[0].Type)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	tests := []struct {
		input    string
		maxLen   int
		expected string
	}{
		{"short", 10, "short"},
		{"exactly ten", 11, "exactly ten"},
		{"this is a very long string that needs truncation", 20, "this is a very lo..."},
		{"", 10, ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := truncateString(tt.input, tt.maxLen)
			if result != tt.expected {
				t.Errorf("truncateString(%q, %d) = %q, want %q", tt.input, tt.maxLen, result, tt.expected)
			}
		})
	}
}

func TestCommitInfo_JSONMarshalling(t *testing.T) {
	commit := CommitInfo{
		Hash:       "abc1234",
		Author:     "Test Author",
		Date:       time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
		Subject:    "Fix: test commit #123",
		Body:       "This is the commit body\nwith multiple lines",
		ChangeType: "Fix",
		References: []IssueReference{
			{
				Number: 123,
				Owner:  "owner",
				Repo:   "repo",
				Type:   "related",
				URL:    "https://github.com/owner/repo/issues/123",
			},
		},
		Insertions: 10,
		Deletions:  5,
		Comments: []CommitComment{
			{
				Author: "reviewer",
				Body:   "Great change!",
				Date:   time.Date(2025, 1, 16, 14, 0, 0, 0, time.UTC),
			},
		},
		Files:     []string{"cmd/history.go", "cmd/history_test.go"},
		FileCount: 2,
	}

	data, err := json.Marshal(commit)
	if err != nil {
		t.Fatalf("failed to marshal CommitInfo: %v", err)
	}

	// The json tags are the wire contract for `history --json`; renaming one
	// would silently break consumers, so assert the emitted names.
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("failed to unmarshal into map: %v", err)
	}
	for _, field := range []string{
		"hash", "author", "date", "subject", "body", "change_type",
		"references", "insertions", "deletions", "comments", "files", "file_count",
	} {
		if _, ok := raw[field]; !ok {
			t.Errorf("expected emitted JSON to contain field %q, got: %s", field, data)
		}
	}

	var parsed CommitInfo
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal CommitInfo: %v", err)
	}

	if parsed.Hash != "abc1234" {
		t.Errorf("expected hash abc1234, got %s", parsed.Hash)
	}
	if parsed.Body != "This is the commit body\nwith multiple lines" {
		t.Errorf("expected body to survive marshalling, got %s", parsed.Body)
	}
	if !parsed.Date.Equal(commit.Date) {
		t.Errorf("expected date %v, got %v", commit.Date, parsed.Date)
	}
	if parsed.ChangeType != "Fix" {
		t.Errorf("expected change type Fix, got %s", parsed.ChangeType)
	}
	if len(parsed.References) != 1 {
		t.Fatalf("expected 1 reference, got %d", len(parsed.References))
	}
	if parsed.References[0].Number != 123 || parsed.References[0].Type != "related" {
		t.Errorf("expected reference #123 type 'related', got %+v", parsed.References[0])
	}
	if parsed.Insertions != 10 {
		t.Errorf("expected 10 insertions, got %d", parsed.Insertions)
	}
	if parsed.Deletions != 5 {
		t.Errorf("expected 5 deletions, got %d", parsed.Deletions)
	}
	if len(parsed.Comments) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(parsed.Comments))
	}
	if parsed.Comments[0].Author != "reviewer" || parsed.Comments[0].Body != "Great change!" {
		t.Errorf("expected comment from reviewer, got %+v", parsed.Comments[0])
	}
	if !parsed.Comments[0].Date.Equal(commit.Comments[0].Date) {
		t.Errorf("expected comment date to survive marshalling, got %v", parsed.Comments[0].Date)
	}
	if len(parsed.Files) != 2 || parsed.Files[0] != "cmd/history.go" {
		t.Errorf("expected 2 files starting with cmd/history.go, got %v", parsed.Files)
	}
	if parsed.FileCount != 2 {
		t.Errorf("expected file count 2, got %d", parsed.FileCount)
	}
}

func TestCommitInfo_JSONOmitsEmptyOptionalFields(t *testing.T) {
	// Only the non-omitempty fields should appear for a bare commit.
	commit := CommitInfo{
		Hash:       "abc1234",
		Author:     "Test Author",
		Date:       time.Date(2025, 1, 15, 10, 30, 0, 0, time.UTC),
		Subject:    "Chore: bare commit",
		ChangeType: "Chore",
	}

	data, err := json.Marshal(commit)
	if err != nil {
		t.Fatalf("failed to marshal CommitInfo: %v", err)
	}

	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("failed to unmarshal into map: %v", err)
	}

	for _, field := range []string{"body", "references", "insertions", "deletions", "comments", "files", "file_count"} {
		if _, ok := raw[field]; ok {
			t.Errorf("expected %q to be omitted when empty, got: %s", field, data)
		}
	}
	for _, field := range []string{"hash", "author", "date", "subject", "change_type"} {
		if _, ok := raw[field]; !ok {
			t.Errorf("expected required field %q to always be emitted, got: %s", field, data)
		}
	}
}

func TestRelativeTime(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name     string
		input    time.Time
		expected string
	}{
		{"just now", now, "just now"},
		{"1 minute ago", now.Add(-1 * time.Minute), "1 minute ago"},
		{"5 minutes ago", now.Add(-5 * time.Minute), "5 minutes ago"},
		{"1 hour ago", now.Add(-1 * time.Hour), "1 hour ago"},
		{"3 hours ago", now.Add(-3 * time.Hour), "3 hours ago"},
		{"1 day ago", now.Add(-24 * time.Hour), "1 day ago"},
		{"5 days ago", now.Add(-5 * 24 * time.Hour), "5 days ago"},
		{"1 week ago", now.Add(-7 * 24 * time.Hour), "1 week ago"},
		{"2 weeks ago", now.Add(-14 * 24 * time.Hour), "2 weeks ago"},
		{"1 month ago", now.Add(-30 * 24 * time.Hour), "1 month ago"},
		{"6 months ago", now.Add(-180 * 24 * time.Hour), "6 months ago"},
		{"1 year ago", now.Add(-365 * 24 * time.Hour), "1 year ago"},
		{"2 years ago", now.Add(-730 * 24 * time.Hour), "2 years ago"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := relativeTime(tt.input)
			if result != tt.expected {
				t.Errorf("relativeTime() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestIsDirectory(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		expected bool
	}{
		{"path ending with slash", "cmd/", true},
		{"path ending with backslash", "cmd\\", true},
		{"file path", "cmd/history.go", false},
		{"nonexistent path", "nonexistent/path/file.txt", false},
		{"nonexistent dir path", "nonexistent/path/", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isDirectory(tt.path)
			if result != tt.expected {
				t.Errorf("isDirectory(%q) = %v, want %v", tt.path, result, tt.expected)
			}
		})
	}
}

func TestGenerateHistoryHTML(t *testing.T) {
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Date(2025, 12, 10, 10, 0, 0, 0, time.UTC),
			Subject:    "feat: Add new feature #123",
			Body:       "This is the body",
			ChangeType: "Add",
			References: []IssueReference{
				{Number: 123, URL: "https://github.com/owner/repo/issues/123"},
			},
			Insertions: 50,
			Deletions:  10,
		},
		{
			Hash:       "def5678",
			Author:     "Another Author",
			Date:       time.Date(2025, 12, 9, 10, 0, 0, 0, time.UTC),
			Subject:    "fix: Bug fix",
			ChangeType: "Fix",
			Insertions: 5,
			Deletions:  3,
		},
	}

	html := generateHistoryHTML(commits, "cmd/test.go", "owner", "repo")

	// Check HTML structure
	if !strings.Contains(html, "<!DOCTYPE html>") {
		t.Error("expected HTML doctype")
	}
	if !strings.Contains(html, "History: cmd/test.go") {
		t.Error("expected title with path")
	}
	if !strings.Contains(html, "2 commits") {
		t.Error("expected commit count")
	}
	if !strings.Contains(html, "abc1234") {
		t.Error("expected first commit hash")
	}
	if !strings.Contains(html, "def5678") {
		t.Error("expected second commit hash")
	}
	if !strings.Contains(html, "feat: Add new feature #123") {
		t.Error("expected commit subject")
	}
	if !strings.Contains(html, "This is the body") {
		t.Error("expected commit body")
	}
	if !strings.Contains(html, "type-Add") {
		t.Error("expected Add type badge")
	}
	if !strings.Contains(html, "type-Fix") {
		t.Error("expected Fix type badge")
	}
	if !strings.Contains(html, "#123") {
		t.Error("expected issue reference")
	}
	if !strings.Contains(html, "+50") {
		t.Error("expected insertions")
	}
	if !strings.Contains(html, "-10") {
		t.Error("expected deletions")
	}
	if !strings.Contains(html, "github.com/owner/repo/commit/abc1234") {
		t.Error("expected commit URL")
	}
}

func TestGenerateHistoryHTML_EscapesHTML(t *testing.T) {
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "<script>alert('xss')</script>",
			Date:       time.Now(),
			Subject:    "feat: <b>bold</b> & special chars",
			Body:       "<div>HTML in body</div>",
			ChangeType: "Add",
		},
	}

	html := generateHistoryHTML(commits, "test.go", "owner", "repo")

	// Should escape HTML entities
	if strings.Contains(html, "<script>") {
		t.Error("HTML should be escaped - found unescaped script tag")
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Error("expected escaped script tag")
	}
	if strings.Contains(html, "<b>bold</b>") {
		t.Error("HTML should be escaped - found unescaped b tag")
	}
}

func TestParseCommitReferences_PathEscapesOwnerAndRepoInURL(t *testing.T) {
	refs := parseCommitReferences("fixes #12", `ev"il<x>`, `re"po<y>&z`)
	if len(refs) != 1 {
		t.Fatalf("expected 1 reference, got %d", len(refs))
	}

	want := "https://github.com/" + url.PathEscape(`ev"il<x>`) + "/" + url.PathEscape(`re"po<y>&z`) + "/issues/12"
	if refs[0].URL != want {
		t.Errorf("issue URL = %q, want path-escaped %q", refs[0].URL, want)
	}
}

func TestGenerateHistoryHTML_RepositoryMarkupFromConfigIsNotRendered(t *testing.T) {
	cfg := &config.Config{
		// One slash and no whitespace: parseRepoFromConfig refuses anything else.
		Repositories: []string{`ev"il<img;src=x;onerror=alert(1)>/re"po"onmouseover="x`},
	}
	owner, repo, err := parseRepoFromConfig(cfg)
	if err != nil || owner == "" || repo == "" {
		t.Fatalf("fixture repository did not parse into owner and repo: %q, %q, %v", owner, repo, err)
	}

	subject := "fix: something, fixes #12"
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Now(),
			Subject:    subject,
			ChangeType: "Fix",
			References: parseCommitReferences(subject, owner, repo),
		},
	}

	out := generateHistoryHTML(commits, "test.go", owner, repo)

	if !strings.Contains(out, `class="issue-link"`) {
		t.Fatal("expected the report to render an issue link")
	}
	for _, markup := range []string{"<img;src=x", `ev"il`, `re"po`, `onmouseover="x`} {
		if strings.Contains(out, markup) {
			t.Errorf("unescaped repository markup %q reached the HTML report", markup)
		}
	}
}

func TestGenerateHistoryHTML_EscapesIssueReferenceURLInHref(t *testing.T) {
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Now(),
			Subject:    "fix: something",
			ChangeType: "Fix",
			References: []IssueReference{
				{Number: 12, Type: "fixes", URL: `https://github.com/o/r/issues/12"><script>alert(1)</script>`},
			},
		},
	}

	out := generateHistoryHTML(commits, "test.go", "o", "r")

	if strings.Contains(out, `issues/12"><script>`) {
		t.Error("issue reference URL was written into href without HTML escaping")
	}
	if !strings.Contains(out, `href="https://github.com/o/r/issues/12&#34;&gt;&lt;script&gt;`) {
		t.Error("expected the issue reference URL HTML-escaped inside the href")
	}
}

func TestGenerateHistoryHTML_EscapesCommitURLInHrefLikeIssueURL(t *testing.T) {
	// #1046: the commit href and the issue href in one report follow the same
	// escaping rule. url.PathEscape leaves '&' raw, so an owner or repo holding
	// '&' must still reach the commit href as '&amp;', as it does the issue href.
	owner, repo := "o&wner", "re&po"
	subject := "fix: something, fixes #12"
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Now(),
			Subject:    subject,
			ChangeType: "Fix",
			References: parseCommitReferences(subject, owner, repo),
		},
	}

	out := generateHistoryHTML(commits, "test.go", owner, repo)

	wantCommitHref := `href="https://github.com/o&amp;wner/re&amp;po/commit/abc1234"`
	if !strings.Contains(out, wantCommitHref) {
		t.Errorf("commit href not HTML-escaped like the issue href; want %s in output", wantCommitHref)
	}
	if !strings.Contains(out, `href="https://github.com/o&amp;wner/re&amp;po/issues/12"`) {
		t.Fatal("fixture precondition: expected the issue href HTML-escaped")
	}
}

// ============================================================================
// validateHistorySafety Tests
// ============================================================================

func TestValidateHistorySafety_ForceOverrides(t *testing.T) {
	// Force flag should always succeed
	opts := &historyOptions{force: true}
	err := validateHistorySafety([]string{"."}, opts)
	if err != nil {
		t.Errorf("Expected no error with --force, got: %v", err)
	}
}

func TestValidateHistorySafety_NormalPath(t *testing.T) {
	// A specific subdirectory should be fine
	opts := &historyOptions{force: false}
	err := validateHistorySafety([]string{"cmd/"}, opts)
	// This should pass as it's not the repo root
	if err != nil && strings.Contains(err.Error(), "repository root") {
		t.Errorf("Expected non-root path to succeed, got: %v", err)
	}
}

func TestValidateHistorySafety_RefusesRepoRootFromSubdir(t *testing.T) {
	// #868 finding 4: targeting the repo root from a subdirectory (absolute path
	// or `..`) must still be refused. The old inner `cwd == repoRoot` gate let it
	// through whenever the working directory was not itself the repo root.
	repoRoot, err := getRepoRoot()
	if err != nil {
		t.Skipf("not in a git repo: %v", err)
	}

	origWd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	defer func() { _ = os.Chdir(origWd) }()

	if err := os.Chdir(filepath.Join(repoRoot, "cmd")); err != nil {
		t.Fatalf("chdir to subdir: %v", err)
	}

	opts := &historyOptions{force: false}
	err = validateHistorySafety([]string{repoRoot}, opts)
	if err == nil || !strings.Contains(err.Error(), "repository root") {
		t.Errorf("expected refusal when targeting repo root from a subdirectory, got: %v", err)
	}
}

// ============================================================================
// parseRepoFromConfig Tests
// ============================================================================

func TestParseRepoFromConfig_ValidRepo(t *testing.T) {
	cfg := &config.Config{
		Repositories: []string{"owner/repo"},
	}

	owner, repo, err := parseRepoFromConfig(cfg)
	if err != nil {
		t.Fatalf("parseRepoFromConfig() error = %v", err)
	}
	if owner != "owner" {
		t.Errorf("Expected owner 'owner', got %q", owner)
	}
	if repo != "repo" {
		t.Errorf("Expected repo 'repo', got %q", repo)
	}
}

func TestParseRepoFromConfig_EmptyRepos(t *testing.T) {
	cfg := &config.Config{
		Repositories: []string{},
	}

	owner, repo, err := parseRepoFromConfig(cfg)
	if err != nil {
		t.Fatalf("parseRepoFromConfig() error = %v", err)
	}
	if owner != "" {
		t.Errorf("Expected empty owner, got %q", owner)
	}
	if repo != "" {
		t.Errorf("Expected empty repo, got %q", repo)
	}
}

func TestParseRepoFromConfig_InvalidFormat(t *testing.T) {
	cfg := &config.Config{
		Repositories: []string{"invalid-no-slash"},
	}

	owner, repo, err := parseRepoFromConfig(cfg)
	if err == nil || !strings.Contains(err.Error(), "invalid configured repository format") {
		t.Errorf("Expected an error naming the configured repository, got %v", err)
	}
	if owner != "" || repo != "" {
		t.Errorf("Expected empty owner/repo for invalid format, got %q/%q", owner, repo)
	}
}

func TestParseRepoFromConfig_MultipleRepos(t *testing.T) {
	// Should use first repo
	cfg := &config.Config{
		Repositories: []string{"first-owner/first-repo", "second-owner/second-repo"},
	}

	owner, repo, err := parseRepoFromConfig(cfg)
	if err != nil {
		t.Fatalf("parseRepoFromConfig() error = %v", err)
	}
	if owner != "first-owner" {
		t.Errorf("Expected owner 'first-owner', got %q", owner)
	}
	if repo != "first-repo" {
		t.Errorf("Expected repo 'first-repo', got %q", repo)
	}
}

// ============================================================================
// outputHistoryJSON Tests
// ============================================================================

func TestOutputHistoryJSON_ValidCommits(t *testing.T) {
	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Date(2025, 12, 10, 10, 0, 0, 0, time.UTC),
			Subject:    "feat: Test commit",
			ChangeType: "Add",
			Insertions: 10,
			Deletions:  5,
		},
	}

	// Capture stdout by redirecting to a buffer
	// We'll just verify the function doesn't error
	err := outputHistoryJSON(commits)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}
}

func TestOutputHistoryJSON_EmptyCommits(t *testing.T) {
	var commits []CommitInfo

	err := outputHistoryJSON(commits)
	if err != nil {
		t.Errorf("Expected no error for empty commits, got: %v", err)
	}
}

// ============================================================================
// outputMarkdown Tests
// ============================================================================

func TestOutputMarkdown_CreatesFile(t *testing.T) {
	// Create temp directory
	tempDir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test Author",
			Date:       time.Date(2025, 12, 10, 10, 0, 0, 0, time.UTC),
			Subject:    "feat: Test commit #123",
			ChangeType: "Add",
			References: []IssueReference{
				{Number: 123, URL: "https://github.com/owner/repo/issues/123"},
			},
			Insertions: 10,
			Deletions:  5,
		},
		{
			Hash:       "def5678",
			Author:     "Another Author",
			Date:       time.Date(2025, 12, 9, 10, 0, 0, 0, time.UTC),
			Subject:    "fix: Bug fix",
			ChangeType: "Fix",
		},
	}

	err := outputMarkdown(commits, "cmd/test.go", "owner", "repo")
	if err != nil {
		t.Fatalf("outputMarkdown failed: %v", err)
	}

	// Check file was created
	expectedPath := filepath.Join("History", "cmd-test-go.md")
	if _, err := os.Stat(expectedPath); os.IsNotExist(err) {
		t.Error("Expected History file to be created")
	}

	// Read and verify content
	content, err := os.ReadFile(expectedPath)
	if err != nil {
		t.Fatalf("Failed to read output file: %v", err)
	}

	contentStr := string(content)
	if !strings.Contains(contentStr, "# History: cmd/test.go") {
		t.Error("Expected title in markdown")
	}
	if !strings.Contains(contentStr, "**Total Commits:** 2") {
		t.Error("Expected commit count")
	}
	if !strings.Contains(contentStr, "| `abc1234`") {
		t.Error("Expected commit hash in table")
	}
	if !strings.Contains(contentStr, "[#123]") {
		t.Error("Expected issue link")
	}
}

func TestOutputMarkdown_EscapesPipeInSubject(t *testing.T) {
	tempDir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test",
			Date:       time.Now(),
			Subject:    "feat: Add A | B feature",
			ChangeType: "Add",
		},
	}

	err := outputMarkdown(commits, "test", "owner", "repo")
	if err != nil {
		t.Fatalf("outputMarkdown failed: %v", err)
	}

	content, err := os.ReadFile(filepath.Join("History", "test.md"))
	if err != nil {
		t.Fatalf("Failed to read output: %v", err)
	}

	// Pipe should be escaped
	if !strings.Contains(string(content), `A \| B`) {
		t.Error("Expected pipe character to be escaped in markdown table")
	}
}

func TestOutputMarkdown_HandlesMultiplePaths(t *testing.T) {
	tempDir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test",
			Date:       time.Now(),
			Subject:    "test commit",
			ChangeType: "Change",
		},
	}

	err := outputMarkdown(commits, "cmd/, internal/", "owner", "repo")
	if err != nil {
		t.Fatalf("outputMarkdown failed: %v", err)
	}

	// Check that History directory exists
	historyDir := filepath.Join("History")
	entries, err := os.ReadDir(historyDir)
	if err != nil {
		t.Fatalf("Failed to read History directory: %v", err)
	}

	// Just verify a file was created (the exact name depends on path sanitization)
	if len(entries) == 0 {
		t.Error("Expected at least one file in History directory")
	}
}

// tableCellDelimiters counts the pipes in a markdown table row that split
// cells: a backslash consumes the character after it, so `\|` does not split a
// cell and `\\|` does.
func tableCellDelimiters(row string) int {
	count := 0
	for i := 0; i < len(row); i++ {
		switch row[i] {
		case '\\':
			i++
		case '|':
			count++
		}
	}
	return count
}

func TestOutputMarkdown_EscapesBackslashAndHTMLInSubjectAuthorAndTargetPath(t *testing.T) {
	tempDir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     `Eve \| <img src=x onerror=alert(1)>`,
			Date:       time.Date(2025, 12, 10, 10, 0, 0, 0, time.UTC),
			Subject:    `fix: split a \| b <script>alert(1)</script>`,
			ChangeType: "Fix",
		},
	}

	if err := outputMarkdown(commits, "src/<b>dir", "owner", "repo"); err != nil {
		t.Fatalf("outputMarkdown failed: %v", err)
	}

	content, err := os.ReadFile(filepath.Join("History", "src-b-dir.md"))
	if err != nil {
		t.Fatalf("Failed to read output: %v", err)
	}
	report := string(content)

	// The table has six columns, so every row has seven cell delimiters.
	rows := 0
	for _, line := range strings.Split(report, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		rows++
		if got := tableCellDelimiters(line); got != 7 {
			t.Errorf("Table row has %d cell delimiters, want 7: %s", got, line)
		}
	}
	if rows != 3 {
		t.Errorf("Expected header, separator and one commit row, got %d rows", rows)
	}

	// The report writes no HTML of its own, so any angle bracket is from input.
	if strings.ContainsAny(report, "<>") {
		t.Errorf("Report contains unescaped HTML:\n%s", report)
	}

	for _, want := range []string{
		"# History: src/&lt;b&gt;dir\n",
		`Eve \\\| &lt;img src=x onerror=alert(1)&gt;`,
		`fix: split a \\\| b &lt;script&gt;alert(1)&lt;/script&gt;`,
	} {
		if !strings.Contains(report, want) {
			t.Errorf("Report is missing %q:\n%s", want, report)
		}
	}
}

func TestEscapeMarkdown_EntityInInputStaysLiteral(t *testing.T) {
	got := escapeMarkdown("fix: print &lt; &#60; &#x3C; & &amp;")
	want := "fix: print &amp;lt; &amp;#60; &amp;#x3C; & &amp;amp;"
	if got != want {
		t.Errorf("escapeMarkdown entity: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_BareURLQueryStringIsUnchanged(t *testing.T) {
	input := "docs: see https://example.com/?a=1&b=2&c=3; then retry"
	got := escapeMarkdown(input)
	if got != input {
		t.Errorf("escapeMarkdown URL: got %q, want %q", got, input)
	}
}

func TestEscapeMarkdown_LineBreaksStayOnOneLine(t *testing.T) {
	got := escapeMarkdown("src/a\r\n## b\nc\rd")
	want := "src/a ## b c d"
	if got != want {
		t.Errorf("escapeMarkdown line breaks: got %q, want %q", got, want)
	}
}

// windowsReservedFilenameChars are the characters Windows forbids in a filename:
// the printable reserved set plus the control characters 0x01-0x1F.
const windowsReservedFilenameChars = `<>:"/\|?*` +
	"\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f" +
	"\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f"

// outputMarkdownEntries runs outputMarkdown for targetPath in a temp directory
// and returns the names of the files it created under History/.
func outputMarkdownEntries(t *testing.T, targetPath string) []string {
	t.Helper()
	tempDir := t.TempDir()
	originalDir, _ := os.Getwd()
	defer func() { _ = os.Chdir(originalDir) }()

	if err := os.Chdir(tempDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}

	commits := []CommitInfo{
		{
			Hash:       "abc1234",
			Author:     "Test",
			Date:       time.Now(),
			Subject:    "test commit",
			ChangeType: "Change",
		},
	}

	if err := outputMarkdown(commits, targetPath, "owner", "repo"); err != nil {
		t.Fatalf("outputMarkdown(%q) failed: %v", targetPath, err)
	}

	entries, err := os.ReadDir("History")
	if err != nil {
		t.Fatalf("Failed to read History directory: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestOutputMarkdown_DriveLetterPathCreatesReportWithoutReservedChars(t *testing.T) {
	names := outputMarkdownEntries(t, `C:\repo\cmd`)

	if len(names) != 1 || names[0] != "C-repo-cmd.md" {
		t.Errorf("Expected History/C-repo-cmd.md for a drive-letter target, got %v", names)
	}
}

func TestOutputMarkdown_FilenameHasNoWindowsReservedChars(t *testing.T) {
	names := outputMarkdownEntries(t, "src/a<b>c\"d|e?f*g\th")

	if len(names) != 1 || strings.ContainsAny(names[0], windowsReservedFilenameChars) {
		t.Errorf("Expected one report whose name has no Windows-reserved character, got %q", names)
	}
}

// windowsReservedDeviceStem matches a filename stem Windows reserves as a
// device name, case-insensitively, whatever extension follows it.
var windowsReservedDeviceStem = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³]) *$`)

func TestOutputMarkdown_ReportStemIsNotWindowsReservedDeviceName(t *testing.T) {
	targets := []string{"aux", "AUX", "con", "nul", "prn", "com1", "lpt1", "aux/", "aux "}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			names := outputMarkdownEntries(t, target)

			if len(names) != 1 {
				t.Fatalf("Expected one report for target %q, got %q", target, names)
			}
			stem := strings.TrimSuffix(names[0], ".md")
			if windowsReservedDeviceStem.MatchString(stem) {
				t.Errorf("Report for target %q has Windows reserved device stem %q (file %q)", target, stem, names[0])
			}
		})
	}
}

func TestOutputMarkdown_NonReservedNeighborStemIsUnchanged(t *testing.T) {
	names := outputMarkdownEntries(t, "auxiliary")

	if len(names) != 1 || names[0] != "auxiliary.md" {
		t.Errorf("Expected History/auxiliary.md for a stem that only begins with a device name, got %q", names)
	}
}

// ============================================================================
// isDirectory Additional Tests
// ============================================================================

func TestIsDirectory_ExistingDirectory(t *testing.T) {
	tempDir := t.TempDir()
	result := isDirectory(tempDir)
	if !result {
		t.Errorf("Expected true for existing directory, got false")
	}
}

func TestIsDirectory_ExistingFile(t *testing.T) {
	tempFile, err := os.CreateTemp("", "test-*.txt")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer func() { _ = os.Remove(tempFile.Name()) }()
	if err := tempFile.Close(); err != nil {
		t.Fatalf("failed to close temp file: %v", err)
	}

	result := isDirectory(tempFile.Name())
	if result {
		t.Errorf("Expected false for existing file, got true")
	}
}

func TestIsDirectory_NonexistentNoSlash(t *testing.T) {
	result := isDirectory("nonexistent-path-no-slash")
	if result {
		t.Errorf("Expected false for nonexistent path without slash, got true")
	}
}

// ============================================================================
// countFilesInPath Tests (uses git ls-files)
// ============================================================================

func TestCountFilesInPath_CurrentDirectory(t *testing.T) {
	// This test runs in the actual repo
	// Get the repo root first, then check for files
	root, err := getRepoRoot()
	if err != nil {
		t.Skipf("Skipping: not in git repo: %v", err)
	}

	// Count files in the cmd directory from repo root
	cmdPath := filepath.Join(root, "cmd")
	count, err := countFilesInPath(cmdPath)
	if err != nil {
		t.Skipf("Skipping: git ls-files failed: %v", err)
	}

	if count == 0 {
		// The test might be running from a different cwd, just verify function works
		t.Skipf("Skipping: no files found (may be running from unexpected directory)")
	}
}

func TestCountFilesInPath_NonexistentPath(t *testing.T) {
	count, err := countFilesInPath("nonexistent-dir-12345")
	// git ls-files may succeed with 0 files or fail
	if err == nil && count != 0 {
		t.Errorf("Expected 0 files for nonexistent path, got %d", count)
	}
}

// TestCountFilesInPath_DashPrefixedPathIsData (#979): a path that starts with
// a dash must reach git as a pathspec, not an option. Without the `--`
// terminator, `git ls-files -dash-path-979` fails with "unknown switch".
func TestCountFilesInPath_DashPrefixedPathIsData(t *testing.T) {
	if _, err := getRepoRoot(); err != nil {
		t.Skipf("Skipping: not in git repo: %v", err)
	}
	count, err := countFilesInPath("-dash-path-979")
	if err != nil {
		t.Fatalf("countFilesInPath(\"-dash-path-979\") returned error (path read as an option?): %v", err)
	}
	if count != 0 {
		t.Errorf("Expected 0 files for an untracked dash-prefixed path, got %d", count)
	}
}

// TestBrowserCommand_WindowsBypassesCmdParsing (#979): `cmd /c start` makes
// cmd.exe parse the report path, so & | ^ in it run as shell syntax. The
// Windows launcher must hand the path to the file handler without cmd.exe.
func TestBrowserCommand_WindowsBypassesCmdParsing(t *testing.T) {
	path := `C:\proj\tmp\a&calc^|b.html`
	cmd := browserCommand("windows", path)

	if len(cmd.Args) != 3 || cmd.Args[0] != "rundll32" || cmd.Args[1] != "url.dll,FileProtocolHandler" {
		t.Fatalf("Windows browser command args = %q, want [rundll32 url.dll,FileProtocolHandler <file URL>]", cmd.Args)
	}
	for _, arg := range cmd.Args {
		if strings.EqualFold(arg, "cmd") || strings.EqualFold(arg, "/c") {
			t.Errorf("Windows browser command routes through cmd.exe: %q", cmd.Args)
		}
	}
}

// TestBrowserCommand_WindowsTargetIsOneUnquotedToken (#979): rundll32 hands
// the raw rest of its command line to FileProtocolHandler, so the target must
// reach it as one token Go never wraps in quotes (no space, tab or quote).
// A percent-encoded file URL does that and still names the same file.
func TestBrowserCommand_WindowsTargetIsOneUnquotedToken(t *testing.T) {
	path := `C:\My Projects\gh pmu\tmp\gh-pmu-history-1.html`
	cmd := browserCommand("windows", path)
	target := cmd.Args[len(cmd.Args)-1]

	if strings.ContainsAny(target, " \t\"") {
		t.Fatalf("Windows browser target %q contains a character Go's argv quoting would wrap in quotes", target)
	}
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("Windows browser target %q is not a URL: %v", target, err)
	}
	if u.Scheme != "file" {
		t.Errorf("Windows browser target scheme = %q, want file", u.Scheme)
	}
	if want := "/C:/My Projects/gh pmu/tmp/gh-pmu-history-1.html"; u.Path != want {
		t.Errorf("Windows browser target decodes to %q, want %q", u.Path, want)
	}
}

// TestOpenHistoryInBrowser_ClosesReportBeforeLaunch (#979): the report file
// must be closed (fully flushed, no handle held) before the browser starts.
func TestOpenHistoryInBrowser_ClosesReportBeforeLaunch(t *testing.T) {
	dir := t.TempDir()
	var created *os.File
	origCreate, origStart := createHistoryTempFile, startBrowserCommand
	t.Cleanup(func() { createHistoryTempFile, startBrowserCommand = origCreate, origStart })

	createHistoryTempFile = func(pattern string) (*os.File, error) {
		f, err := os.CreateTemp(dir, pattern)
		created = f
		return f, err
	}
	started := false
	startBrowserCommand = func(cmd *exec.Cmd) error {
		started = true
		if _, err := created.Stat(); err == nil {
			t.Error("report file is still open when the browser command starts")
		}
		want := browserCommand(runtime.GOOS, created.Name()).Args
		if got := cmd.Args[len(cmd.Args)-1]; got != want[len(want)-1] {
			t.Errorf("browser command opens %q, want the report %q", got, want[len(want)-1])
		}
		return nil
	}

	commits := []CommitInfo{{Hash: "abc1234", Author: "a", Date: time.Now(), Subject: "Fix: x"}}
	if err := openHistoryInBrowser(commits, "cmd", "owner", "repo"); err != nil {
		t.Fatalf("openHistoryInBrowser returned error: %v", err)
	}
	if !started {
		t.Fatal("browser command was never started")
	}
}

// TestRunHistory_BrowserRefusesLinkedTmpDirectory (#1164): a cloned repository
// can ship tmp as a link, and the report must not be written where it leads.
func TestRunHistory_BrowserRefusesLinkedTmpDirectory(t *testing.T) {
	setupHistoryRepo(t)
	useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)
	outside := t.TempDir()
	if err := os.Symlink(outside, "tmp"); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	origStart := startBrowserCommand
	t.Cleanup(func() { startBrowserCommand = origStart })
	startBrowserCommand = func(*exec.Cmd) error { return nil }

	var err error
	captureScreen(t, func() {
		err = runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50, browser: true})
	})

	if err == nil || !strings.Contains(err.Error(), "tmp is a link") {
		t.Errorf("expected history --browser to refuse the linked tmp directory, got error: %v", err)
	}
	entries, readErr := os.ReadDir(outside)
	if readErr != nil {
		t.Fatalf("failed to read the link target: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("expected nothing written outside the project, found %q", entries[0].Name())
	}
}

// ============================================================================
// getRepoRoot Tests
// ============================================================================

func TestGetRepoRoot_InGitRepo(t *testing.T) {
	root, err := getRepoRoot()
	if err != nil {
		t.Skipf("Skipping: not in git repo: %v", err)
	}

	if root == "" {
		t.Error("Expected non-empty repo root")
	}

	// Should be an absolute path
	if !filepath.IsAbs(root) {
		t.Errorf("Expected absolute path, got %q", root)
	}
}

// ============================================================================
// parseCommitLog Tests
// ============================================================================

func TestParseCommitLog_StandardInput(t *testing.T) {
	input := "abc1234\x00John Doe\x002026-03-14T10:00:00Z\x00feat: add feature"
	commits := parseCommitLog(input)
	if len(commits) != 1 {
		t.Fatalf("Expected 1 commit, got %d", len(commits))
	}
	if commits[0].Hash != "abc1234" {
		t.Errorf("Expected hash 'abc1234', got '%s'", commits[0].Hash)
	}
	if commits[0].Author != "John Doe" {
		t.Errorf("Expected author 'John Doe', got '%s'", commits[0].Author)
	}
	if commits[0].Subject != "feat: add feature" {
		t.Errorf("Expected subject 'feat: add feature', got '%s'", commits[0].Subject)
	}
}

func TestParseCommitLog_AuthorWithPipe(t *testing.T) {
	// Regression: author name containing | must not corrupt parsing
	input := "def5678\x00First | Last\x002026-03-14T10:00:00Z\x00fix: something"
	commits := parseCommitLog(input)
	if len(commits) != 1 {
		t.Fatalf("Expected 1 commit, got %d", len(commits))
	}
	if commits[0].Author != "First | Last" {
		t.Errorf("Expected author 'First | Last', got '%s'", commits[0].Author)
	}
	if commits[0].Subject != "fix: something" {
		t.Errorf("Expected subject 'fix: something', got '%s'", commits[0].Subject)
	}
}

func TestParseCommitLog_MultipleLines(t *testing.T) {
	input := "aaa\x00Author1\x002026-03-14T10:00:00Z\x00first commit\n" +
		"bbb\x00Author2\x002026-03-14T11:00:00Z\x00second commit"
	commits := parseCommitLog(input)
	if len(commits) != 2 {
		t.Fatalf("Expected 2 commits, got %d", len(commits))
	}
}

func TestParseCommitLog_EmptyInput(t *testing.T) {
	commits := parseCommitLog("")
	if len(commits) != 0 {
		t.Errorf("Expected 0 commits, got %d", len(commits))
	}
}

// ============================================================================
// fetchCommitComments Tests
// ============================================================================

// mockRESTClient implements commitCommentFetcher for testing. It serves
// response as the first page and an empty list for every later page, and
// records the first path requested.
type mockRESTClient struct {
	response   interface{}
	err        error
	calledPath string
}

func (m *mockRESTClient) Get(path string, response interface{}) error {
	if m.calledPath == "" {
		m.calledPath = path
	}
	if m.err != nil {
		return m.err
	}
	if !strings.HasSuffix(path, "&page=1") {
		return json.Unmarshal([]byte("[]"), response)
	}
	// Marshal then unmarshal to simulate REST client behavior
	data, _ := json.Marshal(m.response)
	return json.Unmarshal(data, response)
}

func TestFetchCommitComments_Success(t *testing.T) {
	mock := &mockRESTClient{
		response: []commitCommentAPI{
			{
				User: struct {
					Login string `json:"login"`
				}{Login: "alice"},
				Body:      "Looks good",
				CreatedAt: "2026-03-25T10:00:00Z",
			},
			{
				User: struct {
					Login string `json:"login"`
				}{Login: "bob"},
				Body:      "LGTM",
				CreatedAt: "2026-03-25T11:00:00Z",
			},
		},
	}

	comments, err := fetchCommitComments(mock, "abc123", "test-org", "test-repo")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.calledPath != "repos/test-org/test-repo/commits/abc123/comments?per_page=100&page=1" {
		t.Errorf("unexpected endpoint: %s", mock.calledPath)
	}
	if len(comments) != 2 {
		t.Fatalf("expected 2 comments, got %d", len(comments))
	}
	if comments[0].Author != "alice" {
		t.Errorf("expected author 'alice', got %q", comments[0].Author)
	}
	if comments[0].Body != "Looks good" {
		t.Errorf("expected body 'Looks good', got %q", comments[0].Body)
	}
	if comments[1].Author != "bob" {
		t.Errorf("expected author 'bob', got %q", comments[1].Author)
	}
}

func TestFetchCommitComments_APIErrorIsReturned(t *testing.T) {
	mock := &mockRESTClient{
		err: fmt.Errorf("API error"),
	}

	comments, err := fetchCommitComments(mock, "abc123", "test-org", "test-repo")

	if err == nil {
		t.Fatalf("expected the failed comments request to be returned as an error, got nil with comments %v", comments)
	}
	if !strings.Contains(err.Error(), "API error") {
		t.Errorf("expected the error to carry the request failure, got: %v", err)
	}
	if comments != nil {
		t.Errorf("expected no comments alongside the error, got %v", comments)
	}
}

func TestFetchCommitComments_EmptyResponse(t *testing.T) {
	mock := &mockRESTClient{
		response: []commitCommentAPI{},
	}

	comments, err := fetchCommitComments(mock, "abc123", "test-org", "test-repo")

	if err != nil {
		t.Fatalf("unexpected error for a commit with no comments: %v", err)
	}
	if len(comments) != 0 {
		t.Errorf("expected 0 comments, got %d", len(comments))
	}
}

// fakeCommentClient implements commitCommentFetcher with a per-request
// responder, and records every path requested.
type fakeCommentClient struct {
	respond func(path string) ([]commitCommentAPI, error)
	calls   []string
}

func (f *fakeCommentClient) Get(path string, response interface{}) error {
	f.calls = append(f.calls, path)
	comments, err := f.respond(path)
	if err != nil {
		return err
	}
	if comments == nil {
		comments = []commitCommentAPI{}
	}
	data, err := json.Marshal(comments)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, response)
}

// apiComment builds one REST commit comment.
func apiComment(login, body string) commitCommentAPI {
	c := commitCommentAPI{Body: body, CreatedAt: "2026-03-25T10:00:00Z"}
	c.User.Login = login
	return c
}

// useCommentClient makes newCommitCommentClient return client for the test and
// returns a pointer to the number of times it was called.
func useCommentClient(t *testing.T, client commitCommentFetcher, clientErr error) *int {
	t.Helper()
	built := 0
	orig := newCommitCommentClient
	newCommitCommentClient = func() (commitCommentFetcher, error) {
		built++
		if clientErr != nil {
			return nil, clientErr
		}
		return client, nil
	}
	t.Cleanup(func() { newCommitCommentClient = orig })
	return &built
}

// commentPages returns a responder serving the given pages of one commit's
// comments in order (page=1 first) and an empty page past the last.
func commentPages(pages ...[]commitCommentAPI) func(path string) ([]commitCommentAPI, error) {
	return func(path string) ([]commitCommentAPI, error) {
		for i, page := range pages {
			if strings.HasSuffix(path, fmt.Sprintf("&page=%d", i+1)) {
				return page, nil
			}
		}
		return nil, nil
	}
}

// numberedComments builds count comments whose bodies run from first upward.
func numberedComments(first, count int) []commitCommentAPI {
	comments := make([]commitCommentAPI, 0, count)
	for i := 0; i < count; i++ {
		comments = append(comments, apiComment("alice", fmt.Sprintf("comment %d", first+i)))
	}
	return comments
}

func TestFetchCommitComments_ReturnsEveryCommentAcrossPages(t *testing.T) {
	client := &fakeCommentClient{respond: commentPages(
		numberedComments(1, commitCommentsPerPage),
		numberedComments(commitCommentsPerPage+1, 3),
	)}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := commitCommentsPerPage + 3
	if len(comments) != want {
		t.Fatalf("expected all %d comments from both pages, got %d (requests: %v)", want, len(comments), client.calls)
	}
	for i, c := range comments {
		if wantBody := fmt.Sprintf("comment %d", i+1); c.Body != wantBody {
			t.Fatalf("comment %d: expected body %q, got %q", i, wantBody, c.Body)
		}
	}
	wantCalls := []string{
		"repos/test-org/test-repo/commits/abc123/comments?per_page=100&page=1",
		"repos/test-org/test-repo/commits/abc123/comments?per_page=100&page=2",
		"repos/test-org/test-repo/commits/abc123/comments?per_page=100&page=3",
	}
	if strings.Join(client.calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Errorf("expected requests %v, got %v", wantCalls, client.calls)
	}
}

func TestFetchCommitComments_ReturnsEveryCommentWhenServerPagesAreSmallerThanAsked(t *testing.T) {
	// A server that serves fewer comments per page than the request asks for.
	client := &fakeCommentClient{respond: commentPages(
		numberedComments(1, 30),
		numberedComments(31, 30),
		numberedComments(61, 5),
	)}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(comments) != 65 {
		t.Fatalf("expected all 65 comments from three short pages, got %d (requests: %v)", len(comments), client.calls)
	}
	for i, c := range comments {
		if wantBody := fmt.Sprintf("comment %d", i+1); c.Body != wantBody {
			t.Fatalf("comment %d: expected body %q, got %q", i, wantBody, c.Body)
		}
	}
	if len(client.calls) != 4 {
		t.Errorf("expected three pages of comments and the empty page that ends them to be requested, got %v", client.calls)
	}
}

// errRunawayFake stops a fake that never ends its pages, so a fetch that does
// not bound itself fails the test instead of hanging it.
var errRunawayFake = errors.New("test fake: far more requests than any bounded fetch makes")

func TestFetchCommitComments_ServerIgnoringPageParameterIsAnErrorAfterTwoRequests(t *testing.T) {
	client := &fakeCommentClient{}
	client.respond = func(string) ([]commitCommentAPI, error) {
		if len(client.calls) > 1000 {
			return nil, errRunawayFake
		}
		// The same page whatever page was asked for.
		return numberedComments(1, 30), nil
	}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err == nil || !strings.Contains(err.Error(), "ignored the page parameter") {
		t.Fatalf("expected an error saying the server ignored the page parameter, got %v", err)
	}
	if comments != nil {
		t.Errorf("expected no comments alongside the error, got %d", len(comments))
	}
	if len(client.calls) != 2 {
		t.Errorf("expected the repeat to be caught on the second request, got %d requests", len(client.calls))
	}
}

func TestFetchCommitComments_PagesThatNeverEndStopAtThePageCapWithAnError(t *testing.T) {
	client := &fakeCommentClient{}
	client.respond = func(path string) ([]commitCommentAPI, error) {
		if len(client.calls) > 1000 {
			return nil, errRunawayFake
		}
		// A different, non-empty page for every page asked for.
		return []commitCommentAPI{apiComment("alice", path)}, nil
	}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d pages", commitCommentsMaxPages)) {
		t.Fatalf("expected an error naming the %d-page cap, got %v", commitCommentsMaxPages, err)
	}
	if comments != nil {
		t.Errorf("expected no partial list when the cap is reached, got %d comments", len(comments))
	}
	if len(client.calls) != commitCommentsMaxPages {
		t.Errorf("expected %d requests before giving up, got %d", commitCommentsMaxPages, len(client.calls))
	}
}

func TestFetchCommitComments_FullLastPageIsFollowedByOneEmptyPage(t *testing.T) {
	client := &fakeCommentClient{respond: commentPages(numberedComments(1, commitCommentsPerPage))}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(comments) != commitCommentsPerPage {
		t.Errorf("expected %d comments, got %d", commitCommentsPerPage, len(comments))
	}
	if len(client.calls) != 2 {
		t.Errorf("expected the full page and one empty page to be requested, got %v", client.calls)
	}
}

func TestFetchCommitComments_FailureOnLaterPageReturnsErrorNotPartialList(t *testing.T) {
	client := &fakeCommentClient{respond: func(path string) ([]commitCommentAPI, error) {
		if strings.HasSuffix(path, "&page=2") {
			return nil, fmt.Errorf("HTTP 502: Bad Gateway")
		}
		return numberedComments(1, commitCommentsPerPage), nil
	}}

	comments, err := fetchCommitComments(client, "abc123", "test-org", "test-repo")

	if err == nil || !strings.Contains(err.Error(), "HTTP 502: Bad Gateway") {
		t.Fatalf("expected the page-2 failure to be returned, got %v", err)
	}
	if comments != nil {
		t.Errorf("expected no comments when a page fails, got %d", len(comments))
	}
}

func TestLoadCommitComments_FailedRequestWarnsAndRecordsFailure(t *testing.T) {
	client := &fakeCommentClient{respond: func(path string) ([]commitCommentAPI, error) {
		if strings.Contains(path, "/commits/bad1/") {
			return nil, fmt.Errorf("HTTP 502: Bad Gateway")
		}
		if !strings.HasSuffix(path, "&page=1") {
			return nil, nil
		}
		return []commitCommentAPI{apiComment("alice", "Looks good")}, nil
	}}
	useCommentClient(t, client, nil)

	commits := []CommitInfo{{Hash: "good1"}, {Hash: "bad1"}}
	var warn bytes.Buffer
	var failures partialFailures
	loadCommitComments(commits, "test-org", "test-repo", &warn, &failures)

	if len(commits[0].Comments) != 1 || commits[0].Comments[0].Author != "alice" {
		t.Errorf("expected the commit whose request succeeded to keep its comment, got %v", commits[0].Comments)
	}
	if !strings.Contains(warn.String(), "Warning:") || !strings.Contains(warn.String(), "bad1") ||
		!strings.Contains(warn.String(), "HTTP 502: Bad Gateway") {
		t.Errorf("expected a warning naming commit bad1 and the request error, got: %q", warn.String())
	}
	if strings.Contains(warn.String(), "good1") {
		t.Errorf("expected no warning for the commit whose request succeeded, got: %q", warn.String())
	}

	err := failures.err("showed 2 commits")
	var partial *api.PartialSuccessError
	if !errors.As(err, &partial) {
		t.Fatalf("expected a *api.PartialSuccessError for the failed comments request, got %T: %v", err, err)
	}
	if len(partial.Steps) != 1 || !strings.Contains(partial.Steps[0], "bad1") {
		t.Errorf("expected one failed step naming commit bad1, got %v", partial.Steps)
	}
}

func TestLoadCommitComments_BuildsRESTClientOnceForSeveralCommits(t *testing.T) {
	client := &fakeCommentClient{respond: func(path string) ([]commitCommentAPI, error) {
		if !strings.HasSuffix(path, "&page=1") {
			return nil, nil
		}
		return []commitCommentAPI{apiComment("alice", path)}, nil
	}}
	built := useCommentClient(t, client, nil)

	commits := []CommitInfo{{Hash: "aaa111"}, {Hash: "bbb222"}, {Hash: "ccc333"}}
	var warn bytes.Buffer
	var failures partialFailures
	loadCommitComments(commits, "test-org", "test-repo", &warn, &failures)

	if *built != 1 {
		t.Errorf("expected the REST client to be built once for %d commits, got %d builds", len(commits), *built)
	}
	for _, commit := range commits {
		if len(commit.Comments) != 1 || !strings.Contains(commit.Comments[0].Body, "/commits/"+commit.Hash+"/") {
			t.Errorf("expected commit %s to carry the comment requested for it, got %v", commit.Hash, commit.Comments)
		}
	}
}

func TestLoadCommitComments_ClientCreationFailureIsReportedOnce(t *testing.T) {
	built := useCommentClient(t, nil, fmt.Errorf("no gh auth token"))

	commits := []CommitInfo{{Hash: "aaa111"}, {Hash: "bbb222"}}
	var warn bytes.Buffer
	var failures partialFailures
	loadCommitComments(commits, "test-org", "test-repo", &warn, &failures)

	if *built != 1 {
		t.Errorf("expected one attempt to build the REST client, got %d", *built)
	}
	if got := strings.Count(warn.String(), "Warning:"); got != 1 {
		t.Errorf("expected one warning for the client failure, got %d: %q", got, warn.String())
	}
	var partial *api.PartialSuccessError
	if err := failures.err("showed 2 commits"); !errors.As(err, &partial) || len(partial.Steps) != 1 {
		t.Errorf("expected one failed step for the client failure, got %v", err)
	}
}

// setupHistoryRepo creates a git repository holding a project config and one
// committed file, notes.txt, and makes it the working directory for the test.
func setupHistoryRepo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get working directory: %v", err)
	}
	// Registered after TempDir, so it runs before the directory is removed.
	t.Cleanup(func() { _ = os.Chdir(origDir) })

	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(defaultTestConfig), 0600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("notes\n"), 0600); err != nil {
		t.Fatalf("failed to write notes.txt: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "notes.txt"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", "Add: notes"},
	} {
		gitCmd := exec.Command("git", args...)
		gitCmd.Dir = dir
		if out, err := gitCmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("failed to chdir: %v", err)
	}
}

// commitHistoryFile adds name, which may hold a directory, to the repository
// setupHistoryRepo made, and commits it.
func commitHistoryFile(t *testing.T, name string) {
	t.Helper()
	commitHistoryMessage(t, name, "Add: a file")
}

// commitHistoryMessage is commitHistoryFile with the commit message given.
func commitHistoryMessage(t *testing.T, name, message string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0750); err != nil {
		t.Fatalf("failed to make the directory of %q: %v", name, err)
	}
	if err := os.WriteFile(name, []byte("text\n"), 0600); err != nil {
		t.Fatalf("failed to write %q: %v", name, err)
	}
	for _, args := range [][]string{
		{"add", "--", name},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", message},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
}

func TestRunHistory_ListsNonASCIIFileNameAsItIs(t *testing.T) {
	const name = "docs/café 日本.txt"

	for _, quotepath := range []string{"true", "false"} {
		setup := func(t *testing.T) {
			setupHistoryRepo(t)
			if out, err := exec.Command("git", "config", "core.quotepath", quotepath).CombinedOutput(); err != nil {
				t.Fatalf("git config failed: %v\n%s", err, out)
			}
			commitHistoryFile(t, name)
			useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)
		}

		t.Run("--files with core.quotepath "+quotepath, func(t *testing.T) {
			setup(t)

			var err error
			output := captureScreen(t, func() {
				err = runHistory(newHistoryCommand(), []string{"docs"}, &historyOptions{limit: 50, files: true})
			})

			if err != nil {
				t.Fatalf("history failed: %v", err)
			}
			if !strings.Contains(output, "      "+name+"\n") {
				t.Errorf("expected the file list to name %q, got: %q", name, output)
			}
		})

		t.Run("--json with core.quotepath "+quotepath, func(t *testing.T) {
			setup(t)

			var err error
			output := captureScreen(t, func() {
				err = runHistory(newHistoryCommand(), []string{"docs"}, &historyOptions{limit: 50, json: true})
			})

			if err != nil {
				t.Fatalf("history failed: %v", err)
			}
			var commits []CommitInfo
			if err := json.Unmarshal([]byte(output), &commits); err != nil {
				t.Fatalf("output is not JSON: %v: %q", err, output)
			}
			if len(commits) != 1 || len(commits[0].Files) != 1 || commits[0].Files[0] != name {
				t.Errorf("expected one commit listing %q, got: %+v", name, commits)
			}
		})
	}
}

// signHeadCommit rewrites HEAD with a signature header, and sets the
// repository to show signatures. git stands in for gpg: it rejects gpg's
// options on stderr, which git log and git show print as the result of the
// check.
func signHeadCommit(t *testing.T) {
	t.Helper()
	commit, err := exec.Command("git", "cat-file", "commit", "HEAD").Output()
	if err != nil {
		t.Fatalf("failed to read HEAD: %v", err)
	}
	signed := strings.Replace(string(commit), "\n\n",
		"\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n stand-in\n -----END PGP SIGNATURE-----\n\n", 1)
	write := exec.Command("git", "hash-object", "-t", "commit", "-w", "--stdin")
	write.Stdin = strings.NewReader(signed)
	hash, err := write.Output()
	if err != nil {
		t.Fatalf("failed to write the signed commit: %v", err)
	}
	for _, args := range [][]string{
		{"update-ref", "HEAD", strings.TrimSpace(string(hash))},
		{"config", "log.showSignature", "true"},
		{"config", "gpg.program", "git"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
}

func TestGetCommitFiles_ShownSignatureIsNotPartOfAFileName(t *testing.T) {
	setupHistoryRepo(t)
	signHeadCommit(t)

	files, count := getCommitFiles("HEAD", []string{"."})

	if count != 1 || len(files) != 1 || files[0] != "notes.txt" {
		t.Errorf("expected only notes.txt, got %d: %q", count, files)
	}
}

// The screen and --json both replace a byte that is not valid UTF-8 with U+FFFD,
// which would list these two names identically. They are committed through the
// index, as some file systems refuse them.
func TestGetCommitFiles_NamesThatAreNotUTF8StayDistinct(t *testing.T) {
	setupHistoryRepo(t)
	blob, err := exec.Command("git", "rev-parse", "HEAD:notes.txt").Output()
	if err != nil {
		t.Fatalf("failed to read the blob of notes.txt: %v", err)
	}
	entry := "100644 " + strings.TrimSpace(string(blob)) + "\t"
	add := exec.Command("git", "update-index", "-z", "--index-info")
	add.Stdin = strings.NewReader(entry + "caf\xe8.txt\x00" + entry + "caf\xe9.txt\x00")
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git update-index failed: %v\n%s", err, out)
	}
	commit := exec.Command("git", "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", "Add: two names")
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}

	files, _ := getCommitFiles("HEAD", []string{"."})

	want := []string{`"caf\xe8.txt"`, `"caf\xe9.txt"`}
	if !slices.Equal(files, want) {
		t.Errorf("expected %q, got %q", want, files)
	}
}

func TestRunHistory_FailedCommentsRequestReturnsPartialFailure(t *testing.T) {
	setupHistoryRepo(t)
	client := &fakeCommentClient{respond: func(string) ([]commitCommentAPI, error) {
		return nil, fmt.Errorf("HTTP 502: Bad Gateway")
	}}
	useCommentClient(t, client, nil)

	err := runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50})

	var partial *api.PartialSuccessError
	if !errors.As(err, &partial) {
		t.Fatalf("expected a *api.PartialSuccessError when the comments request fails, got %T: %v", err, err)
	}
	if partial.Done != "showed 1 commits" {
		t.Errorf("expected the result to say the history was shown, got Done=%q", partial.Done)
	}
	if len(partial.Steps) != 1 || !strings.HasPrefix(partial.Steps[0], "fetch comments for commit ") {
		t.Errorf("expected one failed fetch-comments step, got %v", partial.Steps)
	}
}

// #1175: the configured owner and repository go into the path of an
// authenticated request, so a name GitHub does not allow is refused first.
func TestRunHistory_InvalidConfiguredRepositoryIsRefusedBeforeAnyRequest(t *testing.T) {
	for _, repository := range []string{
		"o/r?x=1",
		"o/r#fragment",
		"o/r%2F..",
		"o/.",
		"o/..",
		"o?x=1/r",
		"./r",
		"../r",
		// Too short a shortcode for an Enterprise Managed Users login.
		"mona_ab/r",
	} {
		t.Run(repository, func(t *testing.T) {
			setupHistoryRepo(t)
			client := &fakeCommentClient{respond: commentPages()}
			built := useCommentClient(t, client, nil)
			cfg := &config.Config{Repositories: []string{repository}}

			err := runHistoryWithDeps(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50}, cfg, newCommitCommentClient)

			if !errors.Is(err, api.ErrInvalidInput) || !strings.Contains(fmt.Sprint(err), "invalid configured repository") {
				t.Errorf("error = %v, want the configured repository refused as invalid input", err)
			}
			if *built != 0 || len(client.calls) != 0 {
				t.Errorf("expected no request, got %d client(s) and requests %v", *built, client.calls)
			}
		})
	}
}

// #1175: an Enterprise Managed Users account's login holds an underscore, and
// its repositories are read like any other.
func TestRunHistory_ReadsRepositoryOfEnterpriseManagedUser(t *testing.T) {
	setupHistoryRepo(t)
	client := &fakeCommentClient{respond: commentPages()}
	useCommentClient(t, client, nil)
	cfg := &config.Config{Repositories: []string{"mona-cat_octo/repo"}}

	err := runHistoryWithDeps(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50}, cfg, newCommitCommentClient)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(client.calls) != 1 || !strings.HasPrefix(client.calls[0], "repos/mona-cat_octo/repo/commits/") {
		t.Errorf("expected one comments request for mona-cat_octo/repo, got %v", client.calls)
	}
}

// #1158: git reads a negative --max-count as no limit and 0 as no commits, so
// a --limit below 1 is refused.
func TestRunHistory_LimitBelowOneRejected(t *testing.T) {
	for _, limit := range []int{0, -1} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			setupHistoryRepo(t)
			built := useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)

			err := runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: limit})

			want := fmt.Sprintf("invalid --limit value %d", limit)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want %q", err, want)
			}
			if *built != 0 {
				t.Errorf("a refused call built %d comment client(s)", *built)
			}
		})
	}
}

func TestRunHistory_SucceedsWhenCommentsLoad(t *testing.T) {
	setupHistoryRepo(t)
	client := &fakeCommentClient{respond: commentPages([]commitCommentAPI{apiComment("alice", "Looks good")})}
	built := useCommentClient(t, client, nil)

	if err := runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50}); err != nil {
		t.Fatalf("expected no error when the comments load, got: %v", err)
	}
	if *built != 1 || len(client.calls) != 2 {
		t.Errorf("expected one REST client and, for one commit, its page of comments and the empty page that ends them; got %d clients and requests %v",
			*built, client.calls)
	}
}

// unknownCommitCommentClient answers every comments request the way GitHub
// answers one for a commit the repository does not have: HTTP 200 with the
// body `[]` (see loadCommitComments). It decodes that literal body, so the
// test pins the response itself rather than a fake's empty slice.
type unknownCommitCommentClient struct {
	calls []string
}

func (c *unknownCommitCommentClient) Get(path string, response interface{}) error {
	c.calls = append(c.calls, path)
	return json.Unmarshal([]byte(`[]`), response)
}

func TestRunHistory_CommitTheRemoteDoesNotHaveReportsNoWarningOrFailure(t *testing.T) {
	// The repository's only commit exists locally and was never pushed.
	setupHistoryRepo(t)
	client := &unknownCommitCommentClient{}
	useCommentClient(t, client, nil)

	oldErr := os.Stderr
	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("failed to create stderr pipe: %v", pipeErr)
	}
	os.Stderr = w
	err := runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50})
	_ = w.Close()
	os.Stderr = oldErr
	var stderr bytes.Buffer
	_, _ = io.Copy(&stderr, r)

	if err != nil {
		t.Errorf("expected no error, and no partial failure, for a commit the remote answers with 200 []; got %T: %v", err, err)
	}
	if strings.Contains(stderr.String(), "Warning:") {
		t.Errorf("expected no warning for a commit the remote answers with 200 [], got: %q", stderr.String())
	}
	if len(client.calls) != 1 {
		t.Errorf("expected one comments request for the unpushed commit, got %v", client.calls)
	}
}

func TestLoadCommitComments_NoFailuresWhenEveryRequestSucceeds(t *testing.T) {
	client := &fakeCommentClient{respond: func(string) ([]commitCommentAPI, error) { return nil, nil }}
	useCommentClient(t, client, nil)

	commits := []CommitInfo{{Hash: "abc123"}}
	var warn bytes.Buffer
	var failures partialFailures
	loadCommitComments(commits, "test-org", "test-repo", &warn, &failures)

	if warn.Len() != 0 {
		t.Errorf("expected no warning, got: %q", warn.String())
	}
	if err := failures.err("showed 1 commits"); err != nil {
		t.Errorf("expected no failure result, got %v", err)
	}
}

func TestLoadCommitComments_NoRepositoryMakesNoRequest(t *testing.T) {
	built := useCommentClient(t, nil, fmt.Errorf("must not be called"))

	commits := []CommitInfo{{Hash: "abc123"}}
	var warn bytes.Buffer
	var failures partialFailures
	loadCommitComments(commits, "", "", &warn, &failures)

	if *built != 0 || warn.Len() != 0 || failures.err("showed 1 commits") != nil {
		t.Errorf("expected no client, warning or failure without a configured repository; built=%d warn=%q err=%v",
			*built, warn.String(), failures.err("showed 1 commits"))
	}
}

// ============================================================================
// escapeMarkdown Tests
// ============================================================================

func TestEscapeMarkdown_Brackets(t *testing.T) {
	got := escapeMarkdown("fix [bug] in parser")
	want := `fix \[bug\] in parser`
	if got != want {
		t.Errorf("escapeMarkdown brackets: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_Asterisks(t *testing.T) {
	got := escapeMarkdown("**bold** and *italic*")
	want := `\*\*bold\*\* and \*italic\*`
	if got != want {
		t.Errorf("escapeMarkdown asterisks: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_Backticks(t *testing.T) {
	got := escapeMarkdown("fix `calculateTotal` function")
	want := "fix \\`calculateTotal\\` function"
	if got != want {
		t.Errorf("escapeMarkdown backticks: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_Pipes(t *testing.T) {
	got := escapeMarkdown("a | b | c")
	want := `a \| b \| c`
	if got != want {
		t.Errorf("escapeMarkdown pipes: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_MixedContent(t *testing.T) {
	got := escapeMarkdown("fix [bug] in *parser* with `code` | note")
	want := "fix \\[bug\\] in \\*parser\\* with \\`code\\` \\| note"
	if got != want {
		t.Errorf("escapeMarkdown mixed: got %q, want %q", got, want)
	}
}

func TestEscapeMarkdown_NoSpecialChars(t *testing.T) {
	input := "plain text with no special chars 123"
	got := escapeMarkdown(input)
	if got != input {
		t.Errorf("escapeMarkdown plain: got %q, want %q", got, input)
	}
}

// ============================================================================
// Error handling tests (Issue #816)
// ============================================================================

func TestParseCommitLog_InvalidDateWarns(t *testing.T) {
	// parseCommitLog should still return commits even with unparseable dates
	input := "abc1234\x00Test Author\x00not-a-date\x00feat: test commit"
	commits := parseCommitLog(input)
	if len(commits) != 1 {
		t.Fatalf("expected 1 commit, got %d", len(commits))
	}
	if commits[0].Hash != "abc1234" {
		t.Errorf("expected hash abc1234, got %s", commits[0].Hash)
	}
	if commits[0].Date.IsZero() == false {
		t.Error("expected zero date for unparseable date string")
	}
}

func TestParseCommitLog_ValidDate(t *testing.T) {
	input := "abc1234\x00Author\x002025-12-10T10:00:00Z\x00feat: test"
	commits := parseCommitLog(input)
	if len(commits) != 1 {
		t.Fatalf("expected 1 commit, got %d", len(commits))
	}
	if commits[0].Date.IsZero() {
		t.Error("expected non-zero date for valid date string")
	}
}

// ============================================================================
// Terminal control character stripping (#1089)
// ============================================================================

// captureScreen returns what render writes to os.Stdout, with lipgloss set to
// add no styling, so that every control character found came from the data.
func captureScreen(t *testing.T, render func()) string {
	t.Helper()
	profile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(3) // termenv.Ascii
	t.Cleanup(func() { lipgloss.SetColorProfile(profile) })

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create stdout pipe: %v", err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&buf, r)
		done <- copyErr
	}()
	render()
	_ = w.Close()
	if err := <-done; err != nil {
		t.Fatalf("failed to read stdout: %v", err)
	}
	return buf.String()
}

// hostileCommit returns a commit whose every string the screen renderers print
// from git or GitHub holds hostileText, each behind its own marker.
func hostileCommit() CommitInfo {
	return CommitInfo{
		Hash:       "abc1234",
		Author:     "au-" + hostileText,
		Date:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Subject:    "subj-" + hostileText + "\tend",
		Body:       "body-" + hostileText + "\nsecond\tline",
		ChangeType: "Change",
		Files:      []string{"file-" + hostileText},
		FileCount:  1,
		Comments: []CommitComment{{
			Author: "commenter-" + hostileText,
			Body:   "comment-" + hostileText + "\nreply\tline",
			Date:   time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC),
		}},
	}
}

// strippedHostileText is what is left of hostileText once its control
// characters are removed and its stray byte is replaced.
const strippedHostileText = "a[31mb]52;c;ZXZpbA==c2Jd0;te\ufffd1mfgh"

func TestRenderDetailedHistoryScreen_StripsControlCharacters(t *testing.T) {
	output := captureScreen(t, func() {
		renderDetailedHistoryScreen([]CommitInfo{hostileCommit()}, "path-"+hostileText)
	})

	assertNoControlChars(t, output)
	for _, marker := range []string{"path-", "au-", "subj-", "body-", "commenter-", "comment-"} {
		if !strings.Contains(output, marker+strippedHostileText) {
			t.Errorf("%s text is missing from the output: %q", marker, output)
		}
	}
	for _, kept := range []string{strippedHostileText + "\tend\n", "\nsecond\tline", "\n    reply\tline\n"} {
		if !strings.Contains(output, kept) {
			t.Errorf("newlines and tabs should be kept, missing %q in: %q", kept, output)
		}
	}
}

func TestRenderHistoryScreen_StripsControlCharacters(t *testing.T) {
	commit := hostileCommit()
	// Short enough that the compact view's truncation keeps every value whole.
	commit.Author = "au\x1b\u009bthor"
	commit.Subject = "sub\x1b]0;\x07\u009c\tject"

	output := captureScreen(t, func() {
		renderHistoryScreen([]CommitInfo{commit}, "path-"+hostileText, true)
	})

	assertNoControlChars(t, output)
	// The subject's tab is shown as a space, so that its width can be measured.
	for _, want := range []string{"path-" + strippedHostileText, "author", "sub]0; ject", "file-" + strippedHostileText} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in the output: %q", want, output)
		}
	}
}

// git returns a file name as it is (-z), so a name holding a line break would
// otherwise read as two entries of the file list.
func TestRenderHistoryScreen_ListsFileNameHoldingLineBreakOnOneLine(t *testing.T) {
	commit := hostileCommit()
	commit.Files = []string{"docs/first\nsecond.txt"}

	output := captureScreen(t, func() {
		renderHistoryScreen([]CommitInfo{commit}, "docs", true)
	})

	if !strings.Contains(output, "      docs/first second.txt\n") {
		t.Errorf("expected the file name on one line, got: %q", output)
	}
}

// Truncation counts what is shown: control characters are removed first, so
// they cannot push the text out of its column.
func TestRenderHistoryScreen_StripsBeforeTruncating(t *testing.T) {
	commit := hostileCommit()
	commit.Author = strings.Repeat("\x1b", 20) + "alice"
	commit.Subject = strings.Repeat("\x07", 60) + "real subject"

	output := captureScreen(t, func() {
		renderHistoryScreen([]CommitInfo{commit}, "notes.txt", false)
	})

	for _, want := range []string{"alice", "real subject"} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in the output: %q", want, output)
		}
	}
}

// lipgloss measures a tab it keeps as no width, so a body rendered as one block
// would be padded past its widest line and could wrap in a narrow terminal.
func TestRenderDetailedHistoryScreen_DoesNotPadBodyLines(t *testing.T) {
	commit := hostileCommit()
	commit.Body = "the longest line of this commit body\n\t\tindented\n\nend"

	output := captureScreen(t, func() {
		renderDetailedHistoryScreen([]CommitInfo{commit}, "notes.txt")
	})

	want := "\n\n" + commit.Body + "\n\n"
	if !strings.Contains(output, want) {
		t.Errorf("expected the body lines without added padding, missing %q in: %q", want, output)
	}
}

func TestRenderHistoryScreen_TruncatesOnACharacterBoundary(t *testing.T) {
	commit := hostileCommit()
	// Two bytes and one column a letter.
	commit.Author = strings.Repeat("é", 13)
	commit.Subject = "x" + strings.Repeat("é", 60)

	output := captureScreen(t, func() {
		renderHistoryScreen([]CommitInfo{commit}, "notes.txt", false)
	})

	assertNoControlChars(t, output) // also fails on invalid UTF-8
	for _, want := range []string{strings.Repeat("é", 9) + "...", "x" + strings.Repeat("é", 41) + "..."} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in the output: %q", want, output)
		}
	}
}

// historyRow is a commit with the given author and subject, and nothing else
// that would add to its line on the screen.
func historyRow(author, subject string) CommitInfo {
	return CommitInfo{
		Hash:       "abc1234",
		Author:     author,
		Date:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Subject:    subject,
		ChangeType: "Change",
	}
}

// #1160: a CJK character or an emoji takes two columns. Authors are limited to
// 12 columns and padded to them, subjects to 45.
func TestRenderHistoryScreen_TruncatesAndAlignsByDisplayWidth(t *testing.T) {
	const prefix = "  abc1234  2026-01-02  "
	tests := []struct{ name, author, subject, want string }{
		{"wide author and subject within the limits",
			strings.Repeat("漢", 6), strings.Repeat("漢", 22),
			strings.Repeat("漢", 6) + "  [Change] " + strings.Repeat("漢", 22)},
		{"short wide author is padded",
			"漢字", "s",
			"漢字" + strings.Repeat(" ", 8) + "  [Change] s"},
		// A column short of 12: the next character would take two.
		{"CJK over the limits",
			strings.Repeat("漢", 7), strings.Repeat("漢", 23),
			strings.Repeat("漢", 4) + "...   [Change] " + strings.Repeat("漢", 21) + "..."},
		{"emoji over the limits",
			"a" + strings.Repeat("🚀", 10), "a" + strings.Repeat("🚀", 30),
			"a" + strings.Repeat("🚀", 4) + "...  [Change] a" + strings.Repeat("🚀", 20) + "..."},
		// Each voiced mark takes a column of its own.
		{"katakana voiced marks over the limits",
			strings.Repeat("\uff83\uff9e", 7), strings.Repeat("\uff83\uff9e", 25),
			strings.Repeat("\uff83\uff9e", 4) + "...   [Change] " + strings.Repeat("\uff83\uff9e", 21) + "..."},
		{"tab in the author",
			"a\tb", "s",
			"a b" + strings.Repeat(" ", 9) + "  [Change] s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output := captureScreen(t, func() {
				renderHistoryScreen([]CommitInfo{historyRow(tt.author, tt.subject)}, "notes.txt", false)
			})

			assertStrippedOutput(t, output, prefix+tt.want+"\n")
		})
	}
}

// The color codes around an author take no column, so they do not count toward
// its padding.
func TestRenderHistoryScreen_PadsAColoredAuthor(t *testing.T) {
	output := captureScreen(t, func() {
		lipgloss.SetColorProfile(0) // termenv.TrueColor; captureScreen restores it
		renderHistoryScreen([]CommitInfo{historyRow("漢字", "s")}, "notes.txt", false)
	})

	if !strings.Contains(output, "\x1b[") {
		t.Fatalf("expected colored output: %q", output)
	}
	plain := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(output, "")
	want := "  abc1234  2026-01-02  漢字" + strings.Repeat(" ", 8) + "  [Change] s\n"
	if !strings.Contains(plain, want) {
		t.Errorf("expected %q in the output: %q", want, plain)
	}
}

// ============================================================================
// Commit details history shows (#1154)
// ============================================================================

// screenOfHistory returns what history prints for paths in the working
// directory, with no commit comments.
func screenOfHistory(t *testing.T, opts historyOptions, paths ...string) string {
	t.Helper()
	useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)

	var err error
	output := captureScreen(t, func() {
		err = runHistory(newHistoryCommand(), paths, &opts)
	})
	if err != nil {
		t.Fatalf("history failed: %v", err)
	}
	return output
}

// The directory view does not show bodies and the single-file view does; both
// link a reference that only the body holds.
func TestRunHistory_LinksReferenceOnlyInCommitBody(t *testing.T) {
	for _, tt := range []struct{ name, path, want string }{
		{"directory view", "docs", "Add: a file #42"},
		{"single file view", "docs/a.txt", "Issue: #42 (https://github.com/test-org/test-repo/issues/42)\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupHistoryRepo(t)
			commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\nRefs #42")

			output := screenOfHistory(t, historyOptions{limit: 50}, tt.path)

			if !strings.Contains(output, tt.want) {
				t.Errorf("expected %q in the output: %q", tt.want, output)
			}
		})
	}
}

// An action keyword is a whole word: a word that only ends in one leaves the
// number after it a plain reference.
func TestRunHistory_WordEndingInKeywordIsNotAnAction(t *testing.T) {
	for _, word := range []string{"prefix", "disclose", "unresolved", "préfix"} {
		t.Run(word, func(t *testing.T) {
			setupHistoryRepo(t)
			commitHistoryMessage(t, "docs/a.txt", "Add: "+word+" #12")

			output := screenOfHistory(t, historyOptions{limit: 50, json: true}, "docs")

			var commits []CommitInfo
			if err := json.Unmarshal([]byte(output), &commits); err != nil {
				t.Fatalf("output is not JSON: %v: %q", err, output)
			}
			if len(commits) != 1 || len(commits[0].References) != 1 || commits[0].References[0].Type != "related" {
				t.Errorf("expected one related reference, got: %+v", commits)
			}
		})
	}
}

// The same number in this repository and in another is two issues, and each is
// named so that they can be told apart.
func TestRunHistory_KeepsCrossRepositoryReferenceAlongsideLocalOne(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt", "Add: fixes #12, see other/lib#12")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := " #12 other/lib#12 (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// Naming this repository in a reference does not make it a second issue,
// however the name is cased.
func TestParseCommitReferences_OwnRepositoryReferenceIsNotRepeated(t *testing.T) {
	refs := parseCommitReferences("See Owner/Repo#12 and #12", "owner", "repo")

	if len(refs) != 1 {
		t.Errorf("expected one reference, got: %+v", refs)
	}
}

// The detailed view, the markdown report and the browser page name a reference
// to another repository as the compact view does.
func TestHistoryViews_NameCrossRepositoryReference(t *testing.T) {
	commit := historyRow("alice", "s")
	commit.References = parseCommitReferences("see other/my_lib#12", "owner", "repo")
	commits := []CommitInfo{commit}
	const url = "https://github.com/other/my_lib/issues/12"

	t.Run("detailed view", func(t *testing.T) {
		output := captureScreen(t, func() { renderDetailedHistoryScreen(commits, "notes.txt") })

		if want := "Issue: other/my_lib#12 (" + url + ")\n"; !strings.Contains(output, want) {
			t.Errorf("expected %q in the output: %q", want, output)
		}
	})

	t.Run("markdown report", func(t *testing.T) {
		setupHistoryRepo(t)
		captureScreen(t, func() {
			if err := outputMarkdown(commits, "notes.txt", "owner", "repo"); err != nil {
				t.Errorf("outputMarkdown failed: %v", err)
			}
		})

		report, err := os.ReadFile(filepath.Join("History", "notes-txt.md"))
		if err != nil {
			t.Fatalf("failed to read the report: %v", err)
		}
		if want := `[other/my\_lib#12](` + url + ")"; !strings.Contains(string(report), want) {
			t.Errorf("expected %q in the report: %q", want, report)
		}
	})

	t.Run("browser page", func(t *testing.T) {
		page := generateHistoryHTML(commits, "notes.txt", "owner", "repo")

		if want := ">other/my_lib#12</a>"; !strings.Contains(page, want) {
			t.Errorf("expected %q in the page: %q", want, page)
		}
	})
}

func TestRunHistory_FilesFlagListsFilesForSingleFile(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryFile(t, "docs/a.txt")

	output := screenOfHistory(t, historyOptions{limit: 50, files: true}, "docs/a.txt")

	if want := "\n      docs/a.txt\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

func TestRunHistory_DotFromSubdirectoryListsOnlyThatDirectory(t *testing.T) {
	setupHistoryRepo(t)
	if err := os.MkdirAll("docs", 0750); err != nil {
		t.Fatalf("failed to make docs: %v", err)
	}
	for _, name := range []string{"outside.txt", "docs/a.txt"} {
		if err := os.WriteFile(name, []byte("text\n"), 0600); err != nil {
			t.Fatalf("failed to write %q: %v", name, err)
		}
	}
	for _, args := range [][]string{
		{"add", "--", "outside.txt", "docs/a.txt"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", "Add: two files"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	// setupHistoryRepo's cleanup returns to the original directory.
	if err := os.Chdir("docs"); err != nil {
		t.Fatalf("failed to chdir: %v", err)
	}

	output := screenOfHistory(t, historyOptions{limit: 50, json: true}, ".")

	var commits []CommitInfo
	if err := json.Unmarshal([]byte(output), &commits); err != nil {
		t.Fatalf("output is not JSON: %v: %q", err, output)
	}
	if len(commits) != 1 || !slices.Equal(commits[0].Files, []string{"docs/a.txt"}) {
		t.Errorf("expected one commit listing only docs/a.txt, got: %+v", commits)
	}
}

func TestRunHistory_RemovesOnlyTrailerLinesFromBody(t *testing.T) {
	const prose = "The mocks are generated with mockgen.\n" +
		"Generated with care, then checked by hand.\n" +
		"A commit can be signed-off-by: nobody."

	// The names stay short: Go 1.23 puts the whole test name in the TempDir path,
	// and a long one passes the Windows path limit for git.
	for _, tt := range []struct {
		name     string
		trailers string
	}{
		{
			name: "markdown link, co-author and sign-off",
			trailers: "🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\n" +
				"Co-Authored-By: A <a@example.com>\nSigned-off-by: B <b@example.com>",
		},
		{
			name:     "claude.ai link and lower-case co-author",
			trailers: "Generated with [Claude Code](https://claude.ai/code)\n\nco-authored-by: A <a@example.com>",
		},
		{
			name:     "emoji generated-with line alone",
			trailers: "🤖 Generated with Claude Code",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setupHistoryRepo(t)
			commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\n"+prose+"\n\n"+tt.trailers)

			output := screenOfHistory(t, historyOptions{limit: 50, json: true}, "docs")

			var commits []CommitInfo
			if err := json.Unmarshal([]byte(output), &commits); err != nil {
				t.Fatalf("output is not JSON: %v: %q", err, output)
			}
			if len(commits) != 1 || commits[0].Body != prose {
				t.Errorf("expected the body %q, got: %+v", prose, commits)
			}
		})
	}
}

func TestRenderHistoryScreen_AlignsColoredAuthorsOfDifferingLength(t *testing.T) {
	commits := []CommitInfo{historyRow("al", "s"), historyRow("bartholomew", "s"), historyRow("christopher columbus", "s")}

	output := captureScreen(t, func() {
		lipgloss.SetColorProfile(0) // termenv.TrueColor; captureScreen restores it
		renderHistoryScreen(commits, "notes.txt", false)
	})

	if !strings.Contains(output, "\x1b[") {
		t.Fatalf("expected colored output: %q", output)
	}
	plain := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(output, "")
	const prefix = "  abc1234  2026-01-02  "
	for _, author := range []string{"al          ", "bartholomew ", "christoph..."} {
		if want := prefix + author + "  [Change] s\n"; !strings.Contains(plain, want) {
			t.Errorf("expected %q in the output: %q", want, plain)
		}
	}
}

// Bodies carry colors and URLs, whose "#" and digits are not issue numbers.
func TestRunHistory_ColorsAndURLFragmentsInBodyAreNotReferences(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt",
		"Add: a file\n\nUse #0d1117 behind it.\nSee https://example.com/guide/setup#3 (other/lib#7).")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := "Add: a file other/lib#7 (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// A body that cannot be read may hold references, so the history is not passed
// off as complete. A stand-in for git fails that one request.
func TestRunHistory_UnreadableCommitBodyReturnsPartialFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for git is a shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("failed to find git: %v", err)
	}
	setupHistoryRepo(t)
	useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *--format=%b*) exit 128 ;; esac\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatalf("failed to write the stand-in: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	output := captureScreen(t, func() {
		err = runHistory(newHistoryCommand(), []string{"."}, &historyOptions{limit: 50, force: true})
	})

	var partial *api.PartialSuccessError
	if !errors.As(err, &partial) || len(partial.Steps) != 1 || !strings.HasPrefix(partial.Steps[0], "read the body of commit ") {
		t.Errorf("expected one failed step for the unread body, got %T: %v", err, err)
	}
	if !strings.Contains(output, "Add: notes") {
		t.Errorf("expected the history to be shown all the same, got: %q", output)
	}
}

func TestRunHistory_ShownSignatureIsNotPartOfTheBody(t *testing.T) {
	setupHistoryRepo(t)
	signHeadCommit(t)

	output := screenOfHistory(t, historyOptions{limit: 50, json: true}, "notes.txt")

	var commits []CommitInfo
	if err := json.Unmarshal([]byte(output), &commits); err != nil {
		t.Fatalf("output is not JSON: %v: %q", err, output)
	}
	if len(commits) != 1 || commits[0].Body != "" {
		t.Errorf("expected one commit without a body, got: %+v", commits)
	}
}

// No issue number starts with 0, so such a "#" is a color or the like. A large
// number is still an issue.
func TestRunHistory_NumberStartingWithZeroIsNotAReference(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt",
		"Add: a file\n\nUse #000000 for the background, see other/lib#007.\nFixes #0123.\nFollows up #100500.")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := "Add: a file #100500 (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// A repository name can hold dots, another repository's or the configured one's.
func TestRunHistory_LinksRepositoryNameHoldingDot(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\nSee other/next.js#12 and other/.github#3.")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := "Add: a file other/next.js#12 other/.github#3 (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

func TestParseCommitReferences_ConfiguredRepositoryNameHoldingDot(t *testing.T) {
	refs := parseCommitReferences("see owner/next.js#12", "owner", "next.js")

	if len(refs) != 1 || refs[0].label() != "#12" || refs[0].URL != "https://github.com/owner/next.js/issues/12" {
		t.Errorf("expected one reference to the configured repository, got: %+v", refs)
	}
}

// git reads trailers only from the paragraphs that close a message, so the same
// words elsewhere are prose and stay, with the issues they name.
func TestRunHistory_RemovesTrailersOnlyFromClosingBlock(t *testing.T) {
	const signed = "Co-Authored-By: A <a@example.com>"
	tests := []struct{ name, body, want string }{
		{"wrapped prose in a middle paragraph",
			"The hook rejects a commit without a\nSigned-off-by: line, see #12.\n\nNothing else changes.", ""},
		{"wrapped prose in the last paragraph",
			"The hook now looks for the\nCo-Authored-By: lines named in #12.", ""},
		{"generated-with link before more paragraphs",
			"Generated with [protoc](https://example.com/protoc)\n\nIt covers #12.", ""},
		{"wrapped prose before a closing trailer",
			"The hook rejects a commit without a\nSigned-off-by: line, see #12.\n\n" + signed,
			"The hook rejects a commit without a\nSigned-off-by: line, see #12."},
		{"other trailers and references in the closing block",
			"See #12.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\n" +
				"Refs #12\nReviewed-by: B <b@example.com>\n" + signed,
			"See #12.\n\nRefs #12\nReviewed-by: B <b@example.com>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.want == "" {
				tt.want = tt.body // nothing is a trailer
			}
			setupHistoryRepo(t)
			commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\n"+tt.body)

			output := screenOfHistory(t, historyOptions{limit: 50, json: true}, "docs")

			var commits []CommitInfo
			if err := json.Unmarshal([]byte(output), &commits); err != nil {
				t.Fatalf("output is not JSON: %v: %q", err, output)
			}
			if len(commits) != 1 || commits[0].Body != tt.want {
				t.Fatalf("expected the body %q, got: %+v", tt.want, commits)
			}
			if refs := commits[0].References; len(refs) != 1 || refs[0].Number != 12 {
				t.Errorf("expected #12 to be linked, got: %+v", refs)
			}
		})
	}
}

// What else git and commit conventions put beside a sign-off does not make the
// block prose.
func TestRunHistory_RemovesTrailersBesideOtherClosingLines(t *testing.T) {
	const signed = "Co-Authored-By: A <a@example.com>"
	for _, line := range []string{
		"(cherry picked from commit 0a1b2c3d4e5f)",
		"Refs #1, #2",
		"Fixes #1, other/lib#2 and #3",
		"BREAKING CHANGE: the flag is gone",
		"Reviewed-by: B <b@example.com>\n  and C <c@example.com>",
	} {
		t.Run(line, func(t *testing.T) {
			setupHistoryRepo(t)
			commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\nProse.\n\n"+signed+"\n"+line)

			output := screenOfHistory(t, historyOptions{limit: 50, json: true}, "docs")

			var commits []CommitInfo
			if err := json.Unmarshal([]byte(output), &commits); err != nil {
				t.Fatalf("output is not JSON: %v: %q", err, output)
			}
			if want := "Prose.\n\n" + line; len(commits) != 1 || commits[0].Body != want {
				t.Errorf("expected the body %q, got: %+v", want, commits)
			}
		})
	}
}

// A closing paragraph of prose stays whole, though it wraps to start a line
// with a trailer's name and holds lines such as a block of trailers would.
func TestRemoveTrailers_KeepsClosingProseParagraph(t *testing.T) {
	for _, body := range []string{
		"Refs #1, #2 are both covered by the\nSigned-off-by: check.",
		"BREAKING CHANGE: the hook now wants a\nSigned-off-by: line in every commit,\nas git writes it.",
		"Git adds (cherry picked from commit abc123) above the\nCo-Authored-By: lines.",
	} {
		if got := removeTrailers(body); got != body {
			t.Errorf("expected %q to stay, got %q", body, got)
		}
	}
}

// A color that starts with digits other than 0 is not the issue those digits
// would name, after a keyword, a repository or nothing.
func TestRunHistory_DigitsRunningIntoLettersAreNotAReference(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt",
		"Add: a file\n\nUse #1a2b3c behind it.\nThe fix #2b3c4d shade, as in other/lib#3c4d5e.")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := "Add: a file (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// A name ending like a document or source file is a path, not a repository.
func TestRunHistory_FilePathWithAnchorIsNotAReference(t *testing.T) {
	setupHistoryRepo(t)
	commitHistoryMessage(t, "docs/a.txt", "Add: a file\n\nSee docs/guide.md#3 (docs/README.MD#2-installation),\n"+
		"cmd/history.go#42 and ci/build.yml#7. Ported to other/next.js#12.")

	output := screenOfHistory(t, historyOptions{limit: 50}, "docs")

	if want := "Add: a file other/next.js#12 (1 files)\n"; !strings.Contains(output, want) {
		t.Errorf("expected %q in the output: %q", want, output)
	}
}

// The configured repository is one whatever its name ends in.
func TestParseCommitReferences_ConfiguredRepositoryNamedLikeAFile(t *testing.T) {
	refs := parseCommitReferences("see owner/notes.md#12", "owner", "notes.md")

	if len(refs) != 1 || refs[0].label() != "#12" {
		t.Errorf("expected one reference to the configured repository, got: %+v", refs)
	}
}

// A word and a colon open many sentences; only the names trailers go by make a
// line one.
func TestRemoveTrailers_KeepsProseOpeningWithWordAndColon(t *testing.T) {
	for _, opening := range []string{"Note:", "Follow-up:", "Why:", "Link:", "Cc:"} {
		body := "Prose.\n\n" + opening + " the hook now wants a\nSigned-off-by: line, see #12."
		if got := removeTrailers(body); got != body {
			t.Errorf("expected %q to stay, got %q", body, got)
		}
	}
}

func TestRemoveTrailers_RemovesSignOffBesideNamedTrailers(t *testing.T) {
	for _, line := range []string{
		"Reviewed-by: B <b@example.com>",
		"Reported-and-tested-by: B <b@example.com>",
		"Change-Id: I0a1b2c3d",
		"Claude-Session: https://claude.ai/code/session_1",
		"Cc: B <b@example.com>",
		"Link: https://example.com/thread/1",
		"Bug: 1234",
		"Closes: https://github.com/o/r/issues/1",
		"Refs: PROJ-12",
		"Cc: b@example.com",
		"BREAKING-CHANGE: the flag is gone",
	} {
		got := removeTrailers("Prose.\n\n" + line + "\nSigned-off-by: A <a@example.com>")
		if want := "Prose.\n\n" + line; got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
}

// A paragraph of trailers with nothing to leave out, between or after others,
// is still part of the block.
func TestRemoveTrailers_LooksPastTrailerOnlyParagraphs(t *testing.T) {
	const signed = "Co-Authored-By: A <a@example.com>"
	for _, tt := range []struct{ body, want string }{
		{"Prose.\n\n" + signed + "\n\nRefs #12", "Prose.\n\nRefs #12"},
		{"Prose.\n\n" + signed + "\n\nReviewed-by: B <b@example.com>\n\nRefs #12",
			"Prose.\n\nReviewed-by: B <b@example.com>\n\nRefs #12"},
	} {
		if got := removeTrailers(tt.body); got != tt.want {
			t.Errorf("expected %q, got %q", tt.want, got)
		}
	}
}

// A trailer's value can be folded onto indented lines, which go with it.
func TestRemoveTrailers_RemovesContinuationOfRemovedTrailer(t *testing.T) {
	const kept = "Reviewed-by: B\n <b@example.com>"

	got := removeTrailers("Prose.\n\nCo-Authored-By: A Long Name\n <a@example.com>\n\t(on two more lines)\n" + kept)

	if want := "Prose.\n\n" + kept; got != want {
		t.Errorf("expected %q, got %q", want, got)
	}
}

// #1149: with --json, matching no commit is an empty array, not a sentence.
func TestRunHistory_JSONNoMatchingCommitIsAnEmptyArray(t *testing.T) {
	setupHistoryRepo(t)
	if err := os.WriteFile("uncommitted.txt", []byte("new\n"), 0600); err != nil {
		t.Fatalf("failed to write uncommitted.txt: %v", err)
	}
	built := useCommentClient(t, nil, fmt.Errorf("must not be called"))

	var err error
	got := captureScreen(t, func() {
		err = runHistory(newHistoryCommand(), []string{"uncommitted.txt"}, &historyOptions{limit: 50, json: true})
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "[]\n" {
		t.Errorf("got %q, want %q", got, "[]\n")
	}
	if *built != 0 {
		t.Errorf("expected no comment client for no commits, built %d", *built)
	}
}

// A cloned repository can ship History, or the report in it, as a link, and a
// write through it would reach a file outside the project (#1148).
func TestRunHistory_OutputLinkIsRefusedAndOutsideFileIsUnchanged(t *testing.T) {
	tests := map[string]struct {
		link     string // the link in the project
		target   string // where it leads, relative to the directory outside
		junction bool   // the link is seen as a Windows junction is
	}{
		"History directory":                    {link: "History", target: "."},
		"History directory seen as a junction": {link: "History", target: ".", junction: true},
		"target file":                          {link: "History/notes-txt.md", target: "notes-txt.md"},
		"dangling target file":                 {link: "History/notes-txt.md", target: "missing.md"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			outside := t.TempDir()
			writeFileAt(t, outside, "notes-txt.md", "keep")
			setupHistoryRepo(t)
			useCommentClient(t, &fakeCommentClient{respond: commentPages()}, nil)
			symlinkAt(t, ".", filepath.Join(outside, tt.target), tt.link)
			if tt.junction {
				seenAsIrregular(t, tt.link)
			}

			var err error
			captureScreen(t, func() {
				err = runHistory(newHistoryCommand(), []string{"notes.txt"}, &historyOptions{limit: 50, output: true})
			})

			if err == nil || !strings.Contains(err.Error(), "is a link") {
				t.Errorf("expected the link to be refused, got %v", err)
			}
			if content, readErr := os.ReadFile(filepath.Join(outside, "notes-txt.md")); readErr != nil || string(content) != "keep" {
				t.Errorf("file outside the project = %q, %v, want it unchanged", content, readErr)
			}
			if _, statErr := os.Lstat(filepath.Join(outside, "missing.md")); !os.IsNotExist(statErr) {
				t.Errorf("expected nothing to be created outside the project, got %v", statErr)
			}
		})
	}
}

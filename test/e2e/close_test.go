//go:build e2e

package e2e

// Live tests of gh pmu close (#1120), and the read-back through the API that
// they share with comment_test.go.
//
// @covers #1120

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCloseCompletedWithUpdateStatus closes an issue as completed with
// --update-status, and reads back its state, reason and board Status.
func TestCloseCompletedWithUpdateStatus(t *testing.T) {
	cfg := setupTestConfig(t)
	number := createTestIssue(t, cfg, "Close Completed Test")
	defer runCleanupAfterTest(t, number)

	// The move to done is refused unless the issue has a body with every
	// checkbox checked (IDPF).
	edit := runPMU(t, cfg.Dir, "edit", strconv.Itoa(number), "--body", "Closed by the e2e test.\n\n- [x] Checked")
	if edit.ExitCode != 0 {
		t.Fatalf("Failed to give issue #%d a body\n%s", number, describeResult(edit))
	}

	result := runPMU(t, cfg.Dir, "close", strconv.Itoa(number), "--reason", "completed", "--update-status")
	assertExitCode(t, result, 0)
	// The command's own report of the move: a board workflow that sets Done on
	// close would otherwise satisfy the Status check below by itself.
	assertResultContains(t, result, fmt.Sprintf("Updated issue #%d status to Done", number))

	project := userFixture.TemplateProject
	issue := readIssueUntil(t, userFixture.Repo, number, func(i issueReadback) bool {
		return i.State == "CLOSED" && i.Statuses[project] == "Done"
	})
	if issue.State != "CLOSED" || issue.StateReason != "COMPLETED" {
		t.Errorf("Expected issue #%d CLOSED as COMPLETED, got %q as %q\n%s", number, issue.State, issue.StateReason, describeResult(result))
	}
	if got := issue.Statuses[project]; got != "Done" {
		t.Errorf("Expected issue #%d to have Status Done on project #%d, got %q (all: %v)\n%s", number, project, got, issue.Statuses, describeResult(result))
	}
}

// TestCloseNotPlannedWithComment closes an issue as not planned with a
// closing comment, and reads back its state reason and the comment.
func TestCloseNotPlannedWithComment(t *testing.T) {
	cfg := setupTestConfig(t)
	number := createTestIssue(t, cfg, "Close Not Planned Test")
	defer runCleanupAfterTest(t, number)

	comment := fmt.Sprintf("Closing #%d as not planned (e2e)", number)
	result := runPMU(t, cfg.Dir, "close", strconv.Itoa(number), "--reason", "not_planned", "--comment", comment)
	assertExitCode(t, result, 0)

	issue := readIssueUntil(t, userFixture.Repo, number, func(i issueReadback) bool {
		return i.State == "CLOSED" && slices.Contains(i.Comments, comment)
	})
	if issue.State != "CLOSED" || issue.StateReason != "NOT_PLANNED" {
		t.Errorf("Expected issue #%d CLOSED as NOT_PLANNED, got %q as %q\n%s", number, issue.State, issue.StateReason, describeResult(result))
	}
	if !slices.Contains(issue.Comments, comment) {
		t.Errorf("Expected issue #%d to have the comment %q, got %q\n%s", number, comment, issue.Comments, describeResult(result))
	}
}

// issueReadback is what the API holds for an issue after close or comment.
type issueReadback struct {
	State       string
	StateReason string
	Comments    []string
	// Statuses maps a project's number to the issue's Status there.
	Statuses map[int]string
}

// issueReadbackQuery asks for what close and comment write.
const issueReadbackQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){issue(number:$number){state stateReason comments(last:20){nodes{body}} projectItems(first:20){nodes{project{number} fieldValueByName(name:"Status"){... on ProjectV2ItemFieldSingleSelectValue{name}}}}}}}`

// readIssue reads issue number of repo (owner/name) from the API. It logs the
// response: the issue is deleted when the test ends, so a -v run is where a
// real response can be recorded from.
func readIssue(t *testing.T, repo string, number int) (issueReadback, error) {
	t.Helper()

	owner, name, _ := strings.Cut(repo, "/")
	stdout, stderr, err := runGH("api", "graphql",
		"-f", "query="+issueReadbackQuery,
		"-f", "owner="+owner,
		"-f", "name="+name,
		"-F", "number="+strconv.Itoa(number),
	)
	if err != nil {
		return issueReadback{}, fmt.Errorf("gh api graphql: %w\nOutput: %s%s", err, stdout, stderr)
	}
	t.Logf("gh api graphql: %s", bytes.TrimSpace(stdout))
	return parseIssueReadback(stdout)
}

// readIssueUntil reads the issue until done accepts it, on assertHasLabel's
// retry schedule, and returns the last read for the caller to assert on. A
// read that fails ends the test.
func readIssueUntil(t *testing.T, repo string, number int, done func(issueReadback) bool) issueReadback {
	t.Helper()

	for attempt := 1; ; attempt++ {
		issue, err := readIssue(t, repo, number)
		if err != nil {
			t.Fatalf("Failed to read issue #%d: %v", number, err)
		}
		if done(issue) || attempt == labelReadAttempts {
			return issue
		}
		time.Sleep(labelReadInterval)
	}
}

// parseIssueReadback reads an issueReadbackQuery response. A response with no
// issue is an error, never an empty one.
func parseIssueReadback(stdout []byte) (issueReadback, error) {
	var resp struct {
		Data struct {
			Repository *struct {
				Issue *struct {
					State       string `json:"state"`
					StateReason string `json:"stateReason"`
					Comments    struct {
						Nodes []struct {
							Body string `json:"body"`
						} `json:"nodes"`
					} `json:"comments"`
					ProjectItems struct {
						Nodes []struct {
							Project struct {
								Number int `json:"number"`
							} `json:"project"`
							// Null when the item has no Status.
							Status *struct {
								Name string `json:"name"`
							} `json:"fieldValueByName"`
						} `json:"nodes"`
					} `json:"projectItems"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return issueReadback{}, fmt.Errorf("parse issue read-back: %w\n%s", err, stdout)
	}
	if resp.Data.Repository == nil || resp.Data.Repository.Issue == nil {
		return issueReadback{}, fmt.Errorf("response has no issue: %s", stdout)
	}
	issue := resp.Data.Repository.Issue
	readback := issueReadback{State: issue.State, StateReason: issue.StateReason, Statuses: map[int]string{}}
	for _, comment := range issue.Comments.Nodes {
		readback.Comments = append(readback.Comments, comment.Body)
	}
	for _, item := range issue.ProjectItems.Nodes {
		status := ""
		if item.Status != nil {
			status = item.Status.Name
		}
		readback.Statuses[item.Project.Number] = status
	}
	return readback, nil
}

func TestParseIssueReadback_ReadsRecordedResponse(t *testing.T) {
	// Recorded stdout of issueReadbackQuery, sent with gh api graphql on
	// 2026-12-24 for closed issue #1116 of this module's own repository, whose
	// board is project number 11.
	recorded := `{"data":{"repository":{"issue":{"state":"CLOSED","stateReason":"COMPLETED","comments":{"nodes":[{"body":"Fixed by #1118 (merged in 88438e2): the site this issue names is now stripped, and the control-character sweep test covers it."}]},"projectItems":{"nodes":[{"project":{"number":11},"fieldValueByName":{"name":"Done"}}]}}}}}`

	issue, err := parseIssueReadback([]byte(recorded))

	if err != nil {
		t.Fatalf("want the issue, got error: %v", err)
	}
	if issue.State != "CLOSED" || issue.StateReason != "COMPLETED" {
		t.Errorf("want CLOSED as COMPLETED, got %q as %q", issue.State, issue.StateReason)
	}
	want := "Fixed by #1118 (merged in 88438e2): the site this issue names is now stripped, and the control-character sweep test covers it."
	if len(issue.Comments) != 1 || issue.Comments[0] != want {
		t.Errorf("want the one comment %q, got %q", want, issue.Comments)
	}
	if len(issue.Statuses) != 1 || issue.Statuses[11] != "Done" {
		t.Errorf("want Status Done on project 11 only, got %v", issue.Statuses)
	}
}

// This response is written by hand, not recorded. It holds what the recorded
// one above does not: two comments, one of two lines, and a second project
// item with no Status.
func TestParseIssueReadback_ReadsStateReasonCommentsAndStatuses(t *testing.T) {
	stdout := `{"data":{"repository":{"issue":{"state":"CLOSED","stateReason":"NOT_PLANNED",` +
		`"comments":{"nodes":[{"body":"first"},{"body":"two\nlines"}]},` +
		`"projectItems":{"nodes":[{"project":{"number":7},"fieldValueByName":{"name":"Done"}},` +
		`{"project":{"number":8},"fieldValueByName":null}]}}}}}`

	issue, err := parseIssueReadback([]byte(stdout))

	if err != nil {
		t.Fatalf("want the issue, got error: %v", err)
	}
	if issue.State != "CLOSED" || issue.StateReason != "NOT_PLANNED" {
		t.Errorf("want CLOSED as NOT_PLANNED, got %q as %q", issue.State, issue.StateReason)
	}
	if want := "first|two\nlines"; strings.Join(issue.Comments, "|") != want {
		t.Errorf("want comments %q, got %q", want, issue.Comments)
	}
	if len(issue.Statuses) != 2 || issue.Statuses[7] != "Done" || issue.Statuses[8] != "" {
		t.Errorf("want Status Done on project 7 and none on project 8, got %v", issue.Statuses)
	}
}

// These responses are written by hand, not recorded.
func TestParseIssueReadback_MissingIssueIsAnError(t *testing.T) {
	for name, stdout := range map[string]string{
		"no repository": `{"data":{"repository":null}}`,
		"no issue":      `{"data":{"repository":{"issue":null}}}`,
		"not JSON":      `HTTP 502`,
	} {
		if issue, err := parseIssueReadback([]byte(stdout)); err == nil {
			t.Errorf("%s: want an error, got %+v", name, issue)
		}
	}
}

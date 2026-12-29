//go:build e2e

package e2e

// Live test of gh pmu comment (#1120). readIssueUntil, in close_test.go, does
// the read-back.
//
// @covers #1120

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
)

// TestCommentPostsBody posts a multi-line comment and reads the same text back
// through the API.
func TestCommentPostsBody(t *testing.T) {
	cfg := setupTestConfig(t)
	number := createTestIssue(t, cfg, "Comment Test")
	defer runCleanupAfterTest(t, number)

	body := fmt.Sprintf("Comment on #%d (e2e)\n\n- **bold**, `code` and \"quotes\"\n- accented é and 日本語", number)
	result := runPMU(t, cfg.Dir, "comment", strconv.Itoa(number), "--body", body)
	assertExitCode(t, result, 0)

	issue := readIssueUntil(t, userFixture.Repo, number, func(i issueReadback) bool {
		return slices.Contains(i.Comments, body)
	})
	if !slices.Contains(issue.Comments, body) {
		t.Errorf("Expected issue #%d to have the comment %q, got %q\n%s", number, body, issue.Comments, describeResult(result))
	}
}

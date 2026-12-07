//go:build integration

package cmd

import (
	"fmt"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/testutil"
)

// TestUpdateIssueBody_Integration_EmptyBodyClearsIt is the live check #1058
// asks for: UpdateIssueInput sends an empty body as "" (#1030), and the vendored
// schema allows that, but only a real mutation shows GitHub's updateIssue
// clears the body on "" rather than ignoring or rejecting it.
func TestUpdateIssueBody_Integration_EmptyBodyClearsIt(t *testing.T) {
	env := testutil.RequireTestEnv(t)
	client := testutil.SetupTestClient(t)

	// CreateTestIssue gives the issue a non-empty body.
	title := fmt.Sprintf("Test Issue - ClearBody - %d", testUniqueID())
	issueNum, cleanup := testutil.CreateTestIssue(t, title)
	defer cleanup()

	before, err := client.GetIssue(env.RepoOwner, env.RepoName, issueNum)
	if err != nil {
		t.Fatalf("failed to read issue #%d: %v", issueNum, err)
	}
	if before.Body == "" {
		t.Fatalf("issue #%d: expected a body to clear, got none", issueNum)
	}

	if err := client.UpdateIssueBody(before.ID, ""); err != nil {
		t.Fatalf("UpdateIssueBody(%s, \"\"): %v", before.ID, err)
	}

	after, err := client.GetIssue(env.RepoOwner, env.RepoName, issueNum)
	if err != nil {
		t.Fatalf("failed to re-read issue #%d: %v", issueNum, err)
	}
	if after.Body != "" {
		t.Errorf("issue #%d: expected an empty body after UpdateIssueBody(id, \"\"), got %q", issueNum, after.Body)
	}
}

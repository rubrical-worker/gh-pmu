//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// readLabelDescription reads a label's description straight from the REST API
// with gh, independently of the gh pmu code under test.
func readLabelDescription(t *testing.T, repo, name string) string {
	t.Helper()

	stdout, stderr, err := runGH("api", fmt.Sprintf("repos/%s/labels/%s", repo, name), "--jq", ".description")
	if err != nil {
		t.Fatalf("Failed to read label %q: %v\nStderr: %s", name, err, stderr)
	}
	// The REST API reports a cleared description as null or "", which --jq
	// prints as "null" or an empty line respectively.
	desc := strings.TrimSpace(string(stdout))
	if desc == "null" {
		return ""
	}
	return desc
}

// TestLabelUpdate_EmptyDescriptionClearsIt is the live check #1058 asks for:
// UpdateLabelInput sends an empty description as "" (#1030), and the vendored
// schema allows that, but only a real mutation shows GitHub's updateLabel
// clears the description on "" rather than ignoring or rejecting it.
func TestLabelUpdate_EmptyDescriptionClearsIt(t *testing.T) {
	cfg := setupTestConfig(t)
	repo := userFixture.Repo

	// Unique, space-free name: it goes into the REST path unescaped.
	name := fmt.Sprintf("e2e-clear-desc-%d", time.Now().UnixNano())

	add := runPMU(t, cfg.Dir, "label", "add", name,
		"--color", "ededed",
		"--description", "E2E description to be cleared",
		"--repo", repo,
	)
	assertExitCode(t, add, 0)
	t.Cleanup(func() {
		del := runPMU(t, cfg.Dir, "label", "delete", name, "--repo", repo)
		if del.ExitCode != 0 {
			t.Logf("Warning: failed to delete label %q: %s", name, describeResult(del))
		}
	})

	// Baseline: the description is there to clear.
	if got := readLabelDescription(t, repo, name); got != "E2E description to be cleared" {
		t.Fatalf("label %q: expected the description it was created with, got %q", name, got)
	}

	update := runPMU(t, cfg.Dir, "label", "update", name, "--description", "", "--repo", repo)
	assertExitCode(t, update, 0)

	if got := readLabelDescription(t, repo, name); got != "" {
		t.Errorf("label %q: expected an empty description after update --description \"\", got %q", name, got)
	}
}

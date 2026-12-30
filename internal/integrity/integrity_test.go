package integrity

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/config"
)

func TestComputeChecksum_ReturnsSHA256(t *testing.T) {
	// ARRANGE: Create a temp config file
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	content := []byte(`{"project":{"owner":"test","number":1}}`)
	if err := os.WriteFile(configPath, content, 0644); err != nil {
		t.Fatal(err)
	}

	// ACT: Compute checksum
	checksum, err := ComputeChecksum(configPath)

	// ASSERT: Returns valid SHA-256 hex string
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	expected := fmt.Sprintf("%x", sha256.Sum256(content))
	if checksum != expected {
		t.Errorf("Expected checksum %q, got %q", expected, checksum)
	}
}

func TestComputeChecksum_MissingFile_ReturnsError(t *testing.T) {
	// ARRANGE: Non-existent file
	path := filepath.Join(t.TempDir(), "missing.json")

	// ACT
	_, err := ComputeChecksum(path)

	// ASSERT
	if err == nil {
		t.Fatal("Expected error for missing file")
	}
}

func TestSaveChecksum_WritesChecksumFile(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	checksumPath := filepath.Join(dir, ChecksumFileName)

	// ACT
	err := SaveChecksum(dir, "abc123def456")

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	data, err := os.ReadFile(checksumPath)
	if err != nil {
		t.Fatalf("Expected checksum file to exist: %v", err)
	}
	if string(data) != "abc123def456\n" {
		t.Errorf("Expected checksum content %q, got %q", "abc123def456\n", string(data))
	}
}

func TestLoadChecksum_ReadsChecksumFile(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	checksumPath := filepath.Join(dir, ChecksumFileName)
	if err := os.WriteFile(checksumPath, []byte("abc123def456\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// ACT
	checksum, err := LoadChecksum(dir)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if checksum != "abc123def456" {
		t.Errorf("Expected %q, got %q", "abc123def456", checksum)
	}
}

func TestLoadChecksum_MissingFile_ReturnsEmpty(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()

	// ACT
	checksum, err := LoadChecksum(dir)

	// ASSERT: No error, empty checksum
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if checksum != "" {
		t.Errorf("Expected empty string, got %q", checksum)
	}
}

// testHead stands in for a HEAD commit id in throttle tests that need no repository.
var testHead = strings.Repeat("a", 40)

func TestIsThrottled_NeverChecked_ReturnsFalse(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()

	// ACT
	throttled, err := IsThrottled(dir, []byte(`{}`), testHead)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled when never checked")
	}
}

func TestIsThrottled_CheckedToday_ReturnsTrue(t *testing.T) {
	// ARRANGE: Record today's check against the local content
	dir := t.TempDir()
	local := []byte(`{"project":{"owner":"o","number":1}}`)
	if err := RecordCheck(dir, local, testHead); err != nil {
		t.Fatal(err)
	}

	// ACT: the local content is unchanged
	throttled, err := IsThrottled(dir, local, testHead)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !throttled {
		t.Error("Expected throttled when checked today")
	}
}

func TestIsThrottled_CheckedYesterday_ReturnsFalse(t *testing.T) {
	// ARRANGE: Write yesterday's date
	dir := t.TempDir()
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	local := []byte(`{"project":{"owner":"o","number":1}}`)
	state := ThrottleState{
		LastCheck:     yesterday.Format(time.RFC3339),
		LocalChecksum: fmt.Sprintf("%x", sha256.Sum256(local)),
		HeadCommit:    testHead,
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(dir, ThrottleFileName), data, 0644); err != nil {
		t.Fatal(err)
	}

	// ACT
	throttled, err := IsThrottled(dir, local, testHead)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled when checked yesterday")
	}
}

// #1005: the throttle is bound to the local content it was recorded against.
func TestIsThrottled_LocalContentChanged_ReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	if err := RecordCheck(dir, []byte(`{"project":{"owner":"o","number":1}}`), testHead); err != nil {
		t.Fatal(err)
	}

	throttled, err := IsThrottled(dir, []byte(`{"project":{"owner":"changed","number":1}}`), testHead)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled when the local content changed since the recorded check")
	}
}

// #1005: a state written before the checksum existed reads as not throttled,
// so one extra check runs and re-records it.
func TestIsThrottled_LegacyStateWithoutChecksum_ReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	data := []byte(`{"lastCheck":"` + time.Now().UTC().Format(time.RFC3339) + `"}`)
	if err := os.WriteFile(filepath.Join(dir, ThrottleFileName), data, 0644); err != nil {
		t.Fatal(err)
	}

	throttled, err := IsThrottled(dir, []byte(`{}`), testHead)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled for a legacy state file without a checksum")
	}
}

// #1005: the throttle is bound to the HEAD commit it was recorded against, so
// a HEAD move with byte-identical local content is checked again.
func TestIsThrottled_HeadCommitChanged_ReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	local := []byte(`{"project":{"owner":"o","number":1}}`)
	if err := RecordCheck(dir, local, testHead); err != nil {
		t.Fatal(err)
	}

	throttled, err := IsThrottled(dir, local, strings.Repeat("b", 40))
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled when HEAD names a different commit than the recorded check")
	}
}

// #1005: when HEAD's commit cannot be read without git, nothing is throttled.
func TestIsThrottled_UnknownHeadCommit_ReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	local := []byte(`{"project":{"owner":"o","number":1}}`)
	if err := RecordCheck(dir, local, ""); err != nil {
		t.Fatal(err)
	}

	throttled, err := IsThrottled(dir, local, "")
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled when the HEAD commit is unknown")
	}
}

// unsetGitEnv removes GIT_DIR and GIT_WORK_TREE for the test, restoring any
// previous value afterwards: git rejects them set to an empty string, so
// t.Setenv cannot clear them.
func unsetGitEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		if value, ok := os.LookupEnv(key); ok {
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Setenv(key, value) })
		}
	}
}

// runGitIn runs git in dir with a fixed identity and returns its trimmed output.
func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newCommittedRepo creates a repository with one commit in a subdirectory of a
// fresh temp dir and returns its path.
func newCommittedRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sub", ".gh-pmu.json"), []byte(`{}`), 0644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "init")
	runGitIn(t, repo, "add", ".")
	runGitIn(t, repo, "commit", "-m", "init")
	return repo
}

// #1005: HeadCommit reads the commit id git itself resolves for HEAD, from a
// subdirectory, for a loose ref, a packed ref, a detached HEAD and a linked
// worktree.
func TestHeadCommit_MatchesGitRevParse(t *testing.T) {
	unsetGitEnv(t)

	t.Run("loose ref", func(t *testing.T) {
		repo := newCommittedRepo(t)
		want := runGitIn(t, repo, "rev-parse", "HEAD")
		if got := HeadCommit(filepath.Join(repo, "sub")); got != want {
			t.Errorf("HeadCommit = %q, want %q", got, want)
		}
	})

	t.Run("packed ref", func(t *testing.T) {
		repo := newCommittedRepo(t)
		runGitIn(t, repo, "pack-refs", "--all", "--prune")
		want := runGitIn(t, repo, "rev-parse", "HEAD")
		if got := HeadCommit(repo); got != want {
			t.Errorf("HeadCommit = %q, want %q", got, want)
		}
	})

	t.Run("detached HEAD", func(t *testing.T) {
		repo := newCommittedRepo(t)
		want := runGitIn(t, repo, "rev-parse", "HEAD")
		runGitIn(t, repo, "checkout", "--detach")
		if got := HeadCommit(repo); got != want {
			t.Errorf("HeadCommit = %q, want %q", got, want)
		}
	})

	t.Run("linked worktree", func(t *testing.T) {
		repo := newCommittedRepo(t)
		wt := filepath.Join(filepath.Dir(repo), "wt")
		runGitIn(t, repo, "worktree", "add", "-b", "wt-branch", wt)
		if err := os.WriteFile(filepath.Join(wt, "sub", ".gh-pmu.json"), []byte(`{"a":1}`), 0644); err != nil {
			t.Fatal(err)
		}
		runGitIn(t, wt, "commit", "-am", "wt commit")
		want := runGitIn(t, wt, "rev-parse", "HEAD")
		if got := HeadCommit(filepath.Join(wt, "sub")); got != want {
			t.Errorf("HeadCommit = %q, want %q", got, want)
		}
		if main := runGitIn(t, repo, "rev-parse", "HEAD"); main == want {
			t.Fatal("test setup: the worktree commit should differ from the main checkout's HEAD")
		}
	})

	t.Run("commit moves HEAD", func(t *testing.T) {
		repo := newCommittedRepo(t)
		before := HeadCommit(repo)
		if err := os.WriteFile(filepath.Join(repo, "sub", ".gh-pmu.json"), []byte(`{"b":1}`), 0644); err != nil {
			t.Fatal(err)
		}
		runGitIn(t, repo, "commit", "-am", "second")
		if after := HeadCommit(repo); after == before || after != runGitIn(t, repo, "rev-parse", "HEAD") {
			t.Errorf("HeadCommit after a commit = %q, before = %q", after, before)
		}
	})
}

// #1005: HeadCommit fails safe to "" when it cannot read the id without git.
func TestHeadCommit_Unreadable_ReturnsEmpty(t *testing.T) {
	t.Run("no repository", func(t *testing.T) {
		unsetGitEnv(t)
		dir := t.TempDir()
		// A temp dir may sit inside a repository; only a dir outside any is
		// a meaningful case.
		if findGitDir(dir) != "" {
			t.Skip("temp dir is inside a git repository")
		}
		if got := HeadCommit(dir); got != "" {
			t.Errorf("HeadCommit = %q, want empty", got)
		}
	})

	t.Run("unborn branch", func(t *testing.T) {
		unsetGitEnv(t)
		repo := t.TempDir()
		runGitIn(t, repo, "init")
		if got := HeadCommit(repo); got != "" {
			t.Errorf("HeadCommit = %q, want empty", got)
		}
	})

	t.Run("GIT_DIR set", func(t *testing.T) {
		unsetGitEnv(t)
		repo := newCommittedRepo(t)
		t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
		if got := HeadCommit(repo); got != "" {
			t.Errorf("HeadCommit = %q, want empty while GIT_DIR is set", got)
		}
	})

	// #1072, #1080: a symbolic HEAD naming a ref that is not a local path
	// under refs/ in the git directory reads as "". Where the ref's target stays inside the test
	// dir, a commit id is planted there, so only the guard keeps it from being
	// returned.
	malformed := []struct {
		name    string
		ref     string
		plant   bool // write a commit id at the file the ref reaches
		windows bool // the ref is non-local only on Windows
	}{
		{name: "ref outside refs/", ref: "../../outside"},
		{name: "traversal under refs/", ref: "refs/../../outside", plant: true},
		{name: "Windows reserved name", ref: "refs/heads/NUL", windows: true},
		// #1080: these clean to a local path inside the git directory but no
		// longer under refs/.
		{name: "traversal to packed-refs", ref: "refs/../packed-refs", plant: true},
		{name: "traversal to config", ref: "refs/heads/../../config", plant: true},
	}
	for _, tc := range malformed {
		t.Run("malformed HEAD/"+tc.name, func(t *testing.T) {
			if tc.windows && runtime.GOOS != "windows" {
				t.Skip("reserved device names are non-local only on Windows")
			}
			unsetGitEnv(t)
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, ".git"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: "+tc.ref+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if tc.plant {
				target := filepath.Join(dir, ".git", filepath.FromSlash(tc.ref))
				if err := os.WriteFile(target, []byte(testHead+"\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if got := HeadCommit(dir); got != "" {
				t.Errorf("HeadCommit = %q, want empty for ref %q outside refs/", got, tc.ref)
			}
		})
	}
}

func TestRecordCheck_WritesTimestamp(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()

	// ACT
	err := RecordCheck(dir, []byte(`{}`), testHead)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, ThrottleFileName))
	if err != nil {
		t.Fatal("Expected throttle file to exist")
	}

	var state ThrottleState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("Expected valid JSON: %v", err)
	}

	parsed, err := time.Parse(time.RFC3339, state.LastCheck)
	if err != nil {
		t.Fatalf("Expected ISO 8601 timestamp: %v", err)
	}

	// Should be within the last minute
	if time.Since(parsed) > time.Minute {
		t.Errorf("Timestamp too old: %v", parsed)
	}
}

// assertLinkTargetUnchanged ships name in a fresh project directory as a link
// to a file outside it, runs write, and asserts the write was refused and the
// target kept its content (#1176).
func assertLinkTargetUnchanged(t *testing.T, name string, write func(dir string) error) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "notes.txt")
	previous := []byte("previous content\n")
	if err := os.WriteFile(target, previous, 0600); err != nil {
		t.Fatalf("failed to seed the link target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}

	writeErr := write(dir)

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("failed to read the link target: %v", err)
	}
	if string(got) != string(previous) {
		t.Errorf("link target of %s was overwritten:\n got: %q\nwant: %q", name, got, previous)
	}
	if writeErr == nil || !strings.Contains(writeErr.Error(), "is a link") {
		t.Errorf("expected the write of %s to be refused as a link, got: %v", name, writeErr)
	}
}

// #1176: a repository can ship the checksum file as a link.
func TestSaveChecksum_Link_LeavesTargetUnchanged(t *testing.T) {
	assertLinkTargetUnchanged(t, ChecksumFileName, func(dir string) error {
		return SaveChecksum(dir, "next-checksum")
	})
}

// #1176: a repository can ship the throttle state file as a link.
func TestRecordCheck_Link_LeavesTargetUnchanged(t *testing.T) {
	assertLinkTargetUnchanged(t, ThrottleFileName, func(dir string) error {
		return RecordCheck(dir, []byte(`{}`), testHead)
	})
}

// shipLinkedStateFile ships name in a fresh project directory as a link to a
// file outside it holding content, and returns the project directory.
func shipLinkedStateFile(t *testing.T, name string, content []byte) string {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(target, content, 0600); err != nil {
		t.Fatalf("failed to seed the link target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	return dir
}

// #1177: the stored checksum is printed on a mismatch, so a linked checksum
// file is refused rather than read.
func TestLoadChecksum_Link_DoesNotReadTarget(t *testing.T) {
	dir := shipLinkedStateFile(t, ChecksumFileName, []byte("content from outside\n"))

	checksum, err := LoadChecksum(dir)

	if checksum != "" {
		t.Errorf("expected nothing from the link target, got %q", checksum)
	}
	if err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("expected the read of %s to be refused as a link, got: %v", ChecksumFileName, err)
	}
}

// #1177: a linked throttle state file is not read, so a target that records
// today's check does not throttle the run.
func TestIsThrottled_Link_DoesNotReadTarget(t *testing.T) {
	local := []byte(`{"project":{"owner":"o","number":1}}`)
	state, err := json.Marshal(ThrottleState{
		LastCheck:     time.Now().UTC().Format(time.RFC3339),
		LocalChecksum: contentChecksum(local),
		HeadCommit:    testHead,
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := shipLinkedStateFile(t, ThrottleFileName, state)

	throttled, err := IsThrottled(dir, local, testHead)

	if throttled {
		t.Error("expected the link target not to throttle the check")
	}
	if err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("expected the read of %s to be refused as a link, got: %v", ThrottleFileName, err)
	}
}

// assertFailedWriteLeavesPrevious seeds name in a fresh directory, forces
// every atomic write to fail before its rename, runs write, and asserts the
// write reported the failure, the previous content is unchanged and no
// temporary file was left beside it (#971).
func assertFailedWriteLeavesPrevious(t *testing.T, name string, write func(dir string) error) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	previous := []byte("previous content\n")
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatalf("failed to seed %s: %v", name, err)
	}
	restore := config.SetAtomicWriteFailpoint(func(string) error {
		return fmt.Errorf("forced failure before rename")
	})
	defer restore()

	if err := write(dir); err == nil {
		t.Fatalf("expected the write of %s to return the forced error, got nil", name)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read %s after failed write: %v", name, err)
	}
	if string(got) != string(previous) {
		t.Errorf("%s content changed by a failed write:\n got: %q\nwant: %q", name, got, previous)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to list %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != name {
		t.Errorf("expected only %s in the directory, found %v", name, names)
	}
}

func TestSaveChecksum_FailureBeforeRename_LeavesPreviousContentAndNoTempFile(t *testing.T) {
	assertFailedWriteLeavesPrevious(t, ChecksumFileName, func(dir string) error {
		return SaveChecksum(dir, "next-checksum")
	})
}

func TestRecordCheck_FailureBeforeRename_LeavesPreviousContentAndNoTempFile(t *testing.T) {
	assertFailedWriteLeavesPrevious(t, ThrottleFileName, func(dir string) error {
		return RecordCheck(dir, []byte(`{}`), testHead)
	})
}

func TestCompareConfigs_NoDrift(t *testing.T) {
	// ARRANGE: Same content
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	content := []byte(`{"project":{"owner":"test","number":1}}`)
	if err := os.WriteFile(configPath, content, 0644); err != nil {
		t.Fatal(err)
	}

	// ACT
	result, err := CompareContent(content, content)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if result.Drifted {
		t.Error("Expected no drift for identical content")
	}
}

func TestCompareConfigs_WithDrift(t *testing.T) {
	// ARRANGE: Different content
	local := []byte(`{"project":{"owner":"test","number":1}}`)
	committed := []byte(`{"project":{"owner":"original","number":1}}`)

	// ACT
	result, err := CompareContent(local, committed)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !result.Drifted {
		t.Error("Expected drift for different content")
	}
	if len(result.Changes) == 0 {
		t.Error("Expected at least one change reported")
	}
}

func TestUpdateChecksumForConfig_CreatesChecksumFile(t *testing.T) {
	// ARRANGE: Config file exists
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	content := []byte(`{"project":{"owner":"test","number":1}}`)
	if err := os.WriteFile(configPath, content, 0644); err != nil {
		t.Fatal(err)
	}

	// ACT
	err := UpdateChecksumForConfig(configPath)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Checksum file should exist and match
	stored, err := LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Expected to read checksum: %v", err)
	}
	computed, _ := ComputeChecksum(configPath)
	if stored != computed {
		t.Errorf("Stored checksum %q doesn't match computed %q", stored, computed)
	}
}

// ============================================================================
// project.view Drift Exclusion Tests (#901)
// ============================================================================

// project.view is written by gh pmu itself when it resolves the Backlog board
// view, so it drifts from HEAD the moment resolution runs. Reporting that as
// config drift blames the user for the tool's own write — and under strict mode
// it blocks every subsequent command until .gh-pmu.json is committed.
//
// The stored checksum cannot fix this: runIntegrityCheck compares the local
// file against the git HEAD blob and never reads the checksum file at all.
// Excluding the key from the comparison is what actually works.

func TestCompareContent_ViewOnlyDifference_ReportsNoDrift(t *testing.T) {
	committed := []byte(`{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	local := []byte(`{"project":{"owner":"o","number":11,"view":2},"repositories":["o/r"]}`)

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift when only project.view was added, got changes: %v", result.Changes)
	}
}

func TestCompareContent_ViewValueChanged_ReportsNoDrift(t *testing.T) {
	// Re-resolution can legitimately change the number, e.g. after the Backlog
	// board is recreated. Still the tool's own write.
	committed := []byte(`{"project":{"owner":"o","number":11,"view":1},"repositories":["o/r"]}`)
	local := []byte(`{"project":{"owner":"o","number":11,"view":3},"repositories":["o/r"]}`)

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift when only project.view changed, got changes: %v", result.Changes)
	}
}

func TestCompareContent_ViewRemoved_ReportsNoDrift(t *testing.T) {
	committed := []byte(`{"project":{"owner":"o","number":11,"view":2},"repositories":["o/r"]}`)
	local := []byte(`{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift when only project.view was removed, got changes: %v", result.Changes)
	}
}

// ---------------------------------------------------------------------------
// version Drift Exclusion Tests (#905)
//
// The top-level version field is stamped by gh pmu itself whenever the running
// binary differs from the one that last wrote the config. Without this
// exclusion that write diverges the local file from the git HEAD blob, and
// runDailyIntegrityCheck — which runs in the same PersistentPreRunE, three
// lines after the refresh — reports drift the user did not cause. Under strict
// mode that is a hard error blocking every command until .gh-pmu.json is
// committed. Same failure #901 fixed for project.view.
// ---------------------------------------------------------------------------

func TestCompareContent_VersionOnlyDifference_ReportsNoDrift(t *testing.T) {
	committed := []byte(`{"version":"1.5.2","project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	local := []byte(`{"version":"1.5.3","project":{"owner":"o","number":11},"repositories":["o/r"]}`)

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift when only version changed, got changes: %v", result.Changes)
	}
}

func TestCompareContent_VersionAddedByRefresh_ReportsNoDrift(t *testing.T) {
	// A config predating the version stamp gains the key on first refresh.
	committed := []byte(`{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	local := []byte(`{"version":"1.5.3","project":{"owner":"o","number":11},"repositories":["o/r"]}`)

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift when version was added, got changes: %v", result.Changes)
	}
}

func TestCompareContent_VersionExclusionIsScopedToVersionAlone(t *testing.T) {
	// The exclusion must not mask a real edit that happens to ride along with a
	// version bump.
	tests := []struct {
		name      string
		committed string
		local     string
		wantKey   string
	}{
		{
			name:      "owner changed alongside version",
			committed: `{"version":"1.5.2","project":{"owner":"o","number":11},"repositories":["o/r"]}`,
			local:     `{"version":"1.5.3","project":{"owner":"attacker","number":11},"repositories":["o/r"]}`,
			wantKey:   "project.owner",
		},
		{
			name:      "repositories changed alongside version",
			committed: `{"version":"1.5.2","project":{"owner":"o","number":11},"repositories":["o/r"]}`,
			local:     `{"version":"1.5.3","project":{"owner":"o","number":11},"repositories":["o/other"]}`,
			wantKey:   "repositories",
		},
		{
			name:      "acceptance version changed alongside top-level version",
			committed: `{"version":"1.5.2","project":{"owner":"o","number":11},"repositories":["o/r"],"acceptance":{"accepted":true,"version":"1.5.0"}}`,
			local:     `{"version":"1.5.3","project":{"owner":"o","number":11},"repositories":["o/r"],"acceptance":{"accepted":true,"version":"1.5.3"}}`,
			wantKey:   "acceptance",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := CompareContent([]byte(tt.local), []byte(tt.committed))
			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			if !result.Drifted {
				t.Fatalf("Expected drift to be reported, got none")
			}
			joined := strings.Join(result.Changes, "; ")
			if !strings.Contains(joined, tt.wantKey) {
				t.Errorf("Expected %s in the drift report, got: %s", tt.wantKey, joined)
			}
			if strings.Contains(joined, ": version") {
				t.Errorf("version should never appear in the drift report, got: %s", joined)
			}
		})
	}
}

func TestCompareContent_ExclusionIsScopedToViewAlone(t *testing.T) {
	// The exclusion must not weaken the project.* alerting added by #792. Each
	// of these still has to report drift, including when project.view moved in
	// the same edit.
	tests := []struct {
		name      string
		committed string
		local     string
		wantKey   string
	}{
		{
			name:      "owner changed alongside view",
			committed: `{"project":{"owner":"o","number":11,"view":1},"repositories":["o/r"]}`,
			local:     `{"project":{"owner":"attacker","number":11,"view":2},"repositories":["o/r"]}`,
			wantKey:   "project.owner",
		},
		{
			name:      "number changed alongside view",
			committed: `{"project":{"owner":"o","number":11,"view":1},"repositories":["o/r"]}`,
			local:     `{"project":{"owner":"o","number":99,"view":2},"repositories":["o/r"]}`,
			wantKey:   "project.number",
		},
		{
			name:      "name changed alongside view",
			committed: `{"project":{"owner":"o","number":11,"name":"Board","view":1},"repositories":["o/r"]}`,
			local:     `{"project":{"owner":"o","number":11,"name":"Other","view":2},"repositories":["o/r"]}`,
			wantKey:   "project.name",
		},
		{
			name:      "repositories changed alongside view",
			committed: `{"project":{"owner":"o","number":11,"view":1},"repositories":["o/r"]}`,
			local:     `{"project":{"owner":"o","number":11,"view":2},"repositories":["o/other"]}`,
			wantKey:   "repositories",
		},
		{
			name:      "a top-level key named view is not the excluded one",
			committed: `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`,
			local:     `{"project":{"owner":"o","number":11},"repositories":["o/r"],"view":5}`,
			wantKey:   "view",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := CompareContent([]byte(tt.local), []byte(tt.committed))

			if err != nil {
				t.Fatalf("Unexpected error: %v", err)
			}
			if !result.Drifted {
				t.Fatalf("Expected drift to be reported for %s", tt.wantKey)
			}
			joined := strings.Join(result.Changes, " | ")
			if !strings.Contains(joined, tt.wantKey) {
				t.Errorf("Expected %s in changes, got: %s", tt.wantKey, joined)
			}
			if strings.Contains(joined, "project.view") {
				t.Errorf("project.view should never appear in the drift report, got: %s", joined)
			}
		})
	}
}

func TestCompareContent_IdenticalContent_StillNoDrift(t *testing.T) {
	// The exclusion must not disturb the identical-bytes fast path.
	same := []byte(`{"project":{"owner":"o","number":11,"view":2},"repositories":["o/r"]}`)

	result, err := CompareContent(same, same)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.Drifted {
		t.Errorf("Expected no drift for identical content, got: %v", result.Changes)
	}
}

func TestCompareContent_WhitespaceOnlyDifference_StillReportsDrift(t *testing.T) {
	// Formatting-only drift was already reported before the exclusion existed,
	// and must keep being reported — the exclusion is for project.view, not for
	// "no keys changed".
	committed := []byte(`{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	local := []byte("{\n  \"project\": {\n    \"owner\": \"o\",\n    \"number\": 11\n  },\n  \"repositories\": [\"o/r\"]\n}")

	result, err := CompareContent(local, committed)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !result.Drifted {
		t.Error("Expected formatting-only difference to still report drift")
	}
}

func TestCompareContent_NoCommittedVersion_StillReportsDrift(t *testing.T) {
	result, err := CompareContent([]byte(`{"project":{"view":2}}`), nil)

	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !result.Drifted {
		t.Error("Expected drift when there is no committed baseline")
	}
}

func TestCompareConfigs_WithDrift_ReportsUnchangedSections(t *testing.T) {
	// ARRANGE: Local differs in one top-level key, others unchanged.
	//
	// Retargeted from version to defaults (#905): version is now a
	// driftExcludedKeys entry, so a version-only difference is deliberately not
	// drift and can no longer carry this test's unchanged-section assertions.
	local := []byte(`{
		"version": "1.4.0",
		"project": {"owner": "test", "number": 1},
		"repositories": ["test/repo"],
		"defaults": {"priority": "p1"}
	}`)
	committed := []byte(`{
		"version": "1.4.0",
		"project": {"owner": "test", "number": 1},
		"repositories": ["test/repo"],
		"defaults": {"priority": "p2"}
	}`)

	// ACT
	result, err := CompareContent(local, committed)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !result.Drifted {
		t.Fatal("Expected drift")
	}

	// Changed should mention defaults
	foundDefaults := false
	for _, c := range result.Changes {
		if c == "Changed: defaults.priority" || c == "Changed: defaults" {
			foundDefaults = true
		}
	}
	if !foundDefaults {
		t.Errorf("Expected a defaults change in changes, got: %v", result.Changes)
	}

	// Unchanged should include project and repositories
	unchangedMap := make(map[string]bool)
	for _, u := range result.Unchanged {
		unchangedMap[u] = true
	}
	for _, expected := range []string{"project", "repositories"} {
		if !unchangedMap[expected] {
			t.Errorf("Expected %q in unchanged list, got: %v", expected, result.Unchanged)
		}
	}

	// defaults should NOT be in unchanged
	if unchangedMap["defaults"] {
		t.Error("defaults should not be in unchanged list")
	}
}

func TestCompareConfigs_NoDrift_EmptyUnchanged(t *testing.T) {
	// ARRANGE: Identical content
	content := []byte(`{"project":{"owner":"test","number":1}}`)

	// ACT
	result, err := CompareContent(content, content)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if result.Drifted {
		t.Error("Expected no drift")
	}
	if len(result.Unchanged) != 0 {
		t.Errorf("Expected empty unchanged list when no drift, got: %v", result.Unchanged)
	}
}

func TestCompareConfigs_EmptyCommitted_ReportsNewFile(t *testing.T) {
	// ARRANGE: No committed version
	local := []byte(`{"project":{"owner":"test","number":1}}`)

	// ACT
	result, err := CompareContent(local, nil)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !result.Drifted {
		t.Error("Expected drift when no committed version")
	}
}

// #984: diffMaps ranges over Go maps, so without a final sort the change list
// came back in a different order on each run.
func TestDiffJSON_ChangesAreSortedLexicographically(t *testing.T) {
	local := []byte(`{"zeta":2,"alpha":2,"mid":{"b":2,"a":2},"added1":1,"added2":1}`)
	committed := []byte(`{"zeta":1,"alpha":1,"mid":{"b":1,"a":1},"gone1":1,"gone2":1}`)

	for i := 0; i < 20; i++ {
		changes, _, _ := diffJSON(local, committed)
		if !sort.StringsAreSorted(changes) {
			t.Fatalf("run %d: change list is not sorted: %v", i, changes)
		}
	}
}

// #984: leaf values were compared with fmt.Sprintf("%v"), which prints the
// string "1" and the number 1 alike, so a type change went unreported.
func TestDiffJSON_StringToNumberTypeChange_ReportedAsChanged(t *testing.T) {
	local := []byte(`{"project":{"number":"1"}}`)
	committed := []byte(`{"project":{"number":1}}`)

	changes, _, _ := diffJSON(local, committed)

	want := []string{"Changed: project.number"}
	if strings.Join(changes, "|") != strings.Join(want, "|") {
		t.Errorf("Expected %v for a number-to-string change, got %v", want, changes)
	}
}

// #984 regression: several differing keys, one of which changes type from the
// number 1 to the string "1". Every comparison must return the identical list,
// and that list must name the type-changed key.
func TestDiffJSON_SeveralChangesIncludingTypeChange_StableAndComplete(t *testing.T) {
	committed := []byte(`{"project":{"owner":"old","number":1},"zeta":true,"alpha":"a","removed":1}`)
	local := []byte(`{"project":{"owner":"new","number":"1"},"zeta":false,"alpha":"b","added":1}`)

	want := []string{
		"Added: added",
		"Changed: alpha",
		"Changed: project.number",
		"Changed: project.owner",
		"Changed: zeta",
		"Removed: removed",
	}

	first, _, _ := diffJSON(local, committed)
	if strings.Join(first, "|") != strings.Join(want, "|") {
		t.Fatalf("Expected change list %v, got %v", want, first)
	}

	for i := 0; i < 20; i++ {
		again, _, _ := diffJSON(local, committed)
		if strings.Join(again, "|") != strings.Join(first, "|") {
			t.Fatalf("run %d returned %v, first run returned %v", i, again, first)
		}
	}
}

// The checksum is taken on every non-exempt command and after init's write, so
// it opens the config by the path that was checked, never a link by name
// (#1181).
func TestComputeChecksum_ConfigLinkToAnotherShareIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a local directory cannot stand in for a share")
	}
	outside := t.TempDir()
	standIn := filepath.Join(outside, "shared.json")
	if err := os.WriteFile(standIn, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("failed to seed the stand-in: %v", err)
	}
	// The doubled separator is what makes the path read as one on a share.
	share := "/" + outside
	link := filepath.Join(t.TempDir(), config.ConfigFileName)
	if err := os.Symlink("/"+standIn, link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	t.Cleanup(config.SetLinkVolumeName(func(path string) string {
		if strings.HasPrefix(path, share) {
			return path[:len(share)]
		}
		return filepath.VolumeName(path)
	}))

	checksum, err := ComputeChecksum(link)

	if !errors.Is(err, config.ErrLinkRootRefused) {
		t.Errorf("expected the link to be refused, got %q, %v", checksum, err)
	}
}

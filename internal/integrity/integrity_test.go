package integrity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

func TestIsThrottled_NeverChecked_ReturnsFalse(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()

	// ACT
	throttled, err := IsThrottled(dir, []byte(`{}`))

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
	if err := RecordCheck(dir, local); err != nil {
		t.Fatal(err)
	}

	// ACT: the local content is unchanged
	throttled, err := IsThrottled(dir, local)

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
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(dir, ThrottleFileName), data, 0644); err != nil {
		t.Fatal(err)
	}

	// ACT
	throttled, err := IsThrottled(dir, local)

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
	if err := RecordCheck(dir, []byte(`{"project":{"owner":"o","number":1}}`)); err != nil {
		t.Fatal(err)
	}

	throttled, err := IsThrottled(dir, []byte(`{"project":{"owner":"changed","number":1}}`))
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

	throttled, err := IsThrottled(dir, []byte(`{}`))
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if throttled {
		t.Error("Expected not throttled for a legacy state file without a checksum")
	}
}

func TestRecordCheck_WritesTimestamp(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()

	// ACT
	err := RecordCheck(dir, []byte(`{}`))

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
		return RecordCheck(dir, []byte(`{}`))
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

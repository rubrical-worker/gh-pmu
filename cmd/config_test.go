package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	"github.com/spf13/cobra"
)

func TestConfigVerify_NoConfig_ReturnsError(t *testing.T) {
	// ARRANGE: Empty dir with no config
	dir := t.TempDir()

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err == nil {
		t.Fatal("Expected error when no config file exists")
	}
}

func TestConfigVerify_CleanConfig_ReportsNoIssues(t *testing.T) {
	// ARRANGE: Create a temp dir with a config and init a git repo
	dir := t.TempDir()
	configContent := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, configContent, 0644); err != nil {
		t.Fatal(err)
	}

	// Init git repo and commit config
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	// ACT
	err := cmd.Execute()

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v\nOutput: %s", err, buf.String())
	}
	output := buf.String()
	if !containsStr(output, "No drift detected") {
		t.Errorf("Expected 'No drift detected' in output, got: %s", output)
	}
}

func TestConfigVerify_DriftedConfig_ReportsChanges(t *testing.T) {
	// ARRANGE: Create config, commit, then modify
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Modify config locally
	modified := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	// ACT
	err := cmd.Execute()

	// ASSERT: Should report drift (not error — verify reports findings)
	if err != nil {
		t.Fatalf("Expected no error (drift is reported, not errored), got: %v", err)
	}
	output := buf.String()
	if !containsStr(output, "Drift detected") {
		t.Errorf("Expected 'Drift detected' in output, got: %s", output)
	}
	if !containsStr(output, "project.owner") {
		t.Errorf("Expected change detail mentioning 'project.owner', got: %s", output)
	}
	// Verify unchanged sections are shown
	if !containsStr(output, "Unchanged:") {
		t.Errorf("Expected 'Unchanged:' section in drift report, got: %s", output)
	}
	if !containsStr(output, "repositories") {
		t.Errorf("Expected 'repositories' in unchanged list, got: %s", output)
	}
	// Verify changed/unchanged visual distinction
	if !containsStr(output, "Changed:") {
		t.Errorf("Expected 'Changed:' header in drift report, got: %s", output)
	}
}

// #1059: the startup integrity warning sends the user to `config verify` "for
// full details" of a failed HEAD read, so config verify's own warning carries
// at least that detail: git's reason from stderr, not only "exit status 128".
func TestConfigVerify_UncommittedConfig_WarningCarriesGitReason(t *testing.T) {
	dir := t.TempDir()
	requireRealGit(t, dir)
	runGit(t, dir, "init")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-m", "init")
	configContent := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), configContent, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})
	_ = cmd.Execute()

	output := buf.String()
	if !containsStr(output, "Warning: could not read committed config:") {
		t.Fatalf("expected the committed-config read warning, got: %s", output)
	}
	// git's wording varies by version; its "fatal:" prefix marks that the
	// stderr reason reached the warning.
	if !containsStr(output, "fatal:") {
		t.Errorf("expected the warning to carry git's own reason from stderr, got: %s", output)
	}
}

// #1059: the --remote read goes through the same gitShowFile, so its failure
// carries git's stderr reason too, not only "exit status 128".
func TestConfigVerify_Remote_UnreadableOriginMain_CarriesGitReason(t *testing.T) {
	dir := t.TempDir()
	requireRealGit(t, dir)
	configContent := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), configContent, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--remote", "--dir", dir})
	_ = cmd.Execute()

	output := buf.String()
	if !containsStr(output, "Remote: could not read origin/main config:") {
		t.Fatalf("expected the origin/main read warning, got: %s", output)
	}
	if !containsStr(output, "fatal:") {
		t.Errorf("expected the remote warning to carry git's own reason from stderr, got: %s", output)
	}
}

func TestConfigVerify_StrictMode_ErrorsOnDrift(t *testing.T) {
	// ARRANGE: Config with strict integrity setting, drifted
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Modify config
	modified := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	// ACT
	err := cmd.Execute()

	// ASSERT: Strict mode returns error on drift
	if err == nil {
		t.Fatal("Expected error in strict mode with drift")
	}
}

// runVerifyOnCommittedConfig commits content as .gh-pmu.json in a fresh repo and
// runs `config verify`, returning stdout, stderr and the error.
func runVerifyOnCommittedConfig(t *testing.T, content string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	cmd := NewRootCommand()
	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

// TestConfigVerify_MissingStatusValues_Alert (#917): a config whose Status
// aliases lack required values gets a boxed stderr alert naming each one.
func TestConfigVerify_MissingStatusValues_Alert(t *testing.T) {
	content := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],
		"fields":{"status":{"field":"Status","values":{"backlog":"Backlog","ready":"Ready","in_progress":"In progress","in_review":"In review","done":"Done","parking_lot":"Parking Lot","notes":"Notes"}}}}`
	stdout, stderr, err := runVerifyOnCommittedConfig(t, content)
	if err != nil {
		t.Fatalf("the alert is advisory; expected no error, got: %v", err)
	}
	if !strings.Contains(stderr, "┌") || !strings.Contains(stderr, "REQUIRED STATUS VALUES MISSING") {
		t.Errorf("expected a boxed alert on stderr, got: %s", stderr)
	}
	for _, want := range []string{"Up next", "QA required", "gh pmu status --update"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("alert should mention %q, got: %s", want, stderr)
		}
	}
	for _, present := range []string{"Backlog", "Parking Lot"} {
		if strings.Contains(stderr, present) {
			t.Errorf("alert must name only missing values, but mentions %q: %s", present, stderr)
		}
	}
	if strings.Contains(stdout, "REQUIRED STATUS VALUES MISSING") {
		t.Error("the alert belongs on stderr, not stdout")
	}
}

func TestConfigVerify_AllStatusValuesPresentCaseInsensitive_NoAlert(t *testing.T) {
	content := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],
		"fields":{"status":{"field":"Status","values":{"backlog":"Backlog","up_next":"Up Next","ready":"Ready","in_progress":"In progress","in_review":"In review","qa_required":"QA Required","done":"Done","parking_lot":"Parking Lot","notes":"Notes"}}}}`
	_, stderr, err := runVerifyOnCommittedConfig(t, content)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(stderr, "REQUIRED STATUS VALUES MISSING") {
		t.Errorf("values differing only in case count as present; got alert: %s", stderr)
	}
}

// TestConfigVerify_MissingStatusValues_StrictModeExitUnchanged: strict mode fails
// on drift, never on the Status alert.
func TestConfigVerify_MissingStatusValues_StrictModeExitUnchanged(t *testing.T) {
	content := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],"configIntegrity":"strict",
		"fields":{"status":{"field":"Status","values":{"backlog":"Backlog"}}}}`
	_, stderr, err := runVerifyOnCommittedConfig(t, content)
	if err != nil {
		t.Errorf("missing Status values must not fail verify, even in strict mode; got: %v", err)
	}
	if !strings.Contains(stderr, "REQUIRED STATUS VALUES MISSING") {
		t.Errorf("expected the alert to still be shown in strict mode, got: %s", stderr)
	}
}

// runGit is a test helper to run git commands in a directory.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@test.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func containsStr(s, substr string) bool {
	return bytes.Contains([]byte(s), []byte(substr))
}

// ============================================================================
// project.view resolve-and-persist Tests (#901)
// ============================================================================

// stubViewResolver stands in for the API client so these tests need neither
// network nor auth.
type stubViewResolver struct {
	number int
	found  bool
	err    error
	calls  int
}

func (s *stubViewResolver) ResolveBacklogViewNumber(owner string, number int) (int, bool, error) {
	s.calls++
	return s.number, s.found, s.err
}

// writeViewTestConfig writes a config and returns its path.
func writeViewTestConfig(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveAndPersistView_ResolvesWhenAbsent(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	resolver := &stubViewResolver{number: 2, found: true}
	buf := new(bytes.Buffer)

	// ACT
	if err := resolveAndPersistView(cfg, path, resolver, buf, false); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// ASSERT: written to disk, not just to the in-memory struct
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Project.View != 2 {
		t.Errorf("Expected project.view 2 persisted, got %d", reloaded.Project.View)
	}
	if resolver.calls != 1 {
		t.Errorf("Expected exactly 1 resolve call, got %d", resolver.calls)
	}
}

func TestResolveAndPersistView_UpdatesChecksumAfterWrite(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// A checksum that matched before the write follows it; with none stored,
	// none is created (#1060).
	seedStoredChecksum(t, dir, false)

	// ACT
	if err := resolveAndPersistView(cfg, path, &stubViewResolver{number: 2, found: true}, new(bytes.Buffer), false); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// ASSERT: the stored checksum describes the file as it now stands
	stored, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatal(err)
	}
	current, err := integrity.ComputeChecksum(path)
	if err != nil {
		t.Fatal(err)
	}
	if stored != current {
		t.Errorf("Expected the stored checksum to match the written file\n stored: %s\ncurrent: %s", stored, current)
	}
}

// config verify's write path (persistLoadedConfig, shared by --resolve-view and
// --fix) keeps a stored checksum that already differed from the config before
// the write, so the mismatch is still there for config verify to report (#1060).
func TestResolveAndPersistView_PreExistingChecksumMismatch_LeavesStoredChecksum(t *testing.T) {
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	stored := seedStoredChecksum(t, dir, true)

	if err := resolveAndPersistView(cfg, path, &stubViewResolver{number: 2, found: true}, new(bytes.Buffer), false); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	assertStoredChecksum(t, dir, stored, "config verify write over a pre-existing mismatch")
}

// With no stored checksum, config verify's write path does not create one (#1060).
func TestResolveAndPersistView_NoStoredChecksum_CreatesNone(t *testing.T) {
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := resolveAndPersistView(cfg, path, &stubViewResolver{number: 2, found: true}, new(bytes.Buffer), false); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	assertNoChecksumFile(t, dir, "config verify write with no stored checksum")
}

func TestResolveAndPersistView_HandEditedValueIsAuthoritative(t *testing.T) {
	// A value already in the config is the user's, not ours. A plain run must
	// neither call the API nor overwrite it.
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11,"view":7},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	resolver := &stubViewResolver{number: 2, found: true}

	// ACT
	if err := resolveAndPersistView(cfg, path, resolver, new(bytes.Buffer), false); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// ASSERT
	if resolver.calls != 0 {
		t.Errorf("Expected no API call when view is already set, got %d", resolver.calls)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Project.View != 7 {
		t.Errorf("Expected the hand-edited view 7 to survive, got %d", reloaded.Project.View)
	}
}

func TestResolveAndPersistView_ForceReResolvesExistingValue(t *testing.T) {
	// The explicit opt-in is the one path that may replace an existing value.
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11,"view":7},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	resolver := &stubViewResolver{number: 2, found: true}

	// ACT
	if err := resolveAndPersistView(cfg, path, resolver, new(bytes.Buffer), true); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// ASSERT
	if resolver.calls != 1 {
		t.Errorf("Expected 1 resolve call when forced, got %d", resolver.calls)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Project.View != 2 {
		t.Errorf("Expected the forced re-resolve to write 2, got %d", reloaded.Project.View)
	}
}

func TestResolveAndPersistView_OfflineWarnsAndContinues(t *testing.T) {
	// A resolve failure must not turn config verify into a command that
	// requires network and auth. Warn, leave view unset, carry on.
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := new(bytes.Buffer)

	// ACT
	err = resolveAndPersistView(cfg, path, &stubViewResolver{err: errors.New("dial tcp: no such host")}, buf, false)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected a resolve failure to be non-fatal, got: %v", err)
	}
	if !strings.Contains(buf.String(), "could not resolve") {
		t.Errorf("Expected a warning on the writer, got: %q", buf.String())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("Expected the config to be left untouched on resolve failure\nbefore: %s\n after: %s", before, after)
	}
}

func TestResolveAndPersistView_NoBacklogViewIsReportedNotWritten(t *testing.T) {
	// There is no createProjectV2View mutation, so this is reported and never
	// repaired — and never defaulted to 1.
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := new(bytes.Buffer)

	// ACT
	if err := resolveAndPersistView(cfg, path, &stubViewResolver{found: false}, buf, false); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT
	if !strings.Contains(buf.String(), "no Backlog") {
		t.Errorf("Expected the missing view to be reported, got: %q", buf.String())
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Project.View != 0 {
		t.Errorf("Expected view to stay unset, got %d — must not default to 1", reloaded.Project.View)
	}
}

func TestResolveAndPersistView_SaveFailureIsFailLoud(t *testing.T) {
	// ARRANGE: a config directory that does not exist, so Save cannot write
	dir := t.TempDir()
	path := writeViewTestConfig(t, dir, `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "gone", ".gh-pmu.json")

	// ACT
	err = resolveAndPersistView(cfg, missing, &stubViewResolver{number: 2, found: true}, new(bytes.Buffer), false)

	// ASSERT: reported, not swallowed
	if err == nil {
		t.Fatal("Expected a save failure to be reported")
	}
	// And no checksum was recorded for a file that was never written.
	if stored, _ := integrity.LoadChecksum(filepath.Join(dir, "gone")); stored != "" {
		t.Errorf("Expected no checksum after a failed save, got %q", stored)
	}
}

// Plain `config verify` must not resolve or write. Its name promises a
// read-only check, and resolution would make a command that needs neither
// network nor auth depend on both (#901).
func TestConfigVerify_WithoutResolveViewFlag_DoesNotWrite(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	original := `{"project":{"owner":"o","number":11},"repositories":["o/r"]}`
	configPath := writeViewTestConfig(t, dir, original)

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	// ACT
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// ASSERT: byte-identical, and no view key appeared
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != original {
		t.Errorf("Expected verify to leave the config untouched\nbefore: %s\n after: %s", original, after)
	}
	if strings.Contains(buf.String(), "Resolved project.view") {
		t.Errorf("Expected no resolution without the flag, got: %s", buf.String())
	}
}

func TestConfigVerify_CriticalFieldChange_SingleField(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Change only project.number
	modified := []byte(`{"project":{"owner":"test","number":42},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Alert should be on stderr
	errOutput := stderr.String()
	if !containsStr(errOutput, "CRITICAL CONFIG CHANGE DETECTED") {
		t.Errorf("Expected critical alert on stderr, got: %s", errOutput)
	}
	if !containsStr(errOutput, "project.number") {
		t.Errorf("Expected 'project.number' in alert, got: %s", errOutput)
	}
	if !containsStr(errOutput, "1") || !containsStr(errOutput, "42") {
		t.Errorf("Expected old (1) and new (42) values in alert, got: %s", errOutput)
	}
	// Should NOT mention owner or repositories since those didn't change
	if containsStr(errOutput, "project.owner") {
		t.Errorf("Should not mention project.owner when it didn't change")
	}

	// Stdout should still have the normal drift report
	if !containsStr(stdout.String(), "Drift detected") {
		t.Errorf("Expected drift report on stdout")
	}
}

func TestConfigVerify_CriticalFieldChange_MultipleFields(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"old-owner","number":1},"repositories":["old/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	modified := []byte(`{"project":{"owner":"new-owner","number":99},"repositories":["new/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	errOutput := stderr.String()
	if !containsStr(errOutput, "project.owner") {
		t.Errorf("Expected 'project.owner' in alert")
	}
	if !containsStr(errOutput, "project.number") {
		t.Errorf("Expected 'project.number' in alert")
	}
	if !containsStr(errOutput, "repositories[0]") {
		t.Errorf("Expected 'repositories[0]' in alert")
	}
}

func TestConfigVerify_NoCriticalChange_WithGeneralDrift(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"],"defaults":{"status":"backlog"}}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Only change defaults (non-critical)
	modified := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"],"defaults":{"status":"ready"}}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	// Should report general drift on stdout
	if !containsStr(stdout.String(), "Drift detected") {
		t.Errorf("Expected drift report on stdout")
	}

	// Should NOT have critical alert on stderr
	if containsStr(stderr.String(), "CRITICAL CONFIG CHANGE DETECTED") {
		t.Errorf("Should not show critical alert when only non-critical fields changed")
	}
}

func TestConfigVerify_StrictMode_CriticalDrift_ReturnsError(t *testing.T) {
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	modified := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := NewRootCommand()
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Expected error in strict mode with critical drift")
	}

	// Should also have the critical alert on stderr
	if !containsStr(stderr.String(), "CRITICAL CONFIG CHANGE DETECTED") {
		t.Errorf("Expected critical alert on stderr in strict mode")
	}
}

// TestConfigVerify_Remote_CriticalAlert_CapturedOnStderr asserts that when
// --remote surfaces a critical field change vs origin/main, the alert is
// written to cobra's cmd.ErrOrStderr() rather than os.Stderr directly. Prior
// to #834, the remote path wrote to os.Stderr and the alert leaked out of
// tests that captured stderr via SetErr.
func TestConfigVerify_Remote_CriticalAlert_CapturedOnStderr(t *testing.T) {
	// Set up an upstream bare repo + a local clone so origin/main exists.
	remote := t.TempDir()
	runGit(t, remote, "init", "--bare")

	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "remote", "add", "origin", remote)

	// Initial config committed to local and pushed to origin/main.
	original := []byte(`{"project":{"owner":"upstream-owner","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")
	runGit(t, dir, "branch", "-M", "main")
	runGit(t, dir, "push", "-u", "origin", "main")

	// Change project.owner locally AND commit to HEAD, so HEAD and
	// origin/main match but both disagree with the new local file... scratch
	// that — to isolate the *remote* critical-alert path, we want the local
	// file to match HEAD but differ from origin/main. Do that by amending
	// HEAD without pushing.
	modified := []byte(`{"project":{"owner":"new-owner","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "local change")

	cmd := NewRootCommand()
	stdout := new(bytes.Buffer)
	stderr := new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs([]string{"config", "verify", "--dir", dir, "--remote"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	errOutput := stderr.String()
	if !containsStr(errOutput, "CRITICAL CONFIG CHANGE DETECTED") {
		t.Errorf("Expected remote critical alert on captured stderr, got: %q", errOutput)
	}
	if !containsStr(errOutput, "project.owner") {
		t.Errorf("Expected 'project.owner' in remote alert on stderr, got: %q", errOutput)
	}
}

// ============================================================================
// Missing default field options (#958)
// ============================================================================

// p0ToP2Values is a Priority alias map without P3, as written before v1.8.0.
const p0ToP2Values = `{"p0":"P0","p1":"P1","p2":"P2"}`

// priorityConfig builds a committed-config body whose fields.priority.values is
// values and whose metadata carries metadataJSON (empty for none).
func priorityConfig(values, metadataJSON, extra string) string {
	body := `{"project":{"owner":"test","number":1},"repositories":["test/repo"]` + extra
	if values != "" {
		body += `,"fields":{"priority":{"field":"Priority","values":` + values + `}}`
	}
	if metadataJSON != "" {
		body += `,"metadata":` + metadataJSON
	}
	return body + "}"
}

func TestMissingDefaultOptions(t *testing.T) {
	issueFieldMeta := `{"project":{"id":"PVT_1"},"fields":[{"name":"Priority","id":"PVTSSF_pri","data_type":"SINGLE_SELECT","kind":"ISSUE_FIELD","issue_field_id":"IFSS_pri"}]}`
	projectFieldMeta := `{"project":{"id":"PVT_1"},"fields":[{"name":"Priority","id":"PVTSSF_pri","data_type":"SINGLE_SELECT","kind":"PROJECT_FIELD"}]}`
	cases := []struct {
		name           string
		content        string
		wantMissing    []string
		wantRepairable bool
	}{
		{"P3 missing", priorityConfig(p0ToP2Values, "", ""), []string{"P3"}, true},
		{"P3 missing, project field metadata", priorityConfig(p0ToP2Values, projectFieldMeta, ""), []string{"P3"}, true},
		{"P3 present", priorityConfig(`{"p0":"P0","p1":"P1","p2":"P2","p3":"P3"}`, "", ""), nil, false},
		{"lowercase p3 counts as present", priorityConfig(`{"p0":"P0","p1":"P1","p2":"P2","p3":"p3"}`, "", ""), nil, false},
		{"Priority is an org issue field", priorityConfig(p0ToP2Values, issueFieldMeta, ""), []string{"P3"}, false},
		{"no Priority field", priorityConfig("", "", ""), nil, false},
		{"unparseable content", "{not json", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := missingDefaultOptions([]byte(tc.content))
			if len(tc.wantMissing) == 0 {
				if len(got) != 0 {
					t.Fatalf("expected no advisory, got %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("expected one advisory, got %+v", got)
			}
			a := got[0]
			if a.ID != "missing-default-option" || a.Field != "Priority" {
				t.Errorf("advisory id/field = %q/%q, want missing-default-option/Priority", a.ID, a.Field)
			}
			if strings.Join(a.Missing, ",") != strings.Join(tc.wantMissing, ",") {
				t.Errorf("missing = %v, want %v", a.Missing, tc.wantMissing)
			}
			if a.Repairable != tc.wantRepairable {
				t.Errorf("repairable = %v, want %v", a.Repairable, tc.wantRepairable)
			}
			if a.Remedy == "" {
				t.Error("an advisory must name its remedy")
			}
		})
	}
}

// failOnFixClient swaps the --fix client factory for one that fails the test,
// proving a plain verify makes no API call.
func failOnFixClient(t *testing.T) {
	t.Helper()
	prev := newConfigFixClient
	newConfigFixClient = func() (configFixClient, error) {
		t.Error("plain config verify must not construct an API client")
		return nil, errors.New("no client")
	}
	t.Cleanup(func() { newConfigFixClient = prev })
}

func TestConfigVerify_MissingDefaultOption_Advisory(t *testing.T) {
	failOnFixClient(t)
	for _, strict := range []bool{false, true} {
		extra := ""
		if strict {
			extra = `,"configIntegrity":"strict"`
		}
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			stdout, stderr, err := runVerifyOnCommittedConfig(t, priorityConfig(p0ToP2Values, "", extra))
			if err != nil {
				t.Fatalf("the advisory never changes the exit code; got: %v", err)
			}
			if !strings.Contains(stderr, "┌") || !strings.Contains(stderr, "DEFAULT FIELD OPTIONS MISSING") {
				t.Errorf("expected a boxed advisory on stderr, got: %s", stderr)
			}
			for _, want := range []string{"Priority: P3", "gh pmu config verify --fix"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("advisory should mention %q, got: %s", want, stderr)
				}
			}
			if strings.Contains(stdout, "DEFAULT FIELD OPTIONS MISSING") {
				t.Error("the advisory belongs on stderr, not stdout")
			}
		})
	}
}

func TestConfigVerify_MissingDefaultOption_OrgIssueField_NamesOrgSettings(t *testing.T) {
	failOnFixClient(t)
	meta := `{"project":{"id":"PVT_1"},"fields":[{"name":"Priority","id":"PVTSSF_pri","data_type":"SINGLE_SELECT","kind":"ISSUE_FIELD","issue_field_id":"IFSS_pri"}]}`
	_, stderr, err := runVerifyOnCommittedConfig(t, priorityConfig(p0ToP2Values, meta, ""))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stderr, "organization settings") {
		t.Errorf("an org issue field's options are managed in organization settings; got: %s", stderr)
	}
	if strings.Contains(stderr, "config verify --fix") {
		t.Errorf("--fix cannot repair an org issue field and must not be suggested; got: %s", stderr)
	}
}

func TestConfigVerify_DefaultOptionsPresent_NoAdvisory(t *testing.T) {
	_, stderr, err := runVerifyOnCommittedConfig(t, priorityConfig(`{"p0":"P0","p1":"P1","p2":"P2","p3":"P3"}`, "", ""))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(stderr, "DEFAULT FIELD OPTIONS MISSING") {
		t.Errorf("no advisory expected when every default option is present; got: %s", stderr)
	}
}

// ============================================================================
// config verify --fix (#958)
// ============================================================================

// fakeConfigFixClient stands in for the API client under --fix. An options
// update replaces the field's options on the fake board, assigning IDs to the
// new ones, so a later GetProjectFields sees the repaired field.
//
// fieldsErr fails every GetProjectFields call; fieldsErrOnCall fails only the
// call with that 1-based number, so the re-fetch after an update can fail on
// its own. fieldsAfterUpdate, when set, is what GetProjectFields returns once
// an update was sent.
type fakeConfigFixClient struct {
	fields            []api.ProjectField
	projectErr        error
	fieldsErr         error
	fieldsErrOnCall   int
	fieldsAfterUpdate []api.ProjectField
	updateErr         error
	updates           [][]api.FieldOptionUpdate
	updatedFieldID    string
	getFieldsCalls    int
}

func (f *fakeConfigFixClient) GetProject(owner string, number int) (*api.Project, error) {
	if f.projectErr != nil {
		return nil, f.projectErr
	}
	return &api.Project{ID: "PVT_1", Number: number, Title: "Test"}, nil
}

func (f *fakeConfigFixClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	f.getFieldsCalls++
	if f.fieldsErr != nil && (f.fieldsErrOnCall == 0 || f.fieldsErrOnCall == f.getFieldsCalls) {
		return nil, f.fieldsErr
	}
	if f.fieldsAfterUpdate != nil && len(f.updates) > 0 {
		out := make([]api.ProjectField, len(f.fieldsAfterUpdate))
		copy(out, f.fieldsAfterUpdate)
		return out, nil
	}
	out := make([]api.ProjectField, len(f.fields))
	copy(out, f.fields)
	return out, nil
}

func (f *fakeConfigFixClient) UpdateProjectFieldOptions(fieldID string, options []api.FieldOptionUpdate) ([]api.FieldOption, error) {
	f.updates = append(f.updates, options)
	f.updatedFieldID = fieldID
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	var result []api.FieldOption
	for i, o := range options {
		id := o.ID
		if id == "" {
			id = fmt.Sprintf("new%d", i)
		}
		result = append(result, api.FieldOption{ID: id, Name: o.Name, Color: o.Color, Description: o.Description})
	}
	for i := range f.fields {
		if f.fields[i].ID == fieldID {
			f.fields[i].Options = result
		}
	}
	return result, nil
}

// useFakeFixClient installs fake as the --fix client for the test.
func useFakeFixClient(t *testing.T, fake *fakeConfigFixClient) {
	t.Helper()
	prev := newConfigFixClient
	newConfigFixClient = func() (configFixClient, error) { return fake, nil }
	t.Cleanup(func() { newConfigFixClient = prev })
}

// fixTestMetadata caches the Priority field with P0–P2, as init wrote it before v1.8.0.
const fixTestMetadata = `{"project":{"id":"PVT_1"},"fields":[{"name":"Priority","id":"PVTSSF_prio","data_type":"SINGLE_SELECT","kind":"PROJECT_FIELD","options":[{"name":"P0","id":"op0"},{"name":"P1","id":"op1"},{"name":"P2","id":"op2"}]}]}`

// commitConfig commits content as .gh-pmu.json in a fresh repo and returns the dir.
func commitConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")
	return dir
}

// runVerifyIn runs `config verify` in dir with extra args.
func runVerifyIn(t *testing.T, dir string, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewRootCommand()
	stdout, stderr := new(bytes.Buffer), new(bytes.Buffer)
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	cmd.SetArgs(append([]string{"config", "verify", "--dir", dir}, args...))
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestConfigVerifyFix_AddsP3KeepingIDsAndWritesAliasBeforeComparison(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	// A matching stored checksum, so the write keeps it in step (#1060).
	seedStoredChecksum(t, dir, false)

	stdout, stderr, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("--fix: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	// The options sent: P0–P2 unchanged with their IDs, P3 appended.
	if len(fake.updates) != 1 || fake.updatedFieldID != "PVTSSF_prio" {
		t.Fatalf("expected one update of the Priority field, got %d on %q", len(fake.updates), fake.updatedFieldID)
	}
	sent := fake.updates[0]
	for i, opt := range priorityP0ToP2().Options {
		if sent[i] != api.FieldOptionUpdate(opt) {
			t.Errorf("option %d sent as %+v, want unchanged %+v", i, sent[i], opt)
		}
	}
	if len(sent) != 4 || sent[3].ID != "" || sent[3].Name != "P3" {
		t.Errorf("expected P3 appended as a new option, got %+v", sent)
	}

	// The alias and refreshed metadata written to .gh-pmu.json.
	cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
	if err != nil {
		t.Fatal(err)
	}
	values := cfg.Fields["priority"].Values
	if values["p3"] != "P3" || values["p0"] != "P0" || values["p2"] != "P2" {
		t.Errorf("expected p3: P3 added and p0–p2 kept, got %v", values)
	}
	var meta *config.FieldMetadata
	for i := range cfg.Metadata.Fields {
		if cfg.Metadata.Fields[i].Name == "Priority" {
			meta = &cfg.Metadata.Fields[i]
		}
	}
	if meta == nil || len(meta.Options) != 4 || meta.Options[0].ID != "op0" || meta.Options[3].Name != "P3" || meta.Options[3].ID == "" {
		t.Errorf("expected the cached Priority metadata refreshed with P3 and existing IDs kept, got %+v", meta)
	}

	// The checksum follows the write.
	want, _ := integrity.ComputeChecksum(filepath.Join(dir, ".gh-pmu.json"))
	if got, _ := integrity.LoadChecksum(dir); got != want {
		t.Errorf("stored checksum %q does not match the written config %q", got, want)
	}

	// The write happened before the comparison: this run reports its own write
	// as drift, and the change line precedes the verification report.
	if !strings.Contains(stdout, `Priority: added "P3"`) {
		t.Errorf("expected the addition reported, got: %s", stdout)
	}
	if !strings.Contains(stdout, "Drift detected") {
		t.Errorf("the repaired file must be compared, so drift is reported; got: %s", stdout)
	}
	if strings.Index(stdout, `Priority: added "P3"`) > strings.Index(stdout, "Config:") {
		t.Errorf("the fix must run before the comparison; got: %s", stdout)
	}
	if strings.Contains(stderr, "DEFAULT FIELD OPTIONS MISSING") {
		t.Errorf("the advisory reads the repaired file and must be gone; got: %s", stderr)
	}
}

func TestConfigVerifyFix_SecondRunIsNoOp(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	if _, _, err := runVerifyIn(t, dir, "--fix"); err != nil {
		t.Fatalf("first --fix: %v", err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))

	stdout, _, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("second --fix: %v", err)
	}
	if len(fake.updates) != 1 {
		t.Errorf("the second run must send no update; got %d updates in total", len(fake.updates))
	}
	after, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))
	if !bytes.Equal(before, after) {
		t.Error("the second run must not rewrite .gh-pmu.json")
	}
	if !strings.Contains(stdout, "Nothing to fix") {
		t.Errorf("expected the run to say there is nothing to fix, got: %s", stdout)
	}
	if strings.Contains(stdout, "must be committed") {
		t.Errorf("no commit reminder when nothing changed; got: %s", stdout)
	}
}

func TestConfigVerifyFix_UnrepairableFieldsSkipWithReason(t *testing.T) {
	orgField := priorityP0ToP2()
	orgField.IssueField = &api.IssueFieldInfo{ID: "IFSS_prio", DataType: "SINGLE_SELECT"}
	cached := priorityP0ToP2()
	cached.FromCache = true
	unclassified := priorityP0ToP2()
	unclassified.Unclassified = true
	cases := []struct {
		name, wantReason string
		field            api.ProjectField
	}{
		{"org issue field", "organization issue field", orgField},
		{"cached metadata", "cached metadata", cached},
		{"unclassified", "classification", unclassified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeConfigFixClient{fields: []api.ProjectField{tc.field}}
			useFakeFixClient(t, fake)
			content := priorityConfig(p0ToP2Values, fixTestMetadata, "")
			dir := commitConfig(t, content)

			stdout, stderr, err := runVerifyIn(t, dir, "--fix")
			if err != nil {
				t.Fatalf("a skip is not an error; got: %v", err)
			}
			if len(fake.updates) != 0 {
				t.Errorf("nothing may be sent for a skipped field; got %+v", fake.updates)
			}
			after, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))
			if string(after) != content {
				t.Error("a skipped field must leave .gh-pmu.json unchanged")
			}
			if !strings.Contains(stdout, "Priority: skipped") || !strings.Contains(stdout, tc.wantReason) {
				t.Errorf("expected the skip and its reason (%q) reported, got: %s\n%s", tc.wantReason, stdout, stderr)
			}
		})
	}
}

func TestConfigVerifyFix_APIFailureExitsNonZero(t *testing.T) {
	cases := map[string]*fakeConfigFixClient{
		"project lookup": {fields: []api.ProjectField{priorityP0ToP2()}, projectErr: errors.New("project boom")},
		"field fetch":    {fields: []api.ProjectField{priorityP0ToP2()}, fieldsErr: errors.New("fields boom")},
		"options update": {fields: []api.ProjectField{priorityP0ToP2()}, updateErr: errors.New("update boom")},
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			useFakeFixClient(t, fake)
			dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
			_, _, err := runVerifyIn(t, dir, "--fix")
			if err == nil || !strings.Contains(err.Error(), "boom") {
				t.Errorf("an API failure under --fix must fail loud with the error; got: %v", err)
			}
		})
	}
}

func TestConfigVerifyFix_ClientUnavailableExitsNonZero(t *testing.T) {
	prev := newConfigFixClient
	newConfigFixClient = func() (configFixClient, error) { return nil, errors.New("no auth token") }
	t.Cleanup(func() { newConfigFixClient = prev })
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	if _, _, err := runVerifyIn(t, dir, "--fix"); err == nil || !strings.Contains(err.Error(), "no auth token") {
		t.Errorf("--fix without a client must fail loud; got: %v", err)
	}
}

// After options are added, the board is re-read for the IDs GitHub assigned.
// When that re-read fails, or returns no Priority field, the run fails naming
// what happened and leaves .gh-pmu.json as it was.
func TestConfigVerifyFix_RefetchAfterAddFailsLoud(t *testing.T) {
	cases := []struct {
		name    string
		fake    *fakeConfigFixClient
		wantErr []string
	}{
		{
			name: "re-fetch error",
			fake: &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()},
				fieldsErr: errors.New("refetch boom"), fieldsErrOnCall: 2},
			wantErr: []string{"could not be re-fetched", "re-run 'gh pmu config verify --fix'", "refetch boom"},
		},
		{
			name: "re-fetched project has no Priority field",
			fake: &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()},
				fieldsAfterUpdate: []api.ProjectField{{ID: "PVTSSF_size", Name: "Size", DataType: "SINGLE_SELECT"}}},
			wantErr: []string{"re-fetched project has no", "Priority", "was not updated"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFixClient(t, tc.fake)
			content := priorityConfig(p0ToP2Values, fixTestMetadata, "")
			dir := commitConfig(t, content)

			_, _, err := runVerifyIn(t, dir, "--fix")
			if err == nil {
				t.Fatal("a failed re-fetch after adding options must fail the run")
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error must contain %q; got: %v", want, err)
				}
			}
			if len(tc.fake.updates) != 1 || tc.fake.getFieldsCalls != 2 {
				t.Errorf("expected the update sent and the board re-read; got %d updates, %d field fetches",
					len(tc.fake.updates), tc.fake.getFieldsCalls)
			}
			after, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))
			if string(after) != content {
				t.Error(".gh-pmu.json must be left unchanged when the re-fetch fails")
			}
		})
	}
}

// When fields.priority maps to a board field with another name, the advisory
// names that field and recommends --fix, and --fix repairs that same field:
// detection and repair resolve the field from fields.priority.field alike.
func TestConfigVerifyFix_RenamedPriorityFieldIsRepaired(t *testing.T) {
	urgency := priorityP0ToP2()
	urgency.ID, urgency.Name = "PVTSSF_urg", "Urgency"
	fake := &fakeConfigFixClient{fields: []api.ProjectField{urgency, {ID: "PVTSSF_size", Name: "Size", DataType: "SINGLE_SELECT"}}}
	useFakeFixClient(t, fake)
	content := strings.Replace(priorityConfig(p0ToP2Values, strings.ReplaceAll(fixTestMetadata, `"Priority"`, `"Urgency"`), ""),
		`"field":"Priority"`, `"field":"Urgency"`, 1)

	// Detection: the advisory names Urgency and is repairable by --fix.
	advisories := missingDefaultOptions([]byte(content))
	if len(advisories) != 1 || advisories[0].Field != "Urgency" || !advisories[0].Repairable || advisories[0].Remedy != remedyConfigVerifyFix {
		t.Fatalf("expected a repairable Urgency advisory recommending --fix, got %+v", advisories)
	}

	// Repair: --fix adds P3 to the Urgency field and writes the alias.
	dir := commitConfig(t, content)
	stdout, stderr, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("--fix: %v\n%s\n%s", err, stdout, stderr)
	}
	if fake.updatedFieldID != "PVTSSF_urg" || len(fake.updates) != 1 {
		t.Fatalf("expected one update of the Urgency field, got %d on %q\n%s", len(fake.updates), fake.updatedFieldID, stdout)
	}
	if !strings.Contains(stdout, `Urgency: added "P3"`) {
		t.Errorf("expected the addition reported against Urgency, got: %s", stdout)
	}
	cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Fields["priority"]; got.Field != "Urgency" || got.Values["p3"] != "P3" {
		t.Errorf("expected fields.priority kept on Urgency with p3: P3 added, got %+v", got)
	}

	// The advisory reads the repaired file and is gone.
	repaired, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))
	if got := missingDefaultOptions(repaired); len(got) != 0 {
		t.Errorf("the advisory must clear after --fix, got %+v", got)
	}
}

// A board with no Priority field has nothing for --fix to repair: init creates
// the field. The run says so and succeeds without sending or writing anything.
func TestConfigVerifyFix_NoPriorityFieldIsNothingToFix(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{{ID: "PVTSSF_size", Name: "Size", DataType: "SINGLE_SELECT"}}}
	useFakeFixClient(t, fake)
	content := priorityConfig(p0ToP2Values, fixTestMetadata, "")
	dir := commitConfig(t, content)

	stdout, stderr, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("a board without Priority is not an error; got: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout, "Nothing to fix: project has no") || !strings.Contains(stdout, "gh pmu init") {
		t.Errorf("expected the no-Priority-field message naming gh pmu init, got: %s", stdout)
	}
	if len(fake.updates) != 0 {
		t.Errorf("nothing may be sent; got %+v", fake.updates)
	}
	after, _ := os.ReadFile(filepath.Join(dir, ".gh-pmu.json"))
	if string(after) != content {
		t.Error(".gh-pmu.json must be left unchanged")
	}
}

// A repair whose .gh-pmu.json write fails, or whose checksum update fails after
// the write, fails the run naming which. The write failure is provoked through
// config.SetAtomicWriteFailpoint, the portable seam WriteFileAtomic offers.
func TestConfigVerifyFix_WriteFailuresFailLoud(t *testing.T) {
	cases := []struct {
		name, failFile, wantErr string
	}{
		{"config write", config.ConfigFileName, "failed to write .gh-pmu.json"},
		{"checksum write", integrity.ChecksumFileName, "checksum could not be updated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useFakeFixClient(t, &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}})
			dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
			// A matching stored checksum, so the write updates it (#1060).
			seedStoredChecksum(t, dir, false)
			prefix := "." + tc.failFile + ".tmp-"
			restore := config.SetAtomicWriteFailpoint(func(tmpPath string) error {
				if strings.HasPrefix(filepath.Base(tmpPath), prefix) {
					return errors.New("disk boom")
				}
				return nil
			})
			t.Cleanup(restore)

			_, _, err := runVerifyIn(t, dir, "--fix")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "disk boom") {
				t.Errorf("expected an error containing %q and the cause; got: %v", tc.wantErr, err)
			}
		})
	}
}

func TestConfigVerifyFix_ChangedConfigMustBeCommitted(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	stdout, _, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("--fix: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, ".gh-pmu.json changed") || !strings.Contains(last, "must be committed") {
		t.Errorf("the final line must say .gh-pmu.json changed and must be committed; got %q", last)
	}
}

// In strict mode the repaired file is drift until committed, so the run fails
// — after saying so.
func TestConfigVerifyFix_StrictModeFailsUntilCommitted(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, `,"configIntegrity":"strict"`))
	stdout, _, err := runVerifyIn(t, dir, "--fix")
	if err == nil {
		t.Error("strict mode reports the uncommitted repair as drift")
	}
	if !strings.Contains(stdout, "must be committed") {
		t.Errorf("expected the commit reminder before the strict failure; got: %s", stdout)
	}
}

// ============================================================================
// config verify --json (#958)
// ============================================================================

// decodeVerifyJSON asserts stdout is exactly one JSON object and returns it.
func decodeVerifyJSON(t *testing.T, stdout string) map[string]json.RawMessage {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var obj map[string]json.RawMessage
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("stdout must hold one JSON object only, got: %s", stdout)
	}
	return obj
}

func TestConfigVerifyJSON_PlainRunShape(t *testing.T) {
	failOnFixClient(t)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, "", `,"configIntegrity":"strict"`))
	stdout, _, err := runVerifyIn(t, dir, "--json")
	if err != nil {
		t.Fatalf("--json: %v", err)
	}
	obj := decodeVerifyJSON(t, stdout)
	for _, key := range []string{"drifted", "criticalDrift", "strict", "advisories"} {
		if _, ok := obj[key]; !ok {
			t.Errorf("missing key %q in %s", key, stdout)
		}
	}
	for _, key := range []string{"fixed", "skipped"} {
		if _, ok := obj[key]; ok {
			t.Errorf("%q belongs to --fix runs only; got %s", key, stdout)
		}
	}
	var report struct {
		Drifted, CriticalDrift, Strict bool
		Advisories                     []struct {
			ID         string   `json:"id"`
			Field      string   `json:"field"`
			Missing    []string `json:"missing"`
			Repairable bool     `json:"repairable"`
			Remedy     string   `json:"remedy"`
		}
	}
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report.Drifted || report.CriticalDrift || !report.Strict {
		t.Errorf("drifted/criticalDrift/strict = %v/%v/%v, want false/false/true", report.Drifted, report.CriticalDrift, report.Strict)
	}
	if len(report.Advisories) != 1 {
		t.Fatalf("expected one advisory, got %s", stdout)
	}
	a := report.Advisories[0]
	if a.ID != "missing-default-option" || a.Field != "Priority" || strings.Join(a.Missing, ",") != "P3" ||
		!a.Repairable || a.Remedy != "gh pmu config verify --fix" {
		t.Errorf("unexpected advisory %+v", a)
	}
}

func TestConfigVerifyJSON_NoAdvisoriesIsEmptyArray(t *testing.T) {
	dir := commitConfig(t, priorityConfig(`{"p0":"P0","p1":"P1","p2":"P2","p3":"P3"}`, "", ""))
	stdout, _, err := runVerifyIn(t, dir, "--json")
	if err != nil {
		t.Fatalf("--json: %v", err)
	}
	if got := string(decodeVerifyJSON(t, stdout)["advisories"]); got != "[]" {
		t.Errorf("advisories must be an empty array, got %s", got)
	}
}

func TestConfigVerifyJSON_FixRunShape(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP2()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	stdout, stderr, err := runVerifyIn(t, dir, "--fix", "--json")
	if err != nil {
		t.Fatalf("--fix --json: %v\n%s", err, stderr)
	}
	obj := decodeVerifyJSON(t, stdout)
	var fixed []configFixChange
	if err := json.Unmarshal(obj["fixed"], &fixed); err != nil {
		t.Fatalf("fixed[]: %v in %s", err, stdout)
	}
	if string(obj["skipped"]) != "[]" {
		t.Errorf("skipped must be an empty array under --fix, got %s", obj["skipped"])
	}
	want := map[string]string{"added-option": "P3", "added-alias": "p3: P3"}
	for _, f := range fixed {
		if v, ok := want[f.Action]; ok && f.Field == "Priority" && f.Value == v {
			delete(want, f.Action)
		}
	}
	if len(want) != 0 {
		t.Errorf("fixed[] lacks %v: %s", want, obj["fixed"])
	}
	if string(obj["drifted"]) != "true" {
		t.Errorf("the repaired file is drift until committed; got drifted=%s", obj["drifted"])
	}
	if string(obj["advisories"]) != "[]" {
		t.Errorf("advisories read the repaired file and must be empty, got %s", obj["advisories"])
	}
	if !strings.Contains(stderr, `Priority: added "P3"`) || !strings.Contains(stderr, "must be committed") {
		t.Errorf("under --json the human report moves to stderr; got: %s", stderr)
	}
}

func TestConfigVerifyJSON_FixSkipShape(t *testing.T) {
	field := priorityP0ToP2()
	field.IssueField = &api.IssueFieldInfo{ID: "IFSS_prio", DataType: "SINGLE_SELECT"}
	useFakeFixClient(t, &fakeConfigFixClient{fields: []api.ProjectField{field}})
	dir := commitConfig(t, priorityConfig(p0ToP2Values, fixTestMetadata, ""))
	stdout, _, err := runVerifyIn(t, dir, "--fix", "--json")
	if err != nil {
		t.Fatalf("a skip is not an error; got %v", err)
	}
	obj := decodeVerifyJSON(t, stdout)
	var skipped []configFixSkip
	if err := json.Unmarshal(obj["skipped"], &skipped); err != nil || len(skipped) != 1 {
		t.Fatalf("expected one skipped[] entry, got %s (%v)", obj["skipped"], err)
	}
	if skipped[0].Field != "Priority" || skipped[0].Reason != "org-issue-field" || skipped[0].Detail == "" {
		t.Errorf("unexpected skip %+v", skipped[0])
	}
	if string(obj["fixed"]) != "[]" {
		t.Errorf("fixed must be an empty array, got %s", obj["fixed"])
	}
}

// Plain-run exit codes are unchanged under --json: strict mode still fails on
// drift, after writing the report.
func TestConfigVerifyJSON_StrictDriftStillFails(t *testing.T) {
	dir := commitConfig(t, priorityConfig(p0ToP2Values, "", `,"configIntegrity":"strict"`))
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(priorityConfig(p0ToP2Values, "", `,"configIntegrity":"strict","x":1`)), 0644); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runVerifyIn(t, dir, "--json")
	if err == nil {
		t.Error("strict mode with drift must still fail under --json")
	}
	if string(decodeVerifyJSON(t, stdout)["drifted"]) != "true" {
		t.Errorf("expected drifted=true, got %s", stdout)
	}
}

// takenP3Values maps the alias p3 to another option, so --fix cannot derive
// an alias for the board's P3 (#958).
const takenP3Values = `{"p0":"P0","p1":"P1","p2":"P2","p3":"Low"}`

// priorityP0ToP3 is the board's Priority field with every default option.
func priorityP0ToP3() api.ProjectField {
	f := priorityP0ToP2()
	f.Options = append(f.Options, api.FieldOption{ID: "op3", Name: "P3", Color: "GRAY"})
	return f
}

// When the alias P3 derives (p3) already maps to another value, --fix cannot
// alias P3: it reports the conflict as a skip, never "Nothing to fix", exits 0
// and leaves the alias as it is — even once the board and metadata match.
func TestConfigVerifyFix_TakenAliasIsSkippedNotNothingToFix(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityP0ToP3()}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(takenP3Values, fixTestMetadata, ""))

	// The first run refreshes the cached metadata; the second finds the board
	// and metadata in line, so only the alias conflict is left.
	for run := 1; run <= 2; run++ {
		stdout, stderr, err := runVerifyIn(t, dir, "--fix", "--json")
		if err != nil {
			t.Fatalf("run %d: a skip is not an error; got %v\n%s", run, err, stderr)
		}
		if len(fake.updates) != 0 {
			t.Errorf("run %d: P3 is on the board; nothing may be sent, got %+v", run, fake.updates)
		}
		if strings.Contains(stderr, "Nothing to fix") {
			t.Errorf("run %d: an alias --fix could not add is not 'Nothing to fix'; got: %s", run, stderr)
		}
		obj := decodeVerifyJSON(t, stdout)
		var skipped []configFixSkip
		if err := json.Unmarshal(obj["skipped"], &skipped); err != nil || len(skipped) != 1 {
			t.Fatalf("run %d: expected one skipped[] entry, got %s (%v)", run, obj["skipped"], err)
		}
		s := skipped[0]
		if s.Field != "Priority" || s.Reason != "alias-taken" {
			t.Errorf("run %d: unexpected skip %+v", run, s)
		}
		for _, want := range []string{`"p3"`, `"Low"`, "P3"} {
			if !strings.Contains(s.Detail, want) {
				t.Errorf("run %d: skip detail should name %s, got %q", run, want, s.Detail)
			}
		}
		if !strings.Contains(stderr, "Priority: skipped") || !strings.Contains(stderr, "fields.priority.values by hand") {
			t.Errorf("run %d: expected a skip line telling the user to add the alias by hand; got: %s", run, stderr)
		}
		if run == 2 && string(obj["fixed"]) != "[]" {
			t.Errorf("run 2: nothing is left to fix, got fixed=%s", obj["fixed"])
		}
		cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Fields["priority"].Values["p3"]; got != "Low" {
			t.Errorf("run %d: the taken alias must not be rewritten; p3 = %q", run, got)
		}
	}
}

// The advisory for an option whose derived alias is taken does not recommend
// --fix, which cannot alias it: it names the manual alias edit instead (#958).
func TestMissingDefaultOptions_TakenAliasIsNotRepairable(t *testing.T) {
	got := missingDefaultOptions([]byte(priorityConfig(takenP3Values, "", "")))
	if len(got) != 1 {
		t.Fatalf("expected one advisory, got %+v", got)
	}
	a := got[0]
	if a.ID != "missing-default-option" || a.Field != "Priority" || strings.Join(a.Missing, ",") != "P3" {
		t.Errorf("unexpected advisory %+v", a)
	}
	if a.Repairable || strings.Contains(a.Remedy, "--fix") {
		t.Errorf("--fix cannot alias P3 while p3 is taken; got repairable=%v remedy=%q", a.Repairable, a.Remedy)
	}
	if !strings.Contains(a.Remedy, "P3") || !strings.Contains(a.Remedy, "fields.priority.values") {
		t.Errorf("the remedy should name the manual alias edit for P3, got %q", a.Remedy)
	}
}

// An option --fix can alias and one it cannot are reported apart, each with
// its own remedy.
func TestMissingDefaultOptions_TakenAliasSplitsFromRepairable(t *testing.T) {
	got := missingDefaultOptions([]byte(priorityConfig(`{"p0":"P0","p1":"P1","p3":"Low"}`, "", "")))
	if len(got) != 2 {
		t.Fatalf("expected a repairable and a manual advisory, got %+v", got)
	}
	if !got[0].Repairable || strings.Join(got[0].Missing, ",") != "P2" || got[0].Remedy != remedyConfigVerifyFix {
		t.Errorf("unexpected repairable advisory %+v", got[0])
	}
	if got[1].Repairable || strings.Join(got[1].Missing, ",") != "P3" || strings.Contains(got[1].Remedy, "--fix") {
		t.Errorf("unexpected manual advisory %+v", got[1])
	}
}

// p0ToP3Values aliases every default Priority option.
const p0ToP3Values = `{"p0":"P0","p1":"P1","p2":"P2","p3":"P3"}`

// priorityWithCustomOption is the board's Priority field with every default
// option and one non-default option, which the advisory never names (#1023).
func priorityWithCustomOption(name string) api.ProjectField {
	f := priorityP0ToP3()
	f.Options = append(f.Options, api.FieldOption{ID: "opx", Name: name, Color: "BLUE"})
	return f
}

// --fix repairs what missingDefaultOptions detects: the template's default
// options. A non-default board option the user left unaliased gets no alias.
func TestConfigVerifyFix_NonDefaultBoardOptionIsNotAliased(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityWithCustomOption("Urgent")}}
	useFakeFixClient(t, fake)
	dir := commitConfig(t, priorityConfig(p0ToP3Values, fixTestMetadata, ""))

	stdout, stderr, err := runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("--fix: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Fields["priority"].Values["urgent"]; ok {
		t.Errorf("Urgent is not a default option and the advisory never named it; --fix must not alias it, got urgent: %q", got)
	}
	if strings.Contains(stdout, "added alias") {
		t.Errorf("no alias may be reported as added; got: %s", stdout)
	}
}

// A non-default board option whose derived alias is taken is outside what the
// advisory reports, so it is not an alias-taken skip: once the default options
// are repaired, --fix reaches "Nothing to fix".
func TestConfigVerifyFix_NonDefaultOptionAliasCollisionIsNotASkip(t *testing.T) {
	fake := &fakeConfigFixClient{fields: []api.ProjectField{priorityWithCustomOption("Low")}}
	useFakeFixClient(t, fake)
	// The alias Low derives (low) already maps to P3.
	values := `{"p0":"P0","p1":"P1","p2":"P2","p3":"P3","low":"P3"}`
	dir := commitConfig(t, priorityConfig(values, fixTestMetadata, ""))
	if got := missingDefaultOptions([]byte(priorityConfig(values, fixTestMetadata, ""))); got != nil {
		t.Fatalf("fixture: the advisory must report nothing for this config, got %+v", got)
	}

	// The first run refreshes the cached metadata; the second has nothing left.
	if _, stderr, err := runVerifyIn(t, dir, "--fix"); err != nil {
		t.Fatalf("first --fix: %v\n%s", err, stderr)
	}
	stdout, _, err := runVerifyIn(t, dir, "--fix", "--json")
	if err != nil {
		t.Fatalf("second --fix: %v", err)
	}
	obj := decodeVerifyJSON(t, stdout)
	if string(obj["skipped"]) != "[]" {
		t.Errorf("a non-default option is not --fix's to alias, so it is no skip; got skipped=%s", obj["skipped"])
	}
	if string(obj["fixed"]) != "[]" {
		t.Errorf("nothing is left to fix on the second run; got fixed=%s", obj["fixed"])
	}
	stdout, _, err = runVerifyIn(t, dir, "--fix")
	if err != nil {
		t.Fatalf("third --fix: %v", err)
	}
	if !strings.Contains(stdout, "Nothing to fix") {
		t.Errorf("expected the repaired project to reach 'Nothing to fix', got: %s", stdout)
	}
}

func TestConfigVerify_TakenAlias_AdvisoryNamesManualEdit(t *testing.T) {
	failOnFixClient(t)
	dir := commitConfig(t, priorityConfig(takenP3Values, "", ""))
	_, stderr, err := runVerifyIn(t, dir)
	if err != nil {
		t.Fatalf("the advisory never changes the exit code; got: %v", err)
	}
	if !strings.Contains(stderr, "DEFAULT FIELD OPTIONS MISSING") || !strings.Contains(stderr, "fields.priority.values") {
		t.Errorf("expected the advisory to name the manual alias edit, got: %s", stderr)
	}
	if strings.Contains(stderr, "config verify --fix") {
		t.Errorf("--fix cannot alias P3 while p3 is taken and must not be suggested; got: %s", stderr)
	}

	stdout, _, err := runVerifyIn(t, dir, "--json")
	if err != nil {
		t.Fatalf("--json: %v", err)
	}
	var advisories []defaultOptionAdvisory
	if err := json.Unmarshal(decodeVerifyJSON(t, stdout)["advisories"], &advisories); err != nil || len(advisories) != 1 {
		t.Fatalf("expected one advisory, got %s (%v)", stdout, err)
	}
	if a := advisories[0]; a.Repairable || strings.Contains(a.Remedy, "--fix") {
		t.Errorf("--json must not mark the taken-alias advisory --fix-repairable; got %+v", a)
	}
}

// ============================================================================
// Boxed alerts (#1131)
// ============================================================================

// identityConfig is a .gh-pmu.json body naming owner as the project owner.
func identityConfig(t *testing.T, owner string) string {
	t.Helper()
	encoded, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	return `{"project":{"owner":` + string(encoded) + `,"number":1},"repositories":["test/repo"]}`
}

// verifyWithLocalConfig commits committed as .gh-pmu.json, overwrites it with
// local and runs `config verify`, returning stdout and stderr.
func verifyWithLocalConfig(t *testing.T, committed, local string) (string, string) {
	t.Helper()
	dir := commitConfig(t, committed)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(local), 0644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runVerifyIn(t, dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return stdout, stderr
}

// boxLines returns the non-blank lines of output: the lines of its alert boxes,
// borders included.
func boxLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// boxText joins the text of the rows in output, without their sides and the
// spaces around them, so a value continued over several rows reads whole.
func boxText(output string) string {
	var b strings.Builder
	for _, line := range boxLines(output) {
		b.WriteString(strings.TrimSpace(strings.Trim(line, "│")))
	}
	return b.String()
}

// assertOneRowWidth fails when a line of an alert box differs in display width
// from the box's top border, or is not closed by a box character.
func assertOneRowWidth(t *testing.T, output string) {
	t.Helper()
	lines := boxLines(output)
	if len(lines) == 0 {
		t.Fatal("expected an alert box, got no output")
	}
	const want = 67 // two corners, the 63-column rule and a column inside each
	for _, line := range lines {
		last := []rune(line)[len([]rune(line))-1]
		if got := lipgloss.Width(line); got != want || !strings.ContainsRune("│┐┤┘", last) {
			t.Errorf("line is %d columns, want %d: %q", got, want, line)
		}
	}
}

func TestConfigVerify_CriticalAlert_RowsShareOneWidth(t *testing.T) {
	cases := map[string]string{
		"short value":     "other",
		"long value":      strings.Repeat("o", 200),
		"wide characters": strings.Repeat("所", 60),
	}
	for name, owner := range cases {
		t.Run(name, func(t *testing.T) {
			_, stderr := verifyWithLocalConfig(t, identityConfig(t, "test"), identityConfig(t, owner))
			assertOneRowWidth(t, stderr)
			if !strings.Contains(boxText(stderr), owner) {
				t.Errorf("the whole value must be shown, got:\n%s", stderr)
			}
		})
	}
}

func TestWriteAlerts_LongValuesKeepTheRowWidth(t *testing.T) {
	long := strings.Repeat("v", 150)
	cases := map[string]func(*bytes.Buffer){
		"missing default options": func(buf *bytes.Buffer) {
			writeMissingDefaultOptionsAlert(buf, []defaultOptionAdvisory{
				{Field: long, Missing: []string{"P3"}, Repairable: true, Remedy: remedyConfigVerifyFix},
				{Field: long, Missing: []string{"P3"}, Remedy: remedyOrgSettings},
				{Field: "Priority", Missing: []string{long}, Remedy: remedyManualAlias([]string{long})},
			})
		},
		"missing status values": func(buf *bytes.Buffer) {
			writeMissingStatusAlert(buf, []string{long})
		},
	}
	for name, write := range cases {
		t.Run(name, func(t *testing.T) {
			buf := new(bytes.Buffer)
			write(buf)
			assertOneRowWidth(t, buf.String())
			if !strings.Contains(boxText(buf.String()), long) {
				t.Errorf("the whole value must be shown, got:\n%s", buf.String())
			}
		})
	}
}

// A value padded with spaces so that it wraps must not put its own text where a
// field row starts.
func TestWriteAlertRow_ContinuationRowCannotPassAsFieldRow(t *testing.T) {
	forged := "project.number:  1  →  1"
	for pad := 1; pad <= 80; pad++ {
		buf := new(bytes.Buffer)
		writeAlertRow(buf, "    project.owner:  test  →  x"+strings.Repeat(" ", pad)+forged)
		for _, line := range boxLines(buf.String()) {
			if strings.HasPrefix(line, "│    project.number") || strings.HasPrefix(line, "│  project.number") {
				t.Fatalf("padding %d put value text at a field row's indent:\n%s", pad, buf.String())
			}
		}
	}
}

// An owner holding a newline or tab is shown escaped: it adds no line to the
// box, where it could forge a row of the alert.
func TestConfigVerify_CriticalAlert_NewlineOrTabAddsNoLine(t *testing.T) {
	committed := identityConfig(t, "test")
	_, plain := verifyWithLocalConfig(t, committed, identityConfig(t, "evil"))
	cases := map[string]struct{ owner, shown string }{
		"newline": {"ev\nil", `ev\nil`},
		"tab":     {"ev\til", `ev\til`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, stderr := verifyWithLocalConfig(t, committed, identityConfig(t, tc.owner))
			if got, want := strings.Count(stderr, "\n"), strings.Count(plain, "\n"); got != want {
				t.Errorf("alert has %d lines, want %d:\n%s", got, want, stderr)
			}
			if strings.Contains(stderr, "\t") || !strings.Contains(stderr, tc.shown) {
				t.Errorf("expected the owner shown as %s, got:\n%q", tc.shown, stderr)
			}
			assertOneRowWidth(t, stderr)
		})
	}
}

// The priority field name, from .gh-pmu.json, goes into the default options box.
func TestConfigVerify_DefaultOptionsAlert_NewlineInFieldNameAddsNoLine(t *testing.T) {
	stderrFor := func(field string) string {
		content := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],` +
			`"fields":{"priority":{"field":"` + field + `","values":` + p0ToP2Values + `}}}`
		_, stderr, err := runVerifyOnCommittedConfig(t, content)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return stderr
	}
	plain, got := stderrFor("Pri-ority"), stderrFor(`Pri\nority`)
	if strings.Count(got, "\n") != strings.Count(plain, "\n") {
		t.Errorf("the field name added a line:\n%s", got)
	}
	if !strings.Contains(got, `• Pri\nority: P3`) {
		t.Errorf("expected the field name shown escaped, got:\n%s", got)
	}
}

// commitAndPush commits content as .gh-pmu.json, pushes it to a new origin/main
// and returns the working directory.
func commitAndPush(t *testing.T, content string) string {
	t.Helper()
	remote := t.TempDir()
	runGit(t, remote, "init", "--bare")
	dir := commitConfig(t, content)
	runGit(t, dir, "branch", "-M", "main")
	runGit(t, dir, "remote", "add", "origin", remote)
	runGit(t, dir, "push", "-u", "origin", "main")
	return dir
}

// runAdvisedRestore runs the git command the alert in output advises and returns
// the content .gh-pmu.json then has.
func runAdvisedRestore(t *testing.T, dir, output string) string {
	t.Helper()
	for _, line := range boxLines(output) {
		command := strings.TrimSpace(strings.Trim(line, "│"))
		if args, ok := strings.CutPrefix(command, "git "); ok {
			runGit(t, dir, strings.Fields(args)...)
			configPath, err := config.FindConfigFile(dir)
			if err != nil {
				t.Fatal(err)
			}
			content, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			return string(content)
		}
	}
	t.Fatalf("the alert advises no git command:\n%s", output)
	return ""
}

// Local matches HEAD and differs from origin/main only: the alert names
// origin/main, and its restore command restores that version.
func TestConfigVerify_Remote_CriticalAlert_NamesOriginMain(t *testing.T) {
	upstream := identityConfig(t, "upstream-owner")
	dir := commitAndPush(t, upstream)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "new-owner")), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "commit", "-am", "local change")

	_, stderr, err := runVerifyIn(t, dir, "--remote")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stderr, "differ from origin/main:") || strings.Contains(stderr, "HEAD") {
		t.Errorf("expected the alert to name origin/main and not HEAD, got:\n%s", stderr)
	}
	if got := runAdvisedRestore(t, dir, stderr); got != upstream {
		t.Errorf("the advised command left %s, want %s", got, upstream)
	}
}

// A change from HEAD names HEAD, and the restore command undoes it even when the
// change is staged.
func TestConfigVerify_CriticalAlert_NamesHEADAndRestoresStagedChange(t *testing.T) {
	committed := identityConfig(t, "test")
	dir := commitConfig(t, committed)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "other")), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".gh-pmu.json")

	_, stderr, err := runVerifyIn(t, dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stderr, "differ from HEAD:") || strings.Contains(stderr, "origin/main") {
		t.Errorf("expected the alert to name HEAD only, got:\n%s", stderr)
	}
	if got := runAdvisedRestore(t, dir, stderr); got != committed {
		t.Errorf("the advised command left %s, want %s", got, committed)
	}
}

// #1152: run from below the config's directory, the advised command still
// restores the config, at any depth.
func TestConfigVerify_CriticalAlert_RestoreRunsFromSubdirectory(t *testing.T) {
	cases := map[string]string{
		"one level":  "docs",
		"ten levels": "a/b/c/d/e/f/g/h/i/j",
	}
	for name, sub := range cases {
		t.Run(name, func(t *testing.T) {
			committed := identityConfig(t, "test")
			dir := commitConfig(t, committed)
			if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "other")), 0644); err != nil {
				t.Fatal(err)
			}
			subDir := filepath.Join(dir, filepath.FromSlash(sub))
			if err := os.MkdirAll(subDir, 0755); err != nil {
				t.Fatal(err)
			}
			originalDir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(subDir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(originalDir) })

			cmd := NewRootCommand()
			stderr := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(stderr)
			cmd.SetArgs([]string{"config", "verify"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := runAdvisedRestore(t, subDir, stderr.String()); got != committed {
				t.Errorf("the advised command left %s, want %s", got, committed)
			}
		})
	}
}

// #1131: a config that cannot be parsed leaves the identity fields uncompared,
// and verify says so instead of showing no alert.
func TestConfigVerify_UnparsableConfig_SaysCriticalCheckDidNotRun(t *testing.T) {
	valid := identityConfig(t, "test")
	cases := map[string]struct{ committed, local, want string }{
		"HEAD is not JSON": {"{not json", valid, "the reference config cannot be parsed"},
		"HEAD is empty":    {"", valid, "the reference config cannot be parsed"},
		"HEAD has a string project number": {`{"project":{"number":"1"}}`, valid,
			"the reference config cannot be parsed"},
		"local is not JSON": {valid, "{not json", "the local config cannot be parsed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, stderr := verifyWithLocalConfig(t, tc.committed, tc.local)
			want := "critical-field check against HEAD could not run: " + tc.want
			if !strings.Contains(stderr, want) {
				t.Errorf("expected %q, got:\n%s", want, stderr)
			}
		})
	}
}

func TestConfigVerify_Remote_UnparsableOriginMain_SaysCriticalCheckDidNotRun(t *testing.T) {
	dir := commitAndPush(t, "{not json")
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "test")), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "commit", "-am", "repair")

	_, stderr, err := runVerifyIn(t, dir, "--remote")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stderr, "critical-field check against origin/main could not run: the reference config cannot be parsed") {
		t.Errorf("expected the origin/main check to say it did not run, got:\n%s", stderr)
	}
	if strings.Contains(stderr, "against HEAD could not run") {
		t.Errorf("HEAD parses, so its check ran; got:\n%s", stderr)
	}
}

// ============================================================================
// config verify --json criticalCheckSkipped (#1135)
// ============================================================================

// repairedAfterUnparsableOrigin returns a repo whose origin/main config cannot
// be parsed while HEAD and the local file both hold local.
func repairedAfterUnparsableOrigin(t *testing.T, local string) string {
	t.Helper()
	dir := commitAndPush(t, "{not json")
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(local), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "commit", "-am", "repair")
	return dir
}

// skippedChecks returns criticalCheckSkipped from the report in stdout, failing
// when it is absent or not an array.
func skippedChecks(t *testing.T, stdout string) []string {
	t.Helper()
	raw, ok := decodeVerifyJSON(t, stdout)["criticalCheckSkipped"]
	if !ok {
		t.Fatalf("missing key criticalCheckSkipped in %s", stdout)
	}
	var skipped []string
	if err := json.Unmarshal(raw, &skipped); err != nil || skipped == nil {
		t.Fatalf("criticalCheckSkipped must be an array, got %s (%v)", raw, err)
	}
	return skipped
}

func TestConfigVerifyJSON_Remote_UnparsableOriginMain_ListsSkippedCheck(t *testing.T) {
	dir := repairedAfterUnparsableOrigin(t, identityConfig(t, "test"))

	stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := strings.Join(skippedChecks(t, stdout), ","); got != "origin/main" {
		t.Errorf("criticalCheckSkipped = %q, want origin/main", got)
	}
}

func TestConfigVerifyJSON_UnparsableConfig_ListsEachSkippedReference(t *testing.T) {
	valid := identityConfig(t, "test")
	cases := map[string]struct{ committed, local, want string }{
		"HEAD is not JSON":  {"{not json", valid, "HEAD"},
		"HEAD is empty":     {"", valid, "HEAD"},
		"local is not JSON": {valid, "{not json", "HEAD,origin/main"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// origin/main holds the valid config, so it is skipped only when
			// the local file is the one that cannot be parsed.
			dir := commitAndPush(t, valid)
			path := filepath.Join(dir, ".gh-pmu.json")
			if tc.committed != valid {
				if err := os.WriteFile(path, []byte(tc.committed), 0644); err != nil {
					t.Fatal(err)
				}
				runGit(t, dir, "commit", "-am", "change")
			}
			if err := os.WriteFile(path, []byte(tc.local), 0644); err != nil {
				t.Fatal(err)
			}

			stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := strings.Join(skippedChecks(t, stdout), ","); got != tc.want {
				t.Errorf("criticalCheckSkipped = %q, want %q", got, tc.want)
			}
		})
	}
}

// criticalDrift speaks only for checks that ran: a skipped check does not set
// it, and it stays true for a difference another check found.
func TestConfigVerifyJSON_CriticalDriftIsTrueOnlyForARunCheck(t *testing.T) {
	t.Run("checks ran and found nothing", func(t *testing.T) {
		dir := commitAndPush(t, identityConfig(t, "test"))
		stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		obj := decodeVerifyJSON(t, stdout)
		if got := string(obj["criticalCheckSkipped"]); got != "[]" {
			t.Errorf("criticalCheckSkipped = %s, want []", got)
		}
		if got := string(obj["criticalDrift"]); got != "false" {
			t.Errorf("criticalDrift = %s, want false", got)
		}
	})
	t.Run("the only attempted check was skipped", func(t *testing.T) {
		dir := commitConfig(t, "{not json")
		if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "test")), 0644); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := runVerifyIn(t, dir, "--json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := string(decodeVerifyJSON(t, stdout)["criticalDrift"]); got != "false" {
			t.Errorf("criticalDrift = %s, want false", got)
		}
	})
	t.Run("HEAD differs while origin/main is skipped", func(t *testing.T) {
		dir := repairedAfterUnparsableOrigin(t, identityConfig(t, "test"))
		if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(identityConfig(t, "other")), 0644); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := string(decodeVerifyJSON(t, stdout)["criticalDrift"]); got != "true" {
			t.Errorf("criticalDrift = %s, want true", got)
		}
		if got := strings.Join(skippedChecks(t, stdout), ","); got != "origin/main" {
			t.Errorf("criticalCheckSkipped = %q, want origin/main", got)
		}
	})
}

const strictIdentityConfig = `{"project":{"owner":"test","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`

// A strict config fails on a check that could not run, though nothing drifted,
// after the report is written.
func TestConfigVerifyJSON_Strict_UnparsableOriginMain_ExitsNonZero(t *testing.T) {
	dir := repairedAfterUnparsableOrigin(t, strictIdentityConfig)

	stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
	if err == nil {
		t.Fatalf("expected a strict config to exit non-zero, report: %s", stdout)
	}
	if !strings.Contains(err.Error(), "could not run against origin/main") {
		t.Errorf("the error must name origin/main, got: %v", err)
	}
	obj := decodeVerifyJSON(t, stdout)
	if string(obj["drifted"]) != "false" || string(obj["criticalDrift"]) != "false" {
		t.Errorf("local matches HEAD, got %s", stdout)
	}
	if got := strings.Join(skippedChecks(t, stdout), ","); got != "origin/main" {
		t.Errorf("criticalCheckSkipped = %q, want origin/main", got)
	}
}

// Both checks are skipped when the local file cannot be parsed; the error names
// both, though the same run also finds drift.
func TestConfigVerify_Strict_UnparsableLocal_ErrorNamesEachReference(t *testing.T) {
	dir := commitAndPush(t, strictIdentityConfig)
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}

	_, _, err := runVerifyIn(t, dir, "--remote")
	if err == nil {
		t.Fatal("expected a strict config to exit non-zero")
	}
	if !strings.Contains(err.Error(), "could not run against HEAD and origin/main") {
		t.Errorf("the error must name each reference, got: %v", err)
	}
}

func TestConfigVerifyJSON_Strict_ChecksRanAndFoundNothing_ExitsZero(t *testing.T) {
	dir := commitAndPush(t, strictIdentityConfig)

	stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := skippedChecks(t, stdout); len(got) != 0 {
		t.Errorf("criticalCheckSkipped = %v, want empty", got)
	}
}

// uncommittedConfig writes content as .gh-pmu.json in a repo with no commit and
// no origin, so neither HEAD nor origin/main can be read.
func uncommittedConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init")
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A config git cannot read is reported as before and is not a skipped check,
// even when the local file cannot be parsed either.
func TestConfigVerifyJSON_UnreadableReference_IsNotListedAsSkipped(t *testing.T) {
	t.Run("neither reference can be read", func(t *testing.T) {
		dir := uncommittedConfig(t, "{not json")
		stdout, stderr, err := runVerifyIn(t, dir, "--remote", "--json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := skippedChecks(t, stdout); len(got) != 0 {
			t.Errorf("criticalCheckSkipped = %v, want empty", got)
		}
		for _, want := range []string{"could not read committed config", "could not read origin/main config"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("expected %q, got:\n%s", want, stderr)
			}
		}
	})
	t.Run("only origin/main cannot be read", func(t *testing.T) {
		dir := commitConfig(t, identityConfig(t, "test"))
		if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte("{not json"), 0644); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := runVerifyIn(t, dir, "--remote", "--json")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := strings.Join(skippedChecks(t, stdout), ","); got != "HEAD" {
			t.Errorf("criticalCheckSkipped = %q, want HEAD", got)
		}
	})
	t.Run("strict config with no committed version fails on drift", func(t *testing.T) {
		dir := uncommittedConfig(t, strictIdentityConfig)
		stdout, _, err := runVerifyIn(t, dir, "--json")
		if err == nil || !strings.Contains(err.Error(), "resolve drift") {
			t.Errorf("expected the drift failure, got: %v", err)
		}
		if got := skippedChecks(t, stdout); len(got) != 0 {
			t.Errorf("criticalCheckSkipped = %v, want empty", got)
		}
	})
}

func TestConfigVerifyHelp_DescribesCriticalCheckSkipped(t *testing.T) {
	help := newConfigVerifyCommand().Long
	_, jsonHelp, found := strings.Cut(help, "\n--json writes")
	if !found || !strings.Contains(jsonHelp, "criticalCheckSkipped[]") {
		t.Errorf("the --json help must describe criticalCheckSkipped[], got:\n%s", help)
	}
}

// A run of characters that take no columns never fills a row by width, so a row
// also ends at a length: without that, measuring it costs the square of the run.
func TestWriteAlertRow_ZeroWidthRunIsSplitIntoBoundedRows(t *testing.T) {
	value := strings.Repeat("\u0301", 3000)
	buf := new(bytes.Buffer)
	writeAlertRow(buf, "  x"+value)

	assertOneRowWidth(t, buf.String())
	for _, line := range boxLines(buf.String()) {
		if len(line) > 1200 {
			t.Errorf("row is %d bytes, want at most 1200", len(line))
		}
	}
	if got := strings.Count(buf.String(), "\u0301"); got != 3000 {
		t.Errorf("rows hold %d of the value's 3000 characters", got)
	}
}

// verify reads the config after it found it, and that read checks the link for
// itself. The file is swapped for a link in between, through the resolver that
// --resolve-view builds there (#1181).
func TestConfigVerify_ReadDoesNotFollowALinkToAnotherShare(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.ConfigFileName)
	if err := os.WriteFile(path, []byte(shippedShareConfig), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cmd := &cobra.Command{}
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(new(bytes.Buffer))
	swapForLink := func() (backlogViewResolver, error) {
		if err := os.Remove(path); err != nil {
			t.Fatalf("failed to remove config: %v", err)
		}
		shipConfigLinkToShare(t, dir)
		return nil, errors.New("no client in this test")
	}

	err := runConfigVerifyWithDeps(cmd, &configVerifyOptions{dir: dir, resolveView: true}, swapForLink, nil)

	if !errors.Is(err, config.ErrLinkRootRefused) {
		t.Errorf("expected the read to refuse the link, got %v", err)
	}
}

// #1177: a repository can ship the checksum file as a link to a file of the
// user's, and verify prints the stored checksum on a mismatch.
func TestConfigVerify_LinkedChecksum_PrintsNothingFromTarget(t *testing.T) {
	dir := t.TempDir()
	content := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), content, 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	target := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(target, []byte("content-from-outside-the-project\n"), 0o600); err != nil {
		t.Fatalf("failed to seed the link target: %v", err)
	}
	symlinkAt(t, dir, target, integrity.ChecksumFileName)
	requireRealGit(t, dir)

	cmd := &cobra.Command{}
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)

	if err := runConfigVerifyWithDeps(cmd, &configVerifyOptions{dir: dir}, nil, nil); err != nil {
		t.Fatalf("expected no error, got: %v\n%s", err, out)
	}

	if strings.Contains(out.String(), "content-from-outside-the-project") {
		t.Errorf("verify printed the link target:\n%s", out)
	}
}

// #1177: a linked checksum file is not followed to see whether its target
// exists, so a dangling one does not read as absent.
func TestPreStampChecksumState_DanglingLinkedChecksum_IsUnknown(t *testing.T) {
	dir := t.TempDir()
	symlinkAt(t, dir, filepath.Join(t.TempDir(), "missing"), integrity.ChecksumFileName)

	got := preStampChecksumState(dir)

	if got != checksumUnknown {
		t.Errorf("preStampChecksumState = %d, want checksumUnknown (%d)", got, checksumUnknown)
	}
}

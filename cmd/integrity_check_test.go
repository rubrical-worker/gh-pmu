package cmd

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/integrity"
)

func TestRunIntegrityCheck_NoDrift_NoOutput(t *testing.T) {
	// ARRANGE: Config matches HEAD
	dir := t.TempDir()
	configContent := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, configContent, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	buf := new(bytes.Buffer)

	// ACT
	err := runIntegrityCheck(configPath, buf)

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	output := buf.String()
	if output != "" {
		t.Errorf("Expected no output for clean config, got: %q", output)
	}
}

func TestRunIntegrityCheck_WithDrift_WarnsUser(t *testing.T) {
	// ARRANGE: Config drifted from HEAD
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	modified := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)

	// ACT
	err := runIntegrityCheck(configPath, buf)

	// ASSERT: Warns but doesn't error (default non-strict)
	if err != nil {
		t.Fatalf("Expected no error (warn only), got: %v", err)
	}
	output := buf.String()
	if !containsStr(output, "Warning") {
		t.Errorf("Expected warning in output, got: %q", output)
	}
}

func TestRunIntegrityCheck_StrictMode_ReturnsError(t *testing.T) {
	// ARRANGE: Config with strict mode, drifted
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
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

	buf := new(bytes.Buffer)

	// ACT
	err := runIntegrityCheck(configPath, buf)

	// ASSERT: Strict mode returns error
	if err == nil {
		t.Fatal("Expected error in strict mode with drift")
	}
}

// #901: resolving project.view writes .gh-pmu.json on gh pmu's own behalf.
// Under strict mode drift is a hard error that blocks every subsequent command,
// so that write must not register as drift at all.
func TestRunIntegrityCheck_StrictMode_ViewWriteDoesNotBlock(t *testing.T) {
	// ARRANGE: strict-mode config committed without a resolved view
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"o","number":11},"repositories":["o/r"],"configIntegrity":"strict"}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// ACT: resolution writes the view number, exactly as the resolve site does
	resolved := []byte(`{"project":{"owner":"o","number":11,"view":2},"repositories":["o/r"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, resolved, 0644); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)
	err := runIntegrityCheck(configPath, buf)

	// ASSERT: no error, and nothing shouted at the user
	if err != nil {
		t.Fatalf("Expected a resolved project.view not to block strict mode, got: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("Expected no drift warning for a tool-written project.view, got: %s", buf.String())
	}
}

// The exclusion must not become a hole: a strict-mode repo whose owner changed
// still has to be blocked, even when project.view moved in the same edit.
func TestRunIntegrityCheck_StrictMode_RealDriftAlongsideViewStillBlocks(t *testing.T) {
	// ARRANGE
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"o","number":11,"view":1},"repositories":["o/r"],"configIntegrity":"strict"}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	tampered := []byte(`{"project":{"owner":"attacker","number":11,"view":2},"repositories":["o/r"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)

	// ACT
	err := runIntegrityCheck(configPath, buf)

	// ASSERT
	if err == nil {
		t.Fatal("Expected an owner change to still block strict mode")
	}
	if !strings.Contains(buf.String(), "project.owner") {
		t.Errorf("Expected project.owner in the drift warning, got: %s", buf.String())
	}
	if strings.Contains(buf.String(), "project.view") {
		t.Errorf("project.view should not appear in the drift warning, got: %s", buf.String())
	}
}

// #865 Gap 1: strict mode is decided from HEAD-or-local.
func TestIsStrictModeEither(t *testing.T) {
	strict := []byte(`{"configIntegrity":"strict"}`)
	notStrict := []byte(`{"project":{"owner":"x"}}`)
	cases := []struct {
		name        string
		local, head []byte
		want        bool
	}{
		{"local strict, head not", strict, notStrict, true},
		{"local not, head strict", notStrict, strict, true},
		{"both strict", strict, strict, true},
		{"neither strict", notStrict, notStrict, false},
		{"head nil, local strict", strict, nil, true},
		{"head nil, local not", notStrict, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isStrictModeEither(tc.local, tc.head); got != tc.want {
				t.Errorf("isStrictModeEither = %v, want %v", got, tc.want)
			}
		})
	}
}

// #865 Gap 1 (AC1/AC4): removing the strict key locally must not disable
// enforcement while HEAD still declares strict.
func TestRunIntegrityCheck_TamperedStrictKeyStillEnforced(t *testing.T) {
	dir := t.TempDir()
	committed := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, committed, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Tamper: drop the strict key AND drift a value.
	tampered := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err == nil {
		t.Fatal("Expected strict-mode error: HEAD declares strict, so removing the local key must not disable enforcement")
	}
}

// #865 Gap 2 (AC2/AC4): the committed baseline is read with a cwd-relative
// pathspec, so drift is detected when the config lives in a monorepo subdirectory.
func TestRunIntegrityCheck_MonorepoSubdirectoryBaseline(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init")

	subdir := filepath.Join(root, "packages", "app")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(subdir, ".gh-pmu.json")
	committed := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, committed, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "packages/app/.gh-pmu.json")
	runGit(t, root, "commit", "-m", "init")

	// Drift the subdirectory config locally.
	tampered := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}

	// New (cwd-relative) pathspec reads the subdir baseline -> drift -> strict error.
	// The old repo-root pathspec would fail to find the baseline and silently skip.
	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err == nil {
		t.Fatal("Expected drift detection against the subdirectory's committed baseline")
	}
}

// #965: writeDriftedConfig commits original and then writes modified locally,
// returning the config path.
func writeDriftedConfig(t *testing.T, original, modified string) string {
	t.Helper()
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")
	if modified != original {
		if err := os.WriteFile(configPath, []byte(modified), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return configPath
}

// mustReadConfig returns the content of the config at path.
func mustReadConfig(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// #965: a strict-mode failure must not record the daily throttle, or every
// later command that day skips the check while the drift is still present.
func TestRunIntegrityCheck_StrictDrift_FailsOnEveryRun(t *testing.T) {
	configPath := writeDriftedConfig(t,
		`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`,
		`{"project":{"owner":"changed","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)

	for run := 1; run <= 2; run++ {
		err := runIntegrityCheck(configPath, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "strict mode") {
			t.Fatalf("run %d: expected the strict-mode error while drift persists, got: %v", run, err)
		}
	}
}

// #965: a clean strict-mode run records the daily throttle, but drift
// introduced later the same day must still fail the next command.
func TestRunIntegrityCheck_StrictCleanThenDrift_FailsSameDay(t *testing.T) {
	clean := `{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`
	configPath := writeDriftedConfig(t, clean, clean)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("clean run: expected no error, got: %v", err)
	}

	drifted := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, drifted, 0644); err != nil {
		t.Fatal(err)
	}

	err := runIntegrityCheck(configPath, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error for drift introduced after a clean run today, got: %v", err)
	}
}

// #965: removing the strict key locally after a clean run must not let the
// throttle skip the check while HEAD still declares strict.
func TestRunIntegrityCheck_StrictCleanThenStrictKeyRemoved_FailsSameDay(t *testing.T) {
	clean := `{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`
	configPath := writeDriftedConfig(t, clean, clean)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("clean run: expected no error, got: %v", err)
	}

	tampered := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err == nil {
		t.Fatal("expected the strict-mode error: HEAD declares strict, so the throttle must not skip the check")
	}
}

// #965: once warn mode has recorded today's throttle, later runs skip the
// check without spawning git to read HEAD.
func TestRunIntegrityCheck_ThrottledWarnMode_DoesNotReadHEAD(t *testing.T) {
	configPath := writeDriftedConfig(t,
		`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`,
		`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("first run: expected no error in warn mode, got: %v", err)
	}

	reads := 0
	orig := integrityReadHEAD
	integrityReadHEAD = func(dir, ref string) ([]byte, error) {
		reads++
		return orig(dir, ref)
	}
	t.Cleanup(func() { integrityReadHEAD = orig })

	buf := new(bytes.Buffer)
	if err := runIntegrityCheck(configPath, buf); err != nil {
		t.Fatalf("throttled run: expected no error, got: %v", err)
	}
	if reads != 0 {
		t.Errorf("expected a throttled warn-mode run not to read HEAD, but it read it %d time(s)", reads)
	}
	if buf.Len() != 0 {
		t.Errorf("expected no output from a throttled run, got: %q", buf.String())
	}
}

// #1005: a warn-mode run records today's throttle; later the same day HEAD
// becomes strict (a pull or branch switch) and the user removes the strict key
// locally while drifting. The throttle was recorded against different local
// content, so it must not skip the check: HEAD is read and strict mode fails.
func TestRunIntegrityCheck_WarnThrottleThenHEADStrict_FailsSameDay(t *testing.T) {
	configPath := writeDriftedConfig(t,
		`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`,
		`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	dir := filepath.Dir(configPath)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("warn-mode run: expected no error, got: %v", err)
	}

	// HEAD becomes strict, as a pull would bring it.
	strict := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, strict, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "strict")

	// The user removes the strict key locally and drifts the config.
	tampered := []byte(`{"project":{"owner":"tampered","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, tampered, 0644); err != nil {
		t.Fatal(err)
	}

	err := runIntegrityCheck(configPath, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error: HEAD declares strict and the local file changed since the throttle was recorded, got: %v", err)
	}
}

// #1005 (fix cycle 1): HEAD turns strict after a warn-mode run, and the user
// restores the local file to exactly the content that run recorded (as a
// stash, pull, pop and strict-key deletion would). The local checksum still
// matches, but HEAD moved, so the throttle must not skip the check.
func TestRunIntegrityCheck_WarnThrottleThenHEADStrict_SameLocalContent_FailsSameDay(t *testing.T) {
	local := `{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`
	configPath := writeDriftedConfig(t,
		`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`,
		local)
	dir := filepath.Dir(configPath)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("warn-mode run: expected no error, got: %v", err)
	}

	// HEAD gains only the strict key.
	strict := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, strict, 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "strict")

	// The local file is restored byte-for-byte to the recorded content.
	if err := os.WriteFile(configPath, []byte(local), 0644); err != nil {
		t.Fatal(err)
	}

	err := runIntegrityCheck(configPath, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error: HEAD moved to a strict commit since the throttle was recorded, got: %v", err)
	}
}

// #965: a clean strict-mode run leaves no throttle, so a later run whose local
// strict key was removed cannot skip the check without reading HEAD.
func TestRunIntegrityCheck_StrictNoDrift_DoesNotRecordThrottle(t *testing.T) {
	clean := `{"project":{"owner":"o","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`
	configPath := writeDriftedConfig(t, clean, clean)

	if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	throttled, err := integrity.IsThrottled(filepath.Dir(configPath), mustReadConfig(t, configPath), integrity.HeadCommit(filepath.Dir(configPath)))
	if err != nil {
		t.Fatalf("IsThrottled: %v", err)
	}
	if throttled {
		t.Error("expected a strict-mode run not to record the daily throttle")
	}
}

// #965: the throttle is still recorded when no drift is found and in warn mode.
func TestRunIntegrityCheck_RecordsThrottle_NoDriftAndWarnMode(t *testing.T) {
	cases := []struct {
		name, original, modified string
	}{
		{"warn-mode drift",
			`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`,
			`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`},
		{"no drift",
			`{"project":{"owner":"o","number":1},"repositories":["test/repo"]}`,
			`{"project":{"owner":"o","number":1},"repositories":["test/repo"]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := writeDriftedConfig(t, tc.original, tc.modified)
			if err := runIntegrityCheck(configPath, new(bytes.Buffer)); err != nil {
				t.Fatalf("expected no error, got: %v", err)
			}
			throttled, err := integrity.IsThrottled(filepath.Dir(configPath), mustReadConfig(t, configPath), integrity.HeadCommit(filepath.Dir(configPath)))
			if err != nil {
				t.Fatalf("IsThrottled: %v", err)
			}
			if !throttled {
				t.Error("expected the daily throttle to be recorded")
			}
		})
	}
}

func TestRunIntegrityCheck_Throttled_Skips(t *testing.T) {
	// ARRANGE: Config drifted BUT throttle is active
	dir := t.TempDir()
	original := []byte(`{"project":{"owner":"original","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, original, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	// Modify config
	modified := []byte(`{"project":{"owner":"changed","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, modified, 0644); err != nil {
		t.Fatal(err)
	}

	// Set throttle to today, recorded against the current local content
	if err := integrity.RecordCheck(dir, modified, integrity.HeadCommit(dir)); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)

	// ACT
	err := runIntegrityCheck(configPath, buf)

	// ASSERT: Throttled, so no output and no error
	if err != nil {
		t.Fatalf("Expected no error when throttled, got: %v", err)
	}
	output := buf.String()
	if output != "" {
		t.Errorf("Expected no output when throttled, got: %q", output)
	}
}

// errStubReadFailed is the read failure stubUnreadableHEAD returns. It is a
// plain error, not git's: it stands for a failure that carries no git stderr
// (git missing from PATH, say). What git itself reports is covered by the
// RealGit tests below, which go through the real reader.
var errStubReadFailed = errors.New("stub: committed config read failed")

// stubUnreadableHEAD makes the committed config unreadable for one test.
func stubUnreadableHEAD(t *testing.T) {
	t.Helper()
	orig := integrityReadHEAD
	integrityReadHEAD = func(dir, ref string) ([]byte, error) {
		return nil, errStubReadFailed
	}
	t.Cleanup(func() { integrityReadHEAD = orig })
}

// requireRealGit skips the test when git is not on PATH, and pins git's
// messages to English and its repository discovery to dir, so a repository
// above the temp directory cannot be found.
func requireRealGit(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	t.Setenv("LC_ALL", "C")
	t.Setenv("LANGUAGE", "C")
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
}

const strictUncommittedConfig = `{"project":{"owner":"o","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`

// #1036 (fix cycle 1): through the real reader and real git. The repository
// has a commit, but the strict-mode config was never committed: the command is
// blocked and the warning carries the reason git gave, which git writes to
// stderr — the error value alone says only "exit status 128".
func TestRunIntegrityCheck_StrictMode_RealGit_ConfigNotCommitted_WarningCarriesGitReason(t *testing.T) {
	dir := t.TempDir()
	requireRealGit(t, dir)
	runGit(t, dir, "init")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-m", "init")

	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(strictUncommittedConfig), 0644); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)
	err := runIntegrityCheck(configPath, buf)

	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error for a config absent from HEAD, got: %v", err)
	}
	if !strings.Contains(buf.String(), "fatal:") || !strings.Contains(buf.String(), "exists on disk, but not in 'HEAD'") {
		t.Errorf("expected the warning to carry git's own reason from stderr, got: %q", buf.String())
	}
}

// #1036 (fix cycle 1): through the real reader and real git, in a directory
// that is not a repository at all.
func TestRunIntegrityCheck_StrictMode_RealGit_NotARepository_WarningCarriesGitReason(t *testing.T) {
	dir := t.TempDir()
	requireRealGit(t, dir)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(strictUncommittedConfig), 0644); err != nil {
		t.Fatal(err)
	}

	buf := new(bytes.Buffer)
	err := runIntegrityCheck(configPath, buf)

	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error outside a repository, got: %v", err)
	}
	if !strings.Contains(buf.String(), "fatal: not a git repository") {
		t.Errorf("expected the warning to carry git's own reason from stderr, got: %q", buf.String())
	}
}

// #1036: strict mode must not fail open. When the local config declares strict
// and the committed config cannot be read, there is no baseline to check
// against, so the command is blocked and the user is told why.
func TestRunIntegrityCheck_StrictMode_UnreadableHEAD_WarnsAndReturnsError(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	strict := []byte(`{"project":{"owner":"o","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`)
	if err := os.WriteFile(configPath, strict, 0644); err != nil {
		t.Fatal(err)
	}
	stubUnreadableHEAD(t)

	buf := new(bytes.Buffer)
	err := runIntegrityCheck(configPath, buf)

	if err == nil || !strings.Contains(err.Error(), "strict mode") {
		t.Fatalf("expected the strict-mode error when HEAD's config cannot be read, got: %v", err)
	}
	if !strings.Contains(buf.String(), "Warning") || !strings.Contains(buf.String(), "HEAD") {
		t.Errorf("expected a warning naming the unreadable HEAD config, got: %q", buf.String())
	}
	if !strings.Contains(buf.String(), errStubReadFailed.Error()) {
		t.Errorf("expected the warning to print a read error that carries no git stderr, got: %q", buf.String())
	}
}

// #1036: warn mode keeps the silent skip when the committed config cannot be
// read (a new repository whose config is not committed yet).
func TestRunIntegrityCheck_WarnMode_UnreadableHEAD_SkipsSilently(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	warn := []byte(`{"project":{"owner":"o","number":1},"repositories":["test/repo"]}`)
	if err := os.WriteFile(configPath, warn, 0644); err != nil {
		t.Fatal(err)
	}
	stubUnreadableHEAD(t)

	buf := new(bytes.Buffer)
	if err := runIntegrityCheck(configPath, buf); err != nil {
		t.Fatalf("expected no error in warn mode when HEAD's config cannot be read, got: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("expected no output in warn mode when HEAD's config cannot be read, got: %q", buf.String())
	}
}

func TestRunIntegrityCheck_Performance(t *testing.T) {
	// ARRANGE: Create config and git repo
	dir := t.TempDir()
	configContent := []byte(`{"project":{"owner":"test","number":1},"repositories":["test/repo"]}`)
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, configContent, 0644); err != nil {
		t.Fatal(err)
	}

	runGit(t, dir, "init")
	runGit(t, dir, "add", ".gh-pmu.json")
	runGit(t, dir, "commit", "-m", "init")

	buf := new(bytes.Buffer)

	// ACT: Time the check
	start := time.Now()
	err := runIntegrityCheck(configPath, buf)
	elapsed := time.Since(start)

	// ASSERT: No error. The check shells out to git, so its wall-clock time
	// depends on machine load; the 200ms budget is opt-in only
	// (GH_PMU_PERF_TESTS=1) so a loaded machine cannot fail the default run.
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if os.Getenv("GH_PMU_PERF_TESTS") != "1" {
		t.Logf("Integrity check took %v (timing budget not enforced; set GH_PMU_PERF_TESTS=1)", elapsed)
		return
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("Integrity check took %v, expected <200ms", elapsed)
	}
}

// The check reads the config on every command that is not exempt. A link it has
// not checked is one it cannot read, so it says nothing and asks git nothing,
// even where the file behind the link would declare strict mode (#1181).
func TestRunIntegrityCheck_ConfigLinkToAnotherShareIsNotRead(t *testing.T) {
	dir := t.TempDir()
	standIn := shipConfigLinkToShare(t, dir)
	strict := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],"configIntegrity":"strict"}`
	if err := os.WriteFile(standIn, []byte(strict), 0o600); err != nil {
		t.Fatalf("failed to seed the stand-in: %v", err)
	}
	previous := integrityReadHEAD
	t.Cleanup(func() { integrityReadHEAD = previous })
	headReads := 0
	integrityReadHEAD = func(string, string) ([]byte, error) {
		headReads++
		return nil, errors.New("not to be asked")
	}
	buf := new(bytes.Buffer)

	err := runIntegrityCheck(filepath.Join(dir, ".gh-pmu.json"), buf)

	if err != nil || buf.Len() != 0 || headReads != 0 {
		t.Errorf("expected the link not to be read, got %v, output %q, %d HEAD reads", err, buf.String(), headReads)
	}
}

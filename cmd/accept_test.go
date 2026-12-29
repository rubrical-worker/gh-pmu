package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/config"
)

func TestAcceptCommand_WritesAcceptanceToConfig(t *testing.T) {
	// ARRANGE: Create temp dir with minimal config
	tmpDir := t.TempDir()
	cfg := config.Config{
		Project: config.Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	configPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT: Run accept command with --yes flag
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", tmpDir})
	err := cmd.Execute()

	// ASSERT: No error and acceptance recorded
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Read back config
	updatedCfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}

	if updatedCfg.Acceptance == nil {
		t.Fatal("Expected acceptance to be set")
	}

	if !updatedCfg.Acceptance.Accepted {
		t.Error("Expected accepted to be true")
	}

	if updatedCfg.Acceptance.Version == "" {
		t.Error("Expected version to be set")
	}

	if updatedCfg.Acceptance.Date == "" {
		t.Error("Expected date to be set")
	}

	if updatedCfg.Acceptance.User == "" {
		t.Error("Expected user to be set")
	}
}

// runAcceptInChecksummedDir writes a minimal config to a temp dir, seeds its
// stored checksum (stale when asked), runs accept --yes on it and returns the
// dir and the seeded checksum.
func runAcceptInChecksummedDir(t *testing.T, stale bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}
	stored := seedStoredChecksum(t, dir, stale)
	runAcceptIn(t, dir)
	return dir, stored
}

// runAcceptIn runs accept --yes on the config in dir.
func runAcceptIn(t *testing.T, dir string) {
	t.Helper()
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", dir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Expected no error, got: %v\n%s", err, buf.String())
	}
}

// accept rewrites .gh-pmu.json; a stored checksum that already differed from
// the config before that write is left as it was (#1060).
func TestAcceptCommand_PreExistingChecksumMismatch_LeavesStoredChecksum(t *testing.T) {
	dir, stored := runAcceptInChecksummedDir(t, true)
	assertStoredChecksum(t, dir, stored, "accept over a pre-existing mismatch")
}

// A stored checksum that matched before accept follows the rewrite.
func TestAcceptCommand_MatchingChecksum_FollowsTheWrite(t *testing.T) {
	dir, _ := runAcceptInChecksummedDir(t, false)
	assertStoredChecksum(t, dir, currentConfigChecksum(t, dir), "accept over a matching checksum")
}

// With no stored checksum, accept does not create one (#1060).
func TestAcceptCommand_NoStoredChecksum_CreatesNone(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	runAcceptIn(t, dir)

	assertNoChecksumFile(t, dir, "accept with no stored checksum")
}

func TestAcceptCommand_ShowsTermsText(t *testing.T) {
	// ARRANGE: Create temp dir with minimal config
	tmpDir := t.TempDir()
	cfg := config.Config{
		Project: config.Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	configPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT: Run accept command with --yes flag
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", tmpDir})
	_ = cmd.Execute()

	// ASSERT: Output contains terms text
	output := buf.String()
	if !strings.Contains(output, "Terms and Conditions") {
		t.Error("Expected output to contain terms text")
	}
}

func TestAcceptCommand_ShowsSharedAcceptanceNotice(t *testing.T) {
	// ARRANGE: Create temp dir with minimal config
	tmpDir := t.TempDir()
	cfg := config.Config{
		Project: config.Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	configPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT: Run accept with --yes
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", tmpDir})
	_ = cmd.Execute()

	// ASSERT: Output contains shared acceptance notice
	output := buf.String()
	if !strings.Contains(output, "all users") || !strings.Contains(output, "collaborator") {
		t.Error("Expected shared acceptance notice mentioning all users/collaborators")
	}
}

func TestAcceptCommand_LongDescriptionReferencesPraxis(t *testing.T) {
	cmd := NewRootCommand()
	acceptCmd, _, _ := cmd.Find([]string{"accept"})
	if acceptCmd == nil {
		t.Fatal("Expected to find accept subcommand")
	}

	long := acceptCmd.Long
	if !strings.Contains(long, "Praxis Management Utility") {
		t.Errorf("Expected accept Long description to reference 'Praxis Management Utility', got: %s", long)
	}
}

func TestAcceptCommand_RecordsVersion(t *testing.T) {
	// ARRANGE: Create temp dir with minimal config
	tmpDir := t.TempDir()
	cfg := config.Config{
		Project: config.Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	configPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", tmpDir})
	_ = cmd.Execute()

	// ASSERT: Version matches effective version (getVersion uses source constant when ldflags empty)
	updatedCfg, _ := config.Load(configPath)
	expected := getVersion()
	if updatedCfg.Acceptance.Version != expected {
		t.Errorf("Expected version %q, got %q", expected, updatedCfg.Acceptance.Version)
	}
}

func TestAcceptCommand_SavesAcceptanceToJSON(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.Config{
		Project: config.Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	configPath := filepath.Join(tmpDir, config.ConfigFileName)
	if err := os.WriteFile(configPath, data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", tmpDir})
	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify JSON config was updated with acceptance
	jsonCfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("Failed to load JSON config: %v", err)
	}
	if jsonCfg.Acceptance == nil || !jsonCfg.Acceptance.Accepted {
		t.Error("Expected JSON config to contain acceptance")
	}

	// Verify no YAML companion was created
	yamlPath := filepath.Join(tmpDir, ".gh-pmu.yml")
	if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
		t.Error("Expected no YAML companion to be created")
	}
}

// initRepoWithGitUser creates a git repository holding a minimal gh-pmu
// config and a repository-local user.name, and returns its path.
func initRepoWithGitUser(t *testing.T, userName string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", userName},
	} {
		gitCmd := exec.Command("git", args...)
		gitCmd.Dir = dir
		if out, err := gitCmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	cfg := config.Config{
		Project:      config.Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}
	data, _ := json.MarshalIndent(&cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), data, 0644); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}
	return dir
}

// isolateGlobalGitUser points git's global config at a temp file naming
// globalName and disables the system config, so the test does not depend
// on the machine's git identity.
func isolateGlobalGitUser(t *testing.T, globalName string) {
	t.Helper()
	globalCfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = "+globalName+"\n"), 0644); err != nil {
		t.Fatalf("Failed to write global git config: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// chdirForTest changes the working directory and restores it on cleanup.
func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get working directory: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to change directory: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
}

func TestAcceptCommand_DirRecordsTargetRepositoryGitUser(t *testing.T) {
	isolateGlobalGitUser(t, "Global Fallback User")
	cwdRepo := initRepoWithGitUser(t, "Working Directory User")
	targetRepo := initRepoWithGitUser(t, "Target Repository User")
	chdirForTest(t, cwdRepo)

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes", "--dir", targetRepo})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	updatedCfg, err := config.Load(filepath.Join(targetRepo, config.ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if got := updatedCfg.Acceptance.User; got != "Target Repository User" {
		t.Errorf("Expected acceptance user of the --dir repository %q, got %q", "Target Repository User", got)
	}
}

func TestAcceptCommand_WithoutDirRecordsWorkingDirectoryGitUser(t *testing.T) {
	isolateGlobalGitUser(t, "Global Fallback User")
	cwdRepo := initRepoWithGitUser(t, "Working Directory User")
	chdirForTest(t, cwdRepo)

	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs([]string{"accept", "--yes"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	updatedCfg, err := config.Load(filepath.Join(cwdRepo, config.ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if got := updatedCfg.Acceptance.User; got != "Working Directory User" {
		t.Errorf("Expected acceptance user of the working directory %q, got %q", "Working Directory User", got)
	}
}

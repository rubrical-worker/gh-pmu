//go:build e2e

package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"encoding/json"
)

// TestInitNonInteractiveMode tests the init command in non-interactive mode.
// This copies from the user fixture's template project (fixture_test.go).
func TestInitNonInteractiveMode(t *testing.T) {
	f := requireFixture(t, userFixture)
	// Create a temp directory for the init test
	tmpDir := t.TempDir()

	// Initialize git repo (some init validation may need it)
	initGitRepo(t, tmpDir)

	t.Run("non-interactive_creates_config", func(t *testing.T) {
		// Run init in non-interactive mode
		result := runPMU(t, tmpDir, "init",
			"--non-interactive",
			"--source-project", strconv.Itoa(f.TemplateProject),
			"--repo", f.Repo,
		)

		assertExitCode(t, result, 0)

		// Clean up the created project
		projNum := extractProjectNumber(t, result.Stdout)
		if projNum > 0 {
			t.Cleanup(func() { deleteTestProject(t, projNum) })
		}

		// The link step warns rather than fails, so check it explicitly (#1007).
		if strings.Contains(result.Stderr, "could not link repository") {
			t.Errorf("Expected no link warning on stderr\n%s", describeResult(result))
		}
		if projNum <= 0 {
			t.Fatalf("Expected a new project number in init output\n%s", describeResult(result))
		}
		linked, err := repoLinkedProjects(f.Repo)
		if err != nil {
			t.Fatalf("Could not read the projects linked to %s: %v", f.Repo, err)
		}
		if !containsInt(linked, projNum) {
			t.Errorf("Expected %s to be linked to new project #%d, linked projects: %v", f.Repo, projNum, linked)
		}

		// Verify config file was created
		configPath := filepath.Join(tmpDir, ".gh-pmu.json")
		if _, err := os.Stat(configPath); os.IsNotExist(err) {
			t.Error("Config file was not created")
		}

		// Read and validate config
		configData, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("Failed to read config: %v", err)
		}

		var config map[string]interface{}
		if err := json.Unmarshal(configData, &config); err != nil {
			t.Fatalf("Failed to parse config: %v", err)
		}

		// Verify project section
		project, ok := config["project"].(map[string]interface{})
		if !ok {
			t.Error("Config missing 'project' section")
		} else {
			// Non-interactive mode copies from source project, so the new
			// project number will differ from the source (41). Just verify
			// a positive number was assigned.
			if num, ok := project["number"].(float64); !ok || num <= 0 {
				t.Errorf("Expected positive project number, got %v", project["number"])
			}
			if project["owner"] != f.Owner {
				t.Errorf("Expected owner %q, got %v", f.Owner, project["owner"])
			}
		}

		// Verify repositories section
		repos, ok := config["repositories"].([]interface{})
		if !ok {
			t.Error("Config missing 'repositories' section")
		} else if len(repos) == 0 {
			t.Error("No repositories configured")
		} else if repos[0] != f.Repo {
			t.Errorf("Expected repo %q, got %v", f.Repo, repos[0])
		}

		// Verify framework defaults to IDPF
		if framework, ok := config["framework"].(string); ok {
			if framework != "IDPF" {
				t.Errorf("Expected framework 'IDPF', got %q", framework)
			}
		}

		// Verify metadata section exists
		if _, ok := config["metadata"]; !ok {
			t.Error("Config missing 'metadata' section")
		}
	})
}

// TestInitNonInteractiveFrameworkNone tests init with --framework none.
func TestInitNonInteractiveFrameworkNone(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()
	initGitRepo(t, tmpDir)

	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", f.Repo,
		"--framework", "none",
	)

	assertExitCode(t, result, 0)

	// Clean up the created project
	if projNum := extractProjectNumber(t, result.Stdout); projNum > 0 {
		t.Cleanup(func() { deleteTestProject(t, projNum) })
	}

	// Read and validate config
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(configData, &config); err != nil {
		t.Fatalf("Failed to parse config: %v", err)
	}

	// Verify framework is none
	if framework, ok := config["framework"].(string); ok {
		if framework != "none" {
			t.Errorf("Expected framework 'none', got %q", framework)
		}
	} else {
		t.Error("Framework field not found in config")
	}
}

// TestInitNonInteractiveWithOwner tests that --owner is honored over the owner
// that would otherwise be inferred from --repo.
//
// The user fixture's template project and project creation only work under
// its own owner, so --owner must be that owner.
// To make the flag's effect observable, --repo deliberately points at a repo under
// a DIFFERENT owner (octocat/Hello-World). Repository linking and label creation are
// warn-only in init (init.go / init_atomic.go), so the unrelated repo does not fail
// init. If --owner were ignored, the resolved owner would fall back to the --repo
// owner "octocat", the template project lookup under octocat would fail, and init would
// exit non-zero. Honoring --owner yields exit 0 and project.owner == the fixture owner
// — distinguishable from the repo owner, unlike the previous same-owner assertion.
func TestInitNonInteractiveWithOwner(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()
	initGitRepo(t, tmpDir)

	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", "octocat/Hello-World", // repo owner deliberately != --owner
		"--owner", f.Owner,
	)

	assertExitCode(t, result, 0)

	// Clean up the created project (created under the --owner, the fixture owner)
	if projNum := extractProjectNumber(t, result.Stdout); projNum > 0 {
		t.Cleanup(func() { deleteTestProject(t, projNum) })
	}

	// Parse the generated config and assert project.owner reflects --owner, not the
	// --repo owner. A silently-ignored --owner could not produce this value.
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(configData, &config); err != nil {
		t.Fatalf("Failed to parse config: %v", err)
	}

	project, ok := config["project"].(map[string]interface{})
	if !ok {
		t.Fatalf("Config missing 'project' section")
	}
	if project["owner"] != f.Owner {
		t.Errorf("Expected project.owner %q (from --owner), got %v — --owner not honored", f.Owner, project["owner"])
	}
}

// TestInitNonInteractiveOverwrite tests the --yes + --force combo for overwriting
// when the existing config declares a project number. Since #847 added a guard
// that refuses --source-project against a repo whose .gh-pmu.json declares a
// project (steering users toward --project <existing>), the explicit-replace
// path now requires --force in addition to --yes.
func TestInitNonInteractiveOverwrite(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()
	initGitRepo(t, tmpDir)

	// Create existing config with a project number — triggers the #847 guard.
	existingConfig := `{"project":{"name":"existing","owner":"test","number":999}}`
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(existingConfig), 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}

	// Run init with --yes + --force to overwrite (--yes alone is no longer enough
	// when the existing config has a project number; --force confirms the user
	// really wants to replace the project pointer rather than re-link via --project).
	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", f.Repo,
		"--yes",
		"--force",
	)

	assertExitCode(t, result, 0)

	// Clean up the created project
	if projNum := extractProjectNumber(t, result.Stdout); projNum > 0 {
		t.Cleanup(func() { deleteTestProject(t, projNum) })
	}

	// Verify config was overwritten
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	if strings.Contains(string(configData), "existing") {
		t.Error("Expected existing config to be overwritten")
	}
	if !strings.Contains(string(configData), f.Owner) {
		t.Error("Expected new config to contain repo owner")
	}
}

// TestInitRollbackOnPostCreateFailure checks against real GitHub that init
// deletes the project it created when a later step fails (#847, #1009).
//
// The failure is natural, with no product hook (approach (a) of #1009), and
// one init's up-front replaceability probe (guardExisting, #1050) cannot see:
// the pre-existing .gh-pmu.json stays writable, so the probe's open succeeds,
// and the write-config step — the last one, after the project is created —
// fails later inside config.WriteFileAtomic (blockConfigReplace). write-config
// sets configRewritten=true defensively (cmd/init_atomic.go), although the
// failed write leaves the file unchanged.
func TestInitRollbackOnPostCreateFailure(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()
	initGitRepo(t, tmpDir)

	// The existing config names a project, so --source-project needs --force
	// as well as --yes (sourceProjectGuard).
	existingConfig := []byte(`{"project":{"name":"existing","owner":"test","number":999}}`)
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, existingConfig, 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}
	blockConfigReplace(t, tmpDir, configPath)

	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", f.Repo,
		"--yes",
		"--force",
	)

	trailer, ok := parseInitFailureTrailer(result.Stderr)
	// The trailer names the project on failure; stdout names it if init
	// unexpectedly succeeded.
	projNum := extractProjectNumber(t, result.Stdout)
	if ok {
		projNum, _ = strconv.Atoi(trailer["destinationProjectNumber"])
	}
	// Backstop: a project left behind is deleted however the test fails.
	t.Cleanup(func() {
		if projNum <= 0 {
			return
		}
		if exists, err := projectExists(f, projNum); err != nil || exists {
			deleteTestProject(t, projNum)
		}
	})

	if result.ExitCode == 0 {
		t.Fatalf("Expected init to fail at write-config, got exit 0\n%s", describeResult(result))
	}
	if !ok {
		t.Fatalf("Expected the init failure trailer on stderr\n%s", describeResult(result))
	}
	if projNum <= 0 {
		t.Fatalf("Expected a positive destinationProjectNumber, got %q\n%s", trailer["destinationProjectNumber"], describeResult(result))
	}
	if trailer["failedStep"] != "write-config" {
		t.Errorf("Expected failedStep=write-config, got %q", trailer["failedStep"])
	}
	if trailer["configRewritten"] != "true" {
		t.Errorf("Expected configRewritten=true (set defensively when write-config fails), got %q", trailer["configRewritten"])
	}

	exists, err := projectExists(f, projNum)
	if err != nil {
		t.Fatalf("Could not check whether project #%d was rolled back: %v", projNum, err)
	}
	if exists {
		t.Errorf("Expected rollback to delete project #%d under %s, but it still exists", projNum, f.Owner)
	}

	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config after the failed init: %v", err)
	}
	if !bytes.Equal(after, existingConfig) {
		t.Errorf("Expected the failed write to leave the config unchanged, got: %s", after)
	}
}

// blockConfigReplace makes config.WriteFileAtomic fail on configPath, in dir,
// at a point after the write's (and init's) open-for-writing probe, which
// keeps succeeding. On Windows the test holds the file open: Go opens files
// without FILE_SHARE_DELETE, so the final rename over it is refused. Elsewhere
// dir is made read-only, so the temporary file cannot be created beside it.
// It fails the test if the probe's open would be refused, and skips when this
// process can still replace the file (running as root).
func blockConfigReplace(t *testing.T, dir, configPath string) {
	t.Helper()

	if runtime.GOOS == "windows" {
		held, err := os.Open(configPath)
		if err != nil {
			t.Fatalf("Failed to hold the config open: %v", err)
		}
		// Registered after t.TempDir, so it runs first: an open file blocks
		// the temp directory's removal on Windows.
		t.Cleanup(func() { _ = held.Close() })
	} else {
		if err := os.Chmod(dir, 0555); err != nil {
			t.Fatalf("Failed to make %s read-only: %v", dir, err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0755) })
	}

	probe, err := os.OpenFile(configPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("Expected the config to stay open for writing, as init's replaceability probe needs: %v", err)
	}
	_ = probe.Close()

	if replaceableBesideConfig(t, dir, configPath) {
		t.Skip("this process can still replace the config (running as root?); write-config cannot be made to fail")
	}
}

// replaceableBesideConfig reports whether a file created in dir can be
// renamed over configPath, the two steps config.WriteFileAtomic takes after
// its probe. The stand-in carries configPath's own content, so a rename that
// succeeds leaves the config as it was.
func replaceableBesideConfig(t *testing.T, dir, configPath string) bool {
	t.Helper()

	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}
	standIn, err := os.CreateTemp(dir, ".gh-pmu.json.tmp-*")
	if err != nil {
		return false
	}
	standInPath := standIn.Name()
	_, writeErr := standIn.Write(content)
	closeErr := standIn.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(standInPath)
		t.Fatalf("Failed to write the stand-in config: %v %v", writeErr, closeErr)
	}
	if err := os.Rename(standInPath, configPath); err != nil {
		_ = os.Remove(standInPath)
		return false
	}
	return true
}

// TestInitNonInteractiveConnectExisting checks against real GitHub that
// `init --project <N>` connects a repository to an existing project (#1008,
// retiring manual QA #829). N is a throwaway project this test creates from the
// template and deletes; the template itself is never connected.
func TestInitNonInteractiveConnectExisting(t *testing.T) {
	f := requireFixture(t, userFixture)

	// Setup: a throwaway project to connect to.
	setupDir := t.TempDir()
	initGitRepo(t, setupDir)
	created := runPMU(t, setupDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", f.Repo,
	)
	assertExitCode(t, created, 0)
	projNum := extractProjectNumber(t, created.Stdout)
	if projNum <= 0 || projNum == f.TemplateProject {
		t.Fatalf("Expected a new throwaway project number, got %d\n%s", projNum, describeResult(created))
	}
	t.Cleanup(func() { deleteTestProject(t, projNum) })

	// The setup init linked f.Repo to the new project. Unlink it so the link
	// assertion below can only pass if `init --project` itself links it.
	_, repoName, _ := strings.Cut(f.Repo, "/")
	if stdout, stderr, err := runGH("project", "unlink", strconv.Itoa(projNum),
		"--owner", f.Owner, "--repo", repoName); err != nil {
		t.Fatalf("Failed to unlink %s from project #%d: %v\n%s%s", f.Repo, projNum, err, stdout, stderr)
	}
	if linked, err := repoLinkedProjects(f.Repo); err != nil {
		t.Fatalf("Could not read the projects linked to %s: %v", f.Repo, err)
	} else if containsInt(linked, projNum) {
		t.Fatalf("Expected %s to be unlinked from project #%d before the connect run, linked projects: %v", f.Repo, projNum, linked)
	}

	tmpDir := t.TempDir()
	initGitRepo(t, tmpDir)
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	connectArgs := []string{"init",
		"--non-interactive",
		"--project", strconv.Itoa(projNum),
		"--repo", f.Repo,
	}

	t.Run("connects_and_writes_config", func(t *testing.T) {
		result := runPMU(t, tmpDir, connectArgs...)
		assertExitCode(t, result, 0)
		if strings.Contains(result.Stderr, "could not link repository") {
			t.Errorf("Expected no link warning on stderr\n%s", describeResult(result))
		}

		project, repos, metadata := readInitConfig(t, configPath)
		if num, _ := project["number"].(float64); int(num) != projNum {
			t.Errorf("Expected project.number %d, got %v", projNum, project["number"])
		}
		if project["owner"] != f.Owner {
			t.Errorf("Expected project.owner %q, got %v", f.Owner, project["owner"])
		}
		if len(repos) == 0 || repos[0] != f.Repo {
			t.Errorf("Expected repositories[0] %q, got %v", f.Repo, repos)
		}
		if fields, _ := metadata["fields"].([]interface{}); len(fields) == 0 {
			t.Errorf("Expected a metadata section with fields, got %v", metadata)
		}

		linked, err := repoLinkedProjects(f.Repo)
		if err != nil {
			t.Fatalf("Could not read the projects linked to %s: %v", f.Repo, err)
		}
		if !containsInt(linked, projNum) {
			t.Errorf("Expected %s to be linked to project #%d, linked projects: %v", f.Repo, projNum, linked)
		}
	})

	t.Run("rerun_without_yes_refuses", func(t *testing.T) {
		before, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("Failed to read config: %v", err)
		}
		result := runPMU(t, tmpDir, connectArgs...)
		assertExitCode(t, result, 1)
		assertResultStderrContains(t, result, "already exists")
		assertResultStderrContains(t, result, "--yes")
		after, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatalf("Failed to read config: %v", err)
		}
		if !bytes.Equal(before, after) {
			t.Error("Expected the refused re-run to leave the config unchanged")
		}
	})

	t.Run("rerun_with_yes_rewrites_config", func(t *testing.T) {
		// Replace the config with a stale marker so a rewrite is observable.
		stale := []byte(`{"project":{"name":"stale","owner":"stale","number":` + strconv.Itoa(projNum) + `},"repositories":["stale/stale"]}`)
		if err := os.WriteFile(configPath, stale, 0644); err != nil {
			t.Fatalf("Failed to write stale config: %v", err)
		}
		result := runPMU(t, tmpDir, append(connectArgs, "--yes")...)
		assertExitCode(t, result, 0)

		project, repos, _ := readInitConfig(t, configPath)
		if project["owner"] != f.Owner || len(repos) == 0 || repos[0] != f.Repo {
			t.Errorf("Expected --yes to rewrite the config with owner %q and repo %q, got owner %v repos %v",
				f.Owner, f.Repo, project["owner"], repos)
		}
	})
}

// TestInitNonInteractiveMissingFlags tests error handling for missing flags.
func TestInitNonInteractiveMissingFlags(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()

	t.Run("missing_both_flags", func(t *testing.T) {
		result := runPMU(t, tmpDir, "init", "--non-interactive")
		assertExitCode(t, result, 1)
		assertResultStderrContains(t, result, "--source-project")
		assertResultStderrContains(t, result, "--repo")
	})

	t.Run("missing_project", func(t *testing.T) {
		result := runPMU(t, tmpDir, "init",
			"--non-interactive",
			"--repo", "owner/repo",
		)
		assertExitCode(t, result, 1)
		assertResultStderrContains(t, result, "--source-project")
	})

	t.Run("missing_repo", func(t *testing.T) {
		result := runPMU(t, tmpDir, "init",
			"--non-interactive",
			"--source-project", strconv.Itoa(f.TemplateProject),
		)
		assertExitCode(t, result, 1)
		assertResultStderrContains(t, result, "--repo")
	})
}

// TestInitNonInteractiveInvalidRepoFormat tests error handling for invalid repo format.
func TestInitNonInteractiveInvalidRepoFormat(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()

	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", "invalid-repo-format",
	)

	assertExitCode(t, result, 1)
	// Should mention owner/repo format in error
	if !strings.Contains(result.Stderr, "owner/repo") && !strings.Contains(result.Stderr, "invalid") {
		t.Errorf("Expected error about repo format, got: %s", result.Stderr)
	}
}

// TestInitNonInteractiveExistingConfigNoYes tests that init refuses to
// overwrite a readable existing config without --yes. The config parses, so
// the refusal is the --yes one; an unparsable config is refused earlier, as
// "cannot be read or parsed" (#1026), which cmd/init_test.go covers.
func TestInitNonInteractiveExistingConfigNoYes(t *testing.T) {
	f := requireFixture(t, userFixture)
	tmpDir := t.TempDir()

	existingConfig := []byte(`{"project":{"owner":"test"}}`)
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, existingConfig, 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}

	result := runPMU(t, tmpDir, "init",
		"--non-interactive",
		"--source-project", strconv.Itoa(f.TemplateProject),
		"--repo", f.Repo,
	)

	assertExitCode(t, result, 1)
	assertResultStderrContains(t, result, "already exists")
	assertResultStderrContains(t, result, "--yes")
	after, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}
	if !bytes.Equal(after, existingConfig) {
		t.Errorf("Expected the refused init to leave the config unchanged, got: %s", after)
	}
}

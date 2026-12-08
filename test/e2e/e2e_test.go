//go:build e2e

// Package e2e provides end-to-end tests for gh-pmu that run against
// a real GitHub test project. These tests build and execute the local
// binary with coverage instrumentation.
package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/testutil/ratelimit"
)

var (
	// binaryPath holds the path to the built binary
	binaryPath string

	// projectRoot holds the path to the project root directory
	projectRoot string

	// limiter is the single pacing point for every live API call the suite
	// makes: runPMU and runGH both go through it (#920).
	limiter *ratelimit.Limiter
)

// TestMain builds the binary with coverage instrumentation before running tests.
func TestMain(m *testing.M) {
	// Find project root by looking for go.mod
	root, err := findProjectRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to find project root: %v\n", err)
		os.Exit(1)
	}
	projectRoot = root

	// Pace and guard every live API call (#920). An invalid override is an
	// error, not a silent fallback to the defaults.
	rlCfg, err := ratelimit.ConfigFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid rate-limit configuration: %v\n", err)
		os.Exit(1)
	}
	limiter = ratelimit.New(rlCfg, ratelimit.RealClock{})

	// Select fixtures (#940): user by default, so today's runs are unchanged.
	selectedFixtures, err = parseFixtureSelection(os.Getenv(envFixture))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid fixture selection: %v\n", err)
		os.Exit(1)
	}

	// Build binary with coverage instrumentation
	binPath, err := buildBinary(projectRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to build binary: %v\n", err)
		os.Exit(1)
	}
	binaryPath = binPath

	// Run tests, then remove the binary before exiting: os.Exit skips
	// deferred calls, so the cleanup cannot live in a defer (#1077).
	os.Exit(runSuite(m.Run, binaryPath))
}

// runSuite runs the suite, then removes the built binary at binPath, and
// returns the suite's exit code. A removal failure is reported on stderr
// and does not change the exit code.
func runSuite(run func() int, binPath string) int {
	code := run()
	if err := os.Remove(binPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "Failed to remove E2E test binary %s: %v\n", binPath, err)
	}
	return code
}

// TestRunSuite_RemovesBinaryAfterSuiteRuns covers the suite-exit cleanup
// (#1077): the binary is still present while the suite runs, is gone once
// runSuite returns, and the suite's exit code is passed through.
func TestRunSuite_RemovesBinaryAfterSuiteRuns(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "gh-pmu-e2e-test-fixture")
	if err := os.WriteFile(binPath, []byte("binary"), 0o600); err != nil {
		t.Fatalf("writing fixture binary: %v", err)
	}

	presentDuringRun := false
	code := runSuite(func() int {
		_, err := os.Stat(binPath)
		presentDuringRun = err == nil
		return 3
	}, binPath)

	if !presentDuringRun {
		t.Errorf("binary %s was removed before the suite ran", binPath)
	}
	if code != 3 {
		t.Errorf("runSuite returned %d, want the suite's exit code 3", code)
	}
	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Errorf("binary %s still exists after runSuite returned (stat err: %v)", binPath, err)
	}
}

// findProjectRoot walks up from the current directory to find go.mod.
func findProjectRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found in any parent directory")
		}
		dir = parent
	}
}

// buildBinary compiles the gh-pmu binary with coverage instrumentation.
func buildBinary(projectRoot string) (string, error) {
	// Determine binary name based on platform
	binaryName := "gh-pmu-e2e-test"
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}

	// Build in temp directory
	tmpDir := os.TempDir()
	binPath := filepath.Join(tmpDir, binaryName)

	// Build with coverage instrumentation
	// -cover enables coverage collection
	// -o specifies output path
	cmd := exec.Command("go", "build", "-cover", "-o", binPath, ".")
	cmd.Dir = projectRoot
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go build failed: %w", err)
	}

	// Verify binary was created
	if _, err := os.Stat(binPath); err != nil {
		return "", fmt.Errorf("binary not found after build: %w", err)
	}

	fmt.Printf("Built E2E test binary: %s\n", binPath)
	return binPath, nil
}

// getBinaryPath returns the path to the built binary.
// This is used by test helper functions.
func getBinaryPath() string {
	return binaryPath
}

// getProjectRoot returns the path to the project root.
func getProjectRoot() string {
	return projectRoot
}

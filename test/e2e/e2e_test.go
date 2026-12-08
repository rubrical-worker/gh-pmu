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
	buildDir, binPath, err := buildBinary(projectRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to build binary: %v\n", err)
		os.Exit(1)
	}
	binaryPath = binPath

	// Run tests, then remove this run's build directory before exiting:
	// os.Exit skips deferred calls, so the cleanup cannot live in a defer
	// (#1077).
	os.Exit(runSuite(m.Run, buildDir))
}

// runSuite runs the suite, then removes this run's build directory buildDir
// (the binary with it), and returns the suite's exit code. A removal
// failure is reported on stderr and does not change the exit code.
func runSuite(run func() int, buildDir string) int {
	code := run()
	if err := os.RemoveAll(buildDir); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to remove E2E test build directory %s: %v\n", buildDir, err)
	}
	return code
}

// newFixtureBinary creates a per-run build directory the way buildBinary
// does and writes a stand-in binary at its output path, so tests exercise
// the cleanup without a real go build. The directory is removed when the
// test ends, if the test has not removed it already.
func newFixtureBinary(t *testing.T) (dir, binPath string) {
	t.Helper()
	dir, binPath, err := newBinaryPath()
	if err != nil {
		t.Fatalf("newBinaryPath: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(binPath, []byte("binary"), 0o600); err != nil {
		t.Fatalf("writing fixture binary: %v", err)
	}
	return dir, binPath
}

// TestRunSuite_RemovesBinaryAfterSuiteRuns covers the suite-exit cleanup
// (#1077, #1079): the binary is still present while the suite runs, its
// per-run directory is gone once runSuite returns, and the suite's exit
// code is passed through.
func TestRunSuite_RemovesBinaryAfterSuiteRuns(t *testing.T) {
	dir, binPath := newFixtureBinary(t)

	presentDuringRun := false
	code := runSuite(func() int {
		_, err := os.Stat(binPath)
		presentDuringRun = err == nil
		return 3
	}, dir)

	if !presentDuringRun {
		t.Errorf("binary %s was removed before the suite ran", binPath)
	}
	if code != 3 {
		t.Errorf("runSuite returned %d, want the suite's exit code 3", code)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("build directory %s still exists after runSuite returned (stat err: %v)", dir, err)
	}
}

// TestNewBinaryPath_ConcurrentRunsDoNotShareBinary is the regression test
// for #1079: two builds get distinct paths, each in its own directory under
// the temp directory, and removing one run's directory leaves the other
// run's binary in place.
func TestNewBinaryPath_ConcurrentRunsDoNotShareBinary(t *testing.T) {
	dirA, binA := newFixtureBinary(t)
	dirB, binB := newFixtureBinary(t)

	if binA == binB {
		t.Fatalf("two builds share one binary path %s", binA)
	}
	if dirA == dirB {
		t.Fatalf("two builds share one build directory %s", dirA)
	}
	for _, d := range []string{dirA, dirB} {
		if filepath.Dir(d) != filepath.Clean(os.TempDir()) {
			t.Errorf("build directory %s is not directly under the temp directory %s", d, os.TempDir())
		}
	}

	runSuite(func() int { return 0 }, dirA)

	if _, err := os.Stat(binA); !os.IsNotExist(err) {
		t.Errorf("run A's binary %s still exists after its cleanup (stat err: %v)", binA, err)
	}
	if _, err := os.Stat(binB); err != nil {
		t.Errorf("run B's binary %s was affected by run A's cleanup: %v", binB, err)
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

// newBinaryPath creates a build directory for this run with os.MkdirTemp
// and returns it with the binary's output path inside it. Each run gets its
// own directory, so concurrent runs never share, or delete, one binary
// (#1079).
func newBinaryPath() (dir, binPath string, err error) {
	binaryName := "gh-pmu-e2e-test"
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}

	dir, err = os.MkdirTemp("", "gh-pmu-e2e-*")
	if err != nil {
		return "", "", fmt.Errorf("creating build directory: %w", err)
	}
	return dir, filepath.Join(dir, binaryName), nil
}

// buildBinary compiles the gh-pmu binary with coverage instrumentation into
// a per-run directory, and returns that directory and the binary's path.
// On failure the directory is removed and dir is empty.
func buildBinary(projectRoot string) (dir, binPath string, err error) {
	dir, binPath, err = newBinaryPath()
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
			dir, binPath = "", ""
		}
	}()

	// Build with coverage instrumentation
	// -cover enables coverage collection
	// -o specifies output path
	cmd := exec.Command("go", "build", "-cover", "-o", binPath, ".")
	cmd.Dir = projectRoot
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if runErr := cmd.Run(); runErr != nil {
		return "", "", fmt.Errorf("go build failed: %w", runErr)
	}

	// Verify binary was created
	if _, statErr := os.Stat(binPath); statErr != nil {
		return "", "", fmt.Errorf("binary not found after build: %w", statErr)
	}

	fmt.Printf("Built E2E test binary: %s\n", binPath)
	return dir, binPath, nil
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

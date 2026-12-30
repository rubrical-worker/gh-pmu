package cmd

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
)

// integrityReadHEAD reads the committed config for runIntegrityCheck. It is a
// variable so tests can observe whether a run spawns git at all.
var integrityReadHEAD = gitShowFile

// readFailureReason renders a failed read of the committed config for the
// user. A git that ran and failed reports why on stderr, which exec's Output
// keeps in ExitError.Stderr; the error text alone is only "exit status 128".
// When that stderr is present it is appended, otherwise the error stands alone.
func readFailureReason(err error) string {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
			return fmt.Sprintf("%v: %s", err, stderr)
		}
	}
	return err.Error()
}

// runIntegrityCheck performs the daily config integrity check.
// It compares the local config against the committed version in git HEAD.
// Returns nil on success (even if drift is detected in non-strict mode).
// Returns an error only in strict mode: when drift is detected, or when the
// local config declares strict and the committed config cannot be read (#1036).
// Writes warnings to w when drift is detected or that read fails in strict mode.
// The daily throttle is recorded and honored only in non-strict mode.
func runIntegrityCheck(configPath string, w io.Writer) error {
	configDir := filepath.Dir(configPath)
	configName := filepath.Base(configPath)

	// Read local config
	localContent, err := config.ReadFile(configPath)
	if err != nil {
		return nil // Can't read config — skip silently
	}

	// The commit HEAD names, read from the git directory without spawning git.
	// It is read before HEAD's content so a HEAD move between the two can only
	// leave a recorded id that no longer matches, never one that hides a move.
	headCommit := integrity.HeadCommit(configDir)

	// Check throttle — already checked today against this exact local content
	// and this HEAD commit
	throttled, err := integrity.IsThrottled(configDir, localContent, headCommit)
	if err != nil {
		// Non-fatal: if we can't read throttle state, continue with check
		throttled = false
	}

	// The throttle only quiets warn mode (#965), and it is decided before git is
	// spawned. The throttle file is per directory, so on its own it says nothing
	// about HEAD's mode now: HEAD can turn strict later the same day. The
	// invariant is that the throttle holds only while the local file is
	// byte-identical to what a warn-mode run (neither HEAD nor local strict)
	// checked and HEAD still names the commit that run read (#1005). A local
	// edit or a HEAD move since — a pull, branch switch or reset bringing a
	// strict key — misses the throttle, so HEAD is read and isStrictModeEither
	// decides; when HEAD's commit cannot be read without git, nothing is
	// throttled. A strict local config is always checked, so drift after a
	// clean run earlier today still blocks.
	if throttled && !isStrictMode(localContent) {
		return nil
	}

	// Read committed config via git show (cwd-relative pathspec — correct in a
	// monorepo subdirectory, not just at the repo root)
	committedContent, err := integrityReadHEAD(configDir, configPathspec("HEAD", configName))
	if err != nil {
		// Strict mode must not fail open (#1036): with no committed baseline to
		// compare against, drift cannot be ruled out, so the command is blocked.
		// Only the local config can declare strict here — HEAD's is unreadable.
		if isStrictMode(localContent) {
			_, _ = fmt.Fprintf(w, "Warning: .gh-pmu config integrity could not be checked: the committed config (HEAD) could not be read:\n")
			_, _ = fmt.Fprintf(w, "  %s\n", readFailureReason(err))
			_, _ = fmt.Fprintf(w, "Commit %s, or run 'gh pmu config verify' for full details.\n\n", configName)
			return fmt.Errorf("config integrity check failed (strict mode) — the committed config could not be read from HEAD")
		}
		// Warn mode: no committed version — skip check (might be new repo)
		return nil
	}

	// Compare
	result, err := integrity.CompareContent(localContent, committedContent)
	if err != nil {
		return nil // Comparison failed — skip silently
	}

	strict := isStrictModeEither(localContent, committedContent)

	if !result.Drifted {
		// Record today's check, in warn mode only (see the throttle skip above)
		if !strict {
			_ = integrity.RecordCheck(configDir, localContent, headCommit)
		}
		return nil
	}

	// Drift detected — warn user
	_, _ = fmt.Fprintf(w, "Warning: .gh-pmu config drift detected (local differs from HEAD):\n")
	for _, change := range result.Changes {
		_, _ = fmt.Fprintf(w, "  • %s\n", change)
	}
	_, _ = fmt.Fprintf(w, "Run 'gh pmu config verify' for full details.\n\n")

	// Strict mode: block command execution. Decided from HEAD-or-local so removing
	// the strict key locally cannot disable enforcement while HEAD still declares it.
	// The throttle is not recorded here (#965): a recorded check would let every
	// later command today skip the check while the drift is still present.
	if strict {
		return fmt.Errorf("config integrity check failed (strict mode) — resolve drift before continuing")
	}

	// Warn mode: the warning has been shown once; throttle it for the day.
	_ = integrity.RecordCheck(configDir, localContent, headCommit)
	return nil
}

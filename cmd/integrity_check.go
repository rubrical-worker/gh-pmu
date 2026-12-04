package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/rubrical-works/gh-pmu/internal/integrity"
)

// runIntegrityCheck performs the daily config integrity check.
// It compares the local config against the committed version in git HEAD.
// Returns nil on success (even if drift is detected in non-strict mode).
// Returns an error only in strict mode when drift is detected.
// Writes warnings to w when drift is detected.
// The daily throttle skips the check only in non-strict mode.
func runIntegrityCheck(configPath string, w io.Writer) error {
	configDir := filepath.Dir(configPath)
	configName := filepath.Base(configPath)

	// Check throttle — already checked today
	throttled, err := integrity.IsThrottled(configDir)
	if err != nil {
		// Non-fatal: if we can't read throttle state, continue with check
		throttled = false
	}

	// Read local config
	localContent, err := os.ReadFile(configPath)
	if err != nil {
		return nil // Can't read config — skip silently
	}

	// Read committed config via git show (cwd-relative pathspec — correct in a
	// monorepo subdirectory, not just at the repo root)
	committedContent, err := gitShowFile(configDir, configPathspec("HEAD", configName))
	if err != nil {
		// No committed version — skip check (might be new repo)
		return nil
	}

	// The throttle only quiets warn mode (#965). Strict mode checks on every
	// command, so drift introduced after a clean run earlier today still blocks;
	// it is decided from HEAD-or-local so a locally removed strict key cannot
	// turn the throttle back on.
	if throttled && !isStrictModeEither(localContent, committedContent) {
		return nil
	}

	// Compare
	result, err := integrity.CompareContent(localContent, committedContent)
	if err != nil {
		return nil // Comparison failed — skip silently
	}

	if !result.Drifted {
		// Record that we performed the check today
		_ = integrity.RecordCheck(configDir)
		return nil
	}

	// Drift detected — warn user
	fmt.Fprintf(w, "Warning: .gh-pmu config drift detected (local differs from HEAD):\n")
	for _, change := range result.Changes {
		fmt.Fprintf(w, "  • %s\n", change)
	}
	fmt.Fprintf(w, "Run 'gh pmu config verify' for full details.\n\n")

	// Strict mode: block command execution. Decided from HEAD-or-local so removing
	// the strict key locally cannot disable enforcement while HEAD still declares it.
	// The throttle is not recorded here (#965): a recorded check would let every
	// later command today skip the check while the drift is still present.
	if isStrictModeEither(localContent, committedContent) {
		return fmt.Errorf("config integrity check failed (strict mode) — resolve drift before continuing")
	}

	// Warn mode: the warning has been shown once; throttle it for the day.
	_ = integrity.RecordCheck(configDir)
	return nil
}

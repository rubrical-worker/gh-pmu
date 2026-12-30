package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	pkgversion "github.com/rubrical-works/gh-pmu/internal/version"
	"github.com/spf13/cobra"
)

// version is set by ldflags during goreleaser builds.
// When empty (default), falls back to the source constant in internal/version.
var version = ""

func getVersion() string {
	if version != "" {
		return version
	}
	return pkgversion.Version
}

// exemptCommands are commands that do not require terms acceptance.
var exemptCommands = map[string]bool{
	"init":   true,
	"accept": true,
	"help":   true,
}

func NewRootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "pmu",
		Annotations: map[string]string{
			cobra.CommandDisplayNameAnnotation: "gh pmu",
		},
		Short: "GitHub Praxis Management Utility",
		Long: `gh pmu — GitHub Praxis Management Utility.

A GitHub CLI extension for project workflows, sub-issue hierarchies,
and batch operations. Designed for Kanban-style GitHub Projects with
status-based columns (Backlog, In Progress, In Review, Done).

Works seamlessly with the IDPF-Praxis framework for structured
development workflows, or standalone without any framework.

This extension combines and replaces:
  - gh-pm (https://github.com/yahsan2/gh-pm) - Project management
  - gh-sub-issue (https://github.com/yahsan2/gh-sub-issue) - Sub-issue hierarchy

Use 'gh pmu <command> --help' for more information about a command.`,
		Version: getVersion(),
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// Cobra parses flags and validates args before this hook, so usage
			// errors still print the usage block; from here on, an error is a
			// runtime failure and prints alone (#927).
			cmd.Root().SilenceUsage = true
			applyFallbackFlags(cmd)
			refreshConfigVersion(cmd)
			if err := checkAcceptance(cmd); err != nil {
				return err
			}
			return runDailyIntegrityCheck(cmd)
		},
	}

	// Cobra's Print/Println/Printf write to OutOrStderr, which falls back to
	// stderr when no writer is set; route normal output to stdout (#963).
	cmd.SetOut(os.Stdout)
	cmd.SetErr(os.Stderr)

	cmd.SetVersionTemplate("{{.CommandPath}} version {{.Version}}\nRubrical Works (c) 2026\n")

	// Persistent flags wired from #853 — resilience controls for the
	// ProjectV2 fields resolver. Available on every subcommand; consumed
	// by api.GetProjectFields via the package-level FallbackOptions.
	cmd.PersistentFlags().Bool("no-cache-fallback", false,
		"Disable cached-metadata fallback; propagate ProjectV2 fields resolver errors unchanged (fail-loud).")
	cmd.PersistentFlags().Bool("refresh-cached-fields", false,
		"When fallback engages, refresh cached field metadata via per-name ProjectV2.field(name:) queries.")

	cmd.AddCommand(newInitCommand())
	cmd.AddCommand(newListCommand())
	cmd.AddCommand(newViewCommand())
	cmd.AddCommand(newCreateCommand())
	cmd.AddCommand(newEditCommand())
	cmd.AddCommand(newCommentCommand())
	cmd.AddCommand(newMoveCommand())
	cmd.AddCommand(newCloseCommand())
	cmd.AddCommand(newBoardCommand())
	cmd.AddCommand(newSubCommand())
	cmd.AddCommand(newFieldCommand())
	cmd.AddCommand(newIntakeCommand())
	cmd.AddCommand(newTriageCommand())
	cmd.AddCommand(newSplitCommand())
	cmd.AddCommand(newHistoryCommand())
	cmd.AddCommand(newFilterCommand())
	cmd.AddCommand(newBranchCommand())
	cmd.AddCommand(newAcceptCommand())
	cmd.AddCommand(newLabelCommand())
	cmd.AddCommand(newConfigCommand())
	cmd.AddCommand(newStatusCommand())

	stripErrorText(cmd)

	return cmd
}

// strippedError prints as its cause does, without the control characters, and
// still unwraps to it, so errors.Is, errors.As and the exit code read it as
// before.
type strippedError struct{ err error }

func (e strippedError) Error() string { return stripControlChars(e.err.Error()) }

func (e strippedError) Unwrap() error { return e.err }

// stripError returns err as it is when its text holds no control characters.
func stripError(err error) error {
	if err == nil || stripControlChars(err.Error()) == err.Error() {
		return err
	}
	return strippedError{err}
}

// stripErrorText strips the control characters from every error that cobra
// prints for root or a command beneath it. Cobra prints an error after the
// command's function has returned, so no print site of the command can strip
// it, and it may quote text from an API, git or .gh-pmu.json (#1118).
func stripErrorText(root *cobra.Command) {
	// Inherited by the subcommands: a flag error is raised before any of a
	// command's functions run.
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return stripError(err)
	})
	var wrap func(c *cobra.Command)
	wrap = func(c *cobra.Command) {
		for _, run := range []*func(*cobra.Command, []string) error{&c.PersistentPreRunE, &c.PreRunE, &c.RunE} {
			if fn := *run; fn != nil {
				*run = func(c *cobra.Command, args []string) error {
					return stripError(fn(c, args))
				}
			}
		}
		for _, sub := range c.Commands() {
			wrap(sub)
		}
	}
	wrap(root)
}

func Execute() error {
	return NewRootCommand().Execute()
}

// applyFallbackFlags propagates the resilience flags from cobra into the
// api package so api.GetProjectFields can honour them. Both flags are
// silent no-ops when unset. Errors from flag lookup are ignored — these are
// optional controls and missing values default to the safe production path.
func applyFallbackFlags(cmd *cobra.Command) {
	noFallback, _ := cmd.Flags().GetBool("no-cache-fallback")
	refresh, _ := cmd.Flags().GetBool("refresh-cached-fields")
	api.SetFallbackOptions(api.FallbackOptions{
		NoCacheFallback:     noFallback,
		RefreshCachedFields: refresh,
	})
}

// preRunExemptCommands are the commands, with every subcommand beneath them,
// that skip the version refresh and the daily integrity check. The config
// subtree is read-only and is what the integrity warning tells the user to run,
// so it must neither be blocked by strict mode nor rewrite the config (#964).
var preRunExemptCommands = map[string]bool{
	"config": true,
}

// isPreRunExempt reports whether cmd or any of its ancestors is an exempt
// command. Cobra passes PersistentPreRunE the leaf command ('verify' for
// 'gh pmu config verify'), so the leaf name alone cannot decide the exemption.
func isPreRunExempt(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		name := c.Name()
		if exemptCommands[name] || preRunExemptCommands[name] {
			return true
		}
	}
	return false
}

// shouldRefreshVersion reports whether the version refresh runs for a command.
//
// It mirrors the guard runDailyIntegrityCheck applies: the commands a user
// reaches for before a repo is configured, and the read-only config subtree,
// must not write to the config as a side effect of being run.
func shouldRefreshVersion(cmd *cobra.Command) bool {
	return !isPreRunExempt(cmd)
}

// shouldRunIntegrityCheck reports whether the daily integrity check runs for a
// command.
func shouldRunIntegrityCheck(cmd *cobra.Command) bool {
	return !isPreRunExempt(cmd)
}

// refreshConfigVersion stamps the running version into .gh-pmu.json so the file
// records which gh pmu version last wrote it.
//
// The check runs on every non-exempt command; the write happens only when the
// stored version is stale (see config.RefreshVersion). Failures warn and never
// abort the command — a version stamp is bookkeeping, not a precondition.
func refreshConfigVersion(cmd *cobra.Command) {
	if !shouldRefreshVersion(cmd) {
		return
	}

	cwd, err := os.Getwd()
	if err != nil {
		if os.Getenv("GH_PMU_DEBUG") != "" {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Debug: version refresh skipped (getwd failed): %v\n", err)
		}
		return
	}

	jsonPath, err := config.FindConfigFile(cwd)
	if err != nil {
		// No config file — expected for uninitialized repos
		return
	}

	// Only refresh a JSON config (not a YAML fallback)
	if filepath.Ext(jsonPath) != ".json" {
		return
	}

	// The hint and the warnings quote field names from .gh-pmu.json.
	refreshConfigVersionInDir(filepath.Dir(jsonPath), getVersion(), controlStripper{cmd.ErrOrStderr()})
}

// readConfigForHint reads the just-stamped config for the missing default
// options hint. A test seam: the file was written a moment earlier, so a read
// failure cannot be provoked portably through the file system.
var readConfigForHint = config.ReadFile

// refreshConfigVersionInDir is the testable half of refreshConfigVersion: it
// takes the config directory outright rather than resolving it from the process
// working directory.
func refreshConfigVersionInDir(dir string, currentVersion string, w io.Writer) {
	// Same safety check writeConfig carries. go test ./cmd/ runs with the package
	// directory as cwd and FindConfigFile walks up to the repository's own
	// .gh-pmu.json, so without this every command test that reaches
	// PersistentPreRunE would rewrite the real config (#436).
	if protectRepoRoot.Load() && isRepoRoot(dir) {
		return
	}

	// A link is stated by the path that was checked, and one that is not followed
	// is left to the command's own load to report.
	target, err := config.ResolveLink(filepath.Join(dir, config.ConfigFileName))
	if err != nil {
		return
	}
	if _, err := os.Stat(target); err != nil {
		// No config file — expected for uninitialized repos
		return
	}

	// Read before the stamp rewrites the file: afterwards the pre-stamp content
	// is gone and a mismatch that was already there cannot be told from the one
	// the stamp causes (#1037).
	checksumState := preStampChecksumState(dir)

	wrote, err := config.RefreshVersion(dir, currentVersion)
	if err != nil {
		_, _ = fmt.Fprintf(w, "Warning: config version refresh failed: %v\n", err)
		return
	}
	if !wrote {
		return
	}

	// A new version was just stamped. The upgrade may have added default field
	// options (P3, #955) this config lacks; say how to add them, once. The check
	// reads the file's contents, so `config verify` keeps reporting the gap
	// after this one-time stamp is gone (#958). An unrepairable gap (an org
	// issue field, or an option whose derived alias is already taken) is left
	// to that advisory: --fix cannot help with it.
	if content, err := readConfigForHint(filepath.Join(dir, config.ConfigFileName)); err != nil {
		_, _ = fmt.Fprintf(w, "Warning: could not check the config for missing default field options: %v\n", err)
	} else {
		for _, a := range missingDefaultOptions(content) {
			if a.Repairable {
				_, _ = fmt.Fprintf(w, "Note: %s lacks default option(s) %s; run '%s' to add them.\n",
					a.Field, strings.Join(a.Missing, ", "), remedyConfigVerifyFix)
			}
		}
	}

	// Keep an existing stored checksum in step with the rewritten file, or
	// config verify reports a MISMATCH after an upgrade (#972). A project with
	// no checksum file does not gain one from an ordinary command, and a
	// checksum that did not match the config before the stamp is left as it
	// was: recomputing it would vouch for content nobody verified and hide the
	// mismatch from config verify (#1037).
	if err := syncChecksumAfterWrite(dir, checksumState, "the version refresh", w); err != nil {
		_, _ = fmt.Fprintf(w, "Warning: could not update checksum: %v\n", err)
	}
}

// syncChecksumAfterWrite keeps the stored checksum in step with a config the
// tool has just rewritten in dir, given how that checksum stood before the
// write (preStampChecksumState, read before it). Every tool write goes through
// it, so none erases a mismatch another one preserves (#1060):
//
//   - matched: recomputed over the new content;
//   - mismatched or unknown: left as it was, with a warning naming action (the
//     write, e.g. "field create"), because recomputing it would vouch for
//     content nobody verified and hide the mismatch from config verify (#1037);
//   - absent: no checksum file is created. Recording one would vouch for
//     content nobody verified, for the same reason as a mismatch; only
//     gh pmu init records a project's first checksum.
//
// The error is the checksum update failing; the caller reports it.
func syncChecksumAfterWrite(dir string, before preStampChecksum, action string, w io.Writer) error {
	switch before {
	case checksumMatched:
		return integrity.UpdateChecksumForConfig(filepath.Join(dir, config.ConfigFileName))
	case checksumMismatched:
		_, _ = fmt.Fprintf(w, "Warning: stored checksum did not match the config before %s; left unchanged — run 'gh pmu config verify' to review.\n", action)
	case checksumUnknown:
		_, _ = fmt.Fprintf(w, "Warning: could not compare the config with its stored checksum before %s; checksum left unchanged — run 'gh pmu config verify' to review.\n", action)
	}
	return nil
}

// preStampChecksum is how the stored checksum stood against the config before
// a tool write rewrote it: the version stamp, or any write that goes through
// syncChecksumAfterWrite (#1060).
type preStampChecksum int

const (
	// checksumAbsent: no checksum is stored, so there is none to keep in step.
	checksumAbsent preStampChecksum = iota
	// checksumMatched: the stored checksum matched the pre-stamp config.
	checksumMatched
	// checksumMismatched: the stored checksum already differed from the config.
	checksumMismatched
	// checksumUnknown: the comparison could not be made (a read failed).
	checksumUnknown
)

// preStampChecksumState compares the config in dir with its stored checksum.
// An empty checksum file reads as absent, as config verify reads it. The
// presence check does not follow a link (#1177): one reads as unknown, because
// LoadChecksum refuses it.
func preStampChecksumState(dir string) preStampChecksum {
	if _, err := os.Lstat(filepath.Join(dir, integrity.ChecksumFileName)); err != nil {
		return checksumAbsent
	}
	stored, err := integrity.LoadChecksum(dir)
	if err != nil {
		return checksumUnknown
	}
	if stored == "" {
		return checksumAbsent
	}
	current, err := integrity.ComputeChecksum(filepath.Join(dir, config.ConfigFileName))
	if err != nil {
		return checksumUnknown
	}
	if current != stored {
		return checksumMismatched
	}
	return checksumMatched
}

// checkAcceptance verifies terms have been accepted before running commands.
func checkAcceptance(cmd *cobra.Command) error {
	// Dev/source builds skip acceptance gate — only ldflags-injected builds enforce it
	if version == "" {
		return nil
	}

	// Check if this is an exempt command
	name := cmd.Name()
	if exemptCommands[name] {
		return nil
	}

	// --help flag on any command is always allowed
	if help, _ := cmd.Flags().GetBool("help"); help {
		return nil
	}

	// Try to load config — if no config exists, skip gate (init not run yet)
	cwd, err := os.Getwd()
	if err != nil {
		if os.Getenv("GH_PMU_DEBUG") != "" {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Debug: acceptance check skipped (getwd failed): %v\n", err)
		}
		return nil
	}

	cfg, err := config.LoadFromDirectory(cwd)
	// A refused link is a config that is there, so whether the terms were
	// accepted is unknown and the command stops (#1181).
	if errors.Is(err, config.ErrLinkRootRefused) {
		return fmt.Errorf("failed to load configuration: %w", err)
	}
	if err != nil {
		// No config file — not initialized yet, skip acceptance check
		return nil
	}

	// Check acceptance state
	if cfg.Acceptance == nil || !cfg.Acceptance.Accepted {
		printTermsAndHint(cmd)
		return fmt.Errorf("terms not accepted — run 'gh pmu accept' first")
	}

	// Check version — re-acceptance needed on a major version change only (#919)
	if config.RequiresReAcceptance(cfg.Acceptance.Version, getVersion()) {
		printTermsAndHint(cmd)
		return fmt.Errorf("terms acceptance outdated (accepted v%s, current v%s) — run 'gh pmu accept' to re-accept",
			cfg.Acceptance.Version, getVersion())
	}

	return nil
}

// runDailyIntegrityCheck performs the throttled config integrity check.
// Runs silently if no config exists or if already checked today.
func runDailyIntegrityCheck(cmd *cobra.Command) error {
	// Skip for exempt commands
	if !shouldRunIntegrityCheck(cmd) {
		return nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}

	configPath, err := config.FindConfigFile(cwd)
	// A refused link is a config that is there, and one that cannot be compared.
	if errors.Is(err, config.ErrLinkRootRefused) {
		_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Warning: .gh-pmu config integrity could not be checked: %v\n", err)
		return nil
	}
	if err != nil {
		return nil // No config — skip
	}

	// A drift warning names keys from .gh-pmu.json and quotes git.
	return runIntegrityCheck(configPath, controlStripper{cmd.ErrOrStderr()})
}

// printTermsAndHint writes the full terms text and acceptance hints to stderr.
func printTermsAndHint(cmd *cobra.Command) {
	w := cmd.ErrOrStderr()
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, defaults.Terms())
	_, _ = fmt.Fprintln(w, "Run 'gh pmu accept --yes' for non-interactive acceptance.")
	_, _ = fmt.Fprintln(w, "Acceptance persists in .gh-pmu.json (one-time per repo).")
	_, _ = fmt.Fprintln(w)
}

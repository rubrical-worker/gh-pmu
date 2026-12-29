package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/spf13/cobra"
)

type acceptOptions struct {
	yes bool
	dir string
}

func newAcceptCommand() *cobra.Command {
	opts := &acceptOptions{}

	cmd := &cobra.Command{
		Use:   "accept",
		Short: "Accept terms and conditions",
		Long: `Accept the Praxis Management Utility (gh-pmu) terms and conditions for this repository.

Terms must be accepted before using gh-pmu commands. Acceptance is
recorded in .gh-pmu.json and covers all repository collaborators.

The --yes flag is required to confirm acceptance.`,
		Example: `  # Accept the terms for this repository
  gh pmu accept --yes

  # Accept for a config in another directory
  gh pmu accept --yes --dir ../other-repo`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAccept(cmd, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.yes, "yes", false, "Accept terms without interactive prompt")
	cmd.Flags().StringVar(&opts.dir, "dir", "", "Directory to search for config (default: current directory)")

	return cmd
}

func runAccept(cmd *cobra.Command, opts *acceptOptions) error {
	dir := opts.dir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to get working directory: %w", err)
		}
	}

	configPath, err := config.FindConfigFile(dir)
	if err != nil {
		return fmt.Errorf("no .gh-pmu.json found: %w", err)
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	out := cmd.OutOrStdout()

	// Display terms
	_, _ = fmt.Fprintln(out)
	_, _ = fmt.Fprintln(out, defaults.Terms())

	// Shared acceptance notice
	_, _ = fmt.Fprintln(out, "NOTE: By accepting, you accept on behalf of all users and")
	_, _ = fmt.Fprintln(out, "collaborators of this repository's gh-pmu configuration.")
	_, _ = fmt.Fprintln(out)

	if !opts.yes {
		return fmt.Errorf("--yes flag is required to accept terms")
	}

	// Record acceptance
	user := detectGitUser(dir)
	cfg.Acceptance = &config.Acceptance{
		Accepted: true,
		User:     user,
		Date:     time.Now().Format("2006-01-02"),
		Version:  getVersion(),
	}

	// Read before the save, so a checksum that already mismatched is kept (#1060).
	configDir := filepath.Dir(configPath)
	checksumState := preStampChecksumState(configDir)
	if err := cfg.Save(configDir); err != nil {
		return fmt.Errorf("failed to save acceptance: %w", err)
	}

	// Keep the stored checksum in step with the save, unless it already mismatched.
	if err := syncChecksumAfterWrite(configDir, checksumState, "accept", cmd.ErrOrStderr()); err != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not update checksum: %v\n", err)
	}

	// The name comes from git config, which a repository can set.
	_, _ = fmt.Fprintf(out, "Terms accepted by %s (v%s).\n", stripControlChars(user), getVersion())
	return nil
}

// detectGitUser returns the git user name configured for dir, or "unknown"
// if not configured.
func detectGitUser(dir string) string {
	gitCmd := exec.Command("git", "config", "user.name")
	gitCmd.Dir = dir
	out, err := gitCmd.Output()
	if err != nil {
		return "unknown"
	}
	name := strings.TrimSpace(string(out))
	if name == "" {
		return "unknown"
	}
	return name
}

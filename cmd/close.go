package cmd

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// closeClient defines the interface for API methods used by close functions.
// This allows for easier testing with mock implementations.
type closeClient interface {
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectItemIDForIssue(projectID, owner, repo string, number int) (string, error)
	SetProjectItemField(projectID, itemID, fieldName, value string) error
	GetIssue(owner, repo string, number int) (*api.Issue, error)
	CloseIssue(issueID string, stateReason string) error
	AddIssueComment(issueID, body string) (*api.Comment, error)
}

type closeOptions struct {
	reason       string
	comment      string
	updateStatus bool
	repo         string
}

func newCloseCommand() *cobra.Command {
	opts := &closeOptions{}

	cmd := &cobra.Command{
		Use:   "close <issue-number>",
		Short: "Close an issue with reason alias support",
		Long: `Close an issue with support for underscore-style reason aliases.

This command wraps 'gh issue close' and normalizes close reasons to
be consistent with gh-pmu's underscore-based conventions.

Reason aliases:
  not_planned  →  "not planned"
  completed    →  "completed"

Both underscore and space versions are accepted and normalized.

In an IDPF project, --update-status applies the same checks as moving to
done with 'gh pmu move': the body must not be empty and every checkbox must
be checked. When a check fails, or cannot be run, the status is unchanged and
the issue stays open.

Examples:
  # Close as not planned (using underscore alias)
  gh pmu close 123 --reason not_planned

  # Close as completed with a comment
  gh pmu close 123 --reason completed --comment "Fixed in v1.0"

  # Close and update project status to "done"
  gh pmu close 123 --reason completed --update-status

  # Short flags
  gh pmu close 123 -r not_planned -c "Duplicate of #100"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runClose(cmd, args, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.reason, "reason", "r", "", "Reason for closing: not_planned, completed")
	cmd.Flags().StringVarP(&opts.comment, "comment", "c", "", "Leave a closing comment")
	cmd.Flags().BoolVar(&opts.updateStatus, "update-status", false, "Move issue to 'done' status before closing")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Repository for the issue (owner/repo format)")

	return cmd
}

// normalizeCloseReason converts underscore aliases to the format expected by gh CLI
func normalizeCloseReason(reason string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(reason))

	switch normalized {
	case "not_planned", "not planned", "notplanned":
		return "not planned", nil
	case "completed", "complete", "done":
		return "completed", nil
	case "":
		return "", nil
	default:
		return "", fmt.Errorf("invalid close reason %q: valid values are not_planned, completed", reason)
	}
}

func runClose(cmd *cobra.Command, args []string, opts *closeOptions) error {
	// Parse issue number
	issueNum, err := strconv.Atoi(args[0])
	if err != nil || issueNum < 1 {
		return fmt.Errorf("invalid issue number: %s", args[0])
	}

	// Normalize reason if provided
	normalizedReason, err := normalizeCloseReason(opts.reason)
	if err != nil {
		return err
	}

	// Resolve repository
	owner, repo, err := resolveCloseRepo(opts.repo)
	if err != nil {
		return err
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return fmt.Errorf("failed to create API client: %w", err)
	}

	// If --update-status, update project status to "done" first
	var updateStatus func() error
	if opts.updateStatus {
		updateStatus = func() error { return updateStatusToDone(issueNum, opts.repo) }
	}

	return runCloseWithDeps(cmd, client, owner, repo, issueNum, normalizedReason, opts.comment, updateStatus)
}

// errDoneUnverified marks a status move that failed before the done transition
// rules could be checked. Like a refusal, it stops the close: going ahead would
// close an issue nothing had validated (#1093).
var errDoneUnverified = errors.New("could not verify the done transition rules")

// runCloseWithDeps moves the issue to done when updateStatus is non-nil, then
// closes it. A move the transition rules refuse, or one that fails before they
// are checked (#1093), stops the command: the issue stays open and nothing is
// written. Any other failed status move warns and the close goes ahead, but the
// command returns a partial-success error so the exit code shows the issue was
// closed without reaching done (#980). A failed close is a plain failure, and
// says so when the move had already succeeded, leaving the issue done but open.
func runCloseWithDeps(cmd *cobra.Command, client closeClient, owner, repo string, issueNum int, normalizedReason, comment string, updateStatus func() error) error {
	var failures partialFailures
	moved := false
	if updateStatus != nil {
		if err := updateStatus(); err != nil {
			var refusal *ValidationError
			if errors.As(err, &refusal) || errors.Is(err, errDoneUnverified) {
				return fmt.Errorf("issue #%d not closed and its status not changed: %w", issueNum, err)
			}
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to update status: %v\n", err)
			failures.add(fmt.Sprintf("move #%d to done", issueNum), err)
		} else {
			moved = true
		}
	}

	if err := runCloseWithClient(cmd, client, owner, repo, issueNum, normalizedReason, comment); err != nil {
		if moved {
			return fmt.Errorf("issue #%d was moved to done but not closed: %w", issueNum, err)
		}
		return err
	}
	return failures.err(fmt.Sprintf("closed issue #%d", issueNum))
}

// resolveCloseRepo determines the owner/repo from the --repo flag or config.
func resolveCloseRepo(repoOverride string) (string, string, error) {
	if repoOverride != "" {
		parts := strings.Split(repoOverride, "/")
		if len(parts) != 2 {
			return "", "", fmt.Errorf("invalid --repo format: expected owner/repo, got %s", repoOverride)
		}
		return parts[0], parts[1], nil
	}

	// Fall back to config
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("failed to get current directory: %w", err)
	}
	cfg, err := config.LoadFromDirectory(cwd)
	if err != nil {
		return "", "", fmt.Errorf("failed to load configuration: %w", err)
	}
	if len(cfg.Repositories) == 0 {
		return "", "", fmt.Errorf("no repository specified and none configured (use --repo or configure in .gh-pmu.json)")
	}
	parts := strings.Split(cfg.Repositories[0], "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid repository format in config: %s", cfg.Repositories[0])
	}
	return parts[0], parts[1], nil
}

// reasonToGraphQL maps normalized close reasons to GitHub GraphQL enum values.
func reasonToGraphQL(normalizedReason string) string {
	switch normalizedReason {
	case "not planned":
		return "NOT_PLANNED"
	case "completed":
		return "COMPLETED"
	default:
		return ""
	}
}

// runCloseWithClient is the testable implementation that uses the API client.
func runCloseWithClient(cmd *cobra.Command, client closeClient, owner, repo string, issueNum int, normalizedReason, comment string) error {
	// Look up issue to get its node ID
	issue, err := client.GetIssue(owner, repo, issueNum)
	if err != nil {
		return fmt.Errorf("failed to get issue #%d: %w", issueNum, err)
	}

	// Add comment first if provided (CloseIssue mutation doesn't support inline comments)
	if comment != "" {
		if _, err := client.AddIssueComment(issue.ID, comment); err != nil {
			return fmt.Errorf("failed to add closing comment: %w", err)
		}
	}

	// Close the issue
	graphqlReason := reasonToGraphQL(normalizedReason)
	if err := client.CloseIssue(issue.ID, graphqlReason); err != nil {
		return fmt.Errorf("failed to close issue #%d: %w", issueNum, err)
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Closed issue #%d\n", issueNum)
	return nil
}

// updateStatusToDone moves the issue to "done" status in the project
func updateStatusToDone(issueNum int, repoOverride string) error {
	// Load configuration
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get current directory: %w", err)
	}

	cfg, err := config.LoadFromDirectory(cwd)
	if err != nil {
		// A config that is there but unreadable may be an IDPF one.
		if _, findErr := config.FindConfigFile(cwd); findErr == nil {
			return fmt.Errorf("%w: failed to load configuration: %w", errDoneUnverified, err)
		}
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		if cfg.IsIDPF() {
			return fmt.Errorf("%w: invalid configuration: %w", errDoneUnverified, err)
		}
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return updateStatusToDoneWithDeps(issueNum, repoOverride, cfg, client, os.Stdout)
}

// updateStatusToDoneWithDeps is the testable implementation of updateStatusToDone
func updateStatusToDoneWithDeps(issueNum int, repoOverride string, cfg *config.Config, client closeClient, stdout *os.File) error {
	// Determine repository (--repo flag takes precedence over config)
	var owner, repo string
	if repoOverride != "" {
		parts := strings.Split(repoOverride, "/")
		if len(parts) != 2 {
			return fmt.Errorf("invalid --repo format: expected owner/repo, got %s", repoOverride)
		}
		owner, repo = parts[0], parts[1]
	} else if len(cfg.Repositories) > 0 {
		parts := strings.Split(cfg.Repositories[0], "/")
		if len(parts) != 2 {
			return fmt.Errorf("invalid repository format in config: %s", cfg.Repositories[0])
		}
		owner, repo = parts[0], parts[1]
	} else {
		return fmt.Errorf("no repository specified and none configured (use --repo or configure in .gh-pmu.json)")
	}

	// Moving to done is subject to the same IDPF rules as move (#1093). The
	// rules for done read only the body, so no field values or branch trackers
	// are fetched. They are checked before the project lookups, so a lookup that
	// fails, which lets the close go ahead, cannot skip them.
	if cfg.IsIDPF() {
		issue, err := client.GetIssue(owner, repo, issueNum)
		if err != nil {
			return fmt.Errorf("%w: failed to get issue #%d: %w", errDoneUnverified, issueNum, err)
		}
		ctx := &issueValidationContext{Number: issueNum, Body: issue.Body}
		if refusal := validateStatusTransition(cfg, ctx, "done", "", false); refusal != nil {
			// The shared suggestions are written for move, and close has no --force.
			switch {
			case validateStatusTransition(cfg, ctx, "done", "", true) == nil:
				refusal.Suggestion = closeForceSuggestion(issueNum, repoOverride)
			case repoOverride != "":
				// Without it, the suggested gh issue edit targets the current repository.
				refusal.Suggestion += " --repo " + repoOverride
			}
			return refusal
		}
		if _, waived := partitionUncheckedItems(issue.Body, cfg.CheckboxGateMarkers); len(waived) > 0 {
			printGateWaivers(stdout, []string{fmt.Sprintf("#%d: %d unchecked AC line(s) accepted as gates:\n    %s",
				issueNum, len(waived), strings.Join(trimItemPrefixes(waived), "\n    "))})
		}
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Get the project item ID for this issue (efficient single query)
	itemID, err := client.GetProjectItemIDForIssue(project.ID, owner, repo, issueNum)
	if err != nil {
		return fmt.Errorf("failed to find issue in project: %w", err)
	}

	// Resolve "done" status value and the configured status field name (falling
	// back to "Status"), matching branch.go — a project whose status field is
	// renamed must still get the move, not just a warning.
	doneValue := cfg.ResolveFieldValue("status", "done")
	statusFieldName := cfg.GetFieldNameOr("status", "Status")

	// Update the status
	if err := client.SetProjectItemField(project.ID, itemID, statusFieldName, doneValue); err != nil {
		return fmt.Errorf("failed to update status: %w", err)
	}

	_, _ = fmt.Fprintf(stdout, "✓ Updated issue #%d status to %s\n", issueNum, stripControlChars(doneValue))
	return nil
}

// closeForceSuggestion tells how to get past a refusal that --force bypasses,
// naming the move that accepts the flag.
func closeForceSuggestion(issueNum int, repoOverride string) string {
	move := fmt.Sprintf("gh pmu move %d --status done --force", issueNum)
	if repoOverride != "" {
		move += " --repo " + repoOverride
	}
	return fmt.Sprintf("Complete these items before closing. To bypass, run '%s', then close without --update-status.\nClaude: Review GitHub-Workflow rules before using --force.", move)
}

package cmd

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// splitClient defines the interface for API methods used by split functions.
// This allows for easier testing with mock implementations.
type splitClient interface {
	GetIssue(owner, repo string, number int) (*api.Issue, error)
	CreateIssue(owner, repo, title, body string, labels []string) (*api.Issue, error)
	AddSubIssue(parentID, issueID string) error
}

type splitOptions struct {
	from   string
	dryRun bool
	json   bool
	repo   string
}

func newSplitCommand() *cobra.Command {
	opts := &splitOptions{}

	cmd := &cobra.Command{
		Use:   "split <issue> [tasks...]",
		Short: "Split an issue into sub-issues",
		Long: `Split an issue into multiple sub-issues from a checklist or arguments.

The checklist can come from:
- The issue body (--from=body)
- An external file (--from=path/to/file.md)
- Command line arguments (gh pmu split 123 "Task 1" "Task 2")

Only unchecked items (- [ ]) are converted to sub-issues.
Completed items (- [x]) are skipped.`,
		Example: `  # Split from issue body checklist
  gh pmu split 123 --from=body

  # Split from external file
  gh pmu split 123 --from=tasks.md

  # Split from command line arguments
  gh pmu split 123 "Implement feature A" "Implement feature B" "Write tests"

  # Preview without creating
  gh pmu split 123 --from=body --dry-run`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSplit(cmd, args, opts)
		},
	}

	cmd.Flags().StringVar(&opts.from, "from", "", "Source for tasks: 'body' (issue body) or file path")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Show what would be created without making changes")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output in JSON format")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Repository for the issue (owner/repo format)")

	return cmd
}

func runSplit(cmd *cobra.Command, args []string, opts *splitOptions) error {
	// Parse issue number
	issueNum, err := strconv.Atoi(args[0])
	if err != nil || issueNum < 1 {
		return fmt.Errorf("invalid issue number: %s", args[0])
	}

	// Load configuration
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get current directory: %w", err)
	}

	cfg, err := config.LoadFromDirectory(cwd)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w\nRun 'gh pmu init' to create a configuration file", err)
	}

	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// Determine repository (--repo flag takes precedence over config), with
	// uniform empty-component validation via the shared helper.
	owner, repo, err := resolveRepoDefaults(cfg, opts.repo)
	if err != nil {
		return err
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runSplitWithDeps(cmd, args, opts, client, owner, repo, issueNum)
}

// runSplitWithDeps is the testable implementation of runSplit
func runSplitWithDeps(cmd *cobra.Command, args []string, opts *splitOptions, client splitClient, owner, repo string, issueNum int) error {
	// Tasks come from one place: with --from, task arguments would be ignored.
	if opts.from != "" && len(args) > 1 {
		return fmt.Errorf("cannot use task arguments with --from; give one or the other")
	}

	// Get the parent issue
	parentIssue, err := client.GetIssue(owner, repo, issueNum)
	if err != nil {
		return fmt.Errorf("failed to get issue #%d: %w", issueNum, err)
	}
	// Checked before anything is created: an unresolved parent would fail only
	// at the links, leaving every sub-issue orphaned (#1158).
	if err := requireResolvedIssue(parentIssue, issueNum); err != nil {
		return err
	}

	// Determine tasks to create
	var tasks []string

	if opts.from != "" {
		if opts.from == "body" {
			// Parse from issue body
			tasks = parseChecklist(parentIssue.Body)
		} else {
			// Parse from file
			content, err := os.ReadFile(opts.from)
			if err != nil {
				return fmt.Errorf("failed to read file %s: %w", opts.from, err)
			}
			tasks = parseChecklist(string(content))
		}
	} else if len(args) > 1 {
		// Tasks from command line arguments
		tasks = args[1:]
	} else {
		return fmt.Errorf("no tasks specified\nUse --from=body, --from=<file>, or provide tasks as arguments")
	}

	if len(tasks) == 0 {
		if opts.json {
			return outputSplitJSON(cmd, parentIssue, nil, "no-tasks")
		}
		cmd.Println("No tasks found to create as sub-issues")
		return nil
	}

	// Dry run - just show what would be created
	if opts.dryRun {
		if opts.json {
			return outputSplitJSON(cmd, parentIssue, tasks, "dry-run")
		}
		cmd.Printf("Would create %d sub-issue(s) under #%d: %s\n\n", len(tasks), parentIssue.Number, stripControlChars(parentIssue.Title))
		for i, task := range tasks {
			// Each task is a title to be, taken from text such as the parent's body.
			cmd.Printf("  %d. %s\n", i+1, stripControlChars(task))
		}
		return nil
	}

	// Create sub-issues
	var created []api.Issue
	var failed []string
	var linkFailed []int // numbers of issues created but not linked to the parent
	// Failed creates and links are returned at the end so the exit code
	// reflects them (#980).
	var failures partialFailures

	for _, task := range tasks {
		// Create the issue
		newIssue, err := client.CreateIssue(owner, repo, task, "", nil)
		if err != nil {
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Failed to create sub-issue %q: %v\n", task, err)
			failures.add(fmt.Sprintf("create sub-issue %q", task), err)
			failed = append(failed, task)
			continue
		}

		// Link as sub-issue. A failure here leaves an orphaned unlinked issue —
		// record it so --json and the summary surface it (still counted as created
		// since the issue exists).
		if err := client.AddSubIssue(parentIssue.ID, newIssue.ID); err != nil {
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Created #%d but failed to link as sub-issue: %v\n", newIssue.Number, err)
			failures.add(fmt.Sprintf("link #%d to #%d", newIssue.Number, parentIssue.Number), err)
			linkFailed = append(linkFailed, newIssue.Number)
		}

		created = append(created, *newIssue)
		if !opts.json {
			cmd.Printf("Created sub-issue #%d: %s\n", newIssue.Number, stripControlChars(newIssue.Title))
		}
	}

	// A created issue exists whether or not it was linked, so any created issue
	// makes a failure partial: retrying would create it again.
	done := fmt.Sprintf("created %d sub-issue(s) under #%d", len(created), parentIssue.Number)

	// Summary
	if opts.json {
		if err := outputSplitJSONCreated(cmd, parentIssue, created, failed, linkFailed); err != nil {
			return err
		}
		return failures.result(done, len(created))
	}

	cmd.Printf("\nSplit complete: %d sub-issue(s) created under #%d", len(created), parentIssue.Number)
	if len(failed) > 0 {
		cmd.Printf(" (%d failed to create)", len(failed))
	}
	if len(linkFailed) > 0 {
		cmd.Printf(" (%d created but not linked: %v)", len(linkFailed), linkFailed)
	}
	cmd.Println()

	return failures.result(done, len(created))
}

// parseChecklist extracts unchecked checklist items from markdown text
func parseChecklist(text string) []string {
	var tasks []string

	// Match unchecked checklist items: - [ ] Task text
	// Only spaces and tabs may separate the parts: \s also matches newlines,
	// which let an empty checkbox take the next line as its task text.
	re := regexp.MustCompile(`(?m)^[ \t]*-[ \t]*\[[ \t]*\][ \t]*(\S.*)$`)

	matches := re.FindAllStringSubmatch(text, -1)
	for _, match := range matches {
		if len(match) > 1 {
			task := strings.TrimSpace(match[1])
			if task != "" {
				tasks = append(tasks, task)
			}
		}
	}

	return tasks
}

// The lists in either split document are arrays, never null, when they are
// empty (#1149).
func outputSplitJSON(cmd *cobra.Command, parent *api.Issue, tasks []string, status string) error {
	if tasks == nil {
		tasks = []string{}
	}

	output := map[string]interface{}{
		"status": status,
		"parent": map[string]interface{}{
			"number": parent.Number,
			"title":  parent.Title,
			"url":    parent.URL,
		},
		"taskCount": len(tasks),
		"tasks":     tasks,
	}

	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

func outputSplitJSONCreated(cmd *cobra.Command, parent *api.Issue, created []api.Issue, failed []string, linkFailed []int) error {
	linkFailedSet := make(map[int]bool, len(linkFailed))
	for _, n := range linkFailed {
		linkFailedSet[n] = true
	}

	createdJSON := make([]map[string]interface{}, 0, len(created))
	for _, issue := range created {
		createdJSON = append(createdJSON, map[string]interface{}{
			"number": issue.Number,
			"title":  issue.Title,
			"url":    issue.URL,
			"linked": !linkFailedSet[issue.Number],
		})
	}

	// Only a fully-clean run is "completed"; any create or link failure is partial.
	status := "completed"
	if len(failed) > 0 || len(linkFailed) > 0 {
		status = "partial"
	}

	if failed == nil {
		failed = []string{}
	}
	if linkFailed == nil {
		linkFailed = []int{}
	}

	output := map[string]interface{}{
		"status": status,
		"parent": map[string]interface{}{
			"number": parent.Number,
			"title":  parent.Title,
			"url":    parent.URL,
		},
		"createdCount":    len(created),
		"failedCount":     len(failed),
		"linkFailedCount": len(linkFailed),
		"created":         createdJSON,
		"failed":          failed,
		"linkFailed":      linkFailed,
	}

	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

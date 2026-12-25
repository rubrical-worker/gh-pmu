package cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// editClient defines the interface for API methods used by edit functions.
// This allows for easier testing with mock implementations.
type editClient interface {
	GetIssueByNumber(owner, repo string, number int) (*api.Issue, error)
	UpdateIssueBody(issueID, body string) error
	UpdateIssueTitle(issueID, title string) error
	AddLabelToIssue(owner, repo, issueID, labelName string) error
	RemoveLabelFromIssue(owner, repo, issueID, labelName string) error
}

type editOptions struct {
	issueNumber  int
	title        string
	body         string
	bodyFile     string
	bodyStdin    bool
	addLabels    []string
	removeLabels []string
	repo         string
}

// issueLabelsRead is how many of an issue's labels GetIssueByNumber reads.
const issueLabelsRead = 20

// labelTally counts the label writes of one kind that changed the issue, and
// those that may have: adding a label an issue has, and removing one it lacks,
// succeed all the same.
type labelTally struct{ changed, unknown int }

// record notes a write that succeeded and left label on or off the issue. state
// holds what is known of each label, by lower-cased name; complete says that a
// label it does not hold is not on the issue.
func (t *labelTally) record(state map[string]bool, complete bool, label string, on bool) {
	key := strings.ToLower(label)
	was, known := state[key]
	state[key] = on
	switch {
	case !known && !complete:
		t.unknown++
	case was != on:
		t.changed++
	}
}

// names lists the tally for an error, with verb "added" or "removed".
func (t labelTally) names(verb string) []string {
	var names []string
	if t.changed > 0 {
		names = append(names, fmt.Sprintf("%d label(s) %s", t.changed, verb))
	}
	if t.unknown > 0 {
		names = append(names, fmt.Sprintf("may have %s %d label(s)", verb, t.unknown))
	}
	return names
}

func newEditCommand() *cobra.Command {
	opts := &editOptions{}

	cmd := &cobra.Command{
		Use:   "edit <issue-number>",
		Short: "Edit an issue",
		Long: `Edit an existing issue's title, body, or labels.

This command provides body-file support to complete the round-trip workflow:
  1. Export body: gh pmu view 123 --body-file
  2. Edit the file
  3. Update issue: gh pmu edit 123 --body-file tmp/issue-123.md

Examples:
  gh pmu edit 123 --body-file tmp/issue-123.md
  gh pmu edit 123 --title "New title"
  gh pmu edit 123 --label bug --label urgent
  gh pmu edit 123 --remove-label old-label
  gh pmu edit 123 --body-file issue.md --title "Updated" --label fix
  gh pmu edit 123 --body "Updated body" --repo owner/repo`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			issueNum, err := strconv.Atoi(args[0])
			if err != nil || issueNum < 1 {
				return fmt.Errorf("invalid issue number: %s", args[0])
			}
			opts.issueNumber = issueNum

			return runEdit(cmd, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.title, "title", "t", "", "New issue title")
	cmd.Flags().StringVarP(&opts.body, "body", "b", "", "New issue body")
	cmd.Flags().StringVarP(&opts.bodyFile, "body-file", "F", "", "Read body text from file (use \"-\" to read from standard input)")
	cmd.Flags().BoolVar(&opts.bodyStdin, "body-stdin", false, "Read body from stdin (raw markdown)")
	cmd.Flags().StringArrayVarP(&opts.addLabels, "label", "l", nil, "Add labels (can be specified multiple times)")
	cmd.Flags().StringArrayVar(&opts.removeLabels, "remove-label", nil, "Remove labels (can be specified multiple times)")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Repository for the issue (owner/repo format)")

	return cmd
}

func runEdit(cmd *cobra.Command, opts *editOptions) error {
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

	// Determine repository
	var owner, repo string
	if opts.repo != "" {
		// Use --repo flag
		repoParts := strings.Split(opts.repo, "/")
		if len(repoParts) != 2 {
			return fmt.Errorf("invalid --repo format: expected owner/repo, got %s", opts.repo)
		}
		owner, repo = repoParts[0], repoParts[1]
	} else {
		// Use config
		if len(cfg.Repositories) == 0 {
			return fmt.Errorf("no repository configured")
		}
		repoParts := strings.Split(cfg.Repositories[0], "/")
		if len(repoParts) != 2 {
			return fmt.Errorf("invalid repository format in config: %s", cfg.Repositories[0])
		}
		owner, repo = repoParts[0], repoParts[1]
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runEditWithDeps(cmd, opts, cfg, client, owner, repo)
}

// runEditWithDeps is the testable implementation of runEdit
func runEditWithDeps(cmd *cobra.Command, opts *editOptions, cfg *config.Config, client editClient, owner, repo string) error {
	// Validate that at least one edit option is provided
	if opts.title == "" && opts.body == "" && opts.bodyFile == "" && !opts.bodyStdin && len(opts.addLabels) == 0 && len(opts.removeLabels) == 0 {
		return fmt.Errorf("at least one of --title, --body, --body-file, --body-stdin, --label, or --remove-label is required")
	}

	// Cannot use --body and --body-file together
	if opts.body != "" && opts.bodyFile != "" {
		return fmt.Errorf("cannot use --body and --body-file together")
	}

	// Cannot use --body-stdin with --body or --body-file
	if opts.bodyStdin && (opts.body != "" || opts.bodyFile != "") {
		return fmt.Errorf("cannot use --body-stdin with --body or --body-file")
	}

	// Convert --body-stdin to internal --body-file="-" representation
	if opts.bodyStdin {
		opts.bodyFile = "-"
	}

	// Get the issue to edit
	issue, err := client.GetIssueByNumber(owner, repo, opts.issueNumber)
	if err != nil {
		return fmt.Errorf("failed to get issue #%d: %w", opts.issueNumber, err)
	}

	// updates is what the success line reports. changed is what the run has
	// altered on the issue: a step that fails once something has been is a
	// partial success naming it (#1133); before that the failure is the plain
	// error.
	var updates, changed []string
	stopped := func(plain error, failed partialFailures) error {
		if len(changed) == 0 {
			return plain
		}
		return failed.err(fmt.Sprintf("updated issue #%d: %s", opts.issueNumber, strings.Join(changed, ", ")))
	}
	stoppedAt := func(step string, plain, cause error) error {
		return stopped(plain, partialFailures{steps: []string{step}, first: cause})
	}

	// Update title if provided
	if opts.title != "" {
		if err := client.UpdateIssueTitle(issue.ID, opts.title); err != nil {
			return fmt.Errorf("failed to update title: %w", err)
		}
		updates, changed = append(updates, "title"), append(changed, "title")
	}

	// Update body if provided.
	// A body source (--body-file / --body-stdin, both represented by opts.bodyFile
	// here) is an explicit request to change the body. UpdateIssueBody sends an
	// empty body as "" and clears the issue body (#1030), so empty content from a
	// source is refused rather than passed on: an accidentally-empty file in the
	// view→edit round-trip must not wipe the issue body. The CLI does not expose
	// clearing the body.
	body := opts.body
	if opts.bodyFile != "" {
		content, err := readBodyFile(opts.bodyFile)
		if err != nil {
			plain := fmt.Errorf("failed to read body file: %w", err)
			return stoppedAt("update body", plain, plain)
		}
		if content == "" {
			source := "--body-file"
			if opts.bodyStdin || opts.bodyFile == "-" {
				source = "--body-stdin"
			}
			plain := fmt.Errorf("%s produced empty content; refusing to clear the issue body", source)
			return stoppedAt("update body", plain, plain)
		}
		body = content
	}
	// An empty body here means no body was requested (--body unset, and a body
	// source's empty content was refused above), never a request to clear it.
	if body != "" {
		if err := client.UpdateIssueBody(issue.ID, body); err != nil {
			return stoppedAt("update body", fmt.Errorf("failed to update body: %w", err), err)
		}
		updates, changed = append(updates, "body"), append(changed, "body")
	}

	// Which labels the issue carries, to tell a label write that changes it
	// from one that does not.
	onIssue := make(map[string]bool, len(issue.Labels))
	for _, label := range issue.Labels {
		onIssue[strings.ToLower(label.Name)] = true
	}
	allRead := len(issue.Labels) < issueLabelsRead

	// Add labels if provided
	if len(opts.addLabels) > 0 {
		var labelErrors []string
		var failed partialFailures
		var added labelTally
		for _, label := range opts.addLabels {
			if err := client.AddLabelToIssue(owner, repo, issue.ID, label); err != nil {
				labelErrors = append(labelErrors, fmt.Sprintf("add '%s': %v", label, err))
				failed.add(fmt.Sprintf("add label %q", label), err)
			} else {
				added.record(onIssue, allRead, label, true)
			}
		}
		changed = append(changed, added.names("added")...)
		if len(labelErrors) > 0 {
			return stopped(fmt.Errorf("failed to apply labels: %s", strings.Join(labelErrors, "; ")), failed)
		}
		updates = append(updates, fmt.Sprintf("%d label(s) added", len(opts.addLabels)))
	}

	// Remove labels if provided
	if len(opts.removeLabels) > 0 {
		var labelErrors []string
		var failed partialFailures
		var removed labelTally
		for _, label := range opts.removeLabels {
			if err := client.RemoveLabelFromIssue(owner, repo, issue.ID, label); err != nil {
				labelErrors = append(labelErrors, fmt.Sprintf("remove '%s': %v", label, err))
				failed.add(fmt.Sprintf("remove label %q", label), err)
			} else {
				removed.record(onIssue, allRead, label, false)
			}
		}
		changed = append(changed, removed.names("removed")...)
		if len(labelErrors) > 0 {
			return stopped(fmt.Errorf("failed to apply labels: %s", strings.Join(labelErrors, "; ")), failed)
		}
		updates = append(updates, fmt.Sprintf("%d label(s) removed", len(opts.removeLabels)))
	}

	// Output confirmation
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Updated issue #%d: %s\n", opts.issueNumber, strings.Join(updates, ", "))
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", stripControlChars(issue.URL))

	return nil
}

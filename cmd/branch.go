package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// shellSafeBranchName matches a branch name that can stand unquoted as an
// argument in any shell: the characters the api package accepts in a git ref,
// with no leading hyphen, which would be read as a flag.
var shellSafeBranchName = regexp.MustCompile(`^[a-zA-Z0-9._/][a-zA-Z0-9._/-]*$`)

// parseOwnerRepo extracts owner and repo from the first configured repository
func parseOwnerRepo(cfg *config.Config) (string, string, error) {
	if len(cfg.Repositories) == 0 {
		return "", "", fmt.Errorf("no repositories configured")
	}
	return splitOwnerRepo(cfg.Repositories[0], "configured repository")
}

// semverRegex matches valid semver versions with optional v prefix
var semverRegex = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

// validateVersion validates that a version string is valid semver format
// Accepts X.Y.Z or vX.Y.Z format
func validateVersion(version string) error {
	if !semverRegex.MatchString(version) {
		return fmt.Errorf("invalid version format. Use semver: X.Y.Z")
	}
	return nil
}

// compareVersions compares two semver versions
// Returns: positive if v1 > v2, negative if v1 < v2, zero if equal.
// A path prefix such as "release/" is ignored: only the segment after the
// last "/" is compared (#970).
func compareVersions(v1, v2 string) int {
	// Keep only the segment after the last '/', then strip 'v' prefix
	v1 = v1[strings.LastIndex(v1, "/")+1:]
	v2 = v2[strings.LastIndex(v2, "/")+1:]
	v1 = strings.TrimPrefix(v1, "v")
	v2 = strings.TrimPrefix(v2, "v")

	parts1 := strings.Split(v1, ".")
	parts2 := strings.Split(v2, ".")

	for i := 0; i < 3; i++ {
		var n1, n2 int
		if i < len(parts1) {
			_, _ = fmt.Sscanf(parts1[i], "%d", &n1)
		}
		if i < len(parts2) {
			_, _ = fmt.Sscanf(parts2[i], "%d", &n2)
		}
		if n1 != n2 {
			return n1 - n2
		}
	}
	return 0
}

// nextVersions contains calculated next version options
type nextVersions struct {
	patch string
	minor string
	major string
}

// calculateNextVersions computes the next patch, minor, and major versions
func calculateNextVersions(currentVersion string) (*nextVersions, error) {
	// Strip 'v' prefix for parsing
	version := strings.TrimPrefix(currentVersion, "v")
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid version format: %s", currentVersion)
	}

	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid major version: %s", parts[0])
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid minor version: %s", parts[1])
	}
	patch, err := strconv.Atoi(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid patch version: %s", parts[2])
	}

	return &nextVersions{
		patch: fmt.Sprintf("v%d.%d.%d", major, minor, patch+1),
		minor: fmt.Sprintf("v%d.%d.0", major, minor+1),
		major: fmt.Sprintf("v%d.0.0", major+1),
	}, nil
}

// branchClient defines the interface for branch operations
// This allows mocking in tests
type branchClient interface {
	// CreateIssue creates a new issue in the repository
	CreateIssue(owner, repo, title, body string, labels []string) (*api.Issue, error)
	// GetOpenIssuesByLabel returns open issues with a specific label
	GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error)
	// GetOpenIssuesByLabels returns open issues matching ALL specified labels
	GetOpenIssuesByLabels(owner, repo string, labels []string) ([]api.Issue, error)
	// GetClosedIssuesByLabel returns closed issues with a specific label
	GetClosedIssuesByLabel(owner, repo, label string) ([]api.Issue, error)
	// AddIssueToProject adds an issue to a project and returns the item ID
	AddIssueToProject(projectID, issueID string) (string, error)
	// SetProjectItemField sets a field value on a project item
	SetProjectItemField(projectID, itemID, fieldID, value string) error
	// GetProject returns project details
	GetProject(owner string, number int) (*api.Project, error)
	// GetProjectFields returns the fields a project has
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	// GetIssueByNumber returns an issue by its number
	GetIssueByNumber(owner, repo string, number int) (*api.Issue, error)
	// GetProjectItemID returns the project item ID for an issue
	GetProjectItemID(projectID, issueID string) (string, error)
	// GetProjectItemFieldValue returns the current value of a field on a project
	// item; the bool reports whether the field was present (empty is a value).
	GetProjectItemFieldValue(projectID, itemID, fieldID string) (string, bool, error)
	// GetProjectItems returns all items in a project with their field values
	GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error)
	// GetProjectItemsMinimal returns project items with minimal issue data for filtering
	GetProjectItemsMinimal(projectID string, filter *api.ProjectItemsFilter) ([]api.MinimalProjectItem, error)
	// GetProjectItemsByIssues returns full project item details for specific issues
	GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error)
	// UpdateIssueBody updates an issue's body
	UpdateIssueBody(issueID, body string) error
	// GetSubIssues returns sub-issues for a given issue
	GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error)
	// WriteFile writes content to a file path
	WriteFile(path, content string) error
	// MkdirAll creates a directory and all parents
	MkdirAll(path string) error
	// CloseIssue closes an issue
	CloseIssue(issueID string, stateReason string) error
	// ReopenIssue reopens a closed issue
	ReopenIssue(issueID string) error
	// GitTag creates an annotated git tag
	GitTag(tag, message string) error
	// GitCheckoutNewBranch creates and checks out a new git branch
	GitCheckoutNewBranch(branch string) error
	// AddLabelToIssue adds a label to an issue, creating it if needed
	AddLabelToIssue(owner, repo, issueID, labelName string) error
	// RemoveLabelFromIssue removes a label from an issue
	RemoveLabelFromIssue(owner, repo, issueID, labelName string) error
	// AddSubIssue links a child issue as a sub-issue of a parent (tracker) issue
	AddSubIssue(parentIssueID, childIssueID string) error
	// RemoveSubIssue unlinks a child issue from its parent (tracker) issue
	RemoveSubIssue(parentIssueID, childIssueID string) error
}

// branchStartOptions holds the options for the branch start command
type branchStartOptions struct {
	branchName string
	dryRun     bool
}

// branchAddOptions holds the options for the branch add command
type branchAddOptions struct {
	issueNumber int
}

// branchRemoveOptions holds the options for the branch remove command
type branchRemoveOptions struct {
	issueNumber int
}

// branchCurrentOptions holds the options for the branch current command
type branchCurrentOptions struct {
	jsonFlag string // empty=text output, "*"=full JSON, "field,field"=selected fields
	jsonSet  bool   // whether --json was given a field list
}

// branchCloseOptions holds the options for the branch close command
type branchCloseOptions struct {
	tag        bool
	yes        bool
	dryRun     bool
	branchName string
}

// branchListOptions holds the options for the branch list command
type branchListOptions struct{}

// newBranchCommand creates the branch command group
func newBranchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "branch",
		Short: "Manage tracked branches",
		Long:  `Branch commands for managing release, patch, and feature branches.`,
	}

	cmd.AddCommand(newBranchStartCommand())
	cmd.AddCommand(newBranchAddCommand())
	cmd.AddCommand(newBranchRemoveCommand())
	cmd.AddCommand(newBranchCurrentCommand())
	cmd.AddCommand(newBranchCloseCommand())
	cmd.AddCommand(newBranchReopenCommand())
	cmd.AddCommand(newBranchListCommand())

	return cmd
}

// newBranchStartCommand creates the branch start subcommand
func newBranchStartCommand() *cobra.Command {
	opts := &branchStartOptions{}

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start tracking a new branch",
		Long: `Creates a tracker issue for a new branch and creates the git branch.

The --name flag is required and specifies the branch name to create.
The branch name is used literally for the tracker title, Branch field,
and artifact directory.

Examples:
  gh pmu branch start --name release/v2.0.0
  gh pmu branch start --name patch/v1.9.1
  gh pmu branch start --name hotfix-auth-bypass`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}

			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchStartWithDeps(cmd, opts, cfg, client)
		},
	}

	cmd.Flags().StringVar(&opts.branchName, "name", "", "Branch name to track (required)")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Check for an active branch, resolve the project and print what would be created, without creating the git branch or tracker")
	_ = cmd.MarkFlagRequired("name")

	return cmd
}

// newBranchAddCommand creates the release add subcommand
func newBranchAddCommand() *cobra.Command {
	opts := &branchAddOptions{}

	cmd := &cobra.Command{
		Use:   "add <issue-number>",
		Short: "Add an issue to the current branch",
		Long:  `Assigns an issue to the active branch by setting its Branch field.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			issueNum, err := strconv.Atoi(args[0])
			if err != nil || issueNum < 1 {
				return fmt.Errorf("invalid issue number: %s", args[0])
			}
			opts.issueNumber = issueNum

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}
			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchAddWithDeps(cmd, opts, cfg, client)
		},
	}

	return cmd
}

// newBranchRemoveCommand creates the release remove subcommand
func newBranchRemoveCommand() *cobra.Command {
	opts := &branchRemoveOptions{}

	cmd := &cobra.Command{
		Use:   "remove <issue-number>",
		Short: "Remove an issue from the current branch",
		Long:  `Clears the Branch field from an issue assigned to the active branch.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			issueNum, err := strconv.Atoi(args[0])
			if err != nil || issueNum < 1 {
				return fmt.Errorf("invalid issue number: %s", args[0])
			}
			opts.issueNumber = issueNum

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}
			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchRemoveWithDeps(cmd, opts, cfg, client)
		},
	}

	return cmd
}

// newBranchCurrentCommand creates the release current subcommand
func newBranchCurrentCommand() *cobra.Command {
	opts := &branchCurrentOptions{}

	cmd := &cobra.Command{
		Use:   "current",
		Short: "Show the active branch",
		Long:  `Displays details about the currently active branch.`,
		Example: `  # Show the active branch, its tracker and issue count
  gh pmu branch current

  # Tracker issue number only
  gh pmu branch current --json=tracker

  # Branch name and its issues as JSON
  gh pmu branch current --json=name,issues`,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			return validateBranchCurrentJSONFlag(cmd, opts)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// --json-fields needs no config or API access
			if listFields, _ := cmd.Flags().GetBool("json-fields"); listFields {
				return listAvailableFields(cmd, branchCurrentJSONFields)
			}
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}
			client, err := api.NewClient()
			if err != nil {
				return err
			}
			opts.jsonSet = opts.jsonFlag != ""
			return runBranchCurrentWithDeps(cmd, opts, cfg, client)
		},
	}

	cmd.Flags().StringVar(&opts.jsonFlag, "json", "", "Output JSON with specified fields (comma-separated, e.g. tracker,issues). Use --json-fields to list available fields")
	cmd.Flags().Bool("json-fields", false, "List available JSON fields")

	return cmd
}

// branchCurrentJSONFields lists the fields `branch current --json` accepts
var branchCurrentJSONFields = []string{"issues", "name", "tracker"}

// validateBranchCurrentJSONFlag checks --json before any config load or API
// call: the value is required and every field must be known, so a typo exits
// non-zero rather than being silently dropped from the output (#926).
func validateBranchCurrentJSONFlag(cmd *cobra.Command, opts *branchCurrentOptions) error {
	if err := requireJSONValue(cmd); err != nil {
		return err
	}
	if opts.jsonFlag == "" {
		return nil
	}
	named := false
	for _, f := range strings.Split(opts.jsonFlag, ",") {
		field := strings.TrimSpace(f)
		if field == "" {
			continue
		}
		named = true
		known := false
		for _, available := range branchCurrentJSONFields {
			if field == available {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unknown field %q in --json=%s. Run 'gh pmu branch current --json-fields' to see available fields", field, opts.jsonFlag)
		}
	}
	// Separators alone name no field, and would print {} (#1158).
	if !named {
		return fmt.Errorf("--json requires a comma-separated field list; run '%s --json-fields' to list available fields", cmd.CommandPath())
	}
	return nil
}

// newBranchCloseCommand creates the release close subcommand
func newBranchCloseCommand() *cobra.Command {
	opts := &branchCloseOptions{}

	cmd := &cobra.Command{
		Use:   "close [branch-name]",
		Short: "Close a branch",
		Long: `Closes a branch and optionally creates a git tag.

If no branch name is specified and exactly one branch is active, that branch
will be used. If multiple branches are active, you must specify which one to close.

The branch's issues are the tracker's sub-issues and, when a branch field is
configured, the tracker repository's issues whose Branch field names the branch.
Incomplete issues will be moved to backlog with Branch field cleared. Parking
Lot issues are not moved. A sub-issue whose Branch field names another branch
is listed and left unchanged. If the status or Branch field of any incomplete
issue cannot be read, nothing is changed: fix the cause and run the command
again.
Release artifacts should be created beforehand using /prepare-release.

Examples:
  gh pmu branch close                    # Uses current branch if only one exists
  gh pmu branch close release/v2.0.0
  gh pmu branch close patch/v1.9.1 --tag
  gh pmu branch close --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}

			// If release name provided, use it
			if len(args) == 1 {
				opts.branchName = args[0]
			} else {
				// No argument provided - resolve from active releases
				client, err := api.NewClient()
				if err != nil {
					return err
				}
				releaseName, err := resolveCurrentBranch(cfg, client)
				if err != nil {
					return err
				}
				opts.branchName = releaseName
			}

			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchCloseWithDeps(cmd, opts, cfg, client)
		},
	}

	cmd.Flags().BoolVar(&opts.tag, "tag", false, "Create a git tag named after the part of the branch name following its prefix")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "Skip confirmation prompt")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Preview what would happen without making changes")

	return cmd
}

// newBranchListCommand creates the release list subcommand
func newBranchListCommand() *cobra.Command {
	opts := &branchListOptions{}

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all branches",
		Long:  `Displays a table of all branches sorted by version.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("failed to get current directory: %w", err)
			}
			cfg, err := config.LoadFromDirectory(cwd)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}
			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchListWithDeps(cmd, opts, cfg, client)
		},
	}

	return cmd
}

// runBranchStartWithDeps is the testable entry point for branch start
// It receives all dependencies as parameters for easy mocking in tests
func runBranchStartWithDeps(cmd *cobra.Command, opts *branchStartOptions, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	// Check for existing active branch tracker
	existingIssues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get existing branches: %w", err)
	}

	// Find any active branch tracker
	activeBranch := findActiveBranch(existingIssues)
	if activeBranch != nil {
		return fmt.Errorf("active branch exists: %s", stripControlChars(activeBranch.Title))
	}

	if opts.dryRun {
		return printBranchStartDryRun(cmd, opts, cfg, client, owner, repo)
	}

	// The confirmation and the recovery advice repeat the branch name, so both
	// are stripped, as the dry run's output is.
	w := controlStripper{cmd.OutOrStdout()}
	errOut := controlStripper{cmd.ErrOrStderr()}

	// Create the git branch
	err = client.GitCheckoutNewBranch(opts.branchName)
	if err != nil {
		return fmt.Errorf("failed to create branch: %w", err)
	}

	// Use branch name for tracker title and Release field
	title := fmt.Sprintf("Branch: %s", opts.branchName)
	body := generateBranchTrackerTemplate(opts.branchName)

	// Create tracker issue with branch label. From here on the git branch already
	// exists, so failures leave partial state — print recovery guidance naming
	// the branch to stderr, then return a partial success naming what was
	// created (#1133).
	created := "created git branch " + stripControlChars(opts.branchName)
	stopped := func(step string, err error) error {
		return &api.PartialSuccessError{Done: created, Steps: []string{step}, Err: err}
	}
	// The new branch is checked out, so it is left before it is deleted. The
	// name needs no quoting: GitCheckoutNewBranch refuses shell characters.
	restart := fmt.Sprintf("'git checkout -', then 'git branch -D %s', then 'gh pmu branch start --name %s'",
		opts.branchName, opts.branchName)
	// With a tracker open, start refuses to run, so it is closed first.
	closeAndRestart := fmt.Sprintf("'gh pmu branch close %s --yes', then %s", opts.branchName, restart)
	labels := []string{"branch"}
	issue, err := client.CreateIssue(owner, repo, title, body, labels)
	if err != nil {
		_, _ = fmt.Fprintf(errOut,
			"Partial state: git branch %q was created and checked out but has no tracker. "+
				"Fix the problem, then run %s.\n",
			opts.branchName, restart)
		return stopped("create the tracker issue", err)
	}
	created += fmt.Sprintf(" and tracker issue #%d", issue.Number)

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		_, _ = fmt.Fprintf(errOut,
			"Partial state: git branch %q and tracker issue #%d exist but project setup did not complete. "+
				"Fix the problem, then run %s.\n",
			opts.branchName, issue.Number, closeAndRestart)
		return stopped("get the project", err)
	}

	// Add issue to project
	itemID, err := client.AddIssueToProject(project.ID, issue.ID)
	if err != nil {
		_, _ = fmt.Fprintf(errOut,
			"Partial state: git branch %q and tracker issue #%d exist but the tracker is not on the project board. "+
				"Fix the problem, then run %s.\n",
			opts.branchName, issue.Number, closeAndRestart)
		return stopped("add the tracker to the project", err)
	}
	created += " on the project"

	// Set status to In Progress
	statusField, ok := cfg.Fields["status"]
	if ok {
		statusValue := statusField.Values["in_progress"]
		if statusValue == "" {
			statusValue = "In progress"
		}
		err = client.SetProjectItemField(project.ID, itemID, statusField.Field, statusValue)
		if err != nil {
			fix := "Fix the problem"
			// move resolves in_progress through this alias; without it the
			// status tried above cannot be named.
			if statusField.Values["in_progress"] == "" {
				fix += `: add an "in_progress" value to fields.status.values in .gh-pmu.json`
			}
			move := fmt.Sprintf("gh pmu move %d --status in_progress", issue.Number)
			// Under IDPF an issue leaves backlog only with a branch.
			if cfg.IsIDPF() {
				move += " --branch " + opts.branchName
			}
			_, _ = fmt.Fprintf(errOut,
				"Partial state: git branch %q and tracker issue #%d exist and are on the board but the status was not set. "+
					"%s, then run '%s'.\n",
				opts.branchName, issue.Number, fix, move)
			return stopped("set the status", err)
		}
	}

	// Output confirmation
	_, _ = fmt.Fprintf(w, "Created branch: %s\n", opts.branchName)
	_, _ = fmt.Fprintf(w, "Started tracking: %s\n", title)
	_, _ = fmt.Fprintf(w, "Tracker issue: #%d\n", issue.Number)

	return nil
}

// printBranchStartDryRun resolves the project and reports the git branch,
// tracker issue and status that branch start would create, writing nothing
// (#929). The active-branch check has already run, as in a real start.
func printBranchStartDryRun(cmd *cobra.Command, opts *branchStartOptions, cfg *config.Config, client branchClient, owner, repo string) error {
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}
	status := "(not set: no status field configured)"
	if statusField, ok := cfg.Fields["status"]; ok {
		status = statusField.Values["in_progress"]
		if status == "" {
			status = "In progress"
		}
	}

	// The project, its owner and the status come from GitHub and .gh-pmu.json,
	// and the preview adds no control sequences of its own.
	w := controlStripper{cmd.OutOrStdout()}
	_, _ = fmt.Fprintln(w, "Dry run: no git branch or tracker issue will be created.")
	_, _ = fmt.Fprintf(w, "  Git branch: %s\n", opts.branchName)
	_, _ = fmt.Fprintf(w, "  Tracker:    Branch: %s (in %s/%s)\n", opts.branchName, owner, repo)
	_, _ = fmt.Fprintln(w, "  Labels:     branch")
	_, _ = fmt.Fprintf(w, "  Project:    %s (%s #%d)\n", stripControlChars(project.Title), cfg.Project.Owner, cfg.Project.Number)
	_, _ = fmt.Fprintf(w, "  Status:     %s\n", status)
	return nil
}

// isBranchTracker checks if an issue title matches the branch tracker format
// Supports both "Branch: " (new) and "Release: " (legacy) prefixes
func isBranchTracker(title string) bool {
	return strings.HasPrefix(title, "Branch: ") || strings.HasPrefix(title, "Release: ")
}

// findActiveBranch finds any active branch tracker from a list of issues
// Returns nil if no active branch is found
// Supports both "Branch: " and "Release: " (legacy) title formats
func findActiveBranch(issues []api.Issue) *api.Issue {
	for i := range issues {
		if isBranchTracker(issues[i].Title) {
			return &issues[i]
		}
	}
	return nil
}

// findAllActiveBranches finds all active branch trackers from a list of issues
// Supports both "Branch: " and "Release: " (legacy) title formats
func findAllActiveBranches(issues []api.Issue) []api.Issue {
	var branches []api.Issue
	for i := range issues {
		if isBranchTracker(issues[i].Title) {
			branches = append(branches, issues[i])
		}
	}
	return branches
}

// errMultipleActiveBranches builds the disambiguation error listing active branch
// names. Shared by add/remove/current/close so the message format stays consistent.
func errMultipleActiveBranches(branches []api.Issue) error {
	names := make([]string, 0, len(branches))
	for i := range branches {
		names = append(names, stripControlChars(extractBranchVersion(branches[i].Title)))
	}
	return fmt.Errorf("multiple active branches. Specify one: %s", strings.Join(names, ", "))
}

// resolveSingleActiveBranchTracker returns the sole active branch tracker from the
// given issues. It errors with "no active branch found" when none are active and
// with a disambiguation list when more than one is active. This prevents add/remove
// from silently mutating an arbitrary tracker when multiple branches are active.
func resolveSingleActiveBranchTracker(issues []api.Issue) (*api.Issue, error) {
	active := findAllActiveBranches(issues)
	switch len(active) {
	case 0:
		return nil, fmt.Errorf("no active branch found")
	case 1:
		return &active[0], nil
	default:
		return nil, errMultipleActiveBranches(active)
	}
}

// resolveCurrentBranch resolves the current branch name when no argument is provided
// Returns error if no branches or multiple branches are active
func resolveCurrentBranch(cfg *config.Config, client branchClient) (string, error) {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return "", err
	}

	issues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return "", fmt.Errorf("failed to get branch issues: %w", err)
	}

	tracker, err := resolveSingleActiveBranchTracker(issues)
	if err != nil {
		return "", err
	}
	// Extract branch name from title (e.g., "Branch: patch/0.9.7" -> "patch/0.9.7")
	return extractBranchVersion(tracker.Title), nil
}

// runBranchAddWithDeps is the testable entry point for branch add
// It receives all dependencies as parameters for easy mocking in tests
func runBranchAddWithDeps(cmd *cobra.Command, opts *branchAddOptions, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	// Get open release issues
	issues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get release issues: %w", err)
	}

	// Resolve the single active branch tracker. Errors with a disambiguation list
	// when multiple branches are active rather than silently picking an arbitrary one.
	activeRelease, err := resolveSingleActiveBranchTracker(issues)
	if err != nil {
		return err
	}

	// Extract version from title (e.g., "Release: v1.2.0" or "Release: v1.2.0 (Phoenix)" -> "v1.2.0")
	releaseVersion := extractBranchVersion(activeRelease.Title)

	// Get the issue to add
	issue, err := client.GetIssueByNumber(owner, repo, opts.issueNumber)
	if err != nil {
		return fmt.Errorf("failed to get issue #%d: %w", opts.issueNumber, err)
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Get project item ID for the issue
	itemID, err := client.GetProjectItemID(project.ID, issue.ID)
	if err != nil {
		return fmt.Errorf("failed to get project item for issue #%d: %w", opts.issueNumber, err)
	}

	// Set the Branch text field, resolved against the board as `move --branch`
	// and create resolve it (#1170).
	fields, err := client.GetProjectFields(project.ID)
	if err != nil {
		return fmt.Errorf("failed to get project fields: %w", err)
	}
	err = client.SetProjectItemField(project.ID, itemID, resolveConfiguredBranchFieldName(cfg, fields), releaseVersion)
	if err != nil {
		return fmt.Errorf("failed to set branch field: %w", err)
	}

	// Link the issue as a sub-issue of the tracker so `branch close` (which
	// enumerates via GetSubIssues) sees it. Keeps add/close membership symmetric —
	// without this, an added issue is orphaned at close with a stale Branch field.
	if err := client.AddSubIssue(activeRelease.ID, issue.ID); err != nil {
		return &api.PartialSuccessError{
			Done:  fmt.Sprintf("set the Branch field of #%d to %s", opts.issueNumber, stripControlChars(releaseVersion)),
			Steps: []string{fmt.Sprintf("link #%d as a sub-issue of tracker #%d", opts.issueNumber, activeRelease.Number)},
			Err:   err,
		}
	}

	// Output confirmation (AC-019-2)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added #%d to release %s\n", opts.issueNumber, stripControlChars(releaseVersion))

	return nil
}

// extractBranchVersion extracts the version from a branch tracker title
// Supports both "Branch: " and "Release: " (legacy) prefixes
// e.g., "Branch: v1.2.0" -> "v1.2.0", "Release: v1.2.0 (Phoenix)" -> "v1.2.0"
func extractBranchVersion(title string) string {
	// Remove "Branch: " or "Release: " prefix
	version := strings.TrimPrefix(title, "Branch: ")
	version = strings.TrimPrefix(version, "Release: ")
	// If there's a codename in parentheses, remove it
	if idx := strings.Index(version, " ("); idx > 0 {
		version = version[:idx]
	}
	return strings.TrimSpace(version)
}

// runBranchRemoveWithDeps is the testable entry point for release remove
// It receives all dependencies as parameters for easy mocking in tests
func runBranchRemoveWithDeps(cmd *cobra.Command, opts *branchRemoveOptions, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	// Get open release issues
	issues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get release issues: %w", err)
	}

	// Resolve the single active branch tracker. Errors with a disambiguation list
	// when multiple branches are active rather than silently picking an arbitrary one.
	activeRelease, err := resolveSingleActiveBranchTracker(issues)
	if err != nil {
		return err
	}

	// Extract version from title
	releaseVersion := extractBranchVersion(activeRelease.Title)

	// Get the issue to remove
	issue, err := client.GetIssueByNumber(owner, repo, opts.issueNumber)
	if err != nil {
		return fmt.Errorf("failed to get issue #%d: %w", opts.issueNumber, err)
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Get project item ID for the issue
	itemID, err := client.GetProjectItemID(project.ID, issue.ID)
	if err != nil {
		return fmt.Errorf("failed to get project item for issue #%d: %w", opts.issueNumber, err)
	}

	// Check current field value (AC-039-3), as close does: an organization
	// issue field reads as empty through GetProjectItemFieldValue (#1171).
	branchFields, err := readIssueBranchFields(client, cfg, project.ID, []api.Issue{*issue})
	if err != nil {
		return fmt.Errorf("failed to get current branch field value: %w", err)
	}
	branchFields.warnAbsent(controlStripper{cmd.ErrOrStderr()})
	other, clears, named, err := branchFields.check(client, project.ID, itemID, issue.ID, releaseVersion, "")
	if err != nil {
		return fmt.Errorf("failed to get current branch field value: %w", err)
	}

	// Another branch's assignment is not this command's to clear (#1151). Case
	// is ignored, as `list --branch` ignores it.
	if other != "" {
		return fmt.Errorf("issue #%d is assigned to branch %s, not to the active branch %s",
			opts.issueNumber, stripControlChars(other), stripControlChars(releaseVersion))
	}

	// If not assigned to a release, warn and return
	if !named {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Issue #%d is not assigned to a release\n", opts.issueNumber)
		return nil
	}

	// Clear the Branch fields (AC-039-1)
	for i, name := range clears {
		if err := client.SetProjectItemField(project.ID, itemID, name, ""); err != nil {
			if i == 0 {
				return fmt.Errorf("failed to clear branch field: %w", err)
			}
			return &api.PartialSuccessError{
				Done: fmt.Sprintf("cleared the %s field of #%d",
					stripControlChars(strings.Join(clears[:i], " and ")), opts.issueNumber),
				Steps: []string{fmt.Sprintf("clear the %s field", stripControlChars(name))},
				Err:   err,
			}
		}
	}

	// The warnings below quote API errors.
	errOut := controlStripper{cmd.ErrOrStderr()}

	// Unlink the sub-issue relationship established by `branch add`. Non-fatal: an
	// issue assigned by field only (legacy, or another tool) may not be a sub-issue.
	if err := client.RemoveSubIssue(activeRelease.ID, issue.ID); err != nil {
		_, _ = fmt.Fprintf(errOut, "Warning: failed to unlink #%d from tracker #%d: %v\n",
			opts.issueNumber, activeRelease.Number, err)
	}

	// Remove 'assigned' label if issue is open
	if issue.State == "OPEN" || issue.State == "open" {
		if err := client.RemoveLabelFromIssue(owner, repo, issue.ID, "assigned"); err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to remove 'assigned' label from #%d: %v\n", opts.issueNumber, err)
		}
	}

	// Output confirmation (AC-039-2)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Removed #%d from release %s\n", opts.issueNumber, stripControlChars(releaseVersion))

	return nil
}

// branchCurrentIssueJSON represents a sub-issue in the JSON output
type branchCurrentIssueJSON struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
}

// runBranchCurrentWithDeps is the testable entry point for release current
// It receives all dependencies as parameters for easy mocking in tests
func runBranchCurrentWithDeps(cmd *cobra.Command, opts *branchCurrentOptions, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	// Fast path: try active+branch label query (O(1) lookup). Filter to genuine
	// branch trackers by title — an issue can carry both labels without being one.
	var activeRelease *api.Issue
	issues, err := client.GetOpenIssuesByLabels(owner, repo, []string{"active", "branch"})
	if err != nil {
		return fmt.Errorf("failed to get branch issues: %w", err)
	}
	fastTrackers := findAllActiveBranches(issues)
	switch len(fastTrackers) {
	case 1:
		activeRelease = &fastTrackers[0]
	case 0:
		// fall through to the title-scan fallback
	default:
		return errMultipleActiveBranches(fastTrackers)
	}

	// Fallback: scan all branch-labeled issues by title pattern
	foundByTitle := false
	if activeRelease == nil {
		fallbackIssues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
		if err != nil {
			return fmt.Errorf("failed to get release issues: %w", err)
		}
		fallbackTrackers := findAllActiveBranches(fallbackIssues)
		switch len(fallbackTrackers) {
		case 1:
			activeRelease = &fallbackTrackers[0]
			foundByTitle = true
		case 0:
			// no active branch
		default:
			return errMultipleActiveBranches(fallbackTrackers)
		}
	}

	if activeRelease == nil {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "No active release\n")
		return nil
	}

	// Extract version from title
	releaseVersion := extractBranchVersion(activeRelease.Title)
	issueCount := activeRelease.SubIssueCount

	// JSON output mode
	if opts.jsonSet {
		return branchCurrentOutputJSON(cmd, opts, owner, repo, activeRelease, releaseVersion, issueCount, client)
	}

	// Only the active-label query fills SubIssueCount; branch start adds the
	// "branch" label alone, so a tracker found by title is counted here (#1151).
	if foundByTitle {
		subIssues, err := client.GetSubIssues(owner, repo, activeRelease.Number)
		if err != nil {
			return fmt.Errorf("failed to get sub-issues: %w", err)
		}
		issueCount = len(subIssues)
	}

	// Default text output (unchanged format)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Current Branch: %s\n", stripControlChars(releaseVersion))
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Tracker: #%d\n", activeRelease.Number)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Issues: %d\n", issueCount)

	return nil
}

// branchCurrentOutputJSON handles --json output for branch current
func branchCurrentOutputJSON(cmd *cobra.Command, opts *branchCurrentOptions, owner, repo string, tracker *api.Issue, branchName string, issueCount int, client branchClient) error {
	fields := opts.jsonFlag
	wantAll := fields == "*"

	// Parse requested fields
	wantName := wantAll
	wantTracker := wantAll
	wantIssues := wantAll
	if !wantAll {
		for _, f := range strings.Split(fields, ",") {
			switch strings.TrimSpace(f) {
			case "name":
				wantName = true
			case "tracker":
				wantTracker = true
			case "issues":
				wantIssues = true
			}
		}
	}

	// Build output using a map for field selection
	output := make(map[string]interface{})
	if wantName {
		output["name"] = branchName
	}
	if wantTracker {
		output["tracker"] = tracker.Number
	}
	if wantIssues {
		// Fetch sub-issues for detailed issue list
		subIssues, err := client.GetSubIssues(owner, repo, tracker.Number)
		if err != nil {
			return fmt.Errorf("failed to get sub-issues: %w", err)
		}
		var issueList []branchCurrentIssueJSON
		for _, si := range subIssues {
			state := "open"
			if si.State == "CLOSED" || si.State == "closed" {
				state = "done"
			}
			issueList = append(issueList, branchCurrentIssueJSON{
				Number: si.Number,
				Title:  si.Title,
				State:  state,
			})
		}
		if issueList == nil {
			issueList = []branchCurrentIssueJSON{}
		}
		output["issues"] = issueList
	}

	return writeJSON(cmd.OutOrStdout(), output, "")
}

// generateBranchTrackerTemplate generates the initial body template for a branch tracker issue
func generateBranchTrackerTemplate(branchName string) string {
	return fmt.Sprintf(`> **Branch Tracker Issue**
>
> This issue tracks the branch %s. It is managed by gh pmu branch commands.
>
> **Do not manually:**
> - Close or reopen this issue
> - Change the title
> - Remove the %s label

## Commands

- %s - Add issues to this branch
- %s - Remove issues from this branch
- %s - Close this branch

## Issues in this branch

_Issues are tracked via the Branch field in the project._
`,
		"`"+branchName+"`",
		"`branch`",
		"`gh pmu branch add <issue>`",
		"`gh pmu branch remove <issue>`",
		"`gh pmu branch close "+branchName+"`",
	)
}

// runBranchCloseWithDeps is the testable entry point for release close
// It receives all dependencies as parameters for easy mocking in tests
func runBranchCloseWithDeps(cmd *cobra.Command, opts *branchCloseOptions, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}
	// The branch name may come from the tracker title, and the issue lines
	// hold titles: text other users can write (#1111).
	w := controlStripper{cmd.OutOrStdout()}
	// The warnings quote API errors.
	errOut := controlStripper{cmd.ErrOrStderr()}
	// The close carries on past per-issue failures, then reports them (#938).
	var closeFailures partialFailures
	// What has been written, so that a step that stops the close can name it
	// (#1133). An issue counts in partlyMoved when only one of its two field
	// writes succeeded.
	movedCount, partlyMoved, unlabeledCount, maybeUnlabeled := 0, 0, 0, 0
	tag := ""
	written := func() []string {
		var done []string
		if movedCount > 0 {
			done = append(done, fmt.Sprintf("moved %d issue(s) to backlog", movedCount))
		}
		if partlyMoved > 0 {
			done = append(done, fmt.Sprintf("updated %d issue(s) in part", partlyMoved))
		}
		if unlabeledCount > 0 {
			done = append(done, fmt.Sprintf("removed the 'assigned' label from %d issue(s)", unlabeledCount))
		}
		if maybeUnlabeled > 0 {
			done = append(done, fmt.Sprintf("may have removed the 'assigned' label from %d issue(s)", maybeUnlabeled))
		}
		if tag != "" {
			done = append(done, "created tag "+tag)
		}
		return done
	}
	// stopped is the error of a step the close cannot go past: plain when
	// nothing has been written, otherwise a partial success naming what has.
	stopped := func(plain error, step string, cause error) error {
		done := written()
		if len(done) == 0 {
			return plain
		}
		return &api.PartialSuccessError{
			Done:  strings.Join(done, ", "),
			Steps: append(closeFailures.steps, step),
			Err:   cause,
		}
	}

	// Get open release issues
	issues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get release issues: %w", err)
	}

	// Find the specified branch by name (supports both "Branch: " and "Release: " formats)
	var targetBranch *api.Issue
	expectedTitleNew := fmt.Sprintf("Branch: %s", opts.branchName)
	expectedTitleLegacy := fmt.Sprintf("Release: %s", opts.branchName)
	for i := range issues {
		title := issues[i].Title
		if title == expectedTitleNew || strings.HasPrefix(title, expectedTitleNew+" (") ||
			title == expectedTitleLegacy || strings.HasPrefix(title, expectedTitleLegacy+" (") {
			targetBranch = &issues[i]
			break
		}
	}
	if targetBranch == nil {
		return fmt.Errorf("branch not found: %s", stripControlChars(opts.branchName))
	}

	// Extract version from title
	releaseVersion := extractBranchVersion(targetBranch.Title)

	// The tag is named after what follows the branch's prefix: named as the
	// branch, it would leave that refname ambiguous (#1152). Refused before
	// anything is written.
	_, tagName, _ := strings.Cut(releaseVersion, "/")
	if opts.tag && tagName == "" {
		return fmt.Errorf("cannot tag branch %s: the tag is named after the part following \"prefix/\", "+
			"and this name has none; close it without --tag", stripControlChars(releaseVersion))
	}

	// Get branch issues from tracker sub-issues
	subIssues, err := client.GetSubIssues(owner, repo, targetBranch.Number)
	if err != nil {
		return fmt.Errorf("failed to get branch issues: %w", err)
	}

	var members []api.Issue
	known := map[string]bool{targetBranch.ID: true}
	for _, si := range subIssues {
		known[si.ID] = true
		members = append(members, api.Issue{
			ID:         si.ID,
			Number:     si.Number,
			Title:      si.Title,
			State:      si.State,
			URL:        si.URL,
			Repository: si.Repository,
		})
	}

	// branch add sets the Branch field before it links the sub-issue, and the
	// link can fail, so the Branch fields are searched too (#1151).
	proj, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}
	branchFields, err := resolveIssueBranchFields(client, cfg, proj.ID)
	if err != nil {
		return err
	}
	branchFields.warnAbsent(errOut)
	byField, foundBy, err := findIssuesByBranchField(client, proj.ID, branchFields.searchFields(), owner, repo, releaseVersion, known)
	if err != nil {
		return fmt.Errorf("failed to find branch issues by the Branch field: %w", err)
	}
	members = append(members, byField...)

	var doneIssues, incompleteIssues []api.Issue
	for _, issue := range members {
		if issue.State == "CLOSED" || issue.State == "closed" {
			doneIssues = append(doneIssues, issue)
		} else {
			incompleteIssues = append(incompleteIssues, issue)
		}
	}

	// Show branch summary
	_, _ = fmt.Fprintf(w, "Closing branch: %s\n", opts.branchName)
	_, _ = fmt.Fprintf(w, "  Tracker issue: #%d\n", targetBranch.Number)
	_, _ = fmt.Fprintf(w, "  Issues in release: %d (%d done, %d incomplete)\n",
		len(members), len(doneIssues), len(incompleteIssues))
	_, _ = fmt.Fprintln(w)

	// Separate incomplete issues into parking lot and to-move categories.
	// `move --branch` reassigns a sub-issue without unlinking it, so a sub-issue
	// may name another branch: it is only reported (#1163).
	var parkingLotIssues, issuesToMove, ownIssues []api.Issue
	var otherBranchLines []string
	unreadCount := 0
	var unreadErr error // the first one
	unreadWhat := "status"
	unread := func(what string, number int, err error) {
		unreadCount++
		if unreadErr == nil {
			unreadErr = err
		}
		_, _ = fmt.Fprintf(errOut, "  Warning: could not read %s for #%d: %v\n", what, number, err)
	}
	reportOtherBranch := func(verb string) {
		if len(otherBranchLines) == 0 {
			return
		}
		_, _ = fmt.Fprintf(w, "%s %d issue(s) assigned to another branch unchanged:\n", verb, len(otherBranchLines))
		for _, line := range otherBranchLines {
			_, _ = fmt.Fprintln(w, line)
		}
	}
	statusFieldName := "Status"
	if statusField, ok := cfg.Fields["status"]; ok && statusField.Field != "" {
		statusFieldName = statusField.Field
	}
	parkingLotValue := "Parking Lot"
	if statusField, ok := cfg.Fields["status"]; ok {
		if val, exists := statusField.Values["parking_lot"]; exists {
			parkingLotValue = val
		}
	}

	branchClears := map[string][]string{} // issue ID -> Branch fields to clear
	if len(incompleteIssues) > 0 {
		if err := branchFields.readValues(client, proj.ID, incompleteIssues); err != nil {
			return err
		}
	}

	for _, issue := range incompleteIssues {
		itemID, err := client.GetProjectItemID(proj.ID, issue.ID)
		if err != nil {
			unread("status", issue.Number, err)
			continue
		}

		status, _, sErr := client.GetProjectItemFieldValue(proj.ID, itemID, statusFieldName)
		if sErr != nil {
			unread("status", issue.Number, sErr)
			continue
		}

		// An issue that is not a sub-issue was found by one of the fields.
		other, clears, _, bErr := branchFields.check(client, proj.ID, itemID, issue.ID, releaseVersion, foundBy[issue.ID])
		if bErr != nil {
			unreadWhat = "status or Branch field"
			unread("the Branch field", issue.Number, bErr)
			continue
		}
		if other != "" {
			otherBranchLines = append(otherBranchLines,
				fmt.Sprintf("  #%d - %s (Branch: %s)", issue.Number, issue.Title, other))
			continue
		}
		branchClears[issue.ID] = clears
		ownIssues = append(ownIssues, issue)

		if status == parkingLotValue {
			parkingLotIssues = append(parkingLotIssues, issue)
		} else {
			issuesToMove = append(issuesToMove, issue)
		}
	}

	// An issue whose status cannot be read may be parked, so it cannot be
	// moved, and a closed branch cannot be closed again to finish the job. A
	// second run would also move again whatever the first had moved, over
	// changes made in between. So nothing is changed (#1151).
	if unreadCount > 0 {
		if opts.dryRun {
			_, _ = fmt.Fprintln(w, "[DRY RUN] Preview of changes:")
			_, _ = fmt.Fprintln(w)
			_, _ = fmt.Fprintf(w, "Would change nothing: the %s of %d issue(s) could not be read\n", unreadWhat, unreadCount)
			_, _ = fmt.Fprintf(w, "Would leave tracker issue #%d open until every %s can be read\n", targetBranch.Number, unreadWhat)
			return nil
		}
		// The command is made to be copied into a shell, so a name that is not
		// plain is left out rather than quoted: quoting differs between shells.
		// Without it, close takes the name from the active tracker.
		rerun, omitted := "gh pmu branch close", ""
		if shellSafeBranchName.MatchString(opts.branchName) {
			rerun += " " + opts.branchName
		} else {
			omitted = " The command leaves out the branch name, which holds characters a shell could act on: " +
				"if more than one branch is active, add the name, quoted for your shell."
		}
		rerun += " --yes"
		if opts.tag {
			rerun += " --tag"
		}
		_, _ = fmt.Fprintf(errOut,
			"Branch not closed: nothing was changed, and tracker issue #%d stays open. Fix the cause of "+
				"the warnings above (an issue that is not on the project board must be added to it, or "+
				"unlinked with 'gh pmu sub remove %d <issue>'), then run '%s' again.%s\n",
			targetBranch.Number, targetBranch.Number, rerun, omitted)
		return fmt.Errorf("branch %s not closed: could not read the %s of %d issue(s): %w",
			stripControlChars(releaseVersion), unreadWhat, unreadCount, unreadErr)
	}
	// From here on the other branches' issues are left out: the label removal
	// below takes every incomplete issue.
	incompleteIssues = ownIssues

	// Dry-run mode: show preview and exit
	if opts.dryRun {
		_, _ = fmt.Fprintln(w, "[DRY RUN] Preview of changes:")
		_, _ = fmt.Fprintln(w)
		_, _ = fmt.Fprintf(w, "Would close branch: %s\n", opts.branchName)
		if len(issuesToMove) > 0 {
			_, _ = fmt.Fprintf(w, "Would move %d incomplete issue(s) to backlog:\n", len(issuesToMove))
			for _, issue := range issuesToMove {
				_, _ = fmt.Fprintf(w, "  #%d - %s\n", issue.Number, issue.Title)
			}
		}
		if len(parkingLotIssues) > 0 {
			_, _ = fmt.Fprintf(w, "Would skip %d Parking Lot issue(s)\n", len(parkingLotIssues))
		}
		reportOtherBranch("Would leave")
		if opts.tag {
			_, _ = fmt.Fprintf(w, "Would create git tag: %s\n", tagName)
		}
		_, _ = fmt.Fprintf(w, "Would close tracker issue #%d\n", targetBranch.Number)
		return nil
	}

	reportOtherBranch("Leaving")

	// Warn about incomplete issues and confirm
	if len(incompleteIssues) > 0 {
		if len(issuesToMove) > 0 {
			_, _ = fmt.Fprintf(w, "⚠️  %d issue(s) are not done. They will be moved to backlog.\n", len(issuesToMove))
		}
		if len(parkingLotIssues) > 0 {
			_, _ = fmt.Fprintf(w, "ℹ️  Skipping %d Parking Lot issue(s).\n", len(parkingLotIssues))
		}

		if !opts.yes {
			return fmt.Errorf("use --yes to confirm branch close")
		}
		_, _ = fmt.Fprintln(w)

		// Move non-parking-lot incomplete issues to backlog and clear Branch field
		if len(issuesToMove) > 0 {
			_, _ = fmt.Fprintln(w, "Moving incomplete issues to backlog...")

			for _, issue := range issuesToMove {
				// Get project item ID
				itemID, err := client.GetProjectItemID(proj.ID, issue.ID)
				if err != nil {
					_, _ = fmt.Fprintf(errOut, "  Warning: could not find project item for #%d: %v\n", issue.Number, err)
					closeFailures.add(fmt.Sprintf("move #%d to backlog", issue.Number), err)
					continue
				}
				moved, wrote := true, false

				// Set status to backlog
				if statusField, ok := cfg.Fields["status"]; ok {
					backlogValue := statusField.Values["backlog"]
					if backlogValue == "" {
						backlogValue = "Backlog"
					}
					if err := client.SetProjectItemField(proj.ID, itemID, statusField.Field, backlogValue); err != nil {
						_, _ = fmt.Fprintf(errOut, "  Warning: failed to move #%d to backlog: %v\n", issue.Number, err)
						closeFailures.add(fmt.Sprintf("move #%d to backlog", issue.Number), err)
						moved = false
					} else {
						wrote = true
					}
				}

				// Clear the Branch fields, after the status: an issue with no
				// sub-issue link is found by them alone, so it keeps them if that
				// write failed.
				if moved || known[issue.ID] {
					for _, name := range branchClears[issue.ID] {
						if err := client.SetProjectItemField(proj.ID, itemID, name, ""); err != nil {
							_, _ = fmt.Fprintf(errOut, "  Warning: failed to clear branch field for #%d: %v\n", issue.Number, err)
							closeFailures.add(fmt.Sprintf("clear branch field for #%d", issue.Number), err)
							moved = false
							break
						}
						wrote = true
					}
				}

				if moved {
					movedCount++
					_, _ = fmt.Fprintf(w, "  #%d - %s\n", issue.Number, issue.Title)
				} else if wrote {
					partlyMoved++
				}
			}
			_, _ = fmt.Fprintln(w)
		}
	} else if !opts.yes {
		return fmt.Errorf("use --yes to confirm branch close")
	}

	// Remove 'assigned' label from all open branch issues. The removal succeeds
	// whether or not an issue has the label, so the issues that do are read
	// first: only those are named as changed if a later step fails (#1133).
	// assigned stays nil when they cannot be read.
	var assigned map[string]bool
	if len(incompleteIssues) > 0 {
		if labeled, err := client.GetOpenIssuesByLabel(owner, repo, "assigned"); err == nil {
			assigned = make(map[string]bool, len(labeled))
			for _, issue := range labeled {
				assigned[issue.ID] = true
			}
		}
	}
	for _, issue := range incompleteIssues {
		if err := client.RemoveLabelFromIssue(owner, repo, issue.ID, "assigned"); err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to remove 'assigned' label from #%d: %v\n", issue.Number, err)
			closeFailures.add(fmt.Sprintf("remove 'assigned' label from #%d", issue.Number), err)
		} else if assigned == nil {
			maybeUnlabeled++
		} else if assigned[issue.ID] {
			unlabeledCount++
		}
	}

	// Create git tag if requested
	if opts.tag {
		tagMessage := fmt.Sprintf("Release %s", tagName)
		err = client.GitTag(tagName, tagMessage)
		if err != nil {
			// A refused tag name is quoted in the error as it was received.
			cause := errors.New(stripControlChars(err.Error()))
			return stopped(fmt.Errorf("failed to create git tag: %s", cause), "create git tag", cause)
		}
		tag = stripControlChars(tagName)
	}

	// Close the tracker issue
	err = client.CloseIssue(targetBranch.ID, "")
	if err != nil {
		return stopped(fmt.Errorf("failed to close tracker issue: %w", err),
			fmt.Sprintf("close tracker issue #%d", targetBranch.Number), err)
	}

	// Output confirmation
	_, _ = fmt.Fprintf(w, "✓ Branch closed: %s\n", releaseVersion)
	if len(issuesToMove) > 0 {
		// An issue counts as moved only if every field was written, so the
		// Branch field was cleared when there is one and any moved.
		cleared := ""
		if len(branchFields.names) > 0 && movedCount > 0 {
			cleared = " (Branch cleared)"
		}
		_, _ = fmt.Fprintf(w, "✓ %d issue(s) moved to backlog%s\n", movedCount, cleared)
	}
	if opts.tag {
		_, _ = fmt.Fprintf(w, "✓ Tag created: %s\n", tagName)
	}

	return closeFailures.err(fmt.Sprintf("closed branch %s", stripControlChars(releaseVersion)))
}

// issueBranchFields is what close and remove need to tell which branch an
// issue is on.
type issueBranchFields struct {
	names  []string // the project's fields that can hold an issue's branch
	mapped string   // the field the config maps, or ""
	absent string   // a custom mapped field the project lacks, or ""
	// ordered says no custom field is mapped: names are then in the order list
	// and view read them, and the first that holds a value is the issue's branch.
	ordered bool
	// issueField says one of names may show an organization issue field, which
	// GetProjectItemFieldValue reads as empty, so issueValues has to be read.
	issueField  bool
	issueValues map[string][]api.FieldValue // each issue's field values by issue ID
}

// readIssueBranchFields resolves the project's Branch fields and reads what
// check needs about issues.
func readIssueBranchFields(client branchClient, cfg *config.Config, projectID string, issues []api.Issue) (issueBranchFields, error) {
	found, err := resolveIssueBranchFields(client, cfg, projectID)
	if err != nil {
		return found, err
	}
	return found, found.readValues(client, projectID, issues)
}

// resolveIssueBranchFields finds the Branch fields of the project. With a
// custom mapped field they are that one, which move and create write, and the
// board's Branch or legacy Release, which can still hold a value written before
// the mapping (#1163). Otherwise they are Branch and Release, as list and view
// read them (#1170). A field the project lacks holds nothing and cannot be
// written, so it is left out.
func resolveIssueBranchFields(client branchClient, cfg *config.Config, projectID string) (issueBranchFields, error) {
	var found issueBranchFields
	fields, err := client.GetProjectFields(projectID)
	if err != nil {
		return found, fmt.Errorf("failed to get project fields: %w", err)
	}
	add := func(name string) bool {
		i := slices.IndexFunc(fields, func(f api.ProjectField) bool { return f.Name == name })
		if i < 0 || slices.Contains(found.names, name) {
			return false
		}
		found.names = append(found.names, name)
		// An unclassified or cached field does not say whether it is an issue field.
		f := fields[i]
		found.issueField = found.issueField || f.IssueField != nil || f.Unclassified || f.FromCache
		return true
	}
	// Resolved against the board as `move --branch` resolves it: field reads and
	// writes match names exactly, and the default mapping stands for Release on
	// a board that has no Branch.
	written := resolveConfiguredBranchFieldName(cfg, fields)
	custom := customBranchMapping(cfg)
	found.ordered = custom == ""
	if found.ordered {
		// Spelled as the board spells them: list and view ignore case.
		for _, name := range []string{BranchFieldName, LegacyReleaseFieldName} {
			if field := findProjectField(fields, name); field != nil {
				add(field.Name)
			}
		}
	} else if !add(written) {
		found.absent = custom
	}
	if cfg.GetFieldNameOr("branch", "") != "" && slices.Contains(found.names, written) {
		found.mapped = written
	}
	if !found.ordered {
		add(ResolveBranchFieldName(fields))
	}
	return found, nil
}

// searchFields returns the fields close searches for issues that are not
// sub-issues, which are those list and view read: with a custom mapped field
// that one alone, so a value left in another field, as `move --backlog` leaves
// one, does not put an issue on a branch, and none if the project lacks it.
func (f issueBranchFields) searchFields() []string {
	switch {
	case f.ordered:
		return f.names
	case f.absent != "" || len(f.names) == 0:
		return nil
	}
	return f.names[:1]
}

// warnAbsent says that a custom mapped field the project lacks was left out:
// move and create refuse to write one (#1162).
func (f issueBranchFields) warnAbsent(w io.Writer) {
	if f.absent != "" {
		_, _ = fmt.Fprintf(w, "Warning: no field named %q in the project; it was not read or cleared\n", f.absent)
	}
}

// readValues reads the issues' field values when a Branch field may be an
// organization issue field.
func (f *issueBranchFields) readValues(client branchClient, projectID string, issues []api.Issue) error {
	if !f.issueField {
		return nil
	}
	refs := make([]api.IssueRef, len(issues))
	for i, issue := range issues {
		refs[i] = api.IssueRef{Owner: issue.Repository.Owner, Repo: issue.Repository.Name, Number: issue.Number}
	}
	items, err := client.GetProjectItemsByIssues(projectID, refs)
	if err != nil {
		return fmt.Errorf("failed to read the Branch field values: %w", err)
	}
	f.issueValues = make(map[string][]api.FieldValue, len(items))
	for _, item := range items {
		if item.Issue != nil {
			f.issueValues[item.Issue.ID] = item.FieldValues
		}
	}
	return nil
}

// check reads the issue's Branch fields. other is the value naming a branch
// other than branch, if one does; when f.ordered, only the first value counts,
// and a later one is a leftover. Otherwise named says whether a field names
// branch, and clears are the fields to clear: the mapped one, and any other
// that holds a value, a leftover included so that it does not resurface. An unmapped field that reads as empty is not written,
// since a date field reads so whatever it holds. Case is ignored, as
// `list --branch` ignores it. foundBy is a field already known to name branch,
// or "".
func (f issueBranchFields) check(client branchClient, projectID, itemID, issueID, branch, foundBy string) (other string, clears []string, named bool, err error) {
	for _, name := range f.names {
		if name == foundBy {
			clears = append(clears, name)
			named = true
			continue
		}
		value, _, err := client.GetProjectItemFieldValue(projectID, itemID, name)
		if err != nil {
			return "", nil, false, err
		}
		if value == "" && f.issueValues != nil {
			values, ok := f.issueValues[issueID]
			if !ok {
				return "", nil, false, errors.New("the project item was not returned, so an organization issue field cannot be read")
			}
			value = getFieldValueFromSlice(values, name)
		}
		leftover := f.ordered && named // an earlier field already holds branch
		if value != "" && !leftover && !strings.EqualFold(value, branch) {
			return value, nil, false, nil
		}
		named = named || value != ""
		if name == f.mapped || value != "" {
			clears = append(clears, name)
		}
	}
	return "", clears, named, nil
}

// findIssuesByBranchField returns the project's issues in owner/repo whose
// first value among fieldNames is branch, leaving out the issue IDs in known,
// and by issue ID the field that holds it. Values are compared without regard to
// case, as `list --branch` compares them.
func findIssuesByBranchField(client branchClient, projectID string, fieldNames []string, owner, repo, branch string, known map[string]bool) ([]api.Issue, map[string]string, error) {
	// An unset field reads as "", which must never count as a branch.
	if branch == "" || len(fieldNames) == 0 {
		return nil, nil, nil
	}
	items, err := client.GetProjectItemsMinimal(projectID, nil)
	if err != nil {
		return nil, nil, err
	}

	var found []api.Issue
	var refs []api.IssueRef
	foundBy := map[string]string{}
	for _, item := range items {
		// The board can hold other repositories, whose branches share names.
		if known[item.IssueID] || !strings.EqualFold(item.Repository, owner+"/"+repo) {
			continue
		}
		i := slices.IndexFunc(fieldNames, func(name string) bool {
			return getFieldValueFromSlice(item.FieldValues, name) != ""
		})
		if i < 0 || !strings.EqualFold(getFieldValueFromSlice(item.FieldValues, fieldNames[i]), branch) {
			continue
		}
		foundBy[item.IssueID] = fieldNames[i]
		found = append(found, api.Issue{
			ID:         item.IssueID,
			Number:     item.IssueNumber,
			State:      item.IssueState,
			Repository: api.Repository{Owner: owner, Name: repo},
		})
		refs = append(refs, api.IssueRef{Owner: owner, Repo: repo, Number: item.IssueNumber})
	}
	if len(refs) == 0 {
		return nil, nil, nil
	}

	// The minimal items carry no title.
	detailed, err := client.GetProjectItemsByIssues(projectID, refs)
	if err != nil {
		return nil, nil, err
	}
	titles := make(map[string]string, len(detailed))
	for _, item := range detailed {
		if item.Issue != nil {
			titles[item.Issue.ID] = item.Issue.Title
		}
	}
	for i := range found {
		found[i].Title = titles[found[i].ID]
	}
	return found, foundBy, nil
}

// newBranchReopenCommand creates the release reopen subcommand
func newBranchReopenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reopen <branch-name>",
		Short: "Reopen a closed branch",
		Long: `Reopens a previously closed branch tracker issue.

Use this to continue work on a branch after it has been closed.
The branch name must be specified explicitly.

Examples:
  gh pmu branch reopen release/v2.0.0
  gh pmu branch reopen patch/v1.9.1`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			branchName := args[0]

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

			client, err := api.NewClient()
			if err != nil {
				return err
			}
			return runBranchReopenWithDeps(cmd, branchName, cfg, client)
		},
	}

	return cmd
}

func runBranchReopenWithDeps(cmd *cobra.Command, branchName string, cfg *config.Config, client branchClient) error {
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	// Get closed branch issues
	issues, err := client.GetClosedIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get closed branch issues: %w", err)
	}

	// Find the specified branch by name (supports both "Branch: " and "Release: " formats)
	var targetBranch *api.Issue
	expectedTitleNew := fmt.Sprintf("Branch: %s", branchName)
	expectedTitleLegacy := fmt.Sprintf("Release: %s", branchName)
	for i := range issues {
		title := issues[i].Title
		if title == expectedTitleNew || strings.HasPrefix(title, expectedTitleNew+" (") ||
			title == expectedTitleLegacy || strings.HasPrefix(title, expectedTitleLegacy+" (") {
			targetBranch = &issues[i]
			break
		}
	}

	if targetBranch == nil {
		return fmt.Errorf("closed branch not found: %s", branchName)
	}

	// Reopen the tracker issue
	err = client.ReopenIssue(targetBranch.ID)
	if err != nil {
		return fmt.Errorf("failed to reopen tracker issue: %w", err)
	}

	branchVersion := extractBranchVersion(targetBranch.Title)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Reopened branch %s (tracker #%d)\n", stripControlChars(branchVersion), targetBranch.Number)

	return nil
}

// extractBranchCodename extracts the codename from a release title
// e.g., "Release: v1.2.0 (Phoenix)" -> "Phoenix", "Release: v1.2.0" -> ""
func extractBranchCodename(title string) string {
	start := strings.Index(title, "(")
	end := strings.Index(title, ")")
	if start > 0 && end > start {
		return title[start+1 : end]
	}
	return ""
}

// runBranchListWithDeps is the testable entry point for branch list
// It receives all dependencies as parameters for easy mocking in tests
func runBranchListWithDeps(cmd *cobra.Command, opts *branchListOptions, cfg *config.Config, client branchClient) error {
	var branches []branchInfo

	// Fetch from API
	owner, repo, err := parseOwnerRepo(cfg)
	if err != nil {
		return err
	}

	openIssues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get open branches: %w", err)
	}

	closedIssues, err := client.GetClosedIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return fmt.Errorf("failed to get closed branches: %w", err)
	}

	// Combine and filter for branch trackers (supports both "Branch: " and "Release: " formats)
	for _, issue := range openIssues {
		if isBranchTracker(issue.Title) {
			branches = append(branches, extractBranchInfo(issue, "Active"))
		}
	}
	for _, issue := range closedIssues {
		if isBranchTracker(issue.Title) {
			branches = append(branches, extractBranchInfo(issue, "Closed"))
		}
	}

	if len(branches) == 0 {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "No branches found\n")
		return nil
	}

	// Sort by version descending
	sortBranchesByVersionDesc(branches)

	// Display table
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-12s %-15s %-10s %-10s\n", "VERSION", "CODENAME", "TRACKER", "STATUS")
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-12s %-15s %-10s %-10s\n", "-------", "--------", "-------", "------")
	for _, b := range branches {
		// Stripped before padding, so the columns keep their width.
		codenameDisplay := stripControlChars(b.codename)
		if codenameDisplay == "" {
			codenameDisplay = "-"
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-12s %-15s #%-9d %-10s\n", stripControlChars(b.version), codenameDisplay, b.trackerNum, b.status)
	}

	return nil
}

// branchInfo holds parsed release information
type branchInfo struct {
	version    string
	codename   string
	trackerNum int
	status     string
}

// extractBranchInfo extracts release information from an issue
func extractBranchInfo(issue api.Issue, status string) branchInfo {
	version := extractBranchVersion(issue.Title)
	codename := extractBranchCodename(issue.Title)
	return branchInfo{
		version:    version,
		codename:   codename,
		trackerNum: issue.Number,
		status:     status,
	}
}

// sortBranchesByVersionDesc sorts releases by version in descending order
func sortBranchesByVersionDesc(releases []branchInfo) {
	sort.Slice(releases, func(i, j int) bool {
		return compareVersions(releases[i].version, releases[j].version) > 0
	})
}

// branchActiveEntry represents an active branch for config storage
type branchActiveEntry struct {
	Version      string `yaml:"version"`
	TrackerIssue int    `yaml:"tracker_issue"`
	Started      string `yaml:"started"`
	Track        string `yaml:"track"`
}

// parseBranchTitle parses a branch tracker title into version and track
// Supports both "Branch: " and "Release: " (legacy) prefixes
// Examples:
//
//	"Branch: v1.2.0" -> version="1.2.0", track="stable"
//	"Release: v1.2.0 (Phoenix)" -> version="1.2.0", track="stable"
//	"Branch: patch/1.1.1" -> version="1.1.1", track="patch"
//	"Release: beta/2.0.0" -> version="2.0.0", track="beta"
func parseBranchTitle(title string) (version, track string) {
	// Remove "Branch: " or "Release: " prefix
	remainder := strings.TrimPrefix(title, "Branch: ")
	remainder = strings.TrimPrefix(remainder, "Release: ")

	// Remove codename suffix if present (e.g., " (Phoenix)")
	if idx := strings.Index(remainder, " ("); idx != -1 {
		remainder = remainder[:idx]
	}

	// Check for track prefix (e.g., "patch/", "beta/")
	if strings.Contains(remainder, "/") {
		parts := strings.SplitN(remainder, "/", 2)
		track = parts[0]
		version = strings.TrimPrefix(parts[1], "v")
	} else {
		// Default track is "stable", version starts with v
		track = "stable"
		version = strings.TrimPrefix(remainder, "v")
	}

	return version, track
}

// SyncActiveBranches queries open branch issues and returns active branch entries
func SyncActiveBranches(client branchClient, owner, repo string) ([]branchActiveEntry, error) {
	issues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return nil, fmt.Errorf("failed to get branch issues: %w", err)
	}

	var entries []branchActiveEntry
	for _, issue := range issues {
		if !isBranchTracker(issue.Title) {
			continue
		}

		version, track := parseBranchTitle(issue.Title)
		entries = append(entries, branchActiveEntry{
			Version:      version,
			TrackerIssue: issue.Number,
			Started:      "",
			Track:        track,
		})
	}

	return entries, nil
}

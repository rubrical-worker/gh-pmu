package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

type moveOptions struct {
	status    string
	priority  string
	branch    string // branch field (formerly release)
	backlog   bool
	recursive bool
	depth     int
	dryRun    bool
	force     bool     // bypass checkbox validation
	yes       bool     // skip confirmation
	repo      string   // repository override (owner/repo format)
	clear     []string // project fields to unset (#995)
}

// moveClient defines the interface for API methods used by move functions.
// This allows for easier testing with mock implementations.
type moveClient interface {
	GetIssue(owner, repo string, number int) (*api.Issue, error)
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error)
	GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error)
	GetSubIssues(owner, repo string, number int) ([]api.SubIssue, error)
	GetSubIssuesBatch(owner, repo string, numbers []int) (map[int][]api.SubIssue, error)
	SetProjectItemField(projectID, itemID, fieldName, value string) error
	SetProjectItemFieldWithFields(projectID, itemID, fieldName, value string, fields []api.ProjectField) error
	BatchUpdateProjectItemFields(projectID string, updates []api.FieldUpdate, fields []api.ProjectField) ([]api.BatchUpdateResult, error)
	ClearProjectItemField(projectID, itemID, fieldName string, fields []api.ProjectField) error
	GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error)
	AddLabelToIssue(owner, repo, issueID, labelName string) error
	RemoveLabelFromIssue(owner, repo, issueID, labelName string) error
}

func newMoveCommand() *cobra.Command {
	opts := &moveOptions{
		depth: 10, // default max depth
	}

	cmd := &cobra.Command{
		Use:   "move <issue-number> [issue-number...]",
		Short: "Update project fields for multiple issues at once",
		Long: `Update project field values for one or more issues.

Changes the status, priority, or other project fields for issues
that are already in the configured project.

Field values are resolved through config aliases, so you can use
shorthand values like "in_progress" which will be mapped to "In Progress".

Use --clear to unset a project field, such as status. It takes a config
field alias, a project field name, or "branch". A field the call also sets
(for example --clear status with --status) is refused; run the two as
separate calls. A field the project shows from an organization issue
field cannot be cleared here.

Use --recursive to update all sub-issues as well. This will traverse
the issue tree and apply the same changes to all descendants.`,
		Example: `  # Move a single issue to "In Progress"
  gh pmu move 42 --status in_progress

  # Move multiple issues at once
  gh pmu move 42 43 44 --status done

  # Set both status and priority
  gh pmu move 42 --status done --priority p1

  # Add issue to the current active branch
  gh pmu move 42 --branch current

  # Add issue to a specific branch
  gh pmu move 42 --branch release/v1.2.0

  # Return an issue to backlog (clears branch field)
  gh pmu move 42 --backlog

  # Clear a field, such as Status, leaving it unset
  gh pmu move 42 --clear status

  # Clear fields on several issues (repeat --clear or comma-separate names)
  gh pmu move 42 43 --clear status,priority --yes

  # Preview a clear without applying it
  gh pmu move 42 --clear status --dry-run

  # Recursively update an epic and all its sub-issues
  gh pmu move 10 --status in_progress --recursive

  # Preview recursive changes without applying (dry-run)
  gh pmu move 10 --status done --recursive --dry-run

  # Recursively update, skip confirmation prompt
  gh pmu move 10 --status backlog --recursive --yes

  # Limit recursion depth (default is 10)
  gh pmu move 10 --status in_progress --recursive --depth 2

  # Specify repository explicitly
  gh pmu move 42 --status done --repo owner/repo`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMove(cmd, args, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.status, "status", "s", "", "Set project status field")
	cmd.Flags().StringVarP(&opts.priority, "priority", "p", "", "Set project priority field")
	cmd.Flags().StringVarP(&opts.branch, "branch", "b", "", "Set branch field (use 'current' for active branch)")
	cmd.Flags().BoolVar(&opts.backlog, "backlog", false, "Clear branch field (return to backlog)")
	cmd.Flags().BoolVarP(&opts.recursive, "recursive", "r", false, "Apply changes to all sub-issues recursively")
	cmd.Flags().IntVar(&opts.depth, "depth", 10, "Maximum depth for recursive operations")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Show what would be changed without making changes")
	cmd.Flags().BoolVarP(&opts.force, "force", "f", false, "Bypass checkbox validation (still requires body and branch)")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "Skip confirmation prompts (for --recursive)")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Repository for the issue (owner/repo format)")
	cmd.Flags().StringSliceVar(&opts.clear, "clear", nil, "Clear a project field, such as status (repeatable or comma-separated)")

	return cmd
}

// issueInfo holds information about an issue to be updated
type issueInfo struct {
	Owner       string
	Repo        string
	Number      int
	Title       string
	Body        string
	IssueID     string // GitHub node ID for label operations
	State       string // Issue state (OPEN, CLOSED)
	ItemID      string
	Depth       int
	FieldValues []api.FieldValue
}

// validateMoveFlags checks the flag combination before any configuration or
// API work.
func validateMoveFlags(opts *moveOptions) error {
	// Validate at least one flag is provided
	if opts.status == "" && opts.priority == "" && opts.branch == "" && !opts.backlog && len(opts.clear) == 0 {
		return fmt.Errorf("at least one of --status, --priority, --branch, --backlog, or --clear is required")
	}

	// Validate --backlog cannot be combined with --branch
	if opts.backlog && opts.branch != "" {
		return fmt.Errorf("--backlog cannot be combined with --branch")
	}

	return nil
}

func runMove(cmd *cobra.Command, args []string, opts *moveOptions) error {
	if err := validateMoveFlags(opts); err != nil {
		return err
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

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runMoveWithDeps(cmd, args, opts, cfg, client)
}

// runMoveWithDeps is the testable implementation of runMove. It runs the move
// as phases: resolve the targets, plan the changes, validate, preview, execute.
func runMoveWithDeps(cmd *cobra.Command, args []string, opts *moveOptions, cfg *config.Config, client moveClient) error {
	// Every step the move could not complete — an argument it could not
	// resolve, a sub-issue tree it could not list (#938), a field or label it
	// could not set — is recorded here while the rest of the move goes ahead,
	// and returned at the end: a partial success when some issues moved, a
	// failure when none did (#980).
	var moveFailures partialFailures

	project, issuesToUpdate, err := resolveMoveTargets(args, opts, cfg, client, &moveFailures)
	if err != nil {
		return err
	}

	plan, err := planMoveChanges(opts, cfg, client, project.ID, issuesToUpdate)
	if err != nil {
		return err
	}

	// Titles, field names and option names are text from GitHub or
	// .gh-pmu.json, and move adds no control sequences of its own (#1116).
	w := io.Writer(controlStripper{cmd.OutOrStdout()})
	validation, err := validateMove(w, opts, cfg, client, issuesToUpdate, plan)
	if err != nil {
		return err
	}

	multiIssueMode := len(args) > 1 || opts.recursive
	if multiIssueMode || opts.dryRun {
		proceed, err := previewMove(w, opts, issuesToUpdate, plan, validation)
		if err != nil {
			return err
		}
		if !proceed {
			// A dry run stops here. An argument or sub-issue tree it could not
			// resolve is missing from the preview, so it still fails (#1133).
			return moveFailures.err(fmt.Sprintf("previewed %d issue(s)", len(issuesToUpdate)))
		}
	}

	return executeMove(w, cfg, client, project.ID, issuesToUpdate, plan, validation, multiIssueMode, &moveFailures)
}

// moveItemIndex looks up the project item, field values and issue data of an
// issue by its "owner/repo#number" key.
type moveItemIndex struct {
	ids    map[string]string
	fields map[string][]api.FieldValue
	data   map[string]*api.Issue
}

func newMoveItemIndex() *moveItemIndex {
	return &moveItemIndex{
		ids:    make(map[string]string),
		fields: make(map[string][]api.FieldValue),
		data:   make(map[string]*api.Issue),
	}
}

// moveItemKey is the key moveItemIndex files an issue under.
func moveItemKey(owner, repo string, number int) string {
	return fmt.Sprintf("%s/%s#%d", owner, repo, number)
}

// add files every project item that carries an issue.
func (x *moveItemIndex) add(items []api.ProjectItem) {
	for _, item := range items {
		if item.Issue != nil {
			key := moveItemKey(item.Issue.Repository.Owner, item.Issue.Repository.Name, item.Issue.Number)
			x.ids[key] = item.ID
			x.fields[key] = item.FieldValues
			x.data[key] = item.Issue
		}
	}
}

// resolveMoveTargets is the first phase of a move: it resolves the project and
// every issue the arguments name, with their sub-issues under --recursive.
// An argument or sub-issue tree it cannot resolve is reported and recorded in
// failures while the rest are returned; it fails only when the project or its
// items cannot be read, or when no issue is left to update.
func resolveMoveTargets(args []string, opts *moveOptions, cfg *config.Config, client moveClient, failures *partialFailures) (*api.Project, []issueInfo, error) {
	defaultOwner, defaultRepo, err := moveDefaultRepo(opts, cfg)
	if err != nil {
		return nil, nil, err
	}

	// Parsed before the first request: with no valid reference there is
	// nothing to read, and what is wrong with the arguments is the answer
	// (#1134).
	issueRefs, collectionErrors := parseMoveArgs(args, defaultOwner, defaultRepo, failures)
	if len(issueRefs) == 0 {
		printMoveErrors(collectionErrors)
		return nil, nil, fmt.Errorf("no valid issues to update: %w", failures.first)
	}

	// Get project (once for all issues)
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get project: %w", err)
	}

	items, err := fetchMoveItems(client, project.ID, issueRefs)
	if err != nil {
		return nil, nil, err
	}
	index := newMoveItemIndex()
	index.add(items)

	// Collect all issues to update from all args
	var issuesToUpdate []issueInfo
	for _, ref := range issueRefs {
		owner, repo, number := ref.Owner, ref.Repo, ref.Number

		rootKey := moveItemKey(owner, repo, number)
		rootItemID, inProject := index.ids[rootKey]
		if !inProject {
			collectionErrors = append(collectionErrors, fmt.Sprintf("#%d: not in project", number))
			failures.add(fmt.Sprintf("move #%d", number), fmt.Errorf("not in project"))
			continue
		}

		// Use issue data from project items (batch-fetched) instead of individual API call
		issueData, hasData := index.data[rootKey]
		if !hasData {
			// Fallback to API call if somehow not in map (shouldn't happen for items in project)
			issue, err := client.GetIssue(owner, repo, number)
			if err != nil {
				collectionErrors = append(collectionErrors, fmt.Sprintf("#%d: %v", number, err))
				failures.add(fmt.Sprintf("move #%d", number), err)
				continue
			}
			issueData = issue
		}

		issuesToUpdate = append(issuesToUpdate, issueInfo{
			Owner:       owner,
			Repo:        repo,
			Number:      number,
			Title:       issueData.Title,
			Body:        issueData.Body,
			IssueID:     issueData.ID,
			State:       issueData.State,
			ItemID:      rootItemID,
			Depth:       0,
			FieldValues: index.fields[rootKey],
		})

		if opts.recursive {
			issuesToUpdate = append(issuesToUpdate, collectMoveSubIssues(client, project.ID, ref, index, opts.depth, failures)...)
		}
	}

	printMoveErrors(collectionErrors)

	if len(issuesToUpdate) == 0 {
		return nil, nil, fmt.Errorf("no valid issues to update")
	}
	return project, issuesToUpdate, nil
}

// printMoveErrors reports the arguments and issues a move could not take up.
func printMoveErrors(messages []string) {
	for _, msg := range messages {
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Error: %s\n", msg)
	}
}

// moveDefaultRepo determines the default repository (--repo flag takes
// precedence over config). move tolerates empty defaults because issue args
// may be fully qualified (owner/repo#N), so a malformed config repo is skipped
// rather than fatal — but an explicit --repo is validated with uniform
// empty-component rejection.
func moveDefaultRepo(opts *moveOptions, cfg *config.Config) (string, string, error) {
	if opts.repo != "" {
		return splitOwnerRepo(opts.repo, "--repo")
	}
	if len(cfg.Repositories) > 0 {
		if o, r, cErr := splitOwnerRepo(cfg.Repositories[0], "configured repository"); cErr == nil {
			return o, r, nil
		}
	}
	return "", "", nil
}

// parseMoveArgs pre-parses the arguments into issue references. An argument
// that does not parse, or names no repository when there is no default, is
// recorded in failures and returned as an error message to print.
func parseMoveArgs(args []string, defaultOwner, defaultRepo string, failures *partialFailures) ([]api.IssueRef, []string) {
	var issueRefs []api.IssueRef
	var parseErrors []string
	for _, arg := range args {
		owner, repo, number, err := parseIssueReference(arg)
		if err != nil {
			parseErrors = append(parseErrors, fmt.Sprintf("#%s: %v", arg, err))
			failures.add(fmt.Sprintf("parse %q", arg), err)
			continue
		}
		if owner == "" || repo == "" {
			if defaultOwner == "" || defaultRepo == "" {
				parseErrors = append(parseErrors, fmt.Sprintf("#%d: no repository specified", number))
				failures.add(fmt.Sprintf("move #%d", number), fmt.Errorf("no repository specified"))
				continue
			}
			owner = defaultOwner
			repo = defaultRepo
		}
		issueRefs = append(issueRefs, api.IssueRef{Owner: owner, Repo: repo, Number: number})
	}
	return issueRefs, parseErrors
}

// fetchMoveItems gets the project items of the referenced issues with a
// targeted query, falling back to a full fetch when that query fails.
func fetchMoveItems(client moveClient, projectID string, issueRefs []api.IssueRef) ([]api.ProjectItem, error) {
	if items, err := client.GetProjectItemsByIssues(projectID, issueRefs); err == nil {
		return items, nil
	}
	items, err := client.GetProjectItems(projectID, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get project items: %w", err)
	}
	return items, nil
}

// collectMoveSubIssues collects the sub-issue tree under root and fills in
// project data for the sub-issues the index does not hold yet. A tree or
// project query that fails is warned about and recorded in failures; the
// sub-issues that were listed are still returned.
func collectMoveSubIssues(client moveClient, projectID string, root api.IssueRef, index *moveItemIndex, maxDepth int, failures *partialFailures) []issueInfo {
	// Collect sub-issue tree (maps may be partially populated from root query)
	subIssues, err := collectSubIssuesRecursive(client, root.Owner, root.Repo, root.Number, index.ids, index.fields, index.data, 1, maxDepth)
	if err != nil {
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to collect sub-issues for #%d: %v\n", root.Number, err)
		failures.add(fmt.Sprintf("move sub-issues of #%d", root.Number), err)
	}

	// Enrich sub-issues not yet in the maps with targeted project item query
	var missingRefs []api.IssueRef
	for _, sub := range subIssues {
		if _, exists := index.ids[moveItemKey(sub.Owner, sub.Repo, sub.Number)]; !exists {
			missingRefs = append(missingRefs, api.IssueRef{Owner: sub.Owner, Repo: sub.Repo, Number: sub.Number})
		}
	}
	if len(missingRefs) == 0 {
		return subIssues
	}

	subItems, serr := client.GetProjectItemsByIssues(projectID, missingRefs)
	if serr != nil {
		// Swallowing this made the affected sub-issues look like they
		// were "(not in project, will skip)". Surface the real cause.
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to enrich %d sub-issue(s) with project data; they may be misreported as not in project: %v\n", len(missingRefs), serr)
		failures.add(fmt.Sprintf("move %d sub-issue(s) of #%d", len(missingRefs), root.Number), serr)
		return subIssues
	}
	index.add(subItems)

	// Re-populate sub-issue item IDs from enriched maps
	for i := range subIssues {
		subKey := moveItemKey(subIssues[i].Owner, subIssues[i].Repo, subIssues[i].Number)
		subIssues[i].ItemID = index.ids[subKey]
		subIssues[i].FieldValues = index.fields[subKey]
		if data, ok := index.data[subKey]; ok {
			subIssues[i].Body = data.Body
			subIssues[i].IssueID = data.ID
			subIssues[i].State = data.State
		}
	}
	return subIssues
}

// movePlan is what a move will change, resolved before anything is shown or
// written.
type movePlan struct {
	statusValue        string
	priorityValue      string
	releaseValue       string // branch field value to set
	clearRelease       bool   // --backlog: clear the branch field
	changeDescriptions []string

	// The board fields --status and --priority write, as the config maps them
	// (#1027). Resolved once, so the batch updates, the sequential fallback and
	// the --clear conflict check all name the same fields.
	statusFieldName   string
	priorityFieldName string

	// Project fields are fetched once for the whole move. --clear needs them
	// before any change is shown or made, to resolve and vet each field (#995),
	// and so do --branch and --backlog under a fields.branch mapping (#1162);
	// otherwise executeMove fetches them.
	projectFields []api.ProjectField
	fieldsFetched bool
	clearFields   []string // resolved project field names to clear
}

// planMoveChanges is the second phase of a move: it resolves the flags into
// the values to set and the fields to clear, and refuses an invalid value, a
// missing active branch or a conflicting --clear before anything changes.
func planMoveChanges(opts *moveOptions, cfg *config.Config, client moveClient, projectID string, issuesToUpdate []issueInfo) (*movePlan, error) {
	plan := &movePlan{}

	if opts.status != "" {
		if err := cfg.ValidateFieldValue("status", opts.status); err != nil {
			return nil, err
		}
		plan.statusValue = cfg.ResolveFieldValue("status", opts.status)
		plan.describe("Status -> %s", plan.statusValue)
	}
	if opts.priority != "" {
		if err := cfg.ValidateFieldValue("priority", opts.priority); err != nil {
			return nil, err
		}
		plan.priorityValue = cfg.ResolveFieldValue("priority", opts.priority)
		plan.describe("Priority -> %s", plan.priorityValue)
	}
	if opts.backlog {
		// --backlog clears branch field and sets status to Backlog (unless --status explicitly provided)
		plan.clearRelease = true
		plan.describe("Branch -> (cleared)")
		if opts.status == "" {
			plan.statusValue = cfg.ResolveFieldValue("status", "backlog")
			plan.describe("Status -> %s", plan.statusValue)
		}
	}
	if opts.branch != "" {
		plan.releaseValue = opts.branch
		if opts.branch == "current" {
			current, err := currentBranchForMove(client, issuesToUpdate[0])
			if err != nil {
				return nil, err
			}
			plan.releaseValue = current
		}
		// --branch current takes the value from the tracker issue's title.
		plan.describe("Branch -> %s", stripControlChars(plan.releaseValue))
	}

	plan.statusFieldName = cfg.GetFieldNameOr("status", "Status")
	plan.priorityFieldName = cfg.GetFieldNameOr("priority", "Priority")

	// A mapped branch field the board lacks is refused here: written later, it
	// would fail alone and leave the status changed without the branch (#1162).
	vetBranchField := (opts.branch != "" || opts.backlog) && cfg.GetFieldNameOr("branch", "") != ""
	if vetBranchField || len(opts.clear) > 0 {
		var err error
		plan.projectFields, err = client.GetProjectFields(projectID)
		if err != nil {
			return nil, fmt.Errorf("failed to get project fields: %w", err)
		}
		plan.fieldsFetched = true
	}
	if vetBranchField {
		name := resolveConfiguredBranchFieldName(cfg, plan.projectFields)
		if findProjectField(plan.projectFields, name) == nil {
			flag := "--branch"
			if opts.backlog {
				flag = "--backlog"
			}
			return nil, fmt.Errorf("%s: no field named %q in the project; nothing was changed", flag, name)
		}
	}

	if len(opts.clear) > 0 {
		var err error
		plan.clearFields, err = resolveClearFields(cfg, opts.clear, plan.projectFields)
		if err != nil {
			return nil, err
		}
		if err := checkClearConflicts(opts, plan.clearFields, resolveConfiguredBranchFieldName(cfg, plan.projectFields), plan.statusFieldName, plan.priorityFieldName); err != nil {
			return nil, err
		}
		for _, name := range plan.clearFields {
			plan.describe("%s -> (cleared)", name)
		}
	}

	return plan, nil
}

// describe adds one line to the changes the move reports.
func (p *movePlan) describe(format string, a ...interface{}) {
	p.changeDescriptions = append(p.changeDescriptions, fmt.Sprintf(format, a...))
}

// currentBranchForMove resolves --branch current to the active branch, read
// from the branch tracker in the first issue's repository. It refuses zero or
// several active trackers, and writes the same value create and list use.
func currentBranchForMove(client moveClient, first issueInfo) (string, error) {
	branchIssues, err := client.GetOpenIssuesByLabel(first.Owner, first.Repo, "branch")
	if err != nil {
		return "", fmt.Errorf("failed to get branch issues: %w", err)
	}
	tracker, err := resolveSingleActiveBranchTracker(branchIssues)
	if err != nil {
		return "", err
	}
	return trackerBranchValue(tracker.Title), nil
}

// moveValidation is the outcome of the IDPF checks on a move.
type moveValidation struct {
	errors        ValidationErrors
	forceWarnings []string
	gateWaivers   []string       // unchecked lines accepted via configured gate markers (#923)
	results       map[int]string // issue number -> validation status, for the dry-run display
}

// validateMove is the third phase of a move: it validates IDPF rules before
// making any changes (all-or-nothing). Outside a dry run it returns the
// validation errors, and reports --force bypasses and gate waivers to w; a dry
// run leaves all three to previewMove. A project that is not IDPF, or a move
// that sets no status, validates nothing.
func validateMove(w io.Writer, opts *moveOptions, cfg *config.Config, client moveClient, issuesToUpdate []issueInfo, plan *movePlan) (*moveValidation, error) {
	v := &moveValidation{results: make(map[int]string)}
	if !cfg.IsIDPF() || plan.statusValue == "" {
		return v, nil
	}

	// Discover active releases from GitHub
	var activeReleases []string
	if len(issuesToUpdate) > 0 {
		firstIssue := issuesToUpdate[0]
		// An empty list means "no branch trackers" and allows any branch,
		// so a failed fetch must not read as one: fail closed (#939).
		releaseIssues, err := client.GetOpenIssuesByLabel(firstIssue.Owner, firstIssue.Repo, "branch")
		if err != nil {
			return nil, fmt.Errorf("could not verify active branches; no issues were updated: %w", err)
		}
		activeReleases = discoverActiveReleases(releaseIssues)
	}

	branchFieldName := customBranchMapping(cfg)
	for _, info := range issuesToUpdate {
		if info.ItemID == "" {
			v.results[info.Number] = "skip"
			continue // Skip issues not in project
		}
		ctx := buildValidationContext(info.Number, info.Body, info.FieldValues, plan.statusFieldName, branchFieldName, activeReleases)
		if err := validateStatusTransition(cfg, ctx, plan.statusValue, plan.releaseValue, opts.force); err != nil {
			v.errors.Add(*err)
			v.results[info.Number] = err.Message
			continue
		}
		// Lines ending in a configured gate marker are unchecked by design:
		// reported as accepted, never counted as a --force bypass (#923).
		blocking, waived := partitionUncheckedItems(info.Body, cfg.CheckboxGateMarkers)
		if checksCheckboxes(workflowStatus(cfg, plan.statusValue)) && len(waived) > 0 {
			v.gateWaivers = append(v.gateWaivers, fmt.Sprintf("#%d: %d unchecked AC line(s) accepted as gates:\n    %s",
				info.Number, len(waived), strings.Join(trimItemPrefixes(waived), "\n    ")))
		}
		if opts.force && len(blocking) > 0 {
			// Track --force bypasses for warning
			v.forceWarnings = append(v.forceWarnings, fmt.Sprintf("#%d has %d unchecked checkbox(es)", info.Number, len(blocking)))
			v.results[info.Number] = "pass (--force)"
		} else {
			v.results[info.Number] = "pass"
		}
	}

	if opts.dryRun {
		return v, nil
	}

	// In non-dry-run mode, fail early on validation errors
	if v.errors.HasErrors() {
		return nil, &v.errors
	}
	// Warn when --force bypasses checkbox validation. forceWarnings is only
	// populated when opts.force is set, and --force is itself the explicit
	// confirmation to bypass (issue #778: --force implies --yes), so no
	// additional confirmation gate is required here.
	if len(v.forceWarnings) > 0 {
		_, _ = fmt.Fprintf(w, "Warning: --force bypasses checkbox validation:\n")
		for _, warning := range v.forceWarnings {
			_, _ = fmt.Fprintf(w, "  %s\n", warning)
		}
		_, _ = fmt.Fprintln(w)
	}
	// Report gate waivers so a pass is never silent about what it accepted.
	// A dry run reports them after its banner instead (#951).
	printGateWaivers(w, v.gateWaivers)
	return v, nil
}

// previewMove is the fourth phase of a move, run for a multi-issue move or a
// dry run: it lists the issues and the changes. A dry run adds the validation
// summary and stops there (proceed false, no error); otherwise the bulk update
// goes ahead only with --yes.
func previewMove(w io.Writer, opts *moveOptions, issuesToUpdate []issueInfo, plan *movePlan, validation *moveValidation) (proceed bool, err error) {
	if opts.dryRun {
		_, _ = fmt.Fprintln(w, "Dry run - no changes will be made")
		_, _ = fmt.Fprintln(w)
		printGateWaivers(w, validation.gateWaivers)
	}

	_, _ = fmt.Fprintf(w, "Issues to update (%d):\n", len(issuesToUpdate))
	for _, info := range issuesToUpdate {
		indent := strings.Repeat("  ", info.Depth)
		status := validation.results[info.Number]
		title := stripControlChars(info.Title)
		if info.ItemID == "" {
			_, _ = fmt.Fprintf(w, "%s* #%d - %s (not in project, will skip)\n", indent, info.Number, title)
		} else if opts.dryRun && status != "" && status != "pass" && status != "pass (--force)" && status != "skip" {
			// Show validation failure in dry-run mode
			_, _ = fmt.Fprintf(w, "%s* #%d - %s [FAIL: %s]\n", indent, info.Number, title, status)
		} else if opts.dryRun && status == "pass (--force)" {
			_, _ = fmt.Fprintf(w, "%s* #%d - %s [PASS with --force]\n", indent, info.Number, title)
		} else {
			_, _ = fmt.Fprintf(w, "%s* #%d - %s\n", indent, info.Number, title)
		}
	}

	_, _ = fmt.Fprintln(w, "\nChanges to apply:")
	for _, desc := range plan.changeDescriptions {
		_, _ = fmt.Fprintf(w, "  * %s\n", desc)
	}

	if opts.dryRun {
		// Show validation summary in dry-run mode
		if validation.errors.HasErrors() {
			_, _ = fmt.Fprintln(w)
			_, _ = fmt.Fprintln(w, "Validation would FAIL:")
			for _, e := range validation.errors.Errors {
				_, _ = fmt.Fprintf(w, "  - Issue #%d: %s\n", e.IssueNumber, e.Message)
			}
			_, _ = fmt.Fprintln(w, "\nFix all issues or use --force to bypass.")
		} else {
			_, _ = fmt.Fprintln(w, "\nValidation: PASS")
		}
		return false, nil
	}

	if !opts.yes {
		return false, fmt.Errorf("use --yes to confirm bulk update of %d issues", len(issuesToUpdate))
	}
	_, _ = fmt.Fprintln(w)
	return true, nil
}

// moveStep is one field write of a move. The steps are the single table both
// the batch update and the sequential fallback are driven from, so the two
// always write the same fields in the same order.
type moveStep struct {
	step  string // what the write does, as failures name it: "set status"
	field string // project field written
	value string // value to set; empty clears the field
}

// moveFieldSteps lists the field writes the plan asks for, in the order they
// are applied to each issue.
func moveFieldSteps(plan *movePlan, branchFieldName string) []moveStep {
	var steps []moveStep
	if plan.statusValue != "" {
		steps = append(steps, moveStep{"set status", plan.statusFieldName, plan.statusValue})
	}
	if plan.priorityValue != "" {
		steps = append(steps, moveStep{"set priority", plan.priorityFieldName, plan.priorityValue})
	}
	if plan.releaseValue != "" {
		steps = append(steps, moveStep{"set branch", branchFieldName, plan.releaseValue})
	}
	if plan.clearRelease {
		steps = append(steps, moveStep{"clear branch", branchFieldName, ""})
	}
	return steps
}

// moveRun carries what applying a move to one issue needs.
type moveRun struct {
	client        moveClient
	projectID     string
	projectFields []api.ProjectField
	plan          *movePlan
	steps         []moveStep
	failures      *partialFailures
}

// executeMove is the last phase of a move: it writes the planned field
// changes in one batch, falls back to sequential writes for what the batch
// could not carry, clears the --clear fields, keeps the 'assigned' label in
// step and reports each issue. It returns the failures recorded over the
// whole move: a partial success when some issues moved, a failure when none
// did (#980).
func executeMove(w io.Writer, cfg *config.Config, client moveClient, projectID string, issuesToUpdate []issueInfo, plan *movePlan, validation *moveValidation, multiIssueMode bool, failures *partialFailures) error {
	// Cache project fields once before the update loop to avoid N+1 API calls
	projectFields := plan.projectFields
	if !plan.fieldsFetched {
		var err error
		projectFields, err = client.GetProjectFields(projectID)
		if err != nil {
			return fmt.Errorf("failed to get project fields: %w", err)
		}
	}

	branchFieldName := resolveConfiguredBranchFieldName(cfg, projectFields)

	run := &moveRun{
		client:        client,
		projectID:     projectID,
		projectFields: projectFields,
		plan:          plan,
		steps:         moveFieldSteps(plan, branchFieldName),
		failures:      failures,
	}
	itemResults, batched := run.batchUpdate(issuesToUpdate)

	updatedCount := 0
	skippedCount := 0
	errorCount := 0

	// Report results for each issue in order
	for _, info := range issuesToUpdate {
		indent := strings.Repeat("  ", info.Depth)
		if multiIssueMode {
			_, _ = fmt.Fprintf(w, "%sUpdating #%d... ", indent, info.Number)
		}

		if info.ItemID == "" {
			skippedCount++
			if multiIssueMode {
				_, _ = fmt.Fprintln(w, "skipped (not in project)")
			}
			continue
		}

		if !run.applyToIssue(info, itemResults, batched) {
			errorCount++
			if multiIssueMode {
				_, _ = fmt.Fprintln(w, "failed")
			}
			continue
		}

		run.syncAssignedLabel(info)

		updatedCount++
		if multiIssueMode {
			_, _ = fmt.Fprintln(w, "done")
		} else {
			_, _ = fmt.Fprintf(w, "Updated issue #%d: %s\n", info.Number, stripControlChars(info.Title))
			for _, desc := range plan.changeDescriptions {
				_, _ = fmt.Fprintf(w, "  * %s\n", desc)
			}
			_, _ = fmt.Fprintf(w, "https://github.com/%s/%s/issues/%d\n", info.Owner, info.Repo, info.Number)
		}
	}

	if multiIssueMode {
		_, _ = fmt.Fprintf(w, "\nSummary: %d updated, %d skipped, %d failed\n", updatedCount, skippedCount, errorCount)
	}

	// IDPF: Warn about potential workflow rule violations after --force bypass
	if cfg.IsIDPF() && len(validation.forceWarnings) > 0 && updatedCount > 0 {
		_, _ = fmt.Fprintln(w)
		_, _ = fmt.Fprintln(w, "WARNING: Workflow rules may have been violated.")
	}

	return failures.result(fmt.Sprintf("updated %d issue(s)", updatedCount), updatedCount)
}

// batchUpdate sends every step for every issue in the project as one batch.
// It returns the per-field results grouped by item ID, holding only the items
// the batch carried, and whether there was anything to send: an item with no
// results when there was is written by the sequential fallback.
func (r *moveRun) batchUpdate(issuesToUpdate []issueInfo) (map[string][]api.BatchUpdateResult, bool) {
	// Collect all field updates for batch execution
	var allUpdates []api.FieldUpdate
	for _, info := range issuesToUpdate {
		if info.ItemID == "" {
			// Skip issues without project item IDs (already reported as warnings)
			continue
		}
		for _, s := range r.steps {
			allUpdates = append(allUpdates, api.FieldUpdate{ItemID: info.ItemID, FieldName: s.field, Value: s.value})
		}
	}

	itemResults := make(map[string][]api.BatchUpdateResult)
	if len(allUpdates) == 0 {
		return itemResults, false
	}

	// Execute batch mutations
	results, err := r.client.BatchUpdateProjectItemFields(r.projectID, allUpdates, r.projectFields)
	if err != nil {
		// Batch failed entirely - fall back to sequential updates
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: batch update failed, falling back to sequential: %v\n", err)
		return itemResults, true
	}

	// A whole-batch failure is one error about the batch, not about any issue:
	// report it once and send every issue it touched to the sequential
	// fallback, as when the batch call itself errors, instead of repeating the
	// message per issue (#956). The whole issue falls back, not just its lost
	// updates, so an issue whose fields spanned two batches is never left with
	// one update silently dropped; re-setting a field is idempotent.
	batchFailedItems := make(map[string]bool)
	reportedBatchErrs := make(map[string]bool)
	for _, result := range results {
		if !result.BatchFailed {
			continue
		}
		batchFailedItems[result.ItemID] = true
		if !reportedBatchErrs[result.Error] {
			reportedBatchErrs[result.Error] = true
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: batch update failed, falling back to sequential: %s\n", result.Error)
		}
	}

	// Group results by itemID
	for _, result := range results {
		if batchFailedItems[result.ItemID] {
			continue
		}
		itemResults[result.ItemID] = append(itemResults[result.ItemID], result)
	}
	return itemResults, true
}

// applyToIssue settles one issue's field writes — from its batch results, or
// through the sequential fallback when the batch did not carry it — and then
// clears its --clear fields. It reports whether every write succeeded; each
// failure is warned about and recorded.
func (r *moveRun) applyToIssue(info issueInfo, itemResults map[string][]api.BatchUpdateResult, batched bool) bool {
	if itemRes, hasBatchResults := itemResults[info.ItemID]; hasBatchResults {
		if !r.reportBatchResults(info, itemRes) {
			return false
		}
	} else if batched {
		if !r.setFieldsSequentially(info) {
			return false
		}
	}
	return r.clearFields(info)
}

// reportBatchResults reports each field the batch failed to set on the issue.
func (r *moveRun) reportBatchResults(info issueInfo, itemRes []api.BatchUpdateResult) bool {
	ok := true
	for _, res := range itemRes {
		if !res.Success {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to set %s for #%d: %s\n", res.FieldName, info.Number, res.Error)
			r.failures.add(fmt.Sprintf("set %s on #%d", res.FieldName, info.Number), fmt.Errorf("%s", res.Error))
			ok = false
		}
	}
	return ok
}

// setFieldsSequentially is the fallback for an issue the batch did not carry:
// it runs the steps one write at a time, in order, and stops at the first
// that fails.
func (r *moveRun) setFieldsSequentially(info issueInfo) bool {
	for _, s := range r.steps {
		if err := api.WithRetry(func() error {
			return r.client.SetProjectItemFieldWithFields(r.projectID, info.ItemID, s.field, s.value, r.projectFields)
		}, 3); err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to %s for #%d: %v\n", s.step, info.Number, err)
			r.failures.add(fmt.Sprintf("%s on #%d", s.step, info.Number), err)
			return false
		}
	}
	return true
}

// clearFields clears each --clear field once the issue's sets have succeeded
// (#995). Every field is attempted, even after one fails.
func (r *moveRun) clearFields(info issueInfo) bool {
	ok := true
	for _, name := range r.plan.clearFields {
		if err := api.WithRetry(func() error {
			return r.client.ClearProjectItemField(r.projectID, info.ItemID, name, r.projectFields)
		}, 3); err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to clear %s for #%d: %v\n", name, info.Number, err)
			r.failures.add(fmt.Sprintf("clear %s on #%d", name, info.Number), err)
			ok = false
		}
	}
	return ok
}

// syncAssignedLabel manages the 'assigned' label based on branch field
// changes. The issue has moved by now, so a label failure is reported, not
// fatal (#980).
func (r *moveRun) syncAssignedLabel(info issueInfo) {
	if info.IssueID == "" {
		return
	}
	if r.plan.releaseValue != "" {
		// Adding to a branch — add 'assigned' label
		if err := r.client.AddLabelToIssue(info.Owner, info.Repo, info.IssueID, "assigned"); err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to add 'assigned' label to #%d: %v\n", info.Number, err)
			r.failures.add(fmt.Sprintf("add 'assigned' label to #%d", info.Number), err)
		}
	} else if r.plan.clearRelease && (info.State == "OPEN" || info.State == "open" || info.State == "") {
		// Returning to backlog — remove 'assigned' label (only for open issues)
		if err := r.client.RemoveLabelFromIssue(info.Owner, info.Repo, info.IssueID, "assigned"); err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to remove 'assigned' label from #%d: %v\n", info.Number, err)
			r.failures.add(fmt.Sprintf("remove 'assigned' label from #%d", info.Number), err)
		}
	}
}

// resolveClearFields maps each --clear argument to the project field it names,
// in order and without duplicates (#995). "branch" and "release" name the
// branch field (the config-mapped one, else Branch or legacy Release); a config
// field alias names its mapped field; anything else is matched against the project's
// field names, exactly first, then ignoring case. A name the project lacks,
// or a field shown from an organization issue field (#932), which
// ClearProjectV2ItemFieldValue cannot clear, refuses the whole move before
// anything changes.
func resolveClearFields(cfg *config.Config, names []string, fields []api.ProjectField) ([]string, error) {
	var resolved []string
	seen := make(map[string]bool)
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}

		key := strings.ToLower(name)
		candidate := name
		switch {
		case key == "branch" || key == "release":
			candidate = resolveConfiguredBranchFieldName(cfg, fields)
		case cfg.Fields[name].Field != "":
			candidate = cfg.Fields[name].Field
		case cfg.Fields[key].Field != "":
			candidate = cfg.Fields[key].Field
		}

		field := findProjectField(fields, candidate)
		if field == nil {
			return nil, fmt.Errorf("--clear %q: no field named %q in the project", name, candidate)
		}
		if field.IssueField != nil {
			return nil, fmt.Errorf("--clear %q: field %q shows organization issue field %s, which is written through the issue rather than the project item, so it cannot be cleared here; nothing was changed", name, field.Name, field.IssueField.ID)
		}

		if !seen[field.Name] {
			seen[field.Name] = true
			resolved = append(resolved, field.Name)
		}
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("--clear needs a field name")
	}
	return resolved, nil
}

// checkClearConflicts refuses a --clear of a field another flag of the same
// call also sets, because the order of the two writes would be ambiguous
// (#995). The fields each flag writes match the update loop: --status writes
// the configured status field, --priority the configured priority field,
// --branch the branch field, and --backlog clears the branch field and,
// without --status, sets the status field. The caller passes the names the
// update loop uses (#1027). Names are compared ignoring case: clearFields
// carries the board's spelling, the set names the config's.
func checkClearConflicts(opts *moveOptions, clearFields []string, branchFieldName, statusFieldName, priorityFieldName string) error {
	setBy := make(map[string]string) // lowercased field name -> flag that sets it
	if opts.status != "" {
		setBy[strings.ToLower(statusFieldName)] = "--status"
	}
	if opts.priority != "" {
		setBy[strings.ToLower(priorityFieldName)] = "--priority"
	}
	if opts.branch != "" {
		setBy[strings.ToLower(branchFieldName)] = "--branch"
	}
	if opts.backlog {
		setBy[strings.ToLower(branchFieldName)] = "--backlog"
		if opts.status == "" {
			setBy[strings.ToLower(statusFieldName)] = "--backlog"
		}
	}

	for _, name := range clearFields {
		if flag, ok := setBy[strings.ToLower(name)]; ok {
			return fmt.Errorf("--clear %s cannot be combined with %s: both change %s, and their order would be ambiguous; run --clear and %s as two calls", name, flag, name, flag)
		}
	}
	return nil
}

// findProjectField returns the field named name, matched exactly first and
// then ignoring case, or nil.
func findProjectField(fields []api.ProjectField, name string) *api.ProjectField {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	for i := range fields {
		if strings.EqualFold(fields[i].Name, name) {
			return &fields[i]
		}
	}
	return nil
}

// subIssueCollector holds shared state for recursive sub-issue collection.
type subIssueCollector struct {
	client        moveClient
	itemIDMap     map[string]string
	itemFieldsMap map[string][]api.FieldValue
	itemDataMap   map[string]*api.Issue
	// unlisted names each parent whose sub-issues could not be fetched, so the
	// subtree's absence is reported rather than read as "no sub-issues" (#938).
	unlisted []string
	firstErr error
}

// parentInfo tracks a parent issue for level-by-level traversal.
type parentInfo struct {
	owner  string
	repo   string
	number int
	depth  int
}

func collectSubIssuesRecursive(client moveClient, owner, repo string, number int, itemIDMap map[string]string, itemFieldsMap map[string][]api.FieldValue, itemDataMap map[string]*api.Issue, currentDepth, maxDepth int) ([]issueInfo, error) {
	if currentDepth > maxDepth {
		return nil, nil
	}

	c := &subIssueCollector{
		client:        client,
		itemIDMap:     itemIDMap,
		itemFieldsMap: itemFieldsMap,
		itemDataMap:   itemDataMap,
	}

	currentLevel := []parentInfo{{owner: owner, repo: repo, number: number, depth: currentDepth}}
	var result []issueInfo

	for len(currentLevel) > 0 && currentLevel[0].depth <= maxDepth {
		repoParents := groupByRepo(currentLevel)
		var nextLevel []parentInfo

		for repoKey, parents := range repoParents {
			repoOwner, repoName, err := splitOwnerRepo(repoKey, "sub-issue repository")
			if err != nil {
				continue
			}

			subIssuesMap := c.fetchSubIssues(repoOwner, repoName, parents)

			for _, p := range parents {
				infos, children := c.processParentSubIssues(p, subIssuesMap[p.number], maxDepth)
				result = append(result, infos...)
				nextLevel = append(nextLevel, children...)
			}
		}

		currentLevel = nextLevel
	}

	// The sub-issues that were listed are still returned with the error.
	if len(c.unlisted) > 0 {
		return result, fmt.Errorf("could not list sub-issues of %s: %w", strings.Join(c.unlisted, ", "), c.firstErr)
	}
	return result, nil
}

// groupByRepo groups parents by "owner/repo" key for batch fetching.
func groupByRepo(parents []parentInfo) map[string][]parentInfo {
	grouped := make(map[string][]parentInfo)
	for _, p := range parents {
		key := p.owner + "/" + p.repo
		grouped[key] = append(grouped[key], p)
	}
	return grouped
}

// fetchSubIssues batch-fetches sub-issues for a repository, falling back to individual calls on error.
func (c *subIssueCollector) fetchSubIssues(repoOwner, repoName string, parents []parentInfo) map[int][]api.SubIssue {
	numbers := make([]int, len(parents))
	for i, p := range parents {
		numbers[i] = p.number
	}

	subIssuesMap, err := c.client.GetSubIssuesBatch(repoOwner, repoName, numbers)
	if err != nil {
		if subIssuesMap == nil {
			subIssuesMap = make(map[int][]api.SubIssue)
		}
		for _, p := range parents {
			subIssues, ferr := c.client.GetSubIssues(p.owner, p.repo, p.number)
			if ferr != nil {
				_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to get sub-issues for #%d: %v\n", p.number, ferr)
				c.unlisted = append(c.unlisted, fmt.Sprintf("#%d", p.number))
				if c.firstErr == nil {
					c.firstErr = ferr
				}
				continue
			}
			subIssuesMap[p.number] = subIssues
		}
	}
	return subIssuesMap
}

// processParentSubIssues builds issueInfo entries for a parent's sub-issues and returns next-level parents.
func (c *subIssueCollector) processParentSubIssues(parent parentInfo, subIssues []api.SubIssue, maxDepth int) ([]issueInfo, []parentInfo) {
	var infos []issueInfo
	var nextLevel []parentInfo
	childDepth := parent.depth + 1

	for _, sub := range subIssues {
		subOwner := sub.Repository.Owner
		subRepo := sub.Repository.Name
		if subOwner == "" {
			subOwner = parent.owner
		}
		if subRepo == "" {
			subRepo = parent.repo
		}

		key := fmt.Sprintf("%s/%s#%d", subOwner, subRepo, sub.Number)
		itemID := c.itemIDMap[key]

		var body, issueID, state string
		if issueData, ok := c.itemDataMap[key]; ok {
			body = issueData.Body
			issueID = issueData.ID
			state = issueData.State
		} else if issue, gerr := c.client.GetIssue(subOwner, subRepo, sub.Number); gerr == nil {
			body = issue.Body
			issueID = issue.ID
			state = issue.State
		}

		infos = append(infos, issueInfo{
			Owner:       subOwner,
			Repo:        subRepo,
			Number:      sub.Number,
			Title:       sub.Title,
			Body:        body,
			IssueID:     issueID,
			State:       state,
			ItemID:      itemID,
			FieldValues: c.itemFieldsMap[key],
			Depth:       parent.depth,
		})

		if childDepth <= maxDepth {
			nextLevel = append(nextLevel, parentInfo{
				owner:  subOwner,
				repo:   subRepo,
				number: sub.Number,
				depth:  childDepth,
			})
		}
	}

	return infos, nextLevel
}

// printGateWaivers writes the unchecked lines accepted via configured gate
// markers (#923), followed by a blank line; it writes nothing when there are none.
func printGateWaivers(w io.Writer, gateWaivers []string) {
	if len(gateWaivers) == 0 {
		return
	}
	for _, g := range gateWaivers {
		_, _ = fmt.Fprintf(w, "%s\n", g)
	}
	_, _ = fmt.Fprintln(w)
}

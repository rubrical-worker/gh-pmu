package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// listClient defines the interface for API methods used by list functions.
// This allows for easier testing with mock implementations.
type listClient interface {
	assigneeResolver
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error)
	GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error)
	GetSubIssueCounts(owner, repo string, numbers []int) (map[int]int, error)
	SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error)
	GetProjectFieldsForIssues(projectID string, issueIDs []string) (map[string][]api.FieldValue, error)
}

type listOptions struct {
	status       string
	priority     string
	assignee     string
	label        string
	search       string
	branch       string
	noBranch     bool
	state        string
	limit        int
	hasSubIssues bool
	jsonFields   string
	jq           string
	repo         string
}

// listCommandJSONFields lists all available JSON fields for the list command
var listCommandJSONFields = []string{
	"assignees",
	"fieldValues",
	"number",
	"repository",
	"state",
	"title",
	"url",
}

func newListCommand() *cobra.Command {
	opts := &listOptions{}

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List issues from the configured project",
		Long: `List issues from the configured GitHub project with their field values.

By default, displays Title, Status, Priority, and Assignees for each issue.
Use filters to narrow down the results.`,
		Example: `  # Issues in a status, highest priority only
  gh pmu list --status ready --priority p1

  # Issues on the active branch
  gh pmu list --branch current

  # JSON with selected fields, filtered with jq
  gh pmu list --status backlog --json=number,title --jq='.items[].number'

  # Show which fields --json accepts
  gh pmu list --json-fields`,
		Aliases: []string{"ls"},
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			return validateListJSONFlag(cmd, opts)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// --json-fields needs no config or API access
			if listFields, _ := cmd.Flags().GetBool("json-fields"); listFields {
				return listListAvailableFields(cmd)
			}
			return runList(cmd, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.status, "status", "s", "", "Filter by status (e.g., backlog, in_progress, done)")
	cmd.Flags().StringVarP(&opts.priority, "priority", "p", "", "Filter by priority (e.g., p0, p1, p2)")
	cmd.Flags().StringVarP(&opts.assignee, "assignee", "a", "", "Filter by assignee login")
	cmd.Flags().StringVarP(&opts.label, "label", "l", "", "Filter by label name")
	cmd.Flags().StringVarP(&opts.search, "search", "q", "", "Search in issue title and body")
	cmd.Flags().StringVarP(&opts.branch, "branch", "b", "", "Filter by branch (e.g., release/v1.0.0, current)")
	cmd.Flags().BoolVar(&opts.noBranch, "no-branch", false, "Filter to issues without a branch assignment")
	cmd.Flags().StringVar(&opts.state, "state", "", "Filter by issue state (open or closed)")
	cmd.MarkFlagsMutuallyExclusive("branch", "no-branch")
	cmd.Flags().IntVarP(&opts.limit, "limit", "n", 0, "Limit number of results (0 for no limit)")
	cmd.Flags().BoolVar(&opts.hasSubIssues, "has-sub-issues", false, "Filter to only show parent issues (issues with sub-issues)")
	cmd.Flags().StringVar(&opts.jsonFields, "json", "", "Output JSON with specified fields (comma-separated). Use --json-fields to list available fields")
	cmd.Flags().Bool("json-fields", false, "List available JSON fields")
	cmd.Flags().StringVar(&opts.jq, "jq", "", "Filter JSON output using a jq expression")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Filter by repository (owner/repo format)")

	return cmd
}

func runList(cmd *cobra.Command, opts *listOptions) error {
	// Load configuration from current directory
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get current directory: %w", err)
	}

	cfg, err := config.LoadFromDirectory(cwd)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w\nRun 'gh pmu init' to create a configuration file", err)
	}

	// Validate config
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runListWithDeps(cmd, opts, cfg, client)
}

// runListWithDeps is the testable implementation of runList
func runListWithDeps(cmd *cobra.Command, opts *listOptions, cfg *config.Config, client listClient) error {
	// Determine repository filter (--repo flag takes precedence over config),
	// before any API call so that a malformed one is rejected first.
	repoOwner, repoName, err := resolveRepoFilter(cfg, opts.repo)
	if err != nil {
		return err
	}

	// Resolve --assignee before either consumer sees it. The search path passes
	// it to GitHub as an "assignee:" qualifier and the fallback compares it
	// literally against issue logins, so an unresolved @me worked in one and
	// silently matched nothing in the other.
	if opts.assignee != "" {
		resolved, err := client.ResolveAssignee(opts.assignee)
		if err != nil {
			return err
		}
		opts.assignee = resolved
	}

	// Validate state filter
	if opts.state != "" {
		stateLower := strings.ToLower(opts.state)
		if stateLower != "open" && stateLower != "closed" && stateLower != "all" {
			return fmt.Errorf("invalid --state value: expected 'open', 'closed', or 'all', got %q", opts.state)
		}
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// repoFilter stays as an "owner/repo" string.
	repoFilter := ""
	if repoOwner != "" {
		repoFilter = repoOwner + "/" + repoName
	}

	// Determine query strategy based on state filter and repo availability
	// When repo is available: always use SearchRepositoryIssues (optimized)
	//   - "all" state: dual calls (open + closed) merged
	//   - "open"/"closed"/default: single call
	// When no repo: fall back to GetProjectItems (full project scan)
	stateLower := strings.ToLower(opts.state)
	useSearchAPI := repoFilter != ""

	// When a client-side-only filter (a project field like status/priority/branch,
	// no-branch, or sub-issue presence) runs after the fetch, capping the fetch at
	// --limit can starve it — e.g. `--status done --limit 5` fetches 5 issues of any
	// status, then filters to done and can yield 0. In that case fetch without a cap
	// and apply --limit after filtering (below). Server-side filters (assignee/label/
	// search/state in the search path) are already applied during the fetch and do
	// not require over-fetching. The search path's project-membership filter is
	// handled by searchListItems, which widens a capped search as needed.
	clientSideFilterActive := opts.status != "" || opts.priority != "" ||
		opts.branch != "" || opts.noBranch || opts.hasSubIssues
	if !useSearchAPI {
		clientSideFilterActive = clientSideFilterActive ||
			opts.assignee != "" || opts.label != "" || opts.search != "" ||
			(opts.state != "" && stateLower != "all")
	}
	fetchLimit := opts.limit
	if clientSideFilterActive {
		fetchLimit = 0 // fetch all; --limit is applied after client-side filtering
	}

	var items []api.ProjectItem
	var unknown []int // issues listed without a determined project membership

	if useSearchAPI {
		if stateLower == "all" {
			// Dual-call strategy: fetch open and closed separately, then merge
			openFilters := api.SearchFilters{
				State:    "open",
				Assignee: opts.assignee,
				Search:   opts.search,
			}
			if opts.label != "" {
				openFilters.Labels = []string{opts.label}
			}
			closedFilters := api.SearchFilters{
				State:    "closed",
				Assignee: opts.assignee,
				Search:   opts.search,
			}
			if opts.label != "" {
				closedFilters.Labels = []string{opts.label}
			}

			openItems, openUnknown, err := searchListItems(cmd.ErrOrStderr(), client, project.ID, repoOwner, repoName, openFilters, fetchLimit, "open issues")
			if err != nil {
				return err
			}
			items, unknown = openItems, openUnknown

			// Closed issues follow the open ones, so under a cap they only
			// need to fill what the open ones left.
			if fetchLimit <= 0 || len(openItems) < fetchLimit {
				closedWant := max(fetchLimit-len(openItems), 0)
				closedItems, closedUnknown, err := searchListItems(cmd.ErrOrStderr(), client, project.ID, repoOwner, repoName, closedFilters, closedWant, "closed issues")
				if err != nil {
					return err
				}
				items = append(items, closedItems...)
				unknown = append(unknown, closedUnknown...)
			}
		} else {
			// Single-call strategy: Use GitHub Search API for filtered queries
			searchFilters := api.SearchFilters{
				State:    stateLower, // defaults to "open" if empty
				Assignee: opts.assignee,
				Search:   opts.search,
			}
			if opts.label != "" {
				searchFilters.Labels = []string{opts.label}
			}

			items, unknown, err = searchListItems(cmd.ErrOrStderr(), client, project.ID, repoOwner, repoName, searchFilters, fetchLimit, "issues")
			if err != nil {
				return err
			}
		}
	} else {
		// Full fetch strategy: Use GetProjectItems when no repo filter is available
		var filter *api.ProjectItemsFilter
		if fetchLimit > 0 {
			filter = &api.ProjectItemsFilter{
				Limit: fetchLimit,
			}
		}

		items, err = client.GetProjectItems(project.ID, filter)
		if err != nil {
			return fmt.Errorf("failed to get project items: %w", err)
		}
	}

	// The board fields holding status and priority, as the config maps them
	// (#1027); the filters and the table columns read the same two fields.
	// The branch name stays empty without a custom mapping (see isBranchField).
	statusFieldName := cfg.GetFieldNameOr("status", "Status")
	priorityFieldName := cfg.GetFieldNameOr("priority", "Priority")
	branchFieldName := customBranchMapping(cfg)

	// The project field filters below cannot test an issue whose membership is
	// unknown, so withUnknown restores those they drop.
	unfiltered := items

	// Apply status filter (always client-side since it's a project field)
	if opts.status != "" {
		targetStatus := cfg.ResolveFieldValue("status", opts.status)
		items = filterByFieldValue(items, statusFieldName, targetStatus)
	}

	// Apply priority filter (always client-side since it's a project field)
	if opts.priority != "" {
		targetPriority := cfg.ResolveFieldValue("priority", opts.priority)
		items = filterByFieldValue(items, priorityFieldName, targetPriority)
	}

	// Apply assignee filter (skip if search API was used - already filtered server-side)
	if opts.assignee != "" && !useSearchAPI {
		items = filterByAssignee(items, opts.assignee)
	}

	// Apply label filter (skip if search API was used - already filtered server-side)
	if opts.label != "" && !useSearchAPI {
		items = filterByLabel(items, opts.label)
	}

	// Apply search filter (skip if search API was used - already filtered server-side)
	if opts.search != "" && !useSearchAPI {
		items = filterBySearch(items, opts.search)
	}

	// Apply branch filter
	if opts.branch != "" {
		targetBranch := opts.branch
		if opts.branch == "current" {
			// Resolve "current" to the active branch. A failure here must surface
			// rather than silently filtering by the literal string "current"
			// (which matches nothing) — mirrors move.go's "no active branch found".
			resolved, err := resolveCurrentBranchForList(client, repoFilter)
			if err != nil {
				return err
			}
			targetBranch = resolved
		}
		items = filterByBranchFieldValue(items, branchFieldName, targetBranch)
	}

	// Apply no-branch filter (issues without branch assignment)
	if opts.noBranch {
		items = filterByEmptyBranchField(items, branchFieldName)
	}

	items = withUnknown(unfiltered, items, unknown, projectItemNumber)

	// Apply state filter (skip if search API was used - already filtered server-side)
	// For "all" state with GetProjectItems, no filtering needed
	if opts.state != "" && !useSearchAPI && stateLower != "all" {
		items = filterByState(items, opts.state)
	}

	// Apply has-sub-issues filter
	var hasSubIssuesFilterFailed bool
	if opts.hasSubIssues {
		items, hasSubIssuesFilterFailed = filterByHasSubIssues(cmd, client, items)
	}

	// Apply limit
	if opts.limit > 0 && len(items) > opts.limit {
		items = items[:opts.limit]
	}

	warnUnknownMembership(cmd.ErrOrStderr(), unknown, items, projectItemNumber)

	// Handle --json flag
	if opts.jsonFields != "" {
		// Output JSON with field filtering and jq
		return outputListJSON(cmd, items, opts)
	}

	// Table output
	outputErr := outputTable(cmd, items, statusFieldName, priorityFieldName)

	// Print note if sub-issue filter had failures
	if hasSubIssuesFilterFailed && outputErr == nil {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nNote: some items included without sub-issue verification")
	}

	return outputErr
}

// filterByFieldValue filters items by a specific field value
func filterByFieldValue(items []api.ProjectItem, fieldName, value string) []api.ProjectItem {
	filtered := make([]api.ProjectItem, 0, len(items))
	for _, item := range items {
		for _, fv := range item.FieldValues {
			if strings.EqualFold(fv.Field, fieldName) && strings.EqualFold(fv.Value, value) {
				filtered = append(filtered, item)
				break
			}
		}
	}
	return filtered
}

// filterByEmptyField filters items where a specific field is empty or not set
func filterByEmptyField(items []api.ProjectItem, fieldName string) []api.ProjectItem {
	var filtered []api.ProjectItem
	for _, item := range items {
		hasValue := false
		for _, fv := range item.FieldValues {
			if strings.EqualFold(fv.Field, fieldName) && fv.Value != "" {
				hasValue = true
				break
			}
		}
		if !hasValue {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// resolveCurrentBranchForList resolves --branch current to the active branch
// tracker's name. It returns an error on every failure path (no repository, a
// malformed repo, a lookup failure, or not exactly one active tracker) so the
// caller never silently filters by the literal string "current" or by one of
// several active branches.
func resolveCurrentBranchForList(client listClient, repoFilter string) (string, error) {
	if repoFilter == "" {
		return "", fmt.Errorf("cannot resolve --branch current: no repository configured (use --repo owner/repo)")
	}
	owner, repo, err := splitOwnerRepo(repoFilter, "repository")
	if err != nil {
		return "", fmt.Errorf("cannot resolve --branch current: %w", err)
	}

	releaseIssues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return "", fmt.Errorf("cannot resolve --branch current: %w", err)
	}

	tracker, err := resolveSingleActiveBranchTracker(releaseIssues)
	if err != nil {
		return "", err
	}
	return trackerBranchValue(tracker.Title), nil
}

// isBranchField reports whether the board field named name holds an issue's
// branch: it is the configured field or, when configured is empty (see
// customBranchMapping), "Branch" or the legacy "Release". Names match ignoring
// case.
func isBranchField(name, configured string) bool {
	if configured != "" {
		return strings.EqualFold(name, configured)
	}
	return strings.EqualFold(name, BranchFieldName) || strings.EqualFold(name, LegacyReleaseFieldName)
}

// filterByBranchFieldValue filters items by the branch field value. configured
// is the custom branch field the config maps, or empty.
func filterByBranchFieldValue(items []api.ProjectItem, configured, value string) []api.ProjectItem {
	var filtered []api.ProjectItem
	for _, item := range items {
		for _, fv := range item.FieldValues {
			if isBranchField(fv.Field, configured) && strings.EqualFold(fv.Value, value) {
				filtered = append(filtered, item)
				break
			}
		}
	}
	return filtered
}

// filterByEmptyBranchField filters items where the branch field is empty or not
// set. configured is the custom branch field the config maps, or empty.
func filterByEmptyBranchField(items []api.ProjectItem, configured string) []api.ProjectItem {
	var filtered []api.ProjectItem
	for _, item := range items {
		hasValue := false
		for _, fv := range item.FieldValues {
			if isBranchField(fv.Field, configured) && fv.Value != "" {
				hasValue = true
				break
			}
		}
		if !hasValue {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// filterByHasSubIssues filters items to only those with sub-issues.
// Uses a batch query to fetch sub-issue counts efficiently.
// Returns the filtered items, in the order they were given, and a boolean
// indicating if any repo queries failed.
func filterByHasSubIssues(cmd *cobra.Command, client listClient, items []api.ProjectItem) ([]api.ProjectItem, bool) {
	if len(items) == 0 {
		return nil, false
	}

	// Group issue numbers by repository for batch queries
	type repoKey struct {
		owner string
		repo  string
	}
	keyOf := func(item api.ProjectItem) repoKey {
		return repoKey{
			owner: item.Issue.Repository.Owner,
			repo:  item.Issue.Repository.Name,
		}
	}
	var repos []repoKey // in the order the items name them
	repoNumbers := make(map[repoKey][]int)

	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		key := keyOf(item)
		if _, seen := repoNumbers[key]; !seen {
			repos = append(repos, key)
		}
		repoNumbers[key] = append(repoNumbers[key], item.Issue.Number)
	}

	// Fetch sub-issue counts for each repository (one query per repo)
	subIssueCounts := make(map[repoKey]map[int]int)
	var failedRepos []repoKey
	for _, key := range repos {
		counts, err := client.GetSubIssueCounts(key.owner, key.repo, repoNumbers[key])
		if err != nil {
			// Warn about the failure but don't exclude items
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Warning: could not fetch sub-issue counts for %s/%s: %v\n", key.owner, key.repo, err)
			failedRepos = append(failedRepos, key)
			continue
		}
		subIssueCounts[key] = counts
	}

	// Filter items based on sub-issue counts
	var filtered []api.ProjectItem
	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		counts, ok := subIssueCounts[keyOf(item)]
		// Include items from failed repos (prefer false positives over silent exclusion)
		if !ok || counts[item.Issue.Number] > 0 {
			filtered = append(filtered, item)
		}
	}

	return filtered, len(failedRepos) > 0
}

// getFieldValue gets a field value from an item
func getFieldValue(item api.ProjectItem, fieldName string) string {
	for _, fv := range item.FieldValues {
		if strings.EqualFold(fv.Field, fieldName) {
			return fv.Value
		}
	}
	return ""
}

// outputTable outputs items in a table format. The STATUS and PRIORITY columns
// show the values of the board fields named statusFieldName and
// priorityFieldName.
func outputTable(cmd *cobra.Command, items []api.ProjectItem, statusFieldName, priorityFieldName string) error {
	if len(items) == 0 {
		cmd.Println("No issues found")
		return nil
	}

	rows := [][]string{{"NUMBER", "TITLE", "STATUS", "PRIORITY", "ASSIGNEES"}}

	for _, item := range items {
		if item.Issue == nil {
			continue
		}

		// Get field values, stripped: they are option names project admins can
		// write.
		status := stripControlChars(getFieldValue(item, statusFieldName))
		priority := stripControlChars(getFieldValue(item, priorityFieldName))

		// Format assignees
		var assignees []string
		for _, a := range item.Issue.Assignees {
			assignees = append(assignees, stripControlChars(a.Login))
		}
		assigneeStr := strings.Join(assignees, ", ")
		if assigneeStr == "" {
			assigneeStr = "-"
		}

		// The title is text other users can write: strip it before it reaches
		// the terminal. Truncation then leaves no part of a rune, whose trailing
		// byte a terminal may read as a C1 control.
		title := truncateString(stripControlChars(item.Issue.Title), 50)

		rows = append(rows, []string{
			fmt.Sprintf("#%d", item.Issue.Number),
			title,
			status,
			priority,
			assigneeStr,
		})
	}

	return writeTable(cmd.OutOrStdout(), rows)
}

// JSONOutput represents the JSON output structure
type JSONOutput struct {
	Items []JSONItem `json:"items"`
}

// JSONItem represents an item in JSON output
type JSONItem struct {
	Number      int               `json:"number"`
	Title       string            `json:"title"`
	State       string            `json:"state"`
	URL         string            `json:"url"`
	Repository  string            `json:"repository"`
	Assignees   []string          `json:"assignees"`
	FieldValues map[string]string `json:"fieldValues"`
}

// outputJSON outputs items in JSON format
func outputJSON(cmd *cobra.Command, items []api.ProjectItem) error {
	output := JSONOutput{
		Items: make([]JSONItem, 0, len(items)),
	}

	for _, item := range items {
		if item.Issue == nil {
			continue
		}

		jsonItem := JSONItem{
			Number:      item.Issue.Number,
			Title:       item.Issue.Title,
			State:       item.Issue.State,
			URL:         item.Issue.URL,
			Repository:  fmt.Sprintf("%s/%s", item.Issue.Repository.Owner, item.Issue.Repository.Name),
			Assignees:   make([]string, 0),
			FieldValues: make(map[string]string),
		}

		for _, a := range item.Issue.Assignees {
			jsonItem.Assignees = append(jsonItem.Assignees, a.Login)
		}

		for _, fv := range item.FieldValues {
			jsonItem.FieldValues[fv.Field] = fv.Value
		}

		output.Items = append(output.Items, jsonItem)
	}

	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

// filterByAssignee filters items by assignee login
func filterByAssignee(items []api.ProjectItem, assignee string) []api.ProjectItem {
	var filtered []api.ProjectItem
	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		for _, a := range item.Issue.Assignees {
			if strings.EqualFold(a.Login, assignee) {
				filtered = append(filtered, item)
				break
			}
		}
	}
	return filtered
}

// filterByLabel filters items by label name
func filterByLabel(items []api.ProjectItem, label string) []api.ProjectItem {
	var filtered []api.ProjectItem
	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		for _, l := range item.Issue.Labels {
			if strings.EqualFold(l.Name, label) {
				filtered = append(filtered, item)
				break
			}
		}
	}
	return filtered
}

// filterBySearch filters items by searching in title and body
func filterBySearch(items []api.ProjectItem, search string) []api.ProjectItem {
	var filtered []api.ProjectItem
	searchLower := strings.ToLower(search)
	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		titleLower := strings.ToLower(item.Issue.Title)
		bodyLower := strings.ToLower(item.Issue.Body)
		if strings.Contains(titleLower, searchLower) || strings.Contains(bodyLower, searchLower) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// filterByState filters items by GitHub issue state (open or closed)
func filterByState(items []api.ProjectItem, state string) []api.ProjectItem {
	var filtered []api.ProjectItem
	stateLower := strings.ToLower(state)
	for _, item := range items {
		if item.Issue == nil {
			continue
		}
		// Issue.State is OPEN or CLOSED (uppercase from GitHub API)
		if strings.EqualFold(item.Issue.State, stateLower) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// searchResultCap is the most matches GitHub search returns. A search limited
// to it returns them; one asking for more of a larger result fails as truncated.
const searchResultCap = 1000

// searchListItems searches the repository and returns the results that are
// items on the project, with the numbers of those whose membership is unknown.
// want is how many items the caller needs (0 or less for all of them). --limit counts
// project members (#1091), so a capped search holding fewer than want of them is
// repeated with a larger cap until it has enough or has returned every match.
// A capped search never asks for more than searchResultCap: when that holds
// fewer than want of them, those found are returned and w is told.
// what names the issues searched for in messages.
func searchListItems(w io.Writer, client listClient, projectID, owner, repo string, filters api.SearchFilters, want int, what string) ([]api.ProjectItem, []int, error) {
	fetch := min(want, searchResultCap)
	for {
		issues, err := client.SearchRepositoryIssues(owner, repo, filters, fetch)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to search %s: %w", what, err)
		}
		items, unknown, err := enrichIssuesWithProjectFields(client, projectID, issues)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to enrich issues with project fields: %w", err)
		}
		if fetch <= 0 || len(items) >= want || len(issues) < fetch {
			return items, unknown, nil
		}
		if fetch >= searchResultCap {
			_, _ = fmt.Fprintf(w, "warning: stopped at the first %d matching %s, the most GitHub search returns; there may be more project items\n", searchResultCap, what)
			return items, unknown, nil
		}
		fetch = min(max(2*fetch, 100), searchResultCap)
	}
}

// enrichIssuesWithProjectFields converts issues to ProjectItems and enriches them with project field values.
// This is used when fetching via SearchRepositoryIssues to add project-specific fields (Status, Priority, etc.).
// An issue with no item on the project is left out (#1091). It also returns the
// numbers of the issues whose membership is unknown, which are kept.
func enrichIssuesWithProjectFields(client listClient, projectID string, issues []api.Issue) ([]api.ProjectItem, []int, error) {
	if len(issues) == 0 {
		return nil, nil, nil
	}

	fieldValuesByID, unknown, err := lookupProjectFields(client, projectID, issues)
	if err != nil {
		return nil, nil, err
	}

	// Convert to ProjectItems
	items := make([]api.ProjectItem, 0, len(issues))
	for _, issue := range issues {
		fieldValues, onProject := fieldValuesByID[issue.ID]
		if !onProject {
			continue
		}

		items = append(items, api.ProjectItem{
			ID:          issue.ID,
			Issue:       &issue,
			FieldValues: fieldValues,
		})
	}

	return items, unknown, nil
}

// projectFieldLookup is the part of the list and board clients that reads the
// project fields of searched issues.
type projectFieldLookup interface {
	GetProjectFieldsForIssues(projectID string, issueIDs []string) (map[string][]api.FieldValue, error)
}

// lookupProjectFields returns the field values of the issues that list and
// board show, keyed by issue ID. An issue whose membership cannot be determined
// is shown too: it gets an entry with no field values, and its number is
// returned so the caller can name it (#1091).
func lookupProjectFields(client projectFieldLookup, projectID string, issues []api.Issue) (map[string][]api.FieldValue, []int, error) {
	issueIDs := make([]string, 0, len(issues))
	for _, issue := range issues {
		issueIDs = append(issueIDs, issue.ID)
	}

	values, err := client.GetProjectFieldsForIssues(projectID, issueIDs)
	var unknownErr *api.MembershipUnknownError
	if err != nil && !errors.As(err, &unknownErr) {
		return nil, nil, fmt.Errorf("failed to get project fields: %w", err)
	}
	if unknownErr == nil {
		return values, nil, nil
	}

	unknownIDs := make(map[string]bool, len(unknownErr.IssueIDs))
	for _, id := range unknownErr.IssueIDs {
		unknownIDs[id] = true
	}
	var unknown []int
	for _, issue := range issues {
		if unknownIDs[issue.ID] {
			values[issue.ID] = nil
			unknown = append(unknown, issue.Number)
		}
	}
	return values, unknown, nil
}

// projectItemNumber returns the item's issue number, or 0 without an issue.
func projectItemNumber(item api.ProjectItem) int {
	if item.Issue == nil {
		return 0
	}
	return item.Issue.Number
}

// withUnknown returns the items of all that are in matched or whose membership
// is unknown, in the order of all. Unknown numbers come only from the search of
// one repository, so a number names one item whenever there are any.
func withUnknown[T any](all, matched []T, unknown []int, number func(T) int) []T {
	if len(unknown) == 0 {
		return matched
	}
	keep := make(map[int]bool, len(matched)+len(unknown))
	for _, item := range matched {
		keep[number(item)] = true
	}
	for _, n := range unknown {
		keep[n] = true
	}
	var result []T
	for _, item := range all {
		if keep[number(item)] {
			result = append(result, item)
		}
	}
	return result
}

// warnUnknownMembership names those of the unknown issues that are in shown,
// the items being output.
func warnUnknownMembership[T any](w io.Writer, unknown []int, shown []T, number func(T) int) {
	if len(unknown) == 0 {
		return
	}
	isShown := make(map[int]bool, len(shown))
	for _, item := range shown {
		isShown[number(item)] = true
	}
	var refs []string
	for _, n := range unknown {
		if isShown[n] {
			refs = append(refs, fmt.Sprintf("#%d", n))
		}
	}
	if len(refs) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "warning: could not determine project membership for %s; shown without project fields and not excluded by field filters\n", strings.Join(refs, ", "))
}

// listListAvailableFields prints available JSON fields for the list command
func listListAvailableFields(cmd *cobra.Command) error {
	return listAvailableFields(cmd, listCommandJSONFields)
}

// validateListJSONFlag checks --json and --jq before any config load or API
// call, so `list --json status` fails fast and non-zero instead of after a fetch
// (#926).
func validateListJSONFlag(cmd *cobra.Command, opts *listOptions) error {
	if err := requireJSONValue(cmd); err != nil {
		return err
	}
	if opts.jsonFields == "" {
		// --jq filters the JSON output; without --json it would be ignored.
		if opts.jq != "" {
			return fmt.Errorf("--jq requires --json")
		}
		return nil
	}
	_, err := parseListJSONFields(opts.jsonFields)
	return err
}

// parseListJSONFields parses and validates comma-separated field names
func parseListJSONFields(fieldsStr string) ([]string, error) {
	parts := strings.Split(fieldsStr, ",")
	fields := make([]string, 0, len(parts))

	for _, p := range parts {
		field := strings.TrimSpace(p)
		if field == "" {
			continue
		}

		// Validate field name
		valid := false
		for _, available := range listCommandJSONFields {
			if strings.EqualFold(field, available) {
				fields = append(fields, available) // Use canonical name
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("unknown field %q in --json=%s. Run 'gh pmu list --json-fields' to see available fields", field, fieldsStr)
		}
	}

	if len(fields) == 0 {
		return nil, fmt.Errorf("no valid fields in --json=%s. Run 'gh pmu list --json-fields' to see available fields", fieldsStr)
	}

	return fields, nil
}

// validateJQFilter rejects a --jq value jq would read as an option. A `--`
// terminator before the program is not an option: jq accepts it only from
// 1.7.1, and 1.6 and 1.7.0 exit with a usage error. Source: jq NEWS.md 1.7.1,
// "Allow passing the inline jq script after `--`" (jqlang/jq PR #2919).
func validateJQFilter(jqExpr string) error {
	if strings.HasPrefix(jqExpr, "-") {
		return fmt.Errorf("invalid --jq filter: %q starts with '-'", jqExpr)
	}
	return nil
}

// applyListJQFilter applies a jq filter to JSON data
func applyListJQFilter(data []byte, jqExpr string) ([]byte, error) {
	if err := validateJQFilter(jqExpr); err != nil {
		return nil, err
	}
	jqCmd := exec.Command("jq", jqExpr)
	jqCmd.Stdin = strings.NewReader(string(data))

	output, err := jqCmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("jq error: %s", string(exitErr.Stderr))
		}
		return nil, fmt.Errorf("failed to run jq: %w", err)
	}

	return output, nil
}

// filterListJSONFields filters JSON output to include only specified fields
func filterListJSONFields(items []api.ProjectItem, fields []string) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(items))

	// Create a set of requested fields for quick lookup
	fieldSet := make(map[string]bool)
	for _, f := range fields {
		fieldSet[strings.ToLower(f)] = true
	}

	for _, item := range items {
		if item.Issue == nil {
			continue
		}

		filtered := make(map[string]interface{})

		if fieldSet["number"] {
			filtered["number"] = item.Issue.Number
		}
		if fieldSet["title"] {
			filtered["title"] = item.Issue.Title
		}
		if fieldSet["state"] {
			filtered["state"] = item.Issue.State
		}
		if fieldSet["url"] {
			filtered["url"] = item.Issue.URL
		}
		if fieldSet["repository"] {
			filtered["repository"] = fmt.Sprintf("%s/%s", item.Issue.Repository.Owner, item.Issue.Repository.Name)
		}
		if fieldSet["assignees"] {
			assignees := make([]string, 0, len(item.Issue.Assignees))
			for _, a := range item.Issue.Assignees {
				assignees = append(assignees, a.Login)
			}
			filtered["assignees"] = assignees
		}
		if fieldSet["fieldvalues"] {
			fieldValues := make(map[string]string)
			for _, fv := range item.FieldValues {
				fieldValues[fv.Field] = fv.Value
			}
			filtered["fieldValues"] = fieldValues
		}

		result = append(result, filtered)
	}

	return result
}

// outputListJSON outputs items in JSON format with optional field filtering and jq
func outputListJSON(cmd *cobra.Command, items []api.ProjectItem, opts *listOptions) error {
	// Parse requested fields
	fields, err := parseListJSONFields(opts.jsonFields)
	if err != nil {
		return err
	}

	// Build filtered JSON output
	filteredItems := filterListJSONFields(items, fields)

	// Wrap in items array to match existing format
	output := map[string]interface{}{
		"items": filteredItems,
	}

	out := cmd.OutOrStdout()
	if opts.jq == "" {
		return writeJSON(out, output, "  ")
	}

	var encoded bytes.Buffer
	if err := writeJSON(&encoded, output, "  "); err != nil {
		return err
	}
	data, err := applyListJQFilter(encoded.Bytes(), opts.jq)
	if err != nil {
		return err
	}
	// jq writes the C1 controls in remote text as is, so what a terminal would
	// read is stripped. Output that goes elsewhere keeps its bytes.
	if stdoutIsTerminal() {
		out = controlStripper{out}
	}
	if _, err := fmt.Fprintln(out, string(data)); err != nil {
		return fmt.Errorf("failed to write JSON: %w", err)
	}
	return nil
}

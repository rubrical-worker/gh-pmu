package cmd

import (
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// intakeClient defines the interface for API methods used by intake functions.
// This allows for easier testing with mock implementations.
type intakeClient interface {
	assigneeResolver
	GetProject(owner string, number int) (*api.Project, error)
	SearchIntakeCandidates(owner, repo string, labels []string, projectID string) ([]api.IntakeCandidate, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	BatchAddIssuesToProject(projectID string, issueIDs []string) ([]api.BatchAddResult, error)
	BatchUpdateProjectItemFields(projectID string, updates []api.FieldUpdate, fields []api.ProjectField) ([]api.BatchUpdateResult, error)
}

type intakeOptions struct {
	list     bool
	apply    string
	dryRun   bool
	json     bool
	label    []string
	assignee []string
}

func newIntakeCommand() *cobra.Command {
	opts := &intakeOptions{}

	cmd := &cobra.Command{
		Use:   "intake",
		Short: "Find issues not yet added to the project",
		Long: `Find open issues in configured repositories that are not yet tracked in the project.

This helps ensure all work is captured on your project board.
Choose a mode: --list to list untracked issues, --dry-run to preview what
--apply would add, or --apply to add them. Without a mode, this help is shown.`,
		Aliases: []string{"in"},
		Example: `  # List untracked issues
  gh pmu intake --list

  # Filter by label
  gh pmu intake --list --label bug --label urgent

  # Filter by assignee
  gh pmu intake --list --assignee username

  # Preview what would be added
  gh pmu intake --dry-run

  # Add untracked issues to project (with defaults from config)
  gh pmu intake --apply

  # Add issues and set specific fields (note: --apply= form is required for values)
  gh pmu intake --apply=status:backlog,priority:p1

  # Output as JSON
  gh pmu intake --list --json`,
		// --apply uses NoOptDefVal so `--apply value` treats value as a positional.
		// NoArgs rejects such stray positionals loudly instead of silently ignoring them.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runIntake(cmd, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.list, "list", false, "List untracked issues")
	cmd.Flags().StringVarP(&opts.apply, "apply", "a", "", "Add untracked issues to project (optionally set fields: status:backlog,priority:p1)")
	cmd.Flags().Lookup("apply").NoOptDefVal = " " // Allow --apply without a value (uses config defaults)
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Show what would be added without making changes")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output in JSON format")
	cmd.Flags().StringArrayVarP(&opts.label, "label", "l", nil, "Filter issues by label (can be specified multiple times)")
	cmd.Flags().StringArrayVar(&opts.assignee, "assignee", nil, "Filter issues by assignee (can be specified multiple times)")
	cmd.MarkFlagsMutuallyExclusive("list", "apply")

	return cmd
}

func runIntake(cmd *cobra.Command, opts *intakeOptions) error {
	// No mode selected: show help before any config load or API traffic (#918).
	// --json, --label and --assignee only modify a mode, they do not select one.
	if !opts.list && !opts.dryRun && !cmd.Flags().Changed("apply") {
		return cmd.Help()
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

	if len(cfg.Repositories) == 0 {
		return fmt.Errorf("no repositories configured in .gh-pmu.json")
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runIntakeWithDeps(cmd, opts, cfg, client)
}

// runIntakeWithDeps is the testable implementation of runIntake. It collects
// the untracked issues, then runs the selected mode: dry run, apply or list.
func runIntakeWithDeps(cmd *cobra.Command, opts *intakeOptions, cfg *config.Config, client intakeClient) error {
	// A malformed --apply pair is refused in every mode, before any API call.
	applyFields, err := parseApplyFields(opts.apply)
	if err != nil {
		return err
	}

	// A malformed configured entry is rejected input, as triage treats it
	// (#1063): it fails the same way on every attempt, so the command fails
	// with it, before any repository is searched (#1070).
	for _, repoFullName := range cfg.Repositories {
		if err := checkRepoInput(repoFullName, "configured repository"); err != nil {
			return err
		}
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// A repository whose search fails is skipped, and the failures are returned
	// at the end so the exit code reflects them (#980).
	var failures partialFailures
	untrackedIssues, searched := collectUntracked(cmd, opts, cfg, client, project.ID, &failures)

	// Every repository search failed: there is nothing to report on.
	if searched == 0 && len(failures.steps) > 0 {
		return failures.result("", 0)
	}
	listed := func(n int) string { return fmt.Sprintf("listed %d untracked issue(s)", n) }

	// Apply assignee filter if specified. Resolve first — filterIntakeByAssignee
	// compares logins literally, so @me would match nothing.
	if len(opts.assignee) > 0 {
		resolved, err := client.ResolveAssignees(opts.assignee)
		if err != nil {
			return err
		}
		untrackedIssues = filterIntakeByAssignee(untrackedIssues, resolved)
	}

	// Handle output
	if len(untrackedIssues) == 0 {
		if err := outputIntakeNone(cmd, opts); err != nil {
			return err
		}
		return failures.result(listed(0), searched)
	}

	// Dry run - just show what would be added
	if opts.dryRun {
		if err := outputIntakeDryRun(cmd, opts, untrackedIssues); err != nil {
			return err
		}
		return failures.result(listed(len(untrackedIssues)), searched)
	}

	// Apply - add issues to project
	// Check if apply was specified (could be empty string "" for just --apply, or have key:value pairs)
	if cmd.Flags().Changed("apply") {
		added, failedCount, err := applyIntake(cmd, cfg, applyFields, client, project.ID, untrackedIssues, &failures)
		if err != nil {
			return err
		}
		if err := outputIntakeApplied(cmd, opts, added, failedCount); err != nil {
			return err
		}
		return failures.result(fmt.Sprintf("added %d issue(s) to project", len(added)), len(added))
	}

	// Default - just list untracked issues
	if err := outputIntakeList(cmd, opts, untrackedIssues); err != nil {
		return err
	}
	return failures.result(listed(len(untrackedIssues)), searched)
}

// collectUntracked finds the untracked issues of each configured repository.
// Membership comes from each open issue's own projectItems, never from paging
// the project board (#918). A repository whose search fails is warned about,
// recorded in failures and skipped; the second result counts the repositories
// that were searched.
func collectUntracked(cmd *cobra.Command, opts *intakeOptions, cfg *config.Config, client intakeClient, projectID string, failures *partialFailures) ([]api.Issue, int) {
	var untrackedIssues []api.Issue
	// The warnings quote configured repositories and API errors.
	errOut := controlStripper{cmd.ErrOrStderr()}
	searched := 0
	for _, repoFullName := range cfg.Repositories {
		// Every entry parses, checked in runIntakeWithDeps.
		owner, repo, _ := splitOwnerRepo(repoFullName, "configured repository")

		// Label filtering happens server-side in the search query
		candidates, err := client.SearchIntakeCandidates(owner, repo, opts.label, projectID)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to get issues from %s: %v\n", repoFullName, err)
			failures.add("search "+repoFullName, err)
			continue
		}
		searched++

		for _, candidate := range candidates {
			issue := candidate.Issue
			if candidate.MembershipUnknown {
				_, _ = fmt.Fprintf(errOut, "Warning: #%d in %s belongs to more than 20 projects; could not confirm whether it is on this project, so it is not listed\n",
					issue.Number, repoFullName)
				continue
			}
			if !candidate.InProject {
				issue.Repository = api.Repository{Owner: owner, Name: repo}
				untrackedIssues = append(untrackedIssues, issue)
			}
		}
	}
	return untrackedIssues, searched
}

// applyIntake adds the untracked issues to the project and sets their fields.
// It returns the issues that were added with every field set, and how many
// were not; each of those is warned about and recorded in failures. It
// returns an error when a whole request fails, or when the project cannot take
// one of the field values, in which case nothing is added.
func applyIntake(cmd *cobra.Command, cfg *config.Config, applyFields map[string]string, client intakeClient, projectID string, untrackedIssues []api.Issue, failures *partialFailures) ([]api.Issue, int, error) {
	// Fetch project fields ONCE before the issue loop (#833).
	// Previously each SetProjectItemField call internally fetched fields,
	// causing 1 + 3N API calls for N issues.
	projectFields, err := client.GetProjectFields(projectID)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get project fields: %w", err)
	}
	// Checked before the add: a value the project cannot take would otherwise
	// fail only once the issues were on the board (#1158).
	fieldValues := intakeFieldValues(cfg, applyFields)
	for _, fv := range fieldValues {
		if err := checkFieldWrite(projectFields, fv.name, fv.value); err != nil {
			return nil, 0, fmt.Errorf("nothing was added to the project: %w", err)
		}
	}

	failedIDs := make(map[string]bool)
	itemIssue, err := addIntakeIssues(cmd, client, projectID, untrackedIssues, failedIDs, failures)
	if err != nil {
		return nil, 0, err
	}
	if err := setIntakeFields(cmd, client, projectID, projectFields, fieldValues, itemIssue, failedIDs, failures); err != nil {
		return nil, 0, err
	}

	// An issue counts as added only when it was added and every field was set.
	var added []api.Issue
	for _, issue := range untrackedIssues {
		if !failedIDs[issue.ID] {
			added = append(added, issue)
		}
	}
	return added, len(failedIDs), nil
}

// intakeItem is an issue that was added to the project, with its item ID.
type intakeItem struct {
	itemID string
	issue  api.Issue
}

// addIntakeIssues is phase 1 of an apply: it adds every issue in batched
// requests (#918) and returns the added items in result order. An issue that
// could not be added is warned about, recorded in failures and marked in
// failedIDs.
func addIntakeIssues(cmd *cobra.Command, client intakeClient, projectID string, untrackedIssues []api.Issue, failedIDs map[string]bool, failures *partialFailures) ([]intakeItem, error) {
	issueIDs := make([]string, len(untrackedIssues))
	byID := make(map[string]api.Issue, len(untrackedIssues))
	for i, issue := range untrackedIssues {
		issueIDs[i] = issue.ID
		byID[issue.ID] = issue
	}
	addResults, err := client.BatchAddIssuesToProject(projectID, issueIDs)
	if err != nil {
		return nil, fmt.Errorf("failed to add issues to project: %w", err)
	}

	var items []intakeItem
	for _, result := range addResults {
		issue := byID[result.IssueID]
		if !result.Success {
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Failed to add #%d: %s\n", issue.Number, result.Error)
			failures.add(fmt.Sprintf("add #%d", issue.Number), fmt.Errorf("%s", result.Error))
			failedIDs[issue.ID] = true
			continue
		}
		items = append(items, intakeItem{itemID: result.ItemID, issue: issue})
	}
	return items, nil
}

// setIntakeFields is phase 2 of an apply: it sets fieldValues on the added
// items with the existing batch helper. An issue with a field that could not
// be set is warned about, recorded in failures and marked in failedIDs.
func setIntakeFields(cmd *cobra.Command, client intakeClient, projectID string, projectFields []api.ProjectField, fieldValues []intakeFieldValue, items []intakeItem, failedIDs map[string]bool, failures *partialFailures) error {
	itemIssue := make(map[string]api.Issue, len(items)) // item ID -> issue, for field results
	var updates []api.FieldUpdate
	for _, item := range items {
		itemIssue[item.itemID] = item.issue
		for _, fv := range fieldValues {
			updates = append(updates, api.FieldUpdate{ItemID: item.itemID, FieldName: fv.name, Value: fv.value})
		}
	}
	if len(updates) == 0 {
		return nil
	}

	updateResults, err := client.BatchUpdateProjectItemFields(projectID, updates, projectFields)
	if err != nil {
		return fmt.Errorf("failed to set fields on added issues: %w", err)
	}
	// A whole-batch failure is one error about the batch, not about any
	// issue/field: report it once and count every issue it touched as
	// failed, instead of repeating it per result (#1002, as #956 in move).
	reportedBatchErrs := make(map[string]bool)
	for _, result := range updateResults {
		if !result.BatchFailed {
			continue
		}
		issue := itemIssue[result.ItemID]
		if !failedIDs[issue.ID] {
			failures.add(fmt.Sprintf("set fields on #%d", issue.Number), fmt.Errorf("%s", result.Error))
		}
		failedIDs[issue.ID] = true
		if !reportedBatchErrs[result.Error] {
			reportedBatchErrs[result.Error] = true
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Warning: batch field update failed: %s\n", result.Error)
		}
	}
	for _, result := range updateResults {
		if result.Success || result.BatchFailed {
			continue
		}
		issue := itemIssue[result.ItemID]
		_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Warning: failed to set %s on #%d: %s\n", result.FieldName, issue.Number, result.Error)
		failures.add(fmt.Sprintf("set %s on #%d", result.FieldName, issue.Number), fmt.Errorf("%s", result.Error))
		failedIDs[issue.ID] = true
	}
	return nil
}

// outputIntakeNone reports that there is nothing untracked to show.
func outputIntakeNone(cmd *cobra.Command, opts *intakeOptions) error {
	if !opts.json {
		// Under a filter, untracked issues it left out may remain (#1150).
		if len(opts.label) > 0 || len(opts.assignee) > 0 {
			cmd.Println("No untracked issue matches the filter")
		} else {
			cmd.Println("All issues are already tracked in the project")
		}
		return nil
	}
	// The same document as with issues in it, status included (#1149), so each
	// mode, in the order runIntakeWithDeps takes them, reports its own.
	switch {
	case opts.dryRun:
		return outputIntakeDryRun(cmd, opts, nil)
	case cmd.Flags().Changed("apply"):
		return outputIntakeApplied(cmd, opts, nil, 0)
	default:
		return outputIntakeList(cmd, opts, nil)
	}
}

// outputIntakeDryRun shows what --apply would add.
func outputIntakeDryRun(cmd *cobra.Command, opts *intakeOptions, issues []api.Issue) error {
	if opts.json {
		return outputIntakeJSON(cmd, issues, "dry-run")
	}
	cmd.Printf("Would add %d issue(s) to project:\n\n", len(issues))
	return outputIntakeTable(cmd, issues)
}

// outputIntakeApplied reports the issues --apply added, and how many failed.
func outputIntakeApplied(cmd *cobra.Command, opts *intakeOptions, added []api.Issue, failedCount int) error {
	if opts.json {
		return outputIntakeJSON(cmd, added, "applied")
	}
	cmd.Printf("Added %d issue(s) to project", len(added))
	if failedCount > 0 {
		cmd.Printf(" (%d failed)", failedCount)
	}
	cmd.Println()
	return nil
}

// outputIntakeList lists the untracked issues.
func outputIntakeList(cmd *cobra.Command, opts *intakeOptions, issues []api.Issue) error {
	if opts.json {
		return outputIntakeJSON(cmd, issues, "untracked")
	}
	cmd.Printf("Found %d untracked issue(s):\n\n", len(issues))
	if err := outputIntakeTable(cmd, issues); err != nil {
		return err
	}
	cmd.Println("\nUse --apply to add these issues to the project")
	return nil
}

type intakeFieldValue struct {
	name, value string
}

// intakeFieldValues resolves the fields to set on each added issue: --apply
// key:value pairs first (status and priority resolved through config aliases),
// then config defaults for status and priority when --apply did not set them.
// Keys are sorted so updates are sent in a stable order. Status and priority
// are written to the board fields the config maps them to (#1027).
func intakeFieldValues(cfg *config.Config, applyFields map[string]string) []intakeFieldValue {
	statusFieldName := cfg.GetFieldNameOr("status", "Status")
	priorityFieldName := cfg.GetFieldNameOr("priority", "Priority")

	keys := make([]string, 0, len(applyFields))
	for k := range applyFields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var values []intakeFieldValue
	statusSet, prioritySet := false, false
	for _, field := range keys {
		value := applyFields[field]
		switch strings.ToLower(field) {
		case "status":
			values = append(values, intakeFieldValue{statusFieldName, cfg.ResolveFieldValue("status", value)})
			statusSet = true
		case "priority":
			values = append(values, intakeFieldValue{priorityFieldName, cfg.ResolveFieldValue("priority", value)})
			prioritySet = true
		default:
			values = append(values, intakeFieldValue{field, value})
		}
	}
	if !statusSet && cfg.Defaults.Status != "" {
		values = append(values, intakeFieldValue{statusFieldName, cfg.ResolveFieldValue("status", cfg.Defaults.Status)})
	}
	if !prioritySet && cfg.Defaults.Priority != "" {
		values = append(values, intakeFieldValue{priorityFieldName, cfg.ResolveFieldValue("priority", cfg.Defaults.Priority)})
	}
	return values
}

func outputIntakeTable(cmd *cobra.Command, issues []api.Issue) error {
	rows := [][]string{{"NUMBER", "TITLE", "REPOSITORY", "STATE"}}

	for _, issue := range issues {
		title := truncateString(stripControlChars(issue.Title), 50)
		// Stripped here, not at the writer, so that the columns are measured
		// as they are printed.
		repoName := stripControlChars(fmt.Sprintf("%s/%s", issue.Repository.Owner, issue.Repository.Name))
		rows = append(rows, []string{fmt.Sprintf("#%d", issue.Number), title, repoName, stripControlChars(issue.State)})
	}

	return writeTable(cmd.OutOrStdout(), rows)
}

type intakeJSONOutput struct {
	Status string            `json:"status"`
	Count  int               `json:"count"`
	Issues []intakeJSONIssue `json:"issues"`
}

type intakeJSONIssue struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	State      string `json:"state"`
	URL        string `json:"url"`
	Repository string `json:"repository"`
}

func outputIntakeJSON(cmd *cobra.Command, issues []api.Issue, status string) error {
	output := intakeJSONOutput{
		Status: status,
		Count:  len(issues),
		Issues: make([]intakeJSONIssue, 0, len(issues)),
	}

	for _, issue := range issues {
		output.Issues = append(output.Issues, intakeJSONIssue{
			Number:     issue.Number,
			Title:      issue.Title,
			State:      issue.State,
			URL:        issue.URL,
			Repository: fmt.Sprintf("%s/%s", issue.Repository.Owner, issue.Repository.Name),
		})
	}

	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

// filterIntakeByLabel filters issues to only those with at least one of the specified labels
func filterIntakeByLabel(issues []api.Issue, labels []string) []api.Issue {
	var filtered []api.Issue
	for _, issue := range issues {
		for _, filterLabel := range labels {
			for _, issueLabel := range issue.Labels {
				if strings.EqualFold(issueLabel.Name, filterLabel) {
					filtered = append(filtered, issue)
					goto nextIssue
				}
			}
		}
	nextIssue:
	}
	return filtered
}

// filterIntakeByAssignee filters issues to only those with at least one of the specified assignees
func filterIntakeByAssignee(issues []api.Issue, assignees []string) []api.Issue {
	var filtered []api.Issue
	for _, issue := range issues {
		for _, filterAssignee := range assignees {
			for _, issueAssignee := range issue.Assignees {
				if strings.EqualFold(issueAssignee.Login, filterAssignee) {
					filtered = append(filtered, issue)
					goto nextIssue
				}
			}
		}
	nextIssue:
	}
	return filtered
}

// parseApplyFields parses a comma-separated list of key:value pairs
// Example: "status:backlog,priority:p1" -> {"status": "backlog", "priority": "p1"}
// Blank entries, as a trailing comma leaves, are skipped. Any other entry
// without both a key and a value is an error.
func parseApplyFields(s string) (map[string]string, error) {
	result := make(map[string]string)
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		key, value, found := strings.Cut(pair, ":")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !found || key == "" || value == "" {
			return nil, fmt.Errorf("invalid --apply pair %q: expected key:value", pair)
		}
		result[key] = value
	}
	return result, nil
}

// checkFieldWrite returns why value cannot be written to the project field
// named name, or nil, by the rules the write itself applies: the field name and
// a single select option must match exactly.
func checkFieldWrite(fields []api.ProjectField, name, value string) error {
	i := slices.IndexFunc(fields, func(f api.ProjectField) bool { return f.Name == name })
	if i < 0 {
		return fmt.Errorf("field %q not found in project", name)
	}
	field := fields[i]

	// An organization issue field is written by its own type (#932), and only
	// single select and date ones can be.
	dataType := field.DataType
	if field.IssueField != nil {
		// Cached metadata never drives an issue field write (#917).
		if field.FromCache {
			return fmt.Errorf("field %q is an organization issue field known only from cached .gh-pmu.json metadata, which cannot drive a write; retry when GitHub is reachable", name)
		}
		dataType = field.IssueField.DataType
		if dataType != "SINGLE_SELECT" && dataType != "DATE" {
			return fmt.Errorf("field %q is an organization issue field of kind %s, which cannot be set", name, dataType)
		}
	}
	// An empty value, as a triage config can give, clears a date field and an
	// organization issue field.
	if value == "" && (dataType == "DATE" || field.IssueField != nil) {
		return nil
	}

	switch dataType {
	case "SINGLE_SELECT":
		options := make([]string, 0, len(field.Options))
		for _, option := range field.Options {
			if option.Name == value {
				return nil
			}
			options = append(options, stripControlChars(option.Name))
		}
		return fmt.Errorf("option %q not found for field %q\nAvailable options: %s", value, name, strings.Join(options, ", "))
	case "NUMBER":
		// NaN and the infinities parse but have no JSON form, so neither write
		// can send them.
		if n, err := strconv.ParseFloat(value, 64); err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("invalid number value %q for field %q", value, name)
		}
	case "DATE":
		if _, err := time.Parse("2006-01-02", value); err != nil {
			return fmt.Errorf("invalid date %q for field %q: expected YYYY-MM-DD", value, name)
		}
	case "TEXT":
	case "":
		return fmt.Errorf("field %q has no known type, so it cannot be set", name)
	default:
		return fmt.Errorf("field %q is of type %s, which cannot be set", name, dataType)
	}
	return nil
}

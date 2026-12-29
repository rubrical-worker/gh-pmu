package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// filterClient defines the interface for API methods used by filter functions.
// This allows for easier testing with mock implementations.
type filterClient interface {
	assigneeResolver
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectItems(projectID string, filter *api.ProjectItemsFilter) ([]api.ProjectItem, error)
	GetProjectItemsByIssues(projectID string, refs []api.IssueRef) ([]api.ProjectItem, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	GetRepositoryID(owner, repo string) (string, error)
}

type filterOptions struct {
	status   string
	priority string
	assignee string
	label    string
	json     bool
}

// FilterInput represents the expected JSON input format from gh issue list
type FilterInput struct {
	Number    int     `json:"number"`
	Title     string  `json:"title"`
	State     string  `json:"state"`
	URL       string  `json:"url"`
	Body      string  `json:"body"`
	Labels    []Label `json:"labels"`
	Assignees []User  `json:"assignees"`

	// raw is the object the issue was read from, nil for one built in code.
	raw json.RawMessage
}

// UnmarshalJSON reads the fields filter matches on and keeps the whole object.
func (i *FilterInput) UnmarshalJSON(data []byte) error {
	// FilterInput without this method, under the name a parse error will show.
	type issue FilterInput
	if err := json.Unmarshal(data, (*issue)(i)); err != nil {
		return err
	}
	i.raw = bytes.Clone(data) // the decoder reuses data
	return nil
}

// Label represents a label in the input JSON
type Label struct {
	Name string `json:"name"`
}

// User represents a user/assignee in the input JSON
type User struct {
	Login string `json:"login"`
}

func newFilterCommand() *cobra.Command {
	opts := &filterOptions{}

	cmd := &cobra.Command{
		Use:   "filter",
		Short: "Filter piped issue JSON by project field values",
		Long: `Filter JSON input from 'gh issue list' by project field values.

This command reads issue JSON from stdin and filters based on project board
field values like status and priority. Issues are looked up in the configured
project to determine their field values.

Example:
  gh issue list --repo owner/repo --json number,title,state,url | gh pmu filter --status ready
  gh issue list -R owner/repo --json number,title,url --limit 100 | gh pmu filter --status in_progress --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFilter(cmd, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.status, "status", "s", "", "Filter by status (e.g., backlog, ready, in_progress)")
	cmd.Flags().StringVarP(&opts.priority, "priority", "p", "", "Filter by priority (e.g., p0, p1, p2)")
	cmd.Flags().StringVarP(&opts.assignee, "assignee", "a", "", "Filter by assignee login")
	cmd.Flags().StringVarP(&opts.label, "label", "l", "", "Filter by label name")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output in JSON format (default is table)")

	return cmd
}

// hasPipedInput checks whether the given file has piped (non-terminal) input.
// Returns false if file is nil or Stat fails, to gracefully handle environments
// where os.Stdin.Stat() returns an error (e.g., certain Windows terminals).
func hasPipedInput(f *os.File) bool {
	if f == nil {
		return false
	}
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) == 0
}

func runFilter(cmd *cobra.Command, opts *filterOptions) error {
	// Check if stdin has data
	if !hasPipedInput(os.Stdin) {
		return fmt.Errorf("no input provided - pipe issue JSON from 'gh issue list --json ...'")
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

	return runFilterWithDeps(cmd, opts, cfg, client, os.Stdin)
}

// runFilterWithDeps is the testable implementation of runFilter
func runFilterWithDeps(cmd *cobra.Command, opts *filterOptions, cfg *config.Config, client filterClient, stdin *os.File) error {
	// Resolve --assignee before matching: hasAssignee compares logins literally,
	// so @me would never match anything.
	if opts.assignee != "" {
		resolved, err := client.ResolveAssignee(opts.assignee)
		if err != nil {
			return err
		}
		opts.assignee = resolved
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Read and parse JSON input from stdin using streaming decoder
	var issues []FilterInput
	decoder := json.NewDecoder(stdin)
	if err := decoder.Decode(&issues); err != nil {
		if err == io.EOF {
			return fmt.Errorf("empty input - pipe issue JSON from 'gh issue list --json ...'")
		}
		return fmt.Errorf("failed to parse JSON input: %w\nExpected JSON array from 'gh issue list --json ...'", err)
	}
	if len(issues) == 0 {
		return fmt.Errorf("empty input - pipe issue JSON from 'gh issue list --json ...'")
	}

	// Build IssueRef list for targeted query (optimization)
	// Parse repo info from URLs in the input
	var items []api.ProjectItem
	refs := buildIssueRefsFromInput(issues, cfg)

	if len(refs) == 0 {
		return fmt.Errorf("no repositories configured — cannot build issue refs for targeted query\nConfigure repositories in .gh-pmu.json or provide issues with URL fields")
	}

	// Use targeted query - fetch only the specific issues we need
	items, err = client.GetProjectItemsByIssues(project.ID, refs)
	if err != nil {
		// Fall back to full fetch if targeted query fails
		items, err = client.GetProjectItems(project.ID, nil)
		if err != nil {
			return fmt.Errorf("failed to get project items: %w", err)
		}
	}

	// Index the items by repository and number: the input can name several
	// repositories and the full fetch returns the whole board, so a number
	// alone does not identify an issue (#1137).
	itemsByIssue := make(map[issueKey]api.ProjectItem)
	for _, item := range items {
		if item.Issue != nil {
			repo := item.Issue.Repository
			itemsByIssue[foldedIssueKey(repo.Owner, repo.Name, item.Issue.Number)] = item
		}
	}

	if err := indexRenamedRepos(client, refs, itemsByIssue); err != nil {
		return err
	}

	// The board fields holding status and priority, as the config maps them —
	// the same fields list filters on (#1027, #1056).
	statusFieldName := cfg.GetFieldNameOr("status", "Status")
	priorityFieldName := cfg.GetFieldNameOr("priority", "Priority")

	if opts.status != "" {
		if err := checkFilterValue(cfg, client, project.ID, "status", statusFieldName, opts.status, items); err != nil {
			return err
		}
	}
	if opts.priority != "" {
		if err := checkFilterValue(cfg, client, project.ID, "priority", priorityFieldName, opts.priority, items); err != nil {
			return err
		}
	}

	// Filter issues based on project field values. Empty rather than nil, so
	// that --json prints [] when nothing matches (#1149).
	filtered := []FilterInput{}
	for _, issue := range issues {
		owner, repo, ok := inputIssueRepo(issue, cfg)
		if !ok {
			// No repository to look the issue up in, skip
			continue
		}
		item, exists := itemsByIssue[foldedIssueKey(owner, repo, issue.Number)]
		if !exists {
			// Issue not in project, skip
			continue
		}

		// Apply status filter
		if opts.status != "" {
			targetStatus := cfg.ResolveFieldValue("status", opts.status)
			if !hasFieldValue(item, statusFieldName, targetStatus) {
				continue
			}
		}

		// Apply priority filter
		if opts.priority != "" {
			targetPriority := cfg.ResolveFieldValue("priority", opts.priority)
			if !hasFieldValue(item, priorityFieldName, targetPriority) {
				continue
			}
		}

		// Apply assignee filter (from input JSON, not project)
		if opts.assignee != "" {
			if !hasAssignee(issue, opts.assignee) {
				continue
			}
		}

		// Apply label filter (from input JSON, not project)
		if opts.label != "" {
			if !hasLabel(issue, opts.label) {
				continue
			}
		}

		filtered = append(filtered, issue)
	}

	// Output results
	if opts.json {
		return outputFilterJSON(cmd, filtered)
	}
	return outputFilterTable(cmd, filtered)
}

// checkFilterValue refuses a value known nowhere, which would otherwise read as
// "no matching issues" (#1158). Known is a configured alias or board name
// (ignoring case), a value one of items carries, or an option of the board field:
// the config can be older than the board. The project's fields are fetched only
// when neither the config nor items know the value.
func checkFilterValue(cfg *config.Config, client filterClient, projectID, key, fieldName, value string, items []api.ProjectItem) error {
	for _, name := range cfg.Fields[key].Values {
		if strings.EqualFold(name, value) {
			return nil
		}
	}
	unlisted := cfg.ValidateFieldValue(key, value)
	if unlisted == nil {
		return nil
	}
	for _, item := range items {
		if hasFieldValue(item, fieldName, value) {
			return nil
		}
	}

	fields, err := client.GetProjectFields(projectID)
	if err != nil {
		return fmt.Errorf("failed to get project fields: %w", err)
	}
	if field := findProjectField(fields, fieldName); field != nil {
		for _, option := range field.Options {
			if strings.EqualFold(option.Name, value) {
				return nil
			}
		}
	}
	return unlisted
}

// hasFieldValue checks if a project item has a specific field value
func hasFieldValue(item api.ProjectItem, fieldName, value string) bool {
	for _, fv := range item.FieldValues {
		if strings.EqualFold(fv.Field, fieldName) && strings.EqualFold(fv.Value, value) {
			return true
		}
	}
	return false
}

// hasAssignee checks if an issue has a specific assignee
func hasAssignee(issue FilterInput, assignee string) bool {
	for _, a := range issue.Assignees {
		if strings.EqualFold(a.Login, assignee) {
			return true
		}
	}
	return false
}

// hasLabel checks if an issue has a specific label
func hasLabel(issue FilterInput, label string) bool {
	for _, l := range issue.Labels {
		if strings.EqualFold(l.Name, label) {
			return true
		}
	}
	return false
}

// outputFilterJSON outputs filtered issues as JSON: each as the object it was
// read from, so that every field gh issue list was asked for is kept, not only
// those FilterInput names (#1149).
func outputFilterJSON(cmd *cobra.Command, issues []FilterInput) error {
	objects := make([]any, 0, len(issues))
	for _, issue := range issues {
		if issue.raw != nil {
			objects = append(objects, issue.raw)
		} else {
			objects = append(objects, issue)
		}
	}
	return writeJSON(cmd.OutOrStdout(), objects, "  ")
}

// outputFilterTable outputs filtered issues as a table
func outputFilterTable(cmd *cobra.Command, issues []FilterInput) error {
	if len(issues) == 0 {
		cmd.Println("No matching issues found")
		return nil
	}

	// Simple table output
	w := cmd.OutOrStdout()
	_, _ = fmt.Fprintln(w, "NUMBER\tTITLE\tSTATE")
	for _, issue := range issues {
		title := stripControlChars(issue.Title)
		if len(title) > 50 {
			title = strings.ToValidUTF8(title[:47], "") + "..."
		}
		_, _ = fmt.Fprintf(w, "#%d\t%s\t%s\n", issue.Number, title, stripControlChars(issue.State))
	}
	return nil
}

// foldedIssueKey is the issueKey with owner and repository lowercased, since
// GitHub compares both ignoring case.
func foldedIssueKey(owner, repo string, number int) issueKey {
	return issueKey{owner: strings.ToLower(owner), repo: strings.ToLower(repo), number: number}
}

// indexRenamedRepos also indexes items under the repository name the input
// uses when that is not the name they carry, as after a rename or transfer of
// the repository. Two names are taken to be one repository only when both give
// the same repository ID, so an issue moved on its own proves nothing.
//
// That repository(owner, name) still answers for an old name, with the same ID,
// rests on the checked-in schema (followRenames defaults to true,
// testdata/graphql/schema.docs.graphql), not on a recorded response. The schema
// speaks of renames only, so the same for a transfer is assumed. The tests
// stand a mock in for GitHub.
//
// Each repository name is looked up at most once, and only when another
// repository's items include a number the input asks of it, so the requests do
// not grow with the number of input issues.
func indexRenamedRepos(client filterClient, refs []api.IssueRef, itemsByIssue map[issueKey]api.ProjectItem) error {
	// A repository is keyed as issue number 0.
	carried := make(map[issueKey]bool)
	byNumber := make(map[int][]issueKey)
	for key := range itemsByIssue {
		if key.owner != "" && key.repo != "" {
			carried[foldedIssueKey(key.owner, key.repo, 0)] = true
			byNumber[key.number] = append(byNumber[key.number], key)
		}
	}

	// The ID of each repository looked up, empty when no repository answers.
	ids := make(map[issueKey]string)
	repositoryID := func(repository issueKey) (string, error) {
		if id, known := ids[repository]; known {
			return id, nil
		}
		id, err := client.GetRepositoryID(repository.owner, repository.repo)
		if api.IsNotFound(err) {
			id, err = "", nil
		}
		if err != nil {
			return "", err
		}
		ids[repository] = id
		return id, nil
	}

	for _, ref := range refs {
		asked := foldedIssueKey(ref.Owner, ref.Repo, 0)
		if carried[asked] {
			continue // the items use this name, so it is the current one
		}
		for _, key := range byNumber[ref.Number] {
			askedID, err := repositoryID(asked)
			var itemsID string
			if err == nil && askedID != "" {
				itemsID, err = repositoryID(foldedIssueKey(key.owner, key.repo, 0))
			}
			if err != nil {
				return fmt.Errorf("failed to check whether %s/%s was renamed: %w", asked.owner, asked.repo, err)
			}
			if askedID != "" && itemsID == askedID {
				itemsByIssue[foldedIssueKey(ref.Owner, ref.Repo, ref.Number)] = itemsByIssue[key]
				break
			}
		}
	}
	return nil
}

// inputIssueRepo returns the repository an input issue belongs to: the one its
// URL names, otherwise the first configured repository. ok is false when
// neither gives one.
func inputIssueRepo(issue FilterInput, cfg *config.Config) (owner, repo string, ok bool) {
	// Try to parse repo from URL (format: https://HOST/owner/repo/issues/123)
	owner, repo = parseRepoFromURL(issue.URL)

	// Fall back to first configured repository if URL parsing fails
	if owner == "" || repo == "" {
		if len(cfg.Repositories) > 0 {
			if o, r, err := splitOwnerRepo(cfg.Repositories[0], "configured repository"); err == nil {
				owner, repo = o, r
			}
		}
	}

	return owner, repo, owner != "" && repo != ""
}

// buildIssueRefsFromInput builds IssueRef slice from input issues, resolving
// each one's repository with inputIssueRepo.
func buildIssueRefsFromInput(issues []FilterInput, cfg *config.Config) []api.IssueRef {
	var refs []api.IssueRef

	for _, issue := range issues {
		if issue.Number == 0 {
			continue
		}

		if owner, repo, ok := inputIssueRepo(issue, cfg); ok {
			refs = append(refs, api.IssueRef{
				Owner:  owner,
				Repo:   repo,
				Number: issue.Number,
			})
		}
	}

	return refs
}

// parseRepoFromURL extracts owner and repo from the path of an issue or pull
// request web URL, on github.com or an Enterprise host:
// https://HOST/owner/repo/issues/123
func parseRepoFromURL(url string) (owner, repo string) {
	if url == "" {
		return "", ""
	}

	// Remove protocol prefix
	url = strings.TrimPrefix(url, "https://")
	url = strings.TrimPrefix(url, "http://")

	// Expected format: HOST/owner/repo/issues/123. The kind and the number are
	// both checked so that a REST API URL (HOST/repos/owner/repo/issues/123) is
	// not read as repository repos/owner: in a repository named issues or pull
	// its fourth segment passes, but its fifth is not a number.
	parts := strings.Split(url, "/")
	if len(parts) >= 5 && (parts[3] == "issues" || parts[3] == "pull") &&
		parts[4] != "" && parts[4][0] >= '0' && parts[4][0] <= '9' {
		return parts[1], parts[2]
	}

	return "", ""
}

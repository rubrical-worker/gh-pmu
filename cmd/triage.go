package cmd

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

type triageOptions struct {
	dryRun bool
	json   bool
	list   bool
	repo   string
	query  string
	apply  string
}

// triageClient defines the interface for API methods used by triage functions.
// This allows for easier testing with mock implementations.
type triageClient interface {
	GetRepositoryIssues(owner, repo, state string) ([]api.Issue, error)
	SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error)
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	AddIssueToProject(projectID, issueID string) (string, error)
	AddLabelToIssue(owner, repo, issueID, labelName string) error
	SetProjectItemField(projectID, itemID, fieldName, value string) error
}

func newTriageCommand() *cobra.Command {
	opts := &triageOptions{}

	cmd := &cobra.Command{
		Use:   "triage [config-name]",
		Short: "Bulk process issues matching triage rules",
		Long: `Run triage rules to bulk update issues matching certain criteria.

Triage configurations are defined in .gh-pmu.json under the 'triage' key.
Each triage config has a query to match issues and rules to apply.`,
		Aliases: []string{"tr"},
		Example: `  # List available triage configs
  gh pmu triage --list

  # Preview what a triage rule would do
  gh pmu triage tracked --dry-run

  # Run a triage rule
  gh pmu triage tracked

  # Target a specific repository
  gh pmu triage tracked --repo owner/repo

  # Ad-hoc query without config file
  gh pmu triage --query "is:open -label:triaged" --apply status:backlog

  # Ad-hoc bulk update with multiple fields
  gh pmu triage --query "label:bug" --apply status:in_progress,priority:p1`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTriage(cmd, args, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Show what would be changed without making changes")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output in JSON format")
	cmd.Flags().BoolVarP(&opts.list, "list", "l", false, "List available triage configurations")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Target specific repository (owner/repo format)")
	cmd.Flags().StringVarP(&opts.query, "query", "q", "", "Ad-hoc query (e.g., \"is:open -label:triaged\")")
	cmd.Flags().StringVarP(&opts.apply, "apply", "a", "", "Ad-hoc field updates (e.g., \"status:backlog,priority:p1\")")

	return cmd
}

func runTriage(cmd *cobra.Command, args []string, opts *triageOptions) error {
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

	return runTriageWithDeps(cmd, args, opts, cfg, client)
}

// runTriageWithDeps is the testable implementation of runTriage
func runTriageWithDeps(cmd *cobra.Command, args []string, opts *triageOptions, cfg *config.Config, client triageClient) error {
	// A malformed --repo is rejected before any API call, in every mode.
	if opts.repo != "" {
		if err := checkRepoInput(opts.repo, "--repo"); err != nil {
			return err
		}
	}

	// A config name brings its own query and actions, so --query or --apply
	// beside it would leave one of the two ignored (#1158).
	if len(args) > 0 {
		if opts.query != "" {
			return fmt.Errorf("cannot use --query with a triage config name; give one or the other")
		}
		if opts.apply != "" {
			return fmt.Errorf("cannot use --apply with a triage config name; --apply is for --query")
		}
	}

	// A malformed --apply pair is refused before any API call.
	applyFields, err := parseTriageApplyFields(opts.apply)
	if err != nil {
		return err
	}

	// List mode
	if opts.list {
		return listTriageConfigs(cmd, cfg, opts.json)
	}

	// Ad-hoc mode with --query flag
	if opts.query != "" {
		return runAdHocTriage(cmd, opts, applyFields, cfg, client)
	}

	// Require config name
	if len(args) == 0 {
		return fmt.Errorf("triage config name is required\nUse --list to see available configs, or use --query for ad-hoc triage")
	}

	configName := args[0]
	triageCfg, ok := cfg.Triage[configName]
	if !ok {
		return fmt.Errorf("triage config %q not found\nUse --list to see available configs", configName)
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Search for issues matching the query
	matchingIssues, failures, searchDone, err := searchTriageTargets(client, cfg, triageCfg.Query, opts.repo)
	if err != nil {
		return err
	}

	if len(matchingIssues) == 0 {
		if opts.json {
			if err := outputTriageJSON(cmd, nil, triageSearchStatus("no-matches", failures), configName); err != nil {
				return err
			}
		} else {
			cmd.Printf("No issues match the triage query for %q\n", configName)
		}
		return failures.err(searchDone)
	}

	// Dry run - just show what would be changed
	if opts.dryRun {
		if opts.json {
			if err := outputTriageJSON(cmd, matchingIssues, triageSearchStatus("dry-run", failures), configName); err != nil {
				return err
			}
		} else {
			cmd.Printf("Would process %d issue(s) with triage config %q:\n\n", len(matchingIssues), configName)
			_ = outputTriageTable(cmd, matchingIssues)
			cmd.Println()
			describeTriageActions(cmd, cfg, &triageCfg)
		}
		return failures.err(searchDone)
	}

	return processTriageIssues(cmd, opts, cfg, client, project, matchingIssues, configName, &triageCfg, failures)
}

// searchTriageTargets is searchIssuesForTriage for a command run. It returns
// the repositories that could not be searched as failures, to be reported once
// the rest of the work is done (#1133), with searchDone naming what was
// searched. Its error is one that leaves no work to do.
func searchTriageTargets(client triageClient, cfg *config.Config, query, targetRepo string) (issues []api.Issue, failures partialFailures, searchDone string, err error) {
	issues, err = searchIssuesForTriage(client, cfg, query, targetRepo)
	var partial *api.PartialSuccessError
	if errors.As(err, &partial) {
		return issues, partialFailures{steps: partial.Steps, first: partial.Err}, partial.Done, nil
	}
	if err != nil {
		return nil, failures, "", fmt.Errorf("failed to search issues: %w", err)
	}
	return issues, failures, "", nil
}

// processTriageIssues applies tc to each issue and writes the summary, for a
// named triage config and for ad-hoc triage alike (configName "ad-hoc"). A
// field update the project cannot take is refused before any issue is touched.
// Per-issue failures are reported as they happen and returned at the end, with
// those in searchFailures, so the exit code reflects them (#980). An issue is
// either processed or failed: there is no third outcome to count. A processed
// issue may still lack a label, which is a failure of its own (#1133).
func processTriageIssues(cmd *cobra.Command, opts *triageOptions, cfg *config.Config, client triageClient, project *api.Project, issues []api.Issue, configName string, tc *config.Triage, searchFailures ...partialFailures) error {
	// At most one: the repositories the search for these issues could not reach.
	var failures partialFailures
	for _, f := range searchFailures {
		failures = f
	}
	var processedIssues []api.Issue
	var failedNumbers []int

	if err := checkTriageFields(client, cfg, project.ID, tc); err != nil {
		return err
	}

	for _, issue := range issues {
		if err := applyTriageRules(client, cfg, project, &issue, tc, &failures); err != nil {
			_, _ = fmt.Fprintf(controlStripper{cmd.ErrOrStderr()}, "Failed to process #%d: %v\n", issue.Number, err)
			failures.add(fmt.Sprintf("triage #%d", issue.Number), err)
			failedNumbers = append(failedNumbers, issue.Number)
			continue
		}

		processedIssues = append(processedIssues, issue)
		// --json writes only the JSON document to stdout (#963).
		if !opts.json {
			cmd.Printf("Processed #%d: %s\n", issue.Number, stripControlChars(issue.Title))
		}
	}

	processed, failed := len(processedIssues), len(failedNumbers)

	// Summary
	if opts.json {
		if err := outputTriageCompletionJSON(cmd, processedIssues, failedNumbers, len(failures.steps) > 0, configName); err != nil {
			return err
		}
	} else {
		cmd.Printf("\nTriage complete: %d processed", processed)
		if failed > 0 {
			cmd.Printf(", %d failed", failed)
		}
		cmd.Println()
	}

	return failures.result(fmt.Sprintf("triaged %d issue(s)", processed), processed)
}

// checkTriageFields refuses a triage rule with a field name or value the
// project cannot take, before anything is written: applyTriageRules would
// otherwise find it only once the issue was on the board (#1158).
func checkTriageFields(client triageClient, cfg *config.Config, projectID string, tc *config.Triage) error {
	if len(tc.Apply.Fields) == 0 {
		return nil
	}
	fields, err := client.GetProjectFields(projectID)
	if err != nil {
		return fmt.Errorf("failed to get project fields: %w", err)
	}
	for _, key := range sortedKeys(tc.Apply.Fields) {
		if err := checkFieldWrite(fields, cfg.GetFieldName(key), cfg.ResolveFieldValue(key, tc.Apply.Fields[key])); err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
	}
	return nil
}

func listTriageConfigs(cmd *cobra.Command, cfg *config.Config, jsonOutput bool) error {
	if len(cfg.Triage) == 0 {
		if jsonOutput {
			return writeJSON(cmd.OutOrStdout(), map[string]interface{}{"configs": []interface{}{}}, "  ")
		}
		cmd.Println("No triage configurations defined in .gh-pmu.json")
		return nil
	}

	if jsonOutput {
		type triageConfigJSON struct {
			Name        string            `json:"name"`
			Query       string            `json:"query"`
			ApplyLabels []string          `json:"applyLabels,omitempty"`
			ApplyFields map[string]string `json:"applyFields,omitempty"`
		}

		configs := make([]triageConfigJSON, 0, len(cfg.Triage))
		for _, name := range sortedKeys(cfg.Triage) {
			tc := cfg.Triage[name]
			configs = append(configs, triageConfigJSON{
				Name:        name,
				Query:       tc.Query,
				ApplyLabels: tc.Apply.Labels,
				ApplyFields: tc.Apply.Fields,
			})
		}

		return writeJSON(cmd.OutOrStdout(), map[string]interface{}{"configs": configs}, "  ")
	}

	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAME\tQUERY\tACTIONS")

	for _, name := range sortedKeys(cfg.Triage) {
		tc := cfg.Triage[name]
		// Everything here is .gh-pmu.json text: stripped before the query is
		// cut and before the columns are measured.
		actions := stripControlChars(describeActions(&tc))
		query := stripControlChars(tc.Query)
		if len(query) > 40 {
			query = strings.ToValidUTF8(query[:37], "") + "..."
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", stripControlChars(name), query, actions)
	}

	return w.Flush()
}

// sortedKeys returns the keys of m, sorted: the order triage configs are listed
// in, and their fields applied, listed and described in, on every run.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func describeActions(tc *config.Triage) string {
	var actions []string

	if len(tc.Apply.Labels) > 0 {
		actions = append(actions, fmt.Sprintf("labels: %s", strings.Join(tc.Apply.Labels, ", ")))
	}

	for _, field := range sortedKeys(tc.Apply.Fields) {
		actions = append(actions, fmt.Sprintf("%s: %s", field, tc.Apply.Fields[field]))
	}

	if len(actions) == 0 {
		return "none"
	}

	return strings.Join(actions, "; ")
}

func describeTriageActions(cmd *cobra.Command, cfg *config.Config, tc *config.Triage) {
	// Labels and field values come from .gh-pmu.json.
	out := controlStripper{cmd.OutOrStderr()}
	cmd.Println("Actions to apply:")

	if len(tc.Apply.Labels) > 0 {
		_, _ = fmt.Fprintf(out, "  • Add labels: %s\n", strings.Join(tc.Apply.Labels, ", "))
	}

	for _, field := range sortedKeys(tc.Apply.Fields) {
		resolved := cfg.ResolveFieldValue(field, tc.Apply.Fields[field])
		_, _ = fmt.Fprintf(out, "  • Set %s: %s\n", field, resolved)
	}

}

// triageQueryFilters holds parsed query components for triage searches
type triageQueryFilters struct {
	state         string   // "open", "closed", or "all"; "open" when the query names none
	stateSet      bool     // true when a state token (see triageStateToken) set state; the last one wins
	labels        []string // positive label filters (label:X)
	negatedLabels []string // negative label filters (-label:X)
	// search holds, in query order, the tokens sent as SearchFilters.Search:
	// the -label:X tokens (SearchFilters has no field for them) and every
	// token this command does not evaluate itself.
	search []string
	// searchOnly is true when the query has a token only the Search API can
	// evaluate. See listingCanEvaluate for what stands in for a failed search.
	searchOnly bool
	// unappliedScope holds the query's repo:, org:, user: and owner: tokens.
	// They are neither forwarded nor evaluated: the repositories searched are
	// the configured ones.
	unappliedScope []string
}

// listingCanEvaluate reports whether GetRepositoryIssues can stand in for a
// failed search. The listing filters on state and returns issues without
// their labels (#1029), so it can evaluate a query made of state tokens only:
// against it -label:X would pass every issue and label:X none, and a
// search-only token is not evaluated at all.
func (f triageQueryFilters) listingCanEvaluate() bool {
	return !f.searchOnly && len(f.labels) == 0 && len(f.negatedLabels) == 0
}

// splitTriageQuery splits a query on whitespace, keeping a double-quoted
// phrase (`"login crash"`, `label:"good first issue"`) in one token with its
// inner whitespace intact. A quote with no closing partner (#1051) is
// dropped, and the query after it is split as usual: kept, it would join the
// rest of the query into one token whose state and label tokens are never
// evaluated, and reach the Search API as a phrase left open over the
// qualifiers the search appends.
func splitTriageQuery(query string) []string {
	// With an odd number of quotes, the last one is the unterminated opener.
	stray := -1
	if strings.Count(query, `"`)%2 == 1 {
		stray = strings.LastIndex(query, `"`)
	}
	var tokens []string
	var current strings.Builder
	inQuote := false
	for i, r := range query {
		if i == stray {
			continue
		}
		if r == '"' {
			inQuote = !inQuote
		}
		if !inQuote && unicode.IsSpace(r) {
			if current.Len() > 0 {
				tokens = append(tokens, current.String())
				current.Reset()
			}
			continue
		}
		current.WriteRune(r)
	}
	if current.Len() > 0 {
		tokens = append(tokens, current.String())
	}
	return tokens
}

// isPlainTriageLabel reports whether a label: value names exactly one label
// that SearchFilters.Labels and the client-side filter can carry. A quoted
// value, or a comma-separated list (GitHub reads that as "any of"), is left
// to the Search API.
func isPlainTriageLabel(name string) bool {
	return name != "" && !strings.ContainsAny(name, "\"\\,")
}

// triageStateToken returns the state a whole token names: is:/state: with
// open, closed or all, in any letter case, and the negations -is:open (closed)
// and -is:closed (open). SearchRepositoryIssues adds its own is:open or
// is:closed from SearchFilters.State, so every such token is resolved here
// and none is forwarded, where it would contradict the one the search adds.
// "-is:all" and "-state:all" name no state ("all" is this command's own word,
// not GitHub's) and are not state tokens.
func triageStateToken(token string) (string, bool) {
	switch strings.ToLower(token) {
	case "is:open", "state:open", "-is:closed", "-state:closed":
		return "open", true
	case "is:closed", "state:closed", "-is:open", "-state:open":
		return "closed", true
	case "is:all", "state:all":
		return "all", true
	}
	return "", false
}

// triageScopeQualifiers are the qualifiers that choose which repositories a
// search covers. SearchRepositoryIssues adds repo:<owner>/<name> itself, and
// GitHub reads any of these beside it as "either" (#1054).
var triageScopeQualifiers = []string{"repo:", "org:", "user:", "owner:"}

// isTriageScopeToken reports whether a token is a repository-scope qualifier
// (repo:, org:, user: or owner:), negated or not, in any letter case.
func isTriageScopeToken(token string) bool {
	lower := strings.ToLower(strings.TrimPrefix(token, "-"))
	for _, prefix := range triageScopeQualifiers {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// parseTriageQuery splits a triage query into the parts this command
// evaluates itself (state, label:X, -label:X), the scope qualifiers (repo:,
// org:, user:, owner:) it does not apply, and the parts it hands to the Search
// API. Each part is recognized as a whole token, never as a substring of the
// query:
// "is:closedish" and "author:is:all" are not states.
func parseTriageQuery(query string) triageQueryFilters {
	filters := triageQueryFilters{
		state:         "open",
		labels:        []string{},
		negatedLabels: []string{},
	}

	for _, token := range splitTriageQuery(query) {
		state, isState := triageStateToken(token)
		switch {
		case isState:
			filters.state, filters.stateSet = state, true
		case isTriageScopeToken(token):
			// Not forwarded: the search adds repo:<owner>/<name> for each
			// repository it searches, and GitHub reads a second repo:, org:,
			// user: or owner: qualifier beside it as "either", which would
			// select issues from a repository outside the configured ones.
			// searchIssuesForTriage reports it.
			filters.unappliedScope = append(filters.unappliedScope, token)
		case strings.HasPrefix(token, "-label:") && isPlainTriageLabel(strings.TrimPrefix(token, "-label:")):
			filters.negatedLabels = append(filters.negatedLabels, strings.TrimPrefix(token, "-label:"))
			filters.search = append(filters.search, token)
		case strings.HasPrefix(token, "label:") && isPlainTriageLabel(strings.TrimPrefix(token, "label:")):
			filters.labels = append(filters.labels, strings.TrimPrefix(token, "label:"))
		default:
			// Everything else — another qualifier (assignee:, -has:, is:issue,
			// ...) or free text — is not evaluated here. It goes to the Search
			// API unchanged, and GitHub decides what it means.
			//
			// That includes a qualifier GitHub does not act on. The default
			// query init writes is "is:issue is:open -has:estimate"; checked
			// live, read-only, on 2026-12-06 during the review of #1028,
			// GitHub issue search (REST search/issues and GraphQL search)
			// returned the same count, 35, for "is:issue is:open",
			// "is:issue is:open -has:estimate" and "is:issue is:open
			// has:estimate": it accepts has:estimate without error and
			// ignores it, so forwarding it neither fails the search nor
			// changes what that query selects.
			filters.search = append(filters.search, token)
			filters.searchOnly = true
		}
	}

	return filters
}

func searchIssuesForTriage(client triageClient, cfg *config.Config, query string, targetRepo string) ([]api.Issue, error) {
	// Determine which repositories to search
	repos, source := cfg.Repositories, "configured repository"
	if targetRepo != "" {
		if err := checkRepoInput(targetRepo, "--repo"); err != nil {
			return nil, err
		}
		repos, source = []string{targetRepo}, "--repo"
	}

	// Parse query to extract filters
	queryFilters := parseTriageQuery(query)

	// A scope qualifier does not choose the repositories; say so once, rather
	// than drop it silently.
	if len(queryFilters.unappliedScope) > 0 {
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: query qualifier %s is not applied; searching %s (use --repo to target one repository)\n",
			strings.Join(queryFilters.unappliedScope, " "), strings.Join(repos, ", "))
	}

	// A malformed configured entry is rejected input, like a repository the
	// validators reject: it fails the same way on every attempt, so the command
	// fails with it, before any repository is searched (#1063).
	for _, repoFullName := range repos {
		if err := checkRepoInput(repoFullName, source); err != nil {
			return nil, err
		}
	}

	var allIssues []api.Issue
	// Track per-repo outcomes so a total failure is surfaced instead of silently
	// returning an empty result (which reads as "no issues match").
	attempted := 0
	failed := 0
	var searches partialFailures

	for _, repoFullName := range repos {
		attempted++
		// Every entry parses, checked above.
		owner, repo, _ := splitOwnerRepo(repoFullName, source)

		// Every query goes to the Search API: it is the only place the parts
		// of the query this command does not evaluate itself are applied.
		searchFilters := api.SearchFilters{
			State:  queryFilters.state,
			Labels: queryFilters.labels,
			Search: strings.Join(queryFilters.search, " "),
		}

		issues, err := client.SearchRepositoryIssues(owner, repo, searchFilters, 0)
		if err != nil {
			if errors.Is(err, api.ErrInvalidInput) {
				// Rejected input, not an outage: it fails the same way on
				// every attempt, and the listing would run on a query or a
				// repository the search refused. The command fails with it.
				return nil, fmt.Errorf("cannot search issues in %s/%s: %w", owner, repo, err)
			}

			// Reported whether or not the listing below stands in for it.
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to search issues in %s/%s: %v\n", owner, repo, err)
			if !queryFilters.listingCanEvaluate() {
				// Using the listing here would select issues the query
				// excludes, so this repository is a failure instead.
				failed++
				searches.add("search "+repoFullName, err)
				continue
			}

			// State alone can be filtered client-side: list the repository's
			// issues instead.
			issues, err = client.GetRepositoryIssues(owner, repo, queryFilters.state)
			if err != nil {
				_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to fetch issues from %s/%s: %v\n", owner, repo, err)
				failed++
				searches.add("search "+repoFullName, err)
				continue
			}
		}

		// The Search API has already applied state and labels; on its results
		// this is a cross-check, on the listing fallback it is the state filter.
		for _, issue := range issues {
			if matchesTriageQuery(issue, query) {
				allIssues = append(allIssues, issue)
			}
		}
	}

	// If every targeted repository failed, surface an error rather than reporting
	// "no issues match" — the caller (and any script) must be able to tell a real
	// outage from a genuinely empty result.
	if attempted > 0 && failed == attempted {
		return nil, fmt.Errorf("failed to query all %d targeted repositories", attempted)
	}

	// Some failed: the issues of the others are returned with a
	// PartialSuccessError naming the ones that did (#1133).
	return allIssues, searches.err(fmt.Sprintf("searched %d of %d repositories", attempted-failed, attempted))
}

func matchesTriageQuery(issue api.Issue, query string) bool {
	// Checks the parts of the query this command evaluates itself: state and
	// plain label:X / -label:X tokens. Everything else is the Search API's.
	// Label names compare ignoring case, as GitHub's label: qualifier does,
	// so the cross-check keeps what the search returned (#1052).
	filters := parseTriageQuery(query)

	// Negative label: issue must NOT have this label
	for _, labelName := range filters.negatedLabels {
		for _, label := range issue.Labels {
			if strings.EqualFold(label.Name, labelName) {
				return false
			}
		}
	}

	// Positive label: issue MUST have this label
	for _, labelName := range filters.labels {
		found := false
		for _, label := range issue.Labels {
			if strings.EqualFold(label.Name, labelName) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	// Check state, when a whole token named one
	if filters.stateSet {
		if filters.state == "open" && issue.State != "OPEN" {
			return false
		}
		if filters.state == "closed" && issue.State != "CLOSED" {
			return false
		}
	}

	return true
}

// applyTriageRules adds the issue to the project and applies tc's labels and
// fields to it. A label that cannot be added does not stop the rest: it is
// warned about and added to each of labelFailures.
func applyTriageRules(client triageClient, cfg *config.Config, project *api.Project, issue *api.Issue, tc *config.Triage, labelFailures ...*partialFailures) error {
	// First, ensure issue is in the project
	itemID, err := ensureIssueInProject(client, project.ID, issue.ID)
	if err != nil {
		return fmt.Errorf("failed to add issue to project: %w", err)
	}

	// Apply labels
	if len(tc.Apply.Labels) > 0 {
		for _, label := range tc.Apply.Labels {
			if err := api.WithRetry(func() error {
				return client.AddLabelToIssue(issue.Repository.Owner, issue.Repository.Name, issue.ID, label)
			}, 3); err != nil {
				// Warn and carry on: the issue's other updates still apply. The
				// command fails once they have (#1133).
				_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to apply label %q to #%d after retries: %v\n", label, issue.Number, err)
				for _, failures := range labelFailures {
					failures.add(fmt.Sprintf("add label %q to #%d", label, issue.Number), err)
				}
			}
		}
	}

	// Apply fields
	for _, field := range sortedKeys(tc.Apply.Fields) {
		fieldName := cfg.GetFieldName(field)
		resolvedValue := cfg.ResolveFieldValue(field, tc.Apply.Fields[field])

		if err := api.WithRetry(func() error {
			return client.SetProjectItemField(project.ID, itemID, fieldName, resolvedValue)
		}, 3); err != nil {
			return fmt.Errorf("failed to set %s: %w", field, err)
		}
	}

	return nil
}

func ensureIssueInProject(client triageClient, projectID, issueID string) (string, error) {
	// Try to add - if already exists, this should return the existing item ID
	itemID, err := client.AddIssueToProject(projectID, issueID)
	if err != nil {
		// If error mentions already exists, try to find existing item
		if strings.Contains(err.Error(), "already") {
			// For now, just return the error - we'd need a query to find existing item
			return "", err
		}
		return "", err
	}
	return itemID, nil
}

func outputTriageTable(cmd *cobra.Command, issues []api.Issue) error {
	rows := [][]string{{"NUMBER", "TITLE", "STATE", "LABELS"}}

	for _, issue := range issues {
		title := truncateString(stripControlChars(issue.Title), 45)

		var labels []string
		for _, l := range issue.Labels {
			labels = append(labels, stripControlChars(l.Name))
		}
		labelStr := strings.Join(labels, ", ")
		if labelStr == "" {
			labelStr = "-"
		}

		rows = append(rows, []string{fmt.Sprintf("#%d", issue.Number), title, stripControlChars(issue.State), labelStr})
	}

	return writeTable(cmd.OutOrStdout(), rows)
}

type triageJSONOutput struct {
	Status     string            `json:"status"`
	ConfigName string            `json:"configName"`
	Count      int               `json:"count"`
	Issues     []triageJSONIssue `json:"issues"`
	// Set only on the post-run summary (outputTriageCompletionJSON); the
	// no-matches and dry-run documents omit them.
	ProcessedCount *int   `json:"processedCount,omitempty"`
	FailedCount    *int   `json:"failedCount,omitempty"`
	Failed         *[]int `json:"failed,omitempty"`
}

type triageJSONIssue struct {
	Number int      `json:"number"`
	Title  string   `json:"title"`
	State  string   `json:"state"`
	URL    string   `json:"url"`
	Labels []string `json:"labels"`
}

func outputTriageJSON(cmd *cobra.Command, issues []api.Issue, status, configName string) error {
	return encodeTriageJSON(cmd, newTriageJSONOutput(issues, status, configName))
}

// triageSearchStatus is the status of a document written without processing
// anything: status, or "partial" when a repository could not be searched, which
// the exit code reports too (#1133).
func triageSearchStatus(status string, failures partialFailures) string {
	if len(failures.steps) > 0 {
		return "partial"
	}
	return status
}

// outputTriageCompletionJSON writes the post-run summary. issues lists only
// the issues that were processed; failed names the issues that were not, and
// incomplete says that some step of the run failed. The status agrees with the
// exit code failures.result returns (#1004): "completed" when nothing failed,
// "failed" when every issue failed, "partial" when anything else did.
func outputTriageCompletionJSON(cmd *cobra.Command, processed []api.Issue, failed []int, incomplete bool, configName string) error {
	status := "completed"
	switch {
	case len(failed) > 0 && len(processed) == 0:
		status = "failed"
	case incomplete:
		status = "partial"
	}
	if failed == nil {
		failed = []int{}
	}

	output := newTriageJSONOutput(processed, status, configName)
	processedCount, failedCount := len(processed), len(failed)
	output.ProcessedCount = &processedCount
	output.FailedCount = &failedCount
	output.Failed = &failed
	return encodeTriageJSON(cmd, output)
}

func newTriageJSONOutput(issues []api.Issue, status, configName string) triageJSONOutput {
	output := triageJSONOutput{
		Status:     status,
		ConfigName: configName,
		Count:      len(issues),
		Issues:     make([]triageJSONIssue, 0, len(issues)),
	}

	for _, issue := range issues {
		labels := make([]string, 0, len(issue.Labels))
		for _, l := range issue.Labels {
			labels = append(labels, l.Name)
		}

		output.Issues = append(output.Issues, triageJSONIssue{
			Number: issue.Number,
			Title:  issue.Title,
			State:  issue.State,
			URL:    issue.URL,
			Labels: labels,
		})
	}
	return output
}

func encodeTriageJSON(cmd *cobra.Command, output triageJSONOutput) error {
	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

// runAdHocTriage runs a triage operation using --query and --apply flags instead of a config file entry
func runAdHocTriage(cmd *cobra.Command, opts *triageOptions, applyFields map[string]string, cfg *config.Config, client triageClient) error {
	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Search for issues matching the ad-hoc query
	matchingIssues, failures, searchDone, err := searchTriageTargets(client, cfg, opts.query, opts.repo)
	if err != nil {
		return err
	}

	if len(matchingIssues) == 0 {
		if opts.json {
			if err := outputTriageJSON(cmd, nil, triageSearchStatus("no-matches", failures), "ad-hoc"); err != nil {
				return err
			}
		} else {
			cmd.Println("No issues match the query")
		}
		return failures.err(searchDone)
	}

	// Ad-hoc triage is a triage config with only fields to apply: --apply
	// carries no labels.
	adHocCfg := config.Triage{
		Query: opts.query,
		Apply: config.TriageApply{Fields: applyFields},
	}

	// Dry run - show what would be changed
	if opts.dryRun {
		if opts.json {
			if err := outputTriageJSON(cmd, matchingIssues, triageSearchStatus("dry-run", failures), "ad-hoc"); err != nil {
				return err
			}
		} else {
			cmd.Printf("Would process %d issue(s) with query %q:\n\n", len(matchingIssues), opts.query)
			_ = outputTriageTable(cmd, matchingIssues)
			cmd.Println()
			if len(adHocCfg.Apply.Fields) > 0 {
				describeTriageActions(cmd, cfg, &adHocCfg)
			}
		}
		return failures.err(searchDone)
	}

	return processTriageIssues(cmd, opts, cfg, client, project, matchingIssues, "ad-hoc", &adHocCfg, failures)
}

// parseTriageApplyFields parses triage's --apply, which is written as intake's.
func parseTriageApplyFields(s string) (map[string]string, error) {
	return parseApplyFields(s)
}

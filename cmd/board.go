package cmd

import (
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/mattn/go-runewidth"
	"github.com/rivo/uniseg"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// boardClient defines the interface for API methods used by board functions.
// This allows for easier testing with mock implementations.
type boardClient interface {
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectItemsForBoard(projectID string, filter *api.BoardItemsFilter) ([]api.BoardItem, error)
	// Search API methods for optimized queries
	SearchRepositoryIssues(owner, repo string, filters api.SearchFilters, limit int) ([]api.Issue, error)
	GetProjectFieldsForIssues(projectID string, issueIDs []string) (map[string][]api.FieldValue, error)
}

type boardOptions struct {
	status   string
	priority string
	state    string // Issue state filter: "open", "closed", or "all"
	limit    int
	noBorder bool
	json     bool
	repo     string
}

// Box drawing characters
const (
	boardTopLeft     = "┌"
	boardTopRight    = "┐"
	boardBottomLeft  = "└"
	boardBottomRight = "┘"
	boardHorizontal  = "─"
	boardVertical    = "│"
	boardTopTee      = "┬"
	boardBottomTee   = "┴"
	boardCross       = "┼"
	boardLeftTee     = "├"
	boardRightTee    = "┤"
)

func newBoardCommand() *cobra.Command {
	opts := &boardOptions{
		limit: 10,
		state: "open", // Default to open issues only
	}

	cmd := &cobra.Command{
		Use:   "board",
		Short: "Display issues in a columnar board view",
		Long: `Display issues grouped by status in a terminal board view.

Shows issues organized in columns by their status field, similar to
a Kanban board. Each column displays issue numbers and truncated titles.

Examples:
  # Show full board with all status columns (open issues only, default)
  gh pmu board

  # Include closed issues
  gh pmu board --state all

  # Show only closed issues
  gh pmu board --state closed

  # Show only a single status column
  gh pmu board --status in_progress

  # Filter by priority across all columns
  gh pmu board --priority p0

  # Limit items per column
  gh pmu board --limit 5

  # Output without borders (simpler display)
  gh pmu board --no-border

  # Output as JSON grouped by status
  gh pmu board --json

  # Show board for a different repository
  gh pmu board --repo owner/other-repo`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBoard(cmd, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.status, "status", "s", "", "Show only specified status column")
	cmd.Flags().StringVarP(&opts.priority, "priority", "p", "", "Filter by priority")
	cmd.Flags().StringVar(&opts.state, "state", "open", "Filter by issue state: open, closed, or all")
	cmd.Flags().IntVarP(&opts.limit, "limit", "n", 10, "Limit issues per column")
	cmd.Flags().BoolVar(&opts.noBorder, "no-border", false, "Display without box borders")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output as JSON grouped by status")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Filter by repository (owner/repo format)")

	return cmd
}

func runBoard(cmd *cobra.Command, opts *boardOptions) error {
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

	return runBoardWithDeps(cmd, opts, cfg, client)
}

// runBoardWithDeps is the testable implementation of runBoard
func runBoardWithDeps(cmd *cobra.Command, opts *boardOptions, cfg *config.Config, client boardClient) error {
	// Validate --state up front so an invalid value fails loudly instead of
	// silently filtering out every item and rendering an empty board. The value
	// is read in any letter case; only the lowercased one is used from here on.
	state := strings.ToLower(opts.state)
	switch state {
	case "", "open", "closed", "all":
		// valid
	default:
		return fmt.Errorf("invalid --state %q: must be one of open, closed, all", opts.state)
	}

	// Determine repository filter (--repo flag takes precedence over config),
	// before any API call so that a malformed one is rejected first.
	repoOwner, repoName, err := resolveRepoFilter(cfg, opts.repo)
	if err != nil {
		return err
	}

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	repoFilter := ""
	if repoOwner != "" {
		repoFilter = repoOwner + "/" + repoName
	}

	var items []api.BoardItem
	var unknown []int // issues shown without a determined project membership

	// The board fields holding status and priority, as the config maps them
	// (#1027); both query strategies below read the same two fields.
	statusFieldName := cfg.GetFieldNameOr("status", "Status")
	priorityFieldName := cfg.GetFieldNameOr("priority", "Priority")

	// Determine query strategy based on repo availability
	// When repo is available: always use SearchRepositoryIssues (optimized)
	//   - "all" state: dual calls (open + closed) merged
	//   - "open"/"closed": single call
	// When no repo: fall back to GetProjectItemsForBoard (full project scan)
	useSearchAPI := repoFilter != ""

	if useSearchAPI {
		if state == "all" {
			// Dual-call strategy: fetch open and closed separately, then merge
			openIssues, err := client.SearchRepositoryIssues(repoOwner, repoName, api.SearchFilters{State: "open"}, 0)
			if err != nil {
				return fmt.Errorf("failed to search open issues: %w", err)
			}
			closedIssues, err := client.SearchRepositoryIssues(repoOwner, repoName, api.SearchFilters{State: "closed"}, 0)
			if err != nil {
				return fmt.Errorf("failed to search closed issues: %w", err)
			}

			allIssues := append(openIssues, closedIssues...)
			items, unknown, err = enrichIssuesToBoardItems(client, project.ID, allIssues, repoFilter, statusFieldName, priorityFieldName)
			if err != nil {
				return fmt.Errorf("failed to enrich issues: %w", err)
			}
		} else {
			// Single-call strategy
			searchFilters := api.SearchFilters{
				State: state,
			}

			issues, err := client.SearchRepositoryIssues(repoOwner, repoName, searchFilters, 0)
			if err != nil {
				return fmt.Errorf("failed to search issues: %w", err)
			}

			items, unknown, err = enrichIssuesToBoardItems(client, project.ID, issues, repoFilter, statusFieldName, priorityFieldName)
			if err != nil {
				return fmt.Errorf("failed to enrich issues: %w", err)
			}
		}
	} else {
		// Fallback: Use GetProjectItemsForBoard when no repo filter available
		items, err = client.GetProjectItemsForBoard(project.ID, &api.BoardItemsFilter{
			StatusField:   statusFieldName,
			PriorityField: priorityFieldName,
		})
		if err != nil {
			return fmt.Errorf("failed to get project items: %w", err)
		}
		warnTruncatedBoardItems(cmd.ErrOrStderr(), items)

		// Apply state filter client-side (only needed for fallback path)
		if state != "" && state != "all" {
			items = filterBoardItemsByState(items, state)
		}
	}

	// Apply priority filter if specified. An issue whose membership is unknown
	// has no priority to test, so it is kept.
	if opts.priority != "" {
		targetPriority := cfg.ResolveFieldValue("priority", opts.priority)
		items = withUnknown(items, filterBoardItemsByPriority(items, targetPriority), unknown, boardItemNumber)
	}

	// Get status columns from config
	columns := getStatusColumns(cfg)

	// If --status is specified, filter to single column
	if opts.status != "" {
		targetStatus := cfg.ResolveFieldValue("status", opts.status)
		filtered := []statusColumn{}
		for _, col := range columns {
			if strings.EqualFold(col.value, targetStatus) {
				filtered = append(filtered, col)
				break
			}
		}
		if len(filtered) == 0 {
			// If not found in config, create a column for the raw value
			filtered = append(filtered, statusColumn{alias: opts.status, value: targetStatus})
		}
		columns = filtered
	}

	// Group items by status
	grouped := groupBoardItemsByStatus(items, columns)

	// Surface items whose status is not a configured column (empty/"(none)" or an
	// unrecognized value) as extra columns so they are not silently dropped from
	// every output mode. Skipped when --status narrows the board to one column,
	// where excluding other statuses is the requested behavior.
	if opts.status == "" {
		columns = appendUnrecognizedColumns(columns, grouped)
	} else {
		// An issue of unknown membership has no status to test either.
		columns = appendUnknownColumn(columns, grouped, unknown)
	}

	// --limit cuts what each output shows. The groups stay whole, so that the
	// column counts are of every issue (#1150).
	var shown []api.BoardItem
	for _, col := range columns {
		shown = append(shown, limitBoardItems(grouped[col.value], opts.limit)...)
	}
	warnUnknownMembership(cmd.ErrOrStderr(), unknown, shown, boardItemNumber)

	// Output
	if opts.json {
		return outputBoardJSON(cmd, grouped, columns, opts.limit)
	}

	if opts.noBorder {
		return outputBoardSimple(cmd, grouped, columns, opts.limit)
	}

	return outputBoardBox(cmd, grouped, columns, opts.limit)
}

// statusColumn represents a status column for the board
type statusColumn struct {
	alias string
	value string
}

// getStatusColumns extracts status columns from config in order
func getStatusColumns(cfg *config.Config) []statusColumn {
	var columns []statusColumn

	// Try to get from config fields
	if statusField, ok := cfg.Fields["status"]; ok && len(statusField.Values) > 0 {
		// Note: Go maps are unordered, so we'll use a predefined order
		// that matches common workflow patterns
		preferredOrder := []string{"backlog", "ready", "in_progress", "in_review", "done"}

		for _, alias := range preferredOrder {
			if value, ok := statusField.Values[alias]; ok {
				columns = append(columns, statusColumn{alias: alias, value: value})
			}
		}

		// Add any remaining statuses not in preferred order, sorted by alias
		// so that column order does not change between runs
		preferred := len(columns)
		for alias, value := range statusField.Values {
			found := false
			for _, col := range columns {
				if col.alias == alias {
					found = true
					break
				}
			}
			if !found {
				columns = append(columns, statusColumn{alias: alias, value: value})
			}
		}
		remaining := columns[preferred:]
		sort.Slice(remaining, func(i, j int) bool { return remaining[i].alias < remaining[j].alias })
	}

	// Fallback to defaults if no config
	if len(columns) == 0 {
		columns = []statusColumn{
			{alias: "backlog", value: "Backlog"},
			{alias: "in_progress", value: "In progress"},
			{alias: "in_review", value: "In review"},
			{alias: "done", value: "Done"},
		}
	}

	return columns
}

// filterBoardItemsByPriority filters board items by priority value
func filterBoardItemsByPriority(items []api.BoardItem, priority string) []api.BoardItem {
	filtered := make([]api.BoardItem, 0, len(items))
	for _, item := range items {
		if strings.EqualFold(item.Priority, priority) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// filterBoardItemsByState filters board items by issue state (open/closed)
func filterBoardItemsByState(items []api.BoardItem, state string) []api.BoardItem {
	var filtered []api.BoardItem
	stateLower := strings.ToLower(state)
	for _, item := range items {
		// BoardItem.State is OPEN or CLOSED (uppercase from GitHub API)
		if strings.EqualFold(item.State, stateLower) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// warnTruncatedBoardItems names the items whose field values ran past one page,
// whose Status or Priority may therefore show as unset (#934).
func warnTruncatedBoardItems(w io.Writer, items []api.BoardItem) {
	var refs []string
	for _, item := range items {
		if item.FieldValuesTruncated {
			refs = append(refs, fmt.Sprintf("#%d", item.Number))
		}
	}
	if len(refs) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "warning: field values truncated for %s; Status or Priority may be missing\n", strings.Join(refs, ", "))
}

// enrichIssuesToBoardItems converts issues to BoardItems and enriches them with project field values.
// This is used when fetching via SearchRepositoryIssues to add project-specific fields (Status, Priority, etc.).
// Status and Priority come from the board fields named statusFieldName and
// priorityFieldName, matched ignoring case as before (#1027).
// An issue with no item on the project is not on the board and is left out
// (#1091). It also returns the numbers of the issues whose membership is
// unknown, which are kept.
func enrichIssuesToBoardItems(client boardClient, projectID string, issues []api.Issue, repository, statusFieldName, priorityFieldName string) ([]api.BoardItem, []int, error) {
	if len(issues) == 0 {
		return nil, nil, nil
	}

	fieldValuesByID, unknown, err := lookupProjectFields(client, projectID, issues)
	if err != nil {
		return nil, nil, err
	}

	// Convert to BoardItems
	items := make([]api.BoardItem, 0, len(issues))
	for _, issue := range issues {
		fieldValues, onBoard := fieldValuesByID[issue.ID]
		if !onBoard {
			continue
		}

		item := api.BoardItem{
			Number:     issue.Number,
			Title:      issue.Title,
			State:      issue.State,
			Repository: repository,
		}

		for _, fv := range fieldValues {
			switch {
			case strings.EqualFold(fv.Field, statusFieldName):
				item.Status = fv.Value
			case strings.EqualFold(fv.Field, priorityFieldName):
				item.Priority = fv.Value
			}
		}

		items = append(items, item)
	}

	return items, unknown, nil
}

// groupBoardItemsByStatus groups board items by their status field value. An
// item goes to the column naming its status in any letter case, as --status
// reads it (#1150); any other is grouped under its status as written.
func groupBoardItemsByStatus(items []api.BoardItem, columns []statusColumn) map[string][]api.BoardItem {
	grouped := make(map[string][]api.BoardItem)

	// Initialize all columns
	for _, col := range columns {
		grouped[col.value] = []api.BoardItem{}
	}

	// Group items
	for _, item := range items {
		status := item.Status
		if status == "" {
			status = "(none)"
		}
		i := slices.IndexFunc(columns, func(col statusColumn) bool { return strings.EqualFold(col.value, status) })
		if i >= 0 {
			status = columns[i].value
		}
		grouped[status] = append(grouped[status], item)
	}

	return grouped
}

// appendUnrecognizedColumns appends synthetic columns for any grouped status
// bucket that holds items but is not already a configured column. Without this,
// items whose status is empty ("(none)") or an unrecognized value are dropped
// from every output mode, which iterates only over the configured columns.
// Unknown statuses are appended in a stable (sorted) order.
func appendUnrecognizedColumns(columns []statusColumn, grouped map[string][]api.BoardItem) []statusColumn {
	known := make(map[string]bool, len(columns))
	for _, col := range columns {
		known[col.value] = true
	}

	var unknown []string
	for status, items := range grouped {
		if len(items) > 0 && !known[status] {
			unknown = append(unknown, status)
		}
	}
	sort.Strings(unknown)

	for _, status := range unknown {
		columns = append(columns, statusColumn{alias: status, value: status})
	}
	return columns
}

// limitBoardItems returns the items a column shows under --limit; a limit of 0
// or less shows them all.
func limitBoardItems(items []api.BoardItem, limit int) []api.BoardItem {
	if limit > 0 && len(items) > limit {
		return items[:limit]
	}
	return items
}

// boardItemNumber returns the item's issue number.
func boardItemNumber(item api.BoardItem) int {
	return item.Number
}

// appendUnknownColumn appends a "(none)" column holding only the issues of
// unknown membership, which a --status board would otherwise drop. A board
// already showing "(none)" is left as it is.
func appendUnknownColumn(columns []statusColumn, grouped map[string][]api.BoardItem, unknown []int) []statusColumn {
	for _, col := range columns {
		if col.value == "(none)" {
			return columns
		}
	}
	kept := withUnknown(grouped["(none)"], nil, unknown, boardItemNumber)
	if len(kept) == 0 {
		return columns
	}
	grouped["(none)"] = kept
	return append(columns, statusColumn{alias: "(none)", value: "(none)"})
}

// safeFdToInt converts a uintptr file descriptor to int safely.
// Returns (0, false) if the value would overflow int.
func safeFdToInt(fd uintptr) (int, bool) {
	if fd > uintptr(math.MaxInt) {
		return 0, false
	}
	return int(fd), true
}

// getTerminalWidth returns the terminal width or a default
func getTerminalWidth() int {
	fd, ok := safeFdToInt(os.Stdout.Fd())
	if !ok {
		return 120 // default width; fd overflows int
	}
	width, _, err := term.GetSize(fd)
	if err != nil || width <= 0 {
		return 120 // default width
	}
	return width
}

// cellWidth measures the terminal columns text takes: two for a CJK character or
// an emoji, none for a combining mark. An ambiguous-width character counts as one
// whatever the locale, as the box-drawing borders are counted.
var cellWidth = &runewidth.Condition{StrictEmojiNeutral: true}

// displayWidth returns the number of terminal columns s takes.
func displayWidth(s string) int {
	width := 0
	for g := uniseg.NewGraphemes(s); g.Next(); {
		width += clusterWidth(g.Str())
	}
	return width
}

// clusterWidth returns the columns one character, as a reader sees it, takes.
// The width of its first visible rune is short when a later rune has a column of
// its own, and for a flag, a keycap, and a one-column symbol that U+FE0F or a
// skin tone turns into an emoji. Terminals vary on these: counting more keeps
// text within its limit.
func clusterWidth(cluster string) int {
	width, later := runeWidths(cluster)
	if later > 0 {
		return width + later
	}
	if width == 1 && (uniseg.StringWidth(cluster) == 2 || // flag, U+FE0F
		strings.HasSuffix(cluster, "\ufe0f\u20e3") || // keycap
		strings.ContainsFunc(cluster, isSkinTone)) {
		return 2
	}
	return width
}

// runeWidths returns the columns of a character's first visible rune, and of the
// runes after it that a terminal draws on their own, such as a spacing vowel
// sign or a half-width katakana voiced mark. Non-spacing and enclosing marks and
// format characters take none, nor do the vowel and final jamo of a Hangul
// syllable, and the symbols of a joined emoji are part of its one picture.
//
// The character is measured rune by rune: what go-runewidth's StringWidth
// counts for a whole one differs between its releases.
func runeWidths(cluster string) (first, later int) {
	for _, r := range cluster {
		switch {
		case first == 0:
			first = cellWidth.RuneWidth(r)
		case !unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.S) && !isHangulVowelOrFinal(r):
			later += cellWidth.RuneWidth(r)
		}
	}
	return first, later
}

// isHangulVowelOrFinal reports whether r is a Hangul vowel or final consonant
// jamo, which is drawn within the syllable it completes.
func isHangulVowelOrFinal(r rune) bool {
	return (r >= 0x1160 && r <= 0x11FF) || (r >= 0xD7B0 && r <= 0xD7FF)
}

// isSkinTone reports whether r is an emoji skin tone modifier.
func isSkinTone(r rune) bool {
	return r >= 0x1F3FB && r <= 0x1F3FF
}

// oneLine writes each tab and line break as a space: how far either moves the
// cursor cannot be measured, so it would break the column it stands in.
func oneLine(s string) string {
	return strings.NewReplacer("\t", " ", "\n", " ").Replace(s)
}

// padRight adds spaces after s until it takes width terminal columns.
func padRight(s string, width int) string {
	return s + strings.Repeat(" ", max(0, width-displayWidth(s)))
}

// writeTable writes rows of equal length as columns two spaces apart, padding
// each column but the last to its widest cell. text/tabwriter counts each rune
// as one column, so it cannot line up wide text.
func writeTable(w io.Writer, rows [][]string) error {
	var widths []int
	for _, row := range rows {
		if widths == nil {
			widths = make([]int, len(row))
		}
		for i, cell := range row {
			row[i] = oneLine(cell)
			widths[i] = max(widths[i], displayWidth(row[i]))
		}
	}

	var table strings.Builder
	for _, row := range rows {
		last := len(row) - 1
		for i, cell := range row[:last] {
			table.WriteString(padRight(cell, widths[i]+2))
		}
		table.WriteString(row[last] + "\n")
	}
	_, err := io.WriteString(w, table.String())
	return err
}

// truncateString truncates a string to maxWidth terminal columns with an
// ellipsis, on one line. The cut never falls inside a character, so the result
// can be a column short of maxWidth.
func truncateString(s string, maxWidth int) string {
	s = oneLine(s)
	if displayWidth(s) <= maxWidth {
		return s
	}
	tail := "..."
	if maxWidth <= len(tail) {
		tail = ""
	}
	width, end := 0, 0
	for g := uniseg.NewGraphemes(s); g.Next(); {
		width += clusterWidth(g.Str())
		if width > maxWidth-len(tail) {
			break
		}
		_, end = g.Positions()
	}
	return s[:end] + tail
}

// outputBoardBox outputs the board with box drawing characters
func outputBoardBox(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn, limit int) error {
	termWidth := getTerminalWidth()
	numCols := len(columns)
	if numCols == 0 {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No status columns configured")
		return nil
	}

	// Calculate column width
	colWidth := (termWidth - numCols - 1) / numCols
	if colWidth < 15 {
		colWidth = 15
	}
	if colWidth > 30 {
		colWidth = 30
	}

	// Find max rows needed
	maxRows := 0
	for _, col := range columns {
		items := grouped[col.value]
		if len(items) > maxRows {
			maxRows = len(items)
		}
	}
	if limit > 0 && maxRows > limit {
		maxRows = limit
	}

	out := cmd.OutOrStdout()

	// Top border
	_, _ = fmt.Fprint(out, boardTopLeft)
	for i := range columns {
		_, _ = fmt.Fprint(out, strings.Repeat(boardHorizontal, colWidth))
		if i < numCols-1 {
			_, _ = fmt.Fprint(out, boardTopTee)
		}
	}
	_, _ = fmt.Fprintln(out, boardTopRight)

	// Header row
	_, _ = fmt.Fprint(out, boardVertical)
	for _, col := range columns {
		items := grouped[col.value]
		// The value can be an option name from the board: stripped like the
		// titles below, before truncating and padding.
		header := fmt.Sprintf("%s (%d)", stripControlChars(col.value), len(items))
		header = truncateString(header, colWidth-2)
		_, _ = fmt.Fprintf(out, " %s", padRight(header, colWidth-1))
		_, _ = fmt.Fprint(out, boardVertical)
	}
	_, _ = fmt.Fprintln(out)

	// Header separator
	_, _ = fmt.Fprint(out, boardLeftTee)
	for i := range columns {
		_, _ = fmt.Fprint(out, strings.Repeat(boardHorizontal, colWidth))
		if i < numCols-1 {
			_, _ = fmt.Fprint(out, boardCross)
		}
	}
	_, _ = fmt.Fprintln(out, boardRightTee)

	// Data rows
	for row := 0; row < maxRows; row++ {
		_, _ = fmt.Fprint(out, boardVertical)
		for _, col := range columns {
			items := grouped[col.value]
			var cell string
			if row < len(items) {
				item := items[row]
				// Stripped before truncating and padding, which measure it.
				cell = fmt.Sprintf("#%d %s", item.Number, stripControlChars(item.Title))
			}
			cell = truncateString(cell, colWidth-2)
			_, _ = fmt.Fprintf(out, " %s", padRight(cell, colWidth-1))
			_, _ = fmt.Fprint(out, boardVertical)
		}
		_, _ = fmt.Fprintln(out)
	}

	// Bottom border
	_, _ = fmt.Fprint(out, boardBottomLeft)
	for i := range columns {
		_, _ = fmt.Fprint(out, strings.Repeat(boardHorizontal, colWidth))
		if i < numCols-1 {
			_, _ = fmt.Fprint(out, boardBottomTee)
		}
	}
	_, _ = fmt.Fprintln(out, boardBottomRight)

	return nil
}

// outputBoardSimple outputs the board without borders
func outputBoardSimple(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn, limit int) error {
	out := cmd.OutOrStdout()

	for _, col := range columns {
		items := grouped[col.value]
		_, _ = fmt.Fprintf(out, "\n## %s (%d)\n", stripControlChars(col.value), len(items))
		if len(items) == 0 {
			_, _ = fmt.Fprintln(out, "  (empty)")
			continue
		}
		for _, item := range limitBoardItems(items, limit) {
			_, _ = fmt.Fprintf(out, "  #%d %s\n", item.Number, stripControlChars(item.Title))
		}
	}
	_, _ = fmt.Fprintln(out)

	return nil
}

// outputBoardJSON outputs the board as JSON
func outputBoardJSON(cmd *cobra.Command, grouped map[string][]api.BoardItem, columns []statusColumn, limit int) error {
	type jsonIssue struct {
		Number   int    `json:"number"`
		Title    string `json:"title"`
		Priority string `json:"priority,omitempty"`
	}
	type jsonColumn struct {
		Status string      `json:"status"`
		Count  int         `json:"count"`
		Issues []jsonIssue `json:"issues"`
	}

	var output []jsonColumn
	for _, col := range columns {
		items := grouped[col.value]
		jc := jsonColumn{
			Status: col.value,
			Count:  len(items),
			Issues: []jsonIssue{},
		}
		for _, item := range limitBoardItems(items, limit) {
			jc.Issues = append(jc.Issues, jsonIssue{
				Number:   item.Number,
				Title:    item.Title,
				Priority: item.Priority,
			})
		}
		output = append(output, jc)
	}

	return writeJSON(cmd.OutOrStdout(), output, "  ")
}

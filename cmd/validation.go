package cmd

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
)

// listMarker matches a list item marker: a -, * or + bullet, or an ordered
// marker, digits followed by . or ) (#1090).
const listMarker = `(?:[-*+]|\d+[.)])`

// Regex patterns for checkbox detection.
// GitHub renders task-list items in bulleted and ordered lists alike and
// treats [x] and [X] as checked; these patterns match all of those forms.
var (
	checkedBoxRegex   = regexp.MustCompile(`(?m)^\s*` + listMarker + ` \[[xX]\]`)
	uncheckedBoxRegex = regexp.MustCompile(`(?m)^\s*` + listMarker + ` \[ \]`)
	// uncheckedItemRegex matches every line uncheckedBoxRegex matches, with
	// the (possibly empty) text after the box, so a bare "- [ ]" is still an
	// item and still blocks (#948).
	uncheckedItemRegex = regexp.MustCompile(`(?m)^\s*` + listMarker + ` \[ \](.*)$`)
)

// ValidationError represents a validation failure with actionable message
type ValidationError struct {
	IssueNumber int
	Message     string
	Suggestion  string
}

func (e *ValidationError) Error() string {
	if e.Suggestion != "" {
		return fmt.Sprintf("Issue #%d: %s\n\n%s", e.IssueNumber, e.Message, e.Suggestion)
	}
	return fmt.Sprintf("Issue #%d: %s", e.IssueNumber, e.Message)
}

// ValidationErrors collects multiple validation failures
type ValidationErrors struct {
	Errors []ValidationError
}

func (e *ValidationErrors) Error() string {
	if len(e.Errors) == 0 {
		return ""
	}
	if len(e.Errors) == 1 {
		return e.Errors[0].Error()
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Validation failed for %d issues:\n", len(e.Errors))
	for _, err := range e.Errors {
		fmt.Fprintf(&sb, "\n  - Issue #%d: %s", err.IssueNumber, err.Message)
	}
	return sb.String()
}

func (e *ValidationErrors) Add(err ValidationError) {
	e.Errors = append(e.Errors, err)
}

func (e *ValidationErrors) HasErrors() bool {
	return len(e.Errors) > 0
}

// issueValidationContext holds all info needed to validate an issue
type issueValidationContext struct {
	Number         int
	CurrentStatus  string
	CurrentRelease string
	Body           string
	ActiveReleases []string // Discovered from GitHub release tracker issues
}

// validateStatusTransition checks IDPF rules for a status transition
// Set force=true to bypass checkbox validation (but NOT body or release requirements)
func validateStatusTransition(cfg *config.Config, ctx *issueValidationContext, targetStatus, targetRelease string, force bool) *ValidationError {
	// Skip validation if not using IDPF
	if !cfg.IsIDPF() {
		return nil
	}

	// Normalize status values for comparison
	currentStatus := strings.ToLower(ctx.CurrentStatus)
	targetStatusLower := strings.ToLower(targetStatus)

	// Rule 1: Body required for in_review/done (NOT bypassed by --force)
	if targetStatusLower == "in_review" || targetStatusLower == "in review" || targetStatusLower == "done" {
		if isBodyEmpty(ctx.Body) {
			return &ValidationError{
				IssueNumber: ctx.Number,
				Message:     fmt.Sprintf("Empty body. Cannot move to '%s' without issue content.", targetStatus),
				Suggestion:  fmt.Sprintf("Use: gh issue edit %d --body \"<description>\"", ctx.Number),
			}
		}
	}

	// Rule 2: All checkboxes must be checked for in_review/done (bypassed by --force).
	// A line ending in a configured gate marker is unchecked by design and
	// does not count (#923).
	if checksCheckboxes(targetStatus) {
		blocking, _ := partitionUncheckedItems(ctx.Body, cfg.CheckboxGateMarkers)
		if len(blocking) > 0 && !force {
			itemList := "\n" + strings.Join(blocking, "\n")
			return &ValidationError{
				IssueNumber: ctx.Number,
				Message:     fmt.Sprintf("Has %d unchecked checkbox(es):%s", len(blocking), itemList),
				Suggestion:  fmt.Sprintf("Complete these items before moving to %s, or use --force to bypass.\nClaude: Review GitHub-Workflow rules before using --force.", targetStatus),
			}
		}
	}

	// Rule 3: Release required for backlog → ready/in_progress
	if currentStatus == "backlog" && (targetStatusLower == "ready" || targetStatusLower == "in progress" || targetStatusLower == "in_progress") {
		// Check if release is being set or already set
		releaseValue := targetRelease
		if releaseValue == "" {
			releaseValue = ctx.CurrentRelease
		}

		if releaseValue == "" {
			return &ValidationError{
				IssueNumber: ctx.Number,
				Message:     fmt.Sprintf("No branch assignment. Cannot move from 'backlog' to '%s' without a branch.", targetStatus),
				Suggestion:  fmt.Sprintf("Use: gh pmu move %d --branch vX.Y.Z", ctx.Number),
			}
		}

		// Validate release exists in active releases (if we have discovered releases)
		if !isReleaseActiveInContext(ctx.ActiveReleases, releaseValue) {
			suggestion := "Use 'gh pmu branch start' to create a new branch."
			if len(ctx.ActiveReleases) > 0 {
				suggestion = fmt.Sprintf("Available branches: %s\n\n%s", strings.Join(ctx.ActiveReleases, ", "), suggestion)
			}
			return &ValidationError{
				IssueNumber: ctx.Number,
				Message:     fmt.Sprintf("Branch \"%s\" not found in active branches.", releaseValue),
				Suggestion:  suggestion,
			}
		}
	}

	return nil
}

// isReleaseActiveInContext checks if a release name exists in the discovered active releases
func isReleaseActiveInContext(activeReleases []string, releaseName string) bool {
	// If no active releases discovered, allow any release (backwards compatibility)
	if len(activeReleases) == 0 {
		return true
	}

	for _, active := range activeReleases {
		if strings.EqualFold(active, releaseName) {
			return true
		}
	}

	return false
}

// discoverActiveReleases fetches active branch names from GitHub issues with "branch" label
// Returns the extracted branch names (e.g., "release/v1.2.0") from issue titles like "Branch: release/v1.2.0"
// Supports both "Branch: " (new) and "Release: " (legacy) prefixes for backwards compatibility
func discoverActiveReleases(issues []api.Issue) []string {
	var releases []string
	for _, issue := range issues {
		var version string
		if strings.HasPrefix(issue.Title, "Branch: ") {
			// Extract version from title (e.g., "Branch: release/v1.2.0" or "Branch: release/v1.2.0 (Phoenix)")
			version = strings.TrimPrefix(issue.Title, "Branch: ")
		} else if strings.HasPrefix(issue.Title, "Release: ") {
			// Legacy format: "Release: v1.2.0" or "Release: v1.2.0 (Phoenix)"
			version = strings.TrimPrefix(issue.Title, "Release: ")
		} else {
			continue
		}
		// Remove codename in parentheses if present
		if idx := strings.Index(version, " ("); idx > 0 {
			version = version[:idx]
		}
		releases = append(releases, strings.TrimSpace(version))
	}
	return releases
}

// isBodyEmpty checks if the body is empty (empty string or whitespace only)
func isBodyEmpty(body string) bool {
	return strings.TrimSpace(body) == ""
}

// fenceDelimiter describes a line that opens or closes a fenced code block.
type fenceDelimiter struct {
	char   byte // '`' or '~'
	length int  // how many fence characters the run holds
	bare   bool // only whitespace follows the run, as a closing fence requires
}

// stripBlockquotePrefix removes a leading blockquote marker run and returns the
// rest of the line. Nested markers ("> > ") are consumed together, and the one
// optional space after the final marker belongs to the marker rather than to
// the content.
func stripBlockquotePrefix(line string) string {
	i := 0
	for {
		j := i
		for j < len(line) && line[j] == ' ' {
			j++
		}
		if j >= len(line) || line[j] != '>' {
			break
		}
		i = j + 1
	}
	if i > 0 && i < len(line) && line[i] == ' ' {
		i++
	}
	return line[i:]
}

// parseFenceDelimiter reports whether line is a fenced-code delimiter.
//
// The test runs against the RAW line, not a trimmed one. Trimming first was the
// defect (#907): it made indentation invisible, so a fence at any depth toggled
// the block state, and a fence indented inside an open block closed it early.
//
// The rules implemented are the ones the issue names: an optional blockquote
// prefix, then at most three spaces of indent, then a run of at least three
// backticks or tildes. A run indented four or more is content, and a leading
// tab counts as indented code for the same reason.
//
// Text after the run matters too (#1090). A backtick fence whose info string
// holds a backtick is not a fence, so a line starting with an inline code span
// opens nothing; and only a bare run can close a block.
func parseFenceDelimiter(line string) (fenceDelimiter, bool) {
	rest := stripBlockquotePrefix(line)

	indent := 0
	for indent < len(rest) && rest[indent] == ' ' {
		indent++
	}
	if indent > 3 {
		return fenceDelimiter{}, false
	}
	rest = rest[indent:]
	if len(rest) < 3 {
		return fenceDelimiter{}, false
	}

	char := rest[0]
	if char != '`' && char != '~' {
		return fenceDelimiter{}, false
	}
	length := 0
	for length < len(rest) && rest[length] == char {
		length++
	}
	if length < 3 {
		return fenceDelimiter{}, false
	}

	info := rest[length:]
	if char == '`' && strings.ContainsRune(info, '`') {
		return fenceDelimiter{}, false
	}

	return fenceDelimiter{char: char, length: length, bare: strings.Trim(info, " \t\r") == ""}, true
}

// listItemPrefixRegex matches a list item once its indent is gone, capturing
// the marker and the whitespace after it. A marker alone on its line, LF or
// CRLF, is an item too (#1100).
var listItemPrefixRegex = regexp.MustCompile(`^(` + listMarker + `)([ \t]+|\r?$)`)

// headingOrBreakRegex matches an ATX heading or a thematic break once its
// indent is gone.
var headingOrBreakRegex = regexp.MustCompile(`^(?:#{1,6}(?:\s|$)|(?:(?:-[ \t]*){3,}|(?:_[ \t]*){3,}|(?:\*[ \t]*){3,})\s*$)`)

// setextUnderlineRegex matches the line under a setext heading once its indent
// is gone.
var setextUnderlineRegex = regexp.MustCompile(`^(?:=+|-+)\s*$`)

// quoteOrFootnoteRegex matches the start of a quote or a footnote definition
// once its indent is gone. Lazy lines continue either, but neither is a
// paragraph that a lone marker has to continue (#1100).
var quoteOrFootnoteRegex = regexp.MustCompile(`^(?:>|\[\^[^\]\s]+\]:)`)

// tableDelimiterRegex matches the row that makes the line above it the header of
// a table, once its indent is gone.
var tableDelimiterRegex = regexp.MustCompile(`^\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?\s*$`)

// tableCells counts the cells of a table row, where an escaped pipe is text.
func tableCells(row string) int {
	row = strings.ReplaceAll(strings.TrimSpace(row), `\|`, "")
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	return strings.Count(row, "|") + 1
}

// htmlBlocks pairs the start of each HTML block that a line can end, CommonMark
// kinds 1 to 5, with that end. The other kinds end at a blank line, as a
// paragraph does.
var htmlBlocks = []struct{ start, end *regexp.Regexp }{
	{regexp.MustCompile(`^<(?i:pre|script|style|textarea)(?:\s|>|$)`), regexp.MustCompile(`</(?i:pre|script|style|textarea)>`)},
	{regexp.MustCompile(`^<!--`), regexp.MustCompile(`-->`)},
	{regexp.MustCompile(`^<\?`), regexp.MustCompile(`\?>`)},
	{regexp.MustCompile(`^<![A-Za-z]`), regexp.MustCompile(`>`)},
	{regexp.MustCompile(`^<!\[CDATA\[`), regexp.MustCompile(`\]\]>`)},
}

// advanceColumn returns the column reached by writing the spaces and tabs in ws
// from column. A tab moves to the next multiple of four.
func advanceColumn(column int, ws string) int {
	for i := 0; i < len(ws); i++ {
		if ws[i] == '\t' {
			column += 4 - column%4
		} else {
			column++
		}
	}

	return column
}

// splitIndent returns the visual indent of a line and the text after it.
func splitIndent(line string) (int, string) {
	rest := strings.TrimLeft(line, " \t")
	return advanceColumn(0, line[:len(line)-len(rest)]), rest
}

// dedent removes up to columns of indent from line, so a fence inside a list
// item is read relative to that item.
func dedent(line string, columns int) string {
	if columns == 0 {
		return line // nothing to remove; keep tabs as written
	}
	indent, rest := splitIndent(line)
	return strings.Repeat(" ", max(indent-columns, 0)) + rest
}

// parseListItem reports whether rest, found at column indent, is a list item,
// bulleted or ordered, how many columns past indent its content starts, the
// content that follows on the same line, and whether the item is empty, with
// nothing after its marker.
func parseListItem(indent int, rest string) (width int, content string, empty, isItem bool) {
	match := listItemPrefixRegex.FindStringSubmatch(rest)
	if match == nil {
		return 0, "", false, false
	}

	marker := match[1]
	afterMarker := indent + len(marker)
	spaces := advanceColumn(afterMarker, match[2]) - afterMarker
	// Five or more spaces, or nothing after them: only one belongs to the
	// marker, and the rest is content.
	content = rest[len(match[0]):]
	empty = strings.TrimSpace(content) == ""
	if spaces > 4 || empty {
		return len(marker) + 1, "", empty, true
	}

	return len(marker) + spaces, content, false, true
}

// blockContext tracks the open list items and paragraph as stripCodeBlocks
// walks a body, which together decide whether an indented line is code (#1090).
// An item holds the lines indented to its content column, and code starts four
// columns past that. It is carried forward in one pass: walking back from each
// indented line instead is quadratic over a long loose list.
//
// Structure, not the checkbox glyph, is what decides (#908). A nested or
// indented checkbox is validated like any other, while an example in a code
// block is not, and neither is prose that merely mentions one.
type blockContext struct {
	items     []int // content column of each open item, outermost first
	paragraph bool  // a paragraph is open, which indented and lazy lines continue
	// notProse marks an open block that is a quote, a table or a footnote, so
	// an underline or an empty item does not treat it as a paragraph.
	notProse   bool
	lastText   string         // the last line of the open block, a table's header
	emptyItem  bool           // the innermost item has no content yet
	htmlEnd    *regexp.Regexp // what ends the open HTML block, or nil
	htmlColumn int            // content column of the item holding that block
}

// reach returns how many open items hold a line at indent, and the content
// column of the innermost of them.
func (c *blockContext) reach(indent int) (depth, column int) {
	for depth = len(c.items); depth > 0; depth-- {
		if c.items[depth-1] <= indent {
			return depth, c.items[depth-1]
		}
	}

	return 0, 0
}

// interrupt records a line that ends the open paragraph, and every item the
// line is not indented far enough to belong to. An empty item that stays open
// now has this line as its content.
func (c *blockContext) interrupt(indent int) {
	depth, _ := c.reach(indent)
	c.items = c.items[:depth]
	c.paragraph, c.notProse, c.emptyItem = false, false, false
}

// blank records a blank line, which closes the open paragraph. It also ends an
// item that is still empty: an item may begin with at most one blank line, the
// one its marker leaves (#1100).
func (c *blockContext) blank() {
	if c.emptyItem {
		c.items = c.items[:len(c.items)-1]
	}
	c.paragraph, c.emptyItem = false, false
}

// trackHTML follows the HTML blocks that a line can end through line, whose
// item content, if it opens an item, is itemText. One that ends here is no
// paragraph, so it leaves none open: a lone marker on the next line opens an
// item (#1100). A quoted or code line may end a block but opens none.
func (c *blockContext) trackHTML(line, itemText string, canOpen bool) {
	indent, text := splitIndent(line)
	// The items holding the block are those that hold its first line, which a
	// line lazily continuing an item's paragraph is not inside.
	_, column := c.reach(indent)
	if itemText != "" {
		text, column = itemText, c.items[len(c.items)-1]
	}

	for _, block := range htmlBlocks {
		if c.htmlEnd != nil || !canOpen {
			break
		}
		if block.start.MatchString(text) {
			c.htmlEnd, c.htmlColumn = block.end, column
		}
	}

	if c.htmlEnd != nil && c.htmlEnd.MatchString(text) {
		c.htmlEnd, c.paragraph = nil, false
	}
}

// addLine records a non-blank line outside any fence or blockquote. It reports
// whether the line is indented code and, when the line opens a list item, the
// content written after its markers.
func (c *blockContext) addLine(line string) (isCode bool, itemText string) {
	indent, rest := splitIndent(line)
	// An HTML block ends with the item holding it, and takes no lazy line.
	if c.htmlEnd != nil && indent < c.htmlColumn {
		c.htmlEnd, c.paragraph = nil, false
	}
	depth, column := c.reach(indent)
	isCode = indent >= column+4
	// The line is in the same block as an open paragraph, not outside its item.
	besideParagraph := c.paragraph && !c.notProse && depth == len(c.items)

	// An underline makes the open paragraph a heading, which ends it. It cannot
	// be a lazy line.
	if besideParagraph && !isCode && setextUnderlineRegex.MatchString(rest) {
		c.paragraph = false
		return false, ""
	}

	isBlock := !isCode && headingOrBreakRegex.MatchString(rest)
	// A spaced thematic break ("- - -") also looks like a list item.
	width, content, empty, isItem := parseListItem(indent, rest)
	interrupts := !empty || !besideParagraph // an empty item cannot interrupt a paragraph
	isItem = isItem && !isCode && !isBlock && interrupts

	if c.paragraph && !isBlock && !isItem {
		if !isCode {
			startsTable := besideParagraph && tableDelimiterRegex.MatchString(rest) &&
				tableCells(rest) == tableCells(c.lastText)
			c.notProse = c.notProse || startsTable || quoteOrFootnoteRegex.MatchString(rest)
		}
		c.lastText = rest
		return false, "" // an indented or lazy line continuing the paragraph
	}

	c.interrupt(indent)
	switch {
	case isCode:
		return true, ""
	case isItem:
		// One line can open several lists ("- - item"), each with its own
		// content column.
		for column := indent; isItem; width, content, empty, isItem = parseListItem(column, content) {
			column += width
			c.items = append(c.items, column)
			itemText = content
			c.emptyItem = empty
		}
		// Nothing, code or a heading on the item line leaves no paragraph for a
		// later line to continue.
		c.paragraph = itemText != "" && !headingOrBreakRegex.MatchString(itemText)
		c.notProse = quoteOrFootnoteRegex.MatchString(itemText)
		c.lastText = itemText
	case !isBlock:
		c.paragraph = true
		c.notProse = quoteOrFootnoteRegex.MatchString(rest)
		c.lastText = rest
	}

	return false, itemText
}

// isBlockquoted reports whether line begins with a blockquote marker, allowing
// the same 0-3 spaces of indent CommonMark allows before one. Four or more is
// indented code and is handled by that branch instead.
func isBlockquoted(line string) bool {
	indent := 0
	for indent < len(line) && line[indent] == 0x20 {
		indent++
	}
	if indent > 3 {
		return false
	}

	return indent < len(line) && line[indent] == 0x3e
}

// stripCodeBlocks removes content inside fenced code blocks (``` or ~~~) and
// indented code blocks (four columns past the content of an enclosing list item,
// or past the margin outside a list) from the body, along with blockquoted
// lines. This prevents example checkboxes from being counted as acceptance
// criteria.
func stripCodeBlocks(body string) string {
	lines := strings.Split(body, "\n")
	var filteredLines []string
	var blocks blockContext
	inFencedCodeBlock := false
	var openFence fenceDelimiter
	fenceColumn := 0 // content column of the list item holding the open fence
	inIndentedCodeBlock := false

	for _, line := range lines {
		isBlank := strings.TrimSpace(line) == ""
		indent, _ := splitIndent(line)

		// Skip content inside fenced code blocks.
		if inFencedCodeBlock {
			if isBlank || indent >= fenceColumn {
				// A closer must use the same character, be at least as long as
				// its opener, so a longer outer fence encloses a shorter quoted
				// one, and carry no info string. A fence indented four or more
				// past the opener column is content, not an early closer.
				fence, isDelimiter := parseFenceDelimiter(dedent(line, fenceColumn))
				if isDelimiter && fence.char == openFence.char && fence.length >= openFence.length && fence.bare {
					inFencedCodeBlock = false
				}
				continue
			}
			// The list item holding the fence has ended, and the fence with it.
			inFencedCodeBlock = false
		}

		// Fence openers are tested against the line as written, less only the
		// indent of an enclosing list item, so indentation and any blockquote
		// prefix stay visible (#907).
		_, column := blocks.reach(indent)
		if fence, isDelimiter := parseFenceDelimiter(dedent(line, column)); isDelimiter {
			inFencedCodeBlock = true
			openFence, fenceColumn = fence, column
			blocks.interrupt(indent)
			continue // Skip the opening fence line
		}

		// A blockquote is quoted content — an example, a citation, or someone
		// else's criterion — so its checkboxes are not criteria of this issue
		// (#911). Excluding them here rather than teaching the checkbox patterns
		// a > prefix keeps the exclusion symmetric and stated: a quoted - [x] and
		// a quoted - [ ] are removed by one named mechanism instead of both
		// happening to score zero for unrelated reasons.
		//
		// This runs AFTER the fence branch on purpose. A blockquoted fence is a
		// delimiter (#907), and consuming it here would leave its block unclosed.
		if isBlockquoted(line) {
			blocks.interrupt(indent)
			blocks.trackHTML(line, "", false)
			// A lazy line may continue a quoted paragraph, which a blank quoted
			// line or a quoted heading does not leave open.
			quoted := strings.TrimSpace(stripBlockquotePrefix(line))
			blocks.paragraph = quoted != "" && !headingOrBreakRegex.MatchString(quoted)
			blocks.notProse = true
			continue
		}

		if isBlank {
			blocks.blank()
			// A blank line does not end an indented code block.
			if !inIndentedCodeBlock {
				filteredLines = append(filteredLines, line)
			}
			continue
		}

		isCode, itemText := blocks.addLine(line)
		blocks.trackHTML(line, itemText, !isCode)
		inIndentedCodeBlock = isCode

		// A fence may open on the item line itself ("- ```"). Missing it would
		// read the closer as an opener and drop what follows.
		if fence, isDelimiter := parseFenceDelimiter(itemText); isDelimiter {
			inFencedCodeBlock = true
			openFence, fenceColumn = fence, blocks.items[len(blocks.items)-1]
			blocks.paragraph = false
			continue
		}

		if !inIndentedCodeBlock {
			filteredLines = append(filteredLines, line)
		}
	}

	return strings.Join(filteredLines, "\n")
}

// countUncheckedBoxes counts the number of unchecked checkboxes in the body,
// excluding checkboxes inside code blocks (which are examples, not criteria).
func countUncheckedBoxes(body string) int {
	strippedBody := stripCodeBlocks(body)
	return len(uncheckedBoxRegex.FindAllString(strippedBody, -1))
}

// countCheckedBoxes counts the number of checked checkboxes in the body,
// excluding checkboxes inside code blocks.
func countCheckedBoxes(body string) int {
	strippedBody := stripCodeBlocks(body)
	return len(checkedBoxRegex.FindAllString(strippedBody, -1))
}

// countCodeBlockCheckboxes counts checkboxes inside code blocks (for informational messages).
// Returns the count of both checked and unchecked checkboxes found in code blocks.
func countCodeBlockCheckboxes(body string) int {
	totalBefore := len(uncheckedBoxRegex.FindAllString(body, -1)) + len(checkedBoxRegex.FindAllString(body, -1))
	strippedBody := stripCodeBlocks(body)
	totalAfter := len(uncheckedBoxRegex.FindAllString(strippedBody, -1)) + len(checkedBoxRegex.FindAllString(strippedBody, -1))
	return totalBefore - totalAfter
}

// getUncheckedItems extracts the text of all unchecked checkbox items,
// excluding checkboxes inside code blocks.
func getUncheckedItems(body string) []string {
	items, _ := partitionUncheckedItems(body, nil)
	return items
}

// partitionUncheckedItems splits the unchecked checkbox items outside code
// blocks into those that block a transition and those waived because they end
// in a configured gate marker (#923). Both are formatted as getUncheckedItems
// formats them. With no markers configured, every item blocks.
func partitionUncheckedItems(body string, markers []string) (blocking, waived []string) {
	matches := uncheckedItemRegex.FindAllStringSubmatch(stripCodeBlocks(body), -1)
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		item := "  [ ] " + strings.TrimSpace(match[1])
		if matchesGateMarker(match[1], markers) {
			waived = append(waived, item)
		} else {
			blocking = append(blocking, item)
		}
	}
	return blocking, waived
}

// checksCheckboxes reports whether a target status is one whose transition
// validates checkboxes (in_review and done).
func checksCheckboxes(targetStatus string) bool {
	s := strings.ToLower(targetStatus)
	return s == "in_review" || s == "in review" || s == "done"
}

// trimItemPrefixes strips the "  [ ] " prefix partitionUncheckedItems adds, for
// reports that list items under their own heading.
func trimItemPrefixes(items []string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = strings.TrimPrefix(item, "  [ ] ")
	}
	return out
}

// matchesGateMarker reports whether a checkbox line's text ends with one of
// the configured markers, ignoring trailing whitespace. A marker ending in
// "#N" matches "#" followed by one or more digits, so "→ QA: #N" recognizes
// "→ QA: #2755". Empty entries match nothing, so a stray "" cannot waive
// every line.
func matchesGateMarker(line string, markers []string) bool {
	line = strings.TrimRight(line, " \t\r")
	for _, marker := range markers {
		if strings.TrimSpace(marker) == "" {
			continue
		}
		if prefix, ok := strings.CutSuffix(marker, "#N"); ok {
			trimmed := strings.TrimRight(line, "0123456789")
			if len(trimmed) < len(line) && strings.HasSuffix(trimmed, prefix+"#") {
				return true
			}
			continue
		}
		if strings.HasSuffix(line, marker) {
			return true
		}
	}
	return false
}

// getFieldValueFromSlice extracts a field value from a slice of field values
func getFieldValueFromSlice(fieldValues []api.FieldValue, fieldName string) string {
	for _, fv := range fieldValues {
		if strings.EqualFold(fv.Field, fieldName) {
			return fv.Value
		}
	}
	return ""
}

// buildValidationContext creates a validation context from project item data.
// The current status is read from statusFieldName, the field the move writes
// status to (cfg.GetFieldNameOr("status", "Status")), not a literal "Status" (#1055).
func buildValidationContext(number int, body string, fieldValues []api.FieldValue, statusFieldName string, activeReleases []string) *issueValidationContext {
	// Check both "Branch" (new) and "Release" (legacy) field names for backward compatibility
	currentBranch := getFieldValueFromSlice(fieldValues, BranchFieldName)
	if currentBranch == "" {
		currentBranch = getFieldValueFromSlice(fieldValues, LegacyReleaseFieldName)
	}
	return &issueValidationContext{
		Number:         number,
		CurrentStatus:  getFieldValueFromSlice(fieldValues, statusFieldName),
		CurrentRelease: currentBranch,
		Body:           body,
		ActiveReleases: activeReleases,
	}
}

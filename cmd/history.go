package cmd

import (
	"fmt"
	"html"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

// historyOptions holds command flags
type historyOptions struct {
	since   string // Date filter (e.g., "2024-01-01", "1 week ago")
	limit   int    // Max commits (default 50)
	output  bool   // Write to History/ directory
	force   bool   // Override safety limits
	json    bool   // JSON output format
	compact bool   // Force compact mode even for single file
	browser bool   // Open in web browser
	files   bool   // Show affected files for each commit
}

// CommitInfo represents parsed information from a git commit
type CommitInfo struct {
	Hash       string           `json:"hash"`
	Author     string           `json:"author"`
	Date       time.Time        `json:"date"`
	Subject    string           `json:"subject"`
	Body       string           `json:"body,omitempty"`
	ChangeType string           `json:"change_type"`
	References []IssueReference `json:"references,omitempty"`
	Insertions int              `json:"insertions,omitempty"`
	Deletions  int              `json:"deletions,omitempty"`
	Comments   []CommitComment  `json:"comments,omitempty"`
	Files      []string         `json:"files,omitempty"`
	FileCount  int              `json:"file_count,omitempty"`
}

// CommitComment represents a GitHub comment on a commit
type CommitComment struct {
	Author string    `json:"author"`
	Body   string    `json:"body"`
	Date   time.Time `json:"date"`
}

// IssueReference represents a parsed issue/PR reference
type IssueReference struct {
	Number int    `json:"number"`
	Owner  string `json:"owner,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Type   string `json:"type"` // fixes, closes, related
	URL    string `json:"url"`

	external bool // the issue is in a repository other than the configured one
}

// label names the referenced issue: #12, or owner/repo#12 where the number
// alone would read as an issue of the configured repository.
func (r IssueReference) label() string {
	if r.external {
		return fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Number)
	}
	return fmt.Sprintf("#%d", r.Number)
}

// Lipgloss styles
var (
	historyHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("15")).
				Background(lipgloss.Color("63")).
				Padding(0, 1)

	hashStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("214")).
			Bold(true)

	dateStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245"))

	authorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("39"))

	changeTypeStyles = map[string]lipgloss.Style{
		"Fix":      lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true),
		"Add":      lipgloss.NewStyle().Foreground(lipgloss.Color("46")).Bold(true),
		"Update":   lipgloss.NewStyle().Foreground(lipgloss.Color("226")).Bold(true),
		"Remove":   lipgloss.NewStyle().Foreground(lipgloss.Color("196")),
		"Refactor": lipgloss.NewStyle().Foreground(lipgloss.Color("33")),
		"Docs":     lipgloss.NewStyle().Foreground(lipgloss.Color("141")),
		"Test":     lipgloss.NewStyle().Foreground(lipgloss.Color("208")),
		"Chore":    lipgloss.NewStyle().Foreground(lipgloss.Color("245")),
		"Change":   lipgloss.NewStyle().Foreground(lipgloss.Color("252")),
	}

	issueRefStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("75"))

	summaryStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Italic(true)
)

func newHistoryCommand() *cobra.Command {
	opts := &historyOptions{
		limit: 50,
	}

	cmd := &cobra.Command{
		Use:   "history <path> [path...]",
		Short: "Show git commit history with issue references",
		Long: `Show git commit history for file(s) or directories with issue/PR references.

Parses commit messages for issue references (#123, fixes #456) and creates
links to GitHub issues. Infers change type from commit prefixes (Fix:, Add:, etc.).

Safety protections:
  - Refuses to run from repository root without explicit path
  - Limited to 25 files by default (use --force to override)

Examples:
  gh pmu history cmd/move.go                    # History for single file
  gh pmu history cmd/                           # History for directory
  gh pmu history internal/api/ --since "1 week" # Recent changes only
  gh pmu history cmd/ --output                  # Write to History/ directory
  gh pmu history . --force                      # Override safety limits
  gh pmu history cmd/ --json                    # JSON output
  gh pmu history cmd/ --limit 100               # More commits`,
		Args: cobra.MinimumNArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHistory(cmd, args, opts)
		},
	}

	cmd.Flags().StringVar(&opts.since, "since", "", "Show commits since date (e.g., '2024-01-01', '1 week ago')")
	cmd.Flags().IntVar(&opts.limit, "limit", 50, "Maximum number of commits to show")
	cmd.Flags().BoolVar(&opts.output, "output", false, "Write output to History/ directory as markdown")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Override safety limits (root directory, file count)")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Output in JSON format")
	cmd.Flags().BoolVar(&opts.compact, "compact", false, "Force compact output even for single file")
	cmd.Flags().BoolVar(&opts.browser, "browser", false, "Open history in web browser")
	cmd.Flags().BoolVar(&opts.files, "files", false, "Show affected files for each commit")

	return cmd
}

func runHistory(cmd *cobra.Command, args []string, opts *historyOptions) error {
	// Load config for repo info
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get current directory: %w", err)
	}

	cfg, err := config.LoadFromDirectory(cwd)
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w\nRun 'gh pmu init' to create a configuration file", err)
	}

	return runHistoryWithDeps(cmd, args, opts, cfg, newCommitCommentClient)
}

// runHistoryWithDeps is runHistory from the loaded configuration on. The
// commits come from git in the working directory and their comments from the
// client newClient builds.
func runHistoryWithDeps(cmd *cobra.Command, args []string, opts *historyOptions, cfg *config.Config, newClient func() (commitCommentFetcher, error)) error {
	// git reads a negative --max-count as no limit and 0 as no commits (#1158).
	if opts.limit < 1 {
		return fmt.Errorf("invalid --limit value %d: must be 1 or greater", opts.limit)
	}

	// Default to current directory if no args
	paths := args
	if len(paths) == 0 {
		paths = []string{"."}
	}

	// history does not run cfg.Validate, so a malformed configured repository
	// is rejected here: the issue links and the commit comments both need it.
	repoOwner, repoName, err := parseRepoFromConfig(cfg)
	if err != nil {
		return err
	}
	// Both names go into the path of the commit comments request as they are.
	// Both are empty without a configured repository.
	if repoOwner != "" {
		if err := api.ValidateOwnerRepo(repoOwner, repoName); err != nil {
			return fmt.Errorf("invalid configured repository: %w", err)
		}
	}

	// Safety validation
	if err := validateHistorySafety(paths, opts); err != nil {
		return err
	}

	// Get commit history
	commits, err := getCommitHistory(paths, opts.since, opts.limit)
	if err != nil {
		return fmt.Errorf("failed to get commit history: %w", err)
	}

	if len(commits) == 0 {
		// --json prints an array whatever it holds (#1149).
		if opts.json {
			return outputHistoryJSON([]CommitInfo{})
		}
		fmt.Println("No commits found for the specified path(s).")
		return nil
	}

	// Determine if single file mode (detailed view)
	isSingleFile := len(paths) == 1 && !isDirectory(paths[0])

	// Commit bodies and comments that fail to load are warned about here and
	// reported in the result once the history is shown, as view does for an
	// issue's comments.
	var failures partialFailures

	// Parse references and infer change types
	for i := range commits {
		commits[i].ChangeType = inferChangeType(commits[i].Subject)
		// A body can hold a commit's only reference, so it is read for every
		// commit.
		body, err := getCommitBody(commits[i].Hash)
		if err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to read the body of commit %s: %v\n", commits[i].Hash, err)
			failures.add(fmt.Sprintf("read the body of commit %s", commits[i].Hash), err)
		}
		commits[i].References = parseCommitReferences(commits[i].Subject, repoOwner, repoName, body)

		// Fetch additional details for single file mode (or JSON output)
		if isSingleFile || opts.json {
			commits[i].Insertions, commits[i].Deletions = getCommitStats(commits[i].Hash, paths)
			commits[i].Body = body
		}

		// Fetch file info for directory mode (or when --files flag is used)
		if !isSingleFile || opts.files {
			commits[i].Files, commits[i].FileCount = getCommitFiles(commits[i].Hash, paths)
		}
	}

	if isSingleFile || opts.json {
		loadCommitCommentsWith(newClient, commits, repoOwner, repoName, os.Stderr, &failures)
	}

	// Generate target path string for display
	targetPath := strings.Join(paths, ", ")

	// Output based on format
	var outErr error
	switch {
	case opts.json:
		outErr = outputHistoryJSON(commits)
	case opts.browser:
		outErr = openHistoryInBrowser(commits, targetPath, repoOwner, repoName)
	case opts.output:
		outErr = outputMarkdown(commits, targetPath, repoOwner, repoName)
	case isSingleFile && !opts.compact:
		// Default: styled screen output
		renderDetailedHistoryScreen(commits, targetPath)
	default:
		renderHistoryScreen(commits, targetPath, opts.files)
	}
	if outErr != nil {
		return outErr
	}
	return failures.err(fmt.Sprintf("showed %d commits", len(commits)))
}

// validateHistorySafety checks safety constraints
func validateHistorySafety(paths []string, opts *historyOptions) error {
	if opts.force {
		return nil
	}

	// Check for repository root. git returns a forward-slash path even on Windows,
	// so normalize it to OS-native separators for a reliable comparison below.
	repoRoot, err := getRepoRoot()
	if err != nil {
		return nil // Can't determine, let git handle it
	}
	repoRoot = filepath.Clean(repoRoot)

	cwd, err := os.Getwd()
	if err != nil {
		return nil
	}

	for _, path := range paths {
		absPath := path
		if !filepath.IsAbs(path) {
			absPath = filepath.Join(cwd, path)
		}
		absPath = filepath.Clean(absPath)

		// Refuse whenever the path resolves to the repository root, regardless of
		// the working directory. The previous inner `cwd == repoRoot` gate let a
		// subdirectory target the root via `..` or an absolute path.
		if absPath == repoRoot {
			return fmt.Errorf("refusing to run at repository root\n" +
				"Specify a subdirectory or file, or use --force to override")
		}
	}

	// Check file count
	totalFiles := 0
	for _, path := range paths {
		count, err := countFilesInPath(path)
		if err != nil {
			continue
		}
		totalFiles += count
	}

	if totalFiles > 25 {
		return fmt.Errorf("path contains %d files (limit is 25)\n"+
			"Use --force to override this limit", totalFiles)
	}

	return nil
}

// getRepoRoot returns the git repository root
func getRepoRoot() (string, error) {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

// countFilesInPath counts tracked files in a path
func countFilesInPath(path string) (int, error) {
	cmd := exec.Command("git", "ls-files", "--", path)
	output, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return 0, nil
	}
	return len(lines), nil
}

// getCommitHistory executes git log and parses the output
func getCommitHistory(paths []string, since string, limit int) ([]CommitInfo, error) {
	args := []string{
		"log",
		"--format=%h%x00%an%x00%aI%x00%s",
		fmt.Sprintf("--max-count=%d", limit),
	}

	if since != "" {
		args = append(args, fmt.Sprintf("--since=%s", since))
	}

	args = append(args, "--")
	args = append(args, paths...)

	cmd := exec.Command("git", args...)
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	return parseCommitLog(strings.TrimSpace(string(output))), nil
}

// parseCommitLog parses git log output using null byte delimiters.
// Format: %h%x00%an%x00%aI%x00%s (one commit per line).
func parseCommitLog(output string) []CommitInfo {
	if output == "" {
		return nil
	}

	lines := strings.Split(output, "\n")
	var commits []CommitInfo
	for _, line := range lines {
		parts := strings.SplitN(line, "\x00", 4)
		if len(parts) != 4 {
			continue
		}

		date, err := time.Parse(time.RFC3339, parts[2])
		if err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to parse commit date %q: %v\n", parts[2], err)
		}
		commits = append(commits, CommitInfo{
			Hash:    parts[0],
			Author:  parts[1],
			Date:    date,
			Subject: parts[3],
		})
	}

	return commits
}

// inferChangeType determines the change type from commit subject prefix
func inferChangeType(subject string) string {
	prefixMap := map[string]string{
		"fix":      "Fix",
		"bug":      "Fix",
		"add":      "Add",
		"feat":     "Add",
		"feature":  "Add",
		"update":   "Update",
		"enhance":  "Update",
		"remove":   "Remove",
		"delete":   "Remove",
		"refactor": "Refactor",
		"docs":     "Docs",
		"doc":      "Docs",
		"test":     "Test",
		"chore":    "Chore",
		"build":    "Chore",
		"ci":       "Chore",
	}

	lowerSubject := strings.ToLower(subject)
	for prefix, changeType := range prefixMap {
		if strings.HasPrefix(lowerSubject, prefix+":") ||
			strings.HasPrefix(lowerSubject, prefix+"(") ||
			strings.HasPrefix(lowerSubject, prefix+" ") {
			return changeType
		}
	}
	return "Change"
}

// parseCommitReferences extracts all issue/PR references from a commit message:
// its subject and, where given, its body. Each is matched on its own, so that a
// keyword ending the subject does not join a number opening the body.
func parseCommitReferences(subject, defaultOwner, defaultRepo string, body ...string) []IssueReference {
	texts := append([]string{subject}, body...)
	var refs []IssueReference
	// GitHub ignores case in owner and repository names.
	seen := make(map[string]bool)
	add := func(owner, repo, digits, refType string) {
		num, _ := strconv.Atoi(digits)
		key := strings.ToLower(fmt.Sprintf("%s/%s#%d", owner, repo, num))
		if seen[key] {
			return
		}
		seen[key] = true
		refs = append(refs, IssueReference{
			Number:   num,
			Owner:    owner,
			Repo:     repo,
			Type:     refType,
			URL:      issueReferenceURL(owner, repo, num),
			external: !strings.EqualFold(owner, defaultOwner) || !strings.EqualFold(repo, defaultRepo),
		})
	}

	// No issue number starts with 0, and a number ends at a word boundary, so
	// that colors such as #000000 and #1a2b3c are not read as issues. A color of
	// digits only that starts with another, such as #333333, cannot be told from
	// an issue number and is read as one.

	// Pattern: fixes #123, closes #456, resolves #789. The keyword is a whole
	// word: \b would take the é of "préfix" for a boundary.
	actionPattern := regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}_])(fix(?:e[sd])?|close[sd]?|resolve[sd]?)\s+#([1-9]\d*)\b`)
	actionTypeMap := map[string]string{
		"fix": "fixes", "fixes": "fixes", "fixed": "fixes",
		"close": "closes", "closes": "closes", "closed": "closes",
		"resolve": "resolves", "resolves": "resolves", "resolved": "resolves",
	}
	for _, match := range submatchesIn(actionPattern, texts) {
		keyword := strings.ToLower(match[1])
		refType := actionTypeMap[keyword]
		if refType == "" {
			refType = keyword
		}
		add(defaultOwner, defaultRepo, match[2], refType)
	}

	// Pattern: owner/repo#123, not the tail of a longer path or a URL. A
	// repository name can hold dots, but is not made of them alone.
	crossRepoPattern := regexp.MustCompile(`(?:^|[^\w./-])(\w[\w-]*)/([\w.-]*[\w-][\w.-]*)#([1-9]\d*)\b`)
	for _, match := range submatchesIn(crossRepoPattern, texts) {
		configured := strings.EqualFold(match[1], defaultOwner) && strings.EqualFold(match[2], defaultRepo)
		if configured || !fileName.MatchString(match[2]) {
			add(match[1], match[2], match[3], "related")
		}
	}

	// Pattern: simple #123 (not already captured)
	simplePattern := regexp.MustCompile(`(?:^|[^/\w])#([1-9]\d*)\b`)
	for _, match := range submatchesIn(simplePattern, texts) {
		add(defaultOwner, defaultRepo, match[1], "related")
	}

	return refs
}

// fileName matches a name that ends like a document or a source file, so that
// docs/guide.md#3 is read as a path and not as a repository. .js is not among
// the endings: repository names such as next.js have it.
var fileName = regexp.MustCompile(`(?i)\.(md|markdown|mdx|rst|adoc|txt|json|ya?ml|toml|xml|html?|go|py|rb|rs|java|kt|c|h|cpp|cs|sh|tsx?|jsx)$`)

// submatchesIn returns the matches of pattern in each of texts, in order.
func submatchesIn(pattern *regexp.Regexp, texts []string) [][]string {
	var matches [][]string
	for _, text := range texts {
		matches = append(matches, pattern.FindAllStringSubmatch(text, -1)...)
	}
	return matches
}

// issueReferenceURL builds the GitHub issue URL for a reference. Owner and
// repo come from the project config or a commit message, so each is
// path-escaped, as the commit URL in generateHistoryHTML is.
func issueReferenceURL(owner, repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/%s/issues/%d",
		url.PathEscape(owner), url.PathEscape(repo), number)
}

// parseRepoFromConfig extracts owner and repo from config. Both are empty when
// no repository is configured; a malformed one is an error.
func parseRepoFromConfig(cfg *config.Config) (string, string, error) {
	return resolveRepoFilter(cfg, "")
}

// renderHistoryScreen outputs styled history to terminal
func renderHistoryScreen(commits []CommitInfo, targetPath string, showFiles bool) {
	// Header
	header := historyHeaderStyle.Render(fmt.Sprintf(" %s ", stripControlChars(targetPath)))
	commitCount := fmt.Sprintf("%d commits", len(commits))

	fmt.Printf("\n%s  %s\n\n", header, summaryStyle.Render(commitCount))

	// Count change types for summary
	typeCounts := make(map[string]int)

	// Commit entries
	for _, commit := range commits {
		typeCounts[commit.ChangeType]++

		// Hash and date
		hashStr := hashStyle.Render(commit.Hash)
		dateStr := dateStyle.Render(commit.Date.Format("2006-01-02"))
		// Padded before styling: the color codes take no column.
		authorStr := authorStyle.Render(padRight(truncateString(stripControlChars(commit.Author), 12), 12))

		// Change type badge
		typeStyle, ok := changeTypeStyles[commit.ChangeType]
		if !ok {
			typeStyle = changeTypeStyles["Change"]
		}
		typeStr := typeStyle.Render(fmt.Sprintf("[%s]", commit.ChangeType))

		// Subject (truncated)
		subjectStr := truncateString(stripControlChars(commit.Subject), 45)

		// Issue references
		var refStrs []string
		for _, ref := range commit.References {
			refStrs = append(refStrs, issueRefStyle.Render(ref.label()))
		}
		refStr := ""
		if len(refStrs) > 0 {
			refStr = " " + strings.Join(refStrs, " ")
		}

		// File count suffix
		fileCountStr := ""
		if commit.FileCount > 0 {
			fileCountStr = fileCountStyle.Render(fmt.Sprintf(" (%d files)", commit.FileCount))
		}

		fmt.Printf("  %s  %s  %s  %s %s%s%s\n",
			hashStr, dateStr, authorStr, typeStr, subjectStr, refStr, fileCountStr)

		// Show file list if --files flag is used
		if showFiles && len(commit.Files) > 0 {
			printCommitFiles(commit.Files)
			fmt.Println()
		}
	}

	// Summary line
	fmt.Println()
	var summaryParts []string
	typeOrder := []string{"Fix", "Add", "Update", "Remove", "Refactor", "Docs", "Test", "Chore", "Change"}
	for _, t := range typeOrder {
		if count, ok := typeCounts[t]; ok && count > 0 {
			style := changeTypeStyles[t]
			summaryParts = append(summaryParts, style.Render(fmt.Sprintf("%s: %d", t, count)))
		}
	}
	if len(summaryParts) > 0 {
		fmt.Printf("  %s\n\n", strings.Join(summaryParts, " | "))
	}
}

// printCommitFiles lists the files of a commit on the screen, indented.
func printCommitFiles(files []string) {
	for _, file := range files {
		// One name a line: stripControlChars keeps a line break.
		name := strings.ReplaceAll(stripControlChars(file), "\n", " ")
		fmt.Printf("      %s\n", filePathStyle.Render(name))
	}
}

// outputHistoryJSON outputs commits as JSON
func outputHistoryJSON(commits []CommitInfo) error {
	return writeJSON(os.Stdout, commits, "  ")
}

// mdReplacer backslash-escapes markdown special characters and writes < and >
// as entities so that raw HTML stays text. A line break, which a path argument
// can hold, becomes a space. It makes one pass over the input, so the
// backslashes and entities it adds are not escaped again, while a backslash
// already in the input cannot cancel the escape added after it.
var mdReplacer = strings.NewReplacer(
	"\r\n", " ",
	"\r", " ",
	"\n", " ",
	`\`, `\\`,
	`<`, `&lt;`,
	`>`, `&gt;`,
	`|`, `\|`,
	`[`, `\[`,
	`]`, `\]`,
	`*`, `\*`,
	`_`, `\_`,
	"`", "\\`",
)

// entityReference matches input that markdown would decode as an entity.
var entityReference = regexp.MustCompile(`&(#[0-9]+|#[xX][0-9a-fA-F]+|[A-Za-z][A-Za-z0-9]*);`)

// escapeMarkdown escapes text from commits and arguments for the markdown report.
// Only an & that starts an entity is rewritten, so that the entity is shown as
// typed; any other & stays, so that a bare URL's query string is not altered.
func escapeMarkdown(s string) string {
	return mdReplacer.Replace(entityReference.ReplaceAllString(s, "&amp;${1};"))
}

// reservedFilenameRun matches a run of path separators, dots and the characters
// Windows forbids in a filename (< > : " | ? * and control characters), each
// run replaced by one "-" in a report name.
var reservedFilenameRun = regexp.MustCompile(`[/\\.<>:"|?*\x00-\x1f]+`)

// reservedDeviceStem matches a stem Windows reserves as a device name (CON, PRN,
// AUX, NUL, COM0-COM9, LPT0-LPT9 and the superscript-digit COM/LPT forms),
// case-insensitively. Windows reserves the name whatever extension follows it,
// so aux.md is as invalid as aux, and ignores trailing spaces before it, so
// "aux .md" is too.
var reservedDeviceStem = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9¹²³]|lpt[0-9¹²³]) *$`)

// outputMarkdown writes history to a markdown file in History/ directory
func outputMarkdown(commits []CommitInfo, targetPath, repoOwner, repoName string) error {
	// Create History/ directory
	historyDir := "History"
	if err := refuseLink(historyDir); err != nil {
		return fmt.Errorf("cannot write history file: %w", err)
	}
	if err := os.MkdirAll(historyDir, 0750); err != nil {
		return fmt.Errorf("failed to create History directory: %w", err)
	}

	// Generate filename from path. Each run of path separators, dots and the
	// characters Windows forbids in a filename becomes one "-",
	// so a drive-letter target such as C:\repo\cmd yields C-repo-cmd.md. A stem
	// that is exactly a Windows reserved device name gains a "-history" suffix,
	// so a target of aux yields aux-history.md rather than the device aux.md.
	filename := strings.ReplaceAll(targetPath, ", ", "_")
	filename = reservedFilenameRun.ReplaceAllString(filename, "-")
	filename = strings.Trim(filename, "-")
	if filename == "" {
		filename = "history"
	}
	if reservedDeviceStem.MatchString(filename) {
		filename += "-history"
	}
	filename = filename + ".md"
	fullPath := filepath.Join(historyDir, filename)

	// Generate markdown content
	var b strings.Builder
	fmt.Fprintf(&b, "# History: %s\n\n", escapeMarkdown(targetPath))
	fmt.Fprintf(&b, "Generated: %s\n\n", time.Now().Format("2006-01-02 15:04:05"))
	b.WriteString("---\n\n")

	// Summary counts
	typeCounts := make(map[string]int)
	for _, commit := range commits {
		typeCounts[commit.ChangeType]++
	}

	b.WriteString("## Summary\n\n")
	fmt.Fprintf(&b, "**Total Commits:** %d\n\n", len(commits))
	typeOrder := []string{"Fix", "Add", "Update", "Remove", "Refactor", "Docs", "Test", "Chore", "Change"}
	for _, t := range typeOrder {
		if count, ok := typeCounts[t]; ok && count > 0 {
			fmt.Fprintf(&b, "- **%s:** %d\n", t, count)
		}
	}
	b.WriteString("\n---\n\n")

	// Commits table
	b.WriteString("## Commits\n\n")
	b.WriteString("| Commit | Date | Author | Type | Message | Issues |\n")
	b.WriteString("|--------|------|--------|------|---------|--------|\n")

	for _, commit := range commits {
		// Issue references as links
		var issueLinks []string
		for _, ref := range commit.References {
			issueLinks = append(issueLinks, fmt.Sprintf("[%s](%s)", escapeMarkdown(ref.label()), ref.URL))
		}
		issuesStr := "-"
		if len(issueLinks) > 0 {
			issuesStr = strings.Join(issueLinks, ", ")
		}

		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n",
			escapeMarkdown(commit.Hash),
			commit.Date.Format("2006-01-02"),
			escapeMarkdown(commit.Author),
			escapeMarkdown(commit.ChangeType),
			escapeMarkdown(commit.Subject),
			issuesStr,
		)
	}

	// Write file
	if err := refuseLink(fullPath); err != nil {
		return fmt.Errorf("cannot write history file: %w", err)
	}
	if err := os.WriteFile(fullPath, []byte(b.String()), 0600); err != nil {
		return fmt.Errorf("failed to write history file: %w", err)
	}

	// The file name is made from the paths, which the screen output strips too.
	fmt.Printf("✓ History written to %s\n", stripControlChars(fullPath))
	return nil
}

// isDirectory checks if a path is a directory
func isDirectory(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		// If path doesn't exist locally, check if it ends with /
		return strings.HasSuffix(path, "/") || strings.HasSuffix(path, "\\")
	}
	return info.IsDir()
}

// relativeTime returns a human-readable relative time string
func relativeTime(t time.Time) string {
	now := time.Now()
	diff := now.Sub(t)

	switch {
	case diff < time.Minute:
		return "just now"
	case diff < time.Hour:
		mins := int(diff.Minutes())
		if mins == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", mins)
	case diff < 24*time.Hour:
		hours := int(diff.Hours())
		if hours == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", hours)
	case diff < 7*24*time.Hour:
		days := int(diff.Hours() / 24)
		if days == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", days)
	case diff < 30*24*time.Hour:
		weeks := int(diff.Hours() / 24 / 7)
		if weeks == 1 {
			return "1 week ago"
		}
		return fmt.Sprintf("%d weeks ago", weeks)
	case diff < 365*24*time.Hour:
		months := int(diff.Hours() / 24 / 30)
		if months == 1 {
			return "1 month ago"
		}
		return fmt.Sprintf("%d months ago", months)
	default:
		years := int(diff.Hours() / 24 / 365)
		if years == 1 {
			return "1 year ago"
		}
		return fmt.Sprintf("%d years ago", years)
	}
}

// getCommitStats returns insertions and deletions for a commit on specific paths
func getCommitStats(hash string, paths []string) (int, int) {
	args := []string{"show", "--stat", "--format=", hash, "--"}
	args = append(args, paths...)

	cmd := exec.Command("git", args...)
	output, err := cmd.Output()
	if err != nil {
		return 0, 0
	}

	// Parse the last line which contains: " N files changed, X insertions(+), Y deletions(-)"
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 0 {
		return 0, 0
	}

	lastLine := lines[len(lines)-1]

	var insertions, deletions int

	// Match insertions
	insMatch := regexp.MustCompile(`(\d+) insertion`).FindStringSubmatch(lastLine)
	if len(insMatch) > 1 {
		insertions, _ = strconv.Atoi(insMatch[1])
	}

	// Match deletions
	delMatch := regexp.MustCompile(`(\d+) deletion`).FindStringSubmatch(lastLine)
	if len(delMatch) > 1 {
		deletions, _ = strconv.Atoi(delMatch[1])
	}

	return insertions, deletions
}

// trailerLine matches a line that history leaves out of the block of trailers
// closing a commit body: a co-author or sign-off trailer, or the line a tool
// signs a message with, which opens with a robot or is nothing but "Generated
// with" and a link.
var trailerLine = regexp.MustCompile(`(?i)^(co-authored-by:|signed-off-by:|🤖\s*generated with\b|generated with \[[^\]]*\]\([^)]*\)\s*$)`)

// otherTrailerLine matches the other lines such a block can hold. A word and a
// colon open sentences too, so a "Token: value" line counts only where the
// token or the value marks it: a "-by" trailer, an address copied in, or a
// hyphenated or known token with a value of one word. A BREAKING
// CHANGE footer, the line git cherry-pick -x writes and a line that only cites
// issues count too.
var otherTrailerLine = regexp.MustCompile(`(?i)^(` +
	`([a-z]+-)+by:(\s|$)` +
	`|cc:[^<>]*<\S+@\S+>\s*$` +
	`|([a-z]+(-[a-z]+)+|cc|link|bug|issue|refs?|fix(e[sd])?|close[sd]?|resolve[sd]?):\s+\S+\s*$` +
	`|(?-i:BREAKING[ -]CHANGE):(\s|$)` +
	`|\(cherry picked from commit [0-9a-f]+\)\s*$` +
	`|(refs|fix(e[sd])?|close[sd]?|resolve[sd]?):?\s+\S*#\d+([\s,]+(and\s+)?\S*#\d+)*\s*$)`)

// isContinuation reports whether line is an indented line with text, which
// below a trailer continues its value.
func isContinuation(line string) bool {
	indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
	return indented && strings.TrimSpace(line) != ""
}

// isTrailerParagraph reports whether paragraph holds trailers only. An
// indented line after the first continues the value of the trailer above it.
func isTrailerParagraph(paragraph []string) bool {
	for i, line := range paragraph {
		continued := i > 0 && isContinuation(line)
		if !continued && !trailerLine.MatchString(line) && !otherTrailerLine.MatchString(line) {
			return false
		}
	}
	return true
}

// removeTrailers takes the trailerLine lines out of the paragraphs that close
// body and hold trailers only, up to the first one that holds anything else.
// The same words before that, or beside prose, are prose.
func removeTrailers(body string) string {
	lines := strings.Split(body, "\n")
	isBlank := func(line string) bool { return strings.TrimSpace(line) == "" }

	// Walk back a paragraph at a time to where the trailers start.
	start := len(lines)
	for end := len(lines); end > 0; {
		begin := end
		for begin > 0 && !isBlank(lines[begin-1]) {
			begin--
		}
		if begin == end { // a blank line between paragraphs
			end--
			continue
		}
		if !isTrailerParagraph(lines[begin:end]) {
			break
		}
		start, end = begin, begin
	}

	kept := lines[:start:start]
	leftOut := false
	for _, line := range lines[start:] {
		// The continuation of a trailer left out goes with it.
		leftOut = trailerLine.MatchString(line) || leftOut && isContinuation(line)
		// A paragraph removed whole must not leave a second blank line.
		doubled := isBlank(line) && len(kept) > 0 && isBlank(kept[len(kept)-1])
		if !leftOut && !doubled {
			kept = append(kept, line)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// getCommitBody retrieves the full commit message body (excluding subject).
// --no-show-signature keeps the check log.showSignature asks for out of it.
func getCommitBody(hash string) (string, error) {
	cmd := exec.Command("git", "log", "-1", "--no-show-signature", "--format=%b", hash)
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return removeTrailers(strings.TrimSpace(string(output))), nil
}

// commitCommentAPI represents a single commit comment from the GitHub REST API.
type commitCommentAPI struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// commitCommentFetcher abstracts the REST API call for testability.
type commitCommentFetcher interface {
	Get(path string, response interface{}) error
}

// commitCommentsPerPage is the page size asked of the commit comments
// endpoint, to keep the number of requests down. GitHub documents per_page as
// "The number of results per page (max 100)", default 30, and page as "The
// page number of the results to fetch", default 1, for "List commit comments"
// (https://docs.github.com/en/rest/commits/comments). It is a request only:
// fetchCommitComments does not rely on the server serving pages this large.
const commitCommentsPerPage = 100

// commitCommentsMaxPages bounds the comments requests made for one commit:
// 10,000 comments at the page size asked for. See fetchCommitComments for why
// the loop needs a bound.
const commitCommentsMaxPages = 100

// newCommitCommentClient builds the REST client the comments requests go
// through. Tests replace it.
var newCommitCommentClient = func() (commitCommentFetcher, error) {
	client, err := api.NewRESTClient()
	if err != nil {
		return nil, err
	}
	return client, nil
}

// loadCommitComments fills in the GitHub comments of each commit, through one
// REST client built for the whole run. A request that fails leaves that commit
// without comments, so it is reported rather than passed off as a commit
// nobody commented on: a warning on warn and a step in failures. A client that
// cannot be built is reported once, for every commit. Without a configured
// repository there is nothing to ask.
//
// Every error is reported, with no exception for a commit the repository does
// not have, which getCommitHistory returns for local work not yet pushed. The
// endpoint (https://docs.github.com/en/rest/commits/comments#list-comments-for-a-commit)
// answers such a SHA with HTTP 200 and the body [], not an error status:
// observed against the live API on 2026-12-06 (#1065); that observation, not
// the documentation page, is the source for it. So an unpushed commit reads as one
// with no comments, and TestRunHistory_CommitTheRemoteDoesNotHaveReportsNoWarningOrFailure
// pins that response. Were GitHub to start answering it with an error, that
// error would become a warning and a partial failure here.
func loadCommitComments(commits []CommitInfo, owner, repo string, warn io.Writer, failures *partialFailures) {
	loadCommitCommentsWith(newCommitCommentClient, commits, owner, repo, warn, failures)
}

// loadCommitCommentsWith is loadCommitComments with the client newClient builds.
func loadCommitCommentsWith(newClient func() (commitCommentFetcher, error), commits []CommitInfo, owner, repo string, warn io.Writer, failures *partialFailures) {
	// A warning quotes the API's error, which is remote text.
	warn = controlStripper{warn}
	if owner == "" || repo == "" || len(commits) == 0 {
		return
	}

	client, err := newClient()
	if err != nil {
		_, _ = fmt.Fprintf(warn, "Warning: failed to fetch commit comments: could not create REST client: %v\n", err)
		failures.add("create REST client for commit comments", err)
		return
	}

	for i := range commits {
		comments, err := fetchCommitComments(client, commits[i].Hash, owner, repo)
		if err != nil {
			_, _ = fmt.Fprintf(warn, "Warning: failed to fetch comments for commit %s: %v\n", commits[i].Hash, err)
			failures.add(fmt.Sprintf("fetch comments for commit %s", commits[i].Hash), err)
			continue
		}
		commits[i].Comments = comments
	}
}

// fetchCommitComments is the testable implementation that uses a commitCommentFetcher.
// It requests the comments a page at a time until a page comes back empty, so
// a commit with more comments than one page holds returns all of them however
// many the server puts on a page, at the cost of one extra request per commit.
//
// The empty page is observed convention, not documented contract. GitHub's
// documented end-of-results signal is a link response header that no longer
// carries rel="next"
// (https://docs.github.com/en/rest/using-the-rest-api/using-pagination-in-the-rest-api),
// and that page does not say what a page past the end returns.
// commitCommentFetcher.Get does not expose headers, so the loop cannot read
// the documented signal. It is bounded instead, so a server that breaks the
// convention gets an error rather than an endless run: a page identical to the
// one before it means the page parameter was ignored, and
// commitCommentsMaxPages non-empty pages means the comments never ended.
//
// A page that fails, and either bound, returns the error and no comments: a
// partial list would read as the whole of it.
func fetchCommitComments(client commitCommentFetcher, hash, owner, repo string) ([]CommitComment, error) {
	var comments []CommitComment
	var previous []commitCommentAPI
	for page := 1; page <= commitCommentsMaxPages; page++ {
		endpoint := fmt.Sprintf("repos/%s/%s/commits/%s/comments?per_page=%d&page=%d",
			owner, repo, hash, commitCommentsPerPage, page)

		var apiComments []commitCommentAPI
		if err := client.Get(endpoint, &apiComments); err != nil {
			return nil, err
		}

		if len(apiComments) == 0 {
			return comments, nil
		}
		if reflect.DeepEqual(apiComments, previous) {
			return nil, fmt.Errorf("page %d of the comments is identical to page %d: the server ignored the page parameter",
				page, page-1)
		}
		previous = apiComments

		for _, c := range apiComments {
			date, parseErr := time.Parse(time.RFC3339, c.CreatedAt)
			if parseErr != nil {
				// The parse error quotes the date and keeps its DEL characters.
				_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to parse comment date %q: %v\n", c.CreatedAt, parseErr)
			}
			comments = append(comments, CommitComment{
				Author: c.User.Login,
				Body:   c.Body,
				Date:   date,
			})
		}
	}

	return nil, fmt.Errorf("the comments did not end within %d pages; not returning a partial list", commitCommentsMaxPages)
}

// getCommitFiles returns the list of files changed in a commit, filtered by paths.
// git ends each name with a NUL (-z), which leaves it as it is: without -z, a
// name holding non-ASCII characters is quoted and octal-escaped unless
// core.quotepath is off. --no-show-signature holds off log.showSignature, whose
// check text git writes ahead of the names with no NUL after it.
func getCommitFiles(hash string, paths []string) ([]string, int) {
	args := []string{"show", "--no-show-signature", "--name-only", "-z", "--format=", hash}
	// "." is a pathspec too: from a subdirectory it means that directory.
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}

	cmd := exec.Command("git", args...)
	output, err := cmd.Output()
	if err != nil {
		return nil, 0
	}

	var files []string
	for _, name := range strings.Split(string(output), "\x00") {
		if name == "" {
			continue
		}
		// The screen and --json replace a byte that is not valid UTF-8 with
		// U+FFFD, so such a name is quoted to keep its bytes apart.
		if !utf8.ValidString(name) {
			name = strconv.Quote(name)
		}
		files = append(files, name)
	}

	return files, len(files)
}

// Additional styles for detailed view
var (
	detailBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(0, 1).
			MarginBottom(1)

	detailHeaderStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("15")).
				Background(lipgloss.Color("63")).
				Padding(0, 1).
				MarginBottom(1)

	separatorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("240"))

	insertStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("46"))

	deleteStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("196"))

	urlStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("75")).
			Underline(true)

	relTimeStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Italic(true)

	bodyStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("252")).
			TabWidth(lipgloss.NoTabConversion)

	commentStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("229")).
			TabWidth(lipgloss.NoTabConversion)

	commentAuthorStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("117")).
				Bold(true)

	filePathStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245"))

	fileCountStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Italic(true)
)

// renderDetailedHistoryScreen outputs detailed history for single file
func renderDetailedHistoryScreen(commits []CommitInfo, targetPath string) {
	// Text from git and GitHub, which others can write, goes through
	// stripControlChars before the styles add their own sequences.
	targetPath = stripControlChars(targetPath)

	// Header box
	headerContent := fmt.Sprintf("%s\n%d commits", targetPath, len(commits))
	if len(commits) > 0 {
		headerContent = fmt.Sprintf("%s\n%d commits | Last modified: %s",
			targetPath, len(commits), commits[0].Date.Format("2006-01-02"))
	}

	fmt.Println()
	fmt.Println(detailBoxStyle.Render(detailHeaderStyle.Render(headerContent)))
	fmt.Println()

	separator := separatorStyle.Render(strings.Repeat("─", 60))

	for i, commit := range commits {
		// Header line: hash | date | author
		hashStr := hashStyle.Render(commit.Hash)
		dateStr := dateStyle.Render(commit.Date.Format("2006-01-02"))
		authorStr := authorStyle.Render(stripControlChars(commit.Author))
		relTime := relTimeStyle.Render(fmt.Sprintf("(%s)", relativeTime(commit.Date)))

		fmt.Printf("%s | %s | %s %s\n", hashStr, dateStr, authorStr, relTime)
		fmt.Println(separator)

		// Full subject (not truncated)
		fmt.Printf("%s\n", stripControlChars(commit.Subject))

		// Commit body (if present)
		if commit.Body != "" {
			fmt.Println()
			// A line at a time: rendered as one block, every line is padded to
			// the widest, with a kept tab measured as no width.
			for _, line := range strings.Split(stripControlChars(commit.Body), "\n") {
				fmt.Println(bodyStyle.Render(line))
			}
		}
		fmt.Println()

		// Change type
		typeStyle, ok := changeTypeStyles[commit.ChangeType]
		if !ok {
			typeStyle = changeTypeStyles["Change"]
		}
		fmt.Printf("Type: %s\n", typeStyle.Render(commit.ChangeType))

		// Issue references with full URLs
		if len(commit.References) > 0 {
			for _, ref := range commit.References {
				fmt.Printf("Issue: %s %s\n",
					issueRefStyle.Render(ref.label()),
					urlStyle.Render(fmt.Sprintf("(%s)", ref.URL)))
			}
		}

		// Line stats
		if commit.Insertions > 0 || commit.Deletions > 0 {
			insStr := insertStyle.Render(fmt.Sprintf("+%d", commit.Insertions))
			delStr := deleteStyle.Render(fmt.Sprintf("-%d", commit.Deletions))
			fmt.Printf("Lines: %s %s\n", insStr, delStr)
		}

		// history fetches the files of a single file's commits only for --files.
		if len(commit.Files) > 0 {
			fmt.Println("Files:")
			printCommitFiles(commit.Files)
		}

		// GitHub commit comments
		if len(commit.Comments) > 0 {
			fmt.Printf("\n💬 Comments (%d):\n", len(commit.Comments))
			for _, comment := range commit.Comments {
				authorStr := commentAuthorStyle.Render("@" + stripControlChars(comment.Author))
				dateStr := relTimeStyle.Render(fmt.Sprintf("(%s)", relativeTime(comment.Date)))
				fmt.Printf("  %s %s:\n", authorStr, dateStr)
				// Indent comment body
				for _, line := range strings.Split(stripControlChars(comment.Body), "\n") {
					fmt.Printf("    %s\n", commentStyle.Render(line))
				}
			}
		}

		// Separator between commits (except last)
		if i < len(commits)-1 {
			fmt.Printf("\n%s\n\n", separator)
		} else {
			fmt.Println()
		}
	}

	// Summary
	typeCounts := make(map[string]int)
	totalIns, totalDel := 0, 0
	for _, commit := range commits {
		typeCounts[commit.ChangeType]++
		totalIns += commit.Insertions
		totalDel += commit.Deletions
	}

	var summaryParts []string
	typeOrder := []string{"Fix", "Add", "Update", "Remove", "Refactor", "Docs", "Test", "Chore", "Change"}
	for _, t := range typeOrder {
		if count, ok := typeCounts[t]; ok && count > 0 {
			style := changeTypeStyles[t]
			summaryParts = append(summaryParts, style.Render(fmt.Sprintf("%s: %d", t, count)))
		}
	}

	fmt.Println(separator)
	if len(summaryParts) > 0 {
		fmt.Printf("Summary: %s\n", strings.Join(summaryParts, " | "))
	}
	if totalIns > 0 || totalDel > 0 {
		fmt.Printf("Total changes: %s %s\n",
			insertStyle.Render(fmt.Sprintf("+%d", totalIns)),
			deleteStyle.Render(fmt.Sprintf("-%d", totalDel)))
	}
	fmt.Println()
}

// Seams for openHistoryInBrowser: tests replace them to keep the report out of
// the project tmp directory and to inspect the launch without starting a browser.
var (
	createHistoryTempFile = config.CreateTempFile
	startBrowserCommand   = func(cmd *exec.Cmd) error { return cmd.Start() }
)

// browserCommand builds the command that opens filePath in the default browser on goos.
func browserCommand(goos, filePath string) *exec.Cmd {
	switch goos {
	case "windows":
		// rundll32 passes its target straight to the default file handler;
		// `cmd /c start` would let cmd.exe parse & | ^ in it as shell syntax.
		// rundll32 hands FileProtocolHandler the raw rest of its command line,
		// so the target goes as a percent-encoded file URL: one token with no
		// space or quote, which Go's argv quoting leaves untouched.
		// Verified by a manual launch on 2026-12-05 (Windows 11, 10.0.26300):
		// a percent-encoded file:/// URL with spaces in both a directory and
		// the file name opened the right file in the default browser via
		// url.dll FileProtocolHandler. The unit tests check argv shape only.
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", windowsFileURL(filePath))
	case "darwin":
		return exec.Command("open", filePath)
	default: // linux, etc.
		return exec.Command("xdg-open", filePath)
	}
}

// windowsFileURL converts a Windows path (C:\dir\f.html) to a file URL
// (file:///C:/dir/f.html) with spaces and other unsafe characters
// percent-encoded.
func windowsFileURL(path string) string {
	u := url.URL{Scheme: "file", Path: "/" + strings.ReplaceAll(path, `\`, "/")}
	return u.String()
}

// openHistoryInBrowser generates HTML and opens it in the default browser
func openHistoryInBrowser(commits []CommitInfo, targetPath, repoOwner, repoName string) error {
	htmlContent := generateHistoryHTML(commits, targetPath, repoOwner, repoName)

	// Create temp file in project tmp directory
	tmpFile, err := createHistoryTempFile("gh-pmu-history-*.html")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	filePath := tmpFile.Name()

	if _, err := tmpFile.WriteString(htmlContent); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to write HTML: %w", err)
	}
	// Close before launch so the browser reads a complete file no handle holds.
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to write HTML: %w", err)
	}

	cmd := browserCommand(runtime.GOOS, filePath)
	if err := startBrowserCommand(cmd); err != nil {
		return fmt.Errorf("failed to open browser: %w", err)
	}

	fmt.Printf("Opened history in browser: %s\n", filePath)
	return nil
}

// generateHistoryHTML creates an HTML document for the commit history
func generateHistoryHTML(commits []CommitInfo, targetPath, repoOwner, repoName string) string {
	var sb strings.Builder

	// HTML header with styles
	sb.WriteString(`<!DOCTYPE html>
<html>
<head>
  <meta charset="UTF-8">
  <title>History: ` + html.EscapeString(targetPath) + `</title>
  <style>
    * { box-sizing: border-box; }
    body {
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Helvetica, Arial, sans-serif;
      max-width: 900px;
      margin: 0 auto;
      padding: 20px;
      background: #0d1117;
      color: #c9d1d9;
    }
    h1 { color: #58a6ff; border-bottom: 1px solid #30363d; padding-bottom: 10px; }
    .summary { color: #8b949e; margin-bottom: 20px; }
    .commit {
      border: 1px solid #30363d;
      border-radius: 6px;
      margin-bottom: 16px;
      background: #161b22;
    }
    .commit-header {
      padding: 12px 16px;
      border-bottom: 1px solid #30363d;
      background: #21262d;
      border-radius: 6px 6px 0 0;
    }
    .commit-body { padding: 16px; }
    .hash {
      font-family: ui-monospace, SFMono-Regular, "SF Mono", Menlo, monospace;
      color: #58a6ff;
      text-decoration: none;
    }
    .hash:hover { text-decoration: underline; }
    .meta { color: #8b949e; font-size: 14px; }
    .author { color: #58a6ff; }
    .subject { font-weight: 600; color: #c9d1d9; margin: 8px 0; }
    .body-text {
      color: #8b949e;
      white-space: pre-wrap;
      font-size: 14px;
      margin: 12px 0;
      padding: 12px;
      background: #0d1117;
      border-radius: 6px;
    }
    .type {
      display: inline-block;
      padding: 2px 8px;
      border-radius: 3px;
      font-size: 12px;
      font-weight: 600;
    }
    .type-Fix { background: #f85149; color: #fff; }
    .type-Add { background: #238636; color: #fff; }
    .type-Update { background: #1f6feb; color: #fff; }
    .type-Remove { background: #da3633; color: #fff; }
    .type-Refactor { background: #8957e5; color: #fff; }
    .type-Docs { background: #388bfd; color: #fff; }
    .type-Test { background: #3fb950; color: #fff; }
    .type-Chore { background: #6e7681; color: #fff; }
    .type-Change { background: #6e7681; color: #fff; }
    .stats {
      font-family: ui-monospace, SFMono-Regular, monospace;
      font-size: 14px;
    }
    .ins { color: #3fb950; }
    .del { color: #f85149; }
    .issue-link { color: #58a6ff; text-decoration: none; }
    .issue-link:hover { text-decoration: underline; }
    .details { margin-top: 8px; }
    .detail-row { margin: 4px 0; font-size: 14px; }
    .comment {
      margin: 12px 0;
      padding: 12px;
      background: #0d1117;
      border-left: 3px solid #388bfd;
      border-radius: 0 6px 6px 0;
    }
    .comment-author { color: #58a6ff; font-weight: 600; }
    .comment-date { color: #6e7681; font-size: 12px; }
    .comment-body { margin-top: 8px; white-space: pre-wrap; }
    .totals {
      margin-top: 20px;
      padding: 16px;
      background: #161b22;
      border: 1px solid #30363d;
      border-radius: 6px;
    }
  </style>
</head>
<body>
`)

	// Header
	fmt.Fprintf(&sb, "  <h1>📜 History: %s</h1>\n", html.EscapeString(targetPath))
	fmt.Fprintf(&sb, "  <p class=\"summary\">%d commits</p>\n\n", len(commits))

	// Count types and totals for summary
	typeCounts := make(map[string]int)
	totalIns, totalDel := 0, 0

	// Commits
	for _, commit := range commits {
		typeCounts[commit.ChangeType]++
		totalIns += commit.Insertions
		totalDel += commit.Deletions

		sb.WriteString("  <div class=\"commit\">\n")
		sb.WriteString("    <div class=\"commit-header\">\n")

		// Hash with link to GitHub
		commitURL := fmt.Sprintf("https://github.com/%s/%s/commit/%s",
			url.PathEscape(repoOwner), url.PathEscape(repoName), url.PathEscape(commit.Hash))
		fmt.Fprintf(&sb, "      <a href=\"%s\" class=\"hash\" target=\"_blank\">%s</a>\n",
			html.EscapeString(commitURL), html.EscapeString(commit.Hash))

		// Meta info
		fmt.Fprintf(&sb, "      <span class=\"meta\"> | %s | <span class=\"author\">%s</span> | %s</span>\n",
			commit.Date.Format("2006-01-02"),
			html.EscapeString(commit.Author),
			relativeTime(commit.Date))

		sb.WriteString("    </div>\n")
		sb.WriteString("    <div class=\"commit-body\">\n")

		// Subject
		fmt.Fprintf(&sb, "      <div class=\"subject\">%s</div>\n", html.EscapeString(commit.Subject))

		// Body
		if commit.Body != "" {
			fmt.Fprintf(&sb, "      <div class=\"body-text\">%s</div>\n", html.EscapeString(commit.Body))
		}

		// Details row
		sb.WriteString("      <div class=\"details\">\n")

		// Type badge
		fmt.Fprintf(&sb, "        <div class=\"detail-row\"><span class=\"type type-%s\">%s</span></div>\n",
			commit.ChangeType, commit.ChangeType)

		// Issue references
		for _, ref := range commit.References {
			fmt.Fprintf(&sb, "        <div class=\"detail-row\">Issue: <a href=\"%s\" class=\"issue-link\" target=\"_blank\">%s</a></div>\n",
				html.EscapeString(ref.URL), html.EscapeString(ref.label()))
		}

		// Stats
		if commit.Insertions > 0 || commit.Deletions > 0 {
			fmt.Fprintf(&sb, "        <div class=\"detail-row stats\"><span class=\"ins\">+%d</span> <span class=\"del\">-%d</span></div>\n",
				commit.Insertions, commit.Deletions)
		}

		sb.WriteString("      </div>\n")

		// Comments
		if len(commit.Comments) > 0 {
			for _, comment := range commit.Comments {
				sb.WriteString("      <div class=\"comment\">\n")
				fmt.Fprintf(&sb, "        <span class=\"comment-author\">@%s</span> <span class=\"comment-date\">%s</span>\n",
					html.EscapeString(comment.Author), relativeTime(comment.Date))
				fmt.Fprintf(&sb, "        <div class=\"comment-body\">%s</div>\n", html.EscapeString(comment.Body))
				sb.WriteString("      </div>\n")
			}
		}

		sb.WriteString("    </div>\n")
		sb.WriteString("  </div>\n\n")
	}

	// Summary totals
	sb.WriteString("  <div class=\"totals\">\n")
	sb.WriteString("    <strong>Summary:</strong> ")
	typeOrder := []string{"Fix", "Add", "Update", "Remove", "Refactor", "Docs", "Test", "Chore", "Change"}
	var parts []string
	for _, t := range typeOrder {
		if count, ok := typeCounts[t]; ok && count > 0 {
			parts = append(parts, fmt.Sprintf("<span class=\"type type-%s\">%s: %d</span>", t, t, count))
		}
	}
	sb.WriteString(strings.Join(parts, " "))
	if totalIns > 0 || totalDel > 0 {
		fmt.Fprintf(&sb, "<br><span class=\"stats\">Total changes: <span class=\"ins\">+%d</span> <span class=\"del\">-%d</span></span>",
			totalIns, totalDel)
	}
	sb.WriteString("\n  </div>\n")

	sb.WriteString("</body>\n</html>")

	return sb.String()
}

package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	ghapi "github.com/cli/go-gh/v2/pkg/api"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// createClient defines the interface for API methods used by create functions.
// This allows for easier testing with mock implementations.
type createClient interface {
	CreateIssueWithOptions(owner, repo, title, body string, labels, assignees []string, milestone string) (*api.Issue, error)
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	AddIssueToProject(projectID, issueID string) (string, error)
	SetProjectItemField(projectID, itemID, fieldName, value string) error
	GetOpenIssuesByLabel(owner, repo, label string) ([]api.Issue, error)
}

type createOptions struct {
	title     string
	body      string
	bodyFile  string
	bodyStdin bool
	template  string
	status    string
	priority  string
	release   string
	labels    []string
	assignees []string
	milestone string
	repo      string
	project   string // --project owner/number (or bare number under the local owner); overrides the configured project (#924)
	fromFile  string
	dryRun    bool

	// parsedFile carries the file parsed during pre-flight validation so the
	// execution path does not re-read it (single parse). Nil when the execution
	// entry point is reached without pre-flight (e.g. tests), which then parses.
	parsedFile *issueFromFile
}

func newCreateCommand() *cobra.Command {
	opts := &createOptions{}

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an issue with project metadata",
		Long: `Create a new issue and add it to the configured project.

The issue is automatically added to the configured project and
any specified field values (status, priority) are set.`,
		Example: `  # Create non-interactively with the body read from a file
  gh pmu create --title "Fix login redirect" --label bug --status backlog --priority p1 -F body.md

  # Create on the active branch (ready/in_progress statuses require --branch)
  gh pmu create --title "Add retry" --status ready --priority p2 --branch current -F body.md

  # Read the body from standard input
  cat body.md | gh pmu create --title "Update docs" --status backlog -F -`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCreate(cmd, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.title, "title", "t", "", "Issue title (required for non-interactive mode)")
	cmd.Flags().StringVarP(&opts.body, "body", "b", "", "Issue body")
	cmd.Flags().StringVarP(&opts.bodyFile, "body-file", "F", "", "Read body text from file (use \"-\" to read from standard input)")
	cmd.Flags().BoolVar(&opts.bodyStdin, "body-stdin", false, "Read body text from standard input")
	cmd.Flags().StringVarP(&opts.template, "template", "T", "", "Template name to use as starting body text")
	cmd.Flags().StringVarP(&opts.status, "status", "s", "", "Set project status field (e.g., backlog, in_progress)")
	cmd.Flags().StringVarP(&opts.priority, "priority", "p", "", "Set project priority field (e.g., p0, p1, p2)")
	cmd.Flags().StringVar(&opts.release, "branch", "", "Set branch field (use 'current' for active branch)")
	cmd.Flags().StringVarP(&opts.release, "release", "r", "", "[DEPRECATED] Use --branch instead")
	cmd.MarkFlagsMutuallyExclusive("branch", "release")
	cmd.Flags().StringArrayVarP(&opts.labels, "label", "l", nil, "Add labels (can be specified multiple times)")
	cmd.Flags().StringArrayVarP(&opts.assignees, "assignee", "a", nil, "Assign users (can be specified multiple times)")
	cmd.Flags().StringVarP(&opts.milestone, "milestone", "m", "", "Set milestone (title or number)")
	cmd.Flags().StringVarP(&opts.repo, "repo", "R", "", "Target repository (owner/repo format)")
	cmd.Flags().StringVar(&opts.project, "project", "", "Project to add the issue to (owner/number), overriding the configured one; required when --repo names a repository not listed in .gh-pmu.json")
	cmd.Flags().StringVarP(&opts.fromFile, "from-file", "f", "", "Create issue from YAML/JSON file")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Resolve the repository, project and fields and print what would be created, without creating anything")

	return cmd
}

// issueFromFile represents an issue definition in a YAML/JSON file
type issueFromFile struct {
	Title     string   `json:"title" yaml:"title"`
	Body      string   `json:"body" yaml:"body"`
	Labels    []string `json:"labels" yaml:"labels"`
	Assignees []string `json:"assignees" yaml:"assignees"`
	Milestone string   `json:"milestone" yaml:"milestone"`
	Status    string   `json:"status" yaml:"status"`
	Priority  string   `json:"priority" yaml:"priority"`
}

// validateCreateFlags checks flag constraints that can be evaluated without
// network access, so errors surface before creating an API client.
func validateCreateFlags(opts *createOptions) error {
	if opts.fromFile != "" {
		return validateCreateFromFileFlags(opts)
	}
	if opts.title == "" {
		return fmt.Errorf("--title is required")
	}
	if opts.body != "" && opts.bodyFile != "" {
		return fmt.Errorf("cannot use --body and --body-file together")
	}
	if opts.body != "" && opts.bodyStdin {
		return fmt.Errorf("cannot use --body and --body-stdin together")
	}
	if opts.bodyFile != "" && opts.bodyStdin {
		return fmt.Errorf("cannot use --body-file and --body-stdin together")
	}
	if opts.template != "" && (opts.body != "" || opts.bodyFile != "" || opts.bodyStdin) {
		return fmt.Errorf("cannot use --template with --body or --body-file")
	}
	return nil
}

// parseIssueFromFile reads and parses a YAML/JSON issue definition file. It is the
// single parse implementation shared by pre-flight validation and execution. A
// key that issueFromFile does not have is an error, so a misspelled one cannot
// drop its metadata unnoticed.
func parseIssueFromFile(path string) (*issueFromFile, error) {
	content, err := readLimitedFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read file %s: %w", path, err)
	}
	data := []byte(content)

	var issueData issueFromFile
	if strings.HasSuffix(path, ".json") {
		if err := decodeIssueJSON(data, &issueData); err != nil {
			return nil, fmt.Errorf("failed to parse JSON file: %w", err)
		}
	} else {
		if err := decodeIssueYAML(data, &issueData); err != nil {
			return nil, fmt.Errorf("failed to parse YAML file: %w", err)
		}
	}
	return &issueData, nil
}

// decodeIssueYAML decodes data into issueData, refusing unknown keys, those of a
// later document included.
func decodeIssueYAML(data []byte, issueData *issueFromFile) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	err := decoder.Decode(issueData)
	// A later document may only be empty, as after a closing ---.
	for err == nil {
		var later any
		if err = decoder.Decode(&later); err == nil && later != nil {
			return errors.New("a second YAML document holds content; an issue file defines one issue in one document")
		}
	}
	// io.EOF ends the documents; a file may hold none.
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// decodeIssueJSON decodes data into issueData, refusing unknown keys.
func decodeIssueJSON(data []byte, issueData *issueFromFile) error {
	// Unmarshal refuses anything after the value, which a Decoder leaves unread.
	if err := json.Unmarshal(data, issueData); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(&issueFromFile{})
}

// validateCreateFromFileFlags validates --from-file inputs before API client creation.
// It rejects flags whose semantics are undefined in from-file mode (rather than
// silently ignoring them) and parses the file once, stashing the result on opts so
// the execution path can reuse it.
func validateCreateFromFileFlags(opts *createOptions) error {
	// Reject body-source flags that would be silently ignored in from-file mode.
	// The body comes from the file's `body:` field or --body. --title and --branch
	// ARE honored (merged in runCreateFromFileWithDeps).
	var rejected []string
	if opts.bodyFile != "" {
		rejected = append(rejected, "--body-file")
	}
	if opts.bodyStdin {
		rejected = append(rejected, "--body-stdin")
	}
	if opts.template != "" {
		rejected = append(rejected, "--template")
	}
	if len(rejected) > 0 {
		return fmt.Errorf("%s cannot be used with --from-file; set the body in the file or use --body",
			strings.Join(rejected, ", "))
	}

	issueData, err := parseIssueFromFile(opts.fromFile)
	if err != nil {
		return err
	}

	// Title may come from the file or be supplied/overridden by --title.
	if issueData.Title == "" && opts.title == "" {
		return fmt.Errorf("title is required in file")
	}

	opts.parsedFile = issueData
	return nil
}

func runCreate(cmd *cobra.Command, opts *createOptions) error {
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

	// Determine repository (--repo flag takes precedence over config)
	owner, repo, err := resolveRepoDefaults(cfg, opts.repo)
	if err != nil {
		return err
	}

	// Validate flags before creating API client (fail fast without network)
	if err := validateCreateFlags(opts); err != nil {
		return err
	}

	// Create API client
	client, err := api.NewClient()
	if err != nil {
		return err
	}

	return runCreateWithDeps(cmd, opts, cfg, client, owner, repo)
}

// runCreateWithDeps is the testable implementation of runCreate
func runCreateWithDeps(cmd *cobra.Command, opts *createOptions, cfg *config.Config, client createClient, owner, repo string) error {
	// Decide which board the issue lands on before anything else, so a refusal
	// creates nothing (#924).
	if err := checkCreateProjectTarget(cfg, opts.project, opts.repo, owner, repo); err != nil {
		return err
	}

	// Handle --from-file
	if opts.fromFile != "" {
		return runCreateFromFileWithDeps(cmd, opts, cfg, client, owner, repo)
	}

	// Handle non-interactive mode
	title := opts.title
	body := opts.body

	// Process --body-stdin: read body from stdin
	if opts.bodyStdin {
		if body != "" {
			return fmt.Errorf("cannot use --body and --body-stdin together")
		}
		if opts.bodyFile != "" {
			return fmt.Errorf("cannot use --body-file and --body-stdin together")
		}
		content, err := io.ReadAll(io.LimitReader(os.Stdin, maxBodyFileSize+1))
		if err != nil {
			return fmt.Errorf("failed to read body from stdin: %w", err)
		}
		if int64(len(content)) > maxBodyFileSize {
			return fmt.Errorf("stdin input exceeds maximum size of 1MB")
		}
		body = string(content)
	}

	// Process --body-file: read body from file
	if opts.bodyFile != "" {
		if body != "" {
			return fmt.Errorf("cannot use --body and --body-file together")
		}
		content, err := readBodyFile(opts.bodyFile)
		if err != nil {
			return fmt.Errorf("failed to read body file: %w", err)
		}
		body = content
	}

	// Process --template: load issue template
	if opts.template != "" {
		if body != "" {
			return fmt.Errorf("cannot use --template with --body or --body-file")
		}
		content, err := loadIssueTemplate(owner, repo, opts.template, isPrimaryRepo(cfg, owner, repo))
		if err != nil {
			return fmt.Errorf("failed to load template: %w", err)
		}
		body = content
	}

	if title == "" {
		return fmt.Errorf("--title is required")
	}

	// IDPF validation for create
	gateWaivers, err := checkIDPFCreate(cfg, opts.status, body, opts.release)
	if err != nil {
		return err
	}

	// Merge labels: config defaults + command line
	labels := append([]string{}, cfg.Defaults.Labels...)
	labels = append(labels, opts.labels...)

	// Resolve everything create reads from the API before writing anything, so
	// a failed lookup leaves no issue behind (#929).
	targets, err := resolveCreateTargets(client, cfg, opts.project, owner, repo, opts.release)
	if err != nil {
		return err
	}

	if opts.dryRun {
		printCreateDryRun(cmd, cfg, targets, createPreview{
			repo: owner + "/" + repo, title: title, bodySource: createBodySource(opts),
			labels: labels, assignees: opts.assignees, milestone: opts.milestone,
			status: opts.status, priority: opts.priority, gateWaivers: gateWaivers,
		})
		return nil
	}
	printGateWaivers(cmd.OutOrStdout(), gateWaivers)

	// Create the issue with extended options
	issue, err := client.CreateIssueWithOptions(owner, repo, title, body, labels, opts.assignees, opts.milestone)
	if err != nil {
		return fmt.Errorf("failed to create issue: %w", err)
	}

	return finishCreate(client, cfg, targets, issue, opts.status, opts.priority)
}

// finishCreate adds the new issue to the project, writes its fields and reports
// it. The issue already exists here, so any failure is a partial success that
// names the issue and the failed steps, never a plain error a caller would
// retry into a duplicate (#929).
func finishCreate(client createClient, cfg *config.Config, targets *createTargets, issue *api.Issue, status, priority string) error {
	itemID, err := client.AddIssueToProject(targets.project.ID, issue.ID)
	if err != nil {
		printCreatedIssue(issue)
		return createPartialSuccess(issue, []string{"add to project"}, fmt.Errorf("failed to add issue to project: %w", err))
	}

	failedSteps, unset, firstErr := setCreateFields(client, cfg, targets, itemID, status, priority)
	printCreatedIssue(issue)
	for _, u := range unset {
		_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: %s\n", u)
	}
	if len(failedSteps) > 0 {
		return createPartialSuccess(issue, failedSteps, firstErr)
	}
	return nil
}

// createPreview is what create would write, for --dry-run.
type createPreview struct {
	repo, title, bodySource, milestone, status, priority string
	labels, assignees, gateWaivers                       []string
}

// printCreateDryRun reports the resolved repository, project, fields and body
// source without creating anything (#929). Status and priority fall back to
// the config defaults exactly as a real create would apply them.
func printCreateDryRun(cmd *cobra.Command, cfg *config.Config, targets *createTargets, p createPreview) {
	// Every value below may come from GitHub or .gh-pmu.json, and the preview
	// adds no control sequences of its own (#1117).
	w := controlStripper{cmd.OutOrStdout()}
	orNone := func(values []string) string {
		if len(values) == 0 {
			return "(none)"
		}
		return strings.Join(values, ", ")
	}
	// On a --project override, a value the selected board cannot take is
	// reported as left unset, exactly as setCreateFields would skip it (#950).
	fieldValue := func(field, fallbackName, value, defaultValue string) string {
		suffix := ""
		switch {
		case value != "":
		case defaultValue != "":
			value, suffix = defaultValue, " (config default)"
		default:
			return "(none)"
		}
		resolved := cfg.ResolveFieldValue(field, value)
		if targets.overridden {
			if reason := unresolvableOnProject(targets.fields, cfg.GetFieldNameOr(field, fallbackName), resolved); reason != "" {
				return "(will be left unset: " + reason + ")"
			}
		}
		return resolved + suffix
	}
	branch := "(none)"
	if targets.branchValue != "" {
		branch = fmt.Sprintf("%s (%s field)", targets.branchValue, targets.branchFieldName)
	}
	milestone := p.milestone
	if milestone == "" {
		milestone = "(none)"
	}

	_, _ = fmt.Fprintln(w, "Dry run: no issue will be created.")
	printGateWaivers(w, p.gateWaivers) // after the banner, as for move (#951)
	_, _ = fmt.Fprintf(w, "  Repository: %s\n", p.repo)
	_, _ = fmt.Fprintf(w, "  Project:    %s (%s #%d)\n", targets.project.Title, targets.projectOwner, targets.projectNumber)
	_, _ = fmt.Fprintf(w, "  Title:      %s\n", p.title)
	_, _ = fmt.Fprintf(w, "  Body:       %s\n", p.bodySource)
	_, _ = fmt.Fprintf(w, "  Labels:     %s\n", orNone(p.labels))
	_, _ = fmt.Fprintf(w, "  Assignees:  %s\n", orNone(p.assignees))
	_, _ = fmt.Fprintf(w, "  Milestone:  %s\n", milestone)
	_, _ = fmt.Fprintf(w, "  Status:     %s\n", fieldValue("status", "Status", p.status, cfg.Defaults.Status))
	_, _ = fmt.Fprintf(w, "  Priority:   %s\n", fieldValue("priority", "Priority", p.priority, cfg.Defaults.Priority))
	_, _ = fmt.Fprintf(w, "  Branch:     %s\n", branch)
}

// createBodySource names where create takes the issue body from.
func createBodySource(opts *createOptions) string {
	switch {
	case opts.fromFile != "" && opts.body == "":
		return "--from-file " + opts.fromFile
	case opts.bodyStdin, opts.bodyFile == "-":
		return "standard input"
	case opts.bodyFile != "":
		return "--body-file " + opts.bodyFile
	case opts.template != "":
		return "--template " + opts.template
	case opts.body != "":
		return "--body"
	default:
		return "(empty)"
	}
}

func printCreatedIssue(issue *api.Issue) {
	fmt.Printf("Created issue #%d: %s\n", issue.Number, stripControlChars(issue.Title))
	fmt.Printf("%s\n", stripControlChars(issue.URL))
}

func createPartialSuccess(issue *api.Issue, steps []string, err error) error {
	return &api.PartialSuccessError{
		Resource: fmt.Sprintf("issue #%d", issue.Number),
		URL:      issue.URL,
		Steps:    steps,
		Err:      err,
	}
}

// runCreateFromFileWithDeps is the testable implementation of runCreateFromFile
func runCreateFromFileWithDeps(cmd *cobra.Command, opts *createOptions, cfg *config.Config, client createClient, owner, repo string) error {
	// Single parse: reuse the file parsed during pre-flight validation when
	// available, otherwise parse now (direct-call entry points, e.g. tests).
	issueData := opts.parsedFile
	if issueData == nil {
		parsed, err := parseIssueFromFile(opts.fromFile)
		if err != nil {
			return err
		}
		issueData = parsed
	}

	// Merge with command line options (command line takes precedence)
	title := issueData.Title
	if opts.title != "" {
		title = opts.title
	}
	if title == "" {
		return fmt.Errorf("title is required in file")
	}

	body := issueData.Body
	if opts.body != "" {
		body = opts.body
	}

	labels := append([]string{}, cfg.Defaults.Labels...)
	labels = append(labels, issueData.Labels...)
	labels = append(labels, opts.labels...)

	assignees := append([]string{}, issueData.Assignees...)
	assignees = append(assignees, opts.assignees...)

	milestone := issueData.Milestone
	if opts.milestone != "" {
		milestone = opts.milestone
	}

	status := issueData.Status
	if opts.status != "" {
		status = opts.status
	}

	priority := issueData.Priority
	if opts.priority != "" {
		priority = opts.priority
	}

	// IDPF validation on the merged values — same gate as the normal create path,
	// so from-file cannot bypass the IDPF rules (in_review/done need body +
	// checked boxes, ready/in_progress/... need a branch).
	gateWaivers, err := checkIDPFCreate(cfg, status, body, opts.release)
	if err != nil {
		return err
	}

	// Resolve everything create reads from the API before writing anything, so
	// a failed lookup leaves no issue behind (#929). --branch/--release is
	// honored in from-file mode too.
	targets, err := resolveCreateTargets(client, cfg, opts.project, owner, repo, opts.release)
	if err != nil {
		return err
	}

	if opts.dryRun {
		printCreateDryRun(cmd, cfg, targets, createPreview{
			repo: owner + "/" + repo, title: title, bodySource: createBodySource(opts),
			labels: labels, assignees: assignees, milestone: milestone,
			status: status, priority: priority, gateWaivers: gateWaivers,
		})
		return nil
	}
	printGateWaivers(cmd.OutOrStdout(), gateWaivers)

	// Create the issue
	issue, err := client.CreateIssueWithOptions(owner, repo, title, body, labels, assignees, milestone)
	if err != nil {
		return fmt.Errorf("failed to create issue: %w", err)
	}

	return finishCreate(client, cfg, targets, issue, status, priority)
}

// checkIDPFCreate applies the IDPF rules to the status the new item will get:
// the flag or file value, else defaults.status, as setCreateFields writes it
// (#1095). It is a no-op without IDPF or when there is no status at all. It
// returns the report of the gate marker lines it accepted, for the caller to
// print as move and close do.
func checkIDPFCreate(cfg *config.Config, status, body, release string) (gateWaivers []string, err error) {
	if status == "" {
		status = cfg.Defaults.Status
	}
	if !cfg.IsIDPF() || status == "" {
		return nil, nil
	}
	resolved := cfg.ResolveFieldValue("status", status)
	if err := validateCreateOptions(cfg, resolved, body, release); err != nil {
		return nil, err
	}
	if _, waived := partitionUncheckedItems(body, cfg.CheckboxGateMarkers); checksCheckboxes(workflowStatus(cfg, resolved)) && len(waived) > 0 {
		gateWaivers = []string{fmt.Sprintf("%d unchecked AC line(s) accepted as gates:\n    %s",
			len(waived), strings.Join(trimItemPrefixes(waived), "\n    "))}
	}
	return gateWaivers, nil
}

// validateCreateOptions validates IDPF rules for issue creation. status is the
// board option name, which the messages show; the rules apply to the workflow
// status it stands for, as for move (#1107).
func validateCreateOptions(cfg *config.Config, status, body, release string) error {
	statusLower := strings.ToLower(workflowStatus(cfg, status))

	// Rule 1: Body required for in_review/done
	if statusLower == "in_review" || statusLower == "in review" || statusLower == "done" {
		if isBodyEmpty(body) {
			return fmt.Errorf("cannot create issue with status '%s' without body content", status)
		}
	}

	// Rule 2: All checkboxes must be checked for in_review/done. A line ending
	// in a configured gate marker is unchecked by design, as for move.
	if checksCheckboxes(statusLower) {
		blocking, _ := partitionUncheckedItems(body, cfg.CheckboxGateMarkers)
		if len(blocking) > 0 {
			return fmt.Errorf("cannot create issue as '%s' with %d unchecked checkbox(es)", status, len(blocking))
		}
	}

	// Rule 3: Release required for ready/in_progress/in_review/done. A new
	// issue starts from backlog, so ready and in_progress are read as move
	// reads them, through the config mapping (#1109).
	requiresRelease := startsWorkFromBacklog(cfg, "backlog", status) ||
		statusLower == "in_review" || statusLower == "in review" ||
		statusLower == "done"
	if requiresRelease && release == "" {
		return fmt.Errorf("cannot create issue with status '%s' without --branch flag\nUse: gh pmu create --status %s --branch \"release/vX.Y.Z\"", status, suggestedStatusArg(cfg, status))
	}

	return nil
}

// suggestedStatusArg returns the --status value a refusal suggests for a board
// option name: the workflow status the config maps to it, which resolves back to
// an option. done and in_review come first, as their rules apply to an option
// they share. A name that no mapping covers is returned as given, because the
// board write matches case, and quoted if it holds a space.
func suggestedStatusArg(cfg *config.Config, status string) string {
	for _, key := range []string{"done", "in_review", "ready", "in_progress"} {
		if mapped := cfg.ResolveFieldValue("status", key); mapped != key && strings.EqualFold(mapped, status) {
			return key
		}
	}
	if strings.Contains(status, " ") {
		return `"` + status + `"`
	}
	return status
}

// stripBranchPrefix removes a single branch tracker prefix ("Branch: " or "Release: ") from a title.
func stripBranchPrefix(title string) string {
	if strings.HasPrefix(title, "Branch: ") {
		return strings.TrimPrefix(title, "Branch: ")
	}
	return strings.TrimPrefix(title, "Release: ")
}

// trackerBranchValue is the Branch field value for a branch tracker title: one
// prefix stripped (#756), then any " (Codename)" suffix and surrounding space.
// create and list both use it, so list matches what create wrote.
func trackerBranchValue(title string) string {
	value := stripBranchPrefix(title)
	if idx := strings.Index(value, " ("); idx > 0 {
		value = value[:idx]
	}
	return strings.TrimSpace(value)
}

// resolveCreateBranchValue resolves the --branch/--release value: "current"
// becomes the active branch name, anything else passes through, and "" means
// no branch. An unresolved "current" is a hard error.
func resolveCreateBranchValue(client createClient, owner, repo, branchFlag string) (string, error) {
	if branchFlag != "current" {
		return branchFlag, nil
	}
	releaseIssues, err := client.GetOpenIssuesByLabel(owner, repo, "branch")
	if err != nil {
		return "", fmt.Errorf("failed to get branch issues: %w", err)
	}
	if len(findAllActiveBranches(releaseIssues)) == 0 {
		return "", fmt.Errorf("no active branch found. Run 'gh pmu branch start' to create one")
	}
	tracker, err := resolveSingleActiveBranchTracker(releaseIssues)
	if err != nil {
		return "", err
	}
	return trackerBranchValue(tracker.Title), nil
}

// createTargets is everything create reads from the API before it writes.
type createTargets struct {
	project         *api.Project
	projectOwner    string // owner of the selected project (configured, or --project)
	projectNumber   int
	overridden      bool // true when --project selected the project (#924)
	fields          []api.ProjectField
	branchFieldName string
	branchValue     string // resolved --branch value; "" when not set
}

// parseProjectRef parses a --project value: "owner/number", or a bare number
// meaning a project of defaultOwner (#924).
func parseProjectRef(ref, defaultOwner string) (string, int, error) {
	ref = strings.TrimSpace(ref)
	owner, numStr := defaultOwner, ref
	if o, n, ok := strings.Cut(ref, "/"); ok {
		owner, numStr = o, n
	}
	number, err := strconv.Atoi(numStr)
	if owner == "" || err != nil || number <= 0 || strings.Contains(numStr, "/") {
		return "", 0, fmt.Errorf("invalid --project %q: expected owner/number (e.g. my-org/7)", ref)
	}
	return owner, number, nil
}

// isConfiguredRepo reports whether owner/repo is listed in the config's
// repositories (case-insensitive, as GitHub treats names).
func isConfiguredRepo(cfg *config.Config, owner, repo string) bool {
	for _, r := range cfg.Repositories {
		if strings.EqualFold(r, owner+"/"+repo) {
			return true
		}
	}
	return false
}

// isPrimaryRepo reports whether owner/repo is the first configured repository,
// the one whose local files describe it.
func isPrimaryRepo(cfg *config.Config, owner, repo string) bool {
	return len(cfg.Repositories) > 0 && strings.EqualFold(cfg.Repositories[0], owner+"/"+repo)
}

// checkCreateProjectTarget refuses a --repo naming a repository the config does
// not list unless --project names the board. Without it, the issue would be
// added to the local project — the wrong board, silently (#924). It also
// validates a supplied --project before anything is created. repoFlag is the
// raw --repo value; without it the repository came from the config itself.
func checkCreateProjectTarget(cfg *config.Config, projectRef, repoFlag, owner, repo string) error {
	if projectRef != "" {
		_, _, err := parseProjectRef(projectRef, cfg.Project.Owner)
		return err
	}
	if repoFlag != "" && !isConfiguredRepo(cfg, owner, repo) {
		return fmt.Errorf("%s/%s is not listed in .gh-pmu.json repositories; pass --project <owner/number> to choose the project it is added to (refusing to add it to the local project %s #%d)",
			owner, repo, cfg.Project.Owner, cfg.Project.Number)
	}
	return nil
}

// resolveCreateTargets performs every lookup create depends on — the project,
// its fields and the --branch current tracker — none of which depend on the new
// issue. Running them before CreateIssueWithOptions leaves add-to-project and
// the field writes as the only post-create failure points (#929). projectRef
// is the --project value; "" selects the configured project.
func resolveCreateTargets(client createClient, cfg *config.Config, projectRef, owner, repo, branchFlag string) (*createTargets, error) {
	projectOwner, projectNumber := cfg.Project.Owner, cfg.Project.Number
	if projectRef != "" {
		var err error
		if projectOwner, projectNumber, err = parseProjectRef(projectRef, cfg.Project.Owner); err != nil {
			return nil, err
		}
	}
	project, err := client.GetProject(projectOwner, projectNumber)
	if err != nil {
		return nil, fmt.Errorf("failed to get project %s #%d: %w", projectOwner, projectNumber, err)
	}
	projectFields, err := client.GetProjectFields(project.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get project fields: %w", err)
	}
	// A mapped branch field the board lacks is refused here, as move
	// refuses it: failing after the issue exists, a re-run would create a second
	// one (#1162).
	branchFieldName := resolveConfiguredBranchFieldName(cfg, projectFields)
	if branchFlag != "" && cfg.GetFieldNameOr("branch", "") != "" && findProjectField(projectFields, branchFieldName) == nil {
		return nil, fmt.Errorf("--branch: no field named %q in the project; nothing was created", branchFieldName)
	}
	branchValue, err := resolveCreateBranchValue(client, owner, repo, branchFlag)
	if err != nil {
		return nil, err
	}
	return &createTargets{
		project:         project,
		projectOwner:    projectOwner,
		projectNumber:   projectNumber,
		overridden:      projectRef != "",
		fields:          projectFields,
		branchFieldName: branchFieldName,
		branchValue:     branchValue,
	}, nil
}

// setCreateFields writes status, priority (or their config defaults) and branch
// onto the new project item. Field names come from cfg.Fields, falling back to
// the capitalized defaults. Every write is attempted even after one fails, so a
// single bad field does not leave the others unset; the failed steps and the
// first error are returned for the partial-success report.
//
// On a --project override, status and priority are checked against the
// selected project's own fields first: a field or option that project lacks is
// returned in unset, named, and not written — never guessed, and never a
// failure of the creation (#924).
func setCreateFields(client createClient, cfg *config.Config, targets *createTargets, itemID, status, priority string) (failedSteps, unset []string, firstErr error) {
	projectID := targets.project.ID
	set := func(step, fieldName, value string) {
		if targets.overridden && fieldName != targets.branchFieldName {
			if reason := unresolvableOnProject(targets.fields, fieldName, value); reason != "" {
				unset = append(unset, fmt.Sprintf("%s left unset: %s on %s #%d", fieldName, reason, targets.projectOwner, targets.projectNumber))
				return
			}
		}
		if err := client.SetProjectItemField(projectID, itemID, fieldName, value); err != nil {
			_, _ = fmt.Fprintf(controlStripper{os.Stderr}, "Warning: failed to %s: %v\n", step, err)
			failedSteps = append(failedSteps, step)
			if firstErr == nil {
				firstErr = fmt.Errorf("failed to %s: %w", step, err)
			}
		}
	}

	statusFieldName := cfg.GetFieldNameOr("status", "Status")
	priorityFieldName := cfg.GetFieldNameOr("priority", "Priority")

	if status != "" {
		set("set status", statusFieldName, cfg.ResolveFieldValue("status", status))
	} else if cfg.Defaults.Status != "" {
		set("set status (config default)", statusFieldName, cfg.ResolveFieldValue("status", cfg.Defaults.Status))
	}

	if priority != "" {
		set("set priority", priorityFieldName, cfg.ResolveFieldValue("priority", priority))
	} else if cfg.Defaults.Priority != "" {
		set("set priority (config default)", priorityFieldName, cfg.ResolveFieldValue("priority", cfg.Defaults.Priority))
	}

	if targets.branchValue != "" {
		set("set branch", targets.branchFieldName, targets.branchValue)
	}
	return failedSteps, unset, firstErr
}

// unresolvableOnProject says why value cannot be written to fieldName on a
// project with these fields, or "" when it can — or cannot be checked, as for
// a text field, where the write itself decides.
func unresolvableOnProject(fields []api.ProjectField, fieldName, value string) string {
	for _, f := range fields {
		if f.Name != fieldName {
			continue
		}
		if len(f.Options) == 0 {
			return ""
		}
		for _, o := range f.Options {
			if o.Name == value {
				return ""
			}
		}
		return fmt.Sprintf("%q is not an option of %s", value, fieldName)
	}
	return fmt.Sprintf("the project has no %s field", fieldName)
}

// maxBodyFileSize is the maximum size for body/template file reads (1MB).
const maxBodyFileSize = 1 * 1024 * 1024

// readBodyFile reads the body content from a file or stdin with a 1MB size limit.
func readBodyFile(path string) (string, error) {
	if path != "-" {
		return readLimitedFile(path)
	}
	return readBounded(os.Stdin)
}

// readBounded reads r to its end, refusing more than maxBodyFileSize without
// reading the rest.
func readBounded(r io.Reader) (string, error) {
	content, err := io.ReadAll(io.LimitReader(r, maxBodyFileSize+1))
	if err != nil {
		return "", err
	}
	if int64(len(content)) > maxBodyFileSize {
		return "", fmt.Errorf("input exceeds maximum size of 1MB")
	}
	return string(content), nil
}

// readLimitedFile reads a file, refusing one over maxBodyFileSize.
func readLimitedFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Size() > maxBodyFileSize {
		return "", fmt.Errorf("file %s exceeds maximum size of 1MB", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	// The stat size of a pipe or device is 0, so the read is bounded as well.
	return readBounded(f)
}

// templateFetcher is the REST call loadIssueTemplate makes.
type templateFetcher interface {
	Get(path string, response interface{}) error
}

var newTemplateClient = func() (templateFetcher, error) {
	return api.NewRESTClient()
}

// validateTemplateName rejects a --template value that could leave the template
// directory or alter the REST request built from it.
func validateTemplateName(name string) error {
	if strings.ContainsAny(name, `/\?#%`) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid --template %q: a template name cannot contain /, \\, .., ?, # or %%", name)
	}
	return nil
}

// errWindowsInvalidName is ERROR_INVALID_NAME, which syscall names on no
// platform and does not count as fs.ErrNotExist.
const errWindowsInvalidName = syscall.Errno(123)

// noSuchFile reports whether a stat error on goos means that no file has the
// name: none exists, or none can, a parent being a file, the name too long or,
// on Windows, holding a character it forbids. Any other error leaves that
// unknown.
func noSuchFile(goos string, err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG) {
		return true
	}
	// 123 is a different error elsewhere.
	return goos == "windows" && errors.Is(err, errWindowsInvalidName)
}

// These are how local template links are seen. Tests replace them to stand in
// for a Windows junction, share or mapped drive.
var (
	templateLstat      = os.Lstat
	templateReadlink   = os.Readlink
	templateVolumeName = filepath.VolumeName
	templateGetwd      = os.Getwd
	templateDriveShare = driveShare
)

// maxTemplateLinks bounds the links followed for one template, so that a cycle
// ends in an error.
const maxTemplateLinks = 40

// errOutsideTemplateDir refuses a local template that leads out of
// .github/ISSUE_TEMPLATE.
var errOutsideTemplateDir = errors.New("it resolves outside .github/ISSUE_TEMPLATE")

// readLink returns where path, whose Lstat gave info, leads, and whether it is a
// link. To Go a Windows junction is not a symlink but an irregular file that is
// not a directory. Readlink answers ENOENT for any other kind of reparse point,
// such as a cloud placeholder, which is no link.
func readLink(path string, info fs.FileInfo) (string, bool, error) {
	symlink := info.Mode()&fs.ModeSymlink != 0
	if !symlink && (info.Mode()&fs.ModeIrregular == 0 || info.IsDir()) {
		return "", false, nil
	}
	target, err := templateReadlink(path)
	if !symlink && errors.Is(err, syscall.ENOENT) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return target, true, nil
}

// plainShare rewrites the long and device forms of a share path to
// \\host\share. Go 1.23 gives \\?\UNC\host\share the volume \\?\UNC, which is the
// same for every host and lets ".." climb from one share to another.
func plainShare(path string) string {
	slashed := filepath.ToSlash(path)
	for _, prefix := range []string{"//?/UNC/", "//./UNC/", "/??/UNC/"} {
		if len(slashed) >= len(prefix) && strings.EqualFold(slashed[:len(prefix)], prefix) {
			return strings.Repeat(string(filepath.Separator), 2) + path[len(prefix):]
		}
	}
	return path
}

// splitRoot separates path into its root, empty for a relative path, and the
// rest. A share is named in its plain form.
func splitRoot(path string) (root, rest string) {
	path = plainShare(filepath.FromSlash(path))
	root = templateVolumeName(path)
	rest = path[len(root):]
	if strings.HasPrefix(rest, string(filepath.Separator)) {
		root, rest = root+string(filepath.Separator), rest[1:]
	}
	return root, rest
}

// isDriveVolume reports whether volume is a drive letter, such as Z:.
func isDriveVolume(volume string) bool {
	return len(volume) == 2 && volume[1] == ':'
}

// mappedShare returns the volume of the share that drive is mapped to, and "" for
// a drive that is not mapped to one.
func mappedShare(drive string) (string, error) {
	share, err := templateDriveShare(drive)
	if err != nil {
		return "", fmt.Errorf("cannot tell whether it resolves outside .github/ISSUE_TEMPLATE: the share of drive %s is unknown: %w", drive, err)
	}
	return templateVolumeName(plainShare(share)), nil
}

// checkLinkRoot refuses the root of a link target on a share or device other
// than the working directory's, or one it cannot show to be that. A drive mapped
// to a share counts as that share, and a local drive is let through. It is called
// before anything is looked up there, since a lookup on a share sends a request
// to its host, and the repository chose the link (#1142). A volume GUID path is
// let through: it names a local volume, and is what Readlink returns for a
// mounted folder, while a link to a share it returns as \\host\share
// (normaliseLinkPath in Go's os/file_windows.go).
func checkLinkRoot(root string) error {
	volume := templateVolumeName(root)
	slashed := strings.ReplaceAll(volume, `\`, "/")
	// \??\ is the object manager's own name for the device prefix.
	shareOrDevice := (strings.HasPrefix(slashed, "//") || strings.HasPrefix(slashed, "/??")) && !strings.HasPrefix(slashed, "//?/Volume{")
	if !shareOrDevice && !isDriveVolume(volume) {
		return nil
	}
	wd, err := templateGetwd()
	if err != nil {
		return err
	}
	own := templateVolumeName(plainShare(wd))
	if strings.EqualFold(volume, own) {
		return nil
	}
	if isDriveVolume(volume) {
		if volume, err = mappedShare(volume); err != nil || volume == "" {
			return err
		}
	}
	if isDriveVolume(own) {
		if own, err = mappedShare(own); err != nil {
			return err
		}
	}
	if !strings.EqualFold(volume, own) {
		return errOutsideTemplateDir
	}
	return nil
}

// followLinks returns path with every link on it followed. It stands in for
// filepath.EvalSymlinks, which fails on a junction inside a path and returns one
// at its end unchanged.
func followLinks(path string) (string, error) {
	resolved, rest := splitRoot(path)
	for links := 0; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, string(filepath.Separator))
		// resolved holds no links, so joining "." or ".." to it is exact.
		next := filepath.Join(resolved, name)
		info, err := templateLstat(next)
		if err != nil {
			return "", err
		}
		target, isLink, err := readLink(next, info)
		if err != nil {
			return "", err
		}
		if !isLink {
			if rest != "" && !info.IsDir() {
				// Not syscall.ENOTDIR, which Windows words as a missing path.
				return "", errors.New("it leads through a file, which is not a directory")
			}
			resolved = next
			continue
		}
		if links++; links > maxTemplateLinks {
			return "", errors.New("too many levels of links")
		}
		if rest != "" {
			target += string(filepath.Separator) + rest
		}
		var root string
		if root, rest = splitRoot(target); root != "" {
			if err := checkLinkRoot(root); err != nil {
				return "", err
			}
			resolved = root
		}
	}
	return filepath.Clean(resolved), nil
}

// hasTemplateDir reports whether the working directory holds
// .github/ISSUE_TEMPLATE. A cloned repository can ship links, and one at either
// level could move the directory anywhere (.git included), so a link there is an
// error, whatever it leads to.
func hasTemplateDir() (bool, error) {
	for _, dir := range []string{".github", filepath.Join(".github", "ISSUE_TEMPLATE")} {
		info, err := templateLstat(dir)
		if noSuchFile(runtime.GOOS, err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.IsDir() {
			continue
		}
		// A link, or a file in the directory's place: no templates are there.
		_, isLink, err := readLink(dir, info)
		if isLink {
			err = errors.New(".github/ISSUE_TEMPLATE is reached through a link")
		}
		return false, err
	}
	return true, nil
}

// liesIn reports whether path, which holds no links, is dir or lies under it.
// Directories are compared by identity, so a path may be relative or absolute.
func liesIn(dir os.FileInfo, path string) bool {
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(dir, info) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// resolveLocalTemplate returns the file that path, a candidate in
// .github/ISSUE_TEMPLATE, leads to, and refuses one outside that directory. path
// stays relative, so the path above the working directory is walked only for an
// absolute link.
func resolveLocalTemplate(path string) (string, error) {
	target, err := followLinks(path)
	if err != nil {
		return "", err
	}
	dir, err := os.Stat(filepath.Join(".github", "ISSUE_TEMPLATE"))
	if err != nil {
		return "", err
	}
	if !liesIn(dir, target) {
		return "", errOutsideTemplateDir
	}
	return target, nil
}

// errIssueForm refuses a YAML issue form, whose source describes the fields of a
// web form and is not an issue body.
var errIssueForm = errors.New("it is a YAML issue form, which create cannot render; use a .md template or pass the body with --body-file")

// isIssueForm reports whether path names a YAML issue form.
func isIssueForm(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".yml") || strings.EqualFold(ext, ".yaml")
}

// loadIssueTemplate loads an issue template from owner/repo. useLocal reads the
// working directory's .github/ISSUE_TEMPLATE first, so it is only for the
// repository that directory belongs to.
func loadIssueTemplate(owner, repo, templateName string, useLocal bool) (string, error) {
	if err := validateTemplateName(templateName); err != nil {
		return "", err
	}

	// A name ending in .md is already the file's name, here and in the
	// repository.
	isFileName := strings.EqualFold(filepath.Ext(templateName), ".md")

	if useLocal {
		// First, try to find it locally in .github/ISSUE_TEMPLATE/
		bare := filepath.Join(".github", "ISSUE_TEMPLATE", templateName)
		found, err := hasTemplateDir()
		if err != nil {
			return "", fmt.Errorf("cannot use local template %s: %w", bare, err)
		}
		var localPaths []string
		switch {
		case found && isFileName:
			localPaths = []string{bare}
		case found:
			localPaths = []string{
				filepath.Join(".github", "ISSUE_TEMPLATE", templateName+".md"),
				filepath.Join(".github", "ISSUE_TEMPLATE", templateName+".yml"),
				filepath.Join(".github", "ISSUE_TEMPLATE", templateName+".yaml"),
				bare,
			}
		}

		// A candidate that exists is the template: one that cannot be used is
		// an error, not a reason to take the remote template instead. Lstat, so
		// a dangling link counts as existing.
		for _, path := range localPaths {
			if _, err := os.Lstat(path); noSuchFile(runtime.GOOS, err) {
				continue
			}
			target, err := resolveLocalTemplate(path)
			if err != nil {
				return "", fmt.Errorf("cannot use local template %s: %w", path, err)
			}
			// A folder with the bare name is not a template.
			if info, err := os.Stat(target); path == bare && err == nil && info.IsDir() {
				continue
			}
			content, err := readLimitedFile(target)
			if err != nil {
				return "", fmt.Errorf("cannot use local template %s: %w", path, err)
			}
			// A link can lead from a .md name to a form.
			if isIssueForm(path) || isIssueForm(target) {
				return "", fmt.Errorf("cannot use local template %s: %w", path, errIssueForm)
			}
			return extractTemplateBody(content), nil
		}
	}

	// Only a .md template is fetched, so a form named by its file would be
	// asked for as name.yml.md and reported as not found.
	if isIssueForm(templateName) {
		return "", fmt.Errorf("cannot use template %s: %w", templateName, errIssueForm)
	}

	// Fall back to fetching from GitHub via go-gh REST client
	restClient, err := newTemplateClient()
	if err != nil {
		return "", fmt.Errorf("failed to fetch template '%s': failed to create REST client: %w", templateName, err)
	}

	var fileContent struct {
		Content string `json:"content"`
	}
	fileName := templateName
	if !isFileName {
		fileName += ".md"
	}
	endpoint := fmt.Sprintf("repos/%s/%s/contents/.github/ISSUE_TEMPLATE/%s", owner, repo, url.PathEscape(fileName))
	err = restClient.Get(endpoint, &fileContent)
	if err != nil {
		var httpErr *ghapi.HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			return "", fmt.Errorf("template '%s' not found: %w", templateName, err)
		}
		return "", fmt.Errorf("failed to fetch template '%s' from %s/%s: %w", templateName, owner, repo, err)
	}

	// Decode base64 content
	decoded, err := decodeBase64Content(strings.TrimSpace(fileContent.Content))
	if err != nil {
		return "", fmt.Errorf("failed to decode template: %w", err)
	}

	return extractTemplateBody(decoded), nil
}

// extractTemplateBody extracts the body from a template file, handling YAML frontmatter
func extractTemplateBody(content string) string {
	lines := strings.Split(content, "\n")

	// Check for YAML frontmatter
	if strings.TrimSpace(strings.TrimPrefix(lines[0], "\ufeff")) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				return strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
			}
		}
	}

	// No frontmatter, or none that ends: the whole content is the body.
	return content
}

// decodeBase64Content decodes base64 encoded content from GitHub API
func decodeBase64Content(encoded string) (string, error) {
	// Remove newlines that GitHub API includes
	encoded = strings.ReplaceAll(encoded, "\n", "")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	return string(decoded), nil
}

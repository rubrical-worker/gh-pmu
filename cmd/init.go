package cmd

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	"github.com/spf13/cobra"
)

// ErrRepoRootProtected is returned when attempting to write config to repo root during tests
var ErrRepoRootProtected = errors.New("cannot write config to repository root during tests")

// protectRepoRoot enables protection against writing to repo root (set by tests).
// Uses atomic.Bool for thread safety under parallel test execution.
var protectRepoRoot atomic.Bool

// SetRepoRootProtection enables or disables repo root write protection.
// This should be called by test setup to prevent accidental config writes.
func SetRepoRootProtection(enabled bool) {
	protectRepoRoot.Store(enabled)
}

// isRepoRoot checks if the given directory is the repository root by looking for go.mod
func isRepoRoot(dir string) bool {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(absDir, "go.mod"))
	return err == nil
}

// initOptions holds the command-line options for init
type initOptions struct {
	nonInteractive bool
	sourceProject  int
	project        int
	repo           string
	owner          string
	framework      string
	yes            bool
	force          bool
}

func newInitCommand() *cobra.Command {
	opts := &initOptions{}

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize gh-pmu configuration for the current project",
		Long: `Initialize gh-pmu configuration by creating a .gh-pmu.json file.

Use --source-project to copy from a template project, or --project to
connect to an existing project. Both require --repo.

Flags --project and --source-project are mutually exclusive.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInit(cmd, args, opts)
		},
	}

	cmd.Flags().BoolVar(&opts.nonInteractive, "non-interactive", false, "Disable UI and prompts (requires --source-project and --repo)")
	_ = cmd.Flags().MarkDeprecated("non-interactive", "init is always non-interactive; this flag will be removed in a future release")
	cmd.Flags().IntVar(&opts.sourceProject, "source-project", 0, "Source project number to copy from")
	cmd.Flags().IntVar(&opts.project, "project", 0, "Existing project number to connect to")
	cmd.Flags().StringVar(&opts.repo, "repo", "", "Repository (owner/repo format)")
	cmd.Flags().StringVar(&opts.owner, "owner", "", "Project owner (defaults to repo owner)")
	cmd.Flags().StringVar(&opts.framework, "framework", "IDPF", "Framework type (IDPF or none)")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "Auto-confirm prompts")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Allow --source-project to replace an existing project pointer in .gh-pmu.json (otherwise refused; prefer --project <existing>), and allow init to replace a .gh-pmu.json it cannot read or parse")
	cmd.MarkFlagsMutuallyExclusive("project", "source-project")

	return cmd
}

// initClient is the API surface the init command uses on either path. It lets
// a test run init to success against a fake and see which config it rewrites
// (#1026).
type initClient interface {
	initPostCreateClient
	GetOwnerID(owner string) (string, error)
	GetProject(owner string, number int) (*api.Project, error)
	CopyProjectFromTemplate(ownerID, sourceProjectID, title string) (*api.Project, error)
	GetRepositoryID(owner, repo string) (string, error)
	LinkProjectToRepository(projectID, repositoryID string) error
	FetchFieldsByNames(projectID string, names []string) (fields []api.ProjectField, missing []string)
}

// newInitClient builds the client both init paths use; tests replace it.
var newInitClient = func() (initClient, error) {
	client, err := api.NewClient()
	if err != nil {
		return nil, err
	}
	return client, nil
}

func runInit(cmd *cobra.Command, args []string, opts *initOptions) error {
	return runInitWithDeps(cmd, args, opts, newInitClient)
}

// runInitWithDeps is runInit with the client newClient builds. newClient is
// called only once the flags and the existing config have been accepted.
func runInitWithDeps(cmd *cobra.Command, args []string, opts *initOptions, newClient func() (initClient, error)) error {
	// --non-interactive is now a no-op (all modes are non-interactive)
	if opts.project > 0 {
		return runInitExistingProject(cmd, opts, newClient)
	}
	return runInitNonInteractive(cmd, opts, newClient)
}

// runInitNonInteractive handles init in non-interactive mode (for CI/CD).
// It copies from a source project specified by --source-project, creates a new
// project, links the repository, and writes config with the new project number.
func runInitNonInteractive(cmd *cobra.Command, opts *initOptions, newClient func() (initClient, error)) error {
	// The warnings quote API errors and values from GitHub and from the config
	// being replaced, and carry no control sequences of their own.
	errOut := controlStripper{cmd.ErrOrStderr()}
	stderr := controlStripper{os.Stderr}

	// Validate required flags
	var missingFlags []string
	if opts.sourceProject == 0 {
		missingFlags = append(missingFlags, "--source-project (or --project)")
	}
	if opts.repo == "" {
		missingFlags = append(missingFlags, "--repo")
	}

	if len(missingFlags) > 0 {
		return fmt.Errorf("missing required flags: %s", strings.Join(missingFlags, ", "))
	}

	// Validate repo format
	repoOwner, repoName, err := splitOwnerRepo(opts.repo, "--repo")
	if err != nil {
		return err
	}

	// Determine owner (from --owner flag or infer from repo)
	owner := opts.owner
	if owner == "" {
		owner = repoOwner
	}

	// Determine framework (defaults to IDPF); an unknown value is rejected here,
	// before any API call.
	framework, err := normalizeInitFramework(opts.framework)
	if err != nil {
		return err
	}

	// Resolve the directory init writes to, once. A config in a parent directory
	// refuses (resolveInitTarget), so the guards below, the preserved-state reads
	// and the write all address the config in that one directory.
	target, err := resolveInitTarget(".")
	if err != nil {
		return err
	}
	if err := target.guardExisting(opts.yes, opts.force); err != nil {
		return err
	}
	existingFramework := target.Existing.Framework
	existingProjectNumber := target.Existing.Project.Number

	// Stricter guard: --source-project + existing project pointer requires --force
	if err := sourceProjectGuard(existingProjectNumber, opts.sourceProject, opts.force); err != nil {
		return err
	}

	// Preserve existing framework on re-init, unless --framework was given
	if existingFramework != "" && !cmd.Flags().Changed("framework") {
		if err := checkPreservedInitFramework(existingFramework, target.ExistingPath); err != nil {
			return err
		}
		framework = existingFramework
	}

	// Initialize API client
	client, clientErr := newClient()
	if clientErr != nil {
		return clientErr
	}

	// Get owner ID for the new project (no project created yet — no rollback needed on failure)
	ownerID, err := client.GetOwnerID(owner)
	if err != nil {
		return fmt.Errorf("failed to get owner ID for %s: %w", owner, err)
	}

	// Fetch source project to copy from
	sourceProject, err := client.GetProject(owner, opts.sourceProject)
	if err != nil {
		printInitFailureTrailer(stderr, 0, FailedStepSourceCopy, false)
		return fmt.Errorf("failed to find source project %s/%d: %w", owner, opts.sourceProject, err)
	}

	projectTitle := deriveProjectTitle(repoName)

	// Copy project from source — once this succeeds, every subsequent hard
	// failure must roll back via client.DeleteProject (handled by runInitPostCreate).
	newProject, err := client.CopyProjectFromTemplate(ownerID, sourceProject.ID, projectTitle)
	if err != nil {
		printInitFailureTrailer(stderr, 0, FailedStepCreateProject, false)
		return fmt.Errorf("failed to create project from source: %w", err)
	}

	// Link repository — warn-only (non-essential to atomicity).
	repoID, err := client.GetRepositoryID(repoOwner, repoName)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: could not get repository ID: %v\n", err)
	} else {
		if linkErr := client.LinkProjectToRepository(newProject.ID, repoID); linkErr != nil {
			_, _ = fmt.Fprintf(stderr, "warning: could not link repository: %v\n", linkErr)
		}
	}

	defs, err := defaults.Load()
	if err != nil {
		// Defaults are embedded; this is a build-time issue, not a runtime one.
		// Roll back since we can't proceed.
		printInitFailureTrailer(stderr, newProject.Number, FailedStepGetFields, false)
		if delErr := client.DeleteProject(newProject.ID); delErr != nil {
			_, _ = fmt.Fprintf(stderr, "warning: rollback DeleteProject(%s) failed: %v\n", newProject.ID, delErr)
		}
		return fmt.Errorf("failed to load embedded defaults: %w", err)
	}

	cfg := &InitConfig{
		ProjectName:   newProject.Title,
		ProjectOwner:  owner,
		ProjectNumber: newProject.Number,
		Repositories:  []string{opts.repo},
		Framework:     framework,
	}

	if err := runInitPostCreate(client, &initPostCreateInputs{
		Cwd:        target.Dir,
		RepoOwner:  repoOwner,
		RepoName:   repoName,
		Framework:  framework,
		NewProject: newProject,
		Cfg:        cfg,
		Defs:       defs,
		ErrOut:     errOut,
	}); err != nil {
		// Trailer + rollback already emitted by runInitPostCreate.
		return err
	}

	// Output success to stdout (minimal for CI/CD parsing)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Created .gh-pmu.json for %s (#%d) [copied from source project #%d]\n",
		stripControlChars(newProject.Title), newProject.Number, opts.sourceProject)

	return nil
}

// runInitExistingProject connects to an existing project (--project flag).
func runInitExistingProject(cmd *cobra.Command, opts *initOptions, newClient func() (initClient, error)) error {
	// As in runInitNonInteractive.
	errOut := controlStripper{cmd.ErrOrStderr()}
	stderr := controlStripper{os.Stderr}

	// Validate --repo is required
	if opts.repo == "" {
		return fmt.Errorf("missing required flag: --repo (--project requires --repo)")
	}

	// Validate repo format
	repoOwner, repoName, err := splitOwnerRepo(opts.repo, "--repo")
	if err != nil {
		return err
	}

	// Determine owner
	owner := opts.owner
	if owner == "" {
		owner = repoOwner
	}

	// Determine framework (defaults to IDPF); an unknown value is rejected here,
	// before any API call.
	framework, err := normalizeInitFramework(opts.framework)
	if err != nil {
		return err
	}

	// Resolve the directory init writes to, once. A config in a parent directory
	// refuses (resolveInitTarget), so the framework read here, the preserved-state
	// reads and the write all address the config in that one directory.
	target, err := resolveInitTarget(".")
	if err != nil {
		return err
	}
	if err := target.guardExisting(opts.yes, opts.force); err != nil {
		return err
	}

	// Preserve existing framework on re-init, unless --framework was given
	if target.Existing.Framework != "" && !cmd.Flags().Changed("framework") {
		if err := checkPreservedInitFramework(target.Existing.Framework, target.ExistingPath); err != nil {
			return err
		}
		framework = target.Existing.Framework
	}

	// Initialize API client
	client, clientErr := newClient()
	if clientErr != nil {
		return clientErr
	}

	// Fetch existing project
	project, err := client.GetProject(owner, opts.project)
	if err != nil {
		return fmt.Errorf("project %s/%d not found: %w", owner, opts.project, err)
	}

	// Load embedded defaults for field validation
	defs, err := defaults.Load()
	if err != nil {
		return fmt.Errorf("failed to load embedded defaults: %w", err)
	}

	// Fetch project fields. Init runs with NoCacheFallback so we never read
	// metadata.fields[] back into the in-memory state we're about to
	// rewrite — the cache exists for runtime commands, not init itself
	// (see #853 AC7). If the bulk resolver is crashing, fall back to a
	// per-name fetch against the documented standard set so we can still
	// recover a usable cache.
	prevFallback := api.CurrentFallbackOptions()
	api.SetFallbackOptions(api.FallbackOptions{NoCacheFallback: true})
	defer api.SetFallbackOptions(prevFallback)

	projectFields, err := client.GetProjectFields(project.ID)
	if err != nil {
		if errors.Is(err, api.ErrFieldResolverUnavailable) {
			recovered, missing := client.FetchFieldsByNames(project.ID, api.StandardProjectV2FieldNames)
			total := len(api.StandardProjectV2FieldNames)
			_, _ = fmt.Fprintf(errOut,
				"warning: ProjectV2 fields resolver unavailable (GraphQL 5xx); recovered %d/%d standard fields via per-name lookup.\n",
				len(recovered), total)
			if len(missing) > 0 {
				_, _ = fmt.Fprintf(errOut,
					"  unreadable: %s\n  re-run 'gh pmu init' once GitHub recovers to capture the full set.\n",
					strings.Join(missing, ", "))
			}
			if len(recovered) == 0 {
				return fmt.Errorf("could not fetch project fields (resolver unavailable, no fields recovered): %w", err)
			}
			projectFields = recovered
		} else {
			return fmt.Errorf("could not fetch project fields: %w", err)
		}
	}

	// Validate required fields exist (IDPF only)
	if config.IsIDPFFramework(framework) {
		if hint, err := validateRequiredFields(projectFields, defs.Fields.Required); err != nil {
			return fmt.Errorf("%w%s", err, hint)
		}
		if err := reconcileInitStatus(client, projectFields, defs.Fields.Required, errOut); err != nil {
			return err
		}
		reconcileInitPriority(client, projectFields, defs.Fields.CreateIfMissing, errOut)

		// Create optional fields if missing (Priority, Branch, …) and refetch
		// so metadata captures any newly-created field IDs.
		ensureOptionalProjectFields(client, project.ID, defs.Fields.CreateIfMissing, errOut)
		refetched, err := client.GetProjectFields(project.ID)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to refetch project fields: %v\n", err)
		} else {
			projectFields = refetched
		}
	}

	// Link repository to the project
	repoID, err := client.GetRepositoryID(repoOwner, repoName)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: could not get repository ID: %v\n", err)
	} else {
		if linkErr := client.LinkProjectToRepository(project.ID, repoID); linkErr != nil {
			_, _ = fmt.Fprintf(stderr, "warning: could not link repository: %v\n", linkErr)
		}
	}

	// Convert fields to metadata
	metadata := &ProjectMetadata{
		ProjectID: project.ID,
	}
	for _, f := range projectFields {
		metadata.Fields = append(metadata.Fields, fieldMetadataFromProjectField(f))
	}

	// Create config
	cfg := &InitConfig{
		ProjectName:   project.Title,
		ProjectOwner:  owner,
		ProjectNumber: project.Number,
		Repositories:  []string{opts.repo},
		Framework:     framework,
	}

	// Write config
	if err := writeConfigWithMetadata(target.Dir, cfg, metadata, errOut); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Created .gh-pmu.json for %s (#%d) [connected to existing project]\n",
		stripControlChars(project.Title), project.Number)

	return nil
}

// initFrameworks is the set of values --framework accepts, in their canonical
// spelling. The first is the default.
var initFrameworks = []string{"IDPF", "none"}

// normalizeInitFramework maps a --framework value to its canonical spelling,
// matching the accepted set case-insensitively. An empty value takes the
// default, IDPF. Anything else is an error, an IDPF-prefixed value such as
// IDPF-Agile included: config.IsIDPFFramework would read such a value as IDPF,
// but init only ever writes the spellings it documents (#1033). A framework
// preserved from an existing config on re-init does not pass through here: it
// is checked by checkPreservedInitFramework and written back as found.
func normalizeInitFramework(value string) (string, error) {
	if value == "" {
		return initFrameworks[0], nil
	}
	for _, accepted := range initFrameworks {
		if strings.EqualFold(value, accepted) {
			return accepted, nil
		}
	}
	return "", fmt.Errorf("invalid --framework value %q: must be %s", value, strings.Join(initFrameworks, " or "))
}

// checkPreservedInitFramework vets the framework a re-init without --framework
// carries over from the existing config at configPath. A value in the accepted
// set (any case) or an IDPF-prefixed one, which config.IsIDPFFramework reads as
// IDPF, is kept as found. Anything else, such as the typo ipdf, would skip the
// IDPF branch on every re-init, so it is an error naming the value, raised
// before any API call (#1066).
func checkPreservedInitFramework(value, configPath string) error {
	if _, err := normalizeInitFramework(value); err == nil || config.IsIDPFFramework(value) {
		return nil
	}
	return fmt.Errorf("invalid framework %q in existing config %s: must be %s (or IDPF-prefixed); rerun with --framework to replace it",
		value, configPath, strings.Join(initFrameworks, " or "))
}

// existingConfigRaw is used for JSON unmarshaling to get framework + project number
type existingConfigRaw struct {
	Framework string `json:"framework"`
	Project   struct {
		Number int `json:"number"`
	} `json:"project"`
}

// sourceProjectGuard refuses --source-project when the repo already has a
// .gh-pmu.json declaring a project number, unless --force is passed. Steers
// the user toward the safer --project <existing> re-link path. Returns nil
// when there is nothing to guard (no existing project, --source-project not
// used, or --force present).
func sourceProjectGuard(existingProjectNumber, sourceProject int, force bool) error {
	if sourceProject == 0 || existingProjectNumber == 0 || force {
		return nil
	}
	return fmt.Errorf(
		".gh-pmu.json already declares project #%d. Refusing to replace it via --source-project.\n"+
			"  To re-link to the existing project: gh pmu init --project %d --repo <owner>/<repo>\n"+
			"  To intentionally replace it:        rerun with --force",
		existingProjectNumber, existingProjectNumber,
	)
}

// readExistingRaw reads the fields needed for re-init guards, framework and
// current project number, from the config at configPath. It reads that one
// file and never searches parent directories.
func readExistingRaw(configPath string) (*existingConfigRaw, error) {
	data, err := config.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var raw existingConfigRaw
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return &raw, nil
}

// initTarget is where one init run reads and writes its config: Dir is the
// directory the config is written to, ExistingPath the config already there
// ("" when there is none), and Existing the guard fields read from it. Existing
// is never nil, and zero-valued when there is no config. A config that exists
// but cannot be read or parsed sets ExistingErr, which names the file, and
// leaves Existing zero-valued: callers go through guardExisting, so that zero
// value is never taken for "no existing project" unless --force says to
// replace the file.
type initTarget struct {
	Dir          string
	ExistingPath string
	Existing     *existingConfigRaw
	ExistingErr  error
}

// resolveInitTarget resolves the directory init writes to from startDir. Init
// only ever writes to startDir itself: a config found in a parent directory
// (config.FindConfigFile walks up) is refused, with or without --yes, because
// writing to startDir would create a nested config that shadows the parent's
// while the guards and preserved state were read from the parent's (#1026).
func resolveInitTarget(startDir string) (*initTarget, error) {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve the directory to initialize: %w", err)
	}
	target := &initTarget{Dir: dir, Existing: &existingConfigRaw{}}

	existingPath, findErr := config.FindConfigFile(dir)
	// A refused link is a config that is there. Going on as though there were
	// none would read it, to carry its settings over (#1181).
	if errors.Is(findErr, config.ErrLinkRootRefused) {
		return nil, fmt.Errorf("%w\n  Remove the link, then rerun", findErr)
	}
	if findErr != nil {
		return target, nil
	}
	if existingDir := filepath.Dir(existingPath); existingDir != dir {
		return nil, fmt.Errorf(
			"config already exists at %s, in a parent directory of %s; init does not create a nested %s.\n"+
				"  To re-initialize that project, run init from %s",
			existingPath, dir, config.ConfigFileName, existingDir,
		)
	}
	target.ExistingPath = existingPath
	raw, err := readExistingRaw(existingPath)
	if err != nil {
		target.ExistingErr = fmt.Errorf("existing config %s cannot be read or parsed: %w", existingPath, err)
		return target, nil
	}
	target.Existing = raw
	return target, nil
}

// guardExisting is the check both init paths make on the config already in the
// target directory, before any API call. A config that is a link leading outside
// that directory is refused first, whether or not the file it leads to exists,
// because the write would replace or create that file; neither --yes nor --force
// permits it (#1178). A config that cannot be read or parsed is refused unless
// --force is passed: its project number and framework are unknown, so the
// re-init guards cannot be applied to it. A readable one needs
// --yes to be overwritten. Either way the config must be one the write can
// replace: a directory by the config's name, or a file that cannot be opened
// for writing, is refused here, even with --force, because the write at the end
// of the run would otherwise fail only after the remote steps had run (#1050).
func (t *initTarget) guardExisting(yes, force bool) error {
	// Asked of the name init writes, not of ExistingPath, which is empty for a
	// link to a missing file.
	if _, err := config.ContainedWritePath(filepath.Join(t.Dir, config.ConfigFileName)); err != nil {
		return fmt.Errorf("init cannot write %s: %w\n  Remove the link, then rerun", config.ConfigFileName, err)
	}
	if t.ExistingErr != nil && !force {
		return fmt.Errorf("%w\n  Fix or remove the file, or rerun with --force to replace it", t.ExistingErr)
	}
	if t.ExistingPath != "" && !yes {
		return fmt.Errorf("config already exists at %s (use --yes to overwrite)", t.ExistingPath)
	}
	if t.ExistingPath != "" {
		if err := probeReplaceable(t.ExistingPath); err != nil {
			return fmt.Errorf("existing config %s cannot be replaced, even with --force: %w\n  Remove it or make it writable, then rerun", t.ExistingPath, err)
		}
	}
	return nil
}

// probeReplaceable reports whether config.WriteFileAtomic can replace the
// existing path: it must not be a directory and must open for writing. The
// open leaves the content untouched (no O_TRUNC), mirroring the write's own
// probe. A path that no longer resolves (a dangling symlink) is replaceable,
// as the write's own probe skips it too.
func probeReplaceable(path string) error {
	// A link is resolved first, as the write does, and never followed by name.
	target, err := config.ResolveLink(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	f, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// deriveProjectTitle returns the project title for a given repository name.
func deriveProjectTitle(repoName string) string {
	return repoName
}

// InitConfig holds the configuration gathered during init.
type InitConfig struct {
	ProjectName   string
	ProjectOwner  string
	ProjectNumber int
	Repositories  []string
	Framework     string
}

// ConfigFile represents the .gh-pmu.json file structure.
type ConfigFile struct {
	Version      string                  `yaml:"version,omitempty" json:"version,omitempty"`
	Project      ProjectConfig           `yaml:"project" json:"project"`
	Repositories []string                `yaml:"repositories" json:"repositories"`
	Defaults     DefaultsConfig          `yaml:"defaults" json:"defaults"`
	Fields       map[string]FieldMapping `yaml:"fields" json:"fields"`
	Triage       map[string]TriageRule   `yaml:"triage,omitempty" json:"triage,omitempty"`
}

// ProjectConfig represents the project section of config.
type ProjectConfig struct {
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`
	Number int    `yaml:"number" json:"number"`
	Owner  string `yaml:"owner" json:"owner"`
}

// DefaultsConfig represents default values for new items.
type DefaultsConfig struct {
	Priority string   `yaml:"priority" json:"priority"`
	Status   string   `yaml:"status" json:"status"`
	Labels   []string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// FieldMapping represents a field alias mapping.
type FieldMapping struct {
	Field      string            `yaml:"field" json:"field"`
	Values     map[string]string `yaml:"values" json:"values"`
	IssueField string            `yaml:"issue_field,omitempty" json:"issue_field,omitempty"`

	// existing is the entry re-init carried this alias over from, if any.
	existing json.RawMessage
}

// MarshalJSON writes the modeled keys followed by any the existing entry
// carried that FieldMapping does not model, as config.Field does (#1086).
func (f FieldMapping) MarshalJSON() ([]byte, error) {
	type alias FieldMapping
	encoded, err := json.Marshal(alias(f))
	if err != nil {
		return nil, err
	}
	return config.MergeUnownedKeys(encoded, f.existing, alias(f))
}

// ProjectMetadata holds cached project information from GitHub API.
type ProjectMetadata struct {
	ProjectID string
	Fields    []FieldMetadata
}

// FieldMetadata holds cached field information.
type FieldMetadata struct {
	ID       string
	Name     string
	DataType string
	Options  []OptionMetadata
	// Kind, IssueFieldID and IssueFieldDataType record whether the field is an
	// org issue field and which one (#932).
	Kind               string
	IssueFieldID       string
	IssueFieldDataType string
}

// fieldMetadataFromProjectField converts a discovered field into the metadata
// cached in .gh-pmu.json, including its org issue field classification. A field
// fetched without classification keeps no kind, so the cache guard refuses it
// rather than reading it as a project field (#933).
func fieldMetadataFromProjectField(f api.ProjectField) FieldMetadata {
	fm := FieldMetadata{ID: f.ID, Name: f.Name, DataType: f.DataType, Kind: f.Kind()}
	if f.Unclassified {
		fm.Kind = ""
	}
	if f.IssueField != nil {
		fm.IssueFieldID = f.IssueField.ID
		fm.IssueFieldDataType = f.IssueField.DataType
	}
	for _, opt := range f.Options {
		fm.Options = append(fm.Options, OptionMetadata{ID: opt.ID, Name: opt.Name})
	}
	return fm
}

// configFieldMetadata converts a field into a config metadata entry carrying
// the same classification fieldMetadataFromProjectField records, with options
// supplied by the caller. Commands that update .gh-pmu.json after init use it
// so they never cache a partial classification (#933).
func configFieldMetadata(f api.ProjectField, options []api.FieldOption) config.FieldMetadata {
	fm := fieldMetadataFromProjectField(f)
	meta := config.FieldMetadata{
		Name:               fm.Name,
		ID:                 fm.ID,
		DataType:           fm.DataType,
		Kind:               fm.Kind,
		IssueFieldID:       fm.IssueFieldID,
		IssueFieldDataType: fm.IssueFieldDataType,
	}
	for _, opt := range options {
		meta.Options = append(meta.Options, config.OptionMetadata{Name: opt.Name, ID: opt.ID})
	}
	return meta
}

// OptionMetadata holds option information for single-select fields.
type OptionMetadata struct {
	ID   string
	Name string
}

// MetadataSection represents the metadata section in config file.
type MetadataSection struct {
	Project MetadataProject `yaml:"project" json:"project"`
	Fields  []MetadataField `yaml:"fields" json:"fields"`
}

// MetadataProject holds the project ID.
type MetadataProject struct {
	ID string `yaml:"id" json:"id"`
}

// MetadataField represents a field in the metadata section.
type MetadataField struct {
	Name               string                `yaml:"name" json:"name"`
	ID                 string                `yaml:"id" json:"id"`
	DataType           string                `yaml:"data_type" json:"data_type"`
	Options            []MetadataFieldOption `yaml:"options,omitempty" json:"options,omitempty"`
	Kind               string                `yaml:"kind,omitempty" json:"kind,omitempty"`
	IssueFieldID       string                `yaml:"issue_field_id,omitempty" json:"issue_field_id,omitempty"`
	IssueFieldDataType string                `yaml:"issue_field_data_type,omitempty" json:"issue_field_data_type,omitempty"`
}

// MetadataFieldOption represents a field option.
type MetadataFieldOption struct {
	Name string `yaml:"name" json:"name"`
	ID   string `yaml:"id" json:"id"`
}

// TriageRule represents a single triage rule configuration.
type TriageRule struct {
	Query       string          `yaml:"query" json:"query"`
	Apply       TriageApply     `yaml:"apply" json:"apply"`
	Interactive map[string]bool `yaml:"interactive,omitempty" json:"interactive,omitempty"`
}

// TriageApply represents what to apply when a triage rule matches.
type TriageApply struct {
	Labels []string          `yaml:"labels,omitempty" json:"labels,omitempty"`
	Fields map[string]string `yaml:"fields,omitempty" json:"fields,omitempty"`
}

// ConfigFileWithMetadata extends ConfigFile with metadata section.
type ConfigFileWithMetadata struct {
	Version      string                  `yaml:"version,omitempty" json:"version,omitempty"`
	Project      ProjectConfig           `yaml:"project" json:"project"`
	Repositories []string                `yaml:"repositories" json:"repositories"`
	Framework    string                  `yaml:"framework,omitempty" json:"framework,omitempty"`
	Defaults     DefaultsConfig          `yaml:"defaults" json:"defaults"`
	Fields       map[string]FieldMapping `yaml:"fields" json:"fields"`
	Triage       map[string]TriageRule   `yaml:"triage,omitempty" json:"triage,omitempty"`
	Acceptance   *config.Acceptance      `yaml:"acceptance,omitempty" json:"acceptance,omitempty"`
	Metadata     MetadataSection         `yaml:"metadata" json:"metadata"`
}

// ProjectValidator is the interface for validating projects.
type ProjectValidator interface {
	GetProject(owner string, number int) (interface{}, error)
}

// validateProject checks if the project exists.
func validateProject(client ProjectValidator, owner string, number int) error {
	_, err := client.GetProject(owner, number)
	return err
}

// writeConfig writes the configuration to a .gh-pmu.json file.
func writeConfig(dir string, cfg *InitConfig) error {
	// Safety check: prevent accidental writes to repo root during tests
	if protectRepoRoot.Load() && isRepoRoot(dir) {
		return ErrRepoRootProtected
	}

	configFile := &ConfigFile{
		Version: getVersion(),
		Project: ProjectConfig{
			Name:   cfg.ProjectName,
			Owner:  cfg.ProjectOwner,
			Number: cfg.ProjectNumber,
		},
		Repositories: cfg.Repositories,
		Defaults: DefaultsConfig{
			Priority: "p2",
			Status:   "backlog",
		},
		Fields: map[string]FieldMapping{
			"priority": {
				Field: "Priority",
				Values: map[string]string{
					"p0": "P0",
					"p1": "P1",
					"p2": "P2",
				},
			},
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"ready":       "Ready",
					"in_progress": "In progress",
					"in_review":   "In review",
					"done":        "Done",
				},
			},
		},
		Triage: map[string]TriageRule{
			"estimate": {
				Query: "is:issue is:open -has:estimate",
				Apply: TriageApply{},
				Interactive: map[string]bool{
					"estimate": true,
				},
			},
		},
	}

	jsonData, err := json.MarshalIndent(configFile, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON config: %w", err)
	}
	jsonData = append(jsonData, '\n')
	writePath, err := config.ContainedWritePath(filepath.Join(dir, config.ConfigFileName))
	if err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	if err := config.WriteFileAtomic(writePath, jsonData, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}

// writeConfigWithMetadata writes the configuration with project metadata.
// Non-fatal warnings go to warn, the caller's error stream.
func writeConfigWithMetadata(dir string, cfg *InitConfig, metadata *ProjectMetadata, warn io.Writer) error {
	// Safety check: prevent accidental writes to repo root during tests
	if protectRepoRoot.Load() && isRepoRoot(dir) {
		return ErrRepoRootProtected
	}
	if metadata == nil {
		return errors.New("failed to write config file: no project metadata")
	}

	// Convert metadata to YAML format
	var metadataFields []MetadataField
	for _, f := range metadata.Fields {
		mf := MetadataField{
			Name:               f.Name,
			ID:                 f.ID,
			DataType:           f.DataType,
			Kind:               f.Kind,
			IssueFieldID:       f.IssueFieldID,
			IssueFieldDataType: f.IssueFieldDataType,
		}
		for _, opt := range f.Options {
			mf.Options = append(mf.Options, MetadataFieldOption{
				Name: opt.Name,
				ID:   opt.ID,
			})
		}
		metadataFields = append(metadataFields, mf)
	}

	// Build field mappings dynamically from metadata
	fieldMappings := buildFieldMappingsFromMetadata(metadata)

	// Read existing acceptance on re-init
	var existingAcceptance *config.Acceptance
	existingJSONPath := filepath.Join(dir, config.ConfigFileName)
	if existingCfg, err := config.Load(existingJSONPath); err == nil {
		if existingCfg.Acceptance != nil && !config.RequiresReAcceptance(existingCfg.Acceptance.Version, getVersion()) {
			existingAcceptance = existingCfg.Acceptance
		}
	}

	configFile := &ConfigFileWithMetadata{
		Version: getVersion(),
		Project: ProjectConfig{
			Name:   cfg.ProjectName,
			Owner:  cfg.ProjectOwner,
			Number: cfg.ProjectNumber,
		},
		Repositories: cfg.Repositories,
		Framework:    cfg.Framework,
		Defaults: DefaultsConfig{
			Priority: "p2",
			Status:   "backlog",
		},
		Fields: fieldMappings,
		Triage: map[string]TriageRule{
			"estimate": {
				Query: "is:issue is:open -has:estimate",
				Apply: TriageApply{},
				Interactive: map[string]bool{
					"estimate": true,
				},
			},
		},
		Acceptance: existingAcceptance,
		Metadata: MetadataSection{
			Project: MetadataProject{
				ID: metadata.ProjectID,
			},
			Fields: metadataFields,
		},
	}

	// Re-init rebuilds the file from configFile: the user's edits to the keys it
	// writes are merged in here (#1086), and keys it does not own, such as
	// configIntegrity, are carried over from the existing file below (#936).
	previous, _ := config.ReadFile(existingJSONPath)
	carryOverConfigEdits(configFile, previous, metadata, warn)

	compact, err := json.Marshal(configFile)
	if err != nil {
		return fmt.Errorf("failed to marshal JSON config: %w", err)
	}
	if compact, err = config.MergeUnownedKeys(compact, previous, configFile); err != nil {
		return fmt.Errorf("failed to marshal JSON config: %w", err)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, compact, "", "  "); err != nil {
		return fmt.Errorf("failed to marshal JSON config: %w", err)
	}
	jsonData := append(indented.Bytes(), '\n')
	// writePath is the file that was checked, and the one written. The checksum
	// goes by jsonPath, to stay beside a link (#1178).
	jsonPath := filepath.Join(dir, config.ConfigFileName)
	writePath, err := config.ContainedWritePath(jsonPath)
	if err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	if err := config.WriteFileAtomic(writePath, jsonData, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	// Keep the stored checksum in step with the file just written, as accept,
	// field create and config do; otherwise config verify reports a MISMATCH
	// after a re-init (#972). A failure here warns rather than returns: the
	// config is already written, and runInitPostCreate rolls back (deleting the
	// new project) on any error from this function.
	if err := integrity.UpdateChecksumForConfig(jsonPath); err != nil {
		_, _ = fmt.Fprintf(warn, "Warning: config was written but its checksum could not be updated: %v\n", err)
	}

	return nil
}

// carryOverConfigEdits merges into next, the config re-init rebuilt, what the
// existing file previous holds under the keys init writes (#1086). defaults and
// triage are kept as they are when present, repositories and field aliases are
// merged. A value that cannot be decoded is reported to warn; the rest is still
// carried over.
func carryOverConfigEdits(next *ConfigFileWithMetadata, previous []byte, metadata *ProjectMetadata, warn io.Writer) {
	if len(previous) == 0 {
		return
	}
	var old struct {
		Repositories []string                   `json:"repositories"`
		Defaults     *DefaultsConfig            `json:"defaults"`
		Fields       map[string]json.RawMessage `json:"fields"`
		Triage       map[string]json.RawMessage `json:"triage"`
	}
	// encoding/json skips a value of the wrong type and decodes the others, so
	// old is used even when this reports an error.
	readErr := json.Unmarshal(previous, &old)
	if readErr != nil {
		_, _ = fmt.Fprintf(warn, "Warning: the existing %s could not be fully read; settings that could not be read were not carried over: %v\n", config.ConfigFileName, readErr)
	}

	// An entry config loading rejects would make the rewritten file unusable.
	old.Repositories = slices.DeleteFunc(old.Repositories, func(repo string) bool {
		if loadableRepository(repo) {
			return false
		}
		_, _ = fmt.Fprintf(warn, "Warning: dropped invalid repository %q from the existing %s\n", repo, config.ConfigFileName)
		return true
	})
	next.Repositories = mergeRepositories(next.Repositories, old.Repositories)
	if old.Defaults != nil {
		// A default that could not be read keeps the generated value.
		if readErr != nil {
			old.Defaults.Priority = cmp.Or(old.Defaults.Priority, next.Defaults.Priority)
			old.Defaults.Status = cmp.Or(old.Defaults.Status, next.Defaults.Status)
		}
		next.Defaults = *old.Defaults
	}
	if old.Triage != nil {
		next.Triage = decodeEntries[TriageRule]("triage", old.Triage, warn)
	}
	fields := decodeEntries[FieldMapping]("fields", old.Fields, warn)
	for _, alias := range slices.Sorted(maps.Keys(fields)) {
		mapping := fields[alias]
		if generated, ok := next.Fields[alias]; ok {
			mapping = mergeFieldMapping(alias, generated, mapping, metadata, warn)
		}
		mapping.existing = old.Fields[alias]
		next.Fields[alias] = mapping
		warnUnresolvableAlias(alias, mapping, metadata, warn)
	}
}

// decodeEntries decodes each entry of a config section on its own, leaving out,
// with a warning, one that cannot be read: a partly decoded entry would be
// written back with the unread members empty (#1086).
func decodeEntries[T any](section string, raw map[string]json.RawMessage, warn io.Writer) map[string]T {
	entries := make(map[string]T, len(raw))
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var entry T
		if err := json.Unmarshal(raw[name], &entry); err != nil {
			_, _ = fmt.Fprintf(warn, "Warning: %s.%s in the existing %s could not be read and was not carried over: %v\n", section, name, config.ConfigFileName, err)
			continue
		}
		entries[name] = entry
	}
	return entries
}

// warnUnresolvableAlias reports what the carried-over field alias key names that
// the project does not have. The alias is kept, as it may be deliberate, but
// commands cannot set what it names (#1086). Only single-select values name
// options; those of other field types are free text.
func warnUnresolvableAlias(key string, mapping FieldMapping, metadata *ProjectMetadata, warn io.Writer) {
	if mapping.Field == "" {
		return
	}
	field := findFieldMetadata(metadata, mapping.Field)
	if field == nil {
		_, _ = fmt.Fprintf(warn, "Warning: fields.%s names field %q, which is not among the project's fields; it is kept as written, with no aliases generated from the project\n",
			key, mapping.Field)
		return
	}
	if field.DataType != "SINGLE_SELECT" {
		return
	}
	for _, alias := range slices.Sorted(maps.Keys(mapping.Values)) {
		value := mapping.Values[alias]
		if !slices.ContainsFunc(field.Options, func(o OptionMetadata) bool { return o.Name == value }) {
			_, _ = fmt.Fprintf(warn, "Warning: fields.%s alias %q names %q, which is not an option of %s; it is kept as written\n",
				key, alias, value, field.Name)
		}
	}
}

// findFieldMetadata returns the field of metadata named name, ignoring case,
// or nil.
func findFieldMetadata(metadata *ProjectMetadata, name string) *FieldMetadata {
	for i := range metadata.Fields {
		if strings.EqualFold(metadata.Fields[i].Name, name) {
			return &metadata.Fields[i]
		}
	}
	return nil
}

// loadableRepository reports whether config validation accepts repo as a
// repositories entry.
func loadableRepository(repo string) bool {
	probe := config.Config{Project: config.Project{Owner: "owner", Number: 1}, Repositories: []string{repo}}
	return probe.Validate() == nil
}

// mergeRepositories returns previous, preceded by any repository of current
// that it does not list, so a new --repo becomes the one commands act on.
// Repository names are compared case-insensitively, as GitHub does.
func mergeRepositories(current, previous []string) []string {
	var merged []string
	for _, repo := range current {
		if !slices.ContainsFunc(previous, func(p string) bool { return strings.EqualFold(p, repo) }) {
			merged = append(merged, repo)
		}
	}
	return append(merged, previous...)
}

// mergeFieldMapping lays the existing mapping of an alias init also generates
// over the generated one, keeping the generated value aliases the user's do not
// replace (#1086). Value alias names are matched ignoring case, as
// ResolveFieldValue reads them. An existing value alias takes the board's
// spelling of its option; one naming no option on the board gives way to a
// generated alias of the same name, reported to warn, and is otherwise kept,
// as it may be deliberate.
func mergeFieldMapping(key string, generated, previous FieldMapping, metadata *ProjectMetadata, warn io.Writer) FieldMapping {
	merged := FieldMapping{Field: generated.Field, Values: generated.Values, IssueField: previous.IssueField}
	repointed := previous.Field != "" && !strings.EqualFold(previous.Field, generated.Field)
	if repointed {
		merged.Field = previous.Field
	}

	var options []OptionMetadata
	if field := findFieldMetadata(metadata, merged.Field); field != nil {
		options = field.Options
	}
	// The generated values are the standard field's: an alias pointed at
	// another board field takes that field's instead.
	if repointed {
		merged.Values = optionAliases(options)
	}

	if len(previous.Values) == 0 {
		return merged
	}
	generatedValues := merged.Values
	merged.Values = map[string]string{}
	for alias, value := range previous.Values {
		if i := slices.IndexFunc(options, func(o OptionMetadata) bool { return strings.EqualFold(o.Name, value) }); i >= 0 {
			merged.Values[alias] = options[i].Name
		} else if replacement, taken := lookupAlias(generatedValues, alias); taken && len(options) > 0 {
			_, _ = fmt.Fprintf(warn, "Warning: %s alias %q named %q, which is not an option of %s; it now maps to %q\n",
				key, alias, value, merged.Field, replacement)
		} else {
			merged.Values[alias] = value
		}
	}
	for alias, value := range generatedValues {
		if _, replaced := lookupAlias(merged.Values, alias); !replaced {
			merged.Values[alias] = value
		}
	}
	return merged
}

// lookupAlias returns the value of the alias in values named name, ignoring
// case.
func lookupAlias(values map[string]string, name string) (string, bool) {
	for alias, value := range values {
		if strings.EqualFold(alias, name) {
			return value, true
		}
	}
	return "", false
}

// optionAliases maps each option's CLI alias to its name, nil for no options.
func optionAliases(options []OptionMetadata) map[string]string {
	if len(options) == 0 {
		return nil
	}
	values := make(map[string]string, len(options))
	for _, opt := range options {
		values[optionNameToAlias(opt.Name)] = opt.Name
	}
	return values
}

// buildFieldMappingsFromMetadata builds field mappings dynamically from project metadata.
// This ensures all field options (including "Parking Lot") are included in the config.
func buildFieldMappingsFromMetadata(metadata *ProjectMetadata) map[string]FieldMapping {
	mappings := make(map[string]FieldMapping)

	// Find Status and Priority fields in metadata
	for _, field := range metadata.Fields {
		fieldNameLower := strings.ToLower(field.Name)

		if fieldNameLower == "status" && len(field.Options) > 0 {
			mappings["status"] = FieldMapping{
				Field:  field.Name,
				Values: optionAliases(field.Options),
			}
		}

		if fieldNameLower == "priority" && len(field.Options) > 0 {
			mappings["priority"] = FieldMapping{
				Field:  field.Name,
				Values: optionAliases(field.Options),
			}
		}

		if fieldNameLower == "branch" {
			mappings["branch"] = FieldMapping{Field: field.Name}
		}
	}

	// Fallback to defaults if fields not found in metadata
	if _, ok := mappings["status"]; !ok {
		mappings["status"] = FieldMapping{
			Field: "Status",
			Values: map[string]string{
				"backlog":     "Backlog",
				"ready":       "Ready",
				"in_progress": "In progress",
				"in_review":   "In review",
				"done":        "Done",
			},
		}
	}

	if _, ok := mappings["priority"]; !ok {
		mappings["priority"] = FieldMapping{
			Field: "Priority",
			Values: map[string]string{
				"p0": "P0",
				"p1": "P1",
				"p2": "P2",
			},
		}
	}

	return mappings
}

// optionNameToAlias converts a field option name to a CLI-friendly alias.
// Examples: "In progress" -> "in_progress", "🅿️ Parking Lot" -> "parking_lot"
func optionNameToAlias(name string) string {
	// Remove common emoji prefixes (strip all non-ASCII characters)
	var cleaned strings.Builder
	for _, r := range name {
		if r < 128 { // ASCII only
			cleaned.WriteRune(r)
		}
	}
	result := strings.TrimSpace(cleaned.String())

	// Convert to lowercase and replace spaces with underscores
	result = strings.ToLower(result)
	result = strings.ReplaceAll(result, " ", "_")

	// Remove any double underscores
	for strings.Contains(result, "__") {
		result = strings.ReplaceAll(result, "__", "_")
	}

	// Trim leading/trailing underscores
	result = strings.Trim(result, "_")

	return result
}

// optionalFieldClient is the subset of *api.Client used by
// ensureOptionalProjectFields — kept minimal so init's create-if-missing
// helper is unit-testable with a mock.
type optionalFieldClient interface {
	FieldExists(projectID, name string) (bool, error)
	CreateProjectField(projectID, name, dataType string, singleSelectOptions []string) (*api.ProjectField, error)
}

// ensureOptionalProjectFields creates each field in defs on the project if it
// does not already exist. Failures emit a warning to errOut and never abort
// the loop — every field gets a chance to be created independently. Used by
// both init paths (--source-project and --project) so they have parity.
func ensureOptionalProjectFields(client optionalFieldClient, projectID string, defs []defaults.FieldDef, errOut io.Writer) {
	for _, optField := range defs {
		exists, err := client.FieldExists(projectID, optField.Name)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to check field %q: %v\n", optField.Name, err)
			continue
		}
		if exists {
			continue
		}
		if _, err := client.CreateProjectField(projectID, optField.Name, optField.Type, optField.Options); err != nil {
			_, _ = fmt.Fprintf(errOut, "Warning: failed to create field %q: %v\n", optField.Name, err)
		}
	}
}

// missingFieldHint is operator guidance appended to stderr when a required
// field is absent. It is deliberately not part of the returned error: both init
// paths returned byte-identical error strings before this validation was
// shared, and only runInitExistingProject printed the longer hint (#874).
const missingFieldHint = " — create it in the project settings before connecting"

// validateRequiredFields checks that every IDPF-required field exists on the
// project with the expected data type.
//
// Required options are not checked here: a missing Status value is added by
// reconcileInitStatus rather than rejected (#917).
//
// The failure is returned as an error plus an optional stderr-only hint.
// Callers that print to stderr append the hint; callers that route failures
// through rollback plumbing ignore it.
func validateRequiredFields(projectFields []api.ProjectField, required []defaults.FieldDef) (string, error) {
	for _, reqField := range required {
		field := findFieldByName(projectFields, reqField.Name)
		if field == nil {
			return missingFieldHint, fmt.Errorf("required field %q not found in project", reqField.Name)
		}

		if field.DataType != reqField.Type {
			return "", fmt.Errorf("field %q has type %s, expected %s", reqField.Name, field.DataType, reqField.Type)
		}
	}
	return "", nil
}

// statusOptionsUpdater is the API surface a Status reconcile mutates through.
type statusOptionsUpdater interface {
	UpdateProjectFieldOptions(fieldID string, options []api.FieldOptionUpdate) ([]api.FieldOption, error)
}

// reconcileInitStatus adds missing required Status values and fixes case-only
// name differences in place (#917). Existing colors and descriptions are left
// as found; recoloring is `gh pmu status --update`'s job.
//
// A Status field served from cached metadata is skipped with a warning: cached
// options carry no colors or descriptions and may be stale, and the update
// replaces the whole option list. An update failure is returned.
func reconcileInitStatus(client statusOptionsUpdater, projectFields []api.ProjectField, required []defaults.FieldDef, errOut io.Writer) error {
	var canonical []defaults.OptionDef
	for _, reqField := range required {
		if reqField.Name == "Status" {
			canonical = reqField.OptionDefs
		}
	}
	field := findFieldByName(projectFields, "Status")
	if len(canonical) == 0 || field == nil {
		return nil
	}

	if field.FromCache {
		_, _ = fmt.Fprintf(errOut, "Warning: skipping Status reconcile: live field data is unavailable (cached metadata in use); run 'gh pmu status --update' once GitHub recovers\n")
		return nil
	}

	plan, err := planStatusReconcile(field.Options, canonical, statusReconcileInit)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "Warning: skipping Status reconcile: %v\n", err)
		return nil
	}
	if !plan.Changed {
		return nil
	}

	if _, err := client.UpdateProjectFieldOptions(field.ID, plan.Options); err != nil {
		return fmt.Errorf("failed to add required Status values: %w", err)
	}
	for _, entry := range plan.Entries {
		switch {
		case entry.has(statusActionAdded):
			_, _ = fmt.Fprintf(errOut, "Status: added %q\n", entry.Name)
		case entry.has(statusActionRenamed):
			_, _ = fmt.Fprintf(errOut, "Status: renamed %q to %q\n", entry.Previous, entry.Name)
		}
	}
	return nil
}

// reconcileInitPriority adds missing default Priority values (P3, #955) to an
// existing project-level Priority field, add-only: existing options are sent
// unchanged with their IDs, so items keep their values, and nothing is renamed,
// recolored, reordered or removed. Works the same for org- and user-owned
// projects.
//
// Skipped with a warning when Priority is an organization issue field (its
// options are managed in organization settings), when the field is served from
// cached metadata, or when it was fetched without issue-field classification.
// Priority is optional, so every failure warns rather than failing init. The
// decision is made by reconcilePriorityOptions, which `config verify --fix`
// also calls and reports from (#958); this wrapper keeps init's warn-only
// output.
func reconcileInitPriority(client statusOptionsUpdater, projectFields []api.ProjectField, createIfMissing []defaults.FieldDef, errOut io.Writer) {
	res := reconcilePriorityOptions(client, projectFields, "Priority", createIfMissing)
	switch {
	case res.Skip != nil:
		_, _ = fmt.Fprintf(errOut, "Warning: skipping Priority reconcile: %s%s\n", res.Skip.Detail, res.Skip.retryHint("gh pmu init"))
	case res.Err != nil:
		_, _ = fmt.Fprintf(errOut, "Warning: failed to add default Priority values: %v\n", res.Err)
	default:
		for _, name := range res.Added {
			_, _ = fmt.Fprintf(errOut, "Priority: added %q\n", name)
		}
	}
}

// Reasons a Priority reconcile is skipped (#958). They are also the reason
// codes `config verify --fix --json` reports in skipped[].
const (
	prioritySkipOrgIssueField   = "org-issue-field"
	prioritySkipCachedMetadata  = "cached-metadata"
	prioritySkipUnclassified    = "unclassified"
	prioritySkipNotSingleSelect = "not-single-select"
	prioritySkipInvalidOptions  = "invalid-options"
)

// priorityReconcileSkip says why a Priority reconcile changed nothing.
type priorityReconcileSkip struct {
	Code   string
	Detail string
}

// retryHint returns the advice appended to a skip that clears once GitHub
// serves live, classified field data again; command names the command to
// re-run. Other skips need no retry and get none.
func (s *priorityReconcileSkip) retryHint(command string) string {
	if s.Code == prioritySkipCachedMetadata || s.Code == prioritySkipUnclassified {
		return fmt.Sprintf("; re-run '%s' once GitHub recovers", command)
	}
	return ""
}

// priorityReconcileResult is what reconcilePriorityOptions did. At most one of
// Skip and Err is set; Added lists the options added, in template order.
// Field is the live Priority field the reconcile read, nil when the project
// has none.
type priorityReconcileResult struct {
	Field *api.ProjectField
	Added []string
	Skip  *priorityReconcileSkip
	Err   error
}

// reconcilePriorityOptions is the add-only Priority reconcile behind
// reconcileInitPriority and `config verify --fix`. It never prints: init warns
// from the result, --fix reports it and fails on Err.
//
// fieldName is the board field that holds the Priority values: init passes
// "Priority", the field it creates; --fix passes fields.priority.field, the
// name missingDefaultOptions reports the gap against, so detection and repair
// address the same field. The default options are always those of the
// template's Priority field.
func reconcilePriorityOptions(client statusOptionsUpdater, projectFields []api.ProjectField, fieldName string, createIfMissing []defaults.FieldDef) priorityReconcileResult {
	var canonical []defaults.OptionDef
	for _, def := range createIfMissing {
		if def.Name == "Priority" {
			canonical = def.OptionDefs
		}
	}
	field := findFieldByName(projectFields, fieldName)
	res := priorityReconcileResult{Field: field}
	if len(canonical) == 0 || field == nil {
		return res
	}

	switch {
	case field.IssueField != nil:
		res.Skip = &priorityReconcileSkip{prioritySkipOrgIssueField, fmt.Sprintf("%s is an organization issue field; manage its options in the organization's settings", fieldName)}
	case field.FromCache:
		res.Skip = &priorityReconcileSkip{prioritySkipCachedMetadata, "live field data is unavailable (cached metadata in use)"}
	case field.Unclassified:
		res.Skip = &priorityReconcileSkip{prioritySkipUnclassified, "the field was fetched without organization issue field classification"}
	case field.DataType != "SINGLE_SELECT":
		res.Skip = &priorityReconcileSkip{prioritySkipNotSingleSelect, fmt.Sprintf("field has type %s, expected SINGLE_SELECT", field.DataType)}
	}
	if res.Skip != nil {
		return res
	}

	plan, err := planStatusReconcile(field.Options, canonical, statusReconcileAddOnly)
	if err != nil {
		res.Skip = &priorityReconcileSkip{prioritySkipInvalidOptions, err.Error()}
		return res
	}
	if !plan.Changed {
		return res
	}
	if _, err := client.UpdateProjectFieldOptions(field.ID, plan.Options); err != nil {
		res.Err = err
		return res
	}
	for _, entry := range plan.Entries {
		if entry.has(statusActionAdded) {
			res.Added = append(res.Added, entry.Name)
		}
	}
	return res
}

// findFieldByName searches for a field by name in a slice of ProjectFields.
// Returns nil if not found.
func findFieldByName(fields []api.ProjectField, name string) *api.ProjectField {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	return nil
}

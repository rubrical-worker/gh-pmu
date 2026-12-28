package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	"github.com/spf13/cobra"
)

type configVerifyOptions struct {
	dir         string
	remote      bool
	resolveView bool
	fix         bool
	json        bool
}

// configVerifyJSON is the object `config verify --json` writes to stdout, the
// contract idpf-praxis-dev consumes (#958). Fixed and Skipped are present —
// as arrays, possibly empty — only under --fix; CriticalCheckSkipped and
// Advisories are always arrays. CriticalDrift is true only for a difference a
// check found, so CriticalCheckSkipped names the references it could not
// compare (#1135).
type configVerifyJSON struct {
	Drifted              bool                    `json:"drifted"`
	CriticalDrift        bool                    `json:"criticalDrift"`
	CriticalCheckSkipped []string                `json:"criticalCheckSkipped"`
	Strict               bool                    `json:"strict"`
	Advisories           []defaultOptionAdvisory `json:"advisories"`
	Fixed                *[]configFixChange      `json:"fixed,omitempty"`
	Skipped              *[]configFixSkip        `json:"skipped,omitempty"`
}

// writeConfigVerifyJSON writes the --json report as one indented object.
func writeConfigVerifyJSON(w io.Writer, drifted, criticalDrift bool, criticalCheckSkipped []string, strict bool, advisories []defaultOptionAdvisory, fix *configFixReport) error {
	report := configVerifyJSON{
		Drifted:              drifted,
		CriticalDrift:        criticalDrift,
		CriticalCheckSkipped: criticalCheckSkipped,
		Strict:               strict,
		Advisories:           advisories,
	}
	if report.CriticalCheckSkipped == nil {
		report.CriticalCheckSkipped = []string{}
	}
	if report.Advisories == nil {
		report.Advisories = []defaultOptionAdvisory{}
	}
	if fix != nil {
		fixed, skipped := fix.Fixed, fix.Skipped
		if fixed == nil {
			fixed = []configFixChange{}
		}
		if skipped == nil {
			skipped = []configFixSkip{}
		}
		report.Fixed, report.Skipped = &fixed, &skipped
	}
	return writeJSON(w, report, "  ")
}

func newConfigCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Configuration management commands",
	}

	cmd.AddCommand(newConfigVerifyCommand())

	return cmd
}

func newConfigVerifyCommand() *cobra.Command {
	opts := &configVerifyOptions{}

	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify config integrity against git HEAD",
		Long: `Check .gh-pmu.json for unauthorized or accidental modifications.

Compares the local config against the last committed version (git HEAD)
and reports any differences. Optionally compares against origin/main.

In strict mode (configIntegrity: "strict" in .gh-pmu.json), returns
a non-zero exit code when drift is detected, or when the critical-field check
(project.owner, project.number, repositories[0]) could not run because a
config could not be parsed.

Verification is read-only and offline unless asked otherwise. It reports
default field options (such as Priority P3) missing from .gh-pmu.json as an
advisory that never changes the exit code.

Two flags write, and only when given:

  --resolve-view  resolves the Backlog board view number from the API and
                  writes it to project.view.
  --fix           adds missing default field options to the project board
                  (add-only: existing options keep their IDs, so items keep
                  their values), then writes the new aliases and refreshed
                  field metadata to .gh-pmu.json. An API failure exits
                  non-zero. Both run before the comparison, so the rewritten
                  file shows as drift until it is committed.

--json writes one JSON object to stdout — drifted, criticalDrift,
criticalCheckSkipped[], strict and advisories[], plus fixed[] and skipped[]
under --fix — and moves the human report to stderr. Exit codes are the same as
without it. criticalDrift is true only when a check ran and found a differing
critical field. criticalCheckSkipped[] names each reference (HEAD, origin/main)
whose check could not run because a config could not be parsed; it is empty
when every attempted check ran. A config that could not be read is not listed.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigVerify(cmd, opts)
		},
	}

	cmd.Flags().StringVar(&opts.dir, "dir", "", "Directory to search for config (default: current directory)")
	cmd.Flags().BoolVar(&opts.remote, "remote", false, "Also compare against origin/main")
	cmd.Flags().BoolVar(&opts.resolveView, "resolve-view", false, "Re-resolve project.view even when it is already set")
	cmd.Flags().BoolVar(&opts.fix, "fix", false, "Add missing default field options to the board and refresh .gh-pmu.json")
	cmd.Flags().BoolVar(&opts.json, "json", false, "Write the result to stdout as one JSON object (the human report goes to stderr)")

	return cmd
}

func runConfigVerify(cmd *cobra.Command, opts *configVerifyOptions) error {
	return runConfigVerifyWithDeps(cmd, opts, func() (backlogViewResolver, error) {
		client, err := api.NewClient()
		if err != nil {
			return nil, err
		}
		return client, nil
	}, newConfigFixClient)
}

// runConfigVerifyWithDeps is runConfigVerify with the clients newResolver
// builds for --resolve-view and newFixClient for --fix. Neither is called
// without its flag.
func runConfigVerifyWithDeps(cmd *cobra.Command, opts *configVerifyOptions, newResolver func() (backlogViewResolver, error), newFixClient func() (configFixClient, error)) error {
	dir := opts.dir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("failed to get working directory: %w", err)
		}
	}

	configPath, err := config.FindConfigFile(dir)
	if err != nil {
		return fmt.Errorf("no config file found: %w", err)
	}

	configDir := filepath.Dir(configPath)
	configName := filepath.Base(configPath)
	// The report and the alerts quote .gh-pmu.json, git and API values and carry
	// no control sequences of their own. The JSON object is written to the
	// unwrapped writer, so it keeps its bytes.
	errOut := controlStripper{cmd.ErrOrStderr()}
	// Under --json, stdout carries the one JSON object and nothing else, so the
	// human report moves to stderr beside the boxed alerts.
	out := controlStripper{cmd.OutOrStdout()}
	if opts.json {
		out = errOut
	}

	// project.view resolution is opt-in. Plain `config verify` stays read-only,
	// as its name and help text promise — a verification run that rewrites the
	// thing it verifies is a surprise, and it would need network and auth for a
	// command that otherwise needs neither.
	//
	// When it does run, it runs before the local file is read: the comparison
	// below hashes whatever is on disk at that moment, so resolving afterwards
	// would make this run report the write it just performed.
	if opts.resolveView {
		cfg, cfgErr := config.Load(configPath)
		if cfgErr != nil {
			return fmt.Errorf("cannot resolve project.view: %w", cfgErr)
		}
		client, clientErr := newResolver()
		if clientErr != nil {
			// Explicitly asked for, so say why it did not happen — but do not
			// fail the verification the user also asked for.
			_, _ = fmt.Fprintf(out, "Warning: could not resolve project.view: %v\n", clientErr)
		} else if err := resolveAndPersistView(cfg, configPath, client, out, true); err != nil {
			return err
		}
	}

	// --fix follows the same write model (#958): explicit, network, and before
	// the local file is read, so the comparison below sees the repaired file.
	// Unlike --resolve-view it fails loud: a repair the user asked for that
	// did not happen must not exit 0.
	var fixReport *configFixReport
	if opts.fix {
		cfg, cfgErr := config.Load(configPath)
		if cfgErr != nil {
			return fmt.Errorf("config verify --fix: %w", cfgErr)
		}
		client, clientErr := newFixClient()
		if clientErr != nil {
			return fmt.Errorf("config verify --fix: %w", clientErr)
		}
		if fixReport, err = runConfigFix(cfg, configPath, client, out); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out)
	}

	// Read local config
	localContent, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("failed to read local config: %w", err)
	}

	// Read committed config via git show (cwd-relative pathspec — correct in a
	// monorepo subdirectory, not just at the repo root)
	committedContent, committedErr := gitShowFile(configDir, configPathspec("HEAD", configName))
	if committedErr != nil {
		// git's reason is on stderr; the error alone says only "exit status 128"
		// (#1059) — the same rendering the startup integrity warning uses.
		_, _ = fmt.Fprintf(out, "Warning: could not read committed config: %s\n", readFailureReason(committedErr))
		committedContent = nil
	}

	// Compare local vs HEAD
	result, err := integrity.CompareContent(localContent, committedContent)
	if err != nil {
		return fmt.Errorf("comparison failed: %w", err)
	}

	// Checksum comparison — surface I/O errors to stderr rather than
	// silently discarding them. LoadChecksum already returns ("", nil) when
	// no checksum file is present, so this only fires for real failures.
	currentChecksum, err := integrity.ComputeChecksum(configPath)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "Warning: could not compute checksum: %v\n", err)
	}
	storedChecksum, err := integrity.LoadChecksum(configDir)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "Warning: could not read stored checksum: %v\n", err)
	}

	_, _ = fmt.Fprintf(out, "Config: %s\n", configPath)
	_, _ = fmt.Fprintf(out, "SHA-256: %s\n", currentChecksum)

	if storedChecksum != "" {
		if currentChecksum == storedChecksum {
			_, _ = fmt.Fprintf(out, "Checksum: matches stored value\n")
		} else {
			_, _ = fmt.Fprintf(out, "Checksum: MISMATCH (stored: %s)\n", storedChecksum)
		}
	}

	if !result.Drifted {
		_, _ = fmt.Fprintf(out, "\nNo drift detected — local config matches HEAD.\n")
	} else {
		_, _ = fmt.Fprintf(out, "\nDrift detected — local config differs from HEAD:\n")
		_, _ = fmt.Fprintf(out, "  Changed:\n")
		for _, change := range result.Changes {
			_, _ = fmt.Fprintf(out, "    • %s\n", change)
		}
		if len(result.Unchanged) > 0 {
			_, _ = fmt.Fprintf(out, "  Unchanged:\n")
			for _, section := range result.Unchanged {
				_, _ = fmt.Fprintf(out, "    - %s\n", section)
			}
		}
	}

	// Critical field check against each reference git read, an empty file
	// included, so an unusable version is reported. skippedChecks names the
	// references whose check could not run. A reference git could not read gets
	// its own warning and is not listed (#1135).
	var hasCriticalDrift bool
	var skippedChecks []string
	restorePath := pathFromDir(dir, configPath)
	checkReference := func(reference string, content []byte) {
		differs, ran := checkCriticalFields(errOut, reference, restorePath, localContent, content)
		hasCriticalDrift = hasCriticalDrift || differs
		if !ran {
			skippedChecks = append(skippedChecks, reference)
		}
	}
	if committedErr == nil {
		checkReference("HEAD", committedContent)
	}

	// Remote comparison
	if opts.remote {
		remoteContent, err := gitShowFile(configDir, configPathspec("origin/main", configName))
		if err != nil {
			_, _ = fmt.Fprintf(out, "\nRemote: could not read origin/main config: %s\n", readFailureReason(err))
		} else {
			remoteResult, err := integrity.CompareContent(localContent, remoteContent)
			if err == nil {
				if !remoteResult.Drifted {
					_, _ = fmt.Fprintf(out, "\nRemote: local config matches origin/main.\n")
				} else {
					_, _ = fmt.Fprintf(out, "\nRemote: local config differs from origin/main:\n")
					_, _ = fmt.Fprintf(out, "  Changed:\n")
					for _, change := range remoteResult.Changes {
						_, _ = fmt.Fprintf(out, "    • %s\n", change)
					}
					if len(remoteResult.Unchanged) > 0 {
						_, _ = fmt.Fprintf(out, "  Unchanged:\n")
						for _, section := range remoteResult.Unchanged {
							_, _ = fmt.Fprintf(out, "    - %s\n", section)
						}
					}
				}

				// Critical field check against remote
				checkReference("origin/main", remoteContent)
			}
		}
	}

	// Required Status values (#917). Read from the local config only, so verify
	// stays offline and needs no auth. Advisory: never affects the exit code,
	// including in strict mode.
	if missing := missingRequiredStatusValues(localContent); len(missing) > 0 {
		writeMissingStatusAlert(errOut, missing)
	}

	// Default field options (#958), the same kind of offline advisory: it
	// names the remedy and never affects the exit code, strict mode included.
	advisories := missingDefaultOptions(localContent)
	if len(advisories) > 0 {
		writeMissingDefaultOptionsAlert(errOut, advisories)
	}

	// Last line, so it is not lost above the report: the repair is drift
	// until it is committed.
	if fixReport != nil && fixReport.ConfigChanged {
		_, _ = fmt.Fprintf(out, "\n.gh-pmu.json changed: the repair must be committed (until then config verify reports it as drift).\n")
	}

	strict := isStrictModeEither(localContent, committedContent)
	if opts.json {
		if err := writeConfigVerifyJSON(cmd.OutOrStdout(), result.Drifted, hasCriticalDrift, skippedChecks, strict, advisories, fixReport); err != nil {
			return err
		}
	}

	// Strict mode check — decided from HEAD-or-local so removing the strict key
	// locally cannot disable enforcement while HEAD still declares it. A check
	// that could not run fails too: the identity fields were not verified.
	if strict && len(skippedChecks) > 0 {
		return fmt.Errorf("config integrity check failed (strict mode): the critical-field check could not run against %s — repair the config that cannot be parsed", strings.Join(skippedChecks, " and "))
	}
	if (result.Drifted || hasCriticalDrift) && strict {
		return fmt.Errorf("config integrity check failed (strict mode) — resolve drift before continuing")
	}

	return nil
}

// configFixClient is the API surface `config verify --fix` uses (#958).
type configFixClient interface {
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	UpdateProjectFieldOptions(fieldID string, options []api.FieldOptionUpdate) ([]api.FieldOption, error)
}

// newConfigFixClient builds the --fix client. Only --fix calls it, so a plain
// verify stays offline and unauthenticated; tests replace it with a fake.
var newConfigFixClient = func() (configFixClient, error) {
	client, err := api.NewClient()
	if err != nil {
		return nil, err
	}
	return client, nil
}

// configFixChange is one change `config verify --fix` made; also the shape of
// a fixed[] entry in `config verify --json`.
type configFixChange struct {
	Field  string `json:"field"`
	Action string `json:"action"` // added-option, added-alias or refreshed-metadata
	Value  string `json:"value,omitempty"`
}

// configFixSkip is a repair --fix could not make, with its reason; also the
// shape of a skipped[] entry in `config verify --json`.
type configFixSkip struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// configFixReport is what one --fix run did. ConfigChanged is true when
// .gh-pmu.json was rewritten.
type configFixReport struct {
	Fixed         []configFixChange
	Skipped       []configFixSkip
	ConfigChanged bool
}

// Actions reported in fixed[].
const (
	fixActionAddedOption       = "added-option"
	fixActionAddedAlias        = "added-alias"
	fixActionRefreshedMetadata = "refreshed-metadata"
)

// fixSkipAliasTaken is the skipped[] reason for a board option --fix could not
// alias because the alias optionNameToAlias derives for it already maps to
// another value. Aliases are never repointed, so the user adds one by hand.
const fixSkipAliasTaken = "alias-taken"

// runConfigFix adds missing default Priority options to the board field
// fields.priority maps to (priorityFieldName) and brings .gh-pmu.json's
// Priority aliases and cached metadata in line with the board (#958). Every API failure is returned: --fix was asked for explicitly,
// so a repair that did not happen must not look like one that did. A field
// --fix cannot repair (an org issue field, cached or unclassified field data)
// is reported in Skipped and is not an error; the config is then left as is.
//
// The config is rewritten only when an alias or the cached metadata actually
// differs, so a second run on a repaired project sends nothing and writes
// nothing.
func runConfigFix(cfg *config.Config, configPath string, client configFixClient, w io.Writer) (*configFixReport, error) {
	report := &configFixReport{}
	defs, err := defaults.Load()
	if err != nil {
		return nil, fmt.Errorf("config verify --fix: failed to load embedded defaults: %w", err)
	}
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return nil, fmt.Errorf("config verify --fix: could not fetch project %s/%d: %w", cfg.Project.Owner, cfg.Project.Number, err)
	}
	fields, err := client.GetProjectFields(project.ID)
	if err != nil {
		return nil, fmt.Errorf("config verify --fix: could not fetch project fields: %w", err)
	}

	// The board field is the one fields.priority maps to, as in
	// missingDefaultOptions, so --fix repairs the field the advisory names.
	fieldName := priorityFieldName(cfg)
	res := reconcilePriorityOptions(client, fields, fieldName, defs.Fields.CreateIfMissing)
	if res.Err != nil {
		return nil, fmt.Errorf("config verify --fix: failed to add default %s values: %w", fieldName, res.Err)
	}
	if res.Skip != nil {
		report.Skipped = append(report.Skipped, configFixSkip{Field: fieldName, Reason: res.Skip.Code, Detail: res.Skip.Detail})
		_, _ = fmt.Fprintf(w, "%s: skipped — %s%s\n", fieldName, res.Skip.Detail, res.Skip.retryHint("gh pmu config verify --fix"))
		return report, nil
	}
	if res.Field == nil {
		// No Priority field on the board: init creates it with every default.
		_, _ = fmt.Fprintf(w, "Nothing to fix: project has no %s field (run 'gh pmu init' to create it).\n", fieldName)
		return report, nil
	}

	field := res.Field
	for _, name := range res.Added {
		report.Fixed = append(report.Fixed, configFixChange{Field: field.Name, Action: fixActionAddedOption, Value: name})
		_, _ = fmt.Fprintf(w, "%s: added %q\n", field.Name, name)
	}
	if len(res.Added) > 0 {
		// Re-read the board, as init's refetch does, so the cached metadata
		// carries the IDs GitHub assigned to the new options.
		refetched, err := client.GetProjectFields(project.ID)
		if err != nil {
			return nil, fmt.Errorf("config verify --fix: options were added to the board but its fields could not be re-fetched, so .gh-pmu.json was not updated (re-run 'gh pmu config verify --fix'): %w", err)
		}
		if field = findFieldByName(refetched, fieldName); field == nil {
			return nil, fmt.Errorf("config verify --fix: options were added to the board but the re-fetched project has no %s field, so .gh-pmu.json was not updated", fieldName)
		}
	}

	changes, aliasSkips := refreshFieldConfig(cfg, "priority", field, defaultPriorityOptionNames(defs.Fields.CreateIfMissing))
	for _, c := range changes {
		if c.Action == fixActionAddedAlias {
			_, _ = fmt.Fprintf(w, "%s: added alias %s\n", c.Field, c.Value)
		} else {
			_, _ = fmt.Fprintf(w, "%s: refreshed cached field metadata\n", c.Field)
		}
	}
	report.Fixed = append(report.Fixed, changes...)
	for _, s := range aliasSkips {
		report.Skipped = append(report.Skipped, s.skip)
		_, _ = fmt.Fprintf(w, "%s: skipped — %s; add an alias for %s to fields.priority.values by hand\n", s.skip.Field, s.skip.Detail, s.option)
	}

	if len(changes) > 0 {
		written, err := persistLoadedConfig(cfg, configPath, w)
		if !written {
			return nil, fmt.Errorf("config verify --fix: failed to write .gh-pmu.json: %w", err)
		}
		if err != nil {
			return nil, fmt.Errorf("config verify --fix: .gh-pmu.json was written but its checksum could not be updated: %w", err)
		}
		report.ConfigChanged = true
	}
	if len(report.Fixed) == 0 && len(report.Skipped) == 0 {
		_, _ = fmt.Fprintf(w, "Nothing to fix: default field options are on the board and in .gh-pmu.json.\n")
	}
	return report, nil
}

// defaultPriorityOptionNames is the template's default Priority options
// (create_if_missing), in template order: the one set missingDefaultOptions
// detects against and refreshFieldConfig aliases, so detection and repair
// cover the same options (#1023).
func defaultPriorityOptionNames(createIfMissing []defaults.FieldDef) []string {
	var names []string
	for _, def := range createIfMissing {
		if def.Name == "Priority" {
			names = append(names, def.Options...)
		}
	}
	return names
}

// priorityFieldName is the board field fields.priority maps to, "Priority"
// when the config names none. missingDefaultOptions resolves it the same way.
func priorityFieldName(cfg *config.Config) string {
	if name := cfg.Fields["priority"].Field; name != "" {
		return name
	}
	return "Priority"
}

// refreshFieldConfig brings the alias map fields[key] and the cached metadata
// for field in line with the field's options on the board, and returns what it
// changed. Only the options named in defaultOptions (matched
// case-insensitively) are aliased: they are the options missingDefaultOptions
// reports, and a board option outside them may be unaliased on purpose, so it
// is neither aliased nor reported as a skip (#1023). The cached metadata still
// carries every board option. Aliases are added, never removed or repointed:
// an existing alias may be deliberate. Aliases are derived with optionNameToAlias, as init's
// buildFieldMappingsFromMetadata derives them, and the metadata entry with
// configFieldMetadata, which carries init's field classification.
//
// An option whose derived alias already maps to another value is not aliased;
// it is returned as an alias-taken skip, so --fix reports it rather than
// claiming there is nothing to fix while the advisory still names the option.
func refreshFieldConfig(cfg *config.Config, key string, field *api.ProjectField, defaultOptions []string) ([]configFixChange, []aliasTakenSkip) {
	var changes []configFixChange
	var skips []aliasTakenSkip
	if cfg.Fields == nil {
		cfg.Fields = map[string]config.Field{}
	}
	mapping := cfg.Fields[key]
	if mapping.Field == "" {
		mapping.Field = field.Name
	}
	if mapping.Values == nil {
		mapping.Values = map[string]string{}
	}
	present := map[string]bool{}
	for _, value := range mapping.Values {
		present[strings.ToLower(value)] = true
	}
	isDefault := map[string]bool{}
	for _, name := range defaultOptions {
		isDefault[strings.ToLower(name)] = true
	}
	for _, opt := range field.Options {
		alias := optionNameToAlias(opt.Name)
		if !isDefault[strings.ToLower(opt.Name)] || present[strings.ToLower(opt.Name)] || alias == "" {
			continue
		}
		if current, taken := mapping.Values[alias]; taken {
			skips = append(skips, aliasTakenSkip{option: opt.Name, skip: configFixSkip{
				Field:  field.Name,
				Reason: fixSkipAliasTaken,
				Detail: fmt.Sprintf("alias %q already maps to %q, so %s was not aliased", alias, current, opt.Name),
			}})
			continue
		}
		mapping.Values[alias] = opt.Name
		present[strings.ToLower(opt.Name)] = true
		changes = append(changes, configFixChange{Field: field.Name, Action: fixActionAddedAlias, Value: fmt.Sprintf("%s: %s", alias, opt.Name)})
	}
	cfg.Fields[key] = mapping

	fresh := configFieldMetadata(*field, field.Options)
	if !cachedFieldMetadataEqual(cfg, fresh) {
		cfg.AddFieldMetadata(fresh)
		changes = append(changes, configFixChange{Field: field.Name, Action: fixActionRefreshedMetadata})
	}
	return changes, skips
}

// aliasTakenSkip is an option refreshFieldConfig could not alias, with the
// skipped[] entry that reports it.
type aliasTakenSkip struct {
	option string
	skip   configFixSkip
}

// cachedFieldMetadataEqual reports whether cfg already caches fresh exactly,
// comparing the modeled keys only.
func cachedFieldMetadataEqual(cfg *config.Config, fresh config.FieldMetadata) bool {
	if cfg.Metadata == nil {
		return false
	}
	for _, f := range cfg.Metadata.Fields {
		if f.Name != fresh.Name {
			continue
		}
		if f.ID != fresh.ID || f.DataType != fresh.DataType || f.Kind != fresh.Kind ||
			f.IssueFieldID != fresh.IssueFieldID || f.IssueFieldDataType != fresh.IssueFieldDataType ||
			len(f.Options) != len(fresh.Options) {
			return false
		}
		for i := range f.Options {
			if f.Options[i] != fresh.Options[i] {
				return false
			}
		}
		return true
	}
	return false
}

// backlogViewResolver is the slice of the API client that view resolution
// needs. Narrowing it to one method keeps the resolve logic testable without a
// network client or a gh auth token.
type backlogViewResolver interface {
	ResolveBacklogViewNumber(owner string, number int) (int, bool, error)
}

// resolveAndPersistView fills in project.view and writes it to configPath.
//
// This is the single explicit resolve site, deliberately not a side effect of
// config.LoadFromDirectory. The config is read up to four times per invocation
// (refreshConfigVersion, checkAcceptance, runIntegrityCheck, then the subcommand's
// own load), so a hook on load would fire a network call and a file write
// several times for one command.
//
// Three outcomes, kept apart:
//
//   - a view is found      -> written, checksum refreshed
//   - the board has none   -> reported, nothing written, never defaulted to 1
//   - resolution failed    -> warned, nothing written, and NOT an error
//
// The last one matters: making a resolve failure fatal would turn config verify
// into a command that cannot run offline or unauthenticated, which is a worse
// outcome than an unresolved cache field.
//
// force re-resolves a value that is already present. Without it an existing
// value is left alone, because a number already in the config is the user's —
// possibly hand-corrected — and silently overwriting it would discard that.
func resolveAndPersistView(cfg *config.Config, configPath string, resolver backlogViewResolver, w io.Writer, force bool) error {
	if cfg.HasResolvedView() && !force {
		return nil
	}

	number, found, err := resolver.ResolveBacklogViewNumber(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		_, _ = fmt.Fprintf(w, "Warning: could not resolve the Backlog board view: %v\n", err)
		return nil
	}
	if !found {
		_, _ = fmt.Fprintf(w, "Note: project %s/%d has no Backlog board view — project.view left unset.\n",
			cfg.Project.Owner, cfg.Project.Number)
		return nil
	}

	cfg.Project.View = number
	if written, err := persistLoadedConfig(cfg, configPath, w); err != nil {
		if !written {
			return fmt.Errorf("failed to persist project.view: %w", err)
		}
		return fmt.Errorf("project.view was written but its checksum could not be updated: %w", err)
	}

	_, _ = fmt.Fprintf(w, "Resolved project.view = %d (Backlog board view).\n", number)
	return nil
}

// persistLoadedConfig writes cfg to configPath and refreshes the stored
// checksum: the one write path of `config verify`, shared by --resolve-view
// and --fix. cfg must be the Config loaded from configPath, so Save writes back
// the keys it does not model (#910). written reports whether the file was
// saved; a non-nil err with written false is the save failing, with written
// true the checksum update. A failed save leaves the checksum untouched:
// recording a checksum for a file that was not written would describe a state
// that does not exist on disk. A checksum that already mismatched the config
// before the save is left as it was, with a warning to w, so the write does
// not hide the mismatch config verify reports (#1060).
func persistLoadedConfig(cfg *config.Config, configPath string, w io.Writer) (written bool, err error) {
	configDir := filepath.Dir(configPath)
	checksumState := preStampChecksumState(configDir)
	if err := cfg.Save(configDir); err != nil {
		return false, err
	}
	return true, syncChecksumAfterWrite(configDir, checksumState, "config verify's write", w)
}

// criticalFieldChange represents a change to a critical config field.
type criticalFieldChange struct {
	Field    string
	OldValue string
	NewValue string
}

// pathFromDir names path as a command run in dir reaches it, with forward
// slashes, which every shell takes. The config is in dir or above it, so the
// result is its name behind zero or more "../".
func pathFromDir(dir, path string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(abs, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(rel)
}

// checkCriticalFields compares the identity fields of local with content, the
// config at the git ref reference. It writes the critical-change alert when one
// differs, or a warning when the comparison could not run. restorePath is the
// config file as the advised restore command names it. differs reports whether
// a field differs; ran is false when nothing was compared.
func checkCriticalFields(w io.Writer, reference, restorePath string, local, content []byte) (differs, ran bool) {
	changes, err := compareCriticalFields(local, content)
	if err != nil {
		_, _ = fmt.Fprintf(w, "Warning: critical-field check against %s could not run: %v\n", reference, err)
		return false, false
	}
	if len(changes) == 0 {
		return false, true
	}
	writeCriticalAlert(w, reference, changes, restorePath)
	return true, true
}

// compareCriticalFields compares identity fields between local and reference
// configs. It returns no changes when no critical field differs, and an error
// when either config cannot be parsed, so nothing was compared.
func compareCriticalFields(local, reference []byte) ([]criticalFieldChange, error) {
	type configShape struct {
		Project struct {
			Owner  string `json:"owner"`
			Number int    `json:"number"`
		} `json:"project"`
		Repositories []string `json:"repositories"`
	}

	var localCfg, refCfg configShape
	if err := json.Unmarshal(reference, &refCfg); err != nil {
		return nil, fmt.Errorf("the reference config cannot be parsed: %w", err)
	}
	if err := json.Unmarshal(local, &localCfg); err != nil {
		return nil, fmt.Errorf("the local config cannot be parsed: %w", err)
	}

	var changes []criticalFieldChange

	if localCfg.Project.Owner != refCfg.Project.Owner {
		changes = append(changes, criticalFieldChange{
			Field:    "project.owner",
			OldValue: refCfg.Project.Owner,
			NewValue: localCfg.Project.Owner,
		})
	}
	if localCfg.Project.Number != refCfg.Project.Number {
		changes = append(changes, criticalFieldChange{
			Field:    "project.number",
			OldValue: fmt.Sprintf("%d", refCfg.Project.Number),
			NewValue: fmt.Sprintf("%d", localCfg.Project.Number),
		})
	}

	localRepo := ""
	if len(localCfg.Repositories) > 0 {
		localRepo = localCfg.Repositories[0]
	}
	refRepo := ""
	if len(refCfg.Repositories) > 0 {
		refRepo = refCfg.Repositories[0]
	}
	if localRepo != refRepo {
		changes = append(changes, criticalFieldChange{
			Field:    "repositories[0]",
			OldValue: refRepo,
			NewValue: localRepo,
		})
	}

	return changes, nil
}

// missingRequiredStatusValues returns the required Status values from the
// embedded defaults that have no case-insensitive match among the config's
// fields.status.values, in template order. Unparseable content reports nothing:
// verify's drift checks already cover a broken file.
func missingRequiredStatusValues(content []byte) []string {
	var cfg struct {
		Fields map[string]struct {
			Values map[string]string `json:"values"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil {
		return nil
	}
	defs, err := defaults.Load()
	if err != nil {
		return nil
	}

	present := map[string]bool{}
	for _, value := range cfg.Fields["status"].Values {
		present[strings.ToLower(value)] = true
	}

	var missing []string
	for _, f := range defs.Fields.Required {
		if f.Name != "Status" {
			continue
		}
		for _, name := range f.Options {
			if !present[strings.ToLower(name)] {
				missing = append(missing, name)
			}
		}
	}
	return missing
}

// Advisory ids and remedies for missing default field options (#958).
const (
	advisoryMissingDefaultOption = "missing-default-option"
	remedyConfigVerifyFix        = "gh pmu config verify --fix"
	remedyOrgSettings            = "manage the field's options in the organization settings"
)

// defaultOptionAdvisory reports default options a field's aliases lack. It is
// also the shape of one advisories[] entry in `config verify --json`.
type defaultOptionAdvisory struct {
	ID         string   `json:"id"`
	Field      string   `json:"field"`
	Missing    []string `json:"missing"`
	Repairable bool     `json:"repairable"`
	Remedy     string   `json:"remedy"`
}

// missingDefaultOptions reports each default Priority option (embedded
// create_if_missing) with no case-insensitive match among the config's
// fields.priority.values, in template order. It reads the config's contents
// only, so it needs no network and fires on every run until the config is
// repaired — unlike a version-based trigger, which RefreshVersion consumes on
// the first command after an upgrade.
//
// A config with no fields.priority mapping reports nothing: init creates the
// field. When the cached Priority metadata has kind ISSUE_FIELD the advisory
// is not repairable: an organization issue field's options are managed in
// organization settings, not through the project field. Unparseable content
// reports nothing; verify's drift checks already cover a broken file.
func missingDefaultOptions(content []byte) []defaultOptionAdvisory {
	var cfg struct {
		Fields map[string]struct {
			Field  string            `json:"field"`
			Values map[string]string `json:"values"`
		} `json:"fields"`
		Metadata struct {
			Fields []struct {
				Name string `json:"name"`
				Kind string `json:"kind"`
			} `json:"fields"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil {
		return nil
	}
	mapping, ok := cfg.Fields["priority"]
	if !ok {
		return nil
	}
	defs, err := defaults.Load()
	if err != nil {
		return nil
	}

	fieldName := mapping.Field
	if fieldName == "" {
		fieldName = "Priority"
	}
	present := map[string]bool{}
	for _, value := range mapping.Values {
		present[strings.ToLower(value)] = true
	}

	// An option whose derived alias already maps to another value is one
	// --fix cannot alias (refreshFieldConfig never repoints an alias), so it
	// is reported apart, with the manual edit as its remedy.
	var missing, aliasTaken []string
	for _, name := range defaultPriorityOptionNames(defs.Fields.CreateIfMissing) {
		if present[strings.ToLower(name)] {
			continue
		}
		if _, taken := mapping.Values[optionNameToAlias(name)]; taken {
			aliasTaken = append(aliasTaken, name)
		} else {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 && len(aliasTaken) == 0 {
		return nil
	}

	for _, f := range cfg.Metadata.Fields {
		if strings.EqualFold(f.Name, fieldName) && f.Kind == api.FieldKindIssueField {
			return []defaultOptionAdvisory{{
				ID:      advisoryMissingDefaultOption,
				Field:   fieldName,
				Missing: append(missing, aliasTaken...),
				Remedy:  remedyOrgSettings,
			}}
		}
	}

	var advisories []defaultOptionAdvisory
	if len(missing) > 0 {
		advisories = append(advisories, defaultOptionAdvisory{
			ID:         advisoryMissingDefaultOption,
			Field:      fieldName,
			Missing:    missing,
			Repairable: true,
			Remedy:     remedyConfigVerifyFix,
		})
	}
	if len(aliasTaken) > 0 {
		advisories = append(advisories, defaultOptionAdvisory{
			ID:      advisoryMissingDefaultOption,
			Field:   fieldName,
			Missing: aliasTaken,
			Remedy:  remedyManualAlias(aliasTaken),
		})
	}
	return advisories
}

// remedyManualAlias is the remedy for default options whose derived alias is
// taken: --fix cannot alias them, so the user adds an alias by hand.
func remedyManualAlias(options []string) string {
	return fmt.Sprintf("add an alias for %s to fields.priority.values by hand (the derived alias is taken)", strings.Join(options, ", "))
}

// alertWidth is the length of the rules of config verify's boxed alerts. A row
// holds alertWidth+2 columns between its sides.
const alertWidth = 63

// alertContinuation indents the further rows of a wrapped alert row, deeper
// than any row starts, so the rest of a long value cannot pass as a row of its
// own.
const alertContinuation = "        "

// maxAlertRowBytes ends a row of characters that take no columns, which would
// otherwise never fill one and be measured again for each one added.
const maxAlertRowBytes = 1024

// alertEscaper shows newline and tab as \n and \t.
var alertEscaper = strings.NewReplacer("\n", `\n`, "\t", `\t`)

// writeAlertRow writes text as one row of an alert box, or as several when it
// is too wide for one. Values in text come from .gh-pmu.json: newline and tab
// are shown escaped, so a value cannot add a line of its own, and other control
// characters are removed. Width is measured in terminal columns, and one column
// stays free before the right side.
func writeAlertRow(w io.Writer, text string) {
	// Escaped and stripped before measuring, so the box keeps its right edge.
	text = alertEscaper.Replace(stripControlChars(text))
	writeLine := func(line string) {
		_, _ = fmt.Fprintf(w, "│%s%s│\n", line, strings.Repeat(" ", alertWidth+2-lipgloss.Width(line)))
	}
	line := ""
	for _, r := range text {
		if len(line) >= maxAlertRowBytes || lipgloss.Width(line+string(r)) > alertWidth+1 {
			writeLine(line)
			line = alertContinuation
		}
		line += string(r)
	}
	writeLine(line)
}

// writeMissingDefaultOptionsAlert writes a boxed advisory naming each missing
// default option and its remedy. Same box as writeMissingStatusAlert.
func writeMissingDefaultOptionsAlert(w io.Writer, advisories []defaultOptionAdvisory) {
	border := strings.Repeat("─", alertWidth)
	row := func(text string) { writeAlertRow(w, text) }

	_, _ = fmt.Fprintf(w, "\n┌─%s─┐\n", border)
	row("  ⚠ DEFAULT FIELD OPTIONS MISSING")
	_, _ = fmt.Fprintf(w, "├─%s─┤\n", border)
	row("")
	row("  .gh-pmu.json has no alias for these default options:")
	row("")
	for _, a := range advisories {
		row(fmt.Sprintf("    • %s: %s", a.Field, strings.Join(a.Missing, ", ")))
	}
	row("")
	for _, a := range advisories {
		if a.Repairable {
			row("  Add them to the project board and refresh the aliases with:")
			row("    " + remedyConfigVerifyFix)
		} else if a.Remedy != remedyOrgSettings {
			row(fmt.Sprintf("  The alias derived for %s is taken, so --fix", strings.Join(a.Missing, ", ")))
			row("  cannot add one; add an alias for it to")
			row("  fields.priority.values by hand.")
		} else {
			row(fmt.Sprintf("  %s is an organization issue field: its options are", a.Field))
			row("  managed in organization settings, not by gh pmu.")
		}
	}
	row("")
	_, _ = fmt.Fprintf(w, "└─%s─┘\n", border)
}

// writeMissingStatusAlert writes a boxed warning naming each missing required
// Status value and the command that adds them. Same box as writeCriticalAlert.
func writeMissingStatusAlert(w io.Writer, missing []string) {
	border := strings.Repeat("─", alertWidth)
	row := func(text string) { writeAlertRow(w, text) }

	_, _ = fmt.Fprintf(w, "\n┌─%s─┐\n", border)
	row("  ⚠ REQUIRED STATUS VALUES MISSING")
	_, _ = fmt.Fprintf(w, "├─%s─┤\n", border)
	row("")
	row("  .gh-pmu.json has no Status alias for these required values:")
	row("")
	for _, name := range missing {
		row("    • " + name)
	}
	row("")
	row("  Add them to the project board and refresh the aliases with:")
	row("    gh pmu status --update")
	row("")
	_, _ = fmt.Fprintf(w, "└─%s─┘\n", border)
}

// writeCriticalAlert writes a boxed warning to the given writer for critical
// field changes. reference is the git ref the local config was compared with:
// the alert names it and advises restoring the file from it. restorePath names
// that file in the advised command; without one it is .gh-pmu.json. A command
// too long for one row is written whole below the box, where it can be copied.
func writeCriticalAlert(w io.Writer, reference string, changes []criticalFieldChange, restorePath ...string) {
	path := config.ConfigFileName
	if len(restorePath) > 0 {
		path = restorePath[0]
	}
	restore := fmt.Sprintf("    git checkout %s -- %s", reference, path)
	fits := lipgloss.Width(restore) <= alertWidth+1
	border := strings.Repeat("─", alertWidth)
	row := func(text string) { writeAlertRow(w, text) }

	_, _ = fmt.Fprintf(w, "\n┌─%s─┐\n", border)
	row("  ⚠ CRITICAL CONFIG CHANGE DETECTED")
	_, _ = fmt.Fprintf(w, "├─%s─┤\n", border)
	row("")
	row(fmt.Sprintf("  The following identity fields differ from %s:", reference))
	row("")
	for _, c := range changes {
		row(fmt.Sprintf("    %s:  %s  →  %s", c.Field, c.OldValue, c.NewValue))
	}
	row("")
	row("  All gh pmu commands target the local values, right of the →.")
	row("  If this is unintentional, restore with:")
	if fits {
		row(restore)
	} else {
		row("    the command below this box")
	}
	row("")
	_, _ = fmt.Fprintf(w, "└─%s─┘\n", border)
	if !fits {
		_, _ = fmt.Fprintln(w, restore)
	}
}

// gitShowFile runs git show to read a file from a given ref.
func gitShowFile(dir, ref string) ([]byte, error) {
	cmd := exec.Command("git", "show", ref)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git show %s: %w", ref, err)
	}
	return out, nil
}

// configPathspec builds a git pathspec (e.g. "HEAD:./.gh-pmu.json") that resolves
// the config file relative to the invocation directory (gitShowFile's cmd.Dir),
// NOT the repository root. git resolves "<rev>:<path>" from the repo root unless
// the path is prefixed with "./", which silently compares against the wrong file
// (or none) when the config lives in a monorepo subdirectory.
func configPathspec(ref, name string) string {
	return ref + ":./" + name
}

// isStrictMode checks if the config has configIntegrity set to "strict".
func isStrictMode(content []byte) bool {
	var raw map[string]interface{}
	if err := json.Unmarshal(content, &raw); err != nil {
		return false
	}
	val, ok := raw["configIntegrity"]
	if !ok {
		return false
	}
	s, ok := val.(string)
	return ok && strings.EqualFold(s, "strict")
}

// isStrictModeEither reports strict mode when EITHER the committed (HEAD) config or
// the local config declares configIntegrity: "strict". Deciding strict mode from
// the local file alone is self-referential — an edit to .gh-pmu.json can remove the
// key and disable its own enforcement. Consulting HEAD makes strict mode monotonic:
// it cannot be turned off by editing the working copy while HEAD still declares it.
// committedContent may be nil (no HEAD), in which case it falls back to local only.
func isStrictModeEither(localContent, committedContent []byte) bool {
	return isStrictMode(localContent) || isStrictMode(committedContent)
}

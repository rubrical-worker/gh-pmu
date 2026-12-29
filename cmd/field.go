package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/spf13/cobra"
)

type fieldCreateOptions struct {
	fieldType string
	options   []string
	yes       bool
}

// fieldClient defines the interface for API methods used by field commands.
type fieldClient interface {
	GetProject(owner string, number int) (*api.Project, error)
	GetProjectFields(projectID string) ([]api.ProjectField, error)
	CreateProjectField(projectID, name, dataType string, singleSelectOptions []string) (*api.ProjectField, error)
}

func newFieldCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "field",
		Short: "Manage project fields",
		Long: `Manage custom fields in your GitHub project.

Use subcommands to create, list, or manage project fields.`,
	}

	cmd.AddCommand(newFieldCreateCommand())
	cmd.AddCommand(newFieldListCommand())

	return cmd
}

func newFieldCreateCommand() *cobra.Command {
	opts := &fieldCreateOptions{}

	cmd := &cobra.Command{
		Use:   "create <field-name>",
		Short: "Create a new project field",
		Long: `Create a new custom field in the configured GitHub project.

Supported field types:
  - text (default): A text field for free-form input
  - number: A numeric field
  - date: A date field
  - single_select: A single-select dropdown field (requires --option flags)

Examples:
  # Create a TEXT field
  gh pmu field create PRD --type text

  # Create a NUMBER field
  gh pmu field create "Story Points" --type number

  # Create a SINGLE_SELECT field with options
  gh pmu field create "Environment" --type single_select --option "Development" --option "Staging" --option "Production"

  # Skip confirmation prompt
  gh pmu field create PRD --type text --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFieldCreate(cmd, args, opts)
		},
	}

	cmd.Flags().StringVarP(&opts.fieldType, "type", "t", "text", "Field type: text, number, date, single_select")
	cmd.Flags().StringArrayVarP(&opts.options, "option", "o", nil, "Options for single_select field (can be repeated)")
	cmd.Flags().BoolVarP(&opts.yes, "yes", "y", false, "Skip confirmation prompt")

	return cmd
}

func newFieldListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all project fields",
		Long: `List all fields in the configured GitHub project.

Shows the field name, type, and available options for single-select fields.`,
		RunE: runFieldList,
	}

	return cmd
}

func runFieldCreate(cmd *cobra.Command, args []string, opts *fieldCreateOptions) error {
	fieldName := args[0]

	// Validate field type
	dataType := strings.ToUpper(opts.fieldType)
	switch dataType {
	case "TEXT", "NUMBER", "DATE", "SINGLE_SELECT":
		// valid
	default:
		return fmt.Errorf("invalid field type %q: must be text, number, date, or single_select", opts.fieldType)
	}

	// Validate single_select has options
	if dataType == "SINGLE_SELECT" && len(opts.options) == 0 {
		return fmt.Errorf("single_select field requires at least one --option")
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

	return runFieldCreateWithDeps(cmd, fieldName, opts, cfg, client)
}

func runFieldCreateWithDeps(cmd *cobra.Command, fieldName string, opts *fieldCreateOptions, cfg *config.Config, client fieldClient) error {
	dataType := strings.ToUpper(opts.fieldType)

	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Check if field already exists
	fields, err := client.GetProjectFields(project.ID)
	if err != nil {
		return fmt.Errorf("failed to get project fields: %w", err)
	}

	for _, f := range fields {
		if strings.EqualFold(f.Name, fieldName) {
			return fmt.Errorf("field %q already exists in the project (type: %s)", fieldName, f.DataType)
		}
	}

	// Require --yes for confirmation
	if !opts.yes {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Create field in project %q:\n", project.Title)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  Name: %s\n", fieldName)
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  Type: %s\n", dataType)
		if len(opts.options) > 0 {
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  Options: %s\n", strings.Join(opts.options, ", "))
		}
		return fmt.Errorf("use --yes to confirm field creation")
	}

	// Create the field
	createdField, err := client.CreateProjectField(project.ID, fieldName, dataType, opts.options)
	if err != nil {
		return fmt.Errorf("failed to create field: %w", err)
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Created field %q (type: %s)\n", createdField.Name, stripControlChars(createdField.DataType))

	// Update config metadata. The field already exists, so a failure here is a
	// partial success: re-running would create a duplicate (#938).
	created := func(err error) error {
		return &api.PartialSuccessError{
			Resource: fmt.Sprintf("field %q", createdField.Name),
			Steps:    []string{"update .gh-pmu.json metadata"},
			Err:      err,
		}
	}
	configPath, err := config.FindConfigFile(mustGetwd())
	if err != nil {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "⚠ Could not find config file to update metadata\n")
		return created(err)
	}

	// Read before the save: afterwards a mismatch that was already there cannot
	// be told from the one the save causes (#1060).
	configDir := filepath.Dir(configPath)
	checksumState := preStampChecksumState(configDir)

	cfg.AddFieldMetadata(configFieldMetadata(*createdField, createdField.Options))
	if err := cfg.Save(configDir); err != nil {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "⚠ Created field but failed to update config: %v\n", err)
		return created(err)
	}

	// Keep the stored checksum in step with the save, unless it already
	// mismatched (#1060).
	if err := syncChecksumAfterWrite(configDir, checksumState, "field create", cmd.ErrOrStderr()); err != nil {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not update checksum: %v\n", err)
	}

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ Updated .gh-pmu.json metadata\n")

	return nil
}

func runFieldList(cmd *cobra.Command, args []string) error {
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

	return runFieldListWithDeps(cmd, cfg, client)
}

func runFieldListWithDeps(cmd *cobra.Command, cfg *config.Config, client fieldClient) error {
	// Get project
	project, err := client.GetProject(cfg.Project.Owner, cfg.Project.Number)
	if err != nil {
		return fmt.Errorf("failed to get project: %w", err)
	}

	// Get fields
	fields, err := client.GetProjectFields(project.ID)
	if err != nil {
		return fmt.Errorf("failed to get project fields: %w", err)
	}

	// Field and option names are text project admins can write, and the list
	// adds no control sequences itself.
	out := controlStripper{cmd.OutOrStdout()}

	_, _ = fmt.Fprintf(out, "Fields in project %q:\n\n", project.Title)

	for _, f := range fields {
		if f.IssueField != nil {
			// Options of an org issue field are the issue field's own (#932);
			// the project's view of the field has none.
			_, _ = fmt.Fprintf(out, "  %s (%s, org issue field)\n", f.Name, f.IssueField.DataType)
		} else {
			_, _ = fmt.Fprintf(out, "  %s (%s)\n", f.Name, f.DataType)
		}
		if len(f.Options) > 0 {
			var optNames []string
			for _, opt := range f.Options {
				optNames = append(optNames, opt.Name)
			}
			_, _ = fmt.Fprintf(out, "    Options: %s\n", strings.Join(optNames, ", "))
		}
	}

	_, _ = fmt.Fprintf(out, "\nTotal: %d fields\n", len(fields))

	return nil
}

func mustGetwd() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return cwd
}

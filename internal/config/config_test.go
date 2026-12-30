package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestLoad_ValidConfig_ReturnsProjectDetails(t *testing.T) {
	// ARRANGE: Path to valid test config
	configPath := filepath.Join("..", "..", "testdata", "config", "valid.gh-pmu.yml")

	// ACT: Load the configuration
	cfg, err := Load(configPath)

	// ASSERT: No error and correct values
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if cfg.Project.Owner != "rubrical-works" {
		t.Errorf("Expected owner 'rubrical-works', got '%s'", cfg.Project.Owner)
	}

	if cfg.Project.Number != 13 {
		t.Errorf("Expected project number 13, got %d", cfg.Project.Number)
	}
}

func TestLoad_MinimalConfig_ReturnsRequiredFields(t *testing.T) {
	// ARRANGE: Path to minimal test config
	configPath := filepath.Join("..", "..", "testdata", "config", "minimal.gh-pmu.yml")

	// ACT: Load the configuration
	cfg, err := Load(configPath)

	// ASSERT: No error and required fields present
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if cfg.Project.Owner != "rubrical-works" {
		t.Errorf("Expected owner 'rubrical-works', got '%s'", cfg.Project.Owner)
	}

	if cfg.Project.Number != 13 {
		t.Errorf("Expected project number 13, got %d", cfg.Project.Number)
	}

	if len(cfg.Repositories) != 1 {
		t.Errorf("Expected 1 repository, got %d", len(cfg.Repositories))
	}
}

// TestLoad_PopulatedReleaseBlock_IsIgnored guards the removal of the release
// config section (#902). A config written by an older gh-pmu still carries a
// populated release block; loading one must stay silent rather than erroring on
// a key the struct no longer declares. This is a regression guard against a
// future strict decoder, not a test of the removal itself — Load uses plain
// json.Unmarshal, which already ignores unknown keys.
func TestLoad_PopulatedReleaseBlock_IsIgnored(t *testing.T) {
	// ARRANGE: a config in the pre-#902 shape, with release fully populated
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, ConfigFileName)
	legacy := `{
  "project": {"name": "gh-pmu", "number": 11, "owner": "rubrical-worker"},
  "repositories": ["rubrical-worker/gh-pmu"],
  "release": {
    "tracks": {"stable": {"prefix": "v", "default": true}},
    "artifacts": {"directory": "Releases", "release_notes": true},
    "coverage": {"enabled": true, "threshold": 80}
  }
}`
	if err := os.WriteFile(configPath, []byte(legacy), 0600); err != nil {
		t.Fatalf("Failed to write legacy config: %v", err)
	}

	// ACT
	cfg, err := Load(configPath)

	// ASSERT: the unknown release key is ignored, not an error
	if err != nil {
		t.Fatalf("Expected a populated release block to load cleanly, got: %v", err)
	}
	if cfg.Project.Owner != "rubrical-worker" {
		t.Errorf("Expected owner rubrical-worker, got %q", cfg.Project.Owner)
	}
	if cfg.Project.Number != 11 {
		t.Errorf("Expected project number 11, got %d", cfg.Project.Number)
	}
}

func TestLoad_MissingFile_ReturnsError(t *testing.T) {
	// ARRANGE: Path to non-existent file
	configPath := filepath.Join("..", "..", "testdata", "config", "does-not-exist.yml")

	// ACT: Load the configuration
	_, err := Load(configPath)

	// ASSERT: Error is returned
	if err == nil {
		t.Fatal("Expected error for missing file, got nil")
	}
}

func TestLoad_InvalidYAML_ReturnsError(t *testing.T) {
	// ARRANGE: Path to invalid YAML
	configPath := filepath.Join("..", "..", "testdata", "config", "invalid-yaml-syntax.gh-pmu.yml")

	// ACT: Load the configuration
	_, err := Load(configPath)

	// ASSERT: Error is returned
	if err == nil {
		t.Fatal("Expected error for invalid YAML, got nil")
	}
}

func TestValidate_MissingOwner_ReturnsError(t *testing.T) {
	// ARRANGE: Config with missing owner
	cfg := &Config{
		Project: Project{
			Number: 13,
			// Owner is missing
		},
		Repositories: []string{"rubrical-works/gh-pm-test"},
	}

	// ACT: Validate the config
	err := cfg.Validate()

	// ASSERT: Error mentions owner
	if err == nil {
		t.Fatal("Expected validation error for missing owner, got nil")
	}
}

func TestValidate_MissingNumber_ReturnsError(t *testing.T) {
	// ARRANGE: Config with missing project number
	cfg := &Config{
		Project: Project{
			Owner: "rubrical-works",
			// Number is missing (zero value)
		},
		Repositories: []string{"rubrical-works/gh-pm-test"},
	}

	// ACT: Validate the config
	err := cfg.Validate()

	// ASSERT: Error mentions number
	if err == nil {
		t.Fatal("Expected validation error for missing project number, got nil")
	}
}

func TestValidate_MissingRepositories_ReturnsError(t *testing.T) {
	// ARRANGE: Config with no repositories
	cfg := &Config{
		Project: Project{
			Owner:  "rubrical-works",
			Number: 13,
		},
		Repositories: []string{}, // Empty
	}

	// ACT: Validate the config
	err := cfg.Validate()

	// ASSERT: Error mentions repositories
	if err == nil {
		t.Fatal("Expected validation error for missing repositories, got nil")
	}
}

func TestValidate_NegativeNumber_ReturnsError(t *testing.T) {
	cfg := &Config{
		Project:      Project{Owner: "rubrical-works", Number: -1},
		Repositories: []string{"rubrical-works/gh-pm-test"},
	}

	err := cfg.Validate()

	if err == nil {
		t.Fatal("Expected validation error for project number -1, got nil")
	}
	if !strings.Contains(err.Error(), "project.number") {
		t.Errorf("Expected error to name project.number, got: %v", err)
	}
}

func TestValidate_RepositoryNotOwnerName_ReturnsError(t *testing.T) {
	for _, repo := range []string{"gh-pm-test", "/gh-pm-test", "rubrical-works/", "a/b/c", "", " rubrical-works/gh-pm-test", "rubrical-works/gh-pm-test\r"} {
		t.Run(repo, func(t *testing.T) {
			cfg := &Config{
				Project:      Project{Owner: "rubrical-works", Number: 13},
				Repositories: []string{"rubrical-works/gh-pm-test", repo},
			}

			err := cfg.Validate()

			if err == nil {
				t.Fatalf("Expected validation error for repository %q, got nil", repo)
			}
			if !strings.Contains(err.Error(), "owner/name") {
				t.Errorf("Expected error to name the owner/name form, got: %v", err)
			}
		})
	}
}

func TestValidate_ValidConfig_ReturnsNil(t *testing.T) {
	// ARRANGE: Valid config
	cfg := &Config{
		Project: Project{
			Owner:  "rubrical-works",
			Number: 13,
		},
		Repositories: []string{"rubrical-works/gh-pm-test"},
	}

	// ACT: Validate the config
	err := cfg.Validate()

	// ASSERT: No error
	if err != nil {
		t.Fatalf("Expected no error for valid config, got: %v", err)
	}
}

func TestResolveFieldValue_WithAlias_ReturnsActualValue(t *testing.T) {
	// ARRANGE: Config with field aliases
	cfg := &Config{
		Fields: map[string]Field{
			"priority": {
				Field: "Priority",
				Values: map[string]string{
					"p0": "P0",
					"p1": "P1",
					"p2": "P2",
				},
			},
		},
	}

	// ACT: Resolve alias
	value := cfg.ResolveFieldValue("priority", "p1")

	// ASSERT: Returns actual value
	if value != "P1" {
		t.Errorf("Expected 'P1', got '%s'", value)
	}
}

func TestResolveFieldValue_NoAlias_ReturnsOriginal(t *testing.T) {
	// ARRANGE: Config with field aliases
	cfg := &Config{
		Fields: map[string]Field{
			"priority": {
				Field: "Priority",
				Values: map[string]string{
					"p0": "P0",
					"p1": "P1",
				},
			},
		},
	}

	// ACT: Try to resolve value that has no alias
	value := cfg.ResolveFieldValue("priority", "Unknown")

	// ASSERT: Returns original value unchanged
	if value != "Unknown" {
		t.Errorf("Expected 'Unknown', got '%s'", value)
	}
}

func TestResolveFieldValue_CaseInsensitiveAlias(t *testing.T) {
	// #869 finding 1: ResolveFieldValue must match aliases case-insensitively to
	// stay consistent with ValidateFieldValue. Otherwise a case-variant alias
	// passes validation but resolves to the literal input instead of the
	// configured GitHub field value.
	cfg := &Config{
		Fields: map[string]Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"in_progress": "In progress",
				},
			},
		},
	}

	cases := []string{"In_Progress", "IN_PROGRESS", "in_progress"}
	for _, input := range cases {
		if got := cfg.ResolveFieldValue("status", input); got != "In progress" {
			t.Errorf("ResolveFieldValue(status, %q) = %q, want %q", input, got, "In progress")
		}
	}
}

func TestResolveFieldValue_UnknownField_ReturnsOriginal(t *testing.T) {
	// ARRANGE: Config with no fields configured
	cfg := &Config{
		Fields: map[string]Field{},
	}

	// ACT: Try to resolve unknown field
	value := cfg.ResolveFieldValue("unknown", "some-value")

	// ASSERT: Returns original value unchanged
	if value != "some-value" {
		t.Errorf("Expected 'some-value', got '%s'", value)
	}
}

func TestValidateFieldValue_ValidAlias_ReturnsNil(t *testing.T) {
	// ARRANGE: Config with field aliases
	cfg := &Config{
		Fields: map[string]Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"in_progress": "In progress",
					"done":        "Done",
				},
			},
		},
	}

	// ACT: Validate valid alias
	err := cfg.ValidateFieldValue("status", "backlog")

	// ASSERT: Returns nil (valid)
	if err != nil {
		t.Errorf("Expected nil error for valid alias, got: %v", err)
	}
}

func TestValidateFieldValue_InvalidValue_ReturnsError(t *testing.T) {
	// ARRANGE: Config with field aliases
	cfg := &Config{
		Fields: map[string]Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog":     "Backlog",
					"in_progress": "In progress",
					"done":        "Done",
				},
			},
		},
	}

	// ACT: Validate invalid value
	err := cfg.ValidateFieldValue("status", "nonexistent")

	// ASSERT: Returns error with available values
	if err == nil {
		t.Fatal("Expected error for invalid value, got nil")
	}

	errStr := err.Error()
	if !strings.Contains(errStr, `invalid status value "nonexistent"`) {
		t.Errorf("Expected error to contain invalid value message, got: %s", errStr)
	}
	if !strings.Contains(errStr, "Available values:") {
		t.Errorf("Expected error to list available values, got: %s", errStr)
	}
}

func TestValidateFieldValue_FieldNotConfigured_ReturnsNil(t *testing.T) {
	// ARRANGE: Config without the field
	cfg := &Config{
		Fields: map[string]Field{},
	}

	// ACT: Validate value for unconfigured field
	err := cfg.ValidateFieldValue("status", "anything")

	// ASSERT: Returns nil (pass-through behavior)
	if err != nil {
		t.Errorf("Expected nil error for unconfigured field, got: %v", err)
	}
}

func TestValidateFieldValue_CaseInsensitive(t *testing.T) {
	// ARRANGE: Config with lowercase aliases
	cfg := &Config{
		Fields: map[string]Field{
			"status": {
				Field: "Status",
				Values: map[string]string{
					"backlog": "Backlog",
				},
			},
		},
	}

	// ACT: Validate with uppercase input
	err := cfg.ValidateFieldValue("status", "BACKLOG")

	// ASSERT: Returns nil (case-insensitive match)
	if err != nil {
		t.Errorf("Expected nil error for case-insensitive match, got: %v", err)
	}
}

func TestValidateFieldValue_FieldWithNoValues_ReturnsNil(t *testing.T) {
	// ARRANGE: Config with field but no values defined
	cfg := &Config{
		Fields: map[string]Field{
			"status": {
				Field:  "Status",
				Values: map[string]string{}, // Empty values
			},
		},
	}

	// ACT: Validate any value
	err := cfg.ValidateFieldValue("status", "anything")

	// ASSERT: Returns nil (no values to validate against)
	if err != nil {
		t.Errorf("Expected nil error when no values defined, got: %v", err)
	}
}

func TestGetFieldName_WithMapping_ReturnsActualName(t *testing.T) {
	// ARRANGE: Config with field mapping
	cfg := &Config{
		Fields: map[string]Field{
			"priority": {
				Field: "Priority",
			},
			"status": {
				Field: "Status",
			},
		},
	}

	// ACT: Get actual field name
	name := cfg.GetFieldName("priority")

	// ASSERT: Returns mapped name
	if name != "Priority" {
		t.Errorf("Expected 'Priority', got '%s'", name)
	}
}

func TestGetFieldName_NoMapping_ReturnsOriginal(t *testing.T) {
	// ARRANGE: Config with no field mapping
	cfg := &Config{
		Fields: map[string]Field{},
	}

	// ACT: Get field name for unmapped field
	name := cfg.GetFieldName("SomeField")

	// ASSERT: Returns original name
	if name != "SomeField" {
		t.Errorf("Expected 'SomeField', got '%s'", name)
	}
}

func TestGetFieldNameOr_WithMapping_ReturnsActualName(t *testing.T) {
	cfg := &Config{
		Fields: map[string]Field{
			"status": {Field: "Workflow"},
		},
	}
	if got := cfg.GetFieldNameOr("status", "Status"); got != "Workflow" {
		t.Errorf("Expected 'Workflow', got '%s'", got)
	}
}

func TestGetFieldNameOr_NoMapping_ReturnsFallback(t *testing.T) {
	cfg := &Config{Fields: map[string]Field{}}
	if got := cfg.GetFieldNameOr("status", "Status"); got != "Status" {
		t.Errorf("Expected fallback 'Status', got '%s'", got)
	}
}

func TestGetFieldNameOr_EmptyFieldValue_ReturnsFallback(t *testing.T) {
	cfg := &Config{
		Fields: map[string]Field{
			"priority": {Field: ""},
		},
	}
	if got := cfg.GetFieldNameOr("priority", "Priority"); got != "Priority" {
		t.Errorf("Expected fallback 'Priority', got '%s'", got)
	}
}

func TestLoadFromDirectory_FindsConfigFile(t *testing.T) {
	// ARRANGE: Create a temporary .gh-pmu.json config file
	testDir := t.TempDir()
	configContent := `{"project":{"owner":"rubrical-works","number":13},"repositories":["rubrical-works/gh-pmu"]}`
	dstPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(dstPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write test file: %v", err)
	}

	// ACT: Load from directory
	cfg, err := LoadFromDirectory(testDir)

	// ASSERT: Config loaded successfully
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	if cfg.Project.Owner != "rubrical-works" {
		t.Errorf("Expected owner 'rubrical-works', got '%s'", cfg.Project.Owner)
	}
}

func TestLoadFromDirectory_NoConfigFile_ReturnsError(t *testing.T) {
	// ARRANGE: Empty directory
	testDir := t.TempDir()

	// ACT: Try to load from directory with no config
	_, err := LoadFromDirectory(testDir)

	// ASSERT: Error is returned
	if err == nil {
		t.Fatal("Expected error for missing config file, got nil")
	}
}

func TestApplyEnvOverrides_OverridesOwner(t *testing.T) {
	// ARRANGE: Config and env var
	cfg := &Config{
		Project: Project{
			Owner:  "original-owner",
			Number: 13,
		},
	}
	t.Setenv("GH_PM_PROJECT_OWNER", "env-owner")

	// ACT: Apply overrides
	cfg.ApplyEnvOverrides()

	// ASSERT: Owner is overridden
	if cfg.Project.Owner != "env-owner" {
		t.Errorf("Expected owner 'env-owner', got '%s'", cfg.Project.Owner)
	}
}

func TestApplyEnvOverrides_OverridesNumber(t *testing.T) {
	// ARRANGE: Config and env var
	cfg := &Config{
		Project: Project{
			Owner:  "rubrical-works",
			Number: 13,
		},
	}
	t.Setenv("GH_PM_PROJECT_NUMBER", "99")

	// ACT: Apply overrides
	cfg.ApplyEnvOverrides()

	// ASSERT: Number is overridden
	if cfg.Project.Number != 99 {
		t.Errorf("Expected project number 99, got %d", cfg.Project.Number)
	}
}

func TestApplyEnvOverrides_InvalidNumber_Ignored(t *testing.T) {
	// ARRANGE: Config and invalid env var
	cfg := &Config{
		Project: Project{
			Owner:  "rubrical-works",
			Number: 13,
		},
	}
	t.Setenv("GH_PM_PROJECT_NUMBER", "not-a-number")

	// ACT: Apply overrides
	cfg.ApplyEnvOverrides()

	// ASSERT: Number unchanged
	if cfg.Project.Number != 13 {
		t.Errorf("Expected project number 13 (unchanged), got %d", cfg.Project.Number)
	}
}

func TestApplyEnvOverrides_NoEnvVars_Unchanged(t *testing.T) {
	// ARRANGE: Config with no env vars set
	cfg := &Config{
		Project: Project{
			Owner:  "original-owner",
			Number: 13,
		},
	}
	// Ensure env vars are not set
	_ = os.Unsetenv("GH_PM_PROJECT_OWNER")
	_ = os.Unsetenv("GH_PM_PROJECT_NUMBER")

	// ACT: Apply overrides
	cfg.ApplyEnvOverrides()

	// ASSERT: Values unchanged
	if cfg.Project.Owner != "original-owner" {
		t.Errorf("Expected owner 'original-owner', got '%s'", cfg.Project.Owner)
	}
	if cfg.Project.Number != 13 {
		t.Errorf("Expected project number 13, got %d", cfg.Project.Number)
	}
}

func TestFindConfigFile_InCurrentDir_ReturnsPath(t *testing.T) {
	// ARRANGE: Create temp dir with config file
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// ACT: Find config starting from same dir
	found, err := FindConfigFile(testDir)

	// ASSERT: Found in current dir
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if found != configPath {
		t.Errorf("Expected %s, got %s", configPath, found)
	}
}

func TestFindConfigFile_InParentDir_ReturnsPath(t *testing.T) {
	// ARRANGE: Create nested dirs, config in parent
	parentDir := t.TempDir()
	childDir := filepath.Join(parentDir, "subdir")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("Failed to create subdir: %v", err)
	}
	configPath := filepath.Join(parentDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// ACT: Find config starting from child dir
	found, err := FindConfigFile(childDir)

	// ASSERT: Found in parent dir
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if found != configPath {
		t.Errorf("Expected %s, got %s", configPath, found)
	}
}

func TestFindConfigFile_InGrandparentDir_ReturnsPath(t *testing.T) {
	// ARRANGE: Create deeply nested dirs, config in grandparent
	grandparentDir := t.TempDir()
	parentDir := filepath.Join(grandparentDir, "parent")
	childDir := filepath.Join(parentDir, "child")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("Failed to create nested dirs: %v", err)
	}
	configPath := filepath.Join(grandparentDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// ACT: Find config starting from grandchild dir
	found, err := FindConfigFile(childDir)

	// ASSERT: Found in grandparent dir
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if found != configPath {
		t.Errorf("Expected %s, got %s", configPath, found)
	}
}

func TestFindConfigFile_NotFound_ReturnsError(t *testing.T) {
	// ARRANGE: Empty temp dir (no config anywhere in tree)
	testDir := t.TempDir()
	childDir := filepath.Join(testDir, "subdir")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("Failed to create subdir: %v", err)
	}

	// ACT: Try to find config
	_, err := FindConfigFile(childDir)

	// ASSERT: Error returned
	if err == nil {
		t.Fatal("Expected error when no config file exists, got nil")
	}
}

func TestLoadFromDirectory_FromSubdir_FindsParentConfig(t *testing.T) {
	// ARRANGE: Create nested structure with config in parent
	parentDir := t.TempDir()
	childDir := filepath.Join(parentDir, "subdir", "nested")
	if err := os.MkdirAll(childDir, 0755); err != nil {
		t.Fatalf("Failed to create nested dirs: %v", err)
	}

	configContent := `{"project":{"owner":"rubrical-works","number":13},"repositories":["rubrical-works/gh-pmu"]}`
	configPath := filepath.Join(parentDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// ACT: Load from nested child dir
	cfg, err := LoadFromDirectory(childDir)

	// ASSERT: Config loaded from parent
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if cfg.Project.Owner != "rubrical-works" {
		t.Errorf("Expected owner 'rubrical-works', got '%s'", cfg.Project.Owner)
	}
	if cfg.Project.Number != 13 {
		t.Errorf("Expected number 13, got %d", cfg.Project.Number)
	}
}

// ============================================================================
// Save Tests
// ============================================================================

func TestConfig_Save_Success(t *testing.T) {
	// ARRANGE: Create temp dir and config
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)

	cfg := &Config{
		Project: Project{
			Owner:  "test-owner",
			Number: 42,
		},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT: Save config
	err := cfg.Save(filepath.Dir(configPath))

	// ASSERT: File saved correctly
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// Verify file was created and can be loaded
	loadedCfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Failed to load saved config: %v", err)
	}
	if loadedCfg.Project.Owner != "test-owner" {
		t.Errorf("Expected owner 'test-owner', got '%s'", loadedCfg.Project.Owner)
	}
	if loadedCfg.Project.Number != 42 {
		t.Errorf("Expected number 42, got %d", loadedCfg.Project.Number)
	}
}

func TestConfig_Save_WithMetadata(t *testing.T) {
	// ARRANGE: Config with metadata
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)

	cfg := &Config{
		Project: Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
		Metadata: &Metadata{
			Project: ProjectMetadata{ID: "PVT_test123"},
			Fields: []FieldMetadata{
				{Name: "Status", ID: "F1", DataType: "SINGLE_SELECT"},
				{Name: "PRD", ID: "F2", DataType: "TEXT"},
			},
		},
	}

	// ACT: Save config
	err := cfg.Save(filepath.Dir(configPath))

	// ASSERT: Metadata preserved
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	loadedCfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Failed to load saved config: %v", err)
	}
	if loadedCfg.Metadata == nil {
		t.Fatal("Expected metadata to be preserved")
	}
	if loadedCfg.Metadata.Project.ID != "PVT_test123" {
		t.Errorf("Expected project ID 'PVT_test123', got '%s'", loadedCfg.Metadata.Project.ID)
	}
	if len(loadedCfg.Metadata.Fields) != 2 {
		t.Errorf("Expected 2 fields in metadata, got %d", len(loadedCfg.Metadata.Fields))
	}
}

func TestConfig_Save_WithVersion_RoundTrip(t *testing.T) {
	// ARRANGE: Config with version field
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)

	cfg := &Config{
		Version: "0.16.0",
		Project: Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT: Save and reload
	err := cfg.Save(filepath.Dir(configPath))
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	loadedCfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Failed to load saved config: %v", err)
	}

	// ASSERT: Version preserved through round-trip
	if loadedCfg.Version != "0.16.0" {
		t.Errorf("Expected version '0.16.0', got '%s'", loadedCfg.Version)
	}
}

func TestConfig_Save_WithoutView_OmitsKey(t *testing.T) {
	// ARRANGE: config that never had a view resolved
	testDir := t.TempDir()

	cfg := &Config{
		Project:      Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT
	if err := cfg.Save(testDir); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: omitempty keeps the key out entirely — existing configs stay byte-identical
	raw, err := os.ReadFile(filepath.Join(testDir, ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to read saved config: %v", err)
	}
	if strings.Contains(string(raw), "\"view\"") {
		t.Errorf("Expected no 'view' key when View is unset, got: %s", raw)
	}
}

func TestConfig_Save_WithView_RoundTrip(t *testing.T) {
	// ARRANGE: view resolved to a number that is deliberately not 1
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)

	cfg := &Config{
		Project:      Project{Owner: "test-owner", Number: 1, View: 2},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT
	if err := cfg.Save(testDir); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	loadedCfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Failed to load saved config: %v", err)
	}

	// ASSERT
	if loadedCfg.Project.View != 2 {
		t.Errorf("Expected project.view 2 through round-trip, got %d", loadedCfg.Project.View)
	}
}

func TestConfig_Load_WithoutView_LeavesViewUnset(t *testing.T) {
	// ARRANGE: an existing config with no view key
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: absent means unresolved, which is the zero value
	if cfg.Project.View != 0 {
		t.Errorf("Expected View 0 when key absent, got %d", cfg.Project.View)
	}
}

func TestConfig_Load_CheckboxGateMarkers(t *testing.T) {
	// ARRANGE (#923)
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	configContent := `{"project":{"owner":"o","number":1},"repositories":["o/r"],` +
		`"checkboxGateMarkers":["→ QA: #N","→ GATE: review"]}`
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT
	want := []string{"→ QA: #N", "→ GATE: review"}
	if len(cfg.CheckboxGateMarkers) != len(want) {
		t.Fatalf("CheckboxGateMarkers = %v, want %v", cfg.CheckboxGateMarkers, want)
	}
	for i := range want {
		if cfg.CheckboxGateMarkers[i] != want[i] {
			t.Errorf("CheckboxGateMarkers[%d] = %q, want %q", i, cfg.CheckboxGateMarkers[i], want[i])
		}
	}
}

func TestConfig_Load_WithoutCheckboxGateMarkers_RecognizesNone(t *testing.T) {
	// ARRANGE: absent means no marker is recognized (#923)
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"o","number":1},"repositories":["o/r"]}`), 0600); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT
	if len(cfg.CheckboxGateMarkers) != 0 {
		t.Errorf("CheckboxGateMarkers = %v, want none", cfg.CheckboxGateMarkers)
	}
}

func TestConfig_Save_CheckboxGateMarkers_RoundTripOnce(t *testing.T) {
	// ARRANGE: a modeled key must be written by the struct only, never also
	// replayed from the unknown-key overflow (#910)
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"o","number":1},"repositories":["o/r"],"checkboxGateMarkers":["→ GATE: release"]}`), 0600); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// ACT
	if err := cfg.Save(testDir); err != nil {
		t.Fatalf("Save: %v", err)
	}

	// ASSERT
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if n := strings.Count(string(data), `"checkboxGateMarkers"`); n != 1 {
		t.Errorf("checkboxGateMarkers written %d times, want 1:\n%s", n, data)
	}
}

func TestConfig_HasResolvedView(t *testing.T) {
	// A view number is a GitHub creation ordinal and is always >= 1, so anything
	// at or below zero is "not resolved" rather than a usable value. Guarding here
	// keeps a bogus {projectUrl}/views/0 URL from ever being built (#901).
	tests := []struct {
		name string
		view int
		want bool
	}{
		{name: "unset", view: 0, want: false},
		{name: "negative", view: -1, want: false},
		{name: "first view", view: 1, want: true},
		{name: "org board starting at 2", view: 2, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Project: Project{Owner: "o", Number: 1, View: tt.view}}
			if got := cfg.HasResolvedView(); got != tt.want {
				t.Errorf("HasResolvedView() with view %d = %v, want %v", tt.view, got, tt.want)
			}
		})
	}
}

func TestConfig_Load_NonIntegerView_ReturnsError(t *testing.T) {
	// ARRANGE: a hand-edited config where view is a string
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	configContent := `{"project":{"owner":"o","number":1,"view":"two"},"repositories":["o/r"]}`
	if err := os.WriteFile(configPath, []byte(configContent), 0600); err != nil {
		t.Fatalf("Failed to write test config: %v", err)
	}

	// ACT
	_, err := Load(configPath)

	// ASSERT: a malformed view is reported, not silently coerced to 0
	if err == nil {
		t.Fatal("Expected an error for a non-integer view, got nil")
	}
}

func TestConfig_Load_WithoutVersion_BackwardCompatible(t *testing.T) {
	// ARRANGE: Config JSON without version field (existing configs)
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	configContent := `{"project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	// ACT: Load config without version field
	cfg, err := Load(configPath)

	// ASSERT: Loads without error, version is empty string
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if cfg.Version != "" {
		t.Errorf("Expected empty version for config without version field, got '%s'", cfg.Version)
	}
}

func TestConfig_Load_WithVersion_ReadsCorrectly(t *testing.T) {
	// ARRANGE: Config JSON with version field
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	configContent := `{"version":"1.0.0","project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	// ACT: Load config with version field
	cfg, err := Load(configPath)

	// ASSERT: Version read correctly
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if cfg.Version != "1.0.0" {
		t.Errorf("Expected version '1.0.0', got '%s'", cfg.Version)
	}
}

func TestConfig_Save_InvalidPath(t *testing.T) {
	// ARRANGE: Config with invalid target directory
	cfg := &Config{
		Project: Project{Owner: "test", Number: 1},
	}

	// ACT: Try to save into a directory that does not exist
	err := cfg.Save("/nonexistent/directory")

	// ASSERT: Error returned
	if err == nil {
		t.Fatal("Expected error for invalid path, got nil")
	}
}

// assertOnlyEntry fails unless dir holds exactly the one entry name, so a
// temporary file left behind by a failed atomic write is caught.
func assertOnlyEntry(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to list %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != name {
		t.Errorf("expected only %s in the directory, found %v", name, names)
	}
}

func TestConfig_Save_FailureBeforeRename_LeavesPreviousContentAndNoTempFile(t *testing.T) {
	// ARRANGE: an existing config file and a failpoint that aborts every
	// atomic write before its rename
	dir := t.TempDir()
	configPath := filepath.Join(dir, ConfigFileName)
	previous := []byte("{\n  \"version\": \"previous\"\n}\n")
	if err := os.WriteFile(configPath, previous, 0600); err != nil {
		t.Fatalf("failed to seed config: %v", err)
	}
	restore := SetAtomicWriteFailpoint(func(string) error {
		return fmt.Errorf("forced failure before rename")
	})
	defer restore()

	cfg := &Config{Version: "next", Project: Project{Owner: "test", Number: 1}}

	// ACT
	err := cfg.Save(dir)

	// ASSERT: the error surfaces, the old file is intact, no temp file remains
	if err == nil {
		t.Fatal("expected Save to return the forced error, got nil")
	}
	got, readErr := os.ReadFile(configPath)
	if readErr != nil {
		t.Fatalf("failed to read config after failed save: %v", readErr)
	}
	if !bytes.Equal(got, previous) {
		t.Errorf("config content changed by a failed save:\n got: %q\nwant: %q", got, previous)
	}
	assertOnlyEntry(t, dir, ConfigFileName)
}

func TestWriteFileAtomic_ReplacesExistingContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target.json")
	if err := os.WriteFile(path, []byte("old content that is longer"), 0600); err != nil {
		t.Fatalf("failed to seed file: %v", err)
	}

	if err := WriteFileAtomic(path, []byte("new"), 0600); err != nil {
		t.Fatalf("WriteFileAtomic returned error: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read file: %v", err)
	}
	if string(got) != "new" {
		t.Errorf("expected content %q, got %q", "new", got)
	}
	assertOnlyEntry(t, dir, "target.json")
}

func TestWriteFileAtomic_KeepsExistingFileMode(t *testing.T) {
	// os.WriteFile applies perm only when it creates the file; the atomic
	// write must not tighten or loosen the mode of a file that already exists.
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not represented on Windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "target.json")
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatalf("failed to seed file: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatalf("failed to set mode: %v", err)
	}

	if err := WriteFileAtomic(path, []byte("new"), 0600); err != nil {
		t.Fatalf("WriteFileAtomic returned error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("failed to stat file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0644 {
		t.Errorf("expected existing mode 0644 to be kept, got %o", got)
	}
}

func TestWriteFileAtomic_WritesThroughSymlink(t *testing.T) {
	// os.WriteFile follows a symlink; renaming over the link instead would
	// replace it with a regular file and leave its target stale.
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatalf("failed to seed target: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}

	if err := WriteFileAtomic(link, []byte("new"), 0600); err != nil {
		t.Fatalf("WriteFileAtomic returned error: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("failed to lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("expected the symlink to remain a symlink")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("failed to read target: %v", err)
	}
	if string(got) != "new" {
		t.Errorf("expected the link's target to hold %q, got %q", "new", got)
	}
}

func TestWriteFileAtomic_DanglingSymlinkCreatesItsTarget(t *testing.T) {
	// os.WriteFile follows a link whose target does not exist yet and creates
	// the target; the atomic write must not replace the link instead.
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink("real.json", link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}

	if err := WriteFileAtomic(link, []byte("new"), 0600); err != nil {
		t.Fatalf("WriteFileAtomic returned error: %v", err)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("failed to lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("expected the dangling symlink to remain a symlink")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("expected the link's target to be created: %v", err)
	}
	if string(got) != "new" {
		t.Errorf("expected the link's target to hold %q, got %q", "new", got)
	}
}

func TestWriteFileAtomic_SymlinkCycleReturnsError(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.json")
	b := filepath.Join(dir, "b.json")
	if err := os.Symlink("b.json", a); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	if err := os.Symlink("a.json", b); err != nil {
		t.Fatalf("failed to create second link: %v", err)
	}

	err := WriteFileAtomic(a, []byte("new"), 0600)

	if err == nil || !strings.Contains(err.Error(), "too many levels of symlinks") {
		t.Fatalf("expected a symlink-cycle error, got %v", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("failed to list %s: %v", dir, readErr)
	}
	if len(entries) != 2 {
		t.Errorf("expected only the two links in the directory, found %d entries", len(entries))
	}
}

// linkOrSkip creates a symlink at link pointing to target, and skips the test
// where the platform does not allow one.
func linkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
}

// A cloned repository can ship .gh-pmu.json as a link, and saving must not
// write to a file outside the folder that holds it (#1174).
func TestSave_ConfigLinkLeavingItsFolderIsRefused(t *testing.T) {
	tests := []struct {
		name string
		// link creates project/.gh-pmu.json so that it leads to outside.
		link func(t *testing.T, project, outside string)
	}{
		{"absolute target", func(t *testing.T, project, outside string) {
			linkOrSkip(t, outside, filepath.Join(project, ConfigFileName))
		}},
		{"relative target", func(t *testing.T, project, outside string) {
			linkOrSkip(t, filepath.Join("..", "outside", "notes.json"), filepath.Join(project, ConfigFileName))
		}},
		{"chain of links", func(t *testing.T, project, outside string) {
			linkOrSkip(t, outside, filepath.Join(project, "second.json"))
			linkOrSkip(t, "second.json", filepath.Join(project, ConfigFileName))
		}},
		{"through a linked folder", func(t *testing.T, project, outside string) {
			linkOrSkip(t, filepath.Dir(outside), filepath.Join(project, "shared"))
			linkOrSkip(t, filepath.Join("shared", "notes.json"), filepath.Join(project, ConfigFileName))
		}},
		{"parent of a linked folder", func(t *testing.T, project, outside string) {
			sub := filepath.Join(filepath.Dir(outside), "sub")
			if err := os.Mkdir(sub, 0750); err != nil {
				t.Fatalf("failed to create %s: %v", sub, err)
			}
			linkOrSkip(t, sub, filepath.Join(project, "shared"))
			// Not filepath.Join, which would cancel "shared" against "..".
			sep := string(filepath.Separator)
			linkOrSkip(t, "shared"+sep+".."+sep+"notes.json", filepath.Join(project, ConfigFileName))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			outside := filepath.Join(root, "outside", "notes.json")
			for _, dir := range []string{project, filepath.Dir(outside)} {
				if err := os.Mkdir(dir, 0750); err != nil {
					t.Fatalf("failed to create %s: %v", dir, err)
				}
			}
			if err := os.WriteFile(outside, []byte("keep\n"), 0600); err != nil {
				t.Fatalf("failed to seed the link target: %v", err)
			}
			tt.link(t, project, outside)

			err := (&Config{Version: "1.0.0"}).Save(project)

			if err == nil || !strings.Contains(err.Error(), "outside the folder that holds it") {
				t.Errorf("expected Save to refuse the link, got %v", err)
			}
			got, readErr := os.ReadFile(outside)
			if readErr != nil {
				t.Fatalf("failed to read the link target: %v", readErr)
			}
			if string(got) != "keep\n" {
				t.Errorf("expected the link's target to be unchanged, got %q", got)
			}
		})
	}
}

// A write through a link to a missing file creates that file, so a dangling
// link must not create one outside the folder either (#1174).
func TestSave_DanglingConfigLinkLeavingItsFolderCreatesNothing(t *testing.T) {
	// Not filepath.Join, which would cancel "shared" against "..".
	sep := string(filepath.Separator)
	pastLinkedFolder := "shared" + sep + ".." + sep + "new.json"

	tests := []struct {
		name string
		// links maps each link in the project folder to its target. "shared"
		// always leads to outside/sub.
		links func(outside string) map[string]string
	}{
		{"absolute target", func(outside string) map[string]string {
			return map[string]string{ConfigFileName: filepath.Join(outside, "new.json")}
		}},
		{"through a linked folder", func(string) map[string]string {
			return map[string]string{ConfigFileName: filepath.Join("shared", "new.json")}
		}},
		{"parent of a linked folder", func(string) map[string]string {
			return map[string]string{ConfigFileName: pastLinkedFolder}
		}},
		{"chain to the parent of a linked folder", func(string) map[string]string {
			return map[string]string{ConfigFileName: "second.json", "second.json": pastLinkedFolder}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			outside := filepath.Join(root, "outside")
			sub := filepath.Join(outside, "sub")
			for _, dir := range []string{project, sub} {
				if err := os.MkdirAll(dir, 0750); err != nil {
					t.Fatalf("failed to create %s: %v", dir, err)
				}
			}
			linkOrSkip(t, sub, filepath.Join(project, "shared"))
			for name, target := range tt.links(outside) {
				linkOrSkip(t, target, filepath.Join(project, name))
			}

			err := (&Config{Version: "1.0.0"}).Save(project)

			if err == nil || !strings.Contains(err.Error(), "outside the folder that holds it") {
				t.Errorf("expected Save to refuse the link, got %v", err)
			}
			for _, path := range []string{
				filepath.Join(project, "new.json"),
				filepath.Join(outside, "new.json"),
				filepath.Join(sub, "new.json"),
			} {
				if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
					t.Errorf("expected no file at %s, lstat returned %v", path, statErr)
				}
			}
		})
	}
}

func TestRefreshVersion_ConfigLinkedOutsideLeavesTargetUnchanged(t *testing.T) {
	project := t.TempDir()
	outside := filepath.Join(t.TempDir(), "notes.json")
	original := []byte(`{"version":"0.0.1"}`)
	if err := os.WriteFile(outside, original, 0600); err != nil {
		t.Fatalf("failed to seed the link target: %v", err)
	}
	linkOrSkip(t, outside, filepath.Join(project, ConfigFileName))

	wrote, err := RefreshVersion(project, "9.9.9")

	if wrote || err == nil {
		t.Errorf("expected a refused refresh, got wrote=%v err=%v", wrote, err)
	}
	got, readErr := os.ReadFile(outside)
	if readErr != nil {
		t.Fatalf("failed to read the link target: %v", readErr)
	}
	if !bytes.Equal(got, original) {
		t.Errorf("expected the link's target to be unchanged, got %q", got)
	}
}

// Writing through a link the user made stays supported (#971) while its target
// is inside the folder that holds the link.
func TestSave_ConfigLinkedInsideItsFolderIsWrittenThrough(t *testing.T) {
	tests := []struct {
		name   string
		target string // relative to the project folder
		seed   bool   // whether the target exists before Save
		// viaLink saves through a link to the project folder.
		viaLink bool
		// next, when set, makes target a second link, to next, which leads
		// to real.json.
		next string
	}{
		{"same folder", "real.json", true, false, ""},
		{"subfolder", filepath.Join("shared", "real.json"), true, false, ""},
		{"dangling", filepath.Join("shared", "real.json"), false, false, ""},
		// Not filepath.Join, which would cancel "shared" against "..".
		{"dangling chain", "next.json", false, false,
			"shared" + string(filepath.Separator) + ".." + string(filepath.Separator) + "real.json"},
		{"name starting with two dots", "..real.json", true, false, ""},
		{"folder reached through a link", "real.json", true, true, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := t.TempDir()
			if err := os.Mkdir(filepath.Join(project, "shared"), 0750); err != nil {
				t.Fatalf("failed to create the subfolder: %v", err)
			}
			target := filepath.Join(project, tt.target)
			if tt.next != "" {
				linkOrSkip(t, tt.next, target)
				target = filepath.Join(project, "real.json")
			}
			if tt.seed {
				if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
					t.Fatalf("failed to seed the link target: %v", err)
				}
			}
			link := filepath.Join(project, ConfigFileName)
			linkOrSkip(t, tt.target, link)
			dir := project
			if tt.viaLink {
				dir = filepath.Join(t.TempDir(), "alias")
				linkOrSkip(t, project, dir)
			}

			if err := (&Config{Version: "1.2.3"}).Save(dir); err != nil {
				t.Fatalf("Save returned error: %v", err)
			}

			info, err := os.Lstat(link)
			if err != nil {
				t.Fatalf("failed to lstat link: %v", err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Error("expected the symlink to remain a symlink")
			}
			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf("failed to read target: %v", err)
			}
			if !strings.Contains(string(got), `"version": "1.2.3"`) {
				t.Errorf("expected the link's target to hold the saved config, got %q", got)
			}
		})
	}
}

// junctionOrStandIn makes link lead to the directory target as a junction does.
// On Windows it is a real junction. Elsewhere it is a symlink that linkLstat
// reports as Go reports a junction, irregular and not a directory, so that code
// which treats a junction as anything but a link fails on every platform.
func junctionOrStandIn(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v: %s", err, out)
		}
		return
	}
	linkOrSkip(t, target, link)
	junction, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("failed to lstat %s: %v", link, err)
	}
	previous := linkLstat
	t.Cleanup(func() { linkLstat = previous })
	linkLstat = func(name string) (fs.FileInfo, error) {
		info, err := previous(name)
		if err == nil && os.SameFile(info, junction) {
			return irregularInfo{info}, nil
		}
		return info, err
	}
}

// junctionLayout is the folders of a junction test. Everything is under root,
// which is reached through no link.
type junctionLayout struct{ root, project, outside string }

func newJunctionLayout(t *testing.T) junctionLayout {
	t.Helper()
	root := resolvedPath(t, t.TempDir())
	l := junctionLayout{root, filepath.Join(root, "real", "project"), filepath.Join(root, "outside")}
	for _, dir := range []string{filepath.Join(l.project, "other"), l.outside} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatalf("failed to create %s: %v", dir, err)
		}
	}
	return l
}

// A junction on the way to a target inside the folder does not take it outside,
// so the link is still written through (#1174).
func TestSave_ConfigLinkedInsideThroughAJunctionIsWrittenThrough(t *testing.T) {
	tests := []struct {
		name string
		// setup returns the folder to save to and the config link's target.
		setup func(t *testing.T, l junctionLayout) (dir, target string)
	}{
		{"junction above the folder", func(t *testing.T, l junctionLayout) (string, string) {
			junctionOrStandIn(t, filepath.Join(l.root, "real"), filepath.Join(l.root, "junction"))
			return filepath.Join(l.root, "junction", "project"), "real.json"
		}},
		{"folder that is a junction", func(t *testing.T, l junctionLayout) (string, string) {
			junctionOrStandIn(t, l.project, filepath.Join(l.root, "junction"))
			return filepath.Join(l.root, "junction"), "real.json"
		}},
		{"absolute target through a junction", func(t *testing.T, l junctionLayout) (string, string) {
			junctionOrStandIn(t, l.project, filepath.Join(l.root, "junction"))
			return l.project, filepath.Join(l.root, "junction", "real.json")
		}},
		{"junction inside the folder", func(t *testing.T, l junctionLayout) (string, string) {
			junctionOrStandIn(t, filepath.Join(l.project, "other"), filepath.Join(l.project, "shared"))
			return l.project, filepath.Join("shared", "real.json")
		}},
	}

	for _, tt := range tests {
		for _, seed := range []bool{true, false} {
			// No comma: the name goes into the temporary folder's path, and
			// mklink reads a comma there as a separator.
			name := tt.name
			if !seed {
				name += " dangling"
			}
			t.Run(name, func(t *testing.T) {
				l := newJunctionLayout(t)
				dir, target := tt.setup(t, l)
				// Where the target really is, to seed and to read back.
				written := filepath.Join(l.project, "real.json")
				if tt.name == "junction inside the folder" {
					written = filepath.Join(l.project, "other", "real.json")
				}
				if seed {
					if err := os.WriteFile(written, []byte("{}"), 0600); err != nil {
						t.Fatalf("failed to seed the link target: %v", err)
					}
				}
				linkOrSkip(t, target, filepath.Join(l.project, ConfigFileName))

				if err := (&Config{Version: "1.2.3"}).Save(dir); err != nil {
					t.Fatalf("Save returned error: %v", err)
				}

				got, err := os.ReadFile(written)
				if err != nil {
					t.Fatalf("failed to read the link target: %v", err)
				}
				if !strings.Contains(string(got), `"version": "1.2.3"`) {
					t.Errorf("expected the link's target to hold the saved config, got %q", got)
				}
			})
		}
	}
}

func TestSave_ConfigLinkLeavingThroughAJunctionIsRefused(t *testing.T) {
	sep := string(filepath.Separator)
	tests := []struct {
		name   string
		target string
		seed   bool
	}{
		{"existing target", "shared" + sep + "notes.json", true},
		{"dangling", "shared" + sep + "notes.json", false},
		// shared leads to outside/sub, so ".." is outside.
		{"parent of the junction", "shared" + sep + ".." + sep + "notes.json", true},
		{"parent of the junction dangling", "shared" + sep + ".." + sep + "notes.json", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newJunctionLayout(t)
			sub := filepath.Join(l.outside, "sub")
			if err := os.Mkdir(sub, 0750); err != nil {
				t.Fatalf("failed to create %s: %v", sub, err)
			}
			leadsTo, reached := l.outside, filepath.Join(l.outside, "notes.json")
			if strings.Contains(tt.target, "..") {
				leadsTo = sub
			}
			junctionOrStandIn(t, leadsTo, filepath.Join(l.project, "shared"))
			if tt.seed {
				if err := os.WriteFile(reached, []byte("keep\n"), 0600); err != nil {
					t.Fatalf("failed to seed the link target: %v", err)
				}
			}
			linkOrSkip(t, tt.target, filepath.Join(l.project, ConfigFileName))

			err := (&Config{Version: "1.0.0"}).Save(l.project)

			if err == nil || !strings.Contains(err.Error(), "outside the folder that holds it") {
				t.Errorf("expected Save to refuse the link, got %v", err)
			}
			got, readErr := os.ReadFile(reached)
			switch {
			case tt.seed && (readErr != nil || string(got) != "keep\n"):
				t.Errorf("expected the link's target to be unchanged, got %q, %v", got, readErr)
			case !tt.seed && !errors.Is(readErr, fs.ErrNotExist):
				t.Errorf("expected no file at %s, read returned %v", reached, readErr)
			}
		})
	}
}

func TestSave_ConfigLinkCycleReturnsError(t *testing.T) {
	dir := t.TempDir()
	linkOrSkip(t, "second.json", filepath.Join(dir, ConfigFileName))
	linkOrSkip(t, ConfigFileName, filepath.Join(dir, "second.json"))

	err := (&Config{}).Save(dir)

	if err == nil || !strings.Contains(err.Error(), "too many levels of symlinks") {
		t.Fatalf("expected a symlink-cycle error, got %v", err)
	}
}

func TestWriteFileAtomic_ReadOnlyTargetIsRefusedAndKept(t *testing.T) {
	// os.WriteFile fails on a read-only file. A rename needs only directory
	// write permission, so without an explicit check the atomic write would
	// silently replace a file the user made read-only.
	dir := t.TempDir()
	path := filepath.Join(dir, "target.json")
	previous := []byte("read-only content")
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatalf("failed to seed file: %v", err)
	}
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatalf("failed to make file read-only: %v", err)
	}
	// Restore write permission so TempDir cleanup can remove it on Windows.
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Skip("read-only permission is not enforced for this user (e.g. root)")
	}

	err := WriteFileAtomic(path, []byte("new"), 0600)

	if err == nil {
		t.Fatal("expected an error writing a read-only file, got nil")
	}
	if !os.IsPermission(err) {
		t.Errorf("expected a permission error, got %v", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("failed to read file: %v", readErr)
	}
	if string(got) != string(previous) {
		t.Errorf("read-only file content changed: got %q, want %q", got, previous)
	}
	assertOnlyEntry(t, dir, "target.json")
}

// ============================================================================
// AddFieldMetadata Tests
// ============================================================================

func TestConfig_AddFieldMetadata_NewField(t *testing.T) {
	// ARRANGE: Config without metadata
	cfg := &Config{
		Project: Project{Owner: "test", Number: 1},
	}

	field := FieldMetadata{
		Name:     "PRD",
		ID:       "PVTF_test",
		DataType: "TEXT",
	}

	// ACT: Add field metadata
	cfg.AddFieldMetadata(field)

	// ASSERT: Metadata created and field added
	if cfg.Metadata == nil {
		t.Fatal("Expected metadata to be created")
	}
	if len(cfg.Metadata.Fields) != 1 {
		t.Fatalf("Expected 1 field, got %d", len(cfg.Metadata.Fields))
	}
	if cfg.Metadata.Fields[0].Name != "PRD" {
		t.Errorf("Expected field name 'PRD', got '%s'", cfg.Metadata.Fields[0].Name)
	}
}

func TestConfig_AddFieldMetadata_UpdateExisting(t *testing.T) {
	// ARRANGE: Config with existing field
	cfg := &Config{
		Project: Project{Owner: "test", Number: 1},
		Metadata: &Metadata{
			Fields: []FieldMetadata{
				{Name: "PRD", ID: "old-id", DataType: "TEXT"},
			},
		},
	}

	updatedField := FieldMetadata{
		Name:     "PRD",
		ID:       "new-id",
		DataType: "TEXT",
	}

	// ACT: Add same field with different ID
	cfg.AddFieldMetadata(updatedField)

	// ASSERT: Field updated, not duplicated
	if len(cfg.Metadata.Fields) != 1 {
		t.Fatalf("Expected 1 field (no duplicates), got %d", len(cfg.Metadata.Fields))
	}
	if cfg.Metadata.Fields[0].ID != "new-id" {
		t.Errorf("Expected field ID 'new-id', got '%s'", cfg.Metadata.Fields[0].ID)
	}
}

func TestConfig_AddFieldMetadata_ReplaceKeepsUnmodeledKeys(t *testing.T) {
	// ARRANGE: A loaded config whose cached field entry carries an unmodeled key
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	original := `{
  "project": {"owner": "test", "number": 1},
  "metadata": {
    "fields": [
      {"name": "Status", "id": "old-id", "data_type": "SINGLE_SELECT", "future_key": "keep-me"}
    ]
  }
}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	// ACT: Replace the entry with a freshly built one of the same name, and save
	cfg.AddFieldMetadata(FieldMetadata{Name: "Status", ID: "new-id", DataType: "SINGLE_SELECT"})
	if err := cfg.Save(dir); err != nil {
		t.Fatalf("failed to save config: %v", err)
	}

	// ASSERT: The serialized entry is the new one and still has the unmodeled key
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read saved config: %v", err)
	}
	var got struct {
		Metadata struct {
			Fields []map[string]any `json:"fields"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(saved, &got); err != nil {
		t.Fatalf("failed to parse saved config: %v", err)
	}
	if len(got.Metadata.Fields) != 1 {
		t.Fatalf("Expected 1 field, got %d", len(got.Metadata.Fields))
	}
	entry := got.Metadata.Fields[0]
	if entry["id"] != "new-id" {
		t.Errorf("Expected field ID 'new-id', got %v", entry["id"])
	}
	if entry["future_key"] != "keep-me" {
		t.Errorf("Expected unmodeled key future_key to be 'keep-me', got %v", entry["future_key"])
	}
}

func TestConfig_AddFieldMetadata_MultipleFields(t *testing.T) {
	// ARRANGE: Empty config
	cfg := &Config{
		Project: Project{Owner: "test", Number: 1},
	}

	// ACT: Add multiple fields
	cfg.AddFieldMetadata(FieldMetadata{Name: "Field1", ID: "F1", DataType: "TEXT"})
	cfg.AddFieldMetadata(FieldMetadata{Name: "Field2", ID: "F2", DataType: "NUMBER"})
	cfg.AddFieldMetadata(FieldMetadata{Name: "Field3", ID: "F3", DataType: "SINGLE_SELECT"})

	// ASSERT: All fields added
	if len(cfg.Metadata.Fields) != 3 {
		t.Fatalf("Expected 3 fields, got %d", len(cfg.Metadata.Fields))
	}
}

func TestConfig_AddFieldMetadata_WithOptions(t *testing.T) {
	// ARRANGE: Empty config
	cfg := &Config{
		Project: Project{Owner: "test", Number: 1},
	}

	field := FieldMetadata{
		Name:     "Environment",
		ID:       "PVTSSF_test",
		DataType: "SINGLE_SELECT",
		Options: []OptionMetadata{
			{Name: "Development", ID: "opt1"},
			{Name: "Production", ID: "opt2"},
		},
	}

	// ACT: Add field with options
	cfg.AddFieldMetadata(field)

	// ASSERT: Options preserved
	if len(cfg.Metadata.Fields[0].Options) != 2 {
		t.Fatalf("Expected 2 options, got %d", len(cfg.Metadata.Fields[0].Options))
	}
	if cfg.Metadata.Fields[0].Options[0].Name != "Development" {
		t.Errorf("Expected first option 'Development', got '%s'", cfg.Metadata.Fields[0].Options[0].Name)
	}
}

// ============================================================================
// IsIDPF Tests
// ============================================================================

func TestConfig_IsIDPF_WithIDPF(t *testing.T) {
	cfg := &Config{Framework: "IDPF"}
	if !cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return true for 'IDPF'")
	}
}

func TestConfig_IsIDPF_WithLowercase(t *testing.T) {
	cfg := &Config{Framework: "idpf"}
	if !cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return true for 'idpf'")
	}
}

func TestConfig_IsIDPF_WithNone(t *testing.T) {
	cfg := &Config{Framework: "none"}
	if cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return false for 'none'")
	}
}

// The IsIDPF doc comment states that an empty framework returns false: IsIDPF
// applies no default (#983).
func TestConfig_IsIDPF_WithEmpty(t *testing.T) {
	cfg := &Config{Framework: ""}
	if cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return false for empty string, as its doc comment states")
	}
}

func TestConfig_IsIDPF_WithIDPFAgile(t *testing.T) {
	cfg := &Config{Framework: "IDPF-Agile"}
	if !cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return true for 'IDPF-Agile'")
	}
}

func TestConfig_IsIDPF_WithIDPFAgileLowercase(t *testing.T) {
	cfg := &Config{Framework: "idpf-agile"}
	if !cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return true for 'idpf-agile'")
	}
}

func TestConfig_IsIDPF_WithMixedCase(t *testing.T) {
	cfg := &Config{Framework: "Idpf"}
	if !cfg.IsIDPF() {
		t.Error("Expected IsIDPF() to return true for 'Idpf'")
	}
}

// ============================================================================
// Temp File Handling Tests
// ============================================================================

// resolvedPath returns p with symlinks resolved. os.Getwd reports the resolved
// path, so on macOS a t.TempDir() under /var comes back as /private/var; both
// sides of a path comparison are resolved so the check holds on every OS (#930).
func resolvedPath(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("Failed to resolve %s: %v", p, err)
	}
	return resolved
}

func TestGetTempDir_CreatesTmpDirectory(t *testing.T) {
	// ARRANGE: Create temp dir with config file and change to it
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Get temp dir
	tempDir, err := GetTempDir()

	// ASSERT: Temp dir created
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	expectedPath := filepath.Join(testDir, TempDirName)
	if resolvedPath(t, tempDir) != resolvedPath(t, expectedPath) {
		t.Errorf("Expected temp dir '%s', got '%s'", expectedPath, tempDir)
	}

	// Verify directory exists
	info, err := os.Stat(tempDir)
	if err != nil {
		t.Fatalf("Temp directory should exist: %v", err)
	}
	if !info.IsDir() {
		t.Error("Expected temp path to be a directory")
	}
}

func TestGetTempDir_AddsToGitignore(t *testing.T) {
	// ARRANGE: Create temp dir with config file
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Get temp dir (should create .gitignore entry)
	_, err = GetTempDir()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: .gitignore contains tmp/
	gitignorePath := filepath.Join(testDir, ".gitignore")
	data, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Expected .gitignore to be created: %v", err)
	}

	content := string(data)
	if content != "tmp/\n" {
		t.Errorf("Expected .gitignore to contain 'tmp/', got '%s'", content)
	}
}

func TestGetTempDir_DoesNotDuplicateGitignoreEntry(t *testing.T) {
	// ARRANGE: Create temp dir with config file and existing .gitignore
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	gitignorePath := filepath.Join(testDir, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("tmp/\n"), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Get temp dir twice
	_, _ = GetTempDir()
	_, _ = GetTempDir()

	// ASSERT: .gitignore still only has one entry
	data, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	content := string(data)
	if content != "tmp/\n" {
		t.Errorf("Expected .gitignore to contain only one 'tmp/' entry, got '%s'", content)
	}
}

func TestGetTempDir_AppendsToExistingGitignore(t *testing.T) {
	// ARRANGE: Create temp dir with config file and existing .gitignore with other entries
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	gitignorePath := filepath.Join(testDir, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("node_modules/\n.env\n"), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Get temp dir
	_, err = GetTempDir()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: .gitignore has original entries plus tmp/
	data, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	content := string(data)
	expected := "node_modules/\n.env\ntmp/\n"
	if content != expected {
		t.Errorf("Expected .gitignore content '%s', got '%s'", expected, content)
	}
}

func TestCreateTempFile_CreatesFileInTmpDir(t *testing.T) {
	// ARRANGE: Create temp dir with config file
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Create temp file
	file, err := CreateTempFile("test-*.txt")
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()

	// ASSERT: File is in tmp directory
	expectedDir := filepath.Join(testDir, TempDirName)
	if resolvedPath(t, filepath.Dir(file.Name())) != resolvedPath(t, expectedDir) {
		t.Errorf("Expected file in '%s', got '%s'", expectedDir, filepath.Dir(file.Name()))
	}

	// Verify file exists
	if _, err := os.Stat(file.Name()); err != nil {
		t.Errorf("Temp file should exist: %v", err)
	}
}

func TestCreateTempFile_UsesPattern(t *testing.T) {
	// ARRANGE: Create temp dir with config file
	testDir := t.TempDir()
	configPath := filepath.Join(testDir, ConfigFileName)
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Create temp file with pattern
	file, err := CreateTempFile("gh-pmu-issue-*.md")
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()

	// ASSERT: File name matches pattern
	filename := filepath.Base(file.Name())
	if len(filename) < len("gh-pmu-issue-.md") {
		t.Errorf("Filename should be longer than pattern base, got '%s'", filename)
	}
	if filename[:13] != "gh-pmu-issue-" {
		t.Errorf("Filename should start with 'gh-pmu-issue-', got '%s'", filename)
	}
	if filename[len(filename)-3:] != ".md" {
		t.Errorf("Filename should end with '.md', got '%s'", filename)
	}
}

func TestGetTempDir_NoConfigFile_ReturnsError(t *testing.T) {
	// ARRANGE: Empty temp dir with no config file
	testDir := t.TempDir()

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Try to get temp dir
	_, err = GetTempDir()

	// ASSERT: Error returned
	if err == nil {
		t.Fatal("Expected error when no config file exists, got nil")
	}
}

// A cloned repository can ship .gitignore as a link, and tmp/ must not be
// appended to the file it leads to (#1164).
func TestGetTempDir_LinkedGitignoreIsNotWritten(t *testing.T) {
	testDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(testDir, ConfigFileName), []byte(`{"project":{"owner":"test","number":1}}`), 0600); err != nil {
		t.Fatalf("Failed to create config file: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep\n"), 0600); err != nil {
		t.Fatalf("Failed to create the link target: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(testDir, ".gitignore")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}

	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr.txt"))
	if err != nil {
		t.Fatalf("Failed to create the stderr capture: %v", err)
	}
	defer func() { _ = stderr.Close() }()
	originalStderr := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = originalStderr }()

	_, tempErr := GetTempDir()

	os.Stderr = originalStderr
	if tempErr != nil {
		t.Fatalf("Expected no error, got: %v", tempErr)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("Failed to read the link target: %v", err)
	}
	if string(data) != "keep\n" {
		t.Errorf("Expected the file outside the project to be unchanged, got %q", data)
	}
	warning, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatalf("Failed to read the stderr capture: %v", err)
	}
	if !strings.Contains(string(warning), "Warning: could not update .gitignore") || !strings.Contains(string(warning), ".gitignore is a link") {
		t.Errorf("Expected a warning that .gitignore is a link, got %q", warning)
	}
}

// irregularInfo stands in for what Lstat gives for a Windows junction or
// another reparse point that is not a symlink.
type irregularInfo struct{ fs.FileInfo }

func (irregularInfo) Mode() fs.FileMode { return fs.ModeIrregular }
func (irregularInfo) IsDir() bool       { return false }

// useIrregularPath makes refuseLink see an irregular file, for which Readlink
// answers with readErr.
func useIrregularPath(t *testing.T, readErr error) {
	t.Helper()
	origLstat, origReadlink := linkLstat, linkReadlink
	t.Cleanup(func() { linkLstat, linkReadlink = origLstat, origReadlink })
	linkLstat = func(string) (fs.FileInfo, error) { return irregularInfo{}, nil }
	linkReadlink = func(string) (string, error) { return "target", readErr }
}

func TestRefuseLink_RefusesWindowsJunction(t *testing.T) {
	useIrregularPath(t, nil)

	err := refuseLink(TempDirName)

	if err == nil || !strings.Contains(err.Error(), "tmp is a link") {
		t.Errorf("expected a junction to be refused, got error: %v", err)
	}
}

// A cloud placeholder is a reparse point too, but no link: Readlink answers
// ENOENT for it.
func TestRefuseLink_AllowsReparsePointThatIsNoLink(t *testing.T) {
	useIrregularPath(t, syscall.ENOENT)

	if err := refuseLink(TempDirName); err != nil {
		t.Errorf("expected a reparse point that is no link to be allowed, got: %v", err)
	}
}

func TestCreateTempFile_NoConfigFile_ReturnsError(t *testing.T) {
	// ARRANGE: Empty temp dir with no config file
	testDir := t.TempDir()

	// Save current dir and change to test dir
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Failed to get current dir: %v", err)
	}
	if err := os.Chdir(testDir); err != nil {
		t.Fatalf("Failed to change to test dir: %v", err)
	}
	defer func() { _ = os.Chdir(originalDir) }()

	// ACT: Try to create temp file
	_, err = CreateTempFile("test-*.txt")

	// ASSERT: Error returned
	if err == nil {
		t.Fatal("Expected error when no config file exists, got nil")
	}
}

func TestEnsureGitignore_HandlesNoTrailingNewline(t *testing.T) {
	// ARRANGE: Create temp dir with .gitignore without trailing newline
	testDir := t.TempDir()
	gitignorePath := filepath.Join(testDir, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("node_modules/"), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	// ACT: Call ensureGitignore
	err := ensureGitignore(testDir)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: .gitignore has newline before tmp/
	data, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	content := string(data)
	expected := "node_modules/\ntmp/\n"
	if content != expected {
		t.Errorf("Expected .gitignore content '%s', got '%s'", expected, content)
	}
}

func TestEnsureGitignore_RecognizesTmpWithoutSlash(t *testing.T) {
	// ARRANGE: Create temp dir with .gitignore containing "tmp" without slash
	testDir := t.TempDir()
	gitignorePath := filepath.Join(testDir, ".gitignore")
	if err := os.WriteFile(gitignorePath, []byte("tmp\n"), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	// ACT: Call ensureGitignore
	err := ensureGitignore(testDir)
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: .gitignore is not modified (tmp already present)
	data, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	content := string(data)
	if content != "tmp\n" {
		t.Errorf("Expected .gitignore to remain unchanged, got '%s'", content)
	}
}

// ============================================================================
// Config File Protection Test
// ============================================================================

// TestRealConfigFileNotCorrupted verifies that the real .gh-pmu.json file
// at the project root has not been corrupted by tests writing test data to it.
// This test acts as a canary to detect when test isolation fails.
func TestRealConfigFileNotCorrupted(t *testing.T) {
	// Find the real config file at project root
	cwd, err := os.Getwd()
	if err != nil {
		t.Skipf("Could not get current directory: %v", err)
	}

	// Walk up to find project root (where .gh-pmu.json should be)
	configPath, err := FindConfigFile(cwd)
	if err != nil {
		t.Skipf("No .gh-pmu.json found in path: %v", err)
	}

	// Read the config file
	content, err := os.ReadFile(configPath)
	if err != nil {
		t.Skipf("Could not read config file: %v", err)
	}

	// Verify it contains the real project owner, not test data
	if strings.Contains(string(content), "testowner") {
		t.Error("Real .gh-pmu.json contains 'testowner' - tests have corrupted the config file! " +
			"Tests that call cfg.Save() must use setupBranchTestDir for isolation.")
	}

	// Verify it contains expected owner (org renamed rubrical-works -> rubrical-worker)
	if !strings.Contains(string(content), "rubrical-worker") {
		t.Error("Real config does not contain 'rubrical-worker' - the config may be corrupted")
	}
}

func TestSave_WritesJSONOnly(t *testing.T) {
	tmpDir := t.TempDir()
	jsonPath := filepath.Join(tmpDir, ConfigFileName)

	cfg := &Config{
		Project: Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT: Save config
	err := cfg.Save(filepath.Dir(jsonPath))
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// ASSERT: JSON file exists
	if _, err := os.Stat(jsonPath); os.IsNotExist(err) {
		t.Error("Expected .gh-pmu.json to exist")
	}

	// ASSERT: YAML companion NOT created
	yamlPath := filepath.Join(tmpDir, ".gh-pmu.yml")
	if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
		t.Error("Expected .gh-pmu.yml to NOT be created by Save()")
	}
}

func TestSave_OmitsReleaseKey(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &Config{
		Project: Project{
			Owner:  "test-owner",
			Number: 1,
		},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT: Save a config that sets no release configuration
	if err := cfg.Save(tmpDir); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	jsonData, err := os.ReadFile(filepath.Join(tmpDir, ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to read JSON file: %v", err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(jsonData, &raw); err != nil {
		t.Fatalf("Saved config is not valid JSON: %v", err)
	}

	// ASSERT: no release key at all. A non-pointer struct tagged omitempty is
	// not omitted by encoding/json, so a dead release block would surface here
	// as "release": {} in every config the tool writes.
	if _, ok := raw["release"]; ok {
		t.Errorf("Saved config must not contain a release key, got: %s", string(jsonData))
	}
}

func TestSave_JSONContainsExpectedData(t *testing.T) {
	tmpDir := t.TempDir()
	jsonPath := filepath.Join(tmpDir, ConfigFileName)

	cfg := &Config{
		Project: Project{
			Owner:  "test-owner",
			Number: 42,
		},
		Repositories: []string{"test-owner/test-repo"},
		Framework:    "IDPF-Agile",
	}

	// ACT: Save config
	if err := cfg.Save(filepath.Dir(jsonPath)); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// ASSERT: JSON contains expected fields
	jsonData, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read JSON file: %v", err)
	}

	jsonStr := string(jsonData)
	if !strings.Contains(jsonStr, "test-owner") {
		t.Error("JSON file should contain project owner")
	}
	if !strings.Contains(jsonStr, "42") {
		t.Error("JSON file should contain project number")
	}
	if !strings.Contains(jsonStr, "IDPF-Agile") {
		t.Error("JSON file should contain framework")
	}
}

func TestFindConfigFile_JSONTakesPrecedence(t *testing.T) {
	tmpDir := t.TempDir()

	// Create both files
	yamlPath := filepath.Join(tmpDir, ".gh-pmu.yml")
	jsonPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(yamlPath, []byte("project:\n  owner: yaml-owner\n  number: 1\n"), 0644); err != nil {
		t.Fatalf("Failed to write YAML: %v", err)
	}
	if err := os.WriteFile(jsonPath, []byte(`{"project":{"owner":"json-owner","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to write JSON: %v", err)
	}

	// ACT: FindConfigFile should find JSON (primary)
	found, err := FindConfigFile(tmpDir)
	if err != nil {
		t.Fatalf("FindConfigFile failed: %v", err)
	}

	if !strings.HasSuffix(found, ".gh-pmu.json") {
		t.Errorf("Expected JSON to take precedence, got: %s", found)
	}
}

// ============================================================================
// ensureGitignore Tests
// ============================================================================

func TestEnsureGitignore_CreatesNewFile(t *testing.T) {
	tmpDir := t.TempDir()

	err := ensureGitignore(tmpDir)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	content, err := os.ReadFile(filepath.Join(tmpDir, ".gitignore"))
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	if !strings.Contains(string(content), TempDirName+"/") {
		t.Errorf("Expected .gitignore to contain '%s/', got: %s", TempDirName, string(content))
	}
}

func TestEnsureGitignore_EntryAlreadyPresent_NoOp(t *testing.T) {
	tmpDir := t.TempDir()
	gitignorePath := filepath.Join(tmpDir, ".gitignore")

	// Pre-create .gitignore with the entry
	original := "node_modules/\n" + TempDirName + "/\n"
	if err := os.WriteFile(gitignorePath, []byte(original), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	err := ensureGitignore(tmpDir)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	content, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	// Should be unchanged
	if string(content) != original {
		t.Errorf("Expected .gitignore unchanged, got: %s", string(content))
	}
}

func TestEnsureGitignore_AppendsToExistingFile(t *testing.T) {
	tmpDir := t.TempDir()
	gitignorePath := filepath.Join(tmpDir, ".gitignore")

	// Pre-create .gitignore without the entry
	if err := os.WriteFile(gitignorePath, []byte("node_modules/\n"), 0644); err != nil {
		t.Fatalf("Failed to create .gitignore: %v", err)
	}

	err := ensureGitignore(tmpDir)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	content, err := os.ReadFile(gitignorePath)
	if err != nil {
		t.Fatalf("Failed to read .gitignore: %v", err)
	}

	if !strings.Contains(string(content), TempDirName+"/") {
		t.Errorf("Expected .gitignore to contain '%s/', got: %s", TempDirName, string(content))
	}
	// Should still have the original content
	if !strings.Contains(string(content), "node_modules/") {
		t.Errorf("Expected .gitignore to still contain 'node_modules/', got: %s", string(content))
	}
}

// failingWriteCloser fails Write or Close with the given errors.
type failingWriteCloser struct {
	writeErr error
	closeErr error
	closed   bool
}

func (f *failingWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}

func (f *failingWriteCloser) Close() error {
	f.closed = true
	return f.closeErr
}

func TestAppendAndClose_CloseFailureIsReturned(t *testing.T) {
	closeErr := errors.New("disk quota exceeded")

	err := appendAndClose(&failingWriteCloser{closeErr: closeErr}, "tmp/\n")

	if !errors.Is(err, closeErr) {
		t.Fatalf("expected the close failure to be returned, got: %v", err)
	}
}

func TestAppendAndClose_WriteFailureWinsAndFileIsClosed(t *testing.T) {
	writeErr := errors.New("write failed")
	file := &failingWriteCloser{writeErr: writeErr, closeErr: errors.New("close failed")}

	err := appendAndClose(file, "tmp/\n")

	if !errors.Is(err, writeErr) {
		t.Fatalf("expected the write failure to be returned, got: %v", err)
	}
	if !file.closed {
		t.Error("expected the file to be closed after a failed write")
	}
}

func TestRefreshVersion_StaleVersion_RewritesToCurrent(t *testing.T) {
	// ARRANGE: config stamped by an older binary
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)
	jsonContent := `{"version":"1.1.0","project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0644); err != nil {
		t.Fatalf("Failed to write JSON config: %v", err)
	}

	// ACT
	wrote, err := RefreshVersion(testDir, "1.5.3")

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !wrote {
		t.Error("Expected RefreshVersion to report a write for a stale version")
	}

	cfg, err := Load(jsonPath)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if cfg.Version != "1.5.3" {
		t.Errorf("Expected version to be rewritten to '1.5.3', got '%s'", cfg.Version)
	}
}

func TestRefreshVersion_CurrentVersion_NoWriteBytesUnchanged(t *testing.T) {
	// ARRANGE: config already stamped at the running version
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)
	jsonContent := `{"version":"1.5.3","project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0644); err != nil {
		t.Fatalf("Failed to write JSON config: %v", err)
	}
	before, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	// ACT
	wrote, err := RefreshVersion(testDir, "1.5.3")

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if wrote {
		t.Error("Expected RefreshVersion to report no write when the version already matches")
	}

	// Byte comparison, not mtime: filesystem timestamp granularity makes mtime flaky.
	after, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to re-read config: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("Expected config bytes to be unchanged.\nBefore: %s\nAfter:  %s", before, after)
	}
}

func TestRefreshVersion_PreservesOtherFields(t *testing.T) {
	// ARRANGE: a stale config carrying fields the refresh must not disturb
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)
	jsonContent := `{"version":"1.1.0","project":{"owner":"test-owner","number":7},"repositories":["test-owner/test-repo"],"framework":"IDPF-Agile","acceptance":{"accepted":true,"user":"tester","date":"2026-01-01","version":"1.1.0"}}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0644); err != nil {
		t.Fatalf("Failed to write JSON config: %v", err)
	}

	// ACT
	if _, err := RefreshVersion(testDir, "1.5.3"); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: only the top-level version moved
	cfg, err := Load(jsonPath)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if cfg.Project.Number != 7 || cfg.Project.Owner != "test-owner" {
		t.Errorf("Expected project fields preserved, got owner=%q number=%d", cfg.Project.Owner, cfg.Project.Number)
	}
	if cfg.Framework != "IDPF-Agile" {
		t.Errorf("Expected framework preserved, got %q", cfg.Framework)
	}
	if cfg.Acceptance == nil || cfg.Acceptance.Version != "1.1.0" {
		t.Error("Expected acceptance.version to be left untouched by the top-level version refresh")
	}
}

func TestRefreshVersion_NoConfig_ReturnsErrorWithoutWriting(t *testing.T) {
	// ARRANGE: an uninitialized directory
	testDir := t.TempDir()

	// ACT
	wrote, err := RefreshVersion(testDir, "1.5.3")

	// ASSERT
	if err == nil {
		t.Error("Expected an error when no config file exists")
	}
	if wrote {
		t.Error("Expected no write to be reported when no config file exists")
	}
	if _, statErr := os.Stat(filepath.Join(testDir, ConfigFileName)); !os.IsNotExist(statErr) {
		t.Error("Expected RefreshVersion not to create a config file")
	}
}

// assertTrailingNewline fails unless data ends with exactly one 0x0a.
//
// The assertion is on raw bytes on purpose. Every existing config test reaches
// the file through Load or json.Unmarshal, and a JSON round-trip cannot observe
// a trailing newline at all — the byte is outside the document. That blind spot
// is why the newline could go missing without a single test turning red.
func assertTrailingNewline(t *testing.T, data []byte, what string) {
	t.Helper()
	if len(data) == 0 {
		t.Fatalf("%s: file is empty, expected a trailing newline", what)
	}
	if data[len(data)-1] != '\n' {
		t.Errorf("%s: expected final byte 0x0a, got %#x (tail: %q)", what, data[len(data)-1], tailOf(data))
		// The "exactly one" check below reads the byte before the last one. With
		// no trailing newline at all that byte is the newline MarshalIndent puts
		// before the closing brace, which would report a spurious second failure.
		return
	}
	if len(data) >= 2 && data[len(data)-2] == '\n' {
		t.Errorf("%s: expected exactly one trailing newline, found more than one (tail: %q)", what, tailOf(data))
	}
}

// tailOf returns the last few bytes of data for use in failure messages.
func tailOf(data []byte) string {
	const n = 8
	if len(data) <= n {
		return string(data)
	}
	return string(data[len(data)-n:])
}

func TestSave_WritesExactlyOneTrailingNewline(t *testing.T) {
	// ARRANGE
	testDir := t.TempDir()
	cfg := &Config{
		Version:      "1.5.3",
		Project:      Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT
	if err := cfg.Save(testDir); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// ASSERT
	data, err := os.ReadFile(filepath.Join(testDir, ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to read saved config: %v", err)
	}
	assertTrailingNewline(t, data, "Config.Save")
}

func TestRefreshVersion_WritesExactlyOneTrailingNewline(t *testing.T) {
	// ARRANGE: a stale config written without a trailing newline, so a passing
	// result proves RefreshVersion emitted one rather than preserving one.
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)
	jsonContent := `{"version":"1.1.0","project":{"owner":"test-owner","number":1},"repositories":["test-owner/test-repo"]}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0644); err != nil {
		t.Fatalf("Failed to write JSON config: %v", err)
	}

	// ACT
	wrote, err := RefreshVersion(testDir, "1.5.3")

	// ASSERT
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !wrote {
		t.Fatal("Expected RefreshVersion to report a write for a stale version")
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read refreshed config: %v", err)
	}
	assertTrailingNewline(t, data, "RefreshVersion")
}

func TestRefreshVersion_ChangesOnlyTheVersionValueBytes(t *testing.T) {
	// ARRANGE: seed through Save so the file is already in canonical form.
	// Seeding with hand-written JSON would make the first refresh reformat the
	// whole document, and the test would pass or fail on formatting rather than
	// on what the refresh changed.
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)
	cfg := &Config{
		Version:      "1.1.0",
		Project:      Project{Name: "gh-pmu", Owner: "test-owner", Number: 11, View: 2},
		Repositories: []string{"test-owner/test-repo", "test-owner/other-repo"},
		Framework:    "IDPF-Agile",
		Defaults:     Defaults{Priority: "P2", Status: "Backlog", Labels: []string{"needs-triage"}},
		Fields:       map[string]Field{"status": {Field: "Status", Values: map[string]string{"wip": "In Progress"}}},
	}
	if err := cfg.Save(testDir); err != nil {
		t.Fatalf("Failed to seed config: %v", err)
	}
	before, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read seeded config: %v", err)
	}

	// ACT
	wrote, err := RefreshVersion(testDir, "1.5.3")
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}
	if !wrote {
		t.Fatal("Expected RefreshVersion to report a write for a stale version")
	}

	// ASSERT: the only permitted difference is the version value itself.
	// Comparing raw bytes catches indentation drift, key reordering and a lost
	// trailing newline in one assertion — none of which a JSON round-trip or a
	// field-by-field struct comparison can see.
	after, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read refreshed config: %v", err)
	}
	want := bytes.Replace(before, []byte(`"version": "1.1.0"`), []byte(`"version": "1.5.3"`), 1)
	if bytes.Equal(want, before) {
		t.Fatal("Test setup error: expected version string not found in the seeded config")
	}
	if !bytes.Equal(want, after) {
		t.Errorf("RefreshVersion changed more than the version value.\n--- want ---\n%s\n--- got ---\n%s", want, after)
	}

	// Keys the Config struct does not model are deliberately outside this
	// comparison: Save drops them, which is tracked separately as #910.
}

// configWriteSite is one os.WriteFile call that targets ConfigFileName.
type configWriteSite struct {
	file string
	line int
}

// skipGuardWalkDir reports whether a source-scanning guard walk should skip a
// directory. Vendored and fixture trees are not ours to police, and a
// .tmp-wt-* directory is a /work --concurrent member worktree: another
// checkout of this repository, not new code (#996).
func skipGuardWalkDir(name string) bool {
	switch name {
	case ".git", "vendor", "testdata", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".tmp-wt-")
}

// findConfigWriteSites walks the module for non-test Go files containing an
// os.WriteFile or WriteFileAtomic call whose destination is built from
// ConfigFileName.
//
// The destination is identified by looking a few lines above the call for a
// ConfigFileName reference, which is how all known writers are shaped:
//
//	jsonPath := filepath.Join(dir, ConfigFileName)
//	if err := WriteFileAtomic(jsonPath, jsonData, 0600); err != nil {
func findConfigWriteSites(t *testing.T, root string) []configWriteSite {
	t.Helper()
	const lookback = 5
	var sites []configWriteSite

	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if path != root && skipGuardWalkDir(info.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			// Writers go through WriteFileAtomic since #971; a bare
			// os.WriteFile of the config is still counted so a regression to
			// the truncating write is caught here too.
			if !strings.Contains(line, "os.WriteFile(") && !strings.Contains(line, "WriteFileAtomic(") {
				continue
			}
			start := i - lookback
			if start < 0 {
				start = 0
			}
			if !strings.Contains(strings.Join(lines[start:i+1], "\n"), "ConfigFileName") {
				continue
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				rel = path
			}
			sites = append(sites, configWriteSite{file: filepath.ToSlash(rel), line: i + 1})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Failed to walk %s: %v", root, err)
	}
	return sites
}

func TestNoWriterBypassesTheNewlineEmittingPath(t *testing.T) {
	// The byte assertions above cannot catch this. A fourth writer that
	// marshals and writes .gh-pmu.json inline would leave every one of them
	// green and still strip the trailing newline — which is exactly the defect
	// review caught on this branch, in a different codebase (px-manager#1042).
	//
	// Counting per file rather than pinning line numbers is deliberate: an
	// edit anywhere above a call would shift a pinned line and fail the test
	// for a reason unrelated to what it guards. A new writer changes the count,
	// which is the condition worth failing on.
	want := map[string]int{
		"internal/config/config.go": 1, // Config.Save
		"cmd/init.go":               2, // writeConfig, writeConfigWithMetadata
	}

	sites := findConfigWriteSites(t, filepath.Join("..", ".."))

	got := make(map[string]int, len(want))
	for _, s := range sites {
		got[s.file]++
	}

	for file, n := range got {
		if want[file] == 0 {
			t.Errorf("New writer of %s found at %s — it must route through Config.Save, "+
				"or append '\\n' itself as the existing writers do", ConfigFileName, describeSites(sites, file))
			continue
		}
		if n != want[file] {
			t.Errorf("%s: expected %d writer(s) of %s, found %d at %s",
				file, want[file], ConfigFileName, n, describeSites(sites, file))
		}
	}
	for file, n := range want {
		if got[file] == 0 {
			t.Errorf("%s: expected %d writer(s) of %s, found none — if a writer moved, "+
				"update this guard so it keeps covering it", file, n, ConfigFileName)
		}
	}
}

// describeSites renders the file:line list for one file, for failure messages.
func describeSites(sites []configWriteSite, file string) string {
	var out []string
	for _, s := range sites {
		if s.file == file {
			out = append(out, fmt.Sprintf("%s:%d", s.file, s.line))
		}
	}
	return strings.Join(out, ", ")
}
func TestSave_DoesNotWriteYAMLCompanion(t *testing.T) {
	// ARRANGE: Save a config and verify no YAML companion is created
	testDir := t.TempDir()
	jsonPath := filepath.Join(testDir, ConfigFileName)

	cfg := &Config{
		Version:      "1.4.0",
		Project:      Project{Owner: "test-owner", Number: 1},
		Repositories: []string{"test-owner/test-repo"},
	}

	// ACT: Save config
	err := cfg.Save(filepath.Dir(jsonPath))
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	// ASSERT: JSON file exists
	if _, err := os.Stat(jsonPath); err != nil {
		t.Fatalf("Expected JSON config to exist: %v", err)
	}

	// ASSERT: YAML file NOT created
	yamlPath := filepath.Join(testDir, ".gh-pmu.yml")
	if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
		t.Error("Expected .gh-pmu.yml to NOT be created by Save(), but it exists")
	}
}

// TestLoad_PriorityP0ToP2Config_Unchanged (#955): a config written before P3
// existed — priority values p0–p2 only — loads and validates as before. Adding
// P3 to the defaults introduces no implicit p3 alias and no new requirement.
func TestLoad_PriorityP0ToP2Config_Unchanged(t *testing.T) {
	body := `{
  "project": {"owner": "test", "number": 46},
  "repositories": ["test/repo"],
  "defaults": {"priority": "p2", "status": "backlog"},
  "fields": {
    "priority": {"field": "Priority", "values": {"p0": "P0", "p1": "P1", "p2": "P2"}},
    "status": {"field": "Status", "values": {"backlog": "Backlog"}}
  }
}`
	path := filepath.Join(t.TempDir(), ".gh-pmu.json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
	if got := cfg.Fields["priority"].Values; len(got) != 3 {
		t.Errorf("priority values = %v, want exactly p0–p2", got)
	}
	for _, alias := range []string{"p0", "p1", "p2"} {
		if err := cfg.ValidateFieldValue("priority", alias); err != nil {
			t.Errorf("ValidateFieldValue(priority, %s): %v", alias, err)
		}
	}
	if got := cfg.ResolveFieldValue("priority", cfg.Defaults.Priority); got != "P2" {
		t.Errorf("default priority resolves to %q, want P2", got)
	}
	if err := cfg.ValidateFieldValue("priority", "p3"); err == nil {
		t.Error("p3 must stay invalid for a config that does not declare it")
	}
}

// stubLinkVolumes stands in for Windows' volume names on every platform: a path
// beginning with one of volumes has it as its volume, and so has the folder, as
// folder, when folderVolume is not empty.
func stubLinkVolumes(t *testing.T, folder, folderVolume string, volumes ...string) {
	t.Helper()
	previous := linkVolumeName
	t.Cleanup(func() { linkVolumeName = previous })
	linkVolumeName = func(path string) string {
		if folderVolume != "" && path == folder {
			return filepath.FromSlash(folderVolume)
		}
		for _, volume := range volumes {
			if strings.HasPrefix(path, filepath.FromSlash(volume)) {
				return path[:len(volume)]
			}
		}
		return previous(path)
	}
}

// standInContent is what the local file standing in for one on a share holds.
const standInContent = `{"project":{"owner":"stand-in","number":1}}`

// shippedLink is a project whose .gh-pmu.json is a link that leads, itself or
// through a linked folder, where the test says.
type shippedLink struct {
	project, standIn string
	looked           *[]string // the paths looked up, with forward slashes
	reached          *[]string // the paths the config was statted or read by
}

// recordConfigLookups returns the paths the config is statted or read by.
func recordConfigLookups(t *testing.T) *[]string {
	t.Helper()
	reached := &[]string{}
	previousStat, previousRead := configStat, configReadFile
	t.Cleanup(func() { configStat, configReadFile = previousStat, previousRead })
	configStat = func(name string) (fs.FileInfo, error) {
		*reached = append(*reached, name)
		return previousStat(name)
	}
	configReadFile = func(name string) ([]byte, error) {
		*reached = append(*reached, name)
		return previousRead(name)
	}
	return reached
}

// shipConfigLink ships project/.gh-pmu.json as a link. The link named linked,
// which is .gh-pmu.json or a folder on its way, reads as leading to target. On
// disk the chain ends at a local file, so that a read or a write made through it
// succeeds and is seen.
func shipConfigLink(t *testing.T, linked, target string) shippedLink {
	t.Helper()
	project := resolvedPath(t, t.TempDir())
	outside := resolvedPath(t, t.TempDir())
	standIn := filepath.Join(outside, "x.json")
	if err := os.WriteFile(standIn, []byte(standInContent), 0600); err != nil {
		t.Fatalf("failed to seed the stand-in: %v", err)
	}
	if linked == ConfigFileName {
		linkOrSkip(t, standIn, filepath.Join(project, ConfigFileName))
	} else {
		linkOrSkip(t, outside, filepath.Join(project, linked))
		linkOrSkip(t, filepath.Join(linked, "x.json"), filepath.Join(project, ConfigFileName))
	}

	looked := &[]string{}
	previousLstat, previousReadlink := linkLstat, linkReadlink
	t.Cleanup(func() { linkLstat, linkReadlink = previousLstat, previousReadlink })
	linkLstat = func(name string) (fs.FileInfo, error) {
		*looked = append(*looked, filepath.ToSlash(name))
		return previousLstat(name)
	}
	linkReadlink = func(name string) (string, error) {
		if name == filepath.Join(project, linked) {
			return filepath.FromSlash(target), nil
		}
		return previousReadlink(name)
	}
	return shippedLink{project, standIn, looked, recordConfigLookups(t)}
}

// configAccesses are the ways into .gh-pmu.json: finding it, reading it and the
// two writes.
var configAccesses = []struct {
	name string
	run  func(project string) error
}{
	{"find", func(project string) error {
		_, err := FindConfigFile(project)
		return err
	}},
	{"load", func(project string) error {
		_, err := Load(filepath.Join(project, ConfigFileName))
		return err
	}},
	{"save", func(project string) error {
		return (&Config{}).Save(project)
	}},
	{"atomic write", func(project string) error {
		return WriteFileAtomic(filepath.Join(project, ConfigFileName), []byte("new"), 0600)
	}},
}

// expectRefusedWithoutLookup runs every access against a fresh link from ship
// and expects each to refuse it, with nothing looked up on host and the file
// behind the link unchanged.
func expectRefusedWithoutLookup(t *testing.T, host string, ship func(t *testing.T) shippedLink) {
	t.Helper()
	for _, access := range configAccesses {
		t.Run(access.name, func(t *testing.T) {
			link := ship(t)

			err := access.run(link.project)

			if !errors.Is(err, ErrLinkRootRefused) {
				t.Errorf("expected the link to be refused, got %v", err)
			}
			if len(*link.reached) != 0 {
				t.Errorf("expected the config not to be statted or read, got %v", *link.reached)
			}
			for _, path := range *link.looked {
				if strings.Contains(path, host) {
					t.Errorf("expected nothing to be looked up on %s, got %s", host, path)
				}
			}
			got, readErr := os.ReadFile(link.standIn)
			if readErr != nil || string(got) != standInContent {
				t.Errorf("expected the file behind the link to be unchanged, got %q, %v", got, readErr)
			}
		})
	}
}

// Looking a path up on a share sends a request to its host, which the repository
// that shipped the link chose, so the refusal has to come first (#1181).
func TestConfigLink_ToAnotherShareIsRefusedWithoutLookup(t *testing.T) {
	cases := []struct{ name, linked, target string }{
		{"share", ConfigFileName, "//host/share/x.json"},
		{"long form of a share", ConfigFileName, "//?/UNC/host/share/x.json"},
		{"linked folder on the way", "shared", "//host/share"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectRefusedWithoutLookup(t, "host/share", func(t *testing.T) shippedLink {
				link := shipConfigLink(t, tc.linked, tc.target)
				stubLinkVolumes(t, link.project, "", "//host/share", "//?/UNC")
				return link
			})
		})
	}
}

// A drive letter in a link can be mapped to a share, whose host is looked up
// like any other.
func TestConfigLink_ToADriveNotShownToStayIsRefusedWithoutLookup(t *testing.T) {
	cases := []struct {
		name, share string
		shareErr    error
	}{
		{"drive mapped to another share", "//host/share", nil},
		{"share of the drive unknown", "", errors.New("no network")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectRefusedWithoutLookup(t, "Y:", func(t *testing.T) shippedLink {
				link := shipConfigLink(t, ConfigFileName, "Y:/x.json")
				stubLinkVolumes(t, link.project, "C:", "Y:", "//host/share")
				stubDriveShare(t, map[string]string{"Y:": tc.share}, tc.shareErr)
				return link
			})
		})
	}
}

// stubDriveShare maps each drive letter in shares to its share and leaves any
// other unmapped.
func stubDriveShare(t *testing.T, shares map[string]string, shareErr error) {
	t.Helper()
	previous := linkDriveShare
	t.Cleanup(func() { linkDriveShare = previous })
	SetDriveShare(func(drive string) (string, error) {
		return filepath.FromSlash(shares[drive]), shareErr
	})
}

// A local drive, and the share of the folder that holds the link, are no other
// host, so the link is followed there.
func TestConfigLink_ThatStaysOffOtherHostsIsFollowed(t *testing.T) {
	cases := []struct {
		name, folderVolume, target, walked string
	}{
		{"local drive", "C:", "Y:/x.json", "Y:"},
		{"the folder's share", "//server/share", "//server/share/x.json", "server/share"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			link := shipConfigLink(t, ConfigFileName, tc.target)
			stubLinkVolumes(t, link.project, tc.folderVolume, "Y:", "//server/share")
			stubDriveShare(t, nil, nil)

			_, err := Load(filepath.Join(link.project, ConfigFileName))

			// No file is where the link reads as leading, so the read finds none.
			if errors.Is(err, ErrLinkRootRefused) || !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("expected the link to be followed to a missing file, got %v", err)
			}
			for _, paths := range [][]string{*link.looked, *link.reached} {
				if !strings.Contains(filepath.ToSlash(strings.Join(paths, " ")), tc.walked) {
					t.Errorf("expected the link to be walked and read on %s, got %v", tc.walked, paths)
				}
			}
		})
	}
}

// The user reached the folder that holds the config by their own path, so a
// link on the way to it is not the repository's to refuse.
func TestConfigLink_InAFolderTheUserReachesThroughAShareIsFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a local directory cannot stand in for a share")
	}
	project := resolvedPath(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(project, "real.json"), []byte(standInContent), 0600); err != nil {
		t.Fatalf("failed to seed the target: %v", err)
	}
	linkOrSkip(t, "real.json", filepath.Join(project, ConfigFileName))
	work := filepath.Join(t.TempDir(), "work")
	linkOrSkip(t, "/"+project, work)
	stubLinkVolumes(t, "", "", "/"+filepath.Dir(project))

	err := (&Config{Version: "9.9.9"}).Save(work)

	if err != nil {
		t.Fatalf("expected the save to be written through, got %v", err)
	}
	got, readErr := os.ReadFile(filepath.Join(project, "real.json"))
	if readErr != nil || !strings.Contains(string(got), `"version": "9.9.9"`) {
		t.Errorf("expected the link's target to hold the saved config, got %q, %v", got, readErr)
	}
}

// shipDotDotChain ships project/.gh-pmu.json as a link to "a/../b", where a
// leads to sub/dir. Following a before the ".." reaches sub/b. Canceling it
// against a as text reaches project/b, a link to a file that stands in for one
// on a share.
func shipDotDotChain(t *testing.T) (project, standIn string) {
	t.Helper()
	project = resolvedPath(t, t.TempDir())
	standIn = filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(standIn, []byte(standInContent), 0600); err != nil {
		t.Fatalf("failed to seed the stand-in: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(project, "sub", "dir"), 0750); err != nil {
		t.Fatalf("failed to create the subfolder: %v", err)
	}
	separator := string(filepath.Separator)
	linkOrSkip(t, filepath.Join("sub", "dir"), filepath.Join(project, "a"))
	linkOrSkip(t, standIn, filepath.Join(project, "b"))
	// Not filepath.Join, which would cancel "a" against "..".
	linkOrSkip(t, "a"+separator+".."+separator+"b", filepath.Join(project, ConfigFileName))
	return project, standIn
}

// The file written has to be the one that was checked: a second resolution of
// the link can end somewhere the check never looked (#1181).
func TestWriteFileAtomic_ConfigLinkWithDotDotWritesTheFileThatWasChecked(t *testing.T) {
	// Elsewhere a ".." in a link target is resolved by rules this test does
	// not claim to know.
	if runtime.GOOS == "windows" {
		t.Skip("the layout needs a \"..\" that is followed after the link ahead of it")
	}
	for _, tt := range []struct {
		name string
		seed bool // whether sub/b exists before the write
	}{{"existing target", true}, {"missing target", false}} {
		t.Run(tt.name, func(t *testing.T) {
			project, standIn := shipDotDotChain(t)
			checked := filepath.Join(project, "sub", "b")
			if tt.seed {
				if err := os.WriteFile(checked, []byte("old"), 0600); err != nil {
					t.Fatalf("failed to seed the target: %v", err)
				}
			}

			err := WriteFileAtomic(filepath.Join(project, ConfigFileName), []byte("new"), 0600)

			if err != nil {
				t.Fatalf("WriteFileAtomic returned error: %v", err)
			}
			if got, err := os.ReadFile(checked); err != nil || string(got) != "new" {
				t.Errorf("expected sub/b to be written, got %q, %v", got, err)
			}
			if got, err := os.ReadFile(standIn); err != nil || string(got) != standInContent {
				t.Errorf("expected the file behind project/b to be unchanged, got %q, %v", got, err)
			}
		})
	}
}

// A read has to reach the file that was checked too: left to the OS, the link is
// resolved a second time, and need not end at the same place (#1181). Here the
// link on disk leads to other.json and reads as leading to checked.json, which
// stands in for an OS that resolves it unlike the check.
func TestConfigLink_IsReadWhereTheCheckLedNotWhereTheOSWould(t *testing.T) {
	ship := func(t *testing.T, checked string) string {
		t.Helper()
		project := resolvedPath(t, t.TempDir())
		for name, owner := range map[string]string{"other.json": "other", "checked.json": checked} {
			if owner == "" {
				continue
			}
			content := `{"project":{"owner":"` + owner + `","number":1}}`
			if err := os.WriteFile(filepath.Join(project, name), []byte(content), 0600); err != nil {
				t.Fatalf("failed to seed %s: %v", name, err)
			}
		}
		linkOrSkip(t, "other.json", filepath.Join(project, ConfigFileName))
		previous := linkReadlink
		t.Cleanup(func() { linkReadlink = previous })
		linkReadlink = func(name string) (string, error) {
			if name == filepath.Join(project, ConfigFileName) {
				return "checked.json", nil
			}
			return previous(name)
		}
		return project
	}

	t.Run("load", func(t *testing.T) {
		project := ship(t, "checked")

		cfg, err := Load(filepath.Join(project, ConfigFileName))

		if err != nil || cfg.Project.Owner != "checked" {
			t.Fatalf("expected checked.json to be read, got %+v, %v", cfg, err)
		}
	})
	t.Run("find", func(t *testing.T) {
		project := ship(t, "")

		path, err := FindConfigFile(project)

		if err == nil {
			t.Errorf("expected no config, checked.json being missing, got %s", path)
		}
	})
}

// The layout of TestWriteFileAtomic_ConfigLinkWithDotDotWritesTheFileThatWasChecked,
// read: neither the link's own name nor project/b may be handed to the OS.
func TestConfigLink_WithDotDotIsReadByThePathThatWasChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the layout needs a \"..\" that is followed after the link ahead of it")
	}
	for _, access := range configAccesses[:2] { // find and load
		t.Run(access.name, func(t *testing.T) {
			project, _ := shipDotDotChain(t)
			checked := filepath.Join(project, "sub", "b")
			if err := os.WriteFile(checked, []byte(standInContent), 0600); err != nil {
				t.Fatalf("failed to seed the target: %v", err)
			}
			reached := recordConfigLookups(t)

			err := access.run(project)

			if err != nil {
				t.Fatalf("expected sub/b to be reached, got %v", err)
			}
			if len(*reached) != 1 || (*reached)[0] != checked {
				t.Errorf("expected only %s to be looked up, got %v", checked, *reached)
			}
		})
	}
}

// A relative link target starts from the folder the link is really in, not from
// the name that folder was reached by. Here a/link leads to x/y, whose config is
// a link to "../cfg.json": that is x/cfg.json, and canceling "link" against ".."
// as text would give a/cfg.json, an unrelated file (#1173).
func TestWriteFileAtomic_ConfigLinkReachedThroughALinkedFolderWritesTheFileThatIsRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the layout needs a \"..\" that is followed after the link ahead of it")
	}
	configFor := func(owner string) []byte {
		return []byte(`{"project":{"owner":"` + owner + `","number":1}}`)
	}
	root := resolvedPath(t, t.TempDir())
	holder := filepath.Join(root, "x", "y")
	for _, dir := range []string{holder, filepath.Join(root, "a")} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatalf("failed to create %s: %v", dir, err)
		}
	}
	bystander := filepath.Join(root, "a", "cfg.json")
	for path, owner := range map[string]string{filepath.Join(root, "x", "cfg.json"): "before", bystander: "bystander"} {
		if err := os.WriteFile(path, configFor(owner), 0600); err != nil {
			t.Fatalf("failed to seed %s: %v", path, err)
		}
	}
	linked := filepath.Join(root, "a", "link")
	linkOrSkip(t, holder, linked)
	linkOrSkip(t, filepath.Join("..", "cfg.json"), filepath.Join(holder, ConfigFileName))
	path := filepath.Join(linked, ConfigFileName)

	err := WriteFileAtomic(path, configFor("after"), 0600)

	if err != nil {
		t.Fatalf("WriteFileAtomic returned error: %v", err)
	}
	if cfg, err := Load(path); err != nil || cfg.Project.Owner != "after" {
		t.Errorf("expected a read through the link to see the write, got %+v, %v", cfg, err)
	}
	if got, err := os.ReadFile(bystander); err != nil || string(got) != string(configFor("bystander")) {
		t.Errorf("expected a/cfg.json to be unchanged, got %q, %v", got, err)
	}
}

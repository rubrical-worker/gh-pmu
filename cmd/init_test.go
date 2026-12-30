package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/api"
	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/defaults"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
)

func TestInitCommand_Exists(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("init command should exist: %v", err)
	}

	output := buf.String()
	if !bytes.Contains([]byte(output), []byte("init")) {
		t.Error("Expected help output to mention 'init'")
	}
}

func TestWriteConfig_CreatesValidJSON(t *testing.T) {
	// Create temp directory for test
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "test-owner",
		ProjectNumber: 5,
		Repositories:  []string{"test-owner/test-repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	// Verify file was created
	configPath := tmpDir + "/.gh-pmu.json"
	content, err := readFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config file: %v", err)
	}

	// Check content contains expected values (JSON format)
	if !bytes.Contains(content, []byte(`"owner": "test-owner"`)) {
		t.Error("Config should contain owner")
	}
	if !bytes.Contains(content, []byte(`"number": 5`)) {
		t.Error("Config should contain project number")
	}
	if !bytes.Contains(content, []byte("test-owner/test-repo")) {
		t.Error("Config should contain repository")
	}
}

func TestWriteConfig_WithDefaults(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Should have default status field mapping
	if !bytes.Contains(content, []byte(`"status"`)) {
		t.Error("Config should have default status field")
	}
}

func TestWriteConfig_IncludesTriageAndLabels(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectName:   "Test Project",
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Should have project name
	if !bytes.Contains(content, []byte(`"name": "Test Project"`)) {
		t.Error("Config should have project name")
	}

	// Should have triage section
	if !bytes.Contains(content, []byte(`"triage"`)) {
		t.Error("Config should have triage section")
	}

	// Should have estimate triage rule
	if !bytes.Contains(content, []byte(`"estimate"`)) {
		t.Error("Config should have estimate triage rule")
	}
}

// Helper to read file for tests
func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func TestValidateProject_Success(t *testing.T) {
	// Mock client that returns a valid project
	mockClient := &MockAPIClient{
		project: &MockProject{
			ID:    "PVT_test123",
			Title: "Test Project",
		},
	}

	err := validateProject(mockClient, "owner", 1)
	if err != nil {
		t.Errorf("validateProject should succeed for valid project: %v", err)
	}
}

func TestValidateProject_NotFound(t *testing.T) {
	// Mock client that returns not found error
	mockClient := &MockAPIClient{
		err: ErrProjectNotFound,
	}

	err := validateProject(mockClient, "owner", 999)
	if err == nil {
		t.Error("validateProject should fail for non-existent project")
	}
}

// MockProject represents a mock project for testing
type MockProject struct {
	ID    string
	Title string
}

// MockAPIClient is a mock implementation for testing
type MockAPIClient struct {
	project *MockProject
	err     error
}

// GetProject implements ProjectValidator interface
func (m *MockAPIClient) GetProject(owner string, number int) (interface{}, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.project, nil
}

// ErrProjectNotFound is returned when project doesn't exist
var ErrProjectNotFound = fmt.Errorf("project not found")

func TestWriteConfigWithMetadata_IncludesFields(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_test123",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_status",
				Name:     "Status",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt1", Name: "Backlog"},
					{ID: "opt2", Name: "Done"},
				},
			},
			{
				ID:       "PVTF_priority",
				Name:     "Priority",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt3", Name: "High"},
					{ID: "opt4", Name: "Low"},
				},
			},
		},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Should contain metadata section with project ID
	if !bytes.Contains(content, []byte(`"metadata"`)) {
		t.Error("Config should have metadata section")
	}
	if !bytes.Contains(content, []byte("PVT_test123")) {
		t.Error("Config should contain project ID")
	}
	// Should contain field IDs
	if !bytes.Contains(content, []byte("PVTF_status")) {
		t.Error("Config should contain field IDs")
	}
}

// A re-init rewrites .gh-pmu.json; the stored checksum must follow it, or
// gh pmu config verify reports a MISMATCH nothing caused (#972).
func TestWriteConfigWithMetadata_UpdatesStoredChecksum(t *testing.T) {
	tmpDir := t.TempDir()
	if err := integrity.SaveChecksum(tmpDir, "stale-checksum"); err != nil {
		t.Fatalf("Failed to seed checksum: %v", err)
	}

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	metadata := &ProjectMetadata{ProjectID: "PVT_test123"}

	if err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard); err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	want, err := integrity.ComputeChecksum(filepath.Join(tmpDir, config.ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to compute config checksum: %v", err)
	}
	got, err := integrity.LoadChecksum(tmpDir)
	if err != nil {
		t.Fatalf("Failed to load stored checksum: %v", err)
	}
	if got != want {
		t.Errorf("Stored checksum not updated after init write: got %q, want %q", got, want)
	}
}

// A checksum failure after the config is written must not fail the write:
// runInitPostCreate rolls back (deleting the new project) on any error, which
// would leave the written config pointing at a deleted project (#972).
func TestWriteConfigWithMetadata_ChecksumFailure_WarnsWithoutFailing(t *testing.T) {
	tmpDir := t.TempDir()
	// A directory where the checksum file belongs makes the checksum write fail.
	if err := os.Mkdir(filepath.Join(tmpDir, integrity.ChecksumFileName), 0755); err != nil {
		t.Fatalf("Failed to create blocking directory: %v", err)
	}
	// The warning must land on the writer the caller passes (runInitPostCreate
	// passes in.ErrOut), not on a process-wide stream.
	var warn bytes.Buffer

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	metadata := &ProjectMetadata{ProjectID: "PVT_test123"}

	if err := writeConfigWithMetadata(tmpDir, cfg, metadata, &warn); err != nil {
		t.Fatalf("Expected a checksum failure not to fail the config write, got: %v", err)
	}
	if !strings.Contains(warn.String(), "checksum could not be updated") {
		t.Errorf("Expected the checksum warning on the writer passed in, got: %q", warn.String())
	}
	if _, err := os.Stat(filepath.Join(tmpDir, config.ConfigFileName)); err != nil {
		t.Errorf("Expected the config file to be written: %v", err)
	}
}

func TestWriteConfigWithMetadata_EmptyMetadata(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectName:   "Test",
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	// Empty metadata with no fields
	metadata := &ProjectMetadata{
		ProjectID: "PVT_empty",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed with empty fields: %v", err)
	}

	content, err := readFile(tmpDir + "/.gh-pmu.json")
	if err != nil {
		t.Fatalf("Failed to read config file: %v", err)
	}

	// Should still have metadata section
	if !bytes.Contains(content, []byte(`"metadata"`)) {
		t.Error("Config should have metadata section even with empty fields")
	}
	if !bytes.Contains(content, []byte("PVT_empty")) {
		t.Error("Config should contain project ID")
	}
}

func TestWriteConfigWithMetadata_FieldOptions(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_size",
				Name:     "Size",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "size_xs", Name: "XS"},
					{ID: "size_s", Name: "S"},
					{ID: "size_m", Name: "M"},
					{ID: "size_l", Name: "L"},
					{ID: "size_xl", Name: "XL"},
				},
			},
		},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Check all options are written
	options := []string{"XS", "S", "M", "L", "XL"}
	for _, opt := range options {
		if !bytes.Contains(content, []byte(opt)) {
			t.Errorf("Config should contain option %q", opt)
		}
	}
}

func TestWriteConfig_FilePermissions(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	// Check file exists and is readable
	info, err := os.Stat(tmpDir + "/.gh-pmu.json")
	if err != nil {
		t.Fatalf("Failed to stat config file: %v", err)
	}

	// File should not be a directory
	if info.IsDir() {
		t.Error("Config file should not be a directory")
	}

	// File should have some content
	if info.Size() == 0 {
		t.Error("Config file should not be empty")
	}
}

// TestWriteConfig_DoesNotCreateYAML verifies init only writes .gh-pmu.json
func TestWriteConfig_DoesNotCreateYAML(t *testing.T) {
	tmpDir := t.TempDir()
	protectRepoRoot.Store(false)
	defer protectRepoRoot.Store(true)

	cfg := &InitConfig{
		ProjectOwner:  "test-owner",
		ProjectNumber: 1,
		Repositories:  []string{"test-owner/test-repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	// .gh-pmu.json should exist
	if _, err := os.Stat(filepath.Join(tmpDir, ".gh-pmu.json")); err != nil {
		t.Errorf("Expected .gh-pmu.json to exist: %v", err)
	}

	// .gh-pmu.yml should NOT exist
	if _, err := os.Stat(filepath.Join(tmpDir, ".gh-pmu.yml")); err == nil {
		t.Error("Expected .gh-pmu.yml to NOT be created, but it exists")
	}
}

// ============================================================================
// writeConfig Error Path Tests (IT-3.4)
// ============================================================================

func TestWriteConfig_InvalidDirectory(t *testing.T) {
	// Try to write to a non-existent directory
	nonExistentDir := "/nonexistent/path/that/does/not/exist"

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(nonExistentDir, cfg)
	if err == nil {
		t.Error("Expected error when writing to non-existent directory")
	}

	// Check error message mentions file write failure
	if !strings.Contains(err.Error(), "failed to write config file") {
		t.Errorf("Expected 'failed to write config file' error, got: %v", err)
	}
}

func TestWriteConfig_ReadOnlyDirectory(t *testing.T) {
	// Skip on Windows as permission handling differs
	if os.Getenv("OS") == "Windows_NT" || strings.Contains(os.Getenv("OS"), "Windows") {
		t.Skip("Skipping permission test on Windows")
	}

	tmpDir := t.TempDir()

	// Make directory read-only
	if err := os.Chmod(tmpDir, 0444); err != nil {
		t.Fatalf("Failed to make directory read-only: %v", err)
	}
	// Restore permissions for cleanup
	defer func() { _ = os.Chmod(tmpDir, 0755) }()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err == nil {
		t.Error("Expected error when writing to read-only directory")
	}
}

func TestWriteConfigWithMetadata_InvalidDirectory(t *testing.T) {
	// Try to write to a non-existent directory
	nonExistentDir := "/nonexistent/path/that/does/not/exist"

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "test-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(nonExistentDir, cfg, metadata, io.Discard)
	if err == nil {
		t.Error("Expected error when writing to non-existent directory")
	}

	// Check error message mentions file write failure
	if !strings.Contains(err.Error(), "failed to write config file") {
		t.Errorf("Expected 'failed to write config file' error, got: %v", err)
	}
}

func TestWriteConfig_EmptyConfig(t *testing.T) {
	tmpDir := t.TempDir()

	// Empty config should still work (though with empty/default values)
	cfg := &InitConfig{}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig with empty config failed: %v", err)
	}

	// Verify file was created
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		t.Error("Config file was not created")
	}
}

func TestWriteConfig_OverwriteExisting(t *testing.T) {
	tmpDir := t.TempDir()

	// Write initial config
	cfg1 := &InitConfig{
		ProjectOwner:  "owner1",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo1"},
	}
	if err := writeConfig(tmpDir, cfg1); err != nil {
		t.Fatalf("Initial writeConfig failed: %v", err)
	}

	// Write second config (should overwrite)
	cfg2 := &InitConfig{
		ProjectOwner:  "owner2",
		ProjectNumber: 2,
		Repositories:  []string{"owner/repo2"},
	}
	if err := writeConfig(tmpDir, cfg2); err != nil {
		t.Fatalf("Second writeConfig failed: %v", err)
	}

	// Read file and verify it has new content
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "owner2") {
		t.Error("Expected config to contain 'owner2' (new value)")
	}
	if strings.Contains(content, "owner1") {
		t.Error("Expected old 'owner1' to be overwritten")
	}
}

func TestWriteConfig_IncludesVersion(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Version field should be present and match the source constant
	expected := getVersion()
	if !bytes.Contains(content, []byte(`"version": "`+expected+`"`)) {
		t.Errorf("Config should contain version: %s, got:\n%s", expected, string(content))
	}
}

func TestWriteConfigWithMetadata_IncludesVersion(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	meta := &ProjectMetadata{
		ProjectID: "test-project-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, meta, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	expected := getVersion()
	if !bytes.Contains(content, []byte(`"version": "`+expected+`"`)) {
		t.Errorf("Config should contain version: %s, got:\n%s", expected, string(content))
	}
}

// writeConfigWithMetadata returns an error for nil metadata rather than
// dereferencing it (#1168). A test that recovers from a nil dereference takes
// a hardware fault, and on Windows the Go runtime can write past the bottom of
// a goroutine stack while it dispatches one. That corrupts the heap of the test
// binary although recover succeeds (golang/go#81238).
func TestWriteConfigWithMetadata_NilMetadataReturnsError(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no project metadata") {
		t.Errorf("expected an error about the missing metadata, got: %v", err)
	}
}

// ============================================================================
// readExistingRaw Tests
// ============================================================================

func TestReadExistingRaw_ValidConfig(t *testing.T) {
	tmpDir := t.TempDir()

	// Write a config file
	configContent := `{"framework":"IDPF","project":{"owner":"test","number":1}}`
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	// Load and verify
	result, err := readExistingRaw(configPath)
	if err != nil {
		t.Fatalf("readExistingRaw failed: %v", err)
	}

	if result.Framework != "IDPF" {
		t.Errorf("Expected framework 'IDPF', got %q", result.Framework)
	}
	if result.Project.Number != 1 {
		t.Errorf("Expected project number 1, got %d", result.Project.Number)
	}
}

func TestReadExistingRaw_NoFramework(t *testing.T) {
	tmpDir := t.TempDir()

	configContent := `{"project":{"owner":"test","number":1}}`
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	result, err := readExistingRaw(configPath)
	if err != nil {
		t.Fatalf("readExistingRaw failed: %v", err)
	}

	if result.Framework != "" {
		t.Errorf("Expected empty framework, got %q", result.Framework)
	}
}

func TestReadExistingRaw_FileNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	// Don't create any config file

	_, err := readExistingRaw(filepath.Join(tmpDir, ".gh-pmu.json"))
	if err == nil {
		t.Error("Expected error for missing config file")
	}
}

func TestReadExistingRaw_InvalidJSON(t *testing.T) {
	tmpDir := t.TempDir()

	configContent := `{not valid json`
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(configContent), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	_, err := readExistingRaw(configPath)
	if err == nil {
		t.Error("Expected error for invalid JSON")
	}
}

// ============================================================================
// isRepoRoot Tests
// ============================================================================

func TestIsRepoRoot_WithGoMod(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a go.mod file
	goModPath := filepath.Join(tmpDir, "go.mod")
	if err := os.WriteFile(goModPath, []byte("module test"), 0644); err != nil {
		t.Fatalf("Failed to create go.mod: %v", err)
	}

	result := isRepoRoot(tmpDir)
	if !result {
		t.Error("Expected isRepoRoot to return true when go.mod exists")
	}
}

func TestIsRepoRoot_WithoutGoMod(t *testing.T) {
	tmpDir := t.TempDir()

	result := isRepoRoot(tmpDir)
	if result {
		t.Error("Expected isRepoRoot to return false when go.mod doesn't exist")
	}
}

func TestIsRepoRoot_InvalidPath(t *testing.T) {
	result := isRepoRoot("/nonexistent/path/12345")
	if result {
		t.Error("Expected isRepoRoot to return false for invalid path")
	}
}

// ============================================================================
// SetRepoRootProtection Tests
// ============================================================================

func TestSetRepoRootProtection_EnablesProtection(t *testing.T) {
	setRepoRootProtectionForTest(t, true)

	tmpDir := t.TempDir()
	// Create go.mod to simulate repo root
	goModPath := filepath.Join(tmpDir, "go.mod")
	if err := os.WriteFile(goModPath, []byte("module test"), 0644); err != nil {
		t.Fatalf("Failed to create go.mod: %v", err)
	}

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != ErrRepoRootProtected {
		t.Errorf("Expected ErrRepoRootProtected, got: %v", err)
	}
}

func TestSetRepoRootProtection_DisabledAllowsWrite(t *testing.T) {
	setRepoRootProtectionForTest(t, false)

	tmpDir := t.TempDir()
	// Create go.mod to simulate repo root
	goModPath := filepath.Join(tmpDir, "go.mod")
	if err := os.WriteFile(goModPath, []byte("module test"), 0644); err != nil {
		t.Fatalf("Failed to create go.mod: %v", err)
	}

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Errorf("Expected write to succeed with protection disabled, got: %v", err)
	}
}

func TestWriteConfigWithMetadata_RepoRootProtection(t *testing.T) {
	setRepoRootProtectionForTest(t, true)

	tmpDir := t.TempDir()
	// Create go.mod to simulate repo root
	goModPath := filepath.Join(tmpDir, "go.mod")
	if err := os.WriteFile(goModPath, []byte("module test"), 0644); err != nil {
		t.Fatalf("Failed to create go.mod: %v", err)
	}

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != ErrRepoRootProtected {
		t.Errorf("Expected ErrRepoRootProtected, got: %v", err)
	}
}

// ============================================================================
// optionNameToAlias Tests (Issue #442)
// ============================================================================

func TestOptionNameToAlias(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple lowercase",
			input:    "Backlog",
			expected: "backlog",
		},
		{
			name:     "space to underscore",
			input:    "In progress",
			expected: "in_progress",
		},
		{
			name:     "multiple spaces",
			input:    "In Review",
			expected: "in_review",
		},
		{
			name:     "emoji prefix with space",
			input:    "🅿️ Parking Lot",
			expected: "parking_lot",
		},
		{
			name:     "emoji prefix no space",
			input:    "🚀Ready",
			expected: "ready",
		},
		{
			name:     "multiple emojis",
			input:    "✅ ✓ Done",
			expected: "done",
		},
		{
			name:     "emoji only",
			input:    "🔥",
			expected: "",
		},
		{
			name:     "already lowercase underscore",
			input:    "in_progress",
			expected: "in_progress",
		},
		{
			name:     "uppercase with underscore",
			input:    "IN_PROGRESS",
			expected: "in_progress",
		},
		{
			name:     "leading and trailing spaces",
			input:    "  Backlog  ",
			expected: "backlog",
		},
		{
			name:     "P0 priority",
			input:    "P0",
			expected: "p0",
		},
		{
			name:     "complex emoji",
			input:    "🏃‍♂️ Running",
			expected: "running",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := optionNameToAlias(tt.input)
			if result != tt.expected {
				t.Errorf("optionNameToAlias(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

// ============================================================================
// buildFieldMappingsFromMetadata Tests (Issue #442)
// ============================================================================

func TestBuildFieldMappingsFromMetadata_StatusField(t *testing.T) {
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_status",
				Name:     "Status",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt1", Name: "Backlog"},
					{ID: "opt2", Name: "In progress"},
					{ID: "opt3", Name: "🅿️ Parking Lot"},
					{ID: "opt4", Name: "Done"},
				},
			},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	// Check status field exists
	status, ok := mappings["status"]
	if !ok {
		t.Fatal("Expected 'status' field mapping")
	}

	if status.Field != "Status" {
		t.Errorf("Expected field name 'Status', got %q", status.Field)
	}

	// Check all values are mapped
	expectedMappings := map[string]string{
		"backlog":     "Backlog",
		"in_progress": "In progress",
		"parking_lot": "🅿️ Parking Lot",
		"done":        "Done",
	}

	for alias, expected := range expectedMappings {
		if actual, ok := status.Values[alias]; !ok {
			t.Errorf("Missing alias %q in status values", alias)
		} else if actual != expected {
			t.Errorf("status.Values[%q] = %q, want %q", alias, actual, expected)
		}
	}
}

func TestBuildFieldMappingsFromMetadata_PriorityField(t *testing.T) {
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_priority",
				Name:     "Priority",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt1", Name: "P0"},
					{ID: "opt2", Name: "P1"},
					{ID: "opt3", Name: "P2"},
					{ID: "opt4", Name: "P3"},
				},
			},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	priority, ok := mappings["priority"]
	if !ok {
		t.Fatal("Expected 'priority' field mapping")
	}

	// Check P3 is included (not hardcoded)
	if _, ok := priority.Values["p3"]; !ok {
		t.Error("Expected 'p3' to be included in priority values")
	}
}

func TestBuildFieldMappingsFromMetadata_FallbackDefaults(t *testing.T) {
	// Empty metadata - should use fallback defaults
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields:    []FieldMetadata{},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	// Should have default status
	status, ok := mappings["status"]
	if !ok {
		t.Fatal("Expected default 'status' field mapping")
	}
	if _, ok := status.Values["backlog"]; !ok {
		t.Error("Expected default 'backlog' in status values")
	}

	// Should have default priority
	priority, ok := mappings["priority"]
	if !ok {
		t.Fatal("Expected default 'priority' field mapping")
	}
	if _, ok := priority.Values["p0"]; !ok {
		t.Error("Expected default 'p0' in priority values")
	}
}

func TestBuildFieldMappingsFromMetadata_NoOptions(t *testing.T) {
	// Fields exist but have no options - should fall back to defaults
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_status",
				Name:     "Status",
				DataType: "SINGLE_SELECT",
				Options:  []OptionMetadata{}, // Empty options
			},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	// Should fall back to default status values
	status := mappings["status"]
	if _, ok := status.Values["backlog"]; !ok {
		t.Error("Expected fallback to default 'backlog' when no options")
	}
}

func TestBuildFieldMappingsFromMetadata_CaseInsensitiveFieldName(t *testing.T) {
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_status",
				Name:     "STATUS", // Uppercase
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt1", Name: "Active"},
				},
			},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	status, ok := mappings["status"]
	if !ok {
		t.Fatal("Expected 'status' field mapping for uppercase 'STATUS'")
	}
	if status.Field != "STATUS" {
		t.Errorf("Expected field name to preserve case 'STATUS', got %q", status.Field)
	}
}

func TestWriteConfigWithMetadata_IncludesParkingLot(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{
				ID:       "PVTF_status",
				Name:     "Status",
				DataType: "SINGLE_SELECT",
				Options: []OptionMetadata{
					{ID: "opt1", Name: "Backlog"},
					{ID: "opt2", Name: "🅿️ Parking Lot"},
					{ID: "opt3", Name: "Done"},
				},
			},
		},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")

	// Should contain parking_lot alias (JSON key format)
	if !bytes.Contains(content, []byte(`"parking_lot"`)) {
		t.Error("Config should contain '\"parking_lot\"' alias")
	}

	// Should contain the original name with emoji
	if !bytes.Contains(content, []byte("Parking Lot")) {
		t.Error("Config should contain 'Parking Lot' value")
	}
}

func TestFindFieldByName(t *testing.T) {
	fields := []api.ProjectField{
		{ID: "1", Name: "Status", DataType: "SINGLE_SELECT"},
		{ID: "2", Name: "Priority", DataType: "SINGLE_SELECT"},
		{ID: "3", Name: "Branch", DataType: "TEXT"},
	}

	tests := []struct {
		name      string
		fieldName string
		wantID    string
		wantNil   bool
	}{
		{
			name:      "find Status field",
			fieldName: "Status",
			wantID:    "1",
			wantNil:   false,
		},
		{
			name:      "find Priority field",
			fieldName: "Priority",
			wantID:    "2",
			wantNil:   false,
		},
		{
			name:      "find Branch field",
			fieldName: "Branch",
			wantID:    "3",
			wantNil:   false,
		},
		{
			name:      "field not found",
			fieldName: "NonExistent",
			wantNil:   true,
		},
		{
			name:      "case sensitive - lowercase",
			fieldName: "status",
			wantNil:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := findFieldByName(fields, tt.fieldName)
			if tt.wantNil {
				if result != nil {
					t.Errorf("findFieldByName() = %v, want nil", result)
				}
			} else {
				if result == nil {
					t.Errorf("findFieldByName() = nil, want field with ID %s", tt.wantID)
				} else if result.ID != tt.wantID {
					t.Errorf("findFieldByName().ID = %s, want %s", result.ID, tt.wantID)
				}
			}
		})
	}
}

func TestFindFieldByName_EmptySlice(t *testing.T) {
	result := findFieldByName([]api.ProjectField{}, "Status")
	if result != nil {
		t.Errorf("findFieldByName() on empty slice = %v, want nil", result)
	}
}

// ============================================================================
// Non-Interactive Mode Tests (Issue #609)
// ============================================================================

func TestInitCommand_NonInteractiveIsDeprecated(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("init --help should work: %v", err)
	}

	// Deprecated flags are hidden from help output
	output := buf.String()
	if strings.Contains(output, "--non-interactive") {
		t.Error("Expected --non-interactive to be hidden from help (deprecated)")
	}
}

func TestInitCommand_HasSourceProjectFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()
	if !strings.Contains(output, "--source-project") {
		t.Error("Expected help output to mention '--source-project'")
	}
}

func TestInitCommand_HasRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()
	if !strings.Contains(output, "--repo") {
		t.Error("Expected help output to mention '--repo'")
	}
}

func TestInitCommand_HasOwnerFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()
	if !strings.Contains(output, "--owner") {
		t.Error("Expected help output to mention '--owner'")
	}
}

func TestInitCommand_HasFrameworkFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()
	if !strings.Contains(output, "--framework") {
		t.Error("Expected help output to mention '--framework'")
	}
}

func TestInitCommand_HasYesFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()
	if !strings.Contains(output, "--yes") {
		t.Error("Expected help output to mention '--yes'")
	}
	if !strings.Contains(output, "-y") {
		t.Error("Expected help output to mention '-y' shorthand")
	}
}

func TestInitOptions_DefaultFramework(t *testing.T) {
	// Verify the default framework is IDPF
	cmd := newInitCommand()

	// Get the framework flag
	frameworkFlag := cmd.Flags().Lookup("framework")
	if frameworkFlag == nil {
		t.Fatal("Expected --framework flag to exist")
	}

	if frameworkFlag.DefValue != "IDPF" {
		t.Errorf("Expected default framework to be 'IDPF', got %q", frameworkFlag.DefValue)
	}
}

func TestInitNonInteractive_MissingSourceProjectFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when --source-project is missing in non-interactive mode")
	}

	// Check error mentions --source-project
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--source-project") {
		t.Errorf("Expected error to mention --source-project, got: %s", errOutput)
	}
}

func TestInitNonInteractive_MissingRepoFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when --repo is missing in non-interactive mode")
	}

	// Check error mentions --repo
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--repo") {
		t.Errorf("Expected error to mention --repo, got: %s", errOutput)
	}
}

func TestInitNonInteractive_MissingBothFlags(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when both --source-project and --repo are missing")
	}

	// Check error mentions both flags
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--source-project") || !strings.Contains(errOutput, "--repo") {
		t.Errorf("Expected error to mention both --source-project and --repo, got: %s", errOutput)
	}
}

func TestInitNonInteractive_InvalidRepoFormat(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5", "--repo", "invalidrepo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error for invalid repo format")
	}

	// Check error mentions format issue
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "owner/repo") && !strings.Contains(errOutput, "invalid repo format") {
		t.Errorf("Expected error to mention format issue, got: %s", errOutput)
	}
}

func TestInitNonInteractive_ExistingConfigWithoutYes(t *testing.T) {
	// Create temp directory with existing config
	tmpDir := t.TempDir()

	// Write existing config
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test"}}`), 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}

	// Change to temp directory for the test
	oldWd, _ := os.Getwd()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("Failed to change directory: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when config exists without --yes flag")
	}

	// Check error mentions --yes or already exists
	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--yes") && !strings.Contains(errOutput, "already exists") {
		t.Errorf("Expected error to mention --yes or already exists, got: %s", errOutput)
	}
}

// #994: a failing init reports its error once. The process stderr is captured
// alongside the command's error output, so a direct os.Stderr write made in
// addition to the returned error (which Cobra prints) shows up as a duplicate.
func TestInit_ExistingConfigWithoutYes_ReportsErrorOnce(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test"}}`), 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}

	oldWd, _ := os.Getwd()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("Failed to change directory: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--source-project", "5", "--repo", "owner/repo"})
	errBuf := new(bytes.Buffer)
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(errBuf)

	oldStderr := os.Stderr
	r, w, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("Failed to create stderr pipe: %v", pipeErr)
	}
	os.Stderr = w
	err := cmd.Execute()
	_ = w.Close()
	os.Stderr = oldStderr
	var processStderr bytes.Buffer
	_, _ = processStderr.ReadFrom(r)
	_ = r.Close()

	if err == nil {
		t.Fatal("Expected error when config exists without --yes flag")
	}
	combined := processStderr.String() + errBuf.String()
	if n := strings.Count(combined, "already exists"); n != 1 {
		t.Errorf("Expected the failure reported exactly once, got %d times in:\n%s", n, combined)
	}
	if !strings.Contains(errBuf.String(), "--yes") {
		t.Errorf("Expected error output to name the --yes remedy, got: %s", errBuf.String())
	}
	resolved, _ := config.FindConfigFile(".")
	if !strings.Contains(errBuf.String(), resolved) {
		t.Errorf("Expected error output to name the config path %q, got: %s", resolved, errBuf.String())
	}
}

// #865 Gap 3 (AC3/AC4): running init from a subdirectory of an initialized project
// detects the parent config (via config.FindConfigFile walking up) and refuses to
// silently create a shadowing nested config.
func TestInitNonInteractive_ParentConfigDetectedFromSubdirectory(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, ".gh-pmu.json"), []byte(`{"project":{"owner":"test","number":1}}`), 0644); err != nil {
		t.Fatalf("Failed to write parent config: %v", err)
	}

	subdir := filepath.Join(tmpDir, "packages", "app")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("Failed to create subdir: %v", err)
	}

	oldWd, _ := os.Getwd()
	if err := os.Chdir(subdir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5", "--repo", "owner/repo"})
	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Expected error when a parent config exists without --yes")
	}
	if !strings.Contains(errBuf.String(), "already exists") {
		t.Errorf("Expected 'already exists' guard from the parent config, got: %s", errBuf.String())
	}
}

func TestInitNonInteractive_ConfigUsesNewProjectNumber(t *testing.T) {
	// Verify that when non-interactive mode creates a project by copying,
	// the config is written with the NEW project number, not the source number.
	tmpDir := t.TempDir()

	// The source project is #30, but the new project should get a different number.
	// We test this by writing config with a known new project number
	// and verifying it doesn't use the source number.
	sourceNumber := 30
	newNumber := 99
	cfg := &InitConfig{
		ProjectName:   "testrepo",
		ProjectOwner:  "testowner",
		ProjectNumber: newNumber, // Must be the NEW project number
		Repositories:  []string{"testowner/testrepo"},
		Framework:     "IDPF",
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_new99",
	}

	err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	// Read the config and verify it uses the new project number
	configData, err := os.ReadFile(filepath.Join(tmpDir, ".gh-pmu.json"))
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	var configFile ConfigFileWithMetadata
	if err := json.Unmarshal(configData, &configFile); err != nil {
		t.Fatalf("Failed to parse config: %v", err)
	}

	if configFile.Project.Number == sourceNumber {
		t.Errorf("Config should use new project number (%d), not source number (%d)", newNumber, sourceNumber)
	}
	if configFile.Project.Number != newNumber {
		t.Errorf("Expected project number %d, got %d", newNumber, configFile.Project.Number)
	}
}

func TestInitNonInteractive_HelpDescribesSourceProjectCopy(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	_ = cmd.Execute()

	output := buf.String()

	// Verify help mentions source project copying semantics
	if !strings.Contains(output, "source") {
		t.Error("Expected help to mention 'source' project")
	}
	if !strings.Contains(output, "copy") {
		t.Error("Expected help to mention 'copy' behavior")
	}
}

func TestInitNonInteractive_ErrorMentionsSourceProject(t *testing.T) {
	// When --source-project is missing, error should mention --source-project
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--non-interactive", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Expected error when --source-project is missing")
	}

	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--source-project") {
		t.Errorf("Error should mention --source-project, got: %s", errOutput)
	}
	// Should NOT mention the old --project flag
	if strings.Contains(errOutput, " --project") && !strings.Contains(errOutput, "--source-project") {
		t.Errorf("Error should not mention old --project flag, got: %s", errOutput)
	}
}

func TestDeriveProjectTitle_NoSuffix(t *testing.T) {
	tests := []struct {
		name     string
		repoName string
		expected string
	}{
		{
			name:     "simple repo name",
			repoName: "my-app",
			expected: "my-app",
		},
		{
			name:     "hyphenated repo name",
			repoName: "gh-pmu",
			expected: "gh-pmu",
		},
		{
			name:     "single word repo name",
			repoName: "project",
			expected: "project",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := deriveProjectTitle(tt.repoName)
			if got != tt.expected {
				t.Errorf("deriveProjectTitle(%q) = %q, want %q", tt.repoName, got, tt.expected)
			}
			if strings.Contains(got, "Board") {
				t.Errorf("deriveProjectTitle(%q) should not contain 'Board', got %q", tt.repoName, got)
			}
		})
	}
}

func TestWriteConfig_CreatesJSONCompanion(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "test-owner",
		ProjectNumber: 5,
		Repositories:  []string{"test-owner/test-repo"},
	}

	err := writeConfig(tmpDir, cfg)
	if err != nil {
		t.Fatalf("writeConfig failed: %v", err)
	}

	// Verify JSON companion exists
	jsonPath := filepath.Join(tmpDir, config.ConfigFileName)
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Expected JSON companion to exist: %v", err)
	}

	// Verify it's valid JSON with expected content
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON companion is not valid JSON: %v", err)
	}

	project, ok := parsed["project"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected JSON to contain project object")
	}
	if project["owner"] != "test-owner" {
		t.Errorf("Expected owner 'test-owner', got %v", project["owner"])
	}
}

// --- Acceptance Preservation Tests ---

// seedAcceptance writes a .gh-pmu.json with acceptance data and the given version.
func seedAcceptance(t *testing.T, dir, version string) {
	t.Helper()
	acc := map[string]interface{}{
		"version": version,
		"project": map[string]interface{}{
			"owner":  "owner",
			"number": 1,
		},
		"repositories": []string{"owner/repo"},
		"acceptance": map[string]interface{}{
			"accepted": true,
			"user":     "testuser",
			"date":     "2026-01-15",
			"version":  version,
		},
	}
	data, err := json.MarshalIndent(acc, "", "  ")
	if err != nil {
		t.Fatalf("Failed to marshal seed config: %v", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), data, 0644); err != nil {
		t.Fatalf("Failed to write seed config: %v", err)
	}
}

func TestWriteConfigWithMetadata_PreservesAcceptance_PatchVersion(t *testing.T) {
	tmpDir := t.TempDir()

	// Derive seed version from current version with same major.minor but patch 0
	// so that writeConfigWithMetadata sees a patch-only difference and preserves acceptance.
	cur := getVersion()
	parts := strings.SplitN(cur, ".", 3)
	seedVer := "1.0.0" // fallback for dev builds
	if len(parts) >= 2 {
		seedVer = parts[0] + "." + parts[1] + ".0"
	}
	seedAcceptance(t, tmpDir, seedVer)

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	meta := &ProjectMetadata{
		ProjectID: "test-project-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, meta, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	// Read the JSON output and check acceptance
	jsonPath := filepath.Join(tmpDir, config.ConfigFileName)
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read JSON config: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON is not valid: %v", err)
	}

	acc, ok := parsed["acceptance"]
	if !ok {
		t.Fatal("Expected acceptance section to be preserved on patch version change, but it was missing")
	}

	accMap, ok := acc.(map[string]interface{})
	if !ok {
		t.Fatal("acceptance is not an object")
	}

	if accMap["accepted"] != true {
		t.Errorf("Expected accepted=true, got %v", accMap["accepted"])
	}
	if accMap["user"] != "testuser" {
		t.Errorf("Expected user=testuser, got %v", accMap["user"])
	}
}

func TestWriteConfigWithMetadata_ClearsAcceptance_MajorVersion(t *testing.T) {
	tmpDir := t.TempDir()
	// Seed with version 0.9.0 — any current version 1.x.x is a major bump
	seedAcceptance(t, tmpDir, "0.9.0")

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	meta := &ProjectMetadata{
		ProjectID: "test-project-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, meta, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	jsonPath := filepath.Join(tmpDir, config.ConfigFileName)
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read JSON config: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON is not valid: %v", err)
	}

	if _, ok := parsed["acceptance"]; ok {
		t.Error("Expected acceptance to be cleared on major version change, but it was present")
	}
}

// TestWriteConfigWithMetadata_PreservesAcceptance_MinorVersion (#919): re-init
// keeps acceptance recorded on a different minor version of the same major.
func TestWriteConfigWithMetadata_PreservesAcceptance_MinorVersion(t *testing.T) {
	tmpDir := t.TempDir()

	// Seed with a version that differs in minor from current.
	currentVersion := getVersion()
	// Parse manually to construct a different-minor version
	parts := strings.SplitN(currentVersion, ".", 3)
	if len(parts) >= 2 {
		// Same major, different minor (add 1)
		major := parts[0]
		minor := 999 // guaranteed different
		differentMinor := fmt.Sprintf("%s.%d.0", major, minor)
		seedAcceptance(t, tmpDir, differentMinor)
	} else {
		// Dev build or unparseable — seed with "1.0.0" to guarantee diff
		seedAcceptance(t, tmpDir, "1.0.0")
	}

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	meta := &ProjectMetadata{
		ProjectID: "test-project-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, meta, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	jsonPath := filepath.Join(tmpDir, config.ConfigFileName)
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read JSON config: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON is not valid: %v", err)
	}

	if _, ok := parsed["acceptance"]; !ok {
		t.Error("Expected acceptance to be preserved on a minor version change (#919), but it was cleared")
	}
}

func TestWriteConfigWithMetadata_PreservesAcceptance_SameVersion(t *testing.T) {
	tmpDir := t.TempDir()

	// Seed with exactly the current version
	currentVersion := getVersion()
	seedAcceptance(t, tmpDir, currentVersion)

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}
	meta := &ProjectMetadata{
		ProjectID: "test-project-id",
		Fields:    []FieldMetadata{},
	}

	err := writeConfigWithMetadata(tmpDir, cfg, meta, io.Discard)
	if err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	jsonPath := filepath.Join(tmpDir, config.ConfigFileName)
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read JSON config: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("JSON is not valid: %v", err)
	}

	acc, ok := parsed["acceptance"]
	if !ok {
		t.Fatal("Expected acceptance section to be preserved on same version re-init, but it was missing")
	}

	accMap, ok := acc.(map[string]interface{})
	if !ok {
		t.Fatal("acceptance is not an object")
	}

	if accMap["accepted"] != true {
		t.Errorf("Expected accepted=true, got %v", accMap["accepted"])
	}
	if accMap["version"] != currentVersion {
		t.Errorf("Expected version=%s, got %v", currentVersion, accMap["version"])
	}
}

// ============================================================================
// --project flag tests (connect to existing project)
// ============================================================================

func TestInitCommand_HasProjectFlag(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--help"})

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("init --help should not error: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "--project") {
		t.Error("Expected --help output to mention --project flag")
	}
}

func TestInit_MutualExclusion_ProjectAndSourceProject(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--project", "42", "--source-project", "5", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when both --project and --source-project are provided")
	}

	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "none of the others can be") && !strings.Contains(errOutput, "mutually exclusive") {
		t.Errorf("Expected mutual exclusion error, got: %s", errOutput)
	}
}

func TestInit_ProjectRequiresRepo(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--project", "42"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when --repo is missing with --project")
	}

	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--repo") {
		t.Errorf("Expected error to mention --repo, got: %s", errOutput)
	}
}

func TestInit_NeitherProjectNorSourceProject(t *testing.T) {
	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()
	if err == nil {
		t.Error("Expected error when neither --project nor --source-project is provided")
	}

	errOutput := errBuf.String()
	if !strings.Contains(errOutput, "--source-project") || !strings.Contains(errOutput, "--project") {
		t.Errorf("Expected error to mention --source-project or --project, got: %s", errOutput)
	}
}

// ============================================================================
// --non-interactive deprecation tests
// ============================================================================

func TestInit_NonInteractiveEmitsDeprecationWarning(t *testing.T) {
	cmd := NewRootCommand()
	// Use --non-interactive with minimal flags to trigger deprecation during parsing
	// Cobra prints deprecation to stderr during flag parsing before command execution
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5", "--repo", "owner/repo"})

	combinedBuf := new(bytes.Buffer)
	cmd.SetOut(combinedBuf)
	cmd.SetErr(combinedBuf)

	// Will fail at API call, but deprecation warning should appear before the error
	_ = cmd.Execute()

	output := combinedBuf.String()
	if !strings.Contains(output, "deprecated") {
		t.Errorf("Expected deprecation warning when --non-interactive is used, got: %s", output)
	}
}

func TestInit_NonInteractiveFlagStillAccepted(t *testing.T) {
	cmd := NewRootCommand()
	// Should not return "unknown flag" error
	cmd.SetArgs([]string{"init", "--non-interactive", "--source-project", "5", "--repo", "owner/repo"})

	buf := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(errBuf)

	err := cmd.Execute()

	// It will fail at the API call, but should NOT fail with "unknown flag"
	if err != nil && strings.Contains(err.Error(), "unknown flag") {
		t.Error("--non-interactive should still be accepted (deprecated, not removed)")
	}
}

// ============================================================================
// Branch field alias emission + preservation (Issue #841)
// ============================================================================

// TestBuildFieldMappingsFromMetadata_BranchField verifies that a Branch (TEXT)
// field present in project metadata is emitted as fields.branch in the config.
func TestBuildFieldMappingsFromMetadata_BranchField(t *testing.T) {
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{ID: "PVTF_branch", Name: "Branch", DataType: "TEXT"},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	branch, ok := mappings["branch"]
	if !ok {
		t.Fatal("Expected 'branch' field mapping when Branch field exists in metadata")
	}
	if branch.Field != "Branch" {
		t.Errorf("Expected branch.Field = %q, got %q", "Branch", branch.Field)
	}
}

// TestBuildFieldMappingsFromMetadata_NoBranchField verifies that an absent Branch
// field does not produce a fields.branch entry (so `cfg.Fields[\"branch\"]` absence
// remains meaningful for upstream callers).
func TestBuildFieldMappingsFromMetadata_NoBranchField(t *testing.T) {
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{ID: "PVTF_status", Name: "Status", DataType: "SINGLE_SELECT", Options: []OptionMetadata{{ID: "o1", Name: "Backlog"}}},
		},
	}

	mappings := buildFieldMappingsFromMetadata(metadata)

	if _, ok := mappings["branch"]; ok {
		t.Error("Did not expect 'branch' mapping when Branch field is absent from metadata")
	}
}

// TestWriteConfigWithMetadata_EmitsBranchAlias verifies AC 2: a freshly written
// config file includes fields.branch: { field: "Branch" } when the project has a Branch field.
func TestWriteConfigWithMetadata_EmitsBranchAlias(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &InitConfig{
		ProjectOwner:  "owner",
		ProjectNumber: 1,
		Repositories:  []string{"owner/repo"},
	}

	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{ID: "PVTF_branch", Name: "Branch", DataType: "TEXT"},
		},
	}

	if err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard); err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(tmpDir + "/.gh-pmu.json")
	if !bytes.Contains(content, []byte(`"branch"`)) {
		t.Error("Config should contain \"branch\" field alias key")
	}
	if !bytes.Contains(content, []byte(`"field": "Branch"`)) {
		t.Error("Config should map branch alias to field name \"Branch\"")
	}
}

// TestWriteConfigWithMetadata_PreservesExistingBranchAlias verifies AC 3: re-init
// against an existing .gh-pmu.json preserves a user-renamed fields.branch.field
// instead of clobbering it with the project's current field name.
func TestWriteConfigWithMetadata_PreservesExistingBranchAlias(t *testing.T) {
	tmpDir := t.TempDir()

	// Seed an existing config with a user-renamed branch alias
	existing := &ConfigFileWithMetadata{
		Version:      getVersion(),
		Project:      ProjectConfig{Name: "X", Owner: "owner", Number: 1},
		Repositories: []string{"owner/repo"},
		Defaults:     DefaultsConfig{Priority: "p2", Status: "backlog"},
		Fields: map[string]FieldMapping{
			"branch": {Field: "Git Branch"}, // user renamed it
		},
		Metadata: MetadataSection{Project: MetadataProject{ID: "PVT_existing"}},
	}
	data, _ := json.MarshalIndent(existing, "", "  ")
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(tmpDir, config.ConfigFileName), data, 0600); err != nil {
		t.Fatalf("seed config write failed: %v", err)
	}

	// Re-init: fresh project metadata has "Branch" as the canonical name
	cfg := &InitConfig{ProjectOwner: "owner", ProjectNumber: 1, Repositories: []string{"owner/repo"}}
	metadata := &ProjectMetadata{
		ProjectID: "PVT_test",
		Fields: []FieldMetadata{
			{ID: "PVTF_branch", Name: "Branch", DataType: "TEXT"},
		},
	}

	if err := writeConfigWithMetadata(tmpDir, cfg, metadata, io.Discard); err != nil {
		t.Fatalf("writeConfigWithMetadata failed: %v", err)
	}

	content, _ := readFile(filepath.Join(tmpDir, config.ConfigFileName))
	var got ConfigFileWithMetadata
	if err := json.Unmarshal(content, &got); err != nil {
		t.Fatalf("unmarshal written config: %v", err)
	}
	branch, ok := got.Fields["branch"]
	if !ok {
		t.Fatal("Expected 'branch' field mapping to be preserved on re-init")
	}
	if branch.Field != "Git Branch" {
		t.Errorf("Expected preserved user alias %q, got %q (re-init clobbered the rename)", "Git Branch", branch.Field)
	}
}

// ============================================================================
// ensureOptionalProjectFields tests (Issue #844)
//
// Verifies that the create-if-missing helper invoked by both --source-project
// and --project init paths creates absent fields (e.g. Branch) on the project
// and skips fields that already exist.
// ============================================================================

// mockOptionalFieldClient implements the optionalFieldClient interface for
// testing ensureOptionalProjectFields without hitting the API.
type mockOptionalFieldClient struct {
	existingByName  map[string]bool
	fieldExistsErr  map[string]error
	createFieldErr  map[string]error
	createCalls     []mockCreateFieldCall
	fieldExistsCall []string
}

type mockCreateFieldCall struct {
	ProjectID string
	Name      string
	DataType  string
	Options   []string
}

func (m *mockOptionalFieldClient) FieldExists(projectID, name string) (bool, error) {
	m.fieldExistsCall = append(m.fieldExistsCall, name)
	if err, ok := m.fieldExistsErr[name]; ok {
		return false, err
	}
	return m.existingByName[name], nil
}

func (m *mockOptionalFieldClient) CreateProjectField(projectID, name, dataType string, options []string) (*api.ProjectField, error) {
	if err, ok := m.createFieldErr[name]; ok {
		return nil, err
	}
	m.createCalls = append(m.createCalls, mockCreateFieldCall{
		ProjectID: projectID,
		Name:      name,
		DataType:  dataType,
		Options:   options,
	})
	return &api.ProjectField{
		ID:       "PVTF_" + name,
		Name:     name,
		DataType: dataType,
	}, nil
}

func TestEnsureOptionalProjectFields_BranchMissing_CreatesBranch(t *testing.T) {
	mock := &mockOptionalFieldClient{
		existingByName: map[string]bool{
			"Priority": true,
			"Branch":   false,
		},
	}
	defs := []defaults.FieldDef{
		{Name: "Priority", Type: "SINGLE_SELECT", Options: []string{"P0", "P1", "P2"}},
		{Name: "Branch", Type: "TEXT"},
	}

	errBuf := new(bytes.Buffer)
	ensureOptionalProjectFields(mock, "PVT_test", defs, errBuf)

	if len(mock.createCalls) != 1 {
		t.Fatalf("expected exactly 1 CreateProjectField call (Branch), got %d: %+v", len(mock.createCalls), mock.createCalls)
	}
	if mock.createCalls[0].Name != "Branch" {
		t.Errorf("expected Branch to be created, got %q", mock.createCalls[0].Name)
	}
	if mock.createCalls[0].DataType != "TEXT" {
		t.Errorf("expected Branch DataType TEXT, got %q", mock.createCalls[0].DataType)
	}
}

func TestEnsureOptionalProjectFields_BranchExists_NoCreate(t *testing.T) {
	mock := &mockOptionalFieldClient{
		existingByName: map[string]bool{
			"Priority": true,
			"Branch":   true,
		},
	}
	defs := []defaults.FieldDef{
		{Name: "Priority", Type: "SINGLE_SELECT", Options: []string{"P0", "P1", "P2"}},
		{Name: "Branch", Type: "TEXT"},
	}

	errBuf := new(bytes.Buffer)
	ensureOptionalProjectFields(mock, "PVT_test", defs, errBuf)

	if len(mock.createCalls) != 0 {
		t.Errorf("expected no CreateProjectField calls when all fields exist, got %d: %+v", len(mock.createCalls), mock.createCalls)
	}
}

func TestEnsureOptionalProjectFields_FieldExistsError_LogsWarningAndContinues(t *testing.T) {
	mock := &mockOptionalFieldClient{
		existingByName: map[string]bool{"Branch": false},
		fieldExistsErr: map[string]error{"Priority": fmt.Errorf("graphql: rate limit")},
	}
	defs := []defaults.FieldDef{
		{Name: "Priority", Type: "SINGLE_SELECT", Options: []string{"P0"}},
		{Name: "Branch", Type: "TEXT"},
	}

	errBuf := new(bytes.Buffer)
	ensureOptionalProjectFields(mock, "PVT_test", defs, errBuf)

	if !strings.Contains(errBuf.String(), "Priority") {
		t.Errorf("expected warning to mention failing field name Priority, got: %s", errBuf.String())
	}
	createdNames := make([]string, 0, len(mock.createCalls))
	for _, c := range mock.createCalls {
		createdNames = append(createdNames, c.Name)
	}
	found := false
	for _, n := range createdNames {
		if n == "Branch" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected Branch to still be created after Priority FieldExists error, got created: %v", createdNames)
	}
}

func TestEnsureOptionalProjectFields_CreateFieldError_LogsWarningAndContinues(t *testing.T) {
	mock := &mockOptionalFieldClient{
		existingByName: map[string]bool{"Branch": false, "Priority": false},
		createFieldErr: map[string]error{"Priority": fmt.Errorf("permission denied")},
	}
	defs := []defaults.FieldDef{
		{Name: "Priority", Type: "SINGLE_SELECT", Options: []string{"P0"}},
		{Name: "Branch", Type: "TEXT"},
	}

	errBuf := new(bytes.Buffer)
	ensureOptionalProjectFields(mock, "PVT_test", defs, errBuf)

	if !strings.Contains(errBuf.String(), "Priority") {
		t.Errorf("expected warning to mention failing field name Priority, got: %s", errBuf.String())
	}
	branchCreated := false
	for _, c := range mock.createCalls {
		if c.Name == "Branch" {
			branchCreated = true
		}
	}
	if !branchCreated {
		t.Errorf("expected Branch to still be created after Priority CreateProjectField error, got: %+v", mock.createCalls)
	}
}

// ============================================================================
// AC4 — --source-project guard tests (#847)
// ============================================================================

func TestSourceProjectGuard_AllowsWhenNoExistingConfig(t *testing.T) {
	if err := sourceProjectGuard(0, 30, false); err != nil {
		t.Errorf("Expected nil (no existing project), got: %v", err)
	}
}

func TestSourceProjectGuard_AllowsWhenForcePresent(t *testing.T) {
	if err := sourceProjectGuard(46, 30, true); err != nil {
		t.Errorf("Expected nil with --force, got: %v", err)
	}
}

func TestSourceProjectGuard_RefusesWhenExistingProjectAndNoForce(t *testing.T) {
	err := sourceProjectGuard(46, 30, false)
	if err == nil {
		t.Fatal("Expected error when existing project + --source-project + no --force")
	}
	msg := err.Error()
	if !strings.Contains(msg, "--project") {
		t.Errorf("Expected error to recommend --project, got: %v", err)
	}
	if !strings.Contains(msg, "--force") {
		t.Errorf("Expected error to mention --force override, got: %v", err)
	}
}

func TestSourceProjectGuard_AllowsWhenSourceProjectZero(t *testing.T) {
	// Caller didn't pass --source-project; nothing to guard.
	if err := sourceProjectGuard(46, 0, false); err != nil {
		t.Errorf("Expected nil when sourceProject == 0, got: %v", err)
	}
}

func TestInitNonInteractive_SourceProjectGuard_RefusesWithoutForce(t *testing.T) {
	tmpDir := t.TempDir()

	// Existing config declares project #46
	configPath := filepath.Join(tmpDir, ".gh-pmu.json")
	body := `{"version":"1.4.6","project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"IDPF","defaults":{"priority":"p2","status":"backlog"},"fields":{}}`
	if err := os.WriteFile(configPath, []byte(body), 0644); err != nil {
		t.Fatalf("Failed to write existing config: %v", err)
	}

	oldWd, _ := os.Getwd()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--source-project", "30", "--repo", "owner/repo", "-y"})

	out := new(bytes.Buffer)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(errBuf)

	if err := cmd.Execute(); err == nil {
		t.Fatal("Expected refusal when existing project + --source-project + no --force")
	}
	msg := errBuf.String()
	if !strings.Contains(msg, "already declares project #46") {
		t.Errorf("Expected guard message to name existing project #46, got: %s", msg)
	}
	if !strings.Contains(msg, "--force") {
		t.Errorf("Expected guard message to suggest --force, got: %s", msg)
	}
}

// ============================================================================
// AC3 — Structured failure trailer tests (#847)
// ============================================================================

func TestPrintInitFailureTrailer_AllFields(t *testing.T) {
	var buf bytes.Buffer
	printInitFailureTrailer(&buf, 176, FailedStepGetFields, false)
	out := buf.String()
	if !strings.Contains(out, "destinationProjectNumber=176") {
		t.Errorf("Expected destinationProjectNumber=176 in output, got: %s", out)
	}
	if !strings.Contains(out, "failedStep=get-fields") {
		t.Errorf("Expected failedStep=get-fields, got: %s", out)
	}
	if !strings.Contains(out, "configRewritten=false") {
		t.Errorf("Expected configRewritten=false, got: %s", out)
	}
}

func TestPrintInitFailureTrailer_NoProjectCreated(t *testing.T) {
	// projectNumber=0 means project was never created (failure before/at create-project).
	// Render explicitly as 'none' rather than "0" to avoid ambiguity.
	var buf bytes.Buffer
	printInitFailureTrailer(&buf, 0, FailedStepCreateProject, false)
	out := buf.String()
	if !strings.Contains(out, "destinationProjectNumber=none") {
		t.Errorf("Expected destinationProjectNumber=none for projectNumber=0, got: %s", out)
	}
	if !strings.Contains(out, "failedStep=create-project") {
		t.Errorf("Expected failedStep=create-project, got: %s", out)
	}
}

func TestPrintInitFailureTrailer_ConfigWritten(t *testing.T) {
	var buf bytes.Buffer
	printInitFailureTrailer(&buf, 176, FailedStepWriteConfig, true)
	out := buf.String()
	if !strings.Contains(out, "configRewritten=true") {
		t.Errorf("Expected configRewritten=true, got: %s", out)
	}
}

func TestFailedStep_EnumStability(t *testing.T) {
	// AC5 decision (#847): label-setup is warn+continue, NOT a hard-fail step.
	// Enum must NOT include label-setup; if it ever does, the trailer contract
	// becomes inconsistent with the documented label-loop posture.
	allowed := map[string]bool{
		"create-project":           true,
		"get-fields":               true,
		"validate-required-fields": true,
		"refetch-fields":           true,
		"write-config":             true,
		"source-copy":              true,
	}
	for _, step := range AllFailedSteps {
		if !allowed[step] {
			t.Errorf("Unexpected failedStep value %q — keep enum aligned with #847 AC5 (label-setup excluded)", step)
		}
	}
	if _, ok := allowed["label-setup"]; ok {
		t.Fatal("Test fixture wrong: label-setup must not be allowed")
	}
}

// ============================================================================
// AC2 — Atomicity tests (#847)
// ============================================================================

// fakeInitClient is a test double for initPostCreateClient. Each method's
// behavior is configurable via callbacks so individual tests can simulate
// failures at specific steps.
type fakeInitClient struct {
	getFieldsErr     error
	getFieldsResult  []api.ProjectField
	refetchFieldsErr error
	refetchResult    []api.ProjectField
	getFieldsCalls   int

	labelExistsErr error
	createLabelErr error
	fieldExistsErr error
	createFieldErr error

	deleteProjectErr   error
	deleteProjectCalls []string

	updateOptionsErr   error
	updateOptionsCalls [][]api.FieldOptionUpdate

	// missingFields names fields FieldExists reports absent; createFieldCalls
	// records each CreateProjectField call (#955).
	missingFields    map[string]bool
	createFieldCalls []mockCreateFieldCall
}

func (f *fakeInitClient) UpdateProjectFieldOptions(fieldID string, options []api.FieldOptionUpdate) ([]api.FieldOption, error) {
	f.updateOptionsCalls = append(f.updateOptionsCalls, options)
	return nil, f.updateOptionsErr
}

func (f *fakeInitClient) GetProjectFields(projectID string) ([]api.ProjectField, error) {
	f.getFieldsCalls++
	if f.getFieldsCalls == 1 {
		return f.getFieldsResult, f.getFieldsErr
	}
	if f.refetchFieldsErr != nil {
		return nil, f.refetchFieldsErr
	}
	if f.refetchResult != nil {
		return f.refetchResult, nil
	}
	return f.getFieldsResult, nil
}
func (f *fakeInitClient) LabelExists(o, r, n string) (bool, error) { return true, f.labelExistsErr }
func (f *fakeInitClient) CreateLabel(o, r, n, c, d string) error   { return f.createLabelErr }
func (f *fakeInitClient) FieldExists(p, n string) (bool, error) {
	return !f.missingFields[n], f.fieldExistsErr
}
func (f *fakeInitClient) CreateProjectField(p, n, dt string, opts []string) (*api.ProjectField, error) {
	f.createFieldCalls = append(f.createFieldCalls, mockCreateFieldCall{ProjectID: p, Name: n, DataType: dt, Options: opts})
	return nil, f.createFieldErr
}
func (f *fakeInitClient) DeleteProject(projectID string) error {
	f.deleteProjectCalls = append(f.deleteProjectCalls, projectID)
	return f.deleteProjectErr
}

func newAtomicityInputs(t *testing.T, errOut *bytes.Buffer) *initPostCreateInputs {
	t.Helper()
	tmpDir := t.TempDir()
	return &initPostCreateInputs{
		Cwd:       tmpDir,
		RepoOwner: "owner",
		RepoName:  "repo",
		Framework: "none", // skip required-field validation for clean defer test
		NewProject: &api.Project{
			ID:     "PVT_new123",
			Number: 176,
			Title:  "test-repo",
		},
		Cfg: &InitConfig{
			ProjectName:   "test-repo",
			ProjectOwner:  "owner",
			ProjectNumber: 176,
			Repositories:  []string{"owner/repo"},
			Framework:     "none",
		},
		Defs:   &defaults.Defaults{},
		ErrOut: errOut,
	}
}

func TestRunInitPostCreate_GetFieldsFailure_RollsBackProject(t *testing.T) {
	errBuf := &bytes.Buffer{}
	client := &fakeInitClient{getFieldsErr: fmt.Errorf("non-200 OK status code: 504")}
	in := newAtomicityInputs(t, errBuf)

	err := runInitPostCreate(client, in)
	if err == nil {
		t.Fatal("Expected error from runInitPostCreate")
	}

	// Rollback: DeleteProject called with the just-created project's ID.
	if len(client.deleteProjectCalls) != 1 || client.deleteProjectCalls[0] != "PVT_new123" {
		t.Errorf("Expected DeleteProject('PVT_new123'), got: %v", client.deleteProjectCalls)
	}

	// Trailer: failedStep + projectNumber + configRewritten=false (config never reached).
	out := errBuf.String()
	if !strings.Contains(out, "failedStep=get-fields") {
		t.Errorf("Expected trailer failedStep=get-fields, got: %s", out)
	}
	if !strings.Contains(out, "destinationProjectNumber=176") {
		t.Errorf("Expected destinationProjectNumber=176, got: %s", out)
	}
	if !strings.Contains(out, "configRewritten=false") {
		t.Errorf("Expected configRewritten=false (config write never attempted), got: %s", out)
	}

	// Defer: .gh-pmu.json must NOT exist in cwd.
	if _, err := os.Stat(filepath.Join(in.Cwd, ".gh-pmu.json")); err == nil {
		t.Error("Expected .gh-pmu.json NOT to exist after pre-config-write failure (defer variant)")
	}
}

func TestRunInitPostCreate_RollbackErrorDoesNotMaskOriginal(t *testing.T) {
	errBuf := &bytes.Buffer{}
	client := &fakeInitClient{
		getFieldsErr:     fmt.Errorf("non-200 OK status code: 504"),
		deleteProjectErr: fmt.Errorf("rollback also failed"),
	}
	in := newAtomicityInputs(t, errBuf)

	err := runInitPostCreate(client, in)
	if err == nil {
		t.Fatal("Expected original error preserved")
	}
	if !strings.Contains(err.Error(), "could not fetch project fields") {
		t.Errorf("Expected original 'could not fetch project fields' error, got: %v", err)
	}
	out := errBuf.String()
	if !strings.Contains(out, "warning: rollback DeleteProject(PVT_new123) failed") {
		t.Errorf("Expected rollback-failure warning, got: %s", out)
	}
}

func TestRunInitPostCreate_LabelLoopFailure_DoesNotRollBack(t *testing.T) {
	// AC5: label-loop is warn+continue. Must NOT trigger rollback.
	errBuf := &bytes.Buffer{}
	client := &fakeInitClient{
		labelExistsErr: fmt.Errorf("transient label-check failure"),
	}
	in := newAtomicityInputs(t, errBuf)
	in.Framework = "IDPF"
	in.Defs = &defaults.Defaults{
		Labels: []defaults.LabelDef{{Name: "active", Color: "0e8a16"}},
	}

	err := runInitPostCreate(client, in)
	if err != nil {
		t.Fatalf("Expected nil (label failure is warn+continue), got: %v", err)
	}
	if len(client.deleteProjectCalls) != 0 {
		t.Errorf("Expected zero DeleteProject calls (warn+continue), got: %v", client.deleteProjectCalls)
	}
	out := errBuf.String()
	if !strings.Contains(out, "Warning: failed to check label") {
		t.Errorf("Expected warning to be emitted for label failure, got: %s", out)
	}
}

// TestRunInitPostCreate_ReconcilesStatus (#917): a copied project missing
// required Status values gets them added instead of being rolled back, and the
// written config carries an alias for every Status value.
func TestRunInitPostCreate_ReconcilesStatus(t *testing.T) {
	errBuf := &bytes.Buffer{}
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	var full []api.FieldOption
	for i, def := range canonicalStatusDefs(t) {
		full = append(full, api.FieldOption{ID: fmt.Sprintf("o%d", i), Name: def.Name, Color: def.Color})
	}
	client := &fakeInitClient{
		getFieldsResult: []api.ProjectField{{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: project11Status()}},
		refetchResult:   []api.ProjectField{{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: full}},
	}
	in := newAtomicityInputs(t, errBuf)
	in.Framework = "IDPF"
	in.Defs = &defaults.Defaults{Fields: defs.Fields}

	if err := runInitPostCreate(client, in); err != nil {
		t.Fatalf("missing Status values must be added, not fail init: %v\n%s", err, errBuf.String())
	}
	if len(client.deleteProjectCalls) != 0 {
		t.Errorf("expected no rollback, got %v", client.deleteProjectCalls)
	}
	if len(client.updateOptionsCalls) != 1 {
		t.Fatalf("expected one Status options update, got %d", len(client.updateOptionsCalls))
	}

	cfg, err := config.Load(filepath.Join(in.Cwd, ".gh-pmu.json"))
	if err != nil {
		t.Fatalf("load written config: %v", err)
	}
	for _, alias := range []string{"backlog", "up_next", "ready", "in_progress", "in_review", "qa_required", "done", "parking_lot", "notes"} {
		if _, ok := cfg.Fields["status"].Values[alias]; !ok {
			t.Errorf("written config missing status alias %q: %v", alias, cfg.Fields["status"].Values)
		}
	}
}

// TestRunInitPostCreate_NewProject_CreatesPriorityP0ToP3 (#955): a new project
// without a Priority field gets one created with P0–P3, and the written config
// carries the p3 alias derived from the live options.
func TestRunInitPostCreate_NewProject_CreatesPriorityP0ToP3(t *testing.T) {
	errBuf := &bytes.Buffer{}
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	var status []api.FieldOption
	for i, def := range canonicalStatusDefs(t) {
		status = append(status, api.FieldOption{ID: fmt.Sprintf("s%d", i), Name: def.Name, Color: def.Color})
	}
	statusField := api.ProjectField{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: status}
	priority := api.ProjectField{ID: "P", Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{
		{ID: "p0", Name: "P0", Color: "GRAY"}, {ID: "p1", Name: "P1", Color: "GRAY"},
		{ID: "p2", Name: "P2", Color: "GRAY"}, {ID: "p3", Name: "P3", Color: "GRAY"},
	}}
	client := &fakeInitClient{
		getFieldsResult: []api.ProjectField{statusField},
		refetchResult:   []api.ProjectField{statusField, priority},
		missingFields:   map[string]bool{"Priority": true},
	}
	in := newAtomicityInputs(t, errBuf)
	in.Framework = "IDPF"
	in.Defs = &defaults.Defaults{Fields: defs.Fields}

	if err := runInitPostCreate(client, in); err != nil {
		t.Fatalf("runInitPostCreate: %v\n%s", err, errBuf.String())
	}

	var created *mockCreateFieldCall
	for i := range client.createFieldCalls {
		if client.createFieldCalls[i].Name == "Priority" {
			created = &client.createFieldCalls[i]
		}
	}
	if created == nil {
		t.Fatalf("expected Priority to be created, got calls %+v", client.createFieldCalls)
	}
	if want := []string{"P0", "P1", "P2", "P3"}; !reflect.DeepEqual(created.Options, want) {
		t.Errorf("Priority created with options %v, want %v", created.Options, want)
	}

	cfg, err := config.Load(filepath.Join(in.Cwd, ".gh-pmu.json"))
	if err != nil {
		t.Fatalf("load written config: %v", err)
	}
	if got := cfg.Fields["priority"].Values["p3"]; got != "P3" {
		t.Errorf("priority alias p3 = %q, want %q (values %v)", got, "P3", cfg.Fields["priority"].Values)
	}
}

func TestRunInitPostCreate_StatusUpdateFailure_RollsBack(t *testing.T) {
	errBuf := &bytes.Buffer{}
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	client := &fakeInitClient{
		getFieldsResult:  []api.ProjectField{{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: project11Status()}},
		updateOptionsErr: fmt.Errorf("forbidden"),
	}
	in := newAtomicityInputs(t, errBuf)
	in.Framework = "IDPF"
	in.Defs = &defaults.Defaults{Fields: defs.Fields}

	if err := runInitPostCreate(client, in); err == nil {
		t.Fatal("expected the Status update failure to fail init")
	}
	if len(client.deleteProjectCalls) != 1 {
		t.Errorf("expected rollback of the new project, got %v", client.deleteProjectCalls)
	}
	if !strings.Contains(errBuf.String(), "failedStep=validate-required-fields") {
		t.Errorf("expected the required-fields failure step in the trailer, got: %s", errBuf.String())
	}
}

// A failed post-setup refetch wrote .gh-pmu.json with empty metadata and exited
// 0. The fields from the first fetch are kept, the project is not rolled back,
// and the command reports a partial success (#938).
func TestRunInitPostCreate_RefetchFailure_KeepsFieldsAndIsPartialSuccess(t *testing.T) {
	errBuf := &bytes.Buffer{}
	client := &fakeInitClient{
		getFieldsResult: []api.ProjectField{
			{ID: "PVTSSF_status", Name: "Status", DataType: "SINGLE_SELECT", Options: []api.FieldOption{{ID: "opt_b", Name: "Backlog"}}},
		},
		refetchFieldsErr: fmt.Errorf("resolver 502"),
	}
	in := newAtomicityInputs(t, errBuf)

	err := runInitPostCreate(client, in)
	if !api.IsPartialSuccess(err) || !strings.Contains(err.Error(), "#176") {
		t.Fatalf("expected a partial-success error naming project #176, got: %v", err)
	}
	if len(client.deleteProjectCalls) != 0 {
		t.Errorf("a refetch failure must not roll back the project, got DeleteProject calls: %v", client.deleteProjectCalls)
	}
	cfg, loadErr := config.Load(filepath.Join(in.Cwd, ".gh-pmu.json"))
	if loadErr != nil {
		t.Fatalf("reload config: %v", loadErr)
	}
	if cfg.Metadata == nil || len(cfg.Metadata.Fields) != 1 || cfg.Metadata.Fields[0].ID != "PVTSSF_status" {
		t.Errorf("expected the first fetch's fields kept in metadata, got %+v", cfg.Metadata)
	}
}

func TestRunInitPostCreate_Success_NoRollback(t *testing.T) {
	errBuf := &bytes.Buffer{}
	client := &fakeInitClient{}
	in := newAtomicityInputs(t, errBuf)

	if err := runInitPostCreate(client, in); err != nil {
		t.Fatalf("Expected success, got: %v", err)
	}
	if len(client.deleteProjectCalls) != 0 {
		t.Errorf("Expected zero DeleteProject calls on success, got: %v", client.deleteProjectCalls)
	}
	if _, err := os.Stat(filepath.Join(in.Cwd, ".gh-pmu.json")); err != nil {
		t.Errorf("Expected .gh-pmu.json to exist after successful init: %v", err)
	}
}

// ============================================================================
// #955 — add-only Priority reconcile
// ============================================================================

func embeddedCreateIfMissing(t *testing.T) []defaults.FieldDef {
	t.Helper()
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	return defs.Fields.CreateIfMissing
}

// priorityP0ToP2 is a live project-level Priority field lacking P3, with
// colors and descriptions that must survive the reconcile untouched.
func priorityP0ToP2() api.ProjectField {
	return api.ProjectField{ID: "PVTSSF_prio", Name: "Priority", DataType: "SINGLE_SELECT", Options: []api.FieldOption{
		{ID: "op0", Name: "P0", Color: "RED", Description: "Drop everything"},
		{ID: "op1", Name: "P1", Color: "ORANGE", Description: ""},
		{ID: "op2", Name: "P2", Color: "YELLOW", Description: "Normal"},
	}}
}

// TestReconcileInitPriority_AddsP3KeepingExistingIDs: for both owner types the
// project-level Priority field gets P3 appended and every existing option is
// sent with its ID, name, color and description unchanged — GitHub replaces
// the whole option list, and an option sent without its ID loses its values.
// An org-owned project's fields come back classified (a project field has no
// IssueField); a user-owned project's fields are never classified (#932).
func TestReconcileInitPriority_AddsP3KeepingExistingIDs(t *testing.T) {
	orgIssueField := api.ProjectField{ID: "PVTF_sev", Name: "Severity", DataType: "SINGLE_SELECT",
		IssueField: &api.IssueFieldInfo{ID: "IFSS_sev", DataType: "SINGLE_SELECT"}}
	cases := map[string][]api.ProjectField{
		"org-owned":  {orgIssueField, priorityP0ToP2()},
		"user-owned": {priorityP0ToP2()},
	}
	for owner, fields := range cases {
		field := fields[len(fields)-1]
		t.Run(owner, func(t *testing.T) {
			updater := &fakeStatusUpdater{}
			var errOut strings.Builder
			reconcileInitPriority(updater, fields, embeddedCreateIfMissing(t), &errOut)

			if len(updater.calls) != 1 || updater.fieldID != "PVTSSF_prio" {
				t.Fatalf("expected one update of the Priority field, got %d calls on %q", len(updater.calls), updater.fieldID)
			}
			sent := updater.calls[0]
			if len(sent) != 4 {
				t.Fatalf("expected 3 existing + P3, got %d: %+v", len(sent), sent)
			}
			for i, opt := range field.Options {
				if want := api.FieldOptionUpdate(opt); sent[i] != want {
					t.Errorf("option %d sent as %+v, want unchanged %+v", i, sent[i], want)
				}
			}
			if p3 := sent[3]; p3.ID != "" || p3.Name != "P3" || p3.Color == "" {
				t.Errorf("P3 must be appended as a new option with a color, got %+v", p3)
			}
			if !strings.Contains(errOut.String(), `Priority: added "P3"`) {
				t.Errorf("expected the addition to be reported, got: %s", errOut.String())
			}
		})
	}
}

// A field already carrying P3 — in any case — needs no update: the reconcile
// is add-only and never renames an existing option.
func TestReconcileInitPriority_P3PresentSendsNothing(t *testing.T) {
	field := priorityP0ToP2()
	field.Options = append(field.Options, api.FieldOption{ID: "op3", Name: "p3", Color: "GRAY"})
	updater := &fakeStatusUpdater{}
	reconcileInitPriority(updater, []api.ProjectField{field}, embeddedCreateIfMissing(t), &strings.Builder{})
	if len(updater.calls) != 0 {
		t.Errorf("expected no update when P3 exists, got %+v", updater.calls)
	}
}

// No Priority field yet: ensureOptionalProjectFields creates it with P0–P3.
func TestReconcileInitPriority_NoFieldIsNoOp(t *testing.T) {
	updater := &fakeStatusUpdater{}
	reconcileInitPriority(updater, nil, embeddedCreateIfMissing(t), &strings.Builder{})
	if len(updater.calls) != 0 {
		t.Errorf("expected no update, got %d", len(updater.calls))
	}
}

func TestReconcileInitPriority_OrgIssueFieldSkipsWithWarning(t *testing.T) {
	field := priorityP0ToP2()
	field.IssueField = &api.IssueFieldInfo{ID: "IFSS_prio", DataType: "SINGLE_SELECT"}
	updater := &fakeStatusUpdater{}
	var errOut strings.Builder
	reconcileInitPriority(updater, []api.ProjectField{field}, embeddedCreateIfMissing(t), &errOut)
	if len(updater.calls) != 0 {
		t.Error("an organization issue field's options cannot be changed through the project field")
	}
	if out := errOut.String(); !strings.Contains(out, "skipping Priority reconcile") || !strings.Contains(out, "organization issue field") {
		t.Errorf("expected a warning naming the org issue field, got: %s", out)
	}
}

func TestReconcileInitPriority_CachedFieldSkipsWithWarning(t *testing.T) {
	field := priorityP0ToP2()
	field.FromCache = true
	updater := &fakeStatusUpdater{}
	var errOut strings.Builder
	reconcileInitPriority(updater, []api.ProjectField{field}, embeddedCreateIfMissing(t), &errOut)
	if len(updater.calls) != 0 {
		t.Error("no updateProjectV2Field may be sent from cached field data")
	}
	if out := errOut.String(); !strings.Contains(out, "skipping Priority reconcile") || !strings.Contains(out, "cached") {
		t.Errorf("expected a warning naming cached metadata, got: %s", out)
	}
}

// Priority is optional, so a failed update warns rather than failing init.
func TestReconcileInitPriority_UpdateFailureWarns(t *testing.T) {
	updater := &fakeStatusUpdater{err: fmt.Errorf("forbidden")}
	var errOut strings.Builder
	reconcileInitPriority(updater, []api.ProjectField{priorityP0ToP2()}, embeddedCreateIfMissing(t), &errOut)
	if !strings.Contains(errOut.String(), "forbidden") {
		t.Errorf("expected the update error in a warning, got: %s", errOut.String())
	}
}

// TestRunInitPostCreate_ReconcilesPriority (#955): the --source-project path
// adds P3 to a copied project's existing Priority field.
func TestRunInitPostCreate_ReconcilesPriority(t *testing.T) {
	errBuf := &bytes.Buffer{}
	defs, err := defaults.Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	var status []api.FieldOption
	for i, def := range canonicalStatusDefs(t) {
		status = append(status, api.FieldOption{ID: fmt.Sprintf("s%d", i), Name: def.Name, Color: def.Color})
	}
	client := &fakeInitClient{getFieldsResult: []api.ProjectField{
		{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: status},
		priorityP0ToP2(),
	}}
	in := newAtomicityInputs(t, errBuf)
	in.Framework = "IDPF"
	in.Defs = &defaults.Defaults{Fields: defs.Fields}

	if err := runInitPostCreate(client, in); err != nil {
		t.Fatalf("runInitPostCreate: %v\n%s", err, errBuf.String())
	}
	if len(client.updateOptionsCalls) != 1 {
		t.Fatalf("expected one Priority options update, got %d", len(client.updateOptionsCalls))
	}
	sent := client.updateOptionsCalls[0]
	if len(sent) != 4 || sent[3].Name != "P3" {
		t.Errorf("expected P0–P2 kept and P3 appended, got %+v", sent)
	}
}

// TestInitPaths_PriorityReconcileParity (#955): both init paths — --project
// (runInitExistingProject) and --source-project (runInitPostCreate) — call
// reconcileInitPriority, after the Status reconcile and before optional fields
// are created. runInitExistingProject builds its own API client, so parity is
// asserted on the call graph rather than by driving it with a fake.
func TestInitPaths_PriorityReconcileParity(t *testing.T) {
	paths := map[string]string{
		"runInitExistingProject": "init.go",
		"runInitPostCreate":      "init_atomic.go",
	}
	for fn, file := range paths {
		calls := callOrderIn(t, file, fn)
		idx := func(name string) int {
			for i, c := range calls {
				if c == name {
					return i
				}
			}
			return -1
		}
		status, priority, optional := idx("reconcileInitStatus"), idx("reconcileInitPriority"), idx("ensureOptionalProjectFields")
		if priority < 0 {
			t.Errorf("%s (%s) does not call reconcileInitPriority", fn, file)
			continue
		}
		if status > priority || priority > optional {
			t.Errorf("%s: want reconcileInitStatus < reconcileInitPriority < ensureOptionalProjectFields, got positions %d, %d, %d", fn, status, priority, optional)
		}
	}
}

// callOrderIn returns the names of functions called directly by fn in file,
// in source order.
func callOrderIn(t *testing.T, file, fn string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var calls []string
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok {
					calls = append(calls, id.Name)
				}
			}
			return true
		})
	}
	if calls == nil {
		t.Fatalf("function %s not found in %s", fn, file)
	}
	return calls
}

// ============================================================================
// #1026 — init never writes a nested config that shadows a parent's
// ============================================================================

// seedParentConfigWithSubdir writes a config declaring project #1 into a fresh
// temp directory and returns that directory and a subdirectory two levels down.
func seedParentConfigWithSubdir(t *testing.T) (parent, subdir string) {
	t.Helper()
	parent = t.TempDir()
	body := `{"project":{"owner":"test","number":1},"repositories":["test/repo"],"framework":"none"}`
	if err := os.WriteFile(filepath.Join(parent, ".gh-pmu.json"), []byte(body), 0644); err != nil {
		t.Fatalf("Failed to write parent config: %v", err)
	}
	subdir = filepath.Join(parent, "packages", "app")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatalf("Failed to create subdir: %v", err)
	}
	return parent, subdir
}

// init --yes from a subdirectory of an initialized project refuses before any
// API call, on both init paths, and leaves no nested .gh-pmu.json behind.
func TestInit_YesFromSubdirectory_RefusesAndCreatesNoNestedConfig(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "1", "--repo", "owner/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "owner/repo", "--yes", "--force"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			parent, subdir := seedParentConfigWithSubdir(t)
			parentConfig := filepath.Join(parent, ".gh-pmu.json")
			before, err := os.ReadFile(parentConfig)
			if err != nil {
				t.Fatalf("Failed to read parent config: %v", err)
			}

			oldWd, _ := os.Getwd()
			if err := os.Chdir(subdir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)

			if err := cmd.Execute(); err == nil {
				t.Fatal("Expected init --yes to refuse from a subdirectory of an initialized project")
			}
			if !strings.Contains(errBuf.String(), "parent directory") {
				t.Errorf("Expected the refusal to name the parent-directory config, got: %s", errBuf.String())
			}
			if _, err := os.Stat(filepath.Join(subdir, ".gh-pmu.json")); !os.IsNotExist(err) {
				t.Errorf("Expected no nested .gh-pmu.json in %s, stat returned: %v", subdir, err)
			}
			if _, err := os.Stat(filepath.Join(parent, "packages", ".gh-pmu.json")); !os.IsNotExist(err) {
				t.Errorf("Expected no .gh-pmu.json in the intermediate directory, stat returned: %v", err)
			}
			after, err := os.ReadFile(parentConfig)
			if err != nil {
				t.Fatalf("Failed to re-read parent config: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("Expected the parent config untouched by the refusal, got:\n%s", after)
			}
		})
	}
}

// Without --yes the subdirectory refusal does not offer --yes as the remedy:
// --yes refuses there too.
func TestInit_FromSubdirectoryWithoutYes_DoesNotSuggestYes(t *testing.T) {
	_, subdir := seedParentConfigWithSubdir(t)
	oldWd, _ := os.Getwd()
	if err := os.Chdir(subdir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	cmd := NewRootCommand()
	cmd.SetArgs([]string{"init", "--project", "1", "--repo", "owner/repo"})
	errBuf := new(bytes.Buffer)
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(errBuf)

	if err := cmd.Execute(); err == nil {
		t.Fatal("Expected init to refuse from a subdirectory of an initialized project")
	}
	if !strings.Contains(errBuf.String(), "parent directory") {
		t.Errorf("Expected the parent-directory refusal, got: %s", errBuf.String())
	}
	parentConfig, findErr := config.FindConfigFile(".")
	if findErr != nil {
		t.Fatalf("Failed to resolve the parent config: %v", findErr)
	}
	if !strings.Contains(errBuf.String(), parentConfig) {
		t.Errorf("Expected the refusal to name the parent config %q, got: %s", parentConfig, errBuf.String())
	}
	if strings.Contains(errBuf.String(), "--yes") {
		t.Errorf("Expected no --yes remedy for a parent-directory config, got: %s", errBuf.String())
	}
}

func TestResolveInitTarget_NoConfig_TargetsStartDir(t *testing.T) {
	dir := t.TempDir()
	// A temp directory below another project's config would resolve that config.
	if found, err := config.FindConfigFile(dir); err == nil {
		t.Skipf("temp directory sits below an existing config (%s)", found)
	}

	target, err := resolveInitTarget(dir)
	if err != nil {
		t.Fatalf("resolveInitTarget failed: %v", err)
	}
	if target.Dir != dir {
		t.Errorf("Expected target dir %q, got %q", dir, target.Dir)
	}
	if target.ExistingPath != "" {
		t.Errorf("Expected no existing config, got %q", target.ExistingPath)
	}
}

// The directory init writes to is the directory holding the config its guards
// read, so the preserved state comes from the file that is rewritten.
func TestResolveInitTarget_ConfigInStartDir_ReadsTheFileItTargets(t *testing.T) {
	dir := t.TempDir()
	body := `{"project":{"owner":"test","number":46},"framework":"none"}`
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(body), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	target, err := resolveInitTarget(dir)
	if err != nil {
		t.Fatalf("resolveInitTarget failed: %v", err)
	}
	if target.Dir != dir {
		t.Errorf("Expected target dir %q, got %q", dir, target.Dir)
	}
	if want := filepath.Join(dir, ".gh-pmu.json"); target.ExistingPath != want {
		t.Errorf("Expected the existing config to be the file in the target dir %q, got %q", want, target.ExistingPath)
	}
	if target.Existing.Framework != "none" || target.Existing.Project.Number != 46 {
		t.Errorf("Expected framework none and project #46 read from the target file, got %+v", target.Existing)
	}
}

func TestResolveInitTarget_ConfigInParent_Refuses(t *testing.T) {
	parent, subdir := seedParentConfigWithSubdir(t)

	_, err := resolveInitTarget(subdir)
	if err == nil {
		t.Fatal("Expected a refusal when the config is in a parent directory")
	}
	if !strings.Contains(err.Error(), filepath.Join(parent, ".gh-pmu.json")) {
		t.Errorf("Expected the refusal to name the parent config path, got: %v", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("Expected the refusal to say the config already exists, got: %v", err)
	}
}

// fakeInitCommandClient is a test double for initClient, the whole API surface
// the init command uses: fakeInitClient plus the calls made before the config
// is written. It lets a test run either init path to success without GitHub.
type fakeInitCommandClient struct {
	*fakeInitClient
	project *api.Project // returned by GetProject and CopyProjectFromTemplate
}

func (f *fakeInitCommandClient) GetOwnerID(owner string) (string, error) { return "O_1", nil }
func (f *fakeInitCommandClient) GetProject(owner string, number int) (*api.Project, error) {
	return f.project, nil
}
func (f *fakeInitCommandClient) CopyProjectFromTemplate(ownerID, sourceProjectID, title string) (*api.Project, error) {
	return f.project, nil
}
func (f *fakeInitCommandClient) GetRepositoryID(owner, repo string) (string, error) {
	return "R_1", nil
}
func (f *fakeInitCommandClient) LinkProjectToRepository(projectID, repositoryID string) error {
	return nil
}
func (f *fakeInitCommandClient) FetchFieldsByNames(projectID string, names []string) ([]api.ProjectField, []string) {
	return nil, names
}

// Both init paths, run to success from the directory holding the config, rewrite
// that file and carry its state over: the new project lands in the config in the
// resolved target directory, and the framework, the acceptance, the branch alias,
// an issue_field override and an unowned key are the ones that file held. A path
// that wrote to, or read from, any other directory fails here.
func TestInit_YesInConfigDirectory_RewritesThatConfigAndPreservesItsState(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, ".gh-pmu.json")
			body := `{"version":"` + getVersion() + `","project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"none",` +
				`"defaults":{"priority":"p2","status":"backlog"},` +
				`"fields":{"branch":{"field":"Release"},"status":{"field":"Status","values":{"backlog":"Backlog"},"issue_field":"Stage"}},` +
				`"acceptance":{"accepted":true,"user":"tester","date":"2026-01-01","version":"` + getVersion() + `"},` +
				`"metadata":{"project":{"id":"PVT_old46"},"fields":[]},` +
				`"customKey":{"kept":true}}`
			if err := os.WriteFile(configPath, []byte(body), 0644); err != nil {
				t.Fatalf("Failed to write config: %v", err)
			}

			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()

			oldNewClient := newInitClient
			newInitClient = func() (initClient, error) {
				return &fakeInitCommandClient{
					fakeInitClient: &fakeInitClient{},
					project:        &api.Project{ID: "PVT_new99", Number: 99, Title: "repo"},
				}, nil
			}
			defer func() { newInitClient = oldNewClient }()

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("init failed: %v\n%s", err, errBuf.String())
			}

			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatalf("Failed to read rewritten config: %v", err)
			}
			var got struct {
				Project   ProjectConfig           `json:"project"`
				Framework string                  `json:"framework"`
				Fields    map[string]FieldMapping `json:"fields"`
				Metadata  MetadataSection         `json:"metadata"`
				CustomKey map[string]bool         `json:"customKey"`
				Accepted  *config.Acceptance      `json:"acceptance"`
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("Failed to parse rewritten config: %v", err)
			}
			if got.Project.Number != 99 || got.Metadata.Project.ID != "PVT_new99" {
				t.Errorf("Expected project #99 (PVT_new99) written to %s, got #%d (%s)", configPath, got.Project.Number, got.Metadata.Project.ID)
			}
			if got.Framework != "none" {
				t.Errorf("Expected framework none read from the existing config, got %q", got.Framework)
			}
			if got.Accepted == nil || got.Accepted.User != "tester" {
				t.Errorf("Expected acceptance preserved, got %+v", got.Accepted)
			}
			if got.Fields["branch"].Field != "Release" {
				t.Errorf("Expected branch alias Release preserved, got %q", got.Fields["branch"].Field)
			}
			if got.Fields["status"].IssueField != "Stage" {
				t.Errorf("Expected status issue_field override preserved, got %q", got.Fields["status"].IssueField)
			}
			if !got.CustomKey["kept"] {
				t.Errorf("Expected unowned key customKey preserved, got: %s", data)
			}
		})
	}
}

// stubInitClient replaces newInitClient with a fake for the test and returns a
// counter of how many times init built a client.
func stubInitClient(t *testing.T) *int {
	t.Helper()
	calls := 0
	oldNewClient := newInitClient
	newInitClient = func() (initClient, error) {
		calls++
		return &fakeInitCommandClient{
			fakeInitClient: &fakeInitClient{},
			project:        &api.Project{ID: "PVT_new99", Number: 99, Title: "repo"},
		}, nil
	}
	t.Cleanup(func() { newInitClient = oldNewClient })
	return &calls
}

// An existing config that cannot be parsed, or cannot be read at all (here a
// directory by the config's name), is carried on the target as ExistingErr
// naming the file: it is never an absent config.
func TestResolveInitTarget_UnusableExistingConfig_CarriesErrorNamingTheFile(t *testing.T) {
	seeds := map[string]func(path string) error{
		"unparsable": func(path string) error { return os.WriteFile(path, []byte("not json"), 0644) },
		"unreadable": func(path string) error { return os.Mkdir(path, 0755) },
	}
	for name, seed := range seeds {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, ".gh-pmu.json")
			if err := seed(configPath); err != nil {
				t.Fatalf("Failed to seed config: %v", err)
			}

			target, err := resolveInitTarget(dir)
			if err != nil {
				t.Fatalf("resolveInitTarget failed: %v", err)
			}
			if target.Dir != dir || target.ExistingPath != configPath {
				t.Errorf("Expected target %q with existing config %q, got %+v", dir, configPath, target)
			}
			if target.ExistingErr == nil {
				t.Fatal("Expected ExistingErr for a config that cannot be read or parsed")
			}
			if !strings.Contains(target.ExistingErr.Error(), configPath) {
				t.Errorf("Expected ExistingErr to name %q, got: %v", configPath, target.ExistingErr)
			}
		})
	}
}

func TestResolveInitTarget_ReadableConfig_HasNoExistingErr(t *testing.T) {
	dir := t.TempDir()
	body := `{"project":{"owner":"test","number":46}}`
	if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(body), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	target, err := resolveInitTarget(dir)
	if err != nil {
		t.Fatalf("resolveInitTarget failed: %v", err)
	}
	if target.ExistingErr != nil {
		t.Errorf("Expected no ExistingErr for a readable config, got: %v", target.ExistingErr)
	}
}

// init --yes on either path refuses an existing config it cannot parse rather
// than reading it as "no existing project": the file is named, --force is
// offered, the file is left as it was and no client is built.
func TestInit_YesWithUnparsableConfig_RefusesWithoutForce(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte("not json"), 0644); err != nil {
				t.Fatalf("Failed to write config: %v", err)
			}
			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()
			clientCalls := stubInitClient(t)

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)

			if err := cmd.Execute(); err == nil {
				t.Fatal("Expected init --yes to refuse an existing config it cannot parse")
			}
			configPath, findErr := config.FindConfigFile(".")
			if findErr != nil {
				t.Fatalf("Failed to resolve the config path: %v", findErr)
			}
			if !strings.Contains(errBuf.String(), configPath) {
				t.Errorf("Expected the refusal to name %q, got: %s", configPath, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), "--force") {
				t.Errorf("Expected the refusal to offer --force, got: %s", errBuf.String())
			}
			if after, err := os.ReadFile(configPath); err != nil || string(after) != "not json" {
				t.Errorf("Expected the config left untouched, got %q (err %v)", after, err)
			}
			if *clientCalls != 0 {
				t.Errorf("Expected no client built before the refusal, got %d", *clientCalls)
			}
		})
	}
}

// With --force, init replaces a config it cannot parse on either path.
func TestInit_YesForceWithUnparsableConfig_ReplacesIt(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--framework", "none", "--yes", "--force"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--framework", "none", "--yes", "--force"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, ".gh-pmu.json")
			if err := os.WriteFile(configPath, []byte("not json"), 0644); err != nil {
				t.Fatalf("Failed to write config: %v", err)
			}
			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()
			stubInitClient(t)

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Expected --force to proceed, got: %v\n%s", err, errBuf.String())
			}

			cfg, err := config.Load(configPath)
			if err != nil {
				t.Fatalf("Expected a parsable config after --force, got: %v", err)
			}
			if cfg.Project.Number != 99 {
				t.Errorf("Expected project #99 written, got #%d", cfg.Project.Number)
			}
		})
	}
}

// init --yes on either path refuses an existing config it cannot read at all
// (here a directory by the config's name) the same way it refuses one it cannot
// parse: the file is named, --force is offered and no client is built, so the
// unread file is never taken for "no existing project" (#1032).
func TestInit_YesWithUnreadableConfig_RefusesWithoutForce(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".gh-pmu.json"), 0755); err != nil {
				t.Fatalf("Failed to seed an unreadable config: %v", err)
			}
			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()
			clientCalls := stubInitClient(t)

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)

			if err := cmd.Execute(); err == nil {
				t.Fatal("Expected init --yes to refuse an existing config it cannot read")
			}
			configPath, findErr := config.FindConfigFile(".")
			if findErr != nil {
				t.Fatalf("Failed to resolve the config path: %v", findErr)
			}
			if !strings.Contains(errBuf.String(), configPath) {
				t.Errorf("Expected the refusal to name %q, got: %s", configPath, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), "cannot be read or parsed") {
				t.Errorf("Expected the refusal to say the config cannot be read, got: %s", errBuf.String())
			}
			if !strings.Contains(errBuf.String(), "--force") {
				t.Errorf("Expected the refusal to offer --force, got: %s", errBuf.String())
			}
			if info, err := os.Stat(configPath); err != nil || !info.IsDir() {
				t.Errorf("Expected the unreadable config left as it was (err %v)", err)
			}
			if *clientCalls != 0 {
				t.Errorf("Expected no client built before the refusal, got %d", *clientCalls)
			}
		})
	}
}

// init --yes --force on either path refuses an existing config it cannot
// replace (here a directory by the config's name): --force only covers a file
// init can write over, and a write that would fail must fail before any remote
// step runs, not after the project was copied, reconciled or linked (#1050).
// The run fails before a client is built and leaves the directory in place.
func TestInit_YesForceWithUnwritableConfig_RefusesBeforeAnyClient(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--framework", "none", "--yes", "--force"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--framework", "none", "--yes", "--force"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".gh-pmu.json"), 0755); err != nil {
				t.Fatalf("Failed to seed an unreadable config: %v", err)
			}
			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()
			clientCalls := stubInitClient(t)

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(errBuf)

			if err := cmd.Execute(); err == nil {
				t.Fatal("Expected init --yes --force to refuse a config it cannot replace")
			}
			if *clientCalls != 0 {
				t.Errorf("Expected no client built before the refusal, got %d", *clientCalls)
			}
			configPath := filepath.Join(dir, ".gh-pmu.json")
			if !strings.Contains(errBuf.String(), "cannot be replaced") {
				t.Errorf("Expected the refusal to say the config cannot be replaced, got: %s", errBuf.String())
			}
			if info, err := os.Stat(configPath); err != nil || !info.IsDir() {
				t.Errorf("Expected the directory left in place (err %v)", err)
			}
		})
	}
}

// guardExisting with --force refuses an unparsable config that cannot be opened
// for writing, naming the file, rather than letting the run reach a write that
// fails after its remote steps (#1050).
func TestGuardExisting_ForceWithReadOnlyUnparsableConfig_Refuses(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte("not json"), 0444); err != nil {
		t.Fatalf("Failed to seed a read-only config: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(configPath, 0644) })
	if f, err := os.OpenFile(configPath, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Skip("a read-only file is still writable here (running as root)")
	}

	target, err := resolveInitTarget(dir)
	if err != nil {
		t.Fatalf("resolveInitTarget failed: %v", err)
	}
	err = target.guardExisting(true, true)
	if err == nil {
		t.Fatal("Expected --force to refuse a config it cannot write over")
	}
	if !strings.Contains(err.Error(), configPath) || !strings.Contains(err.Error(), "cannot be replaced") {
		t.Errorf("Expected the refusal to name %q and say it cannot be replaced, got: %v", configPath, err)
	}
}

// guardExisting with --yes refuses a readable config that cannot be opened for
// writing: the run would otherwise read it, run its remote steps and fail only
// at the final write (#1050).
func TestGuardExisting_YesWithReadOnlyReadableConfig_Refuses(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(configPath, []byte(`{"project":{"owner":"test","number":46}}`), 0444); err != nil {
		t.Fatalf("Failed to seed a read-only config: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(configPath, 0644) })
	if f, err := os.OpenFile(configPath, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Skip("a read-only file is still writable here (running as root)")
	}

	target, err := resolveInitTarget(dir)
	if err != nil {
		t.Fatalf("resolveInitTarget failed: %v", err)
	}
	err = target.guardExisting(true, false)
	if err == nil {
		t.Fatal("Expected --yes to refuse a config it cannot write over")
	}
	if !strings.Contains(err.Error(), configPath) || !strings.Contains(err.Error(), "cannot be replaced") {
		t.Errorf("Expected the refusal to name %q and say it cannot be replaced, got: %v", configPath, err)
	}
}

// idpfReconcileFields is a project whose required fields validate and whose
// Priority field lacks P3: the IDPF branch of init sends exactly one options
// update (P3 appended), and a non-IDPF run sends none. That update is how a
// test sees whether the IDPF branch ran.
func idpfReconcileFields(t *testing.T) []api.ProjectField {
	t.Helper()
	var status []api.FieldOption
	for i, def := range canonicalStatusDefs(t) {
		status = append(status, api.FieldOption{ID: fmt.Sprintf("s%d", i), Name: def.Name, Color: def.Color})
	}
	return []api.ProjectField{
		{ID: "F", Name: "Status", DataType: "SINGLE_SELECT", Options: status},
		priorityP0ToP2(),
	}
}

// initRun is what one runInitInDir call observed.
type initRun struct {
	fake        *fakeInitClient
	clientCalls int // how many times init built a client
	err         error
	stderr      string
}

// runInitInDir runs init with args from dir against a fake client serving
// idpfReconcileFields. existingConfig, when not empty, is written as the
// directory's .gh-pmu.json first.
func runInitInDir(t *testing.T, dir, existingConfig string, args []string) initRun {
	t.Helper()
	if existingConfig != "" {
		if err := os.WriteFile(filepath.Join(dir, ".gh-pmu.json"), []byte(existingConfig), 0644); err != nil {
			t.Fatalf("Failed to write config: %v", err)
		}
	}
	oldWd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Failed to chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWd) }()

	run := initRun{fake: &fakeInitClient{getFieldsResult: idpfReconcileFields(t)}}
	oldNewClient := newInitClient
	newInitClient = func() (initClient, error) {
		run.clientCalls++
		return &fakeInitCommandClient{
			fakeInitClient: run.fake,
			project:        &api.Project{ID: "PVT_new99", Number: 99, Title: "repo"},
		}, nil
	}
	defer func() { newInitClient = oldNewClient }()

	cmd := NewRootCommand()
	cmd.SetArgs(args)
	errBuf := new(bytes.Buffer)
	cmd.SetOut(new(bytes.Buffer))
	cmd.SetErr(errBuf)
	run.err = cmd.Execute()
	run.stderr = errBuf.String()
	return run
}

// assertIDPFReconcileRan fails unless the fake saw the one options update the
// IDPF branch sends for idpfReconcileFields: P0-P2 kept and P3 appended.
func assertIDPFReconcileRan(t *testing.T, fake *fakeInitClient) {
	t.Helper()
	if len(fake.updateOptionsCalls) != 1 {
		t.Fatalf("Expected the IDPF branch to send one Priority options update, got %d", len(fake.updateOptionsCalls))
	}
	if sent := fake.updateOptionsCalls[0]; len(sent) != 4 || sent[3].Name != "P3" {
		t.Errorf("Expected P0-P2 kept and P3 appended, got %+v", sent)
	}
}

// The shared predicate reads a framework string case-insensitively, IDPF-prefixed
// values included, empty and none excluded, and Config.IsIDPF answers the same.
func TestIsIDPFFramework_MatchesConfigIsIDPF(t *testing.T) {
	cases := map[string]bool{
		"IDPF": true, "idpf": true, "Idpf": true, "IDPF-Agile": true, "idpf-agile": true,
		"": false, "none": false, "None": false, "scrum": false,
	}
	for framework, want := range cases {
		if got := config.IsIDPFFramework(framework); got != want {
			t.Errorf("IsIDPFFramework(%q) = %v, want %v", framework, got, want)
		}
		if got := (&config.Config{Framework: framework}).IsIDPF(); got != want {
			t.Errorf("Config{Framework: %q}.IsIDPF() = %v, want %v", framework, got, want)
		}
	}
}

// --framework is matched case-insensitively: a non-canonical spelling of IDPF
// runs the IDPF branch on both init paths and is written as "IDPF" (#1033).
func TestInit_FrameworkFlagNonCanonicalIDPF_RunsIDPFBranchAndWritesCanonicalSpelling(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo"},
	}
	for name, args := range paths {
		for _, value := range []string{"idpf", "Idpf"} {
			t.Run(name+"/"+value, func(t *testing.T) {
				dir := t.TempDir()

				run := runInitInDir(t, dir, "", append(append([]string{}, args...), "--framework", value))
				if run.err != nil {
					t.Fatalf("init --framework %s failed: %v\n%s", value, run.err, run.stderr)
				}
				assertIDPFReconcileRan(t, run.fake)

				cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
				if err != nil {
					t.Fatalf("Failed to load written config: %v", err)
				}
				if cfg.Framework != "IDPF" {
					t.Errorf("Expected --framework %s written as IDPF, got %q", value, cfg.Framework)
				}
			})
		}
	}
}

// A non-canonical spelling of none is accepted too: the IDPF branch is skipped
// and the config carries "none".
func TestInit_FrameworkFlagNonCanonicalNone_SkipsIDPFBranchAndWritesCanonicalSpelling(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--framework", "NONE"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--framework", "NONE"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			run := runInitInDir(t, dir, "", args)
			if run.err != nil {
				t.Fatalf("init --framework NONE failed: %v\n%s", run.err, run.stderr)
			}
			if len(run.fake.updateOptionsCalls) != 0 {
				t.Errorf("Expected no IDPF reconcile for --framework NONE, got %d option updates", len(run.fake.updateOptionsCalls))
			}

			cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
			if err != nil {
				t.Fatalf("Failed to load written config: %v", err)
			}
			if cfg.Framework != "none" {
				t.Errorf("Expected --framework NONE written as none, got %q", cfg.Framework)
			}
		})
	}
}

// A --framework value outside the accepted set is rejected on both init paths
// before any API call: an IDPF-prefixed value such as IDPF-Agile included, and
// also when an existing config's framework would have replaced it. The refusal
// names the value and the accepted set, and nothing is written.
func TestInit_FrameworkFlagUnknown_RejectedBeforeAnyAPICall(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	existing := `{"project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"IDPF"}`
	for name, args := range paths {
		for _, value := range []string{"bogus", "IDPF-Agile", "idpf-agile", " IDPF"} {
			for seedName, seed := range map[string]string{"no config": "", "existing config": existing} {
				t.Run(name+"/"+value+"/"+seedName, func(t *testing.T) {
					dir := t.TempDir()
					configPath := filepath.Join(dir, ".gh-pmu.json")

					run := runInitInDir(t, dir, seed, append(append([]string{}, args...), "--framework", value))
					if run.err == nil {
						t.Fatalf("Expected init --framework %q to be rejected", value)
					}
					if !strings.Contains(run.stderr, fmt.Sprintf("%q", value)) {
						t.Errorf("Expected the refusal to name the value %q, got: %s", value, run.stderr)
					}
					if !strings.Contains(run.stderr, "IDPF or none") {
						t.Errorf("Expected the refusal to name the accepted set, got: %s", run.stderr)
					}
					if run.clientCalls != 0 {
						t.Errorf("Expected no client built before the refusal, got %d", run.clientCalls)
					}
					after, err := os.ReadFile(configPath)
					if seed == "" {
						if !os.IsNotExist(err) {
							t.Errorf("Expected no config written by a rejected run, stat returned: %v", err)
						}
					} else if err != nil || string(after) != seed {
						t.Errorf("Expected the existing config untouched, got %q (err %v)", after, err)
					}
				})
			}
		}
	}
}

// A re-init preserves the framework of the existing config. When that framework
// is a non-canonical IDPF spelling, both init paths still run the IDPF branch,
// as every other command reading that config through Config.IsIDPF does (#1033).
func TestInit_ReinitWithNonCanonicalIDPFFramework_RunsIDPFBranchOnBothPaths(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for name, args := range paths {
		for _, framework := range []string{"idpf", "Idpf", "IDPF-Agile"} {
			t.Run(name+"/"+framework, func(t *testing.T) {
				dir := t.TempDir()
				body := `{"project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"` + framework + `"}`

				run := runInitInDir(t, dir, body, args)
				if run.err != nil {
					t.Fatalf("init failed: %v\n%s", run.err, run.stderr)
				}
				assertIDPFReconcileRan(t, run.fake)

				cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
				if err != nil {
					t.Fatalf("Failed to load rewritten config: %v", err)
				}
				if cfg.Framework != framework {
					t.Errorf("Expected the existing framework %q preserved, got %q", framework, cfg.Framework)
				}
			})
		}
	}
}

// On a re-init, an explicit --framework wins over the framework preserved from
// the existing config on both init paths: a config carrying none, re-initialized
// with --framework IDPF, runs the IDPF branch and is written as IDPF (#1066).
func TestInit_ReinitWithExplicitFramework_FlagWinsOverPreservedFramework(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes", "--framework", "IDPF"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force", "--framework", "IDPF"},
	}
	body := `{"project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"none"}`
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			run := runInitInDir(t, dir, body, args)
			if run.err != nil {
				t.Fatalf("init failed: %v\n%s", run.err, run.stderr)
			}
			assertIDPFReconcileRan(t, run.fake)

			cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
			if err != nil {
				t.Fatalf("Failed to load rewritten config: %v", err)
			}
			if cfg.Framework != "IDPF" {
				t.Errorf("Expected the explicit --framework IDPF written over the preserved none, got %q", cfg.Framework)
			}
		})
	}
}

// On a re-init with no --framework, a framework preserved from the existing
// config that is outside the accepted set and not IDPF-prefixed (a typo such as
// ipdf) is rejected on both init paths before any API call. The refusal names
// the value, and the config is left untouched (#1066).
func TestInit_ReinitWithUnknownPreservedFramework_RejectedBeforeAnyAPICall(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for name, args := range paths {
		for _, framework := range []string{"ipdf", "scrum"} {
			t.Run(name+"/"+framework, func(t *testing.T) {
				dir := t.TempDir()
				body := `{"project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"` + framework + `"}`

				run := runInitInDir(t, dir, body, args)
				if run.err == nil {
					t.Fatalf("Expected re-init over framework %q to be rejected", framework)
				}
				if !strings.Contains(run.stderr, fmt.Sprintf("%q", framework)) {
					t.Errorf("Expected the refusal to name the value %q, got: %s", framework, run.stderr)
				}
				if run.clientCalls != 0 {
					t.Errorf("Expected no client built before the refusal, got %d", run.clientCalls)
				}
				if after, err := os.ReadFile(filepath.Join(dir, ".gh-pmu.json")); err != nil || string(after) != body {
					t.Errorf("Expected the existing config untouched, got %q (err %v)", after, err)
				}
			})
		}
	}
}

// On a re-init with no --framework, a preserved framework in the accepted set
// (any case) or IDPF-prefixed is kept as found on both init paths, and the IDPF
// branch runs exactly when config.IsIDPFFramework reads it as IDPF (#1066).
func TestInit_ReinitWithAcceptedPreservedFramework_KeptAsFound(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	cases := []struct {
		framework string
		idpf      bool
	}{
		{"IDPF", true},
		{"idpf", true},
		{"IDPF-Agile", true},
		{"idpf-agile", true},
		{"none", false},
		{"None", false},
	}
	for name, args := range paths {
		for _, tc := range cases {
			t.Run(name+"/"+tc.framework, func(t *testing.T) {
				dir := t.TempDir()
				body := `{"project":{"owner":"test","number":46},"repositories":["test/repo"],"framework":"` + tc.framework + `"}`

				run := runInitInDir(t, dir, body, args)
				if run.err != nil {
					t.Fatalf("init over framework %q failed: %v\n%s", tc.framework, run.err, run.stderr)
				}
				if tc.idpf {
					assertIDPFReconcileRan(t, run.fake)
				} else if len(run.fake.updateOptionsCalls) != 0 {
					t.Errorf("Expected no IDPF reconcile for framework %q, got %d option updates", tc.framework, len(run.fake.updateOptionsCalls))
				}

				cfg, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
				if err != nil {
					t.Fatalf("Failed to load rewritten config: %v", err)
				}
				if cfg.Framework != tc.framework {
					t.Errorf("Expected the preserved framework %q kept as found, got %q", tc.framework, cfg.Framework)
				}
			})
		}
	}
}

// checkPreservedInitFramework accepts the accepted set in any case and any
// IDPF-prefixed value, and refuses anything else with an error naming the value
// and the config path.
func TestCheckPreservedInitFramework(t *testing.T) {
	cases := []struct {
		value string
		ok    bool
	}{
		{"IDPF", true}, {"idpf", true}, {"IDPF-Agile", true}, {"none", true}, {"NONE", true},
		{"ipdf", false}, {"scrum", false}, {"nonee", false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			err := checkPreservedInitFramework(tc.value, "/x/.gh-pmu.json")
			if tc.ok {
				if err != nil {
					t.Errorf("Expected %q kept, got: %v", tc.value, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Expected %q rejected", tc.value)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.value)) || !strings.Contains(err.Error(), "/x/.gh-pmu.json") {
				t.Errorf("Expected the error to name %q and the config path, got: %v", tc.value, err)
			}
		})
	}
}

// Re-init keeps the user's edits to the keys init writes, on both init paths:
// defaults with labels, an added triage rule, a second repository, a custom
// field alias and a renamed status value alias, next to the newly generated
// value aliases (#1086).
func TestInit_Reinit_KeepsUserEditsOnBothPaths(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	existing := `{
  "project": {"owner": "test", "number": 46},
  "repositories": ["test/repo", "test/docs"],
  "framework": "IDPF",
  "defaults": {"priority": "p1", "status": "ready", "labels": ["team-a"]},
  "fields": {
    "area": {"field": "Area", "values": {"ui": "Frontend"}},
    "status": {"field": "Status", "values": {"wip": "In progress"}}
  },
  "triage": {"stale": {"query": "is:open label:stale", "apply": {"labels": ["old"], "fields": {"priority": "p2"}}, "interactive": {"status": true}}}
}`
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			run := runInitInDir(t, dir, existing, args)
			if run.err != nil {
				t.Fatalf("init failed: %v\n%s", run.err, run.stderr)
			}

			got, err := config.Load(filepath.Join(dir, ".gh-pmu.json"))
			if err != nil {
				t.Fatalf("Failed to load rewritten config: %v", err)
			}
			if got.Project.Number != 99 {
				t.Fatalf("Expected the config rewritten for project #99, got #%d", got.Project.Number)
			}
			wantDefaults := config.Defaults{Priority: "p1", Status: "ready", Labels: []string{"team-a"}}
			if !reflect.DeepEqual(got.Defaults, wantDefaults) {
				t.Errorf("defaults = %+v, want %+v", got.Defaults, wantDefaults)
			}
			wantTriage := map[string]config.Triage{"stale": {
				Query:       "is:open label:stale",
				Apply:       config.TriageApply{Labels: []string{"old"}, Fields: map[string]string{"priority": "p2"}},
				Interactive: config.TriageInteractive{Status: true},
			}}
			if !reflect.DeepEqual(got.Triage, wantTriage) {
				t.Errorf("triage = %+v, want %+v", got.Triage, wantTriage)
			}
			if want := []string{"test/repo", "test/docs"}; !reflect.DeepEqual(got.Repositories, want) {
				t.Errorf("repositories = %v, want %v", got.Repositories, want)
			}
			if area := got.Fields["area"]; area.Field != "Area" || area.Values["ui"] != "Frontend" {
				t.Errorf("custom alias area = %+v, want it kept", area)
			}
			status := got.Fields["status"].Values
			if status["wip"] != "In progress" {
				t.Errorf("renamed status alias wip = %q, want %q", status["wip"], "In progress")
			}
			if status["backlog"] != "Backlog" || status["in_progress"] != "In progress" {
				t.Errorf("Expected the generated status aliases added, got %v", status)
			}
		})
	}
}

// reinitOver writes existing as dir's config, re-initializes it with metadata
// for --repo owner/repo and returns the loaded result and the warnings.
func reinitOver(t *testing.T, existing string, metadata *ProjectMetadata) (*config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".gh-pmu.json")
	if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
		t.Fatalf("write existing config: %v", err)
	}
	cfg := &InitConfig{ProjectOwner: "owner", ProjectNumber: 1, Repositories: []string{"owner/repo"}}
	var warn bytes.Buffer
	if err := writeConfigWithMetadata(dir, cfg, metadata, &warn); err != nil {
		t.Fatalf("writeConfigWithMetadata: %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	return loaded, warn.String()
}

// selectField is a single-select field's metadata with the named options.
func selectField(name string, options ...string) FieldMetadata {
	field := FieldMetadata{ID: "F_" + name, Name: name, DataType: "SINGLE_SELECT"}
	for _, option := range options {
		field.Options = append(field.Options, OptionMetadata{ID: "O_" + option, Name: option})
	}
	return field
}

// A --repo the existing list does not hold becomes the first repository, the
// one commands act on, and the existing entries follow. One it holds, in any
// case, leaves the list as the user wrote it (#1086).
func TestWriteConfigWithMetadata_ReinitRepositories(t *testing.T) {
	cases := map[string]struct {
		existing string
		want     []string
	}{
		"new --repo":           {`["owner/old","owner/docs"]`, []string{"owner/repo", "owner/old", "owner/docs"}},
		"listed second":        {`["owner/docs","owner/repo"]`, []string{"owner/docs", "owner/repo"}},
		"listed in other case": {`["Owner/Repo","owner/docs"]`, []string{"Owner/Repo", "owner/docs"}},
		"empty existing list":  {`[]`, []string{"owner/repo"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := reinitOver(t, `{"repositories":`+tc.existing+`}`, &ProjectMetadata{ProjectID: "PVT_x"})
			if !reflect.DeepEqual(got.Repositories, tc.want) {
				t.Errorf("repositories = %v, want %v", got.Repositories, tc.want)
			}
		})
	}
}

// An existing value alias is kept, taking the board's spelling of its option.
// One that names no option on the board gives way, with a warning, to a
// generated alias of the same name, and is otherwise left as written (#1086).
func TestWriteConfigWithMetadata_ReinitMergesValueAliases(t *testing.T) {
	existing := `{"fields":{
  "status":{"field":"Status","values":{"wip":"In Progress","done":"Complete","icebox":"Icebox"}},
  "priority":{"field":"Priority","values":{"urgent":"P0","p1":"P2"}}
}}`
	got, warn := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x", Fields: []FieldMetadata{
		selectField("Status", "In progress", "Done"),
		selectField("Priority", "P0", "P1", "P2"),
	}})

	wantStatus := map[string]string{"wip": "In progress", "in_progress": "In progress", "done": "Done", "icebox": "Icebox"}
	if !reflect.DeepEqual(got.Fields["status"].Values, wantStatus) {
		t.Errorf("status values = %v, want %v", got.Fields["status"].Values, wantStatus)
	}
	wantPriority := map[string]string{"urgent": "P0", "p0": "P0", "p1": "P2", "p2": "P2"}
	if !reflect.DeepEqual(got.Fields["priority"].Values, wantPriority) {
		t.Errorf("priority values = %v, want %v", got.Fields["priority"].Values, wantPriority)
	}
	if !strings.Contains(warn, `"done"`) || !strings.Contains(warn, `"Complete"`) {
		t.Errorf("Expected a warning naming the replaced alias and its old value, got: %q", warn)
	}
}

// A status or priority alias pointed at another board field keeps that field
// and takes its generated aliases from that field's options, never from the
// standard field's (#1086).
func TestWriteConfigWithMetadata_ReinitKeepsRepointedFieldAlias(t *testing.T) {
	existing := `{"fields":{"priority":{"field":"Severity","values":{"sev1":"Critical"}}}}`
	got, _ := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x", Fields: []FieldMetadata{
		selectField("Priority", "P0", "P1", "P2"),
		selectField("Severity", "Critical", "Minor"),
	}})

	want := config.Field{Field: "Severity", Values: map[string]string{"sev1": "Critical", "critical": "Critical", "minor": "Minor"}}
	if !reflect.DeepEqual(got.Fields["priority"], want) {
		t.Errorf("priority alias = %+v, want %+v", got.Fields["priority"], want)
	}
}

// An existing config whose settings cannot all be read is reported, and the
// readable ones are still carried over (#1086).
func TestWriteConfigWithMetadata_ReinitWarnsOnUnreadableSettings(t *testing.T) {
	existing := `{"repositories":["owner/repo","owner/docs"],"defaults":{"priority":"p1","status":"ready","labels":"team-a"}}`
	got, warn := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x"})

	if !strings.Contains(warn, "not carried over") || !strings.Contains(warn, "labels") {
		t.Errorf("Expected a warning naming the setting that was not carried over, got: %q", warn)
	}
	if want := []string{"owner/repo", "owner/docs"}; !reflect.DeepEqual(got.Repositories, want) {
		t.Errorf("repositories = %v, want %v", got.Repositories, want)
	}
}

// An existing repositories entry that config validation rejects is reported and
// left out, so re-init still writes a config the commands accept (#1086).
func TestWriteConfigWithMetadata_ReinitDropsInvalidRepositories(t *testing.T) {
	existing := `{"repositories":["myrepo","owner/docs",7]}`
	got, warn := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x"})

	if want := []string{"owner/repo", "owner/docs"}; !reflect.DeepEqual(got.Repositories, want) {
		t.Errorf("repositories = %q, want %q", got.Repositories, want)
	}
	if !strings.Contains(warn, `"myrepo"`) {
		t.Errorf("Expected a warning naming the dropped entry, got: %q", warn)
	}
}

// A default that cannot be read takes the generated value rather than being
// written empty, and the readable ones are kept (#1086).
func TestWriteConfigWithMetadata_ReinitUnreadableDefaults(t *testing.T) {
	cases := map[string]struct {
		defaults string
		want     config.Defaults
	}{
		"not an object":      {`"p1"`, config.Defaults{Priority: "p2", Status: "backlog"}},
		"one mistyped value": {`{"priority":1,"status":"ready"}`, config.Defaults{Priority: "p2", Status: "ready"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := reinitOver(t, `{"defaults":`+tc.defaults+`}`, &ProjectMetadata{ProjectID: "PVT_x"})
			if !reflect.DeepEqual(got.Defaults, tc.want) {
				t.Errorf("defaults = %+v, want %+v", got.Defaults, tc.want)
			}
		})
	}
}

// An existing value alias replaces the generated one of any case, since value
// aliases resolve case-insensitively: a remap such as P1 -> P2 still holds for
// p1 after re-init (#1086).
func TestWriteConfigWithMetadata_ReinitMatchesValueAliasesIgnoringCase(t *testing.T) {
	existing := `{"fields":{"priority":{"field":"Priority","values":{"P1":"P2"}}}}`
	cases := map[string][]FieldMetadata{
		"options on the board":   {selectField("Priority", "P0", "P1", "P2")},
		"field not on the board": nil,
	}
	for name, fields := range cases {
		t.Run(name, func(t *testing.T) {
			got, _ := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x", Fields: fields})

			want := map[string]string{"p0": "P0", "P1": "P2", "p2": "P2"}
			if !reflect.DeepEqual(got.Fields["priority"].Values, want) {
				t.Errorf("priority values = %v, want %v", got.Fields["priority"].Values, want)
			}
			if resolved := got.ResolveFieldValue("priority", "p1"); resolved != "P2" {
				t.Errorf("p1 resolves to %q, want P2", resolved)
			}
		})
	}
}

// Whatever a carried-over field alias names that the board does not have is
// kept, as it may be deliberate, and reported (#1086).
func TestWriteConfigWithMetadata_ReinitWarnsOnUnresolvableAliases(t *testing.T) {
	board := []FieldMetadata{
		selectField("Status", "Review"),
		selectField("Priority", "P0"),
		selectField("Area", "Frontend"),
		{ID: "F_Team", Name: "Team", DataType: "TEXT"},
	}
	cases := map[string]struct {
		alias, mapping string
		warned         []string // nil: no warning at all
	}{
		"renamed option": {"status", `{"field":"Status","values":{"in_review":"In review"}}`,
			[]string{`fields.status alias "in_review"`, `"In review"`}},
		"custom alias value": {"area", `{"field":"Area","values":{"api":"Backend"}}`,
			[]string{`fields.area alias "api"`, `"Backend"`}},
		"repointed to absent field": {"priority", `{"field":"Severity","values":{"sev1":"Critical"}}`,
			[]string{"fields.priority", `"Severity"`}},
		"custom alias of absent field": {"size", `{"field":"Size","values":{"s":"Small"}}`,
			[]string{"fields.size", `"Size"`}},
		"value on the board":  {"area", `{"field":"Area","values":{"ui":"Frontend"}}`, nil},
		"value of text field": {"team", `{"field":"Team","values":{"core":"Core team"}}`, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, warn := reinitOver(t, `{"fields":{"`+tc.alias+`":`+tc.mapping+`}}`,
				&ProjectMetadata{ProjectID: "PVT_x", Fields: board})

			var want config.Field
			if err := json.Unmarshal([]byte(tc.mapping), &want); err != nil {
				t.Fatalf("parse mapping: %v", err)
			}
			for alias, value := range want.Values {
				if got.Fields[tc.alias].Values[alias] != value {
					t.Errorf("%s alias %q = %q, want %q kept", tc.alias, alias, got.Fields[tc.alias].Values[alias], value)
				}
			}
			if tc.warned == nil && warn != "" {
				t.Errorf("Expected no warning, got: %q", warn)
			}
			for _, part := range tc.warned {
				if !strings.Contains(warn, part) {
					t.Errorf("Expected the warning to contain %q, got: %q", part, warn)
				}
			}
		})
	}
}

// A triage rule or field alias that cannot be read is reported and left out
// whole: written back partly decoded, a rule would carry an empty query, which
// selects every open issue (#1086).
func TestWriteConfigWithMetadata_ReinitDropsUnreadableEntries(t *testing.T) {
	existing := `{
  "triage": {"stale": {"query": 5, "apply": {"labels": ["old"]}}, "ok": {"query": "is:open"}},
  "fields": {"area": "Area", "priority": {"field": "Severity", "values": "x"}}
}`
	got, warn := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x"})

	if _, ok := got.Triage["stale"]; ok || got.Triage["ok"].Query != "is:open" {
		t.Errorf("triage = %+v, want only the readable rule", got.Triage)
	}
	if area, ok := got.Fields["area"]; ok {
		t.Errorf("Expected the unreadable alias area left out, got %+v", area)
	}
	if priority := got.Fields["priority"]; priority.Field != "Priority" || priority.Values["p0"] != "P0" {
		t.Errorf("priority = %+v, want the generated alias", priority)
	}
	for _, name := range []string{"triage.stale", "fields.area", "fields.priority"} {
		if !strings.Contains(warn, name) {
			t.Errorf("Expected a warning naming %s, got: %q", name, warn)
		}
	}
}

// Keys a field alias carries that init does not model are written back, on an
// alias init generates and on a custom one, as config.Save keeps them (#1086).
func TestWriteConfigWithMetadata_ReinitKeepsUnmodeledAliasKeys(t *testing.T) {
	existing := `{"fields":{
  "status":{"field":"Status","values":{},"note":{"owner":"ops"}},
  "area":{"field":"Area","note":"x"}
}}`
	got, _ := reinitOver(t, existing, &ProjectMetadata{ProjectID: "PVT_x"})

	for alias, want := range map[string]string{"status": `"note":{"owner":"ops"}`, "area": `"note":"x"`} {
		data, err := json.Marshal(got.Fields[alias])
		if err != nil {
			t.Fatalf("marshal %s: %v", alias, err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			t.Fatalf("compact %s: %v", alias, err)
		}
		if !strings.Contains(compact.String(), want) {
			t.Errorf("fields.%s = %s, want %s kept", alias, compact.String(), want)
		}
	}
}

// #1111: both init paths name the project by its title, which other users can
// write.
func TestInit_SuccessLineStripsControlCharsFromProjectTitle(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--framework", "none"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--framework", "none"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			oldWd, _ := os.Getwd()
			if err := os.Chdir(dir); err != nil {
				t.Fatalf("Failed to chdir: %v", err)
			}
			defer func() { _ = os.Chdir(oldWd) }()

			oldNewClient := newInitClient
			newInitClient = func() (initClient, error) {
				return &fakeInitCommandClient{
					fakeInitClient: &fakeInitClient{},
					project:        &api.Project{ID: "PVT_new99", Number: 99, Title: "Board " + hostileTitle},
				}, nil
			}
			defer func() { newInitClient = oldNewClient }()

			cmd := NewRootCommand()
			cmd.SetArgs(args)
			out := new(bytes.Buffer)
			errBuf := new(bytes.Buffer)
			cmd.SetOut(out)
			cmd.SetErr(errBuf)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("init failed: %v\n%s", err, errBuf.String())
			}

			assertStrippedOutput(t, out.String(), "for Board "+hostileTitleStripped+" (#99) [")
		})
	}
}

// init used to take everything after the first slash as the repository name, so
// an extra component got as far as copying the project and writing a config
// that every later command rejected (#1132).
func TestInit_RepoWithExtraComponent_CopiesNoProjectAndWritesNoConfig(t *testing.T) {
	paths := map[string]initOptions{
		"--project":        {project: 99, repo: "owner/repo/extra"},
		"--source-project": {sourceProject: 5, repo: "owner/repo/extra"},
	}
	for name, opts := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			chdirTemp(t, dir)

			clients := 0
			newClient := func() (initClient, error) {
				clients++
				return &fakeInitCommandClient{
					fakeInitClient: &fakeInitClient{},
					project:        &api.Project{ID: "PVT_new99", Number: 99, Title: "repo"},
				}, nil
			}
			cmd := newInitCommand()
			cmd.SetOut(new(bytes.Buffer))
			cmd.SetErr(new(bytes.Buffer))

			err := runInitWithDeps(cmd, nil, &opts, newClient)

			if err == nil || !strings.Contains(err.Error(), "invalid --repo format") {
				t.Errorf("error = %v, want one naming --repo", err)
			}
			// Without a client, no project can have been copied or linked.
			if clients != 0 {
				t.Errorf("built %d API client(s) before rejecting --repo", clients)
			}
			if _, statErr := os.Stat(filepath.Join(dir, ".gh-pmu.json")); !os.IsNotExist(statErr) {
				t.Errorf("expected no config to be written, stat error = %v", statErr)
			}
		})
	}
}

// shippedShareConfig is what the file standing in for one on a share holds.
const shippedShareConfig = `{"framework":"IDPF","project":{"owner":"test-org","number":1},"repositories":["test-org/test-repo"]}`

// shipConfigLinkToShare makes dir/.gh-pmu.json a link to a file on what the
// config package is told is another machine's share, and returns that file. It
// is a local one, so that a read or a write made through the link succeeds and
// is seen.
func shipConfigLinkToShare(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a local directory cannot stand in for a share")
	}
	outside := t.TempDir()
	standIn := filepath.Join(outside, "shared.json")
	if err := os.WriteFile(standIn, []byte(shippedShareConfig), 0o600); err != nil {
		t.Fatalf("failed to seed the stand-in: %v", err)
	}
	// The doubled separator is what makes the path read as one on a share.
	share := "/" + outside
	symlinkAt(t, dir, "/"+standIn, config.ConfigFileName)
	t.Cleanup(config.SetLinkVolumeName(func(path string) string {
		if strings.HasPrefix(path, share) {
			return path[:len(share)]
		}
		return filepath.VolumeName(path)
	}))
	return standIn
}

// init reads the config it is about to replace, so a link to another share has
// to stop it first (#1181). --force replaces an unreadable config, not this:
// the write would go through the link.
func TestInit_ConfigLinkToAnotherShareStopsBeforeAnythingIsRead(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes", "--force"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for name, args := range paths {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			standIn := shipConfigLinkToShare(t, dir)

			run := runInitInDir(t, dir, "", args)

			if !errors.Is(run.err, config.ErrLinkRootRefused) {
				t.Errorf("expected init to refuse the link, got %v", run.err)
			}
			if run.clientCalls != 0 {
				t.Errorf("expected init to stop before the remote steps, built %d clients", run.clientCalls)
			}
			got, err := os.ReadFile(standIn)
			if err != nil || string(got) != shippedShareConfig {
				t.Errorf("expected the file behind the link to be unchanged, got %q, %v", got, err)
			}
		})
	}
}

// The drive share lookup is in this package and the config package follows the
// link, so a link onto a drive has to reach this package's lookup.
func TestDriveShare_IsTheLookupConfigLinksAreFollowedWith(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the lookup of a real drive does not fail on demand")
	}
	dir := t.TempDir()
	symlinkAt(t, dir, "Z:/x.json", config.ConfigFileName)
	t.Cleanup(config.SetLinkVolumeName(func(path string) string {
		if strings.HasPrefix(path, "Z:") {
			return path[:2]
		}
		return filepath.VolumeName(path)
	}))
	_, want := driveShare("Z:")

	_, err := config.Load(filepath.Join(dir, config.ConfigFileName))

	var unknown *config.DriveShareError
	if !errors.As(err, &unknown) || unknown.Err.Error() != want.Error() {
		t.Errorf("expected the failure of driveShare, %q, got %v", want, err)
	}
}

// init writes through a config link by the path it was checked by. Here the
// link is "a/../b" with a leading to sub/dir, so it is sub/b; canceling "a"
// against ".." as text would reach project/b, a link to elsewhere (#1181).
func TestInit_ConfigLinkWithDotDotWritesTheFileThatWasRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the layout needs a \"..\" that is followed after the link ahead of it")
	}
	dir := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(elsewhere, []byte(shippedShareConfig), 0o600); err != nil {
		t.Fatalf("failed to seed the file elsewhere: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "sub", "dir"), 0o750); err != nil {
		t.Fatalf("failed to create the subfolder: %v", err)
	}
	target := filepath.Join(dir, "sub", "b")
	if err := os.WriteFile(target, []byte(shippedShareConfig), 0o600); err != nil {
		t.Fatalf("failed to seed the target: %v", err)
	}
	symlinkAt(t, dir, "sub/dir", "a")
	symlinkAt(t, dir, elsewhere, "b")
	symlinkAt(t, dir, "a/../b", config.ConfigFileName)

	run := runInitInDir(t, dir, "", []string{"init", "--project", "99", "--repo", "test/repo", "--yes"})

	if run.err != nil {
		t.Fatalf("init failed: %v\n%s", run.err, run.stderr)
	}
	if got, err := os.ReadFile(elsewhere); err != nil || string(got) != shippedShareConfig {
		t.Errorf("expected the file behind b to be unchanged, got %q, %v", got, err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) == shippedShareConfig {
		t.Errorf("expected init to write sub/b, got %q, %v", got, err)
	}
}

// linkTargetStates are what a shipped link can lead to: a file that is there,
// and one that a write through the link would create.
var linkTargetStates = map[string]bool{"existing target": true, "missing target": false}

// shipConfigLinkOutside makes dir/.gh-pmu.json a link to a file in another
// folder, seeded with shippedShareConfig when exists, and returns that file.
func shipConfigLinkOutside(t *testing.T, dir string, exists bool) string {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if exists {
		if err := os.WriteFile(outside, []byte(shippedShareConfig), 0o600); err != nil {
			t.Fatalf("failed to seed the link target: %v", err)
		}
	}
	symlinkAt(t, dir, outside, config.ConfigFileName)
	return outside
}

// assertOutsideUntouched fails unless outside is as shipConfigLinkOutside left it.
func assertOutsideUntouched(t *testing.T, outside string, exists bool) {
	t.Helper()
	got, err := os.ReadFile(outside)
	if exists && (err != nil || string(got) != shippedShareConfig) {
		t.Errorf("expected the file behind the link to be unchanged, got %q, %v", got, err)
	}
	if !exists && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected no file to be created behind the link, got %q, %v", got, err)
	}
}

// A cloned repository can ship .gh-pmu.json as a link, and init must not write
// to a file outside the folder that holds it (#1178). It stops before the remote
// steps, and neither --yes nor --force gets past the link.
func TestInit_ConfigLinkLeavingItsFolderStopsBeforeAnyRemoteStep(t *testing.T) {
	invocations := map[string][]string{
		"--project":                      {"init", "--project", "99", "--repo", "test/repo"},
		"--project --yes --force":        {"init", "--project", "99", "--repo", "test/repo", "--yes", "--force"},
		"--source-project":               {"init", "--source-project", "5", "--repo", "test/repo"},
		"--source-project --yes --force": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for invocation, args := range invocations {
		for state, exists := range linkTargetStates {
			t.Run(invocation+"/"+state, func(t *testing.T) {
				dir := t.TempDir()
				outside := shipConfigLinkOutside(t, dir, exists)

				run := runInitInDir(t, dir, "", args)

				if run.err == nil || !strings.Contains(run.err.Error(), "outside the folder that holds it") {
					t.Errorf("expected init to refuse the link, got %v", run.err)
				}
				if run.clientCalls != 0 {
					t.Errorf("expected init to stop before the remote steps, built %d clients", run.clientCalls)
				}
				assertOutsideUntouched(t, outside, exists)
			})
		}
	}
}

// A link that cannot be followed cannot be shown to stay inside its folder, or
// be written through, so it stops init too, with an error naming the config.
func TestInit_ConfigLinkThatCannotBeFollowedStopsBeforeAnyRemoteStep(t *testing.T) {
	links := map[string]map[string]string{
		"missing folder": {config.ConfigFileName: "missing/real.json"},
		"cycle":          {config.ConfigFileName: "second.json", "second.json": config.ConfigFileName},
	}
	for name, targets := range links {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for link, target := range targets {
				symlinkAt(t, dir, target, link)
			}

			run := runInitInDir(t, dir, "", []string{"init", "--project", "99", "--repo", "test/repo"})

			if run.err == nil || !strings.Contains(run.err.Error(), "cannot write "+config.ConfigFileName) {
				t.Errorf("expected an error naming the config, got %v", run.err)
			}
			if run.clientCalls != 0 {
				t.Errorf("expected init to stop before the remote steps, built %d clients", run.clientCalls)
			}
		})
	}
}

// The link can appear after the guard has passed, so each writer checks where
// it leads itself (#1178).
func TestConfigWriters_RefuseALinkLeavingItsFolder(t *testing.T) {
	cfg := &InitConfig{ProjectOwner: "owner", ProjectNumber: 1, Repositories: []string{"owner/repo"}}
	writers := map[string]func(dir string) error{
		"writeConfig": func(dir string) error { return writeConfig(dir, cfg) },
		"writeConfigWithMetadata": func(dir string) error {
			return writeConfigWithMetadata(dir, cfg, &ProjectMetadata{ProjectID: "PVT_test"}, new(bytes.Buffer))
		},
	}
	for writer, write := range writers {
		for state, exists := range linkTargetStates {
			t.Run(writer+"/"+state, func(t *testing.T) {
				dir := t.TempDir()
				outside := shipConfigLinkOutside(t, dir, exists)

				err := write(dir)

				if err == nil || !strings.Contains(err.Error(), "outside the folder that holds it") {
					t.Errorf("expected the write to be refused, got %v", err)
				}
				assertOutsideUntouched(t, outside, exists)
			})
		}
	}
}

// A link that stays inside its folder is still written through, to a missing
// file too, and the checksum stays beside the link, where it is looked for.
func TestInit_ConfigLinkInsideItsFolderIsWrittenThrough(t *testing.T) {
	paths := map[string][]string{
		"--project":        {"init", "--project", "99", "--repo", "test/repo", "--yes"},
		"--source-project": {"init", "--source-project", "5", "--repo", "test/repo", "--yes", "--force"},
	}
	for path, args := range paths {
		for state, exists := range linkTargetStates {
			t.Run(path+"/"+state, func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "shared", "real.json")
				if err := os.Mkdir(filepath.Dir(target), 0o750); err != nil {
					t.Fatalf("failed to create the subfolder: %v", err)
				}
				if exists {
					if err := os.WriteFile(target, []byte(shippedShareConfig), 0o600); err != nil {
						t.Fatalf("failed to seed the link target: %v", err)
					}
				}
				symlinkAt(t, dir, "shared/real.json", config.ConfigFileName)

				run := runInitInDir(t, dir, "", args)

				if run.err != nil {
					t.Fatalf("init failed: %v\n%s", run.err, run.stderr)
				}
				written, err := os.ReadFile(target)
				if err != nil || !strings.Contains(string(written), "PVT_new99") {
					t.Errorf("expected init to write the link target, got %q, %v", written, err)
				}
				info, err := os.Lstat(filepath.Join(dir, config.ConfigFileName))
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Errorf("expected the config to stay a link, got %v, %v", info, err)
				}
				stored, err := integrity.LoadChecksum(dir)
				if err != nil || stored == "" {
					t.Errorf("expected a checksum beside the link, got %q, %v", stored, err)
				}
			})
		}
	}
}

// Each of init's own reads of the config refuses a link it has not checked,
// whatever stopped init earlier: they open it by name (#1181).
func TestInit_ConfigReadsDoNotFollowALinkToAnotherShare(t *testing.T) {
	t.Run("guard fields", func(t *testing.T) {
		dir := t.TempDir()
		shipConfigLinkToShare(t, dir)

		raw, err := readExistingRaw(filepath.Join(dir, config.ConfigFileName))

		if !errors.Is(err, config.ErrLinkRootRefused) {
			t.Errorf("expected the link to be refused, got %+v, %v", raw, err)
		}
	})
	t.Run("replaceable probe", func(t *testing.T) {
		dir := t.TempDir()
		shipConfigLinkToShare(t, dir)

		err := probeReplaceable(filepath.Join(dir, config.ConfigFileName))

		if !errors.Is(err, config.ErrLinkRootRefused) {
			t.Errorf("expected the link to be refused, got %v", err)
		}
	})
	t.Run("settings carried over", func(t *testing.T) {
		dir := t.TempDir()
		standIn := shipConfigLinkToShare(t, dir)
		// A repository init would warn about, were the file read.
		if err := os.WriteFile(standIn, []byte(`{"repositories":["not-a-repository"]}`), 0o600); err != nil {
			t.Fatalf("failed to seed the stand-in: %v", err)
		}
		cfg := &InitConfig{ProjectOwner: "owner", ProjectNumber: 1, Repositories: []string{"owner/repo"}}
		warn := new(bytes.Buffer)

		err := writeConfigWithMetadata(dir, cfg, &ProjectMetadata{ProjectID: "PVT_test"}, warn)

		if !errors.Is(err, config.ErrLinkRootRefused) {
			t.Errorf("expected the write to be refused, got %v", err)
		}
		if warn.Len() != 0 {
			t.Errorf("expected nothing to be read through the link, got %q", warn.String())
		}
	})
}

package config

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// Config represents the .gh-pmu.json configuration file
type Config struct {
	Version      string            `yaml:"version,omitempty" json:"version,omitempty"`
	Project      Project           `yaml:"project" json:"project"`
	Repositories []string          `yaml:"repositories" json:"repositories"`
	Framework    string            `yaml:"framework,omitempty" json:"framework,omitempty"`
	Defaults     Defaults          `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Fields       map[string]Field  `yaml:"fields,omitempty" json:"fields,omitempty"`
	Triage       map[string]Triage `yaml:"triage,omitempty" json:"triage,omitempty"`
	Acceptance   *Acceptance       `yaml:"acceptance,omitempty" json:"acceptance,omitempty"`
	Metadata     *Metadata         `yaml:"metadata,omitempty" json:"metadata,omitempty"`

	// CheckboxGateMarkers lists literal line endings that mark an unchecked
	// checkbox as intentionally open — owned by another issue or a later phase
	// — so `move` does not count it against the transition (#923). A trailing
	// "#N" matches "#" followed by digits. Absent or empty recognizes none.
	CheckboxGateMarkers []string `yaml:"checkboxGateMarkers,omitempty" json:"checkboxGateMarkers,omitempty"`

	// unknown holds the top-level keys the file carried that this struct does
	// not model, so Save can put them back rather than deleting them (#910).
	// Unexported on purpose: encoding/json ignores it, so the overflow can never
	// itself become a config key.
	//
	// Populated on the JSON path only. FindConfigFile resolves .gh-pmu.json and
	// Save writes JSON, so no reachable path round-trips YAML.
	unknown map[string]json.RawMessage
}

// modeledConfigKeys is the set of top-level JSON keys Config models, derived
// from the struct tags rather than listed by hand. A hand-kept list would fall
// out of date the first time a field was added, and the failure would be quiet:
// the new field would be marshalled by the struct *and* replayed from the
// overflow map, emitting the same key twice.
var modeledConfigKeys = jsonObjectKeys(reflect.TypeOf(Config{}))

// jsonObjectKeys returns the JSON key each exported field of t encodes to.
func jsonObjectKeys(t reflect.Type) map[string]struct{} {
	keys := make(map[string]struct{}, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue // unexported — never a JSON key
		}
		name := field.Name
		if tag, ok := field.Tag.Lookup("json"); ok {
			if tag == "-" {
				continue // explicitly not encoded
			}
			if tagName, _, _ := strings.Cut(tag, ","); tagName != "" {
				name = tagName
			}
		}
		keys[name] = struct{}{}
	}
	return keys
}

// UnmarshalJSON decodes a config and captures every top-level key Config does
// not model, so a later Save can write it back unchanged (#910).
//
// The read side stays exactly as tolerant as it was — unmodeled keys are still
// accepted with no error and no warning, which is what #902's fourth acceptance
// criterion requires of a config still carrying a populated `release` block.
// What changes is only that the keys are now remembered instead of discarded.
func (c *Config) UnmarshalJSON(data []byte) error {
	// The alias sheds Config's methods, so this does not recurse.
	type alias Config
	if err := json.Unmarshal(data, (*alias)(c)); err != nil {
		return err
	}
	unknown, err := captureUnknownKeys(data, modeledConfigKeys)
	if err != nil {
		return err
	}
	c.unknown = unknown
	return nil
}

// captureUnknownKeys returns the members of the JSON object data whose keys are
// not in modeled, or nil when there are none (#910).
func captureUnknownKeys(data []byte, modeled map[string]struct{}) (map[string]json.RawMessage, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for key := range all {
		if _, ok := modeled[key]; ok {
			delete(all, key)
		}
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

// MarshalJSON writes the modeled fields followed by any keys captured at decode
// time (#910).
//
// Those keys are spliced into the encoded struct rather than merged into a map
// first. encoding/json emits struct fields in declaration order but map keys in
// sorted order, so merging would silently realphabetise every existing config —
// a diff in every repository on the next write, for no reason a user could see.
// Splicing leaves the modeled keys where they have always been and appends the
// rest.
//
// The result is compact. Save marshals through json.MarshalIndent, which
// re-indents whatever this returns, so the captured values pick up the
// surrounding indentation rather than keeping the whitespace they had on disk.
func (c *Config) MarshalJSON() ([]byte, error) {
	type alias Config
	encoded, err := json.Marshal((*alias)(c))
	if err != nil {
		return nil, err
	}
	return spliceUnknownKeys(encoded, c.unknown)
}

// spliceUnknownKeys appends unknown's members to encoded, a compact JSON
// object, leaving encoded's own members in place (#910).
func spliceUnknownKeys(encoded []byte, unknown map[string]json.RawMessage) ([]byte, error) {
	if len(unknown) == 0 {
		return encoded, nil
	}
	// Splicing assumes an object; a struct always encodes to one. Checked so a
	// future change to that assumption fails here rather than writing a
	// corrupted config file.
	if len(encoded) == 0 || encoded[len(encoded)-1] != '}' {
		return nil, fmt.Errorf("failed to marshal %s: expected a JSON object, got %q", ConfigFileName, encoded)
	}

	// Sorted for determinism. The order these keys had in the file is not
	// recoverable from encoding/json without a token-level decoder, and nothing
	// depends on it.
	keys := make([]string, 0, len(unknown))
	for key := range unknown {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	buf.Write(encoded[:len(encoded)-1])
	for _, key := range keys {
		if buf.Len() > 1 { // not the first member of the object
			buf.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buf.Write(encodedKey)
		buf.WriteByte(':')
		buf.Write(unknown[key])
	}
	buf.WriteByte('}')

	return buf.Bytes(), nil
}

// MergeUnownedKeys returns encoded, a compact JSON object written from writer,
// with every top-level key of previous that writer does not model appended
// unchanged. A writer that rebuilds .gh-pmu.json from its own struct — init —
// uses it so keys it does not own survive the rewrite (#936). Ownership comes
// from writer's JSON tags, so a key writer omitted on purpose (an omitempty
// field left empty) is not resurrected from previous. An empty or unparseable
// previous adds nothing.
func MergeUnownedKeys(encoded, previous []byte, writer any) ([]byte, error) {
	var old map[string]json.RawMessage
	if len(previous) == 0 || json.Unmarshal(previous, &old) != nil {
		return encoded, nil
	}
	t := reflect.TypeOf(writer)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	owned := jsonObjectKeys(t)
	unowned := map[string]json.RawMessage{}
	for key, value := range old {
		if _, ok := owned[key]; !ok {
			unowned[key] = value
		}
	}
	return spliceUnknownKeys(encoded, unowned)
}

// Project contains GitHub project configuration
type Project struct {
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`
	Number int    `yaml:"number" json:"number"`
	Owner  string `yaml:"owner" json:"owner"`
	// View is the number of the project's first Backlog view with a BOARD_LAYOUT
	// layout, resolved from the API and cached here (#901). omitempty keeps configs
	// that predate resolution byte-identical. Zero means unresolved, never view 1:
	// view numbers are creation ordinals starting at 1 and are never backfilled, so
	// org-owned boards routinely start at 2.
	View int `yaml:"view,omitempty" json:"view,omitempty"`
}

// Defaults contains default values for new issues
type Defaults struct {
	Priority string   `yaml:"priority,omitempty" json:"priority,omitempty"`
	Status   string   `yaml:"status,omitempty" json:"status,omitempty"`
	Labels   []string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// Field maps field aliases to GitHub project field names and values
type Field struct {
	Field  string            `yaml:"field" json:"field"`
	Values map[string]string `yaml:"values,omitempty" json:"values,omitempty"`
	// IssueField overrides org issue field detection for this field (#932):
	// an issue field ID (IFSS_…/IFD_…) pins it, "none" keeps it a project field.
	IssueField string `yaml:"issue_field,omitempty" json:"issue_field,omitempty"`

	// unknown holds keys this alias carried that Field does not model, so Save
	// writes them back (#936), as Config.unknown does at the top level.
	unknown map[string]json.RawMessage
}

var modeledFieldKeys = jsonObjectKeys(reflect.TypeOf(Field{}))

// UnmarshalJSON decodes an alias and captures the keys Field does not model.
func (f *Field) UnmarshalJSON(data []byte) error {
	type alias Field
	if err := json.Unmarshal(data, (*alias)(f)); err != nil {
		return err
	}
	unknown, err := captureUnknownKeys(data, modeledFieldKeys)
	if err != nil {
		return err
	}
	f.unknown = unknown
	return nil
}

// MarshalJSON writes the modeled keys followed by any captured at decode time.
// A value receiver, because aliases live in a map and map values are not
// addressable.
func (f Field) MarshalJSON() ([]byte, error) {
	type alias Field
	encoded, err := json.Marshal(alias(f))
	if err != nil {
		return nil, err
	}
	return spliceUnknownKeys(encoded, f.unknown)
}

// Triage contains configuration for triage rules
type Triage struct {
	Query       string            `yaml:"query" json:"query"`
	Apply       TriageApply       `yaml:"apply,omitempty" json:"apply,omitempty"`
	Interactive TriageInteractive `yaml:"interactive,omitempty" json:"interactive,omitempty"`
}

// TriageApply contains fields to apply during triage
type TriageApply struct {
	Labels []string          `yaml:"labels,omitempty" json:"labels,omitempty"`
	Fields map[string]string `yaml:"fields,omitempty" json:"fields,omitempty"`
}

// TriageInteractive contains interactive prompts for triage
type TriageInteractive struct {
	Status   bool `yaml:"status,omitempty" json:"status,omitempty"`
	Estimate bool `yaml:"estimate,omitempty" json:"estimate,omitempty"`
}

// Metadata contains cached project metadata from GitHub API
type Metadata struct {
	Project ProjectMetadata `yaml:"project,omitempty" json:"project,omitempty"`
	Fields  []FieldMetadata `yaml:"fields,omitempty" json:"fields,omitempty"`
}

// ProjectMetadata contains cached project info
type ProjectMetadata struct {
	ID string `yaml:"id,omitempty" json:"id,omitempty"`
}

// FieldMetadata contains cached field info
type FieldMetadata struct {
	Name     string           `yaml:"name" json:"name"`
	ID       string           `yaml:"id" json:"id"`
	DataType string           `yaml:"data_type" json:"data_type"`
	Options  []OptionMetadata `yaml:"options,omitempty" json:"options,omitempty"`
	// Kind is PROJECT_FIELD or ISSUE_FIELD (#932). Absent in caches written
	// before org issue fields were detected.
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty"`
	// IssueFieldID and IssueFieldDataType identify the org issue field behind
	// an ISSUE_FIELD entry; Options then holds that issue field's options.
	IssueFieldID       string `yaml:"issue_field_id,omitempty" json:"issue_field_id,omitempty"`
	IssueFieldDataType string `yaml:"issue_field_data_type,omitempty" json:"issue_field_data_type,omitempty"`

	// unknown holds keys this entry carried that FieldMetadata does not model,
	// so Save writes them back (#936).
	unknown map[string]json.RawMessage
}

var modeledFieldMetadataKeys = jsonObjectKeys(reflect.TypeOf(FieldMetadata{}))

// UnmarshalJSON decodes a cached field and captures the keys FieldMetadata does
// not model.
func (m *FieldMetadata) UnmarshalJSON(data []byte) error {
	type alias FieldMetadata
	if err := json.Unmarshal(data, (*alias)(m)); err != nil {
		return err
	}
	unknown, err := captureUnknownKeys(data, modeledFieldMetadataKeys)
	if err != nil {
		return err
	}
	m.unknown = unknown
	return nil
}

// MarshalJSON writes the modeled keys followed by any captured at decode time.
func (m FieldMetadata) MarshalJSON() ([]byte, error) {
	type alias FieldMetadata
	encoded, err := json.Marshal(alias(m))
	if err != nil {
		return nil, err
	}
	return spliceUnknownKeys(encoded, m.unknown)
}

// OptionMetadata contains cached field option info
type OptionMetadata struct {
	Name string `yaml:"name" json:"name"`
	ID   string `yaml:"id" json:"id"`
}

// ConfigFileName is the configuration file name
const ConfigFileName = ".gh-pmu.json"

// Load reads and parses a configuration file from the given path.
// Detects format (YAML or JSON) based on file extension.
func Load(path string) (*Config, error) {
	if err := checkConfigLink(path); err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var cfg Config
	if strings.HasSuffix(path, ".json") {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("failed to parse JSON config file: %w", err)
		}
	} else {
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("failed to parse config file: %w", err)
		}
	}

	return &cfg, nil
}

// LoadFromDirectory finds and loads the config file from the given directory.
// It searches up the directory tree until it finds a .gh-pmu.json file or
// reaches the filesystem root.
func LoadFromDirectory(dir string) (*Config, error) {
	configPath, err := FindConfigFile(dir)
	if err != nil {
		return nil, err
	}
	return Load(configPath)
}

// FindConfigFile searches for .gh-pmu.json starting from dir and walking up
// the directory tree until found or filesystem root is reached. A config that
// is a link to another share or device ends the search with an error matching
// ErrLinkRootRefused.
func FindConfigFile(startDir string) (string, error) {
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path: %w", err)
	}

	searchDir := dir
	for {
		configPath := filepath.Join(searchDir, ConfigFileName)
		// Checked first, because Stat follows a link.
		if err := checkConfigLink(configPath); errors.Is(err, ErrLinkRootRefused) {
			return "", err
		} else if err == nil {
			if _, err := os.Stat(configPath); err == nil {
				return configPath, nil
			}
		}

		parent := filepath.Dir(searchDir)
		if parent == searchDir {
			break
		}
		searchDir = parent
	}

	return "", fmt.Errorf("no %s found in %s or any parent directory", ConfigFileName, startDir)
}

// Validate checks that required configuration fields are present
func (c *Config) Validate() error {
	if c.Project.Owner == "" {
		return fmt.Errorf("project.owner is required")
	}

	if c.Project.Number == 0 {
		return fmt.Errorf("project.number is required")
	}

	if c.Project.Number < 0 {
		return fmt.Errorf("project.number must be 1 or greater, got %d", c.Project.Number)
	}

	if len(c.Repositories) == 0 {
		return fmt.Errorf("at least one repository is required")
	}

	for _, repo := range c.Repositories {
		parts := strings.Split(repo, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsAny(repo, " \t\r\n") {
			return fmt.Errorf("invalid repository format %q: must be in owner/name form", repo)
		}
	}

	return nil
}

// HasResolvedView reports whether project.view holds a usable view number.
//
// GitHub view numbers are creation ordinals starting at 1, so zero means the
// field was absent (omitempty) and anything below zero means the config was
// hand-edited into an invalid state. Both are treated as unresolved rather than
// as a value, which keeps a bogus {projectUrl}/views/0 URL from being built (#901).
func (c *Config) HasResolvedView() bool {
	return c.Project.View >= 1
}

// ResolveFieldValue maps an alias to its actual GitHub field value.
// If no alias is found, returns the original value unchanged.
func (c *Config) ResolveFieldValue(fieldKey, alias string) string {
	field, ok := c.Fields[fieldKey]
	if !ok {
		return alias
	}

	if actual, ok := field.Values[alias]; ok {
		return actual
	}

	// Fall back to case-insensitive alias matching, consistent with
	// ValidateFieldValue, so a case-variant alias (e.g. "In_Progress") resolves to
	// the configured GitHub field value rather than passing through unchanged.
	for a, actual := range field.Values {
		if strings.EqualFold(a, alias) {
			return actual
		}
	}

	return alias
}

// ValidateFieldValue checks if the given value is a valid alias for the field.
// Returns an error listing available values if the value is not found.
// Returns nil if the field is not configured (allowing pass-through behavior).
func (c *Config) ValidateFieldValue(fieldKey, value string) error {
	field, ok := c.Fields[fieldKey]
	if !ok {
		// Field not configured, allow any value
		return nil
	}

	if len(field.Values) == 0 {
		// No values defined for field, allow any value
		return nil
	}

	// Check if value exists in the field's values map (case-insensitive)
	valueLower := strings.ToLower(value)
	for alias := range field.Values {
		if strings.ToLower(alias) == valueLower {
			return nil
		}
	}

	// Value not found, build error with available values
	var available []string
	for alias := range field.Values {
		available = append(available, alias)
	}

	return fmt.Errorf("invalid %s value %q\nAvailable values: %s", fieldKey, value, strings.Join(available, ", "))
}

// GetFieldName returns the actual GitHub field name for a given key.
// If no mapping exists, returns the original key unchanged.
func (c *Config) GetFieldName(fieldKey string) string {
	field, ok := c.Fields[fieldKey]
	if !ok {
		return fieldKey
	}

	if field.Field != "" {
		return field.Field
	}

	return fieldKey
}

// GetFieldNameOr returns the actual GitHub field name for a key, or the provided
// fallback when the key has no explicit, non-empty Field mapping. Unlike
// GetFieldName, callers control the default (e.g. "Status"/"Priority") rather than
// falling back to the lowercase key.
func (c *Config) GetFieldNameOr(fieldKey, fallback string) string {
	if field, ok := c.Fields[fieldKey]; ok && field.Field != "" {
		return field.Field
	}
	return fallback
}

// ApplyEnvOverrides applies environment variable overrides to the config.
// Supported environment variables:
//   - GH_PM_PROJECT_OWNER: overrides project.owner
//   - GH_PM_PROJECT_NUMBER: overrides project.number
func (c *Config) ApplyEnvOverrides() {
	if owner := os.Getenv("GH_PM_PROJECT_OWNER"); owner != "" {
		c.Project.Owner = owner
	}

	if numberStr := os.Getenv("GH_PM_PROJECT_NUMBER"); numberStr != "" {
		if number, err := strconv.Atoi(numberStr); err == nil {
			c.Project.Number = number
		} else {
			fmt.Fprintf(os.Stderr, "Warning: GH_PM_PROJECT_NUMBER=%q is not a valid number: %v\n", numberStr, err)
		}
	}
}

// Save writes the configuration to ConfigFileName inside dir.
//
// It takes a directory, not a file path. The previous signature accepted a full
// path and silently discarded the basename, so any caller passing a
// differently-named path had its data written elsewhere without warning (#874).
//
// A config file that is a link is written through to its target only while the
// target is inside dir; any other link is refused (#1174).
func (c *Config) Save(dir string) error {
	// Changing the parameter from a path to a directory is not compile-enforced
	// — both are strings — so catch the most likely stale call directly.
	if filepath.Base(dir) == ConfigFileName {
		return fmt.Errorf("Save expects the directory containing %s, got a file path: %s", ConfigFileName, dir)
	}

	jsonData, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON config: %w", err)
	}
	jsonData = append(jsonData, '\n')

	jsonPath, err := containedWritePath(filepath.Join(dir, ConfigFileName))
	if err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	if err := WriteFileAtomic(jsonPath, jsonData, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}

// containedWritePath returns the file a write to path should replace: path
// itself or, when path is a link, the link's resolved target. A cloned
// repository can ship a link to a file of the user's, so a target outside the
// folder that holds the link is an error (#1174). The caller writes to the
// returned path, not to the link, so that the file written is the one checked.
func containedWritePath(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}

	link, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	folder, err := os.Stat(filepath.Dir(link))
	if err != nil {
		return "", err
	}
	target, err := followLinks(link)
	if err != nil {
		return "", err
	}
	if !liesIn(folder, target) {
		return "", fmt.Errorf("%s is a link to %s, outside the folder that holds it", path, target)
	}
	return target, nil
}

// checkConfigLink returns an error when path is a link that must not, or cannot,
// be followed. os.Stat, os.ReadFile and the like follow a link without asking,
// and a lookup on a share sends a request to its host, so none of them may be
// called on path then (#1181).
func checkConfigLink(path string) error {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		// No link to follow. The caller's own access reports any failure.
		return nil
	}
	link, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	_, err = followLinks(link)
	return err
}

// followLinks returns the absolute path with every link on it followed. A
// missing last element is kept, because a write creates it. A link that leads
// from the last element to another share or device is refused before anything
// is looked up there.
//
// filepath.EvalSymlinks does not serve: it needs the last element to exist, and
// it fails on a Windows junction inside a path. resolveSymlinkTarget does not
// either: it cancels a linked folder against a following ".." before the folder
// is followed, so a target outside can look like one inside (#1173).
func followLinks(path string) (string, error) {
	separator := string(filepath.Separator)
	volume := filepath.VolumeName(path)
	// The folder that holds the last element has been reached already, by the
	// lookup that found that element in it. A link on the way there is the
	// user's, not the repository's, and is followed wherever it leads.
	folder, err := walkLinks(path, volume+separator, strings.TrimLeft(filepath.Dir(path)[len(volume):], separator), nil)
	if err != nil {
		return "", err
	}
	view := LinkRootView{
		VolumeName: linkVolumeName,
		Folder:     func() (string, error) { return folder, nil },
		DriveShare: linkDriveShare,
	}
	return walkLinks(path, folder, filepath.Base(path), func(root string) error {
		if err := CheckLinkRoot(root, view); err != nil {
			return fmt.Errorf("%s is a link that is not followed: %w", path, err)
		}
		return nil
	})
}

// walkLinks follows the links on rest, a path below resolved, which holds none.
// check, when not nil, is asked about a volume a link target names before
// anything is looked up there. path is the one being followed, for the errors.
func walkLinks(path, resolved, rest string, check func(root string) error) (string, error) {
	separator := string(filepath.Separator)
	for links := 0; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, separator)
		// resolved holds no links, so joining "." or ".." to it is exact.
		next := filepath.Join(resolved, name)
		info, err := linkLstat(next)
		if rest == "" && errors.Is(err, fs.ErrNotExist) {
			return next, nil
		}
		if err != nil {
			return "", err
		}
		target, isLink, err := readLink(next, info)
		if err != nil {
			return "", fmt.Errorf("failed to read symlink %s: %w", next, err)
		}
		if !isLink {
			if rest != "" && !info.IsDir() {
				return "", fmt.Errorf("%s is not a directory", next)
			}
			resolved = next
			continue
		}
		if links++; links > maxSymlinkHops {
			return "", fmt.Errorf("too many levels of symlinks resolving %s", path)
		}
		target = filepath.FromSlash(target)
		// Not filepath.Join, which would clean the target.
		if rest != "" {
			target += separator + rest
		}
		root, tail := SplitLinkRoot(target, linkVolumeName)
		if root == "" {
			rest = target
			continue
		}
		// A root with no volume, which Windows allows, stays on the volume of
		// the link.
		volume := linkVolumeName(root)
		if volume == "" {
			volume = linkVolumeName(resolved)
		} else if check != nil {
			if err := check(root); err != nil {
				return "", err
			}
		}
		resolved = volume + separator
		rest = strings.TrimLeft(tail, separator)
	}
	return filepath.Clean(resolved), nil
}

// liesIn reports whether path, which holds no links, is dir or lies under it.
// Directories are compared by identity, because one directory has several names
// on Windows, such as a short 8.3 name and a long one.
func liesIn(dir fs.FileInfo, path string) bool {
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

// atomicWriteFailpoint, when set, runs after WriteFileAtomic has written and
// closed the temporary file and before it renames it over the target. A
// non-nil return aborts the write exactly as a real failure at that point
// would. It exists so tests can prove a failed write leaves the target intact.
var atomicWriteFailpoint func(tmpPath string) error

// SetAtomicWriteFailpoint installs fn as the failpoint WriteFileAtomic calls
// before its rename and returns a function that restores the previous one.
// It is a test seam: production code never calls it. It is exported so the
// tests of packages that write through WriteFileAtomic (integrity) can force
// a failure too.
func SetAtomicWriteFailpoint(fn func(tmpPath string) error) (restore func()) {
	previous := atomicWriteFailpoint
	atomicWriteFailpoint = fn
	return func() { atomicWriteFailpoint = previous }
}

// WriteFileAtomic writes data to path through a temporary file in the same
// directory, then renames it over path. Unlike os.WriteFile, which truncates
// the target in place, a reader never observes a partly written file, and a
// write that fails leaves the previous content untouched and removes the
// temporary file (#971).
//
// As with os.WriteFile, perm applies only when the file is created: an
// existing file keeps its mode, and a symlink is written through to its
// target rather than replaced. An existing file that cannot be opened for
// writing (a read-only file) is refused with the same permission error
// os.WriteFile returns: a rename needs only directory write permission, so
// without that check a read-only file would be silently replaced. A link to
// another share or device is refused with nothing looked up there (#1181).
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	if err = checkConfigLink(path); err != nil {
		return err
	}
	if path, err = resolveSymlinkTarget(path); err != nil {
		return err
	}
	if info, statErr := os.Stat(path); statErr == nil {
		perm = info.Mode().Perm()
		// Open without O_TRUNC: this only proves the file is writable and
		// leaves its content untouched.
		probe, openErr := os.OpenFile(path, os.O_WRONLY, 0)
		if openErr != nil {
			return openErr
		}
		if err = probe.Close(); err != nil {
			return err
		}
	}
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if atomicWriteFailpoint != nil {
		if err = atomicWriteFailpoint(tmpPath); err != nil {
			return err
		}
	}
	return os.Rename(tmpPath, path)
}

// maxSymlinkHops bounds resolveSymlinkTarget so a link cycle ends in an error.
const maxSymlinkHops = 40

// resolveSymlinkTarget follows path through any chain of symlinks to the file
// a write should replace. Unlike filepath.EvalSymlinks it does not require the
// final target to exist, so a dangling link resolves to the file os.WriteFile
// would create. A path that is not a symlink, or does not exist, is returned
// unchanged.
func resolveSymlinkTarget(path string) (string, error) {
	for hops := 0; hops < maxSymlinkHops; hops++ {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", fmt.Errorf("failed to read symlink %s: %w", path, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return "", fmt.Errorf("too many levels of symlinks resolving %s", path)
}

// RefreshVersion stamps the running version into the config in dir, recording
// which gh pmu version last wrote the file.
//
// The comparison runs on every call; the write does not. When the stored version
// already equals currentVersion the file is left untouched and false is returned.
// That matters because Save rewrites the whole document: an unconditional save
// would bump the file's mtime on every command and re-normalize line endings each
// time (Save writes LF; Windows checkouts normalize to CRLF), producing
// working-tree churn no user asked for.
//
// Only the top-level version field moves. acceptance.version is a separate field
// with its own re-acceptance gating and is not touched here.
func RefreshVersion(dir string, currentVersion string) (bool, error) {
	configPath := filepath.Join(dir, ConfigFileName)

	cfg, err := Load(configPath)
	if err != nil {
		return false, fmt.Errorf("failed to load config for version refresh: %w", err)
	}

	if cfg.Version == currentVersion {
		return false, nil
	}

	cfg.Version = currentVersion
	if err := cfg.Save(dir); err != nil {
		return false, fmt.Errorf("failed to save refreshed config: %w", err)
	}

	return true, nil
}

// IsIDPFFramework reports whether a framework value selects IDPF behavior. It
// is true for any value starting with "IDPF" (case-insensitive), including
// "IDPF", "IDPF-Agile", "idpf", etc., and false for an empty value: no default
// is applied here.
//
// It is the one place that comparison is made. Config.IsIDPF and both init
// paths call it, so a framework read from an existing config means the same
// thing to init as to every command that loads the config (#1033).
func IsIDPFFramework(framework string) bool {
	return strings.HasPrefix(strings.ToUpper(framework), "IDPF")
}

// IsIDPF returns true if the config uses IDPF framework validation, as decided
// by IsIDPFFramework. An empty framework returns false: IsIDPF does not apply a
// default, and nothing writes "IDPF" into an empty field on load.
func (c *Config) IsIDPF() bool {
	return IsIDPFFramework(c.Framework)
}

// AddFieldMetadata adds or updates field metadata in the config
func (c *Config) AddFieldMetadata(field FieldMetadata) {
	if c.Metadata == nil {
		c.Metadata = &Metadata{}
	}

	// Check if field already exists, update if so
	for i, f := range c.Metadata.Fields {
		if f.Name == field.Name {
			// A caller builds field fresh, without the keys the cached entry
			// carried that FieldMetadata does not model, so keep them (#936).
			if field.unknown == nil {
				field.unknown = f.unknown
			}
			c.Metadata.Fields[i] = field
			return
		}
	}

	// Add new field
	c.Metadata.Fields = append(c.Metadata.Fields, field)
}

// TempDirName is the name of the temporary directory within the project root
const TempDirName = "tmp"

// GetProjectRoot returns the directory containing .gh-pmu.json.
// It searches from the current working directory up the directory tree.
func GetProjectRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current directory: %w", err)
	}

	configPath, err := FindConfigFile(cwd)
	if err != nil {
		return "", err
	}

	return filepath.Dir(configPath), nil
}

// GetTempDir returns the path to the project's tmp directory and creates it if needed.
// It also ensures tmp/ is in .gitignore.
func GetTempDir() (string, error) {
	projectRoot, err := GetProjectRoot()
	if err != nil {
		return "", err
	}

	tempDir := filepath.Join(projectRoot, TempDirName)
	if err := refuseLink(tempDir); err != nil {
		return "", fmt.Errorf("cannot use temp directory: %w", err)
	}

	// Create tmp directory if it doesn't exist
	if err := os.MkdirAll(tempDir, 0750); err != nil {
		return "", fmt.Errorf("failed to create temp directory: %w", err)
	}

	// Ensure tmp/ is in .gitignore
	if err := ensureGitignore(projectRoot); err != nil {
		// Log warning but don't fail - gitignore is nice-to-have
		fmt.Fprintf(os.Stderr, "Warning: could not update .gitignore: %v\n", err)
	}

	return tempDir, nil
}

// CreateTempFile creates a temporary file in the project's tmp directory.
// The pattern follows os.CreateTemp conventions (e.g., "prefix-*.suffix").
// The caller is responsible for closing and removing the file.
func CreateTempFile(pattern string) (*os.File, error) {
	tempDir, err := GetTempDir()
	if err != nil {
		return nil, err
	}

	return os.CreateTemp(tempDir, pattern)
}

// These are how refuseLink and followLinks see a path. Tests replace them to
// stand in for a Windows junction.
var (
	linkLstat    = os.Lstat
	linkReadlink = os.Readlink
)

// ErrLinkRootRefused marks a link to a share or device other than the one the
// link has to stay with, or one not shown to be it. Nothing may be looked up
// there.
var ErrLinkRootRefused = errors.New("it leads to another share or device")

// DriveShareError reports that the share a drive is mapped to could not be
// read, which refuses a link onto that drive.
type DriveShareError struct {
	Drive string
	Err   error
}

func (e *DriveShareError) Error() string {
	return fmt.Sprintf("the share of drive %s is unknown: %v", e.Drive, e.Err)
}

// Unwrap returns the failure of the lookup.
func (e *DriveShareError) Unwrap() error { return e.Err }

// Is makes an unknown share count as ErrLinkRootRefused.
func (e *DriveShareError) Is(target error) bool { return target == ErrLinkRootRefused }

// LinkRootView is how CheckLinkRoot sees volumes, the folder a link has to stay
// with and mapped drives. Each caller passes its own, so that its tests can
// stand in for a Windows share or drive.
type LinkRootView struct {
	VolumeName func(path string) string
	Folder     func() (string, error)
	// DriveShare returns the share a drive letter is mapped to, "" for none.
	DriveShare func(drive string) (string, error)
}

// CheckLinkRoot refuses the root of a link target on a share or device other
// than the folder's, or one it cannot show to be that. A drive mapped to a
// share counts as that share, and a local drive is let through. It is called
// before anything is looked up there, since a lookup on a share sends a request
// to its host, and the repository chose the link (#1142). A volume GUID path is
// let through: it names a local volume, and is what Readlink returns for a
// mounted folder, while a link to a share it returns as \\host\share
// (normaliseLinkPath in Go's os/file_windows.go).
func CheckLinkRoot(root string, view LinkRootView) error {
	volume := view.VolumeName(root)
	slashed := strings.ReplaceAll(volume, `\`, "/")
	// \??\ is the object manager's own name for the device prefix.
	shareOrDevice := (strings.HasPrefix(slashed, "//") || strings.HasPrefix(slashed, "/??")) && !strings.HasPrefix(slashed, "//?/Volume{")
	if !shareOrDevice && !isDriveVolume(volume) {
		return nil
	}
	folder, err := view.Folder()
	if err != nil {
		return err
	}
	own := view.VolumeName(plainShare(folder))
	if strings.EqualFold(volume, own) {
		return nil
	}
	if isDriveVolume(volume) {
		if volume, err = mappedShare(volume, view); err != nil || volume == "" {
			return err
		}
	}
	if isDriveVolume(own) {
		if own, err = mappedShare(own, view); err != nil {
			return err
		}
	}
	if !strings.EqualFold(volume, own) {
		return ErrLinkRootRefused
	}
	return nil
}

// mappedShare returns the volume of the share that drive is mapped to, and "" for
// a drive that is not mapped to one.
func mappedShare(drive string, view LinkRootView) (string, error) {
	share, err := view.DriveShare(drive)
	if err != nil {
		return "", &DriveShareError{Drive: drive, Err: err}
	}
	return view.VolumeName(plainShare(share)), nil
}

// isDriveVolume reports whether volume is a drive letter, such as Z:.
func isDriveVolume(volume string) bool {
	return len(volume) == 2 && volume[1] == ':'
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

// SplitLinkRoot separates path into its root, empty for a relative path, and
// the rest. A share is named in its plain form.
func SplitLinkRoot(path string, volumeName func(string) string) (root, rest string) {
	path = plainShare(filepath.FromSlash(path))
	root = volumeName(path)
	rest = path[len(root):]
	if strings.HasPrefix(rest, string(filepath.Separator)) {
		root, rest = root+string(filepath.Separator), rest[1:]
	}
	return root, rest
}

// SetDriveShare supplies the lookup of the share a drive letter is mapped to,
// "" for none, which following a config link onto another drive needs. The
// Windows lookup is in package cmd, which sets it. Without one, such a link is
// refused.
func SetDriveShare(lookup func(drive string) (string, error)) {
	linkDriveShare = lookup
}

// SetLinkVolumeName installs fn as the volume names a config link is followed
// with and returns a function that restores the previous one. It is a test
// seam: production code never calls it. It is exported so that the tests of cmd
// can stand in for a share.
func SetLinkVolumeName(fn func(path string) string) (restore func()) {
	previous := linkVolumeName
	linkVolumeName = fn
	return func() { linkVolumeName = previous }
}

// These are the volume names and drive shares followLinks compares. Tests
// replace them to stand in for a share or a mapped drive.
var (
	linkVolumeName = filepath.VolumeName
	linkDriveShare = func(string) (string, error) {
		return "", errors.New("no drive share lookup is set")
	}
)

// refuseLink returns an error when path, about to be written, is a link. A
// cloned repository can ship one, and a write through it can reach outside the
// project (#1164). A path that no file has is no link.
func refuseLink(path string) error {
	info, err := linkLstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, isLink, err := readLink(path, info)
	if err != nil {
		return err
	}
	if isLink {
		return fmt.Errorf("%s is a link", path)
	}
	return nil
}

// readLink returns where path, whose Lstat gave info, leads, and whether it is a
// link. To Go a Windows junction is not a symlink but an irregular file that is
// not a directory. Readlink answers ENOENT for any other kind of reparse point,
// such as a cloud placeholder, which is no link.
func readLink(path string, info fs.FileInfo) (string, bool, error) {
	symlink := info.Mode()&os.ModeSymlink != 0
	if !symlink && (info.Mode()&os.ModeIrregular == 0 || info.IsDir()) {
		return "", false, nil
	}
	target, err := linkReadlink(path)
	if !symlink && errors.Is(err, syscall.ENOENT) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return target, true, nil
}

// ensureGitignore adds tmp/ to .gitignore if not already present
func ensureGitignore(projectRoot string) error {
	gitignorePath := filepath.Join(projectRoot, ".gitignore")

	// Read existing content (single read, then close)
	existing, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read .gitignore: %w", err)
	}

	// Check if entry already present
	if len(existing) > 0 {
		scanner := bufio.NewScanner(strings.NewReader(string(existing)))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == TempDirName || line == TempDirName+"/" {
				return nil // Already present
			}
		}
	}

	// Build content to append
	var content string
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		content = "\n"
	}
	content += TempDirName + "/\n"

	// Checked only now, so that a link already naming tmp/ is left without a
	// warning: nothing would be written through it.
	if err := refuseLink(gitignorePath); err != nil {
		return err
	}

	// Write (single handle, then close)
	file, err := os.OpenFile(gitignorePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("failed to open .gitignore: %w", err)
	}
	return appendAndClose(file, content)
}

// appendAndClose writes content to file and closes it. A failed close is
// returned too, because a buffered write can surface its error only there. The
// write error wins when both fail.
func appendAndClose(file io.WriteCloser, content string) (err error) {
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close .gitignore: %w", closeErr)
		}
	}()

	if _, err := io.WriteString(file, content); err != nil {
		return fmt.Errorf("failed to write to .gitignore: %w", err)
	}

	return nil
}

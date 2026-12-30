package integrity

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/rubrical-works/gh-pmu/internal/config"
)

// ChecksumFileName is the name of the checksum file stored in the project root.
const ChecksumFileName = ".gh-pmu.checksum"

// ThrottleFileName is the name of the throttle state file.
const ThrottleFileName = ".gh-pmu-integrity-check.json"

// ThrottleState tracks when the last integrity check was performed, the
// SHA-256 of the local config that check read, and the commit HEAD named when
// it ran. The throttle holds only while the local config is byte-identical to
// that content and HEAD still names that commit (#1005).
type ThrottleState struct {
	LastCheck     string `json:"lastCheck"`
	LocalChecksum string `json:"localChecksum,omitempty"`
	HeadCommit    string `json:"headCommit,omitempty"`
}

// contentChecksum returns the SHA-256 hex digest of content.
func contentChecksum(content []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

// maxSymrefDepth bounds how many symbolic refs HeadCommit follows.
const maxSymrefDepth = 5

// HeadCommit returns the commit id HEAD names for the repository containing
// dir, read from the git directory's files without spawning git (#1005), so a
// throttled run stays cheap. It follows a .git file pointer (worktree or
// submodule), the worktree's commondir, a symbolic HEAD to its loose ref and
// then packed-refs, and accepts a detached HEAD. It returns "" whenever the id
// cannot be read this way — no repository, an unborn branch, GIT_DIR or
// GIT_WORK_TREE set, an unrecognized ref storage — and callers treat "" as
// "cannot prove HEAD unchanged".
func HeadCommit(dir string) string {
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_WORK_TREE") != "" {
		return ""
	}
	gitDir := findGitDir(dir)
	if gitDir == "" {
		return ""
	}
	commonDir := gitDir
	if data, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		c := strings.TrimSpace(string(data))
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitDir, c)
		}
		commonDir = filepath.Clean(c)
	}

	data, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	value := strings.TrimSpace(string(data))
	for depth := 0; depth < maxSymrefDepth; depth++ {
		ref, symbolic := strings.CutPrefix(value, "ref: ")
		if !symbolic {
			if isCommitID(value) {
				return value
			}
			return ""
		}
		ref = strings.TrimSpace(ref)
		// A ref must be a local path under refs/: no traversal out of the
		// git directory, no absolute path and, on Windows, no reserved
		// device name (#1072). Its cleaned path must also stay under refs/,
		// so refs/../packed-refs or refs/heads/../../config is refused
		// (#1080).
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(ref)))
		if !strings.HasPrefix(clean, "refs/") || !filepath.IsLocal(filepath.FromSlash(ref)) {
			return ""
		}
		next, ok := readRef(gitDir, commonDir, ref)
		if !ok {
			return ""
		}
		value = next
	}
	return ""
}

// findGitDir walks up from dir to the nearest .git entry and returns the git
// directory it names: the entry itself when it is a directory, or the target
// of its "gitdir:" line when it is a file.
func findGitDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(abs, ".git")
		info, err := os.Stat(candidate)
		if err == nil {
			if info.IsDir() {
				return candidate
			}
			data, err := os.ReadFile(candidate)
			if err != nil {
				return ""
			}
			target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
			if !ok {
				return ""
			}
			target = strings.TrimSpace(target)
			if !filepath.IsAbs(target) {
				target = filepath.Join(abs, target)
			}
			return filepath.Clean(target)
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return ""
		}
		abs = parent
	}
}

// readRef returns the content of a loose ref (the worktree's git directory
// first, then the common directory), or the id packed-refs records for it.
func readRef(gitDir, commonDir, ref string) (string, bool) {
	for _, base := range []string{gitDir, commonDir} {
		// #nosec G703 -- HeadCommit admits only a ref that filepath.IsLocal accepts and whose cleaned path stays under refs/, so the path stays inside base, the git or common directory
		if data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil {
			return strings.TrimSpace(string(data)), true
		}
	}
	// #nosec G703 -- packed-refs is a fixed name under the common directory, which the git directory's own commondir file names
	data, err := os.ReadFile(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}
		id, name, ok := strings.Cut(line, " ")
		if ok && name == ref {
			return id, true
		}
	}
	return "", false
}

// isCommitID reports whether s is a full SHA-1 or SHA-256 hex object id.
func isCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// ComparisonResult holds the result of comparing local vs committed config.
type ComparisonResult struct {
	Drifted   bool
	Changes   []string
	Unchanged []string
}

// ComputeChecksum returns the SHA-256 hex digest of the config file at path. A
// link is read by the path that was checked (config.ReadFile).
func ComputeChecksum(path string) (string, error) {
	data, err := config.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read file for checksum: %w", err)
	}
	hash := sha256.Sum256(data)
	return fmt.Sprintf("%x", hash), nil
}

// refuseLinkedStateFile returns an error when one of gh pmu's own state files
// is a link. A repository can ship such a name as a link to a file outside the
// project, and the user makes no link here to preserve, so it is neither
// written through (#1176) nor read through (#1177).
func refuseLinkedStateFile(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link", path)
	}
	return nil
}

// readStateFile reads a state file. A link is refused without its target being
// opened (see refuseLinkedStateFile).
func readStateFile(path string) ([]byte, error) {
	if err := refuseLinkedStateFile(path); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// writeStateFile writes a state file through a temporary file and rename. A
// link is refused (see refuseLinkedStateFile): config.WriteFileAtomic would
// write through it to its target.
func writeStateFile(path string, data []byte) error {
	if err := refuseLinkedStateFile(path); err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data, 0600)
}

// SaveChecksum writes a checksum string to the checksum file in dir, through
// a temporary file and rename so a failed write keeps the previous checksum.
// A checksum file that is a link is refused (see refuseLinkedStateFile).
func SaveChecksum(dir, checksum string) error {
	path := filepath.Join(dir, ChecksumFileName)
	return writeStateFile(path, []byte(checksum+"\n"))
}

// LoadChecksum reads the stored checksum from the checksum file in dir.
// Returns empty string with no error if the file does not exist. A checksum
// file that is a link is refused (see refuseLinkedStateFile).
func LoadChecksum(dir string) (string, error) {
	path := filepath.Join(dir, ChecksumFileName)
	data, err := readStateFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to read checksum file: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

// IsThrottled returns true if an integrity check was already performed today
// against local config content byte-identical to local while HEAD named the
// commit head (from HeadCommit). Uses ISO 8601 date comparison (midnight
// boundary in UTC). A state with no checksum or HEAD commit (written before
// #1005), a different checksum, a different commit, or an empty head reads as
// not throttled, so any local edit or HEAD move since the recorded check is
// checked again. A state file that is a link is refused (see
// refuseLinkedStateFile).
func IsThrottled(dir string, local []byte, head string) (bool, error) {
	if head == "" {
		return false, nil
	}
	path := filepath.Join(dir, ThrottleFileName)
	data, err := readStateFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to read throttle state: %w", err)
	}

	var state ThrottleState
	if err := json.Unmarshal(data, &state); err != nil {
		// Corrupted file — treat as not throttled
		return false, nil
	}

	if state.LocalChecksum == "" || state.LocalChecksum != contentChecksum(local) {
		return false, nil
	}
	if state.HeadCommit != head {
		return false, nil
	}

	lastCheck, err := time.Parse(time.RFC3339, state.LastCheck)
	if err != nil {
		return false, nil
	}

	// Compare dates (midnight boundary)
	now := time.Now().UTC()
	return lastCheck.UTC().Format("2006-01-02") == now.Format("2006-01-02"), nil
}

// RecordCheck writes the current timestamp, the checksum of the local config
// content the check read and the HEAD commit id it ran against (from
// HeadCommit, read before HEAD's content) to the throttle state file, through
// a temporary file and rename. A state file that is a link is refused (see
// refuseLinkedStateFile).
func RecordCheck(dir string, local []byte, head string) error {
	state := ThrottleState{
		LastCheck:     time.Now().UTC().Format(time.RFC3339),
		LocalChecksum: contentChecksum(local),
		HeadCommit:    head,
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("failed to marshal throttle state: %w", err)
	}
	path := filepath.Join(dir, ThrottleFileName)
	return writeStateFile(path, data)
}

// UpdateChecksumForConfig computes the checksum of the config file at path
// and saves it to the checksum file in the same directory.
// Call this after config.Save() to keep the checksum in sync.
func UpdateChecksumForConfig(configPath string) error {
	checksum, err := ComputeChecksum(configPath)
	if err != nil {
		return err
	}
	return SaveChecksum(filepath.Dir(configPath), checksum)
}

// CompareContent compares local config content against committed content.
// If committed is nil or empty, reports drift (no committed version found).
func CompareContent(local, committed []byte) (*ComparisonResult, error) {
	if len(committed) == 0 {
		return &ComparisonResult{
			Drifted: true,
			Changes: []string{"No committed version found — local config has no git baseline"},
		}, nil
	}

	localHash := fmt.Sprintf("%x", sha256.Sum256(local))
	committedHash := fmt.Sprintf("%x", sha256.Sum256(committed))

	if localHash == committedHash {
		return &ComparisonResult{Drifted: false}, nil
	}

	// Parse both as JSON to find specific differences
	changes, unchanged, dropped := diffJSON(local, committed)

	// Only tool-written keys moved. Reporting this as drift would blame the
	// user for gh pmu's own write, and would block them outright under strict
	// mode (#901).
	if len(changes) == 0 && dropped > 0 {
		return &ComparisonResult{Drifted: false}, nil
	}

	return &ComparisonResult{
		Drifted:   true,
		Changes:   changes,
		Unchanged: unchanged,
	}, nil
}

// driftExcludedKeys lists dotted config paths that gh pmu writes on its own
// behalf and that must therefore not count as user-visible drift.
//
// project.view is resolved from the API and cached the first time it is needed
// (#901). version is stamped by config.RefreshVersion whenever the running
// binary differs from the one that last wrote the file (#905). Without these
// exclusions, either write makes the next integrity check report drift the user
// did not cause — and under strict mode (cmd/integrity_check.go) drift is a hard
// error that blocks every subsequent command until .gh-pmu.json is committed.
//
// The version case is the sharper one: the refresh runs in the same
// PersistentPreRunE as runDailyIntegrityCheck, three lines earlier, so without
// the exclusion a single command would write the file and then report itself.
//
// Updating the stored checksum does not help: the drift check compares the
// local file against the git HEAD blob and never reads the checksum file.
//
// Keep this list minimal and exact. It suppresses drift reporting, so a key
// added here stops being watched. Matching is on the full dotted path, so a
// top-level "view" and a nested "acceptance.version" are both unaffected, and
// the project.owner / project.number / repositories alerting from #792 is
// untouched.
var driftExcludedKeys = map[string]bool{
	"project.view": true,
	"version":      true,
}

// isDriftExcluded reports whether a change description refers to an excluded
// key. Descriptions are formatted as "Changed: project.view", "Added: x" or
// "Removed: x" by diffMaps.
func isDriftExcluded(change string) bool {
	parts := strings.SplitN(change, ": ", 2)
	if len(parts) != 2 {
		return false
	}
	return driftExcludedKeys[parts[1]]
}

// diffJSON compares two JSON documents and returns change descriptions, the
// unchanged top-level keys, and how many changes were dropped as
// tool-written (driftExcludedKeys).
//
// The dropped count is what lets CompareContent tell "nothing changed but our
// own bookkeeping" apart from "changed in some way diffMaps could not name" —
// the two are both an empty change list, but only the first is not drift.
func diffJSON(local, committed []byte) (changes []string, unchanged []string, dropped int) {
	var localMap, committedMap map[string]interface{}

	if err := json.Unmarshal(local, &localMap); err != nil {
		return []string{"Local config is not valid JSON"}, nil, 0
	}
	if err := json.Unmarshal(committed, &committedMap); err != nil {
		return []string{"Committed config is not valid JSON"}, nil, 0
	}

	diffMaps("", localMap, committedMap, &changes)

	// Drop tool-written keys before anything else looks at the list, so they
	// never reach a report or the unchanged-key tally below.
	kept := changes[:0]
	for _, c := range changes {
		if isDriftExcluded(c) {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	changes = kept

	// diffMaps ranges over Go maps, whose iteration order is random; sort so
	// repeated comparisons report the same list in the same order (#984).
	sort.Strings(changes)

	// Bytes differ but no key does: a formatting-only edit, which has always
	// been reported. Suppress it only when an excluded key explains the
	// difference, otherwise real reformatting would go unreported.
	if len(changes) == 0 && dropped == 0 {
		changes = append(changes, "Content differs (whitespace or formatting change)")
	}

	// Identify unchanged top-level keys
	changedTopLevel := make(map[string]bool)
	for _, c := range changes {
		// Extract top-level key from "Changed: key.sub" or "Added: key" etc.
		parts := strings.SplitN(c, ": ", 2)
		if len(parts) == 2 {
			topKey := strings.SplitN(parts[1], ".", 2)[0]
			changedTopLevel[topKey] = true
		}
	}

	// Collect all top-level keys from both maps
	allKeys := make(map[string]bool)
	for k := range localMap {
		allKeys[k] = true
	}
	for k := range committedMap {
		allKeys[k] = true
	}

	// Keys present in both but not in changed set are unchanged
	for k := range allKeys {
		if !changedTopLevel[k] {
			unchanged = append(unchanged, k)
		}
	}

	// Sort for deterministic output
	sort.Strings(unchanged)

	return changes, unchanged, dropped
}

// diffMaps recursively compares two maps and appends change descriptions.
func diffMaps(prefix string, local, committed map[string]interface{}, changes *[]string) {
	for key, localVal := range local {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}

		committedVal, exists := committed[key]
		if !exists {
			*changes = append(*changes, fmt.Sprintf("Added: %s", fullKey))
			continue
		}

		localMap, localIsMap := localVal.(map[string]interface{})
		committedMap, committedIsMap := committedVal.(map[string]interface{})

		if localIsMap && committedIsMap {
			diffMaps(fullKey, localMap, committedMap, changes)
		} else if !reflect.DeepEqual(localVal, committedVal) {
			// DeepEqual, not fmt "%v": "%v" prints the string "1" and the
			// number 1 alike, hiding a type change (#984).
			*changes = append(*changes, fmt.Sprintf("Changed: %s", fullKey))
		}
	}

	for key := range committed {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if _, exists := local[key]; !exists {
			*changes = append(*changes, fmt.Sprintf("Removed: %s", fullKey))
		}
	}
}

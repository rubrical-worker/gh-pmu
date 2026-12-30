package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rubrical-works/gh-pmu/internal/config"
	"github.com/rubrical-works/gh-pmu/internal/integrity"
	"github.com/spf13/cobra"
)

func TestRefreshConfigVersionInDir_StaleVersion_Rewrites(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	path := writeTestConfig(t, dir, cfg)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if reloaded.Version != "1.5.3" {
		t.Errorf("Expected version rewritten to '1.5.3', got '%s'", reloaded.Version)
	}
	if buf.Len() != 0 {
		t.Errorf("Expected no warning on the success path, got: %s", buf.String())
	}
}

// The version refresh rewrites .gh-pmu.json; a stored checksum must follow it,
// or gh pmu config verify reports a MISMATCH after a binary upgrade (#972).
func TestRefreshConfigVersionInDir_StaleVersion_UpdatesStoredChecksum(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	path := writeTestConfig(t, dir, cfg)
	if err := integrity.UpdateChecksumForConfig(path); err != nil {
		t.Fatalf("Failed to seed checksum: %v", err)
	}

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	want, err := integrity.ComputeChecksum(path)
	if err != nil {
		t.Fatalf("Failed to compute config checksum: %v", err)
	}
	got, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load stored checksum: %v", err)
	}
	if got != want {
		t.Errorf("Stored checksum not updated after version refresh: got %q, want %q", got, want)
	}
}

// seedMismatchedChecksum writes a stale-version config in dir, stores its
// checksum, then edits the config so the stored checksum no longer matches it.
// It returns the config path and the stored checksum.
func seedMismatchedChecksum(t *testing.T, dir string) (string, string) {
	t.Helper()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	path := writeTestConfig(t, dir, cfg)
	if err := integrity.UpdateChecksumForConfig(path); err != nil {
		t.Fatalf("Failed to seed checksum: %v", err)
	}
	stored, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load seeded checksum: %v", err)
	}

	cfg.Project.Owner = "edited-after-checksum"
	writeTestConfig(t, dir, cfg)
	edited, err := integrity.ComputeChecksum(path)
	if err != nil {
		t.Fatalf("Failed to compute edited config checksum: %v", err)
	}
	if edited == stored {
		t.Fatal("Test setup: the edit did not change the config's checksum")
	}
	return path, stored
}

// seedStoredChecksum stores the checksum of the .gh-pmu.json already in dir
// and returns it. With stale set it then appends a newline to the config, so
// the stored checksum no longer matches the file a tool write starts from.
func seedStoredChecksum(t *testing.T, dir string, stale bool) string {
	t.Helper()
	path := filepath.Join(dir, config.ConfigFileName)
	if err := integrity.UpdateChecksumForConfig(path); err != nil {
		t.Fatalf("Failed to seed checksum: %v", err)
	}
	stored, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load seeded checksum: %v", err)
	}
	if stale {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("Failed to read config: %v", err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0600); err != nil {
			t.Fatalf("Failed to edit config: %v", err)
		}
	}
	return stored
}

// currentConfigChecksum is the checksum of the .gh-pmu.json in dir as it is now.
func currentConfigChecksum(t *testing.T, dir string) string {
	t.Helper()
	sum, err := integrity.ComputeChecksum(filepath.Join(dir, config.ConfigFileName))
	if err != nil {
		t.Fatalf("Failed to compute config checksum: %v", err)
	}
	return sum
}

// assertStoredChecksum fails t unless the checksum stored in dir is want.
func assertStoredChecksum(t *testing.T, dir, want, context string) {
	t.Helper()
	got, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load stored checksum: %v", err)
	}
	if got != want {
		t.Errorf("%s: stored checksum is %q, want %q", context, got, want)
	}
}

// assertNoChecksumFile fails t if a checksum file exists in dir: a tool write
// over a config with no stored checksum must not create one (#1060).
func assertNoChecksumFile(t *testing.T, dir, context string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, integrity.ChecksumFileName)); !os.IsNotExist(err) {
		t.Errorf("%s: expected no %s to be created, stat err: %v", context, integrity.ChecksumFileName, err)
	}
}

// The stored checksum follows the version stamp only when it matched the config
// before the stamp. Recomputing it over content that already mismatched would
// erase the mismatch (#1037).
func TestRefreshConfigVersionInDir_PreExistingMismatch_LeavesStoredChecksum(t *testing.T) {
	dir := t.TempDir()
	_, stored := seedMismatchedChecksum(t, dir)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	got, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load stored checksum: %v", err)
	}
	if got != stored {
		t.Errorf("Stored checksum rewritten over a pre-existing mismatch: got %q, want the seeded %q", got, stored)
	}
}

// A mismatch that predates the upgrade is still what config verify reports
// after the new version is stamped (#1037).
func TestRefreshConfigVersionInDir_PreExistingMismatch_ConfigVerifyStillReportsIt(t *testing.T) {
	dir := t.TempDir()
	path, stored := seedMismatchedChecksum(t, dir)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if reloaded.Version != "1.5.3" {
		t.Fatalf("Test setup: expected the version stamped to '1.5.3', got %q", reloaded.Version)
	}

	stdout, stderr, err := runVerifyIn(t, dir)
	if err != nil {
		t.Fatalf("config verify failed: %v (stderr: %s)", err, stderr)
	}
	want := "Checksum: MISMATCH (stored: " + stored + ")"
	if !strings.Contains(stdout, want) {
		t.Errorf("Expected config verify to report %q after the version stamp, got:\n%s", want, stdout)
	}
}

// The skipped update is said, not silent: the user learns the stored checksum
// was left alone and why.
func TestRefreshConfigVersionInDir_PreExistingMismatch_WarnsChecksumLeftUnchanged(t *testing.T) {
	dir := t.TempDir()
	seedMismatchedChecksum(t, dir)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	if !strings.Contains(buf.String(), "Warning: stored checksum did not match the config before the version refresh") {
		t.Errorf("Expected a warning that the stored checksum was left unchanged, got: %q", buf.String())
	}
}

// A stored checksum that cannot be read was never shown to match, so the stamp
// does not replace it and says so. A directory at the checksum path makes the
// read fail on every platform.
func TestRefreshConfigVersionInDir_UnreadableChecksum_WarnsAndLeavesIt(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	writeTestConfig(t, dir, cfg)
	checksumPath := filepath.Join(dir, integrity.ChecksumFileName)
	if err := os.Mkdir(checksumPath, 0755); err != nil {
		t.Fatalf("Failed to create checksum directory: %v", err)
	}

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	if !strings.Contains(buf.String(), "Warning: could not compare the config with its stored checksum") {
		t.Errorf("Expected a warning that the comparison could not be made, got: %q", buf.String())
	}
	if info, err := os.Stat(checksumPath); err != nil || !info.IsDir() {
		t.Errorf("Expected the unreadable checksum path left as it was, stat err: %v", err)
	}
}

// An empty checksum file is no stored checksum (config verify reads it so), and
// the stamp does not fill it in.
func TestRefreshConfigVersionInDir_EmptyChecksumFile_StaysEmpty(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	writeTestConfig(t, dir, cfg)
	if err := os.WriteFile(filepath.Join(dir, integrity.ChecksumFileName), nil, 0600); err != nil {
		t.Fatalf("Failed to write empty checksum file: %v", err)
	}

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	got, err := integrity.LoadChecksum(dir)
	if err != nil {
		t.Fatalf("Failed to load stored checksum: %v", err)
	}
	if got != "" {
		t.Errorf("Expected the empty checksum file left empty, got %q", got)
	}
}

// A project that never stored a checksum must not gain one as a side effect of
// running an ordinary command.
func TestRefreshConfigVersionInDir_NoChecksumFile_CreatesNone(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	writeTestConfig(t, dir, cfg)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	if _, err := os.Stat(filepath.Join(dir, integrity.ChecksumFileName)); !os.IsNotExist(err) {
		t.Errorf("Expected no checksum file to be created by the refresh, stat err: %v", err)
	}
}

func TestRefreshConfigVersionInDir_NoConfig_SilentBail(t *testing.T) {
	dir := t.TempDir()

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	// An uninitialized repo is the normal case for a fresh checkout: no warning,
	// no file created, no error surfaced to the command.
	if buf.Len() != 0 {
		t.Errorf("Expected silence when no config exists, got: %s", buf.String())
	}
	if _, err := os.Stat(filepath.Join(dir, config.ConfigFileName)); !os.IsNotExist(err) {
		t.Error("Expected no config file to be created")
	}
}

func TestRefreshConfigVersionInDir_CorruptConfig_WarnsWithoutAborting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.ConfigFileName)
	if err := os.WriteFile(path, []byte("{not valid json"), 0644); err != nil {
		t.Fatalf("Failed to write config: %v", err)
	}

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	if !strings.Contains(buf.String(), "Warning") {
		t.Errorf("Expected a warning for an unreadable config, got: %q", buf.String())
	}
}

func TestRefreshConfigVersionInDir_CurrentVersion_LeavesBytesUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfg := baseConfig()
	cfg.Version = "1.5.3"
	path := writeTestConfig(t, dir, cfg)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to re-read config: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("Expected config bytes unchanged when the version already matches")
	}
}

func TestRefreshConfigVersionInDir_RepoRootProtected_DoesNotWrite(t *testing.T) {
	// go test ./cmd/ runs with the package directory as cwd, and FindConfigFile
	// walks up to the repository's own .gh-pmu.json. Without this guard every
	// command test that goes through PersistentPreRunE rewrites the real config
	// — the #436 class of defect, and the reason writeConfig carries the same
	// check.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n"), 0644); err != nil {
		t.Fatalf("Failed to write go.mod: %v", err)
	}
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	path := writeTestConfig(t, dir, cfg)

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to read config: %v", err)
	}

	setRepoRootProtectionForTest(t, true)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to re-read config: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("Expected no write to a protected repo root")
	}
}

func TestRefreshConfigVersionInDir_RepoRootUnprotected_StillWrites(t *testing.T) {
	// The guard is scoped to test protection; real users running gh pmu at a
	// repository root must still get their version stamped.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n"), 0644); err != nil {
		t.Fatalf("Failed to write go.mod: %v", err)
	}
	cfg := baseConfig()
	cfg.Version = "1.1.0"
	path := writeTestConfig(t, dir, cfg)

	setRepoRootProtectionForTest(t, false)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.5.3", &buf)

	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Failed to reload config: %v", err)
	}
	if reloaded.Version != "1.5.3" {
		t.Errorf("Expected version rewritten to '1.5.3', got '%s'", reloaded.Version)
	}
}

func TestShouldRefreshVersion_HonorsExemptCommands(t *testing.T) {
	// checkAcceptance and runDailyIntegrityCheck both skip these; the version
	// refresh must agree or 'gh pmu help' would write the config.
	for name := range exemptCommands {
		if shouldRefreshVersion(&cobra.Command{Use: name}) {
			t.Errorf("Expected exempt command %q to skip the version refresh", name)
		}
	}

	for _, name := range []string{"list", "move", "board"} {
		if !shouldRefreshVersion(&cobra.Command{Use: name}) {
			t.Errorf("Expected non-exempt command %q to run the version refresh", name)
		}
	}
}

// findSubcommand resolves a command path against a freshly built root command,
// the way Cobra resolves it before PersistentPreRunE runs.
func findSubcommand(t *testing.T, path ...string) *cobra.Command {
	t.Helper()
	found, _, err := NewRootCommand().Find(path)
	if err != nil {
		t.Fatalf("Find(%v) failed: %v", path, err)
	}
	if found.Name() != path[len(path)-1] {
		t.Fatalf("Find(%v) resolved %q", path, found.Name())
	}
	return found
}

func TestPreRunExemption_ConfigSubcommandSkipsIntegrityCheckAndVersionRefresh(t *testing.T) {
	// Cobra hands PersistentPreRunE the leaf: for 'gh pmu config verify' that is
	// 'verify', whose parent is 'config'. The exemption must follow the parent
	// chain, or strict mode blocks the very command its drift warning names and a
	// version bump rewrites the config from a read-only command (#964).
	verify := findSubcommand(t, "config", "verify")
	if verify.Parent() == nil || verify.Parent().Name() != "config" {
		t.Fatalf("Expected 'verify' to have parent 'config', got %v", verify.Parent())
	}

	if shouldRunIntegrityCheck(verify) {
		t.Errorf("Expected 'config verify' to skip the daily integrity check")
	}
	if shouldRefreshVersion(verify) {
		t.Errorf("Expected 'config verify' to skip the version refresh write")
	}

	configCmd := findSubcommand(t, "config")
	if shouldRunIntegrityCheck(configCmd) {
		t.Errorf("Expected 'config' to skip the daily integrity check")
	}
	if shouldRefreshVersion(configCmd) {
		t.Errorf("Expected 'config' to skip the version refresh write")
	}
}

func TestPreRunExemption_NonConfigCommandRunsIntegrityCheckAndVersionRefresh(t *testing.T) {
	list := findSubcommand(t, "list")

	if !shouldRunIntegrityCheck(list) {
		t.Errorf("Expected 'list' to run the daily integrity check")
	}
	if !shouldRefreshVersion(list) {
		t.Errorf("Expected 'list' to run the version refresh")
	}
}

func TestRootCommandHelp(t *testing.T) {
	// Test that root command executes and shows help
	cmd := NewRootCommand()

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--help"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if output == "" {
		t.Fatal("Expected help output, got empty string")
	}

	// Verify it contains expected content
	if !bytes.Contains([]byte(output), []byte("gh pmu")) {
		t.Errorf("Expected output to contain 'gh pmu', got: %s", output)
	}
}

func TestRootCommandVersion(t *testing.T) {
	cmd := NewRootCommand()

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--version"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	// Cobra uses first word of Use field for version output
	if !bytes.Contains([]byte(output), []byte("version")) {
		t.Errorf("Expected version output to contain 'version', got: %s", output)
	}
}

func TestRootCommandVersionContainsCopyright(t *testing.T) {
	cmd := NewRootCommand()

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--version"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Rubrical Works") {
		t.Errorf("Expected version output to contain 'Rubrical Works', got: %s", output)
	}
	if !strings.Contains(output, "(c)") {
		t.Errorf("Expected version output to contain '(c)' copyright marker, got: %s", output)
	}
}

func TestRootCommandVersionFormat(t *testing.T) {
	cmd := NewRootCommand()

	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--version"})

	err := cmd.Execute()
	if err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 2 {
		t.Fatalf("Expected 2 lines in version output, got %d: %q", len(lines), output)
	}
	if !strings.HasPrefix(lines[0], "gh pmu version ") {
		t.Errorf("Expected first line to start with 'gh pmu version ', got: %q", lines[0])
	}
	if lines[1] != "Rubrical Works (c) 2026" {
		t.Errorf("Expected second line to be 'Rubrical Works (c) 2026', got: %q", lines[1])
	}
}

// TestSubcommandUsageLinePrefix verifies that `gh pmu <cmd> --help` renders
// `Usage: gh pmu <cmd>...` rather than the buggy `Usage: gh <cmd>...`.
func TestSubcommandUsageLinePrefix(t *testing.T) {
	subcommands := []string{"board", "view", "move", "create"}

	for _, sub := range subcommands {
		t.Run(sub, func(t *testing.T) {
			cmd := NewRootCommand()
			buf := new(bytes.Buffer)
			cmd.SetOut(buf)
			cmd.SetArgs([]string{sub, "--help"})

			if err := cmd.Execute(); err != nil {
				t.Fatalf("Expected no error running %q --help, got: %v", sub, err)
			}

			output := buf.String()
			want := "Usage:\n  gh pmu " + sub
			if !strings.Contains(output, want) {
				t.Errorf("Expected output to contain %q for subcommand %q.\nFull output:\n%s", want, sub, output)
			}
			bad := "Usage:\n  gh " + sub
			if strings.Contains(output, bad) {
				t.Errorf("Output still contains buggy usage %q for subcommand %q.\nFull output:\n%s", bad, sub, output)
			}
		})
	}
}

// executeForErrorOutput runs the root command with args and returns everything
// it wrote (stdout and stderr share one buffer) plus the returned error.
func executeForErrorOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetErr(buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

// chdirNoConfig moves into an empty temp dir so a command fails on config load
// inside RunE — a runtime error reached without any API call. It skips if a
// .gh-pmu.json above the temp dir would let the command reach the network.
func chdirNoConfig(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if _, err := config.FindConfigFile(dir); err == nil {
		t.Skip("a .gh-pmu.json above the temp dir would let this command reach the API")
	}
	chdirTemp(t, dir)
}

// TestArgumentError_NoExampleShowsUseLineOnly: a subcommand without an
// Example field still gets the usage block on an argument error, carrying its
// Use line and no Examples section (#927).
func TestArgumentError_NoExampleShowsUseLineOnly(t *testing.T) {
	root := NewRootCommand()
	addCmd, _, err := root.Find([]string{"branch", "add"})
	if err != nil {
		t.Fatalf("branch add command not found: %v", err)
	}
	if addCmd.Example != "" {
		t.Fatal("precondition: branch add must have no Example field")
	}

	out, err := executeForErrorOutput(t, "branch", "add")
	if err == nil {
		t.Fatal("Expected an argument error for branch add with no issue number")
	}
	if !strings.Contains(out, "Usage:") || !strings.Contains(out, "gh pmu branch add <issue-number>") {
		t.Errorf("Expected the usage block with the Use line, got:\n%s", out)
	}
	if strings.Contains(out, "Examples:") {
		t.Errorf("Expected no Examples section for a subcommand without Example, got:\n%s", out)
	}
}

// TestSubcommandExamples: the most-used commands carry an Example field, so
// --help shows an Examples section and an argument error can show one (#928).
func TestSubcommandExamples(t *testing.T) {
	tests := []struct {
		path []string
		want []string // substrings the Example must contain
	}{
		{[]string{"create"}, []string{"gh pmu create --title", "-F "}},
		{[]string{"view"}, []string{"gh pmu view 42 --json="}},
		{[]string{"list"}, []string{"gh pmu list"}},
		{[]string{"accept"}, []string{"gh pmu accept --yes"}},
		{[]string{"branch", "current"}, []string{"gh pmu branch current"}},
	}
	for _, tt := range tests {
		name := strings.Join(tt.path, " ")
		t.Run(name, func(t *testing.T) {
			sub, _, err := NewRootCommand().Find(tt.path)
			if err != nil {
				t.Fatalf("%s command not found: %v", name, err)
			}
			if strings.TrimSpace(sub.Example) == "" {
				t.Fatalf("Expected %s to define a non-empty Example field", name)
			}
			for _, w := range tt.want {
				if !strings.Contains(sub.Example, w) {
					t.Errorf("Expected %s Example to contain %q, got:\n%s", name, w, sub.Example)
				}
			}

			out, _ := executeForErrorOutput(t, append(tt.path, "--help")...)
			if !strings.Contains(out, "Examples:") {
				t.Errorf("Expected %s --help to show an Examples section, got:\n%s", name, out)
			}
		})
	}
}

// TestCreateExample_NonInteractiveUsesBodyFile: create's -F example sets every
// field a non-interactive run needs, so it can be copied as-is (#928).
func TestCreateExample_NonInteractiveUsesBodyFile(t *testing.T) {
	createCmd, _, _ := NewRootCommand().Find([]string{"create"})
	for _, line := range strings.Split(createCmd.Example, "\n") {
		if strings.Contains(line, "gh pmu create") && strings.Contains(line, "-F ") {
			for _, flag := range []string{"--title", "--status", "--priority"} {
				if !strings.Contains(line, flag) {
					t.Errorf("Expected the -F example to set %s, got: %s", flag, line)
				}
			}
			return
		}
	}
	t.Fatalf("Expected a create example using -F, got:\n%s", createCmd.Example)
}

// TestRootCommandUsageLinePrefix verifies that `gh pmu --help` renders
// `Usage: gh pmu [command]`.
func TestRootCommandUsageLinePrefix(t *testing.T) {
	cmd := NewRootCommand()
	buf := new(bytes.Buffer)
	cmd.SetOut(buf)
	cmd.SetArgs([]string{"--help"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Expected no error, got: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "gh pmu [command]") {
		t.Errorf("Expected root usage to contain 'gh pmu [command]', got:\n%s", output)
	}
}

// A built binary never calls SetOut, so cobra's Println/Printf fall back to
// OutOrStderr; NewRootCommand must route them to os.Stdout itself (#963).
func TestNewRootCommand_NoWriterOverride_PrintlnReachesStdout(t *testing.T) {
	oldStdout, oldStderr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	os.Stdout, os.Stderr = outW, errW
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, os.Stderr = oldStdout, oldStderr
			restored = true
		}
	}
	defer restore()

	root := NewRootCommand()
	probe := &cobra.Command{Use: "probe"}
	root.AddCommand(probe)
	probe.Println("probe-output")

	restore()
	_ = outW.Close()
	_ = errW.Close()
	stdout, _ := io.ReadAll(outR)
	stderr, _ := io.ReadAll(errR)

	if !strings.Contains(string(stdout), "probe-output") {
		t.Errorf("cmd.Println output did not reach os.Stdout; stdout=%q stderr=%q", stdout, stderr)
	}
}

// priorityWithoutP3 is a config whose Priority aliases predate P3 (#958).
func priorityWithoutP3(version string) *config.Config {
	cfg := baseConfig()
	cfg.Version = version
	cfg.Fields = map[string]config.Field{
		"priority": {Field: "Priority", Values: map[string]string{"p0": "P0", "p1": "P1", "p2": "P2"}},
	}
	return cfg
}

// After an upgrade stamps a new version, missing default options get one
// stderr line naming the repair (#958).
func TestRefreshConfigVersionInDir_NewVersionWithMissingDefaults_HintsFix(t *testing.T) {
	dir := t.TempDir()
	writeTestConfig(t, dir, priorityWithoutP3("1.7.0"))

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.8.0", &buf)

	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "gh pmu config verify --fix") || !strings.Contains(out, "P3") {
		t.Errorf("expected one line naming P3 and gh pmu config verify --fix, got: %q", out)
	}
}

// When the stamped config cannot be read back for the missing-options check,
// the failure is reported, not dropped (#958).
func TestRefreshConfigVersionInDir_HintReadFailure_Warns(t *testing.T) {
	dir := t.TempDir()
	writeTestConfig(t, dir, priorityWithoutP3("1.7.0"))
	prev := readConfigForHint
	readConfigForHint = func(string) ([]byte, error) { return nil, errors.New("read boom") }
	t.Cleanup(func() { readConfigForHint = prev })

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.8.0", &buf)

	want := "Warning: could not check the config for missing default field options: read boom\n"
	if buf.String() != want {
		t.Errorf("expected exactly the read-failure warning %q, got: %q", want, buf.String())
	}
}

func TestRefreshConfigVersionInDir_CurrentVersionWithMissingDefaults_NoHint(t *testing.T) {
	dir := t.TempDir()
	writeTestConfig(t, dir, priorityWithoutP3("1.8.0"))

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.8.0", &buf)

	if buf.Len() != 0 {
		t.Errorf("no hint when the version was already current, got: %q", buf.String())
	}
}

// The hint is printed by the root command's pre-run hook, which goes on to run
// the command: the stamp and hint neither abort it nor change its result. The
// command runs through NewRootCommand, so PersistentPreRunE (version stamp,
// acceptance gate, integrity check) decides the outcome exactly as it does for
// a user.
func TestRefreshConfigVersion_HintLeavesExitCodeUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfg := priorityWithoutP3("1.7.0")
	cfg.Acceptance = &config.Acceptance{Accepted: true, Version: "1.8.0"}
	path := writeTestConfig(t, dir, cfg)
	chdirTemp(t, dir)
	setTestVersion(t, "1.8.0")

	for _, tc := range []struct {
		name    string
		runErr  error
		wantErr bool
	}{
		{"succeeding command exits zero", nil, false},
		{"failing command keeps its error", errors.New("probe failed"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeTestConfig(t, dir, cfg) // re-stale the version for each run
			root := NewRootCommand()
			ran := false
			root.AddCommand(&cobra.Command{Use: "probe", RunE: func(*cobra.Command, []string) error {
				ran = true
				return tc.runErr
			}})
			var stderr bytes.Buffer
			root.SetErr(&stderr)
			root.SetOut(io.Discard)
			root.SetArgs([]string{"probe"})

			err := root.Execute()
			if tc.wantErr != (err != nil) || (err != nil && !errors.Is(err, tc.runErr)) {
				t.Errorf("the hint must leave the command's result unchanged: want error %v, got %v", tc.runErr, err)
			}
			if !ran {
				t.Error("the pre-run hook must go on to run the command after the hint")
			}
			if !strings.Contains(stderr.String(), "gh pmu config verify --fix") {
				t.Errorf("expected the hint on stderr, got: %q", stderr.String())
			}
			if reloaded, err := config.Load(path); err != nil || reloaded.Version != "1.8.0" {
				t.Errorf("expected the version stamped by the pre-run hook; got %v (%v)", reloaded, err)
			}
		})
	}
}

// An option whose derived alias is taken cannot be aliased by --fix, so the
// upgrade hint does not recommend it (#958).
func TestRefreshConfigVersionInDir_TakenAlias_NoFixHint(t *testing.T) {
	dir := t.TempDir()
	cfg := priorityWithoutP3("1.7.0")
	cfg.Fields["priority"].Values["p3"] = "Low"
	writeTestConfig(t, dir, cfg)

	var buf bytes.Buffer
	refreshConfigVersionInDir(dir, "1.8.0", &buf)

	if strings.Contains(buf.String(), "config verify --fix") {
		t.Errorf("--fix cannot alias P3 while p3 is taken; no hint expected, got: %q", buf.String())
	}
}

// Cobra prints a command's error after the command's function has returned, so
// no print site of the command can strip it: the root command does (#1118).
func TestRootCommand_PrintedErrorHoldsNoControlCharacters(t *testing.T) {
	dir := t.TempDir()
	writeTestConfig(t, dir, baseConfig())
	cause := errors.New("boom " + hostileText)
	previous := newConfigFixClient
	t.Cleanup(func() { newConfigFixClient = previous })
	newConfigFixClient = func() (configFixClient, error) {
		return &fakeConfigFixClient{projectErr: cause}, nil
	}

	root := NewRootCommand()
	var stderr bytes.Buffer
	root.SetOut(io.Discard)
	root.SetErr(&stderr)
	root.SetArgs([]string{"config", "verify", "--fix", "--dir", dir})
	err := root.Execute()

	if !errors.Is(err, cause) {
		t.Fatalf("the returned error must still wrap its cause, got: %v", err)
	}
	if !strings.Contains(stderr.String(), "boom ") {
		t.Fatalf("expected the error text on stderr, got: %q", stderr.String())
	}
	assertNoControlChars(t, stderr.String())
}

// A flag error is raised before any of the command's functions run.
func TestRootCommand_PrintedFlagErrorHoldsNoControlCharacters(t *testing.T) {
	root := NewRootCommand()
	var stderr bytes.Buffer
	root.SetOut(io.Discard)
	root.SetErr(&stderr)
	root.SetArgs([]string{"list", "--bad" + hostileText})

	if err := root.Execute(); err == nil {
		t.Fatal("expected an unknown-flag error")
	}
	if !strings.Contains(stderr.String(), "unknown flag") {
		t.Fatalf("expected the flag error on stderr, got: %q", stderr.String())
	}
	assertNoControlChars(t, stderr.String())
}

// The pre-run hooks print values from .gh-pmu.json before any command runs, so
// they strip them too (#1118).
func TestRefreshConfigVersion_HintHoldsNoControlCharacters(t *testing.T) {
	dir := t.TempDir()
	cfg := priorityWithoutP3("1.7.0")
	priority := cfg.Fields["priority"]
	priority.Field = hostileInFile("field")
	cfg.Fields["priority"] = priority
	writeTestConfig(t, dir, cfg)
	chdirTemp(t, dir)
	setTestVersion(t, "1.8.0")

	cmd := &cobra.Command{Use: "list"}
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	refreshConfigVersion(cmd)

	if !strings.Contains(stderr.String(), "field-") {
		t.Fatalf("expected the hint naming the field, got: %q", stderr.String())
	}
	assertNoControlChars(t, stderr.String())
}

func TestRunDailyIntegrityCheck_WarningHoldsNoControlCharacters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	cfg := baseConfig()
	cfg.Fields = map[string]config.Field{"status": {Field: "Status"}}
	writeTestConfig(t, dir, cfg)
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "config"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	// A drift warning names the keys that changed.
	cfg.Fields[hostileInFile("key")] = config.Field{Field: "Added"}
	writeTestConfig(t, dir, cfg)
	chdirTemp(t, dir)

	cmd := &cobra.Command{Use: "list"}
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	if err := runDailyIntegrityCheck(cmd); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(stderr.String(), "key-") {
		t.Fatalf("expected the drift warning naming the key, got: %q", stderr.String())
	}
	assertNoControlChars(t, stderr.String())
}

// The version refresh looks the config up by name in two places. Both refuse a
// link it has not checked, whatever found the folder (#1181).
func TestRefreshConfigVersion_ReadsDoNotFollowALinkToAnotherShare(t *testing.T) {
	t.Run("existence check", func(t *testing.T) {
		dir := t.TempDir()
		shipConfigLinkToShare(t, dir)
		var buf bytes.Buffer

		refreshConfigVersionInDir(dir, "9.9.9", &buf)

		// Getting past the check would warn that the refresh failed.
		if buf.Len() != 0 {
			t.Errorf("expected the refresh to stop at the link, got %q", buf.String())
		}
	})
	t.Run("hint read", func(t *testing.T) {
		dir := t.TempDir()
		shipConfigLinkToShare(t, dir)

		content, err := readConfigForHint(filepath.Join(dir, config.ConfigFileName))

		if !errors.Is(err, config.ErrLinkRootRefused) {
			t.Errorf("expected the link to be refused, got %q, %v", content, err)
		}
	})
}

// A config link that is not followed is a config that is there, so whether the
// terms were accepted is unknown and the gate stays shut (#1181). Exempt
// commands and --help still pass, and so does a config that cannot be parsed,
// which the command's own load reports.
func TestCheckAcceptance_ConfigLinkThatIsNotFollowed(t *testing.T) {
	setTestVersion(t, "1.6.0")
	gate := func(name string, help bool) error {
		cmd := &cobra.Command{Use: name}
		cmd.SetErr(new(bytes.Buffer))
		cmd.Flags().Bool("help", help, "")
		return checkAcceptance(cmd)
	}

	t.Run("refused link", func(t *testing.T) {
		dir := t.TempDir()
		shipConfigLinkToShare(t, dir)
		chdirTemp(t, dir)

		if err := gate("list", false); !errors.Is(err, config.ErrLinkRootRefused) {
			t.Errorf("expected the refusal of the link, got %v", err)
		}
		for _, exempt := range []string{"init", "accept", "help"} {
			if err := gate(exempt, false); err != nil {
				t.Errorf("expected %s to pass, got %v", exempt, err)
			}
		}
		if err := gate("list", true); err != nil {
			t.Errorf("expected --help to pass, got %v", err)
		}
	})
	t.Run("unparseable config", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, config.ConfigFileName), []byte(`{`), 0o600); err != nil {
			t.Fatalf("failed to write config: %v", err)
		}
		chdirTemp(t, dir)

		if err := gate("list", false); err != nil {
			t.Errorf("expected the gate to be skipped, got %v", err)
		}
	})
}

// The daily check cannot compare what it may not read, and says so (#1181).
func TestRunDailyIntegrityCheck_ConfigLinkThatIsNotFollowedIsReported(t *testing.T) {
	dir := t.TempDir()
	shipConfigLinkToShare(t, dir)
	chdirTemp(t, dir)
	previous := integrityReadHEAD
	t.Cleanup(func() { integrityReadHEAD = previous })
	integrityReadHEAD = func(string, string) ([]byte, error) {
		t.Error("expected no comparison with HEAD")
		return nil, errors.New("not to be asked")
	}
	buf := new(bytes.Buffer)
	cmd := &cobra.Command{Use: "list"}
	cmd.SetErr(buf)

	err := runDailyIntegrityCheck(cmd)

	if err != nil {
		t.Fatalf("expected a warning, not an error, got %v", err)
	}
	for _, want := range []string{"Warning: .gh-pmu config integrity could not be checked", "another share or device"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("expected the output to contain %q, got %q", want, buf.String())
		}
	}
}

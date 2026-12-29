// @subject .github/workflows/ci.yml
// @subject .golangci.yml
// @subject framework-config.json
// @subject Project/Test-Strategy.md
// @subject docs/development.md
//
// Contract test for the golangci-lint setup CI and the local gate share (#1105):
// the pinned version, the committed config, the command both run and the
// documents that state the version.
package main

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const golangciLintAction = "golangci/golangci-lint-action@"

type ciLintStep struct {
	Uses string            `yaml:"uses"`
	With map[string]string `yaml:"with"`
}

// loadCILintStep returns ci.yml's golangci-lint action step.
func loadCILintStep(t *testing.T) ciLintStep {
	t.Helper()
	data, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []ciLintStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	var found []ciLintStep
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, golangciLintAction) {
				found = append(found, step)
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("ci.yml has %d %s steps, want 1", len(found), golangciLintAction)
	}
	return found[0]
}

func TestCILint_PinsOneExactGolangciLintVersion(t *testing.T) {
	version := loadCILintStep(t).With["version"]
	if !regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(version) {
		t.Errorf("ci.yml golangci-lint version = %q, want one exact release such as v2.1.0", version)
	}
}

// The action is pinned to a commit hash, since a tag can be moved, with the
// release that hash belongs to in a trailing comment. The golangci-lint pin is
// on the 2.x line, the one .golangci.yml is written for, which the action
// supports from v7 on; v6 and earlier install 1.x.
func TestCILint_ActionSupportsThePinnedReleaseLine(t *testing.T) {
	step := loadCILintStep(t)
	if !regexp.MustCompile(`^` + golangciLintAction + `[0-9a-f]{40}$`).MatchString(step.Uses) {
		t.Fatalf("ci.yml uses %q, want %s followed by a full commit hash", step.Uses, golangciLintAction)
	}

	// The YAML decoder drops comments, so the release is read from the file.
	data, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	release := regexp.MustCompile(regexp.QuoteMeta(step.Uses) + ` # v(\d+)\.\d+\.\d+`).FindSubmatch(data)
	if release == nil {
		t.Fatalf("ci.yml does not name the release of %q in a comment such as # v9.3.0", step.Uses)
	}
	major, err := strconv.Atoi(string(release[1]))
	if err != nil {
		t.Fatalf("action major version %q: %v", release[1], err)
	}
	if version := step.With["version"]; !strings.HasPrefix(version, "v2.") || major < 7 {
		t.Errorf("ci.yml uses action v%d with version %q, want a 2.x release installed by action v7 or later", major, version)
	}
}

type golangciConfig struct {
	Version string `yaml:"version"`
	Linters struct {
		Default  string   `yaml:"default"`
		Enable   []string `yaml:"enable"`
		Disable  []string `yaml:"disable"`
		Settings struct {
			Errcheck struct {
				DisableDefaultExclusions *bool `yaml:"disable-default-exclusions"`
			} `yaml:"errcheck"`
			Staticcheck struct {
				Checks []string `yaml:"checks"`
			} `yaml:"staticcheck"`
		} `yaml:"settings"`
		Exclusions struct {
			Generated string   `yaml:"generated"`
			Presets   []string `yaml:"presets"`
		} `yaml:"exclusions"`
	} `yaml:"linters"`
}

// The linters golangci-lint 2.16.0 runs without a config, and the exclusions it
// applies to them, written down so none of them is implicit.
func TestGolangciConfig_ListsEnabledLintersAndExclusions(t *testing.T) {
	data, err := os.ReadFile(".golangci.yml")
	if err != nil {
		t.Fatalf("read .golangci.yml: %v", err)
	}
	var cfg golangciConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse .golangci.yml: %v", err)
	}

	if cfg.Version != "2" {
		t.Errorf("version = %q, want the 2.x format %q", cfg.Version, "2")
	}
	if cfg.Linters.Default != "none" {
		t.Errorf("linters.default = %q, want none so enable is the whole list", cfg.Linters.Default)
	}
	wantEnable := []string{"errcheck", "govet", "ineffassign", "staticcheck", "unused"}
	if !reflect.DeepEqual(cfg.Linters.Enable, wantEnable) {
		t.Errorf("linters.enable = %v, want %v", cfg.Linters.Enable, wantEnable)
	}
	if len(cfg.Linters.Disable) != 0 {
		t.Errorf("linters.disable = %v, want none", cfg.Linters.Disable)
	}
	wantChecks := []string{"all", "-ST1000", "-ST1003", "-ST1016", "-ST1020", "-ST1021", "-ST1022"}
	if got := cfg.Linters.Settings.Staticcheck.Checks; !reflect.DeepEqual(got, wantChecks) {
		t.Errorf("staticcheck checks = %v, want %v", got, wantChecks)
	}
	if got := cfg.Linters.Settings.Errcheck.DisableDefaultExclusions; got == nil || *got {
		t.Error("errcheck.disable-default-exclusions must be stated as false")
	}
	if got := cfg.Linters.Exclusions.Generated; got != "strict" {
		t.Errorf("exclusions.generated = %q, want strict", got)
	}
	if got := cfg.Linters.Exclusions.Presets; got == nil || len(got) != 0 {
		t.Errorf("exclusions.presets = %v, want an empty list", got)
	}
}

// The action runs `golangci-lint config verify` before linting unless told not to.
func TestCILint_VerifiesTheConfig(t *testing.T) {
	if got, set := loadCILintStep(t).With["verify"]; set && got != "true" {
		t.Errorf("ci.yml sets verify: %q, want the config verified", got)
	}
}

// localLintCommand returns the golangci-lint suite's command in
// framework-config.json, the one the local gate runs.
func localLintCommand(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("framework-config.json")
	if err != nil {
		t.Fatalf("read framework-config.json: %v", err)
	}
	var cfg struct {
		Testing struct {
			Suites []struct {
				ID   string `json:"id"`
				Full string `json:"full"`
			} `json:"suites"`
		} `json:"testing"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse framework-config.json: %v", err)
	}
	for _, suite := range cfg.Testing.Suites {
		if suite.ID == "golangci-lint" {
			return suite.Full
		}
	}
	t.Fatal("framework-config.json has no golangci-lint suite")
	return ""
}

// With none of these inputs set, the action runs `golangci-lint run <args>`.
// Each of them adds flags of its own or changes what is linted.
func TestCILint_RunsTheSameCommandAsTheLocalSuite(t *testing.T) {
	step := loadCILintStep(t)
	local := localLintCommand(t)

	if ci := "golangci-lint run " + step.With["args"]; ci != local {
		t.Errorf("CI runs %q, the local suite runs %q", ci, local)
	}
	for _, input := range []string{"working-directory", "only-new-issues", "install-only", "experimental"} {
		if got, set := step.With[input]; set {
			t.Errorf("ci.yml sets %s: %q, which changes the command CI runs", input, got)
		}
	}
	if strings.Contains(local, "--no-config") || strings.Contains(local, "--config") {
		t.Errorf("%q overrides .golangci.yml", local)
	}
}

// markdownSection returns the text of the document's "## heading" section.
func markdownSection(t *testing.T, path, heading string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := "\n" + strings.ReplaceAll(string(data), "\r\n", "\n")
	_, rest, found := strings.Cut(text, "\n## "+heading+"\n")
	if !found {
		t.Fatalf("%s has no %q section", path, heading)
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	return section
}

func TestTestStrategy_StatesPinnedVersionAndSharedConfig(t *testing.T) {
	section := markdownSection(t, "Project/Test-Strategy.md", "Lint")

	if want := "golangci-lint " + loadCILintStep(t).With["version"]; !strings.Contains(section, want) {
		t.Errorf("Lint section does not state %q, the version ci.yml pins:\n%s", want, section)
	}
	if want := "`.golangci.yml` is the config shared by CI and the local gate"; !strings.Contains(section, want) {
		t.Errorf("Lint section does not say %q:\n%s", want, section)
	}
}

func TestDevelopmentDoc_StatesPinnedVersionBesideLintInstructions(t *testing.T) {
	section := markdownSection(t, "docs/development.md", "Code Style")

	if !strings.Contains(section, "golangci-lint run") {
		t.Fatalf("Code Style section has no golangci-lint run instructions:\n%s", section)
	}
	if want := "golangci-lint " + loadCILintStep(t).With["version"]; !strings.Contains(section, want) {
		t.Errorf("Code Style section does not state %q, the version ci.yml pins:\n%s", want, section)
	}
}

func TestTestStrategy_DocumentsTheVersionBumpStep(t *testing.T) {
	section := markdownSection(t, "Project/Test-Strategy.md", "Lint")
	_, step, found := strings.Cut(section, "\n### Bumping the pinned version\n")
	if !found {
		t.Fatalf("Lint section has no version bump step:\n%s", section)
	}
	for _, want := range []string{"one commit", "`version:` input", "`.github/workflows/ci.yml`", "reviewed like any other change"} {
		if !strings.Contains(step, want) {
			t.Errorf("version bump step does not mention %q:\n%s", want, step)
		}
	}
}

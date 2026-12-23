// @subject .github/workflows/ci.yml
// @subject .golangci.yml
//
// Contract test for the golangci-lint setup CI and the local gate share (#1105):
// the pinned version, the committed config, the command both run and the
// documents that state the version.
package main

import (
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

// The pin is on the 2.x line, the one .golangci.yml is written for.
// golangci-lint-action supports it from v7 on; v6 and earlier install 1.x.
func TestCILint_ActionSupportsThePinnedReleaseLine(t *testing.T) {
	step := loadCILintStep(t)
	major, err := strconv.Atoi(strings.TrimPrefix(step.Uses, golangciLintAction+"v"))
	if err != nil {
		t.Fatalf("ci.yml uses %q, want a major version tag such as %sv9", step.Uses, golangciLintAction)
	}
	if version := step.With["version"]; !strings.HasPrefix(version, "v2.") || major < 7 {
		t.Errorf("ci.yml uses %q with version %q, want a 2.x release installed by action v7 or later", step.Uses, version)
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

// @subject .github/workflows/ci.yml
//
// Contract test for the golangci-lint setup CI and the local gate share (#1105):
// the pinned version, the committed config, the command both run and the
// documents that state the version.
package main

import (
	"os"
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

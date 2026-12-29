// @subject .github/workflows/codeql.yml
//
// Contract test for the CodeQL workflow (#1081): the GitHub Actions workflows
// are analyzed by their own job, alongside the per-GOOS Go analysis (#930),
// and the two never share an upload category.
package main

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type codeqlStep struct {
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
}

type codeqlJob struct {
	Strategy *struct {
		Matrix map[string][]string `yaml:"matrix"`
	} `yaml:"strategy"`
	Env   map[string]string `yaml:"env"`
	Steps []codeqlStep      `yaml:"steps"`
	// Permissions and Concurrency are nil unless the job sets its own; either
	// can be a scalar (permissions: read-all) or a mapping, so neither is typed.
	Permissions interface{} `yaml:"permissions"`
	Concurrency interface{} `yaml:"concurrency"`
}

type codeqlWorkflow struct {
	On          map[string]interface{} `yaml:"on"`
	Permissions map[string]string      `yaml:"permissions"`
	Concurrency map[string]string      `yaml:"concurrency"`
	Jobs        map[string]codeqlJob   `yaml:"jobs"`
}

func loadCodeQLWorkflow(t *testing.T) codeqlWorkflow {
	t.Helper()
	data, err := os.ReadFile(".github/workflows/codeql.yml")
	if err != nil {
		t.Fatalf("read codeql.yml: %v", err)
	}
	var wf codeqlWorkflow
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatalf("parse codeql.yml: %v", err)
	}
	return wf
}

// step returns the job's first step whose uses has the given prefix.
func (j codeqlJob) step(usesPrefix string) *codeqlStep {
	for i := range j.Steps {
		if strings.HasPrefix(j.Steps[i].Uses, usesPrefix) {
			return &j.Steps[i]
		}
	}
	return nil
}

// codeqlJobFor returns the name and job whose CodeQL init analyzes language.
func codeqlJobFor(wf codeqlWorkflow, language string) (string, codeqlJob, bool) {
	for name, job := range wf.Jobs {
		if init := job.step("github/codeql-action/init"); init != nil && init.With["languages"] == language {
			return name, job, true
		}
	}
	return "", codeqlJob{}, false
}

func TestCodeQLWorkflow_ActionsJob(t *testing.T) {
	wf := loadCodeQLWorkflow(t)
	name, job, ok := codeqlJobFor(wf, "actions")
	if !ok {
		t.Fatal("no job initializes CodeQL with languages: actions")
	}

	init := job.step("github/codeql-action/init")
	if got := init.With["build-mode"]; got != "none" {
		t.Errorf("%s: build-mode = %q, want none", name, got)
	}
	analyze := job.step("github/codeql-action/analyze")
	if analyze == nil {
		t.Fatalf("%s: no github/codeql-action/analyze step", name)
	}
	if got := analyze.With["category"]; got != "/language:actions" {
		t.Errorf("%s: category = %q, want /language:actions", name, got)
	}

	// Actions extraction needs no build: no Go toolchain, build or GOOS matrix.
	if job.Strategy != nil {
		t.Errorf("%s: has a strategy matrix %v, want none", name, job.Strategy.Matrix)
	}
	if _, set := job.Env["GOOS"]; set {
		t.Errorf("%s: sets GOOS, want no GOOS", name)
	}
	if job.step("actions/setup-go") != nil {
		t.Errorf("%s: sets up Go, want no Go setup", name)
	}
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "go build") {
			t.Errorf("%s: runs %q, want no Go build", name, s.Run)
		}
	}
}

func TestCodeQLWorkflow_GoJobPerGOOS(t *testing.T) {
	wf := loadCodeQLWorkflow(t)
	name, job, ok := codeqlJobFor(wf, "go")
	if !ok {
		t.Fatal("no job initializes CodeQL with languages: go")
	}

	if job.Strategy == nil || !reflect.DeepEqual(job.Strategy.Matrix["goos"], []string{"linux", "darwin", "windows"}) {
		t.Errorf("%s: GOOS matrix changed, want [linux darwin windows]", name)
	}
	if got := job.Env["GOOS"]; got != "${{ matrix.goos }}" {
		t.Errorf("%s: GOOS = %q, want ${{ matrix.goos }}", name, got)
	}
	analyze := job.step("github/codeql-action/analyze")
	if analyze == nil {
		t.Fatalf("%s: no github/codeql-action/analyze step", name)
	}
	if got := analyze.With["category"]; got != "/language:go/goos:${{ matrix.goos }}" {
		t.Errorf("%s: category = %q, want /language:go/goos:${{ matrix.goos }}", name, got)
	}
}

// Triggers, permissions and concurrency are workflow-level, so every job,
// the actions job included, runs under them.
func TestCodeQLWorkflow_WorkflowLevelSettings(t *testing.T) {
	wf := loadCodeQLWorkflow(t)

	for _, trigger := range []string{"push", "pull_request", "schedule"} {
		if _, ok := wf.On[trigger]; !ok {
			t.Errorf("on: missing %s trigger", trigger)
		}
	}
	wantPerms := map[string]string{"contents": "read", "security-events": "write"}
	if !reflect.DeepEqual(wf.Permissions, wantPerms) {
		t.Errorf("permissions = %v, want %v", wf.Permissions, wantPerms)
	}
	if got := wf.Concurrency["group"]; got != "${{ github.workflow }}-${{ github.ref }}" {
		t.Errorf("concurrency group = %q", got)
	}
	if wf.Concurrency["cancel-in-progress"] == "" {
		t.Error("concurrency: cancel-in-progress missing")
	}
}

// A job-level permissions or concurrency block replaces the workflow-level one
// for that job (#1084), so the actions job must set neither.
func TestCodeQLWorkflow_ActionsJobInheritsWorkflowLevelSettings(t *testing.T) {
	wf := loadCodeQLWorkflow(t)
	name, job, ok := codeqlJobFor(wf, "actions")
	if !ok {
		t.Fatal("no job initializes CodeQL with languages: actions")
	}
	if job.Permissions != nil {
		t.Errorf("%s: sets job-level permissions %v, want none so the workflow-level permissions apply", name, job.Permissions)
	}
	if job.Concurrency != nil {
		t.Errorf("%s: sets job-level concurrency %v, want none so the workflow-level concurrency applies", name, job.Concurrency)
	}
}

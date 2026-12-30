// @subject go.mod
// @subject .github/workflows/ci.yml
// @subject .github/workflows/codeql.yml
// @subject docs/development.md
// @subject Project/Constraints.md
//
// Contract test for the Go version (#1190): go.mod states the minimum, and every
// workflow and document that names a Go version agrees with it. setup-go runs
// with GOTOOLCHAIN=local, so a workflow left behind go.mod fails every Go job.
package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// readText returns the file's content with LF line endings.
func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// goModVersion returns the major.minor of go.mod's go directive.
func goModVersion(t *testing.T) string {
	t.Helper()
	match := regexp.MustCompile(`(?m)^go (\d+\.\d+)(?:\.\d+)?$`).FindStringSubmatch(readText(t, "go.mod"))
	if match == nil {
		t.Fatal("go.mod has no go directive")
	}
	return match[1]
}

// goVersionValues returns every value of a go-version key under node, leaving
// out expressions such as ${{ matrix.go-version }}, whose values are listed
// under a go-version key of their own.
func goVersionValues(node *yaml.Node) []string {
	var values []string
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value != "go-version" {
				continue
			}
			value := node.Content[i+1]
			items := []*yaml.Node{value}
			if value.Kind == yaml.SequenceNode {
				items = value.Content
			}
			for _, item := range items {
				if !strings.HasPrefix(item.Value, "${{") {
					values = append(values, item.Value)
				}
			}
		}
	}
	for _, child := range node.Content {
		values = append(values, goVersionValues(child)...)
	}
	return values
}

func TestGoVersion_WorkflowsSetUpTheVersionGoModRequires(t *testing.T) {
	want := goModVersion(t)
	paths, err := filepath.Glob(".github/workflows/*.y*ml")
	if err != nil {
		t.Fatalf("list workflows: %v", err)
	}

	found := 0
	for _, path := range paths {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(readText(t, path)), &doc); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, got := range goVersionValues(&doc) {
			found++
			if got != want {
				t.Errorf("%s sets up Go %s, go.mod requires %s", path, got, want)
			}
		}
	}
	if found == 0 {
		t.Error("no workflow names a go-version")
	}
}

func TestGoVersion_DocumentedMinimumsMatchGoMod(t *testing.T) {
	want := goModVersion(t)

	for path, pattern := range map[string]string{
		"docs/development.md":    `(?m)^- Go (\d+\.\d+) or later$`,
		"Project/Constraints.md": `(?m)^\| Go (\d+\.\d+)\+ \|`,
	} {
		match := regexp.MustCompile(pattern).FindStringSubmatch(readText(t, path))
		if match == nil {
			t.Errorf("%s states no minimum Go version matching %s", path, pattern)
		} else if match[1] != want {
			t.Errorf("%s states Go %s, go.mod requires %s", path, match[1], want)
		}
	}
}

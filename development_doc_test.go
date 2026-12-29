// @subject docs/development.md
//
// Contract test for the GitHub Actions workflow table in docs/development.md
// (#1083): the codeql.yml row describes both analyses codeql.yml runs, the
// per-GOOS Go analysis (#930) and the GitHub Actions workflow analysis (#1081).
package main

import (
	"os"
	"strings"
	"testing"
)

func TestDevelopmentDoc_CodeQLRowDescribesGoAndActionsAnalysis(t *testing.T) {
	data, err := os.ReadFile("docs/development.md")
	if err != nil {
		t.Fatalf("read docs/development.md: %v", err)
	}

	var row string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "| `codeql.yml` |") {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatal("docs/development.md has no workflow table row for `codeql.yml`")
	}

	for _, want := range []string{"Go code", "per `GOOS`", "GitHub Actions workflows", "/language:actions"} {
		if !strings.Contains(row, want) {
			t.Errorf("codeql.yml row does not mention %q (the Go analysis per GOOS and the Actions analysis under /language:actions):\n%s", want, row)
		}
	}
}

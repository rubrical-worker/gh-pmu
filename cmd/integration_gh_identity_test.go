package cmd

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// shellRunsGH matches a shell script that starts gh as a command: at the start
// of the script or after a pipe, list separator or subshell opener.
var shellRunsGH = regexp.MustCompile(`(^|[|;&(]\s*)gh\s`)

// TestIntegrationTests_StartGHThroughTestutil pins that no integration test in
// this package starts gh with a bare exec.Command, directly or through a shell.
// testutil.GHCommand exports TEST_GH_TOKEN to gh as GH_TOKEN, as the testutil
// helpers and SetupTestClient do; a bare exec.Command does not, so a test
// mixing the two would act as two GitHub identities when TEST_GH_TOKEN is set.
func TestIntegrationTests_StartGHThroughTestutil(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("cannot list the package's test files: %v", err)
	}

	fset := token.NewFileSet()
	scanned := 0
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("cannot read %s: %v", path, err)
		}
		file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
		if err != nil {
			t.Fatalf("cannot parse %s: %v", path, err)
		}
		if !hasIntegrationTag(file) {
			continue
		}
		scanned++

		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isExecCommand(call) {
				return true
			}
			args := call.Args
			if isSelector(call.Fun, "exec", "CommandContext") && len(args) > 0 {
				args = args[1:]
			}
			if len(args) == 0 {
				return true
			}
			name, ok := stringLit(args[0])
			if !ok {
				return true
			}
			switch {
			case name == "gh":
				t.Errorf("%s: starts gh with a bare exec.Command, which does not receive TEST_GH_TOKEN as GH_TOKEN; use testutil.GHCommand", fset.Position(call.Pos()))
			case name == "sh" || name == "bash":
				ast.Inspect(call, func(m ast.Node) bool {
					if s, ok := stringLit(m); ok && shellRunsGH.MatchString(s) {
						t.Errorf("%s: starts gh through %s with a bare exec.Command, which does not receive TEST_GH_TOKEN as GH_TOKEN; use testutil.GHCommand", fset.Position(call.Pos()), name)
						return false
					}
					return true
				})
			}
			return true
		})
	}

	// The package has integration-tagged tests, so a scan that found none
	// scanned nothing. This file is untagged so the default go test gate runs it.
	if scanned == 0 {
		t.Fatal("found no integration-tagged test file to scan; the scan is not looking at this package")
	}
}

// hasIntegrationTag reports whether the file's //go:build line requires the
// integration tag.
func hasIntegrationTag(file *ast.File) bool {
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, c := range group.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				continue
			}
			return expr.Eval(func(tag string) bool { return tag == "integration" }) &&
				!expr.Eval(func(string) bool { return false })
		}
	}
	return false
}

func isExecCommand(call *ast.CallExpr) bool {
	return isSelector(call.Fun, "exec", "Command") || isSelector(call.Fun, "exec", "CommandContext")
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func stringLit(n ast.Node) (string, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(s), true
}

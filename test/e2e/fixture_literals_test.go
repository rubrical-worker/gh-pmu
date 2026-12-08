package e2e

// This file carries no build tag, unlike the rest of test/e2e: it reads the
// package's source and calls no GitHub API, so `go test ./...` runs it and
// keeps fixture_test.go's rule enforced without the e2e tag (#1049).

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// fixtureLiteralsFile is the one file allowed to hold owner, repository and
// template-project literals.
const fixtureLiteralsFile = "fixture_test.go"

// fixtureLiteralSet is what fixture_test.go declares: the owner, repository
// and template-project title strings, and the template-project numbers.
type fixtureLiteralSet struct {
	texts   []string
	numbers map[string]bool
}

// readFixtureLiterals collects the Owner, Repo and ProjectName strings and
// the TemplateProject numbers of every Fixture composite literal in src.
func readFixtureLiterals(src []byte) (fixtureLiteralSet, error) {
	file, err := parser.ParseFile(token.NewFileSet(), fixtureLiteralsFile, src, 0)
	if err != nil {
		return fixtureLiteralSet{}, err
	}
	set := fixtureLiteralSet{numbers: map[string]bool{}}
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if ident, ok := lit.Type.(*ast.Ident); !ok || ident.Name != "Fixture" {
			return true
		}
		for _, elt := range lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			value, ok := kv.Value.(*ast.BasicLit)
			if !ok {
				continue
			}
			switch key.Name {
			case "Owner", "Repo", "ProjectName":
				text, err := strconv.Unquote(value.Value)
				if err == nil && text != "" {
					set.texts = append(set.texts, text)
				}
			case "TemplateProject":
				if value.Value != "0" {
					set.numbers[value.Value] = true
				}
			}
		}
		return true
	})
	if len(set.texts) == 0 {
		return set, fmt.Errorf("%s: no Fixture Owner, Repo or ProjectName literal found", fixtureLiteralsFile)
	}
	return set, nil
}

// findFixtureLiterals reports each place in src that repeats a fixture
// literal: a string literal or comment containing an owner, repository or
// template-project title, or an integer literal equal to a template-project
// number. Import paths are not fixture literals: the module path names the
// owning organization.
func findFixtureLiterals(name string, src []byte, set fixtureLiteralSet) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	imports := map[*ast.BasicLit]bool{}
	for _, spec := range file.Imports {
		imports[spec.Path] = true
	}
	var found []string
	report := func(pos token.Pos, what, literal string) {
		found = append(found, fmt.Sprintf("%s: %s carries fixture literal %q", fset.Position(pos), what, literal))
	}
	containsText := func(pos token.Pos, what, text string) {
		for _, literal := range set.texts {
			if strings.Contains(text, literal) {
				report(pos, what, literal)
			}
		}
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			containsText(comment.Pos(), "comment", comment.Text)
		}
	}
	// stack holds the path from the file to the node being visited, so an
	// integer literal can be judged by the statement it sits in.
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		lit, ok := n.(*ast.BasicLit)
		if !ok || imports[lit] {
			return true
		}
		switch lit.Kind {
		case token.STRING:
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				text = lit.Value
			}
			containsText(lit.Pos(), "string literal", text)
		case token.INT:
			// Compare by value, so 0x29 and 41 are the same number.
			value, err := strconv.ParseInt(strings.ReplaceAll(lit.Value, "_", ""), 0, 64)
			if err != nil {
				return true
			}
			number := strconv.FormatInt(value, 10)
			if set.numbers[number] && namesProjectNumber(integerContext(stack)) {
				report(lit.Pos(), "integer literal", number)
			}
		}
		return true
	})
	return found, nil
}

// integerContext returns the part of the statement an integer literal (the
// last node of stack) is judged by: the whole declaration or assignment it
// initializes, or else the expression directly under its innermost
// statement — an if condition, not the if body.
func integerContext(stack []ast.Node) ast.Node {
	for i := len(stack) - 2; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.ValueSpec, *ast.AssignStmt:
			return stack[i]
		case ast.Stmt:
			return stack[i+1]
		}
	}
	return stack[len(stack)-1]
}

// namesProjectNumber reports whether node names a project, number or
// template identifier: a value equal to a template-project number is that
// fixture literal only there, never as a buffer size or a loop bound.
func namesProjectNumber(node ast.Node) bool {
	named := false
	ast.Inspect(node, func(n ast.Node) bool {
		ident, ok := n.(*ast.Ident)
		if !ok {
			return !named
		}
		lower := strings.ToLower(ident.Name)
		for _, word := range []string{"project", "number", "template"} {
			if strings.Contains(lower, word) {
				named = true
			}
		}
		return !named
	})
	return named
}

func TestFixtureLiterals_AppearOnlyInFixtureFile(t *testing.T) {
	fixtureSrc, err := os.ReadFile(fixtureLiteralsFile)
	if err != nil {
		t.Fatalf("read %s: %v", fixtureLiteralsFile, err)
	}
	set, err := readFixtureLiterals(fixtureSrc)
	if err != nil {
		t.Fatalf("read fixture literals: %v", err)
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list test/e2e: %v", err)
	}
	sort.Strings(files)
	for _, name := range files {
		if name == fixtureLiteralsFile {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		found, err := findFixtureLiterals(name, src, set)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, f := range found {
			t.Errorf("%s; %s is the only place owner, repository and template-project literals may appear in test/e2e — read them from the Fixture instead", f, fixtureLiteralsFile)
		}
	}
}

func TestFindFixtureLiterals_ReportsEachKindAndSkipsImports(t *testing.T) {
	set := fixtureLiteralSet{texts: []string{"some-owner", "Some-Template"}, numbers: map[string]bool{"57": true}}
	src := []byte(`package e2e

import "example.com/some-owner/module"

// listed with --owner some-owner
var a = "https://github.com/users/some-owner/projects/1"
var b = ` + "`" + `{"title":"Some-Template"}` + "`" + `
var c = 57
var d = make([]byte, 57)
var projectNumber = 57
var numbers = []int{0x39}
func f(numbers []int, buf []byte) bool { if numbers[0] != 57 { return len(buf) > 57 }; return false }
var e = "unrelated"
`)

	found, err := findFixtureLiterals("sample.go", src, set)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// An integer equal to a template number is a fixture literal only where its
	// statement names a project, number or template (#1049 review): c, d and
	// len(buf) > 57 are unrelated uses of the same value. 0x39 is 57 written in hex.
	want := []string{
		`sample.go:5:1: comment carries fixture literal "some-owner"`,
		`sample.go:6:9: string literal carries fixture literal "some-owner"`,
		`sample.go:7:9: string literal carries fixture literal "Some-Template"`,
		`sample.go:10:21: integer literal carries fixture literal "57"`,
		`sample.go:11:21: integer literal carries fixture literal "57"`,
		`sample.go:12:59: integer literal carries fixture literal "57"`,
	}
	if strings.Join(found, "\n") != strings.Join(want, "\n") {
		t.Errorf("want:\n%s\ngot:\n%s", strings.Join(want, "\n"), strings.Join(found, "\n"))
	}
}

func TestReadFixtureLiterals_ReadsEveryFixture(t *testing.T) {
	src := []byte(`package e2e

var x = Fixture{Name: "x", Owner: "own", Repo: "own/repo", TemplateProject: 7, ProjectName: "Title"}
var y = Fixture{Name: "y", Owner: "org", Repo: "org/r", TemplateProject: 0, ProjectName: "T2"}
`)

	set, err := readFixtureLiterals(src)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got, want := strings.Join(set.texts, ","), "own,own/repo,Title,org,org/r,T2"; got != want {
		t.Errorf("texts: want %s, got %s", want, got)
	}
	if len(set.numbers) != 1 || !set.numbers["7"] {
		t.Errorf("numbers: want only 7 (0 means not yet created), got %v", set.numbers)
	}
}

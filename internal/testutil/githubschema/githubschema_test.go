package githubschema

import (
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
)

// GitHub deprecates fields, such as Project.id, whose interface field it keeps,
// and gqlparser refuses a schema that does. Only that deprecation is set aside.
func TestLoad_DropsOnlyDeprecationsTheInterfaceDoesNotShare(t *testing.T) {
	schema, err := Load(&ast.Source{Name: "test", Input: `
		type Query { project: Project }
		interface Node { id: ID! old: ID @deprecated }
		type Project implements Node {
			id: ID! @deprecated
			old: ID @deprecated
			creator: ID @deprecated
		}
	`})
	if err != nil {
		t.Fatalf("schema with a deprecated implementation of a live interface field: %v", err)
	}

	for field, want := range map[string]bool{"id": false, "old": true, "creator": true} {
		got := schema.Types["Project"].Fields.ForName(field).Directives.ForName("deprecated") != nil
		if got != want {
			t.Errorf("Project.%s deprecated = %v, want %v", field, got, want)
		}
	}
}

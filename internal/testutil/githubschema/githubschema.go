// Package githubschema loads GitHub's published GraphQL schema, for the tests
// that check a document against the vendored copy of it.
package githubschema

import (
	"slices"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
)

// Load parses and validates GitHub's published schema.
func Load(src *ast.Source) (*ast.Schema, error) {
	doc, err := parser.ParseSchemas(validator.Prelude, src)
	if err != nil {
		return nil, err
	}
	dropUnsharedDeprecations(doc)
	return validator.ValidateSchemaDocument(doc)
}

// dropUnsharedDeprecations removes @deprecated from each field that implements
// an interface field which is not deprecated. The vendored file is a verbatim
// copy, so the adjustment is made to the parsed document.
func dropUnsharedDeprecations(doc *ast.SchemaDocument) {
	for _, def := range doc.Definitions {
		for _, name := range def.Interfaces {
			iface := doc.Definitions.ForName(name)
			if iface == nil {
				continue // validation reports the unknown interface
			}
			for _, required := range iface.Fields {
				field := def.Fields.ForName(required.Name)
				if field == nil || required.Directives.ForName("deprecated") != nil {
					continue
				}
				field.Directives = slices.DeleteFunc(field.Directives, func(d *ast.Directive) bool {
					return d.Name == "deprecated"
				})
			}
		}
	}
}

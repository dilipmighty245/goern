//go:build cgo

package javascript

import (
	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// importStatement keeps an import as UNKNOWN nodes tagged with the parser type, one
// for every binding as the Python frontend does (jssrc2cpg turns an import into a
// require call). The UNKNOWN has the local name as its name, the module as its full
// name and the imported name as its value; every binding is also a LOCAL.
func (creator *creator) importStatement(node *ts.Node, parent graph.Handle) {
	module := stripQuotes(creator.text(field(node, "source")))
	type binding struct {
		native          *ts.Node
		local, imported string
	}
	var bindings []binding
	for _, child := range named(node) {
		if child.Kind() != "import_clause" {
			continue
		}
		for _, part := range named(child) {
			switch part.Kind() {
			case "identifier":
				bindings = append(bindings, binding{part, creator.text(part), "default"})
			case "namespace_import":
				for _, identifier := range named(part) {
					bindings = append(bindings, binding{part, creator.text(identifier), "*"})
				}
			case "named_imports":
				for _, specifier := range named(part) {
					imported := creator.text(field(specifier, "name"))
					local := imported
					if alias := field(specifier, "alias"); alias != nil {
						local = creator.text(alias)
					}
					bindings = append(bindings, binding{specifier, local, imported})
				}
			}
		}
	}
	if len(bindings) == 0 {
		bindings = []binding{{node, "", ""}}
	}
	for _, item := range bindings {
		handle := creator.add(schema.Unknown, item.native, parent, creator.code(node))
		creator.string(handle, schema.Name, item.local)
		creator.string(handle, schema.FullName, module)
		creator.string(handle, schema.Value, item.imported)
		creator.string(handle, schema.ParserTypeName, node.Kind())
		if item.local != "" {
			local := creator.local(item.native, creator.currentBlock(), item.local, anyType)
			creator.string(local, schema.ParserTypeName, "import_binding")
		}
	}
}

// exportStatement keeps an export as an UNKNOWN node tagged with the parser type. The
// declaration or value it exports is lowered below it, and so are the local names of
// an export clause.
func (creator *creator) exportStatement(node *ts.Node, parent graph.Handle) {
	handle := creator.add(schema.Unknown, node, parent, creator.code(node))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	source := field(node, "source")
	creator.string(handle, schema.FullName, stripQuotes(creator.text(source)))
	if declaration := field(node, "declaration"); declaration != nil {
		creator.statement(declaration, handle)
	}
	if value := field(node, "value"); value != nil {
		creator.expression(value, handle)
	}
	for _, child := range named(node) {
		if child.Kind() != "export_clause" || source != nil {
			continue
		}
		for _, specifier := range named(child) {
			if name := field(specifier, "name"); name != nil && name.Kind() == "identifier" {
				creator.identifier(name, handle, creator.text(name))
			}
		}
	}
}

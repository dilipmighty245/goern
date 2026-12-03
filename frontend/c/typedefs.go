//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// typedef lowers a type_definition the way c2cpg does: one TYPE_DECL per declared name, carrying the type it
// stands for in AliasTypeFullName. A composite type with a body keeps its own TYPE_DECL, which is named after the
// first declarator when the composite has no name of its own (`typedef struct { int m; } t;` is one TYPE_DECL `t`
// with the members) and is otherwise told the name of that declarator (`typedef struct foo {..} abc;` makes `foo`
// an alias of `abc` and `abc` an alias of `foo`).
func (creator *creator) typedef(node *ts.Node, parent graph.Handle) {
	specifier := field(node, "type")
	declarators := typedefDeclarators(node)
	base := creator.typedefBase(specifier)
	skipped := -1
	if specifier != nil && field(specifier, "body") != nil && isCompositeSpecifier(specifier.Kind()) {
		first := ""
		if len(declarators) > 0 {
			if identifier, pointers, simple := typedefShape(declarators[0]); identifier != nil && simple && pointers == 0 {
				first = creator.text(identifier)
			}
		}
		named := field(specifier, "name") != nil
		anonymous := ""
		if !named {
			anonymous = first
		}
		if handle, fullName := creator.typeSpecifierAs(specifier, parent, anonymous); handle != 0 {
			base = fullName
			switch {
			case !named:
				skipped = 0
			case first != "" && first != fullName:
				creator.string(handle, schema.AliasTypeFullName, first)
			}
		}
	}
	for i, declarator := range declarators {
		identifier, pointers, simple := typedefShape(declarator)
		if identifier == nil {
			continue
		}
		name := creator.text(identifier)
		if i == skipped {
			continue
		}
		alias := ""
		if simple && base != "" {
			alias = base
			if resolved, ok := creator.typedefs[base]; ok {
				alias = resolved
			}
			alias += strings.Repeat("*", pointers)
		}
		fullName := name
		if creator.cpp {
			fullName = joinName(append(append([]string(nil), creator.qualifier...), name)...)
		}
		handle := creator.add(schema.TypeDecl, declarator, parent, nil, creator.text(node))
		creator.string(handle, schema.Name, name)
		creator.string(handle, schema.FullName, fullName)
		creator.string(handle, schema.ParserTypeName, node.Kind())
		if alias == "" {
			continue
		}
		creator.string(handle, schema.AliasTypeFullName, alias)
		if creator.typedefs == nil {
			creator.typedefs = make(map[string]string)
		}
		creator.typedefs[name] = alias
	}
}

// typedefBase is the name of the type a typedef specifier denotes, without qualifiers and without the
// struct, union or enum keyword. It is empty for an anonymous composite.
func (creator *creator) typedefBase(specifier *ts.Node) string {
	if specifier == nil {
		return ""
	}
	var text string
	if isCompositeSpecifier(specifier.Kind()) {
		text = creator.text(field(specifier, "name"))
	} else {
		text = creator.text(specifier)
	}
	text = normalizeSpace(text)
	if creator.cpp {
		text = joinName(scopeParts(text)...)
	}
	return text
}

func isCompositeSpecifier(kind string) bool {
	switch kind {
	case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		return true
	}
	return false
}

// typedefDeclarators lists the declared names of a type_definition, in source order.
func typedefDeclarators(node *ts.Node) []*ts.Node {
	var declarators []*ts.Node
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if node.FieldNameForNamedChild(uint32(i)) == "declarator" {
			declarators = append(declarators, node.NamedChild(i))
		}
	}
	return declarators
}

// typedefShape finds the identifier a typedef declarator declares, the number of pointer levels around it, and
// whether the declarator is only a name with pointers: arrays, function types, references and parentheses are
// not, and c2cpg spells their alias in ways this frontend does not reproduce.
func typedefShape(declarator *ts.Node) (identifier *ts.Node, pointers int, simple bool) {
	simple = true
	for node := declarator; node != nil; {
		switch node.Kind() {
		case "type_identifier", "identifier":
			return node, pointers, simple
		case "pointer_type_declarator", "pointer_declarator":
			pointers++
		case "attributed_type_declarator", "attributed_declarator":
		default:
			simple = false
		}
		if next := field(node, "declarator"); next != nil {
			node = next
		} else if node.NamedChildCount() > 0 {
			node = node.NamedChild(0)
		} else {
			return nil, 0, false
		}
	}
	return nil, 0, false
}

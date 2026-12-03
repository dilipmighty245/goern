//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// typedef lowers a type_definition the way c2cpg does (checked against Joern v4.0.690, see
// docs/c-typedef-typedecl-spec.md): one TYPE_DECL per declared name, carrying the type it stands for in
// AliasTypeFullName. A composite type with a body keeps its own TYPE_DECL and is told the name of the first
// declarator (`typedef struct foo {..} abc;` makes `foo` an alias of `abc` and `abc` an alias of `foo`). A composite
// without a name takes the name of the first declarator and adds no typedef TYPE_DECL at all
// (`typedef struct { int m; } t, *p;` is one TYPE_DECL `t` with the members). A function type adds none either.
func (creator *creator) typedef(node *ts.Node, parent graph.Handle) {
	specifier := field(node, "type")
	declarators := typedefDeclarators(node)
	first := ""
	if len(declarators) > 0 {
		if shape := creator.typedefShapeOf(declarators[0]); shape.identifier != nil {
			first = creator.text(shape.identifier)
		}
	}
	base := creator.typedefBase(node, specifier)
	if specifier != nil && isCompositeSpecifier(specifier.Kind()) {
		named := field(specifier, "name") != nil
		if field(specifier, "body") != nil {
			anonymous := ""
			if !named {
				anonymous = first
			}
			if handle, fullName := creator.typeSpecifierAs(specifier, parent, anonymous); handle != 0 {
				base = fullName
				if !named {
					return
				}
				if first != "" && first != fullName {
					creator.string(handle, schema.AliasTypeFullName, first)
				}
			}
		} else if name := creator.text(field(specifier, "name")); named && (first == "" || first == name) {
			creator.elaborated(specifier, parent)
		}
	}
	for _, declarator := range declarators {
		shape := creator.typedefShapeOf(declarator)
		if shape.identifier == nil || shape.function {
			continue
		}
		name := creator.text(shape.identifier)
		alias := ""
		if !shape.other && base != "" && (shape.pointers == 0 || len(shape.arrays) == 0) {
			alias = base
			if resolved, ok := creator.typedefs[base]; ok {
				alias = resolved
			}
			alias += strings.Repeat("*", shape.pointers) + strings.Join(shape.arrays, "")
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

// declarationSpecifier lowers the struct, union, enum or class a file-level declaration is written with. A
// composite with a body is told the name of the declaration's first declarator, whatever it declares (c2cpg does
// the same for `struct point { int x; } origin;`). One without a body is a forward declaration, and gets a TYPE_DECL
// only when nothing else names it: no declarator (`struct fwd;`) or a declarator of the same name.
func (creator *creator) declarationSpecifier(node, specifier *ts.Node, parent graph.Handle) {
	declarators := typedefDeclarators(node)
	first := ""
	if len(declarators) > 0 {
		first = creator.text(declaratorName(declarators[0]))
	}
	if field(specifier, "body") != nil {
		if handle, fullName := creator.typeSpecifierAs(specifier, parent, ""); handle != 0 && first != "" && first != fullName {
			creator.string(handle, schema.AliasTypeFullName, first)
		}
		return
	}
	if name := creator.text(field(specifier, "name")); name != "" && (first == "" || first == name) {
		creator.elaborated(specifier, parent)
	}
}

// elaborated lowers a struct, union or enum named without a body to a TYPE_DECL without members.
func (creator *creator) elaborated(specifier *ts.Node, parent graph.Handle) graph.Handle {
	name := creator.text(field(specifier, "name"))
	if creator.cpp {
		name = stripTemplateTags(name)
	}
	if name == "" {
		return 0
	}
	fullName := name
	if creator.cpp {
		parts := scopeParts(name)
		name = parts[len(parts)-1]
		fullName = joinName(append(append([]string(nil), creator.qualifier...), parts...)...)
	}
	handle := creator.add(schema.TypeDecl, specifier, parent, nil, creator.text(specifier))
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, fullName)
	creator.string(handle, schema.ParserTypeName, specifier.Kind())
	return handle
}

// typedefBase is the name of the type a typedef specifier denotes, as c2cpg spells it: no `const`, no struct,
// union or enum keyword, builtin types in their canonical form (`unsigned` is `unsigned int`, `long int` is `long`)
// and `volatile` kept in front of them. It is empty for an anonymous composite.
func (creator *creator) typedefBase(node, specifier *ts.Node) string {
	if specifier == nil {
		return ""
	}
	if isCompositeSpecifier(specifier.Kind()) {
		text := normalizeSpace(creator.text(field(specifier, "name")))
		if creator.cpp {
			text = joinName(scopeParts(text)...)
		}
		return text
	}
	text := normalizeSpace(creator.text(specifier))
	if basic, ok := basicTypeName(text, creator.cpp); ok {
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() == "type_qualifier" && creator.text(child) == "volatile" {
				return "volatile " + basic
			}
		}
		return basic
	}
	if creator.cpp {
		text = joinName(scopeParts(text)...)
	}
	return text
}

// basicTypeName is c2cpg's name for a run of builtin type keywords, or false when the text is anything else.
func basicTypeName(text string, cpp bool) (string, bool) {
	var unsigned, signed, complex, imaginary bool
	longs, base := 0, ""
	for _, word := range strings.Fields(text) {
		switch word {
		case "unsigned":
			unsigned = true
		case "signed":
			signed = true
		case "short":
			base = "short"
		case "long":
			longs++
		case "_Complex":
			complex = true
		case "_Imaginary":
			imaginary = true
		case "char", "wchar_t", "char8_t", "char16_t", "char32_t", "__int128", "void", "float", "double":
			base = word
		case "int":
			if base == "" {
				base = "int"
			}
		case "bool", "_Bool":
			base = "_Bool"
			if cpp {
				base = "bool"
			}
		default:
			return "", false
		}
	}
	switch {
	case base == "double" && longs > 0:
		base = "long double"
	case base == "" || base == "int":
		switch {
		case longs >= 2:
			base = "long long"
		case longs == 1:
			base = "long"
		default:
			base = "int"
		}
	case base == "short":
	case longs > 0:
		return "", false
	}
	switch {
	case unsigned:
		base = "unsigned " + base
	case signed && base == "char":
		base = "signed char"
	}
	switch {
	case complex:
		base += " _Complex"
	case imaginary:
		base += " _Imaginary"
	}
	return base, true
}

func isCompositeSpecifier(kind string) bool {
	switch kind {
	case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		return true
	}
	return false
}

// typedefDeclarators lists the declarators of a type_definition or declaration, in source order.
func typedefDeclarators(node *ts.Node) []*ts.Node {
	var declarators []*ts.Node
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if node.FieldNameForNamedChild(uint32(i)) == "declarator" {
			declarators = append(declarators, node.NamedChild(i))
		}
	}
	return declarators
}

// shape is what a typedef declarator wraps around the name it declares.
type shape struct {
	identifier *ts.Node
	// pointers counts the pointer levels and arrays lists the dimensions as written, `[4]`.
	pointers int
	arrays   []string
	// function is a function type or a pointer to one, which c2cpg gives no TYPE_DECL.
	function bool
	// other is anything else (parentheses, references): the TYPE_DECL has no alias.
	other bool
}

func (creator *creator) typedefShapeOf(declarator *ts.Node) shape {
	var result shape
	var dimensions []string
	for node := declarator; node != nil; {
		switch node.Kind() {
		case "type_identifier", "identifier":
			result.identifier = node
			for i := len(dimensions) - 1; i >= 0; i-- {
				result.arrays = append(result.arrays, dimensions[i])
			}
			return result
		case "pointer_type_declarator", "pointer_declarator":
			result.pointers++
		case "array_type_declarator", "array_declarator":
			dimension := "[]"
			if size := field(node, "size"); size != nil {
				dimension = "[" + normalizeSpace(creator.text(size)) + "]"
			}
			dimensions = append(dimensions, dimension)
		case "function_type_declarator", "function_declarator":
			result.function = true
		case "attributed_type_declarator", "attributed_declarator":
		default:
			result.other = true
		}
		if next := field(node, "declarator"); next != nil {
			node = next
		} else if node.NamedChildCount() > 0 {
			node = node.NamedChild(0)
		} else {
			return shape{other: true}
		}
	}
	return shape{other: true}
}

// aliasDeclaration lowers C++ `using X = T;` like a typedef of a single name: a TYPE_DECL whose alias is the type.
func (creator *creator) aliasDeclaration(node *ts.Node, parent graph.Handle) {
	name := creator.text(field(node, "name"))
	if name == "" {
		return
	}
	alias := ""
	if descriptor := field(node, "type"); descriptor != nil {
		alias = creator.descriptorAlias(descriptor)
	}
	handle := creator.add(schema.TypeDecl, node, parent, nil, creator.text(node))
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, joinName(append(append([]string(nil), creator.qualifier...), name)...))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	if alias == "" {
		return
	}
	creator.string(handle, schema.AliasTypeFullName, alias)
	if creator.typedefs == nil {
		creator.typedefs = make(map[string]string)
	}
	creator.typedefs[name] = alias
}

// descriptorAlias spells the type of a type_descriptor: its base, resolved through earlier typedefs, and one `*`
// per pointer level. A reference, array or function declarator gives no alias.
func (creator *creator) descriptorAlias(descriptor *ts.Node) string {
	base := creator.typedefBase(descriptor, field(descriptor, "type"))
	if base == "" {
		return ""
	}
	pointers := 0
	for declarator := field(descriptor, "declarator"); declarator != nil; declarator = field(declarator, "declarator") {
		if declarator.Kind() != "abstract_pointer_declarator" {
			return ""
		}
		pointers++
	}
	if resolved, ok := creator.typedefs[base]; ok {
		base = resolved
	}
	return base + strings.Repeat("*", pointers)
}

// friendDeclaration lowers `friend Bar;` in a class body to a member TYPE_DECL `Class.Bar` that aliases Bar, as
// c2cpg does for a plain type name. `friend class Bar;` and friend functions are not lowered.
func (creator *creator) friendDeclaration(node *ts.Node, parent graph.Handle) {
	if node.NamedChildCount() != 1 || node.NamedChild(0).Kind() != "type_identifier" {
		return
	}
	name := creator.text(node.NamedChild(0))
	if strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(creator.text(node)), "friend")), ";")) != name {
		return
	}
	handle := creator.add(schema.TypeDecl, node, parent, nil, name)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, joinName(append(append([]string(nil), creator.qualifier...), name)...))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	creator.string(handle, schema.AliasTypeFullName, name)
}

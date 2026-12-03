//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// classInfo is what the prepass learns about a class declared in the file: its
// bases and, for each member function, whether it is static (a static member has
// no implicit this).
type classInfo struct {
	bases   []string
	methods map[string]bool
}

// symbols are the namespaces and classes a C++ file declares, by qualified name.
// c2cpg asks CDT's bindings which scope a qualified function name belongs to; the
// syntax tree alone cannot, so a qualifier that is not a namespace of this file
// is taken to be a class (the class is usually declared in a header).
type symbols struct {
	namespaces map[string]bool
	classes    map[string]*classInfo
}

func joinName(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, ".")
}

// stripTemplateTags removes every balanced <...> from a name, as c2cpg's
// stripTemplateTags does, so that Box<int>::get and Box::get name one scope.
func stripTemplateTags(text string) string {
	if !strings.Contains(text, "<") {
		return strings.TrimSpace(text)
	}
	var out strings.Builder
	depth := 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '<':
			depth++
		case c == '>' && depth > 0:
			depth--
		case depth == 0:
			out.WriteByte(c)
		}
	}
	return strings.TrimSpace(out.String())
}

// scopeParts splits "ns::A<int>::B" into [ns A B].
func scopeParts(text string) []string {
	var parts []string
	for _, part := range strings.Split(stripTemplateTags(text), "::") {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func normalizeSpace(text string) string { return strings.Join(strings.Fields(text), " ") }

// collect fills symbols from the declarations of a translation unit.
func (creator *creator) collect(node *ts.Node, qualifier []string) {
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "namespace_definition":
			name := creator.namespaceName(child)
			inner := append(append([]string(nil), qualifier...), name...)
			creator.symbols.namespaces[joinName(inner...)] = true
			if body := field(child, "body"); body != nil {
				creator.collect(body, inner)
			}
		case "template_declaration", "linkage_specification", "declaration_list", "preproc_ifdef", "preproc_if",
			"preproc_else", "preproc_elif", "preproc_elifdef", "declaration", "type_definition":
			creator.collect(child, qualifier)
		case "class_specifier", "struct_specifier", "union_specifier":
			creator.collectClass(child, qualifier)
		}
	}
}

func (creator *creator) collectClass(node *ts.Node, qualifier []string) {
	name := stripTemplateTags(creator.text(field(node, "name")))
	body := field(node, "body")
	if name == "" || body == nil {
		return
	}
	full := append(append([]string(nil), qualifier...), scopeParts(name)...)
	info := &classInfo{methods: make(map[string]bool)}
	creator.symbols.classes[joinName(full...)] = info
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if clause := node.NamedChild(i); clause.Kind() == "base_class_clause" {
			for j := uint(0); j < clause.NamedChildCount(); j++ {
				if base := clause.NamedChild(j); base.Kind() != "access_specifier" && base.Kind() != "virtual" {
					info.bases = append(info.bases, joinName(scopeParts(creator.text(base))...))
				}
			}
		}
	}
	var walk func(*ts.Node)
	walk = func(members *ts.Node) {
		for i := uint(0); i < members.NamedChildCount(); i++ {
			member := members.NamedChild(i)
			switch member.Kind() {
			case "function_definition", "field_declaration", "declaration":
				if function := functionDeclarator(field(member, "declarator")); function != nil {
					_, method := splitName(creator, field(function, "declarator"))
					info.methods[method] = info.methods[method] || creator.isStatic(member)
				}
			case "template_declaration", "friend_declaration":
				walk(member)
			case "class_specifier", "struct_specifier", "union_specifier":
				creator.collectClass(member, full)
			}
		}
	}
	walk(body)
}

func (creator *creator) isStatic(node *ts.Node) bool {
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if child := node.NamedChild(i); child.Kind() == "storage_class_specifier" && creator.text(child) == "static" {
			return true
		}
	}
	return false
}

// namespaceName is the parts of a namespace definition's name; "namespace a::b"
// declares two nested scopes, an anonymous namespace has the name <anonymous>.
func (creator *creator) namespaceName(node *ts.Node) []string {
	if name := field(node, "name"); name != nil {
		return scopeParts(creator.text(name))
	}
	return []string{"<anonymous>"}
}

// functionDeclarator finds the function_declarator of a declarator chain, which
// pointer, reference and parenthesized declarators may wrap.
func functionDeclarator(node *ts.Node) *ts.Node {
	for node != nil {
		switch node.Kind() {
		case "function_declarator":
			return node
		case "pointer_declarator", "reference_declarator", "parenthesized_declarator", "attributed_declarator", "init_declarator":
			if next := field(node, "declarator"); next != nil {
				node = next
			} else if node.NamedChildCount() > 0 {
				node = node.NamedChild(0)
			} else {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}

// splitName separates a declared function's written scope from its name:
// "A::twice" is ([A], twice), "~A" is (nil, ~A), "operator+" keeps its spelling.
func splitName(creator *creator, node *ts.Node) (scope []string, name string) {
	if node == nil {
		return nil, ""
	}
	switch node.Kind() {
	case "qualified_identifier":
		scope = scopeParts(creator.text(field(node, "scope")))
		inner, name := splitName(creator, field(node, "name"))
		return append(scope, inner...), name
	case "template_function", "template_method":
		return splitName(creator, field(node, "name"))
	case "destructor_name":
		return nil, "~" + stripTemplateTags(creator.text(node.NamedChild(0)))
	case "operator_name", "operator_cast":
		return nil, normalizeSpace(creator.text(node))
	}
	return nil, stripTemplateTags(creator.text(node))
}

// owner is the class a function definition belongs to, as a dotted name, or "".
// A definition inside a class belongs to that class; "A::m" outside it belongs to
// A unless A is a namespace.
func (creator *creator) owner(written []string, name string) string {
	if len(written) == 0 {
		return creator.class
	}
	candidates := [][]string{append(append([]string(nil), creator.qualifier...), written...), written}
	for _, parts := range candidates {
		full := joinName(parts...)
		if creator.symbols.classes[full] != nil {
			return full
		}
	}
	for _, parts := range candidates {
		if creator.symbols.namespaces[joinName(parts...)] {
			return ""
		}
	}
	return joinName(written...)
}

// isStaticMember reports whether the class declares name as a static function.
func (creator *creator) isStaticMember(class, name string) bool {
	info := creator.symbols.classes[class]
	return info != nil && info.methods[name]
}

//go:build cgo

package javascript

import (
	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// declaredType is the type full name of a type annotation as jssrc2cpg writes it: the
// ECMAScript names of the primitives string, number and boolean, the name of a named
// type, and ANY for anything else (unions, arrays, functions, literals) and for a
// missing annotation.
func (creator *creator) declaredType(annotation *ts.Node) string {
	if annotation == nil {
		return anyType
	}
	if annotation.Kind() == "type_annotation" {
		if annotation = first(named(annotation)); annotation == nil {
			return anyType
		}
	}
	switch annotation.Kind() {
	case "predefined_type":
		switch creator.text(annotation) {
		case "string":
			return "__ecma.String"
		case "number":
			return "__ecma.Number"
		case "boolean":
			return "__ecma.Boolean"
		}
	case "type_identifier", "nested_type_identifier":
		return creator.text(annotation)
	case "generic_type":
		return creator.text(field(annotation, "name"))
	}
	return anyType
}

// isTypeDeclaration is a construct that only declares types, or a function without a body.
func isTypeOnly(node *ts.Node) bool {
	switch node.Kind() {
	case "function_signature", "type_alias_declaration":
		return true
	}
	return false
}

// typeDeclaration lowers an interface, an enum or a type alias to a TYPE_DECL with a MEMBER
// for each property, method signature or enum constant, like jssrc2cpg.
func (creator *creator) typeDeclaration(node *ts.Node, parent graph.Handle) {
	name := creator.text(field(node, "name"))
	outer := creator.top()
	typeDecl := creator.add(schema.TypeDecl, node, outer.handle, name)
	creator.string(typeDecl, schema.Name, name)
	creator.string(typeDecl, schema.FullName, creator.filename+":"+creator.scopePath()+":"+name)
	creator.string(typeDecl, schema.ASTParentType, outer.kind.String())
	creator.string(typeDecl, schema.ASTParentFullName, outer.fullName)
	creator.string(typeDecl, schema.ParserTypeName, node.Kind())
	if node.Kind() == "type_alias_declaration" {
		if value := field(node, "value"); value != nil {
			ref := creator.add(schema.TypeRef, value, typeDecl, creator.code(value))
			creator.string(ref, schema.TypeFullName, creator.declaredType(value))
			creator.string(ref, schema.ParserTypeName, "alias_of")
		}
		return
	}
	body := field(node, "body")
	if body == nil {
		return
	}
	for _, member := range named(body) {
		switch member.Kind() {
		case "property_signature", "method_signature", "abstract_method_signature":
			creator.member(member, typeDecl, stripQuotes(creator.text(field(member, "name"))))
		case "enum_assignment":
			creator.member(member, typeDecl, stripQuotes(creator.text(field(member, "name"))))
		case "property_identifier", "string":
			creator.member(member, typeDecl, stripQuotes(creator.text(member)))
		}
	}
}

// namespace lowers "namespace N { ... }", "module M { ... }" and "declare module" as a block of
// the statements inside; the functions in it are named below the namespace.
func (creator *creator) namespace(node *ts.Node, parent graph.Handle) graph.Handle {
	block := creator.block(node, parent, creator.code(node))
	body := field(node, "body")
	if body == nil {
		return block
	}
	creator.pushBlock(block)
	creator.path = append(creator.path, stripQuotes(creator.text(field(node, "name"))))
	creator.statementList(named(body), block, false)
	creator.path = creator.path[:len(creator.path)-1]
	creator.popBlock()
	return block
}

// cast lowers "x as T", "<T>x" and "x satisfies T" to <operator>.cast with the type as the
// first argument and the value as the second.
func (creator *creator) cast(node *ts.Node, parent graph.Handle) graph.Handle {
	var value, typeNode *ts.Node
	if node.Kind() == "type_assertion" {
		typeNode, value = first(named(node)), named(node)[len(named(node))-1]
		if typeNode != nil {
			typeNode = first(named(typeNode))
		}
	} else {
		children := named(node)
		value, typeNode = children[0], children[len(children)-1]
	}
	call := creator.operator(node, parent, "<operator>.cast", creator.code(node))
	reference := creator.add(schema.TypeRef, typeNode, call, creator.code(typeNode))
	creator.string(reference, schema.TypeFullName, creator.declaredType(typeNode))
	creator.argument(call, reference, 1)
	creator.argument(call, creator.expression(value, call), 2)
	return call
}

// nonNull lowers "x!" to <operator>.notNullAssert.
func (creator *creator) nonNull(node *ts.Node, parent graph.Handle) graph.Handle {
	call := creator.operator(node, parent, "<operator>.notNullAssert", creator.code(node))
	creator.argument(call, creator.expression(first(named(node)), call), 1)
	return call
}

// parameterProperties are the constructor parameters with an accessibility modifier or
// readonly: a member of the class, assigned from the parameter first thing in the constructor.
func (creator *creator) parameterProperties(constructor *ts.Node, class *classState, block graph.Handle) {
	list := field(constructor, "parameters")
	for _, parameter := range named(list) {
		if parameter.Kind() != "required_parameter" && parameter.Kind() != "optional_parameter" {
			continue
		}
		property := false
		for _, child := range named(parameter) {
			property = property || child.Kind() == "accessibility_modifier" || child.Kind() == "override_modifier"
		}
		property = property || hasToken(parameter, "readonly")
		name := field(parameter, "pattern")
		if !property || name == nil || name.Kind() != "identifier" {
			continue
		}
		text, parameter := creator.text(name), parameter
		creator.member(parameter, class.typeDecl, text)
		creator.assignment(parameter, block, "this."+text+" = "+text, func(parent graph.Handle) graph.Handle {
			return creator.fieldAccess(parameter, parent, "this."+text, func(parent graph.Handle) graph.Handle {
				return creator.identifier(parameter, parent, "this")
			}, text)
		}, creator.identifierGen(name, text))
	}
}

//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Operator names follow Joern's c2cpg (Operators in semanticcpg).
var binaryOperators = map[string]string{
	"+": "addition", "-": "subtraction", "*": "multiplication", "/": "division", "%": "modulo",
	"<<": "shiftLeft", ">>": "arithmeticShiftRight", "==": "equals", "!=": "notEquals", "<": "lessThan",
	">": "greaterThan", "<=": "lessEqualsThan", ">=": "greaterEqualsThan", "&&": "logicalAnd", "||": "logicalOr",
	"&": "and", "|": "or", "^": "xor",
}

var assignmentOperators = map[string]string{
	"=": "assignment", "+=": "assignmentPlus", "-=": "assignmentMinus", "*=": "assignmentMultiplication",
	"/=": "assignmentDivision", "%=": "assignmentModulo", "<<=": "assignmentShiftLeft",
	">>=": "assignmentArithmeticShiftRight", "&=": "assignmentAnd", "|=": "assignmentOr", "^=": "assignmentXor",
}

var unaryOperators = map[string]string{"-": "minus", "+": "plus", "!": "logicalNot", "~": "not"}

func (creator *creator) operator(node *ts.Node) string {
	return strings.TrimSpace(creator.text(field(node, "operator")))
}

func (creator *creator) expression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if node == nil || creator.err != nil {
		return 0
	}
	creator.depth++
	defer func() { creator.depth-- }()
	if !creator.depthCheck() {
		return 0
	}
	switch node.Kind() {
	case "identifier":
		handle := creator.add(schema.Identifier, node, parent, current, creator.text(node))
		creator.string(handle, schema.Name, creator.text(node))
		return handle
	case "number_literal", "string_literal", "concatenated_string", "char_literal", "true", "false", "null":
		handle := creator.add(schema.Literal, node, parent, current, creator.text(node))
		creator.string(handle, schema.TypeFullName, literalType(node.Kind(), creator.text(node)))
		return handle
	case "parenthesized_expression":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "comment" {
				return creator.expression(child, parent, current)
			}
		}
		return 0
	case "call_expression":
		return creator.callExpression(node, parent, current)
	case "assignment_expression":
		name, known := assignmentOperators[creator.operator(node)]
		if !known {
			return creator.unknown(node, parent, current)
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		creator.argument(handle, creator.expression(field(node, "left"), handle, current), 1, "")
		creator.argument(handle, creator.expression(field(node, "right"), handle, current), 2, "")
		return handle
	case "binary_expression":
		name, known := binaryOperators[creator.operator(node)]
		if !known {
			return creator.unknown(node, parent, current)
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		creator.argument(handle, creator.expression(field(node, "left"), handle, current), 1, "")
		creator.argument(handle, creator.expression(field(node, "right"), handle, current), 2, "")
		return handle
	case "unary_expression":
		name, known := unaryOperators[creator.operator(node)]
		if !known {
			return creator.unknown(node, parent, current)
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		creator.argument(handle, creator.expression(field(node, "argument"), handle, current), 1, "")
		return handle
	case "pointer_expression":
		name := "indirection"
		if creator.operator(node) == "&" {
			name = "addressOf"
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		creator.argument(handle, creator.expression(field(node, "argument"), handle, current), 1, "")
		return handle
	case "update_expression":
		name := map[string]string{"++": "Increment", "--": "Decrement"}[creator.operator(node)]
		position := "pre"
		if first := node.Child(0); first != nil && first.IsNamed() {
			position = "post"
		}
		handle := creator.call(node, parent, current, "<operator>."+position+name)
		creator.argument(handle, creator.expression(field(node, "argument"), handle, current), 1, "")
		return handle
	case "field_expression":
		name := "fieldAccess"
		if creator.operator(node) == "->" {
			name = "indirectFieldAccess"
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		creator.argument(handle, creator.expression(field(node, "argument"), handle, current), 1, "")
		member := field(node, "field")
		identifier := creator.add(schema.FieldIdentifier, member, handle, current, creator.text(member))
		creator.string(identifier, schema.CanonicalName, creator.text(member))
		creator.string(identifier, schema.Name, creator.text(member))
		creator.argument(handle, identifier, 2, "")
		return handle
	case "subscript_expression":
		handle := creator.call(node, parent, current, "<operator>.indirectIndexAccess")
		creator.argument(handle, creator.expression(field(node, "argument"), handle, current), 1, "")
		creator.argument(handle, creator.expression(field(node, "index"), handle, current), 2, "")
		return handle
	case "cast_expression":
		handle := creator.call(node, parent, current, "<operator>.cast")
		typeNode := field(node, "type")
		reference := creator.add(schema.TypeRef, typeNode, handle, current, creator.text(typeNode))
		creator.string(reference, schema.TypeFullName, creator.text(typeNode))
		creator.argument(handle, reference, 1, "")
		creator.argument(handle, creator.expression(field(node, "value"), handle, current), 2, "")
		return handle
	case "conditional_expression":
		handle := creator.call(node, parent, current, "<operator>.conditional")
		creator.argument(handle, creator.expression(field(node, "condition"), handle, current), 1, "")
		creator.argument(handle, creator.expression(field(node, "consequence"), handle, current), 2, "")
		creator.argument(handle, creator.expression(field(node, "alternative"), handle, current), 3, "")
		return handle
	case "sizeof_expression", "alignof_expression":
		name := "<operator>.sizeOf"
		if node.Kind() == "alignof_expression" {
			name = "<operator>.alignOf"
		}
		handle := creator.call(node, parent, current, name)
		position := int32(1)
		for i := uint(0); i < node.NamedChildCount(); i++ {
			child := node.NamedChild(i)
			var value graph.Handle
			if child.Kind() == "type_descriptor" {
				value = creator.add(schema.TypeRef, child, handle, current, creator.text(child))
				creator.string(value, schema.TypeFullName, creator.text(child))
			} else {
				value = creator.expression(child, handle, current)
			}
			creator.argument(handle, value, position, "")
			position++
		}
		return handle
	case "attributed_statement", "expression_statement":
		// An attribute such as [[fallthrough]] or an empty statement: what it wraps is lowered.
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "attribute_declaration" && child.Kind() != "comment" {
				return creator.expression(child, parent, current)
			}
		}
		return 0
	case "compound_literal_expression":
		return creator.compoundLiteral(node, parent, current)
	case "comma_expression", "initializer_list", "argument_list":
		name := "expressionList"
		if node.Kind() == "initializer_list" {
			name = "arrayInitializer"
		}
		handle := creator.call(node, parent, current, "<operator>."+name)
		if node.Kind() == "initializer_list" {
			creator.arrayInitializer(node, handle, current)
		} else {
			creator.expressionArguments(node, handle, current)
		}
		return handle
	case "initializer_pair":
		handle := creator.call(node, parent, current, "<operator>.assignment")
		creator.argument(handle, creator.expression(field(node, "designator"), handle, current), 1, "")
		creator.argument(handle, creator.expression(field(node, "value"), handle, current), 2, "")
		return handle
	case "field_designator":
		// ".name = value" in an initializer: the target is the field itself.
		member := node.NamedChild(0)
		if member == nil {
			return 0
		}
		handle := creator.add(schema.FieldIdentifier, member, parent, current, creator.text(member))
		creator.string(handle, schema.CanonicalName, creator.text(member))
		creator.string(handle, schema.Name, creator.text(member))
		return handle
	case "subscript_designator":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			return creator.expression(node.NamedChild(i), parent, current)
		}
		return 0
	case "comment":
		return 0
	}
	if creator.cpp {
		if handle, ok := creator.cppExpression(node, parent, current); ok {
			return handle
		}
	}
	return creator.unknown(node, parent, current)
}

// unknown keeps a construct that has no lowering so that nothing is silently
// dropped; its named children are lowered as expressions below it.
func (creator *creator) unknown(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Unknown, node, parent, current, creator.text(node))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		creator.expression(node.NamedChild(i), handle, current)
	}
	return handle
}

func (creator *creator) expressionArguments(node *ts.Node, call graph.Handle, current *scope) int {
	position := int32(1)
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		if child := node.NamedChild(i); child.Kind() != "comment" {
			if value := creator.expression(child, call, current); value != 0 {
				creator.argument(call, value, position, "")
				position++
			}
		}
	}
	return int(position - 1)
}

func (creator *creator) callExpression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if creator.cpp {
		if handle, ok := creator.cppCall(node, parent, current); ok {
			return handle
		}
	}
	function := field(node, "function")
	name := creator.text(function)
	direct := function != nil && function.Kind() == "identifier"
	if !direct {
		name = "<operator>.pointerCall"
	}
	handle := creator.call(node, parent, current, name)
	if direct {
		creator.string(handle, schema.MethodFullName, name)
	} else {
		receiver := creator.expression(function, handle, current)
		creator.argument(handle, receiver, 0, "")
		creator.edge(schema.Receiver, handle, receiver)
	}
	if arguments := field(node, "arguments"); arguments != nil {
		creator.expressionArguments(arguments, handle, current)
	}
	return handle
}

func literalType(kind, text string) string {
	switch kind {
	case "string_literal", "concatenated_string":
		return "char*"
	case "char_literal":
		return "char"
	case "true", "false":
		return "bool"
	case "null":
		return "void*"
	}
	lower := strings.ToLower(text)
	if !strings.HasPrefix(lower, "0x") && strings.ContainsAny(lower, ".e") {
		if strings.HasSuffix(lower, "f") {
			return "float"
		}
		return "double"
	}
	return "int"
}

// compoundLiteral lowers "(T){...}" to a cast of the initializer to T, as c2cpg does
// for a type-id initializer, and the C++ "T{...}" to a call of T's constructor.
func (creator *creator) compoundLiteral(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	typeNode, value := field(node, "type"), field(node, "value")
	if creator.cpp && !strings.HasPrefix(strings.TrimSpace(creator.text(node)), "(") && typeNode != nil {
		return creator.methodCall(node, parent, current, creator.text(node), creator.typeShortName(typeNode), nil,
			func(call graph.Handle) int {
				if value == nil {
					return 0
				}
				return creator.expressionArguments(value, call, current)
			})
	}
	handle := creator.call(node, parent, current, "<operator>.cast")
	reference := creator.add(schema.TypeRef, typeNode, handle, current, creator.text(typeNode))
	creator.string(reference, schema.TypeFullName, creator.text(typeNode))
	creator.argument(handle, reference, 1, "")
	creator.argument(handle, creator.expression(value, handle, current), 2, "")
	return handle
}

// maxInitializers is c2cpg's cap on the elements of one initializer list; a table of
// thousands of constants costs the graph more than any analysis gains from it.
const maxInitializers = 1000

// arrayInitializer lowers the elements of an initializer list, the first
// maxInitializers of them, and marks a longer list with the placeholder literal
// c2cpg adds (as the next argument, so that argument indexes stay unique).
func (creator *creator) arrayInitializer(node *ts.Node, call graph.Handle, current *scope) {
	position := int32(1)
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		child := node.NamedChild(i)
		if child.Kind() == "comment" {
			continue
		}
		if position > maxInitializers {
			placeholder := creator.add(schema.Literal, node, call, current, "<too-many-initializers>")
			creator.string(placeholder, schema.TypeFullName, "ANY")
			creator.argument(call, placeholder, position, "")
			return
		}
		if value := creator.expression(child, call, current); value != 0 {
			creator.argument(call, value, position, "")
			position++
		}
	}
}

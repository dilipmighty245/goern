//go:build cgo

package python

import (
	"fmt"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func (creator *creator) expression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if node == nil || creator.err != nil {
		return 0
	}
	creator.depth++
	defer func() { creator.depth-- }()
	if creator.depth > 512 {
		creator.check(fmt.Errorf("Python expression nesting exceeds 512"))
		return 0
	}
	switch node.Kind() {
	case "identifier":
		handle := creator.add(schema.Identifier, node, parent, current, creator.text(node))
		creator.string(handle, schema.Name, creator.renamed(creator.text(node)))
		return handle
	case "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression":
		return creator.comprehension(node, parent, current)
	case "as_pattern_target":
		// "except E as e" and "case P as e": the alias is a local of the function.
		creator.declare(node, current.owner, current, "")
		if node.NamedChildCount() == 1 {
			return creator.expression(node.NamedChild(0), parent, current)
		}
		return creator.unknownExpression(node, parent, current)
	case "integer", "float", "true", "false", "none", "ellipsis", "string_content":
		return creator.literal(node, parent, current)
	case "string", "concatenated_string":
		interpolated := node.Kind() == "concatenated_string"
		for i := uint(0); i < node.NamedChildCount(); i++ {
			interpolated = interpolated || node.NamedChild(i).Kind() == "interpolation"
		}
		if !interpolated {
			return creator.literal(node, parent, current)
		}
		handle := creator.call(node, parent, current, "<operator>.formatString")
		creator.expressionArguments(node, handle, current)
		return handle
	case "string_start", "string_end", "format_specifier", "escape_interpolation":
		return 0
	case "interpolation":
		handle := creator.call(node, parent, current, "<operator>.formattedValue")
		creator.argument(handle, creator.expression(field(node, "expression"), handle, current), 1, "")
		return handle
	case "call":
		return creator.callExpression(node, parent, current)
	case "attribute":
		handle := creator.call(node, parent, current, "<operator>.fieldAccess")
		creator.argument(handle, creator.expression(field(node, "object"), handle, current), 1, "")
		attribute := field(node, "attribute")
		member := creator.add(schema.FieldIdentifier, attribute, handle, current, creator.text(attribute))
		creator.string(member, schema.CanonicalName, creator.text(attribute))
		creator.string(member, schema.Name, creator.text(attribute))
		creator.argument(handle, member, 2, "")
		return handle
	case "subscript":
		handle := creator.call(node, parent, current, "<operator>.indexAccess")
		creator.expressionArguments(node, handle, current)
		return handle
	case "slice":
		handle := creator.call(node, parent, current, "<operator>.slice")
		creator.expressionArguments(node, handle, current)
		return handle
	case "assignment", "augmented_assignment", "named_expression":
		return creator.assignment(node, parent, current)
	case "binary_operator", "boolean_operator", "comparison_operator", "unary_operator", "not_operator":
		name := operatorName(creator.text(field(node, "operator")))
		if node.Kind() == "comparison_operator" {
			for i := uint(0); i < node.ChildCount(); i++ {
				child := node.Child(i)
				if !child.IsNamed() {
					name = operatorName(creator.text(child))
					break
				}
			}
		}
		if node.Kind() == "not_operator" {
			name = "<operator>.logicalNot"
		}
		handle := creator.call(node, parent, current, name)
		creator.expressionArguments(node, handle, current)
		return handle
	case "conditional_expression":
		// Joern lowers "a if c else b" to <operator>.conditional(c, a, b); tree-sitter
		// lists the children as a, c, b.
		if node.NamedChildCount() != 3 {
			return creator.unknownExpression(node, parent, current)
		}
		handle := creator.call(node, parent, current, "<operator>.conditional")
		for position, child := range []uint{1, 0, 2} {
			value := creator.expression(node.NamedChild(child), handle, current)
			if value != 0 {
				creator.argument(handle, value, int32(position)+1, "")
			}
		}
		return handle
	case "lambda":
		owner := current.method
		if owner == 0 {
			owner = current.owner
		}
		method := creator.function(node, owner, current, "")
		handle := creator.add(schema.MethodRef, node, parent, current, "lambda")
		point := node.StartPosition()
		creator.string(handle, schema.MethodFullName,
			fmt.Sprintf("%s.<lambda>@%d:%d", current.fullName, point.Row+1, point.Column+1))
		creator.edge(schema.Ref, handle, method)
		return handle
	case "list", "tuple", "set", "dictionary", "list_pattern", "tuple_pattern", "pattern_list", "expression_list":
		handle := creator.call(node, parent, current, "<operator>."+node.Kind())
		creator.expressionArguments(node, handle, current)
		return handle
	case "pair":
		handle := creator.call(node, parent, current, "<operator>.keyValue")
		creator.expressionArguments(node, handle, current)
		return handle
	case "parenthesized_expression":
		if node.NamedChildCount() > 0 {
			return creator.expression(node.NamedChild(0), parent, current)
		}
		return 0
	case "keyword_argument":
		return creator.expression(field(node, "value"), parent, current)
	case "comment":
		return 0
	case "as_pattern", "with_item", "list_splat", "dictionary_splat", "list_splat_pattern", "dictionary_splat_pattern", "type":
		handle := creator.call(node, parent, current, "<operator>."+node.Kind())
		creator.expressionArguments(node, handle, current)
		return handle
	default:
		return creator.unknownExpression(node, parent, current)
	}
}

// unknownExpression keeps a construct that is not lowered as an Unknown node whose
// children are its AST children.
func (creator *creator) unknownExpression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Unknown, node, parent, current, creator.text(node))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	creator.statements(node, handle, current)
	return handle
}

func (creator *creator) callExpression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	function := field(node, "function")
	name := creator.text(function)
	if function != nil && function.Kind() == "attribute" {
		name = creator.text(field(function, "attribute"))
	}
	handle := creator.call(node, parent, current, name)
	if function != nil && function.Kind() == "attribute" {
		receiver := creator.expression(field(function, "object"), handle, current)
		creator.argument(handle, receiver, 0, "")
		creator.edge(schema.Receiver, handle, receiver)
	} else if function != nil && function.Kind() != "identifier" {
		receiver := creator.expression(function, handle, current)
		creator.argument(handle, receiver, 0, "")
		creator.edge(schema.Receiver, handle, receiver)
	}
	arguments := field(node, "arguments")
	position := int32(1)
	if arguments != nil {
		for i := uint(0); i < arguments.NamedChildCount(); i++ {
			item := arguments.NamedChild(i)
			if item.Kind() == "keyword_argument" {
				value := creator.expression(field(item, "value"), handle, current)
				creator.argument(handle, value, -1, creator.text(field(item, "name")))
			} else {
				value := creator.expression(item, handle, current)
				creator.argument(handle, value, position, "")
				position++
			}
		}
	}
	return handle
}

func (creator *creator) expressionArguments(node *ts.Node, handle graph.Handle, current *scope) {
	position := int32(1)
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		value := creator.expression(node.NamedChild(i), handle, current)
		if value != 0 {
			creator.argument(handle, value, position, "")
			position++
		}
	}
}

func (creator *creator) literal(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Literal, node, parent, current, creator.text(node))
	typeName := map[string]string{"integer": "int", "float": "float", "true": "bool", "false": "bool",
		"none": "NoneType", "ellipsis": "Ellipsis"}[node.Kind()]
	if typeName == "" {
		typeName = "str"
	}
	creator.string(handle, schema.TypeFullName, typeName)
	return handle
}

var operators = map[string]string{
	"+": "addition", "-": "subtraction", "*": "multiplication", "/": "division", "//": "floorDivision",
	"%": "modulo", "**": "exponentiation", "==": "equals", "!=": "notEquals", "<": "lessThan",
	">": "greaterThan", "<=": "lessEqualsThan", ">=": "greaterEqualsThan", "and": "logicalAnd", "or": "logicalOr",
	"not": "logicalNot", "&": "and", "|": "or", "^": "xor", "~": "not", "<<": "shiftLeft", ">>": "arithmeticShiftRight",
	"in": "in", "not in": "notIn", "is": "is", "is not": "isNot", "@": "matrixMultiplication",
}

func operatorName(token string) string {
	if name, known := operators[token]; known {
		return "<operator>." + name
	}
	return "<operator>.comparisonChain"
}

func assignmentOperator(token string) string {
	base := strings.TrimSuffix(token, "=")
	return "<operator>.assignment." + strings.TrimPrefix(operatorName(base), "<operator>.")
}

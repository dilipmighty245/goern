//go:build cgo

package java

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Annotations are lowered as javasrc2cpg does (Joern v4.0.690):
//
//	ANNOTATION                       NAME, FULL_NAME, CODE (the annotation as JavaParser prints it)
//	  ANNOTATION_PARAMETER_ASSIGN    one per argument; CODE "name = value", or "value" when unnamed
//	    ANNOTATION_PARAMETER         CODE the parameter name, "value" when unnamed
//	    ANNOTATION_LITERAL           a literal value; NAME and CODE the literal without its quotes
//	    ARRAY_INITIALIZER            a { ... } value, holding ANNOTATION_LITERALs and ANNOTATIONs
//	    ANNOTATION                   a nested annotation value
//
// A value of any other kind (a constant reference, a class literal, an operator expression) has no
// node of its own; its text stays in the CODE of the assignment and of the annotation. Every edge is
// AST. The ASSIGN, PARAMETER and ARRAY_INITIALIZER nodes carry no position, as in javasrc2cpg.
//
// Unlike javasrc2cpg, whose symbol solver gives "ANY" when it cannot resolve the name, FULL_NAME is the
// name resolved through the imports, the file's own declarations and java.lang as for every other type
// of this frontend, and the written name when that finds nothing.

// valueIndex is the ARGUMENT_INDEX of the value under an ANNOTATION_PARAMETER_ASSIGN.
const valueIndex = 2

// annotations lowers the annotations among the modifiers of a declaration (type, member, method or
// parameter) below parent.
func (creator *creator) annotations(node *ts.Node, parent graph.Handle) {
	list := childOfKind(node, "modifiers")
	if list == nil {
		list = node
	}
	for _, annotation := range children(list) {
		if isAnnotation(annotation) {
			creator.annotation(annotation, parent, 0)
		}
	}
}

func isAnnotation(node *ts.Node) bool {
	return node.Kind() == "annotation" || node.Kind() == "marker_annotation"
}

// annotation lowers one annotation; index is its ARGUMENT_INDEX when it is a value of an annotation
// or of an array initializer, 0 for a declaration's annotation.
func (creator *creator) annotation(node *ts.Node, parent graph.Handle, index int32) {
	if !creator.enter() {
		creator.leave()
		return
	}
	defer creator.leave()
	name := creator.annotationName(node)
	handle := creator.add(schema.Annotation, node, parent, nil, creator.annotationCode(node, name))
	creator.string(handle, schema.Name, name[strings.LastIndex(name, ".")+1:])
	creator.string(handle, schema.FullName, creator.resolveQualified(name))
	if index != 0 {
		creator.check(creator.output.SetInt(handle, schema.ArgumentIndex, index))
	}
	for _, argument := range children(childOfKind(node, "annotation_argument_list")) {
		key, value := "value", argument
		if argument.Kind() == "element_value_pair" {
			parts := children(argument)
			if len(parts) < 2 {
				continue
			}
			key, value = creator.text(parts[0]), parts[len(parts)-1]
		}
		creator.annotationArgument(argument, value, key, handle)
	}
}

// annotationName is the name as written, without the whitespace and comments tree-sitter keeps inside
// a qualified name.
func (creator *creator) annotationName(node *ts.Node) string {
	name := creator.text(field(node, "name"))
	if strings.ContainsAny(name, " \t\r\n/") {
		var plain strings.Builder
		for _, part := range children(field(node, "name")) {
			if plain.Len() > 0 {
				plain.WriteByte('.')
			}
			plain.WriteString(creator.text(part))
		}
		if plain.Len() > 0 {
			return plain.String()
		}
	}
	return name
}

func (creator *creator) annotationArgument(pair, value *ts.Node, key string, annotation graph.Handle) {
	var code strings.Builder
	if pair != value {
		code.WriteString(key)
		code.WriteString(" = ")
	}
	creator.writeValue(&code, value)
	assign := creator.add(schema.AnnotationParameterAssign, nil, annotation, nil, code.String())
	creator.add(schema.AnnotationParameter, nil, assign, nil, key)
	creator.annotationValue(value, assign, valueIndex)
}

// annotationValue lowers a value: a literal, an array of them or a nested annotation. Any other
// expression yields no node.
func (creator *creator) annotationValue(value *ts.Node, parent graph.Handle, index int32) bool {
	switch {
	case isLiteral(value):
		literal := creator.literalText(value)
		handle := creator.add(schema.AnnotationLiteral, value, parent, nil, literal)
		creator.string(handle, schema.Name, literal)
		creator.check(creator.output.SetInt(handle, schema.ArgumentIndex, index))
	case isAnnotation(value):
		creator.annotation(value, parent, index)
	case value.Kind() == "element_value_array_initializer":
		var code strings.Builder
		creator.writeValue(&code, value)
		array := creator.add(schema.ArrayInitializer, nil, parent, nil, code.String())
		creator.check(creator.output.SetInt(array, schema.ArgumentIndex, index))
		if !creator.enter() {
			creator.leave()
			return true
		}
		defer creator.leave()
		// The index counts the elements that have a node: javasrc2cpg gives none to the others.
		next := int32(1)
		for _, element := range children(value) {
			if creator.annotationValue(element, array, next) {
				next++
			}
		}
	default:
		return false
	}
	return true
}

func isLiteral(node *ts.Node) bool {
	switch node.Kind() {
	case "string_literal", "character_literal", "decimal_integer_literal", "hex_integer_literal",
		"octal_integer_literal", "binary_integer_literal", "decimal_floating_point_literal",
		"hex_floating_point_literal", "true", "false", "null_literal":
		return true
	}
	return false
}

// literalText is a literal without its quotes; a text block loses its opening line, as in javasrc2cpg.
func (creator *creator) literalText(node *ts.Node) string {
	text := creator.text(node)
	switch node.Kind() {
	case "string_literal":
		if strings.HasPrefix(text, `"""`) && len(text) >= 6 {
			text = strings.TrimLeft(text[3:len(text)-3], " \t\f")
			return strings.TrimPrefix(strings.TrimPrefix(text, "\r"), "\n")
		}
		if len(text) >= 2 {
			return text[1 : len(text)-1]
		}
	case "character_literal":
		if len(text) >= 2 {
			return text[1 : len(text)-1]
		}
	}
	return text
}

// annotationCode prints an annotation the way JavaParser does: "@Name", "@Name(...)" with ", " between
// the arguments and " = " around a name.
func (creator *creator) annotationCode(node *ts.Node, name string) string {
	var code strings.Builder
	code.WriteByte('@')
	code.WriteString(name)
	creator.writeArguments(&code, node)
	return code.String()
}

func (creator *creator) writeArguments(out *strings.Builder, node *ts.Node) {
	list := childOfKind(node, "annotation_argument_list")
	if list == nil {
		return
	}
	out.WriteByte('(')
	for i, argument := range children(list) {
		if i > 0 {
			out.WriteString(", ")
		}
		if argument.Kind() != "element_value_pair" {
			creator.writeValue(out, argument)
			continue
		}
		parts := children(argument)
		if len(parts) < 2 {
			continue
		}
		out.WriteString(creator.text(parts[0]))
		out.WriteString(" = ")
		creator.writeValue(out, parts[len(parts)-1])
	}
	out.WriteByte(')')
}

// writeValue prints a value as JavaParser does. Output past maxCodeLength is not produced: the CODE
// of a node is cut there anyway.
func (creator *creator) writeValue(out *strings.Builder, node *ts.Node) {
	if node == nil || out.Len() > maxCodeLength {
		return
	}
	if !creator.enter() {
		creator.leave()
		return
	}
	defer creator.leave()
	switch node.Kind() {
	case "annotation", "marker_annotation":
		out.WriteByte('@')
		out.WriteString(creator.annotationName(node))
		creator.writeArguments(out, node)
	case "element_value_array_initializer":
		elements := children(node)
		if len(elements) == 0 {
			out.WriteString("{}")
			return
		}
		out.WriteString("{ ")
		for i, element := range elements {
			if i > 0 {
				out.WriteString(", ")
			}
			creator.writeValue(out, element)
			if out.Len() > maxCodeLength {
				return
			}
		}
		out.WriteString(" }")
	case "binary_expression":
		creator.writeValue(out, field(node, "left"))
		out.WriteString(" " + creator.text(field(node, "operator")) + " ")
		creator.writeValue(out, field(node, "right"))
	case "unary_expression":
		out.WriteString(creator.text(field(node, "operator")))
		creator.writeValue(out, field(node, "operand"))
	case "parenthesized_expression":
		out.WriteByte('(')
		for _, inner := range children(node) {
			creator.writeValue(out, inner)
		}
		out.WriteByte(')')
	case "ternary_expression":
		creator.writeValue(out, field(node, "condition"))
		out.WriteString(" ? ")
		creator.writeValue(out, field(node, "consequence"))
		out.WriteString(" : ")
		creator.writeValue(out, field(node, "alternative"))
	case "field_access":
		creator.writeValue(out, field(node, "object"))
		out.WriteByte('.')
		out.WriteString(creator.text(field(node, "field")))
	default:
		text := creator.text(node)
		if !strings.ContainsAny(text, "\"'") {
			text = strings.Join(strings.Fields(text), " ")
		}
		out.WriteString(text)
	}
}

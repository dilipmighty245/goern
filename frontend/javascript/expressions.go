//go:build cgo

package javascript

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Operator names of jssrc2cpg's astForBinaryExpression, including its choices that
// are not exact: "??" is logicalOr, "typeof" is instanceOf, "--" is an increment.
var binaryOperators = map[string]string{
	"+": "addition", "-": "subtraction", "/": "division", "%": "modulo", "*": "multiplication",
	"**": "exponentiation", "&": "and", ">>": "arithmeticShiftRight", ">>>": "logicalShiftRight",
	"<<": "shiftLeft", "^": "xor", "==": "equals", "===": "equals", "!=": "notEquals", "!==": "notEquals",
	"in": "in", ">": "greaterThan", "<": "lessThan", ">=": "greaterEqualsThan", "<=": "lessEqualsThan",
	"instanceof": "instanceOf", "||": "logicalOr", "|": "or", "&&": "logicalAnd", "??": "logicalOr",
}

var assignmentOperators = map[string]string{
	"=": "assignment", "+=": "assignmentPlus", "-=": "assignmentMinus", "*=": "assignmentMultiplication",
	"/=": "assignmentDivision", "%=": "assignmentModulo", "**=": "assignmentExponentiation",
	"&=": "assignmentAnd", "&&=": "assignmentAnd", "|=": "assignmentOr", "||=": "assignmentOr",
	"^=": "assignmentXor", "<<=": "assignmentShiftLeft", ">>=": "assignmentArithmeticShiftRight",
	">>>=": "assignmentLogicalShiftRight", "??=": "notNullAssert",
}

var unaryOperators = map[string]string{
	"void": "<operator>.void", "delete": "<operator>.delete", "!": "<operator>.logicalNot", "+": "<operator>.plus",
	"-": "<operator>.minus", "~": "<operator>.bitNot", "typeof": "<operator>.instanceOf",
}

func stripQuotes(text string) string {
	text = strings.TrimPrefix(text, "\"")
	text = strings.TrimSuffix(text, "\"")
	text = strings.TrimPrefix(text, "'")
	text = strings.TrimSuffix(text, "'")
	text = strings.TrimPrefix(text, "`")
	return strings.TrimSuffix(text, "`")
}

// unquoted is the text of a string literal without its quotes, as written.
func unquoted(text string) string {
	if len(text) >= 2 {
		return text[1 : len(text)-1]
	}
	return text
}

func (creator *creator) operatorText(node *ts.Node) string {
	return strings.TrimSpace(creator.text(field(node, "operator")))
}

func (creator *creator) expression(node *ts.Node, parent graph.Handle) graph.Handle {
	if node == nil || creator.err != nil {
		return 0
	}
	defer creator.leave()
	if !creator.enter() {
		return creator.unknownLeaf(node, parent)
	}
	if node.IsError() || node.IsMissing() {
		return creator.unknown(node, parent)
	}
	switch node.Kind() {
	case "comment", "html_comment":
		return 0
	case "identifier", "undefined", "this", "super", "private_property_identifier", "shorthand_property_identifier",
		"import":
		return creator.identifier(node, parent, creator.text(node))
	case "number":
		return creator.literal(node, parent, creator.code(node), "__ecma.Number")
	case "string":
		return creator.literal(node, parent, "\""+unquoted(creator.code(node))+"\"", "__ecma.String")
	case "true", "false":
		return creator.literal(node, parent, creator.text(node), "__ecma.Boolean")
	case "null":
		return creator.literal(node, parent, "null", "__ecma.Null")
	case "regex":
		return creator.literal(node, parent, creator.code(node), "__ecma.String")
	case "template_string":
		return creator.templateString(node, parent)
	case "parenthesized_expression":
		var last graph.Handle
		for _, child := range named(node) {
			last = creator.expression(child, parent)
		}
		return last
	case "sequence_expression":
		block := creator.block(node, parent, creator.code(node))
		creator.pushBlock(block)
		for _, child := range flattenSequence(node) {
			creator.expression(child, block)
		}
		creator.popBlock()
		return block
	case "assignment_expression", "augmented_assignment_expression":
		return creator.assignmentExpression(node, parent)
	case "binary_expression":
		name, known := binaryOperators[creator.operatorText(node)]
		if !known {
			return creator.unknown(node, parent)
		}
		call := creator.operator(node, parent, "<operator>."+name, creator.code(node))
		creator.argument(call, creator.expression(field(node, "left"), call), 1)
		creator.argument(call, creator.expression(field(node, "right"), call), 2)
		return call
	case "unary_expression":
		name, known := unaryOperators[creator.operatorText(node)]
		if !known {
			return creator.unknown(node, parent)
		}
		call := creator.operator(node, parent, name, creator.code(node))
		creator.argument(call, creator.expression(field(node, "argument"), call), 1)
		return call
	case "update_expression":
		name := "<operator>.postIncrement"
		if operator, argument := field(node, "operator"), field(node, "argument"); operator != nil && argument != nil &&
			operator.StartByte() < argument.StartByte() {
			name = "<operator>.preIncrement"
		}
		call := creator.operator(node, parent, name, creator.code(node))
		creator.argument(call, creator.expression(field(node, "argument"), call), 1)
		return call
	case "ternary_expression":
		call := creator.operator(node, parent, "<operator>.conditional", creator.code(node))
		creator.argument(call, creator.expression(field(node, "condition"), call), 1)
		creator.argument(call, creator.expression(field(node, "consequence"), call), 2)
		creator.argument(call, creator.expression(field(node, "alternative"), call), 3)
		return call
	case "await_expression":
		call := creator.operator(node, parent, "<operator>.await", creator.code(node))
		for _, child := range named(node) {
			creator.argument(call, creator.expression(child, call), 1)
		}
		return call
	case "yield_expression":
		// jssrc2cpg lowers a yield like a return statement.
		handle := creator.add(schema.Return, node, parent, strings.TrimSuffix(creator.code(node), ";"))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		for _, child := range named(node) {
			creator.argument(handle, creator.expression(child, handle), 1)
		}
		return handle
	case "spread_element", "rest_pattern":
		call := creator.operator(node, parent, "<operator>.spread", creator.code(node))
		for _, child := range named(node) {
			creator.argument(call, creator.expression(child, call), 1)
		}
		return call
	case "call_expression":
		return creator.callExpression(node, parent)
	case "new_expression":
		return creator.newExpression(node, parent)
	case "member_expression":
		return creator.memberExpression(node, parent)
	case "subscript_expression":
		return creator.subscriptExpression(node, parent)
	case "meta_property":
		return creator.metaProperty(node, parent)
	case "function_expression", "generator_function", "arrow_function":
		return creator.functionExpression(node, parent)
	case "class":
		return creator.class(node, parent, false)
	case "object":
		return creator.objectExpression(node, parent)
	case "array":
		return creator.arrayExpression(node, parent)
	case "as_expression", "satisfies_expression", "type_assertion":
		return creator.cast(node, parent)
	case "non_null_expression":
		return creator.nonNull(node, parent)
	case "instantiation_expression":
		return creator.expression(first(named(node)), parent)
	case "internal_module", "module":
		return creator.namespace(node, parent)
	case "computed_property_name":
		var last graph.Handle
		for _, child := range named(node) {
			last = creator.expression(child, parent)
		}
		return last
	case "jsx_element", "jsx_self_closing_element", "jsx_fragment", "jsx_expression", "jsx_attribute", "jsx_opening_element",
		"jsx_closing_element", "jsx_text", "jsx_namespace_name":
		return creator.jsx(node, parent)
	default:
		return creator.unknown(node, parent)
	}
}

// flattenSequence lists the expressions of a (right nested) sequence expression.
func flattenSequence(node *ts.Node) []*ts.Node {
	var expressions []*ts.Node
	for _, child := range named(node) {
		if child.Kind() == "sequence_expression" {
			expressions = append(expressions, flattenSequence(child)...)
		} else {
			expressions = append(expressions, child)
		}
	}
	return expressions
}

func isPattern(node *ts.Node) bool {
	return node != nil && (node.Kind() == "object_pattern" || node.Kind() == "array_pattern")
}

func (creator *creator) assignmentExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	operator := "="
	if node.Kind() == "augmented_assignment_expression" {
		operator = creator.operatorText(node)
	}
	name, known := assignmentOperators[operator]
	left, right := field(node, "left"), field(node, "right")
	if !known || left == nil || right == nil {
		return creator.unknown(node, parent)
	}
	if isPattern(left) && operator == "=" {
		return creator.destructure(left, parent, creator.code(node), func(parent graph.Handle) graph.Handle {
			return creator.expression(right, parent)
		}, creator.code(right), false)
	}
	call := creator.operator(node, parent, "<operator>."+name, creator.code(node))
	creator.argument(call, creator.expression(left, call), 1)
	creator.argument(call, creator.expression(right, call), 2)
	return call
}

// fieldAccess creates base.key, the key being the FIELD_IDENTIFIER name.
func (creator *creator) fieldAccess(origin *ts.Node, parent graph.Handle, code string, base gen, key string) graph.Handle {
	call := creator.synthetic(origin, parent, "<operator>.fieldAccess", code)
	creator.argument(call, base(call), 1)
	creator.argument(call, creator.fieldIdentifier(origin, call, key), 2)
	return call
}

func (creator *creator) indexAccess(origin *ts.Node, parent graph.Handle, code string, base, index gen) graph.Handle {
	call := creator.synthetic(origin, parent, "<operator>.indexAccess", code)
	creator.argument(call, base(call), 1)
	creator.argument(call, index(call), 2)
	return call
}

func (creator *creator) assignment(origin *ts.Node, parent graph.Handle, code string, target, value gen) graph.Handle {
	call := creator.synthetic(origin, parent, "<operator>.assignment", code)
	creator.argument(call, target(call), 1)
	creator.argument(call, value(call), 2)
	return call
}

func (creator *creator) identifierGen(origin *ts.Node, name string) gen {
	return func(parent graph.Handle) graph.Handle { return creator.identifier(origin, parent, name) }
}

func (creator *creator) memberExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	object, property := field(node, "object"), field(node, "property")
	if object == nil || property == nil {
		return creator.unknown(node, parent)
	}
	operator := "."
	if field(node, "optional_chain") != nil {
		operator = "?."
	}
	code := shorten(creator.text(object) + operator + creator.text(property))
	call := creator.operator(node, parent, "<operator>.fieldAccess", code)
	creator.argument(call, creator.expression(object, call), 1)
	creator.argument(call, creator.fieldIdentifier(property, call, stripQuotes(creator.text(property))), 2)
	return call
}

func (creator *creator) subscriptExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	object, index := field(node, "object"), field(node, "index")
	if object == nil || index == nil {
		return creator.unknown(node, parent)
	}
	operator := ""
	if field(node, "optional_chain") != nil {
		operator = "?."
	}
	code := shorten(creator.text(object) + operator + "[" + creator.text(index) + "]")
	call := creator.operator(node, parent, "<operator>.indexAccess", code)
	creator.argument(call, creator.expression(object, call), 1)
	creator.argument(call, creator.expression(index, call), 2)
	return call
}

// metaProperty is new.target or import.meta: a field access on the keyword.
func (creator *creator) metaProperty(node *ts.Node, parent graph.Handle) graph.Handle {
	parts := strings.SplitN(creator.text(node), ".", 2)
	if len(parts) != 2 {
		return creator.unknown(node, parent)
	}
	meta, property := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	call := creator.operator(node, parent, "<operator>.fieldAccess", meta+"."+property)
	creator.argument(call, creator.identifier(node, call, meta), 1)
	creator.argument(call, creator.fieldIdentifier(node, call, property), 2)
	return call
}

// callee is how jssrc2cpg sees the callee of a call: the receiver expression, the
// base object (argument 0) and the name of the call.
type callee struct {
	receiver, base gen
	name           string
	fullName       string
}

// unparen drops the parentheses around an expression, which Babel does not keep.
func unparen(node *ts.Node) *ts.Node {
	for node != nil && node.Kind() == "parenthesized_expression" {
		children := named(node)
		if len(children) != 1 {
			break
		}
		node = children[0]
	}
	return node
}

func isFunctionNode(node *ts.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind() {
	case "function_expression", "generator_function", "arrow_function":
		return true
	}
	return false
}

// calleeOf follows jssrc2cpg's callExpressionInfoForCallLikeExpr.
func (creator *creator) calleeOf(function *ts.Node) callee {
	switch function.Kind() {
	case "member_expression", "subscript_expression":
		object := unparen(field(function, "object"))
		member := field(function, "property")
		if function.Kind() == "subscript_expression" {
			member = field(function, "index")
		}
		if object == nil || member == nil {
			break
		}
		name := creator.code(member)
		switch object.Kind() {
		case "this", "identifier", "undefined":
			return callee{
				receiver: func(parent graph.Handle) graph.Handle { return creator.expression(function, parent) },
				base: func(parent graph.Handle) graph.Handle {
					return creator.identifier(object, parent, creator.text(object))
				},
				name: name,
			}
		}
		// The object is evaluated once into a temporary: (_tmp = object).member(...)
		temporary := creator.unusedName("_tmp")
		creator.local(object, creator.currentBlock(), temporary, anyType)
		assigned := "(" + temporary + " = " + creator.code(object) + ")"
		fieldName := stripQuotes(creator.text(member))
		return callee{
			receiver: func(parent graph.Handle) graph.Handle {
				return creator.fieldAccess(function, parent, shorten(assigned+"."+fieldName), func(parent graph.Handle) graph.Handle {
					return creator.assignment(object, parent, assigned, creator.identifierGen(object, temporary),
						func(parent graph.Handle) graph.Handle { return creator.expression(object, parent) })
				}, fieldName)
			},
			base: creator.identifierGen(function, temporary),
			name: name,
		}
	}
	name := creator.code(function)
	result := callee{
		receiver: func(parent graph.Handle) graph.Handle { return creator.expression(function, parent) },
		base:     creator.identifierGen(function, "this"),
		name:     name,
	}
	if isFunctionNode(function) {
		// A function that is called where it is written is resolved locally.
		info := creator.methodName(function, false)
		result.name, result.fullName = info.name, info.fullName
	}
	return result
}

func (creator *creator) callExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	function, arguments := unparen(field(node, "function")), field(node, "arguments")
	if function == nil {
		return creator.unknown(node, parent)
	}
	code := creator.code(node)
	if function.Kind() == "import" {
		// import(...) loads a module like require(...): static, no receiver, no base.
		call := creator.callWith(node, parent, "import", "", code, schema.StaticDispatch)
		creator.callArguments(call, arguments, 1)
		return call
	}
	calleeCode := creator.text(function)
	if builtins[calleeCode] {
		name := calleeCode
		if function.Kind() == "member_expression" {
			name = creator.text(field(function, "property"))
		}
		call := creator.callWith(node, parent, name, calleeCode, code, schema.StaticDispatch)
		creator.callArguments(call, arguments, 1)
		return call
	}
	info := creator.calleeOf(function)
	call := creator.callWith(node, parent, info.name, info.fullName, code, schema.DynamicDispatch)
	creator.receiver(call, info.receiver(call))
	creator.argument(call, info.base(call), 0)
	creator.callArguments(call, arguments, 1)
	return call
}

// callArguments lowers the arguments of a call; a template string is the argument of
// a tagged template: x`a${1}b` is x(["a", "b"], 1).
func (creator *creator) callArguments(call graph.Handle, arguments *ts.Node, first int32) {
	if arguments == nil {
		return
	}
	position := first
	if arguments.Kind() == "template_string" {
		creator.argument(call, creator.quasisArray(arguments, call), position)
		position++
		for _, child := range named(arguments) {
			if child.Kind() == "template_substitution" {
				for _, expression := range named(child) {
					creator.argument(call, creator.expression(expression, call), position)
					position++
				}
			}
		}
		return
	}
	for _, child := range named(arguments) {
		if value := creator.expression(child, call); value != 0 {
			creator.argument(call, value, position)
			position++
		}
	}
}

func (creator *creator) newExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	constructor := unparen(field(node, "constructor"))
	if constructor == nil {
		return creator.unknown(node, parent)
	}
	block := creator.block(node, parent, creator.code(node))
	creator.pushBlock(block)
	defer creator.popBlock()
	temporary := creator.unusedName("_tmp")
	creator.local(node, block, temporary, anyType)
	creator.assignment(node, block, temporary+" = .alloc", creator.identifierGen(node, temporary),
		func(parent graph.Handle) graph.Handle {
			return creator.synthetic(node, parent, "<operator>.alloc", ".alloc")
		})
	name, fullName := "<operator>.new", ""
	if isFunctionNode(constructor) {
		info := creator.methodName(constructor, false)
		name, fullName = info.name, info.fullName
	}
	call := creator.callWith(node, block, name, fullName, creator.code(node), schema.DynamicDispatch)
	creator.receiver(call, creator.expression(constructor, call))
	creator.argument(call, creator.identifier(node, call, temporary), 0)
	creator.callArguments(call, field(node, "arguments"), 1)
	creator.identifier(node, block, temporary)
	return block
}

// quasisArray is the array of the string parts of a template string, passed to a tag.
func (creator *creator) quasisArray(template *ts.Node, parent graph.Handle) graph.Handle {
	quasis := creator.quasis(template)
	elements := make([]arrayElement, len(quasis))
	for i, quasi := range quasis {
		code := "\"" + quasi + "\""
		elements[i] = arrayElement{code: code, gen: func(parent graph.Handle) graph.Handle {
			return creator.literal(template, parent, code, "__ecma.String")
		}}
	}
	return creator.arrayOf(template, parent, creator.code(template), elements, len(elements))
}

// quasis are the raw string parts of a template string, one more than substitutions.
func (creator *creator) quasis(template *ts.Node) []string {
	var parts []string
	position := template.StartByte() + 1
	for _, child := range named(template) {
		if child.Kind() == "template_substitution" {
			parts = append(parts, string(creator.source[position:child.StartByte()]))
			position = child.EndByte()
		}
	}
	end := template.EndByte()
	if end > position {
		end--
	}
	return append(parts, string(creator.source[position:end]))
}

func (creator *creator) templateString(node *ts.Node, parent graph.Handle) graph.Handle {
	quasis := creator.quasis(node)
	var expressions []*ts.Node
	for _, child := range named(node) {
		if child.Kind() == "template_substitution" {
			expressions = append(expressions, named(child)...)
		}
	}
	if len(expressions) == 0 {
		return creator.literal(node, parent, "\""+quasis[0]+"\"", "__ecma.String")
	}
	var codes []string
	for i, expression := range expressions {
		codes = append(codes, "\""+quasis[i]+"\"", creator.text(expression))
	}
	codes = append(codes, "\""+quasis[len(quasis)-1]+"\"")
	call := creator.operator(node, parent, "<operator>.formatString", shorten("<operator>.formatString("+strings.Join(codes, ", ")+")"))
	position := int32(1)
	for i, expression := range expressions {
		creator.argument(call, creator.literal(node, call, "\""+quasis[i]+"\"", "__ecma.String"), position)
		creator.argument(call, creator.expression(expression, call), position+1)
		position += 2
	}
	creator.argument(call, creator.literal(node, call, "\""+quasis[len(quasis)-1]+"\"", "__ecma.String"), position)
	return call
}

type arrayElement struct {
	code string
	gen  gen
}

const maxInitializers = 1000

func (creator *creator) arrayExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	var elements []arrayElement
	for _, child := range named(node) {
		child := child
		elements = append(elements, arrayElement{code: creator.code(child), gen: func(parent graph.Handle) graph.Handle {
			return creator.expression(child, parent)
		}})
	}
	return creator.arrayOf(node, parent, creator.code(node), elements, len(elements))
}

// arrayOf lowers an array literal like jssrc2cpg: a block that creates the array in a
// temporary, pushes every element, and has the temporary as its value. More than
// 1,000 elements are cut off with a <too-many-initializers> literal.
func (creator *creator) arrayOf(node *ts.Node, parent graph.Handle, code string, elements []arrayElement, total int) graph.Handle {
	factory := func(parent graph.Handle) graph.Handle {
		return creator.callWith(node, parent, arrayFactory, "", arrayFactory+"()", schema.StaticDispatch)
	}
	if len(elements) == 0 {
		return factory(parent)
	}
	block := creator.block(node, parent, code)
	creator.pushBlock(block)
	defer creator.popBlock()
	temporary := creator.unusedName("_tmp")
	creator.local(node, block, temporary, anyType)
	creator.assignment(node, block, temporary+" = "+arrayFactory+"()", creator.identifierGen(node, temporary), factory)
	for i, element := range elements {
		if i >= maxInitializers {
			break
		}
		// jssrc2cpg names this call "" and leaves the link to the push method to a later
		// pass; Goern names it push, as the call reads.
		call := creator.callWith(node, block, "push", "", shorten(temporary+".push("+element.code+")"), schema.DynamicDispatch)
		creator.receiver(call, creator.fieldAccess(node, call, temporary+".push", creator.identifierGen(node, temporary), "push"))
		creator.argument(call, creator.identifier(node, call, temporary), 0)
		creator.argument(call, element.gen(call), 1)
	}
	if total > maxInitializers {
		creator.literal(node, block, "<too-many-initializers>", anyType)
	}
	creator.identifier(node, block, temporary)
	return block
}

// objectExpression lowers an object literal like jssrc2cpg: a block that assigns every
// property to a temporary that is the value of the block.
func (creator *creator) objectExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	block := creator.block(node, parent, creator.code(node))
	creator.pushBlock(block)
	defer creator.popBlock()
	temporary := creator.unusedName("_tmp")
	creator.local(node, block, temporary, anyType)
	for _, property := range named(node) {
		switch property.Kind() {
		case "spread_element":
			call := creator.operator(property, block, "<operator>.spread", creator.code(property))
			creator.argument(call, creator.identifier(property, call, temporary), 1)
			for _, child := range named(property) {
				creator.argument(call, creator.expression(child, call), 2)
			}
		case "pair":
			key, value := field(property, "key"), field(property, "value")
			creator.propertyAssignment(property, block, temporary, key, creator.code(value), func(parent graph.Handle) graph.Handle {
				return creator.expression(value, parent)
			})
		case "shorthand_property_identifier":
			name := creator.text(property)
			creator.propertyAssignment(property, block, temporary, property, name, creator.identifierGen(property, name))
		case "method_definition":
			key := field(property, "name")
			name := creator.methodName(property, false).name
			creator.propertyAssignment(property, block, temporary, key, name, func(parent graph.Handle) graph.Handle {
				return creator.functionExpression(property, parent)
			})
		default:
			creator.unknown(property, block)
		}
	}
	creator.identifier(node, block, temporary)
	return block
}

// propertyAssignment is "tmp.key = value" (or "tmp[key] = value" for a computed key).
func (creator *creator) propertyAssignment(origin *ts.Node, parent graph.Handle, temporary string, key *ts.Node, valueCode string, value gen) {
	var target gen
	var targetCode string
	if key != nil && key.Kind() == "computed_property_name" {
		targetCode = temporary + "[" + creator.text(first(named(key))) + "]"
		target = func(parent graph.Handle) graph.Handle {
			return creator.indexAccess(origin, parent, targetCode, creator.identifierGen(origin, temporary),
				func(parent graph.Handle) graph.Handle { return creator.expression(key, parent) })
		}
	} else {
		name := stripQuotes(creator.text(key))
		targetCode = temporary + "." + name
		target = func(parent graph.Handle) graph.Handle {
			return creator.fieldAccess(origin, parent, targetCode, creator.identifierGen(origin, temporary), name)
		}
	}
	creator.assignment(origin, parent, shorten(targetCode+" = "+valueCode), target, value)
}

func first(nodes []*ts.Node) *ts.Node {
	if len(nodes) == 0 {
		return nil
	}
	return nodes[0]
}

// jsx keeps JSX as UNKNOWN nodes tagged with the parser type; jssrc2cpg makes
// TEMPLATE_DOM nodes of them, which the graph schema here has no kind for. The
// expressions embedded in the markup are lowered below; tag and attribute names stay
// in the code of their node.
func (creator *creator) jsx(node *ts.Node, parent graph.Handle) graph.Handle {
	handle := creator.unknownLeaf(node, parent)
	var name *ts.Node
	switch node.Kind() {
	case "jsx_text", "jsx_closing_element", "jsx_namespace_name":
		return handle
	case "jsx_opening_element", "jsx_self_closing_element":
		name = field(node, "name")
	case "jsx_attribute":
		name = first(named(node))
	}
	for _, child := range named(node) {
		if !same(child, name) {
			creator.expression(child, handle)
		}
	}
	return handle
}

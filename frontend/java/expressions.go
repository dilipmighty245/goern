//go:build cgo

package java

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Operator names follow javasrc2cpg (Operators in semanticcpg).
var binaryOperators = map[string]string{
	"+": "addition", "-": "subtraction", "*": "multiplication", "/": "division", "%": "modulo",
	"<<": "shiftLeft", ">>": "arithmeticShiftRight", ">>>": "logicalShiftRight", "==": "equals", "!=": "notEquals",
	"<": "lessThan", ">": "greaterThan", "<=": "lessEqualsThan", ">=": "greaterEqualsThan", "&&": "logicalAnd",
	"||": "logicalOr", "&": "and", "|": "or", "^": "xor",
}

var assignmentOperators = map[string]string{
	"=": "assignment", "+=": "assignmentPlus", "-=": "assignmentMinus", "*=": "assignmentMultiplication",
	"/=": "assignmentDivision", "%=": "assignmentModulo", "<<=": "assignmentShiftLeft",
	">>=": "assignmentArithmeticShiftRight", ">>>=": "assignmentLogicalShiftRight", "&=": "assignmentAnd",
	"|=": "assignmentOr", "^=": "assignmentXor",
}

var unaryOperators = map[string]string{"-": "minus", "+": "plus", "!": "logicalNot", "~": "not"}

// numericRank orders the primitive types for binary numeric promotion.
var numericRank = map[string]int{"byte": 1, "short": 2, "char": 2, "int": 3, "long": 4, "float": 5, "double": 6}

func (creator *creator) binaryType(operator, left, right string) string {
	switch operator {
	case "==", "!=", "<", ">", "<=", ">=", "&&", "||":
		return "boolean"
	case "+":
		if left == "java.lang.String" || right == "java.lang.String" {
			return "java.lang.String"
		}
	case "<<", ">>", ">>>":
		if numericRank[left] > 0 {
			return map[bool]string{true: "int", false: left}[numericRank[left] < 3]
		}
		return "ANY"
	}
	l, r := numericRank[left], numericRank[right]
	switch {
	case l > 0 && r > 0:
		rank := max(l, r, 3)
		for name, value := range numericRank {
			if value == rank && name != "char" && name != "short" && name != "byte" {
				return name
			}
		}
	case left == "boolean" && right == "boolean":
		return "boolean"
	}
	return "ANY"
}

func literalType(kind, text string) string {
	switch kind {
	case "string_literal":
		return "java.lang.String"
	case "character_literal":
		return "char"
	case "true", "false":
		return "boolean"
	case "null_literal":
		return "null"
	case "decimal_floating_point_literal", "hex_floating_point_literal":
		lower := strings.ToLower(text)
		if strings.HasSuffix(lower, "f") && !strings.HasPrefix(lower, "0x") {
			return "float"
		}
		if strings.HasPrefix(lower, "0x") && strings.HasSuffix(lower, "f") {
			return "float"
		}
		return "double"
	}
	if strings.HasSuffix(strings.ToLower(text), "l") {
		return "long"
	}
	return "int"
}

// creationScope is the outer instance of "outer.new Inner()", or nil.
func creationScope(node *ts.Node) *ts.Node {
	for _, child := range children(node) {
		switch child.Kind() {
		case "type_arguments", "class_body", "argument_list", "annotation", "marker_annotation":
		default:
			if typeNode := field(node, "type"); typeNode == nil || child.Id() != typeNode.Id() {
				return child
			}
		}
	}
	return nil
}

// expression lowers an expression below parent and returns its node.
func (creator *creator) expression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if node == nil || creator.err != nil || isComment(node) {
		return 0
	}
	if !creator.enter() {
		creator.leave()
		return creator.unknownLeaf(node, parent, current)
	}
	defer creator.leave()
	if node.IsMissing() {
		return creator.unknownLeaf(node, parent, current)
	}
	code := strings.TrimSpace(creator.text(node))
	switch node.Kind() {
	case "identifier":
		return creator.name(node, parent, current)
	case "this":
		return creator.identifier(node, parent, current, "this", creator.thisType(current))
	case "super":
		handle := creator.add(schema.Identifier, node, parent, current, "super")
		creator.string(handle, schema.Name, "this")
		creator.typed(handle, creator.superType(current))
		return handle
	case "decimal_integer_literal", "hex_integer_literal", "octal_integer_literal", "binary_integer_literal",
		"decimal_floating_point_literal", "hex_floating_point_literal", "character_literal", "string_literal",
		"true", "false", "null_literal":
		handle := creator.literal(node, parent, current, code, literalType(node.Kind(), code))
		if node.Kind() == "string_literal" {
			// String interpolation of a template: the embedded expressions are lowered below.
			for _, child := range children(node) {
				if child.Kind() == "string_interpolation" {
					creator.unknown(child, handle, current)
				}
			}
		}
		return handle
	case "parenthesized_expression":
		if inner := children(node); len(inner) > 0 {
			return creator.expression(inner[0], parent, current)
		}
		return 0
	case "assignment_expression":
		return creator.assignment(node, parent, current, code)
	case "binary_expression":
		operator := creator.text(field(node, "operator"))
		name, known := binaryOperators[operator]
		if !known {
			return creator.unknown(node, parent, current)
		}
		call := creator.operator(node, parent, current, "<operator>."+name, code, "ANY")
		left := creator.expression(field(node, "left"), call, current)
		right := creator.expression(field(node, "right"), call, current)
		creator.argument(call, left, 1, "")
		creator.argument(call, right, 2, "")
		creator.typed(call, creator.binaryType(operator, creator.typeOf(left), creator.typeOf(right)))
		return call
	case "unary_expression":
		name, known := unaryOperators[creator.text(field(node, "operator"))]
		if !known {
			return creator.unknown(node, parent, current)
		}
		call := creator.operator(node, parent, current, "<operator>."+name, code, "ANY")
		operand := creator.expression(field(node, "operand"), call, current)
		creator.argument(call, operand, 1, "")
		creator.typed(call, map[bool]string{true: "boolean", false: creator.typeOf(operand)}[name == "logicalNot"])
		return call
	case "update_expression":
		return creator.update(node, parent, current, code)
	case "ternary_expression":
		call := creator.operator(node, parent, current, "<operator>.conditional", code, "ANY")
		creator.argument(call, creator.expression(field(node, "condition"), call, current), 1, "")
		consequence := creator.expression(field(node, "consequence"), call, current)
		creator.argument(call, consequence, 2, "")
		creator.argument(call, creator.expression(field(node, "alternative"), call, current), 3, "")
		creator.typed(call, creator.typeOf(consequence))
		return call
	case "cast_expression":
		typeName := "ANY"
		var typeNode *ts.Node
		if types := fieldChildren(node, "type"); len(types) > 0 {
			typeNode = types[0]
			typeName = creator.typeText(typeNode)
		}
		call := creator.operator(node, parent, current, "<operator>.cast", code, typeName)
		creator.argument(call, creator.typeRef(typeNode, call, current, creator.text(typeNode), typeName), 1, "")
		creator.argument(call, creator.expression(field(node, "value"), call, current), 2, "")
		return call
	case "instanceof_expression":
		return creator.instanceOf(node, parent, current, code)
	case "field_access":
		return creator.fieldAccessExpression(node, parent, current, code)
	case "array_access":
		call := creator.operator(node, parent, current, "<operator>.indexAccess", code, "ANY")
		array := creator.expression(field(node, "array"), call, current)
		creator.argument(call, array, 1, "")
		creator.argument(call, creator.expression(field(node, "index"), call, current), 2, "")
		creator.typed(call, strings.TrimSuffix(creator.typeOf(array), "[]"))
		return call
	case "method_invocation":
		return creator.methodInvocation(node, parent, current, code)
	case "object_creation_expression":
		return creator.objectCreation(node, parent, current)
	case "array_creation_expression":
		return creator.arrayCreation(node, parent, current, code)
	case "array_initializer":
		return creator.arrayInitializer(node, parent, current, "ANY", code)
	case "lambda_expression":
		return creator.lambda(node, parent, current)
	case "method_reference":
		return creator.methodReference(node, parent, current, code)
	case "class_literal":
		typeName := "java.lang.Class"
		return creator.typeRef(node, parent, current, code, typeName)
	case "switch_expression":
		// javasrc2cpg lowers a switch expression to a MATCH control structure.
		return creator.switchLowering(node, parent, current, "MATCH")
	case "type_identifier", "generic_type", "scoped_type_identifier", "integral_type", "floating_point_type", "boolean_type",
		"array_type", "void_type", "annotated_type":
		return creator.typeRef(node, parent, current, code, creator.typeText(node))
	}
	return creator.unknown(node, parent, current)
}

func (creator *creator) thisType(current *scope) string {
	if current != nil && current.class != nil {
		return current.class.fullName
	}
	if state := creator.currentType(); state != nil {
		return state.info.fullName
	}
	return "ANY"
}

func (creator *creator) superType(current *scope) string {
	if current != nil && current.class != nil && current.class.super != "" {
		return current.class.super
	}
	return "java.lang.Object"
}

// name lowers a simple name: a local or parameter, a field of the enclosing type
// (this.name, or Type.name for a static field, as javasrc2cpg resolves it), a type
// name, or an unresolved identifier.
func (creator *creator) name(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	name := creator.text(node)
	if typeName, ok := current.lookup(name); ok {
		return creator.identifier(node, parent, current, name, typeName)
	}
	for i := len(creator.typeStack) - 1; i >= 0; i-- {
		info := creator.typeStack[i].info
		f, ok := info.fields[name]
		if !ok {
			continue
		}
		switch {
		case f.static:
			return creator.fieldAccessOf(node, parent, current, info.name, info.fullName, name, f.typeName)
		case i == len(creator.typeStack)-1 && current != nil && !current.static:
			return creator.fieldAccessOf(node, parent, current, "this", info.fullName, name, f.typeName)
		}
		return creator.identifier(node, parent, current, name, f.typeName)
	}
	if full, ok := creator.isTypeName(name); ok {
		return creator.identifier(node, parent, current, name, full)
	}
	if class := creator.staticallyImported(name); class != "" && class != "<unresolvedNamespace>" && !isTypeQualifier(node, name) {
		return creator.fieldAccessOf(node, parent, current, class[strings.LastIndexByte(class, '.')+1:], class, name, "ANY")
	}
	return creator.identifier(node, parent, current, name, "ANY")
}

// isTypeQualifier reports whether the name is the object of a field access or method call and reads
// like a type (not an all-upper-case constant), so that an unresolved `Helper` in `Helper.run()` is
// not taken for a statically imported field.
func isTypeQualifier(node *ts.Node, name string) bool {
	parent := node.Parent()
	if parent == nil || (parent.Kind() != "field_access" && parent.Kind() != "method_invocation") {
		return false
	}
	object := field(parent, "object")
	if object == nil || object.StartByte() != node.StartByte() || object.EndByte() != node.EndByte() {
		return false
	}
	return name != strings.ToUpper(name)
}

// fieldAccessOf is object.field where the object is an identifier created here.
func (creator *creator) fieldAccessOf(native *ts.Node, parent graph.Handle, current *scope, objectName, objectType, member, memberType string) graph.Handle {
	call := creator.operator(native, parent, current, "<operator>.fieldAccess", objectName+"."+member, memberType)
	creator.argument(call, creator.identifier(native, call, current, objectName, objectType), 1, "")
	creator.argument(call, creator.fieldIdentifier(native, call, current, member), 2, "")
	return call
}

// selfAccess is fieldAccessOf for generated code, which has no source position.
func (creator *creator) selfAccess(native *ts.Node, parent graph.Handle, current *scope, objectName, objectType, member, memberType string) graph.Handle {
	return creator.fieldAccessOf(native, parent, current, objectName, objectType, member, memberType)
}

func (creator *creator) fieldAccessExpression(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	object := field(node, "object")
	member := creator.text(field(node, "field"))
	// array.length is javasrc2cpg's sizeOf, so that it does not share an access
	// path with array[0].
	call := creator.operator(node, parent, current, "<operator>.fieldAccess", code, "ANY")
	target := creator.expression(object, call, current)
	targetType := creator.typeOf(target)
	if member == "length" && strings.HasSuffix(targetType, "[]") {
		creator.string(call, schema.Name, "<operator>.sizeOf")
		creator.string(call, schema.MethodFullName, "<operator>.sizeOf")
		creator.typed(call, "int")
		creator.argument(call, target, 1, "")
		return call
	}
	creator.argument(call, target, 1, "")
	creator.argument(call, creator.fieldIdentifier(field(node, "field"), call, current, member), 2, "")
	memberType := "ANY"
	if info := creator.byName[targetType]; info != nil {
		if f, ok := info.fields[member]; ok {
			memberType = f.typeName
		}
	}
	creator.typed(call, memberType)
	return call
}

func (creator *creator) assignment(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	name, known := assignmentOperators[creator.text(field(node, "operator"))]
	if !known {
		return creator.unknown(node, parent, current)
	}
	call := creator.operator(node, parent, current, "<operator>."+name, code, "ANY")
	left := creator.expression(field(node, "left"), call, current)
	right := creator.expression(field(node, "right"), call, current)
	creator.argument(call, left, 1, "")
	creator.argument(call, right, 2, "")
	creator.typed(call, creator.typeOf(left))
	return call
}

func (creator *creator) update(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	operator := ""
	post := false
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		switch {
		case !child.IsNamed() && (child.Kind() == "++" || child.Kind() == "--"):
			operator = child.Kind()
			post = i > 0
		}
	}
	name := map[string]string{"++": "Increment", "--": "Decrement"}[operator]
	position := "pre"
	if post {
		position = "post"
	}
	if name == "" {
		return creator.unknown(node, parent, current)
	}
	call := creator.operator(node, parent, current, "<operator>."+position+name, code, "ANY")
	for _, child := range children(node) {
		operand := creator.expression(child, call, current)
		creator.argument(call, operand, 1, "")
		creator.typed(call, creator.typeOf(operand))
	}
	return call
}

func (creator *creator) instanceOf(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	if pattern := field(node, "pattern"); pattern != nil && pattern.Kind() == "record_pattern" {
		return creator.recordInstanceOf(node, pattern, parent, current, code)
	}
	if name := field(node, "name"); name != nil && field(node, "right") != nil {
		var localParent graph.Handle
		if current != nil {
			localParent = current.block
		}
		subject := creator.recordSubjectOf(field(node, "left"), localParent, current)
		check := subject.text + " instanceof " + creator.text(field(node, "right"))
		return creator.typeMatch(node, field(node, "right"), name, subject, check, code, parent, localParent, current)
	}
	call := creator.operator(node, parent, current, "<operator>.instanceOf", code, "boolean")
	creator.argument(call, creator.expression(field(node, "left"), call, current), 1, "")
	if field(node, "pattern") != nil {
		creator.argument(call, creator.unknown(field(node, "pattern"), call, current), 2, "")
		return call
	}
	right := field(node, "right")
	creator.argument(call, creator.typeRef(right, call, current, creator.text(right), creator.typeText(right)), 2, "")
	return call
}

// recordInstanceOf lowers `value instanceof R(...)`; its bindings are LOCALs of the method's body block.
func (creator *creator) recordInstanceOf(node, pattern *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	var localParent graph.Handle
	if current != nil {
		localParent = current.block
	}
	subject := creator.recordSubjectOf(field(node, "left"), localParent, current)
	return creator.recordMatch(pattern, subject, code, parent, localParent, current)
}

// arguments lowers an argument_list into call arguments from index start.
func (creator *creator) arguments(list *ts.Node, call graph.Handle, current *scope, start int32) int {
	count := 0
	for _, argument := range children(list) {
		if creator.err != nil {
			break
		}
		if value := creator.expression(argument, call, current); value != 0 {
			creator.argument(call, value, start+int32(count), "")
			count++
		}
	}
	return count
}

func argumentCount(list *ts.Node) int {
	return len(children(list))
}

// objectMethods are the methods every type inherits from java.lang.Object.
var objectMethods = map[string]bool{
	"getClass": true, "hashCode": true, "equals": true, "clone": true, "toString": true,
	"notify": true, "notifyAll": true, "wait": true, "finalize": true,
}

// staticallyImported returns the class a call of the unqualified method name resolves to
// through a static import, or "" when the name may be a member of the enclosing types.
//
// A method declared in an enclosing type shadows a static import. A single static import names
// its class even in a type with supertypes: importing a name to use it is far likelier than a
// supertype declaring the same name in a file that is not analysed. An on-demand import is used only when nothing can supply the name
// otherwise: no enclosing type declares it, none may inherit it and it is not a method of Object.
func (creator *creator) staticallyImported(name string) string {
	for _, state := range creator.typeStack {
		if len(state.info.methods[name]) > 0 {
			return ""
		}
	}
	if class, ok := creator.staticImports[name]; ok {
		return class
	}
	if len(creator.staticWildcards) == 0 || objectMethods[name] {
		return ""
	}
	for _, state := range creator.typeStack {
		if state.info.inherits {
			return ""
		}
	}
	if len(creator.staticWildcards) == 1 {
		return creator.staticWildcards[0]
	}
	return "<unresolvedNamespace>"
}

// lookupMethod finds a method of the type, or of its enclosing types, declared in
// this file with the name and parameter count.
func lookupMethod(info *typeInfo, name string, count int) (methodInfo, bool) {
	if info == nil {
		return methodInfo{}, false
	}
	var found []methodInfo
	for _, method := range info.methods[name] {
		if method.params == count {
			found = append(found, method)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return methodInfo{}, false
}

func (creator *creator) methodInvocation(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	name := creator.text(field(node, "name"))
	object := field(node, "object")
	arguments := field(node, "arguments")
	count := argumentCount(arguments)
	namespace := ""
	var resolved methodInfo
	found := false
	dispatch := "dynamic"
	var receiver func(call graph.Handle) graph.Handle
	imported := ""
	switch {
	case object == nil:
		// Unqualified: a method of the enclosing types, called on this.
		for i := len(creator.typeStack) - 1; i >= 0 && !found; i-- {
			info := creator.typeStack[i].info
			if method, ok := lookupMethod(info, name, count); ok {
				resolved, found, namespace = method, true, info.fullName
			}
		}
		if !found {
			namespace = creator.thisType(current)
			if imported = creator.staticallyImported(name); imported != "" {
				namespace = imported
			}
		}
		static := found && resolved.static || imported != ""
		if static {
			dispatch = "static"
		} else if current != nil && !current.static {
			receiver = func(call graph.Handle) graph.Handle {
				return creator.identifier(node, call, current, "this", creator.thisType(current))
			}
		}
	case object.Kind() == "super":
		dispatch = "static"
		namespace = creator.superType(current)
		if info := creator.byName[namespace]; info != nil {
			resolved, found = lookupMethod(info, name, count)
		}
		receiver = func(call graph.Handle) graph.Handle { return creator.expression(object, call, current) }
	case object.Kind() == "identifier" && creator.isTypeReference(object, current):
		full, _ := creator.isTypeName(creator.text(object))
		if full == "" {
			full = creator.text(object)
		}
		namespace = full
		dispatch = "static"
		resolved, found = lookupMethod(creator.byName[full], name, count)
		receiver = func(call graph.Handle) graph.Handle {
			return creator.typeRef(object, call, current, creator.text(object), full)
		}
	default:
		namespace = "<unresolvedNamespace>"
		// The receiver's type is known only once it is lowered, below.
		receiver = func(call graph.Handle) graph.Handle { return creator.expression(object, call, current) }
	}
	call := creator.callNode(node, parent, current, code, name)
	var receiverHandle graph.Handle
	if receiver != nil {
		receiverHandle = receiver(call)
		creator.receiver(call, receiverHandle)
	}
	if object != nil && object.Kind() != "super" && namespace == "<unresolvedNamespace>" {
		if typeName := creator.typeOf(receiverHandle); typeName != "ANY" {
			namespace = typeName
			if info := creator.byName[typeName]; info != nil {
				resolved, found = lookupMethod(info, name, count)
				if found && resolved.static {
					dispatch = "static"
				}
			}
		}
	}
	signature := unresolvedSignature(count)
	typeName := "ANY"
	if found {
		signature, typeName = resolved.signature, resolved.ret
	} else if object == nil && imported == "" {
		typeName = creator.agreedReturnType(name, count)
	}
	creator.finishCall(call, namespace+"."+name+":"+signature, signature, typeName, dispatch)
	creator.arguments(arguments, call, current, 1)
	return call
}

// agreedReturnType is the return type of an unqualified call that matches several overloads: the
// declared return type when every overload that could take the arguments declares the same
// resolvable one, else "ANY". Candidates come from the innermost enclosing type that declares a
// method of that name and from its analysed supertypes, in a fixed order, because Java does not
// look at outer types once an inner type has such a member.
func (creator *creator) agreedReturnType(name string, count int) string {
	for i := len(creator.typeStack) - 1; i >= 0; i-- {
		var candidates []methodInfo
		seen := make(map[*typeInfo]bool)
		for info := creator.typeStack[i].info; info != nil && !seen[info]; info = creator.byName[info.super] {
			seen[info] = true
			candidates = append(candidates, info.methods[name]...)
		}
		if len(candidates) == 0 {
			continue
		}
		agreed := ""
		for _, method := range candidates {
			if method.params != count && !(method.variadic && count >= method.params-1) {
				continue
			}
			if !creator.resolvableType(method.ret) || (agreed != "" && agreed != method.ret) {
				return "ANY"
			}
			agreed = method.ret
		}
		if agreed == "" {
			return "ANY"
		}
		return agreed
	}
	return "ANY"
}

// resolvableType reports whether a declared return type names a concrete type: a primitive, an
// array of one, a qualified name or a type declared in this file; not a type variable or "ANY".
func (creator *creator) resolvableType(typeName string) bool {
	typeName = strings.TrimSuffix(typeName, "[]")
	return isPrimitive(typeName) || strings.Contains(typeName, ".") || creator.byName[typeName] != nil
}

// isTypeReference reports whether an identifier names a type rather than a
// variable: it is not in scope as a variable or field, and it is a type declared,
// imported or in java.lang, or starts with an upper-case letter.
func (creator *creator) isTypeReference(node *ts.Node, current *scope) bool {
	name := creator.text(node)
	if _, ok := current.lookup(name); ok {
		return false
	}
	for _, state := range creator.typeStack {
		if _, ok := state.info.fields[name]; ok {
			return false
		}
	}
	if _, ok := creator.isTypeName(name); ok {
		return true
	}
	return name != "" && name[0] >= 'A' && name[0] <= 'Z'
}

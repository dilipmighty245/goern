//go:build cgo

package java

import (
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// fieldChildren are the children of a node that carry a field name.
func fieldChildren(node *ts.Node, name string) []*ts.Node {
	var result []*ts.Node
	for i := uint(0); i < node.ChildCount(); i++ {
		if node.FieldNameForChild(uint32(i)) == name {
			if child := node.Child(i); !isComment(child) {
				result = append(result, child)
			}
		}
	}
	return result
}

// declaredType is the type of one variable of a declaration: the declared type
// with the dimensions after the name, and for "var" the type of the initializer
// when it is evident from its syntax.
func (creator *creator) declaredType(typeNode, declarator *ts.Node) string {
	typeName := creator.typeText(typeNode) + strings.Repeat("[]", dimensions(creator, declarator))
	if typeName != "ANY" {
		return typeName
	}
	value := field(declarator, "value")
	for value != nil && value.Kind() == "parenthesized_expression" {
		if inner := children(value); len(inner) > 0 {
			value = inner[0]
		} else {
			break
		}
	}
	if value == nil {
		return "ANY"
	}
	switch value.Kind() {
	case "object_creation_expression":
		if field(value, "type") != nil && childOfKind(value, "class_body") == nil {
			return creator.typeText(field(value, "type"))
		}
	case "string_literal":
		return "java.lang.String"
	case "decimal_integer_literal":
		return literalType("decimal_integer_literal", creator.text(value))
	case "true", "false":
		return "boolean"
	case "character_literal":
		return "char"
	}
	return "ANY"
}

// statementList lowers statements into a block. The LOCAL nodes of the block's own
// variable declarations come first, as in javasrc2cpg; the assignments stay in place.
func (creator *creator) statementList(nodes []*ts.Node, parent graph.Handle, current *scope) {
	creator.declareLocals(nodes, parent, current)
	for _, node := range nodes {
		if creator.err != nil {
			return
		}
		creator.statement(node, parent, current)
	}
}

// declareLocals declares the LOCALs of the local variable declarations among nodes in parent, once.
func (creator *creator) declareLocals(nodes []*ts.Node, parent graph.Handle, current *scope) {
	for _, node := range nodes {
		if node.Kind() != "local_variable_declaration" || creator.hoisted[node.Id()] {
			continue
		}
		typeNode := field(node, "type")
		for _, declarator := range children(node) {
			if declarator.Kind() == "variable_declarator" {
				name := creator.text(field(declarator, "name"))
				creator.local(declarator, parent, current, name, creator.declaredType(typeNode, declarator))
			}
		}
		creator.hoisted[node.Id()] = true
	}
}

// blockStatement lowers a { } block as a BLOCK node.
func (creator *creator) blockStatement(node *ts.Node, parent graph.Handle, current *scope, code string, prefix func(graph.Handle)) graph.Handle {
	block := creator.block(node, parent, current, code)
	current.push()
	if prefix != nil {
		prefix(block)
	}
	creator.statementList(children(node), block, current)
	current.pop()
	return block
}

// wrapBlock lowers a loop or branch body as a BLOCK whether or not it has braces.
func (creator *creator) wrapBlock(node *ts.Node, parent graph.Handle, current *scope, prefix func(graph.Handle)) graph.Handle {
	if node == nil {
		return 0
	}
	if node.Kind() == "block" {
		return creator.blockStatement(node, parent, current, "", prefix)
	}
	block := creator.block(node, parent, current, "")
	current.push()
	if prefix != nil {
		prefix(block)
	}
	creator.statement(node, block, current)
	current.pop()
	return block
}

func (creator *creator) control(node *ts.Node, parent graph.Handle, current *scope, kind, code string) graph.Handle {
	handle := creator.add(schema.ControlStructure, node, parent, current, code)
	creator.string(handle, schema.ControlStructureType, kind)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	return handle
}

// headerCode is the text of a statement before its body.
func (creator *creator) headerCode(node, body *ts.Node) string {
	if body == nil || body.StartByte() < node.StartByte() {
		return strings.TrimSpace(creator.text(node))
	}
	return strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
}

func (creator *creator) condition(node *ts.Node, handle graph.Handle, current *scope) {
	if node == nil {
		return
	}
	creator.edge(schema.Condition, handle, creator.expression(node, handle, current))
}

func (creator *creator) statement(node *ts.Node, parent graph.Handle, current *scope) {
	if node == nil || creator.err != nil || isComment(node) {
		return
	}
	if !creator.enter() {
		creator.leave()
		creator.unknownLeaf(node, parent, current)
		return
	}
	defer creator.leave()
	if node.IsMissing() {
		creator.unknownLeaf(node, parent, current)
		return
	}
	switch node.Kind() {
	case ";":
	case "block":
		creator.blockStatement(node, parent, current, "", nil)
	case "local_variable_declaration":
		creator.localDeclaration(node, parent, current)
	case "expression_statement":
		for _, child := range children(node) {
			creator.expressionStatement(child, parent, current)
		}
	case "return_statement":
		handle := creator.add(schema.Return, node, parent, current, creator.text(node))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		for _, child := range children(node) {
			creator.argument(handle, creator.expression(child, handle, current), 1, "")
		}
	case "if_statement":
		creator.ifStatement(node, parent, current)
	case "while_statement", "do_statement":
		kind := "WHILE"
		if node.Kind() == "do_statement" {
			kind = "DO"
		}
		code := creator.headerCode(node, field(node, "body"))
		if kind == "DO" {
			code = "do {...} while " + creator.text(field(node, "condition"))
		}
		handle := creator.control(node, parent, current, kind, code)
		creator.condition(field(node, "condition"), handle, current)
		creator.wrapBlock(field(node, "body"), handle, current, nil)
	case "for_statement":
		creator.forStatement(node, parent, current)
	case "enhanced_for_statement":
		creator.enhancedFor(node, parent, current)
	case "switch_expression":
		creator.switchLowering(node, parent, current, "SWITCH")
	case "try_statement", "try_with_resources_statement":
		creator.tryStatement(node, parent, current)
	case "throw_statement":
		handle := creator.control(node, parent, current, "THROW", creator.text(node))
		for _, child := range children(node) {
			creator.argument(handle, creator.expression(child, handle, current), 1, "")
		}
	case "break_statement", "continue_statement":
		kind := "BREAK"
		if node.Kind() == "continue_statement" {
			kind = "CONTINUE"
		}
		handle := creator.control(node, parent, current, kind, creator.text(node))
		for _, label := range children(node) {
			target := creator.add(schema.JumpLabel, label, handle, current, creator.text(label))
			creator.string(target, schema.Name, creator.text(label))
		}
	case "labeled_statement":
		parts := children(node)
		if len(parts) == 0 {
			return
		}
		label := creator.text(parts[0])
		target := creator.add(schema.JumpTarget, parts[0], parent, current, label)
		creator.string(target, schema.Name, label)
		creator.string(target, schema.ParserTypeName, node.Kind())
		for _, child := range parts[1:] {
			creator.statement(child, parent, current)
		}
	case "synchronized_statement":
		block := creator.block(node, parent, current, "")
		creator.modifier(nil, block, "SYNCHRONIZED")
		for _, child := range children(node) {
			if child.Kind() == "block" {
				creator.statement(child, block, current)
			} else {
				creator.expression(child, block, current)
			}
		}
	case "assert_statement":
		call := creator.add(schema.Call, node, parent, current, creator.text(node))
		creator.string(call, schema.Name, "assert")
		creator.string(call, schema.MethodFullName, "assert")
		creator.byteValue(call, schema.DispatchType, schema.StaticDispatch)
		creator.string(call, schema.ParserTypeName, node.Kind())
		creator.typed(call, "void")
		for i, child := range children(node) {
			creator.argument(call, creator.expression(child, call, current), int32(i+1), "")
		}
	case "explicit_constructor_invocation":
		creator.explicitConstructorInvocation(node, parent, current)
	case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration", "annotation_type_declaration":
		creator.typeDecl(node, creator.enclosingTypeHandle(parent), current)
	default:
		// A statement kind without a lowering (yield, an ERROR region, a
		// declaration in an unexpected place): kept as UNKNOWN, children lowered.
		creator.expressionStatement(node, parent, current)
	}
}

func (creator *creator) enclosingTypeHandle(fallback graph.Handle) graph.Handle {
	if state := creator.currentType(); state != nil {
		return state.handle
	}
	return fallback
}

// expressionStatement lowers an expression used as a statement. "x = new T(...)"
// becomes the assignment of the alloc and the <init> call, as javasrc2cpg does.
func (creator *creator) expressionStatement(node *ts.Node, parent graph.Handle, current *scope) {
	if node.Kind() == "assignment_expression" && creator.text(field(node, "operator")) == "=" {
		if right := field(node, "right"); right != nil && right.Kind() == "object_creation_expression" {
			left := field(node, "left")
			target := func(parent graph.Handle) graph.Handle { return creator.expression(left, parent, current) }
			creator.assignValue(node, right, "", parent, current, target, creator.text(node))
			return
		}
	}
	creator.expression(node, parent, current)
}

func (creator *creator) localDeclaration(node *ts.Node, parent graph.Handle, current *scope) {
	typeNode := field(node, "type")
	hoisted := creator.hoisted[node.Id()]
	for _, declarator := range children(node) {
		if declarator.Kind() != "variable_declarator" {
			if declarator.Kind() != "modifiers" && (typeNode == nil || declarator.Id() != typeNode.Id()) {
				creator.unknown(declarator, parent, current)
			}
			continue
		}
		name := creator.text(field(declarator, "name"))
		typeName := creator.declaredType(typeNode, declarator)
		if !hoisted {
			creator.local(declarator, parent, current, name, typeName)
		}
		value := field(declarator, "value")
		if value == nil {
			continue
		}
		target := func(parent graph.Handle) graph.Handle {
			return creator.identifier(declarator, parent, current, name, typeName)
		}
		creator.assignValue(declarator, value, typeName, parent, current, target, creator.text(declarator))
	}
}

// assignValue lowers "target = value": an assignment call, or for a class instance
// creation the alloc assigned to the target followed by the <init> call.
func (creator *creator) assignValue(native, value *ts.Node, typeName string, parent graph.Handle, current *scope, target func(graph.Handle) graph.Handle, code string) {
	if value.Kind() == "object_creation_expression" {
		creator.allocAndInit(value, field(value, "type"), field(value, "arguments"), childOfKind(value, "class_body"), "", parent, current, target, code)
		return
	}
	assignment := creator.operator(native, parent, current, "<operator>.assignment", code, typeName)
	creator.argument(assignment, target(assignment), 1, "")
	var rhs graph.Handle
	if value.Kind() == "array_initializer" {
		rhs = creator.arrayInitializer(value, assignment, current, typeName, creator.text(value))
	} else {
		rhs = creator.expression(value, assignment, current)
	}
	creator.argument(assignment, rhs, 2, "")
	if typeName == "" || typeName == "ANY" {
		creator.typed(assignment, creator.typeOf(rhs))
	}
}

func (creator *creator) ifStatement(node *ts.Node, parent graph.Handle, current *scope) {
	handle := creator.control(node, parent, current, "IF", creator.headerCode(node, field(node, "consequence")))
	creator.condition(field(node, "condition"), handle, current)
	creator.wrapBlock(field(node, "consequence"), handle, current, nil)
	if alternative := field(node, "alternative"); alternative != nil {
		other := creator.add(schema.ControlStructure, alternative, handle, current, "else")
		creator.string(other, schema.ControlStructureType, "ELSE")
		creator.string(other, schema.ParserTypeName, alternative.Kind())
		if alternative.Kind() == "if_statement" {
			creator.statement(alternative, other, current)
		} else {
			creator.wrapBlock(alternative, other, current, nil)
		}
	}
}

func (creator *creator) forStatement(node *ts.Node, parent graph.Handle, current *scope) {
	handle := creator.control(node, parent, current, "FOR", creator.headerCode(node, field(node, "body")))
	current.push()
	defer current.pop()
	for _, initializer := range fieldChildren(node, "init") {
		if initializer.Kind() == "local_variable_declaration" {
			creator.localDeclaration(initializer, handle, current)
		} else {
			creator.expression(initializer, handle, current)
		}
	}
	creator.condition(field(node, "condition"), handle, current)
	if field(node, "condition") == nil {
		// Leave the condition's slot empty, as javasrc2cpg does (the child orders of a
		// for statement are init, condition, update, body): without it a statement with
		// no condition cannot tell its initializers from its updates.
		creator.orders[handle-1]++
	}
	for _, update := range fieldChildren(node, "update") {
		creator.expression(update, handle, current)
	}
	creator.wrapBlock(field(node, "body"), handle, current, nil)
}

// enhancedFor is javasrc2cpg's lowering. Over an array (known from the declared
// type of the iterable) it is a FOR with a $idxN counter, the length as sizeOf and
// indexAccess; over anything else a $iterLocalN iterator from iterator() and a
// FOR whose condition is hasNext() and whose body starts with item = next().
func (creator *creator) enhancedFor(node *ts.Node, parent graph.Handle, current *scope) {
	current.push()
	defer current.pop()
	iterable := field(node, "value")
	itemName := creator.text(field(node, "name"))
	itemType := creator.typeText(field(node, "type")) + strings.Repeat("[]", dimensions(creator, node))
	iterableType := creator.iterableType(iterable, current)
	if strings.HasSuffix(iterableType, "[]") {
		creator.arrayLoop(node, iterable, iterableType, itemName, itemType, parent, current)
		return
	}
	creator.iteratorLoop(node, iterable, iterableType, itemName, itemType, parent, current)
}

// iterableType is the type of the iterable expression when its syntax makes it
// known: a variable, a field, an array creation, or a cast.
func (creator *creator) iterableType(node *ts.Node, current *scope) string {
	switch node.Kind() {
	case "identifier":
		name := creator.text(node)
		if typeName, ok := current.lookup(name); ok {
			return typeName
		}
		for i := len(creator.typeStack) - 1; i >= 0; i-- {
			if f, ok := creator.typeStack[i].info.fields[name]; ok {
				return f.typeName
			}
		}
	case "field_access":
		if object := field(node, "object"); object != nil && object.Kind() == "this" {
			if state := creator.currentType(); state != nil {
				return state.info.fields[creator.text(field(node, "field"))].typeName
			}
		}
	case "array_creation_expression":
		return creator.arrayCreationType(node)
	case "parenthesized_expression":
		if inner := children(node); len(inner) > 0 {
			return creator.iterableType(inner[0], current)
		}
	case "cast_expression":
		if types := fieldChildren(node, "type"); len(types) > 0 {
			return creator.typeText(types[0])
		}
	}
	return "ANY"
}

func (creator *creator) itemLocal(node *ts.Node, block graph.Handle, current *scope, name, typeName string) {
	creator.local(node, block, current, name, typeName)
}

func (creator *creator) arrayLoop(node, iterable *ts.Node, iterableType, itemName, itemType string, parent graph.Handle, current *scope) {
	source := ""
	sourceType := iterableType
	if iterable.Kind() == "identifier" {
		source = creator.text(iterable)
	} else {
		source = "$iterLocal" + strconv.Itoa(creator.iterators)
		creator.iterators++
		creator.local(iterable, parent, current, source, iterableType)
		assignment := creator.operator(iterable, parent, current, "<operator>.assignment", creator.text(iterable), iterableType)
		creator.argument(assignment, creator.identifier(iterable, assignment, current, source, iterableType), 1, "")
		creator.argument(assignment, creator.expression(iterable, assignment, current), 2, "")
	}
	index := "$idx" + strconv.Itoa(creator.indexes)
	creator.indexes++
	creator.local(node, parent, current, index, "int")
	loop := creator.control(node, parent, current, "FOR", "for ("+creator.text(field(node, "type"))+" "+itemName+" : "+creator.text(iterable)+")")
	// Initializer: int $idx0 = 0
	initial := creator.operator(node, loop, current, "<operator>.assignment", "int "+index+" = 0", "int")
	creator.argument(initial, creator.identifier(node, initial, current, index, "int"), 1, "")
	creator.argument(initial, creator.literal(node, initial, current, "0", "int"), 2, "")
	// Condition: $idx0 < arr.length, the length as sizeOf like javasrc2cpg.
	compare := creator.operator(node, loop, current, "<operator>.lessThan", index+" < "+source+".length", "boolean")
	creator.argument(compare, creator.identifier(node, compare, current, index, "int"), 1, "")
	size := creator.operator(node, compare, current, "<operator>.sizeOf", source+".length", "int")
	creator.argument(size, creator.identifier(node, size, current, source, sourceType), 1, "")
	creator.argument(compare, size, 2, "")
	creator.edge(schema.Condition, loop, compare)
	// Update: $idx0++
	update := creator.operator(node, loop, current, "<operator>.postIncrement", index+"++", "int")
	creator.argument(update, creator.identifier(node, update, current, index, "int"), 1, "")
	creator.wrapBlock(field(node, "body"), loop, current, func(block graph.Handle) {
		creator.itemLocal(node, block, current, itemName, itemType)
		assignment := creator.operator(node, block, current, "<operator>.assignment", "", itemType)
		creator.argument(assignment, creator.identifier(node, assignment, current, itemName, itemType), 1, "")
		access := creator.operator(node, assignment, current, "<operator>.indexAccess", "", strings.TrimSuffix(sourceType, "[]"))
		creator.argument(access, creator.identifier(node, access, current, source, sourceType), 1, "")
		creator.argument(access, creator.identifier(node, access, current, index, "int"), 2, "")
		creator.argument(assignment, access, 2, "")
	})
}

// callNode creates a method call; finishCall sets what is known only after its
// receiver and arguments are lowered.
func (creator *creator) callNode(native *ts.Node, parent graph.Handle, current *scope, code, name string) graph.Handle {
	call := creator.add(schema.Call, native, parent, current, code)
	creator.string(call, schema.Name, name)
	if native != nil {
		creator.string(call, schema.ParserTypeName, native.Kind())
	}
	return call
}

func (creator *creator) finishCall(call graph.Handle, fullName, signature, typeName, dispatch string) {
	creator.string(call, schema.MethodFullName, fullName)
	creator.string(call, schema.Signature, signature)
	if dispatch == "static" {
		creator.byteValue(call, schema.DispatchType, schema.StaticDispatch)
	} else {
		creator.byteValue(call, schema.DispatchType, schema.DynamicDispatch)
	}
	creator.typed(call, typeName)
}

// methodCall is a call whose full name is already known.
func (creator *creator) methodCall(native *ts.Node, parent graph.Handle, current *scope, code, name, fullName, signature, typeName, dispatch string) graph.Handle {
	call := creator.callNode(native, parent, current, code, name)
	creator.finishCall(call, fullName, signature, typeName, dispatch)
	return call
}

func (creator *creator) receiver(call, receiver graph.Handle) {
	creator.argument(call, receiver, 0, "")
	creator.edge(schema.Receiver, call, receiver)
}

func (creator *creator) iteratorLoop(node, iterable *ts.Node, iterableType, itemName, itemType string, parent graph.Handle, current *scope) {
	iterator := "$iterLocal" + strconv.Itoa(creator.iterators)
	creator.iterators++
	const iteratorType = "java.util.Iterator"
	creator.local(node, parent, current, iterator, iteratorType)
	assignment := creator.operator(iterable, parent, current, "<operator>.assignment", creator.text(iterable), iteratorType)
	creator.argument(assignment, creator.identifier(iterable, assignment, current, iterator, iteratorType), 1, "")
	namespace := "<unresolvedNamespace>"
	if iterableType != "ANY" {
		namespace = iterableType
	}
	signature := iteratorType + "()"
	call := creator.methodCall(iterable, assignment, current, creator.text(iterable), "iterator", namespace+".iterator:"+signature, signature, iteratorType, "dynamic")
	creator.receiver(call, creator.expression(iterable, call, current))
	creator.argument(assignment, call, 2, "")

	loop := creator.control(node, parent, current, "FOR", "for ("+creator.text(field(node, "type"))+" "+itemName+" : "+creator.text(iterable)+")")
	hasNext := creator.methodCall(node, loop, current, creator.text(node), "hasNext", iteratorType+".hasNext:boolean()", "boolean()", "boolean", "dynamic")
	creator.receiver(hasNext, creator.identifier(node, hasNext, current, iterator, iteratorType))
	creator.edge(schema.Condition, loop, hasNext)
	creator.wrapBlock(field(node, "body"), loop, current, func(block graph.Handle) {
		creator.itemLocal(node, block, current, itemName, itemType)
		item := creator.operator(node, block, current, "<operator>.assignment", "", itemType)
		creator.argument(item, creator.identifier(node, item, current, itemName, itemType), 1, "")
		next := creator.methodCall(node, item, current, creator.text(node), "next", iteratorType+".next:java.lang.Object()", "java.lang.Object()", "java.lang.Object", "dynamic")
		creator.receiver(next, creator.identifier(node, next, current, iterator, iteratorType))
		creator.argument(item, next, 2, "")
	})
}

// switchEntry lowers the labels of one case and then its statements, which a pattern label wraps in
// the IF of its match.
func (creator *creator) switchEntry(entry *ts.Node, subject *recordSubject, block graph.Handle, current *scope, rule bool) {
	var statements []*ts.Node
	var pattern, guard *ts.Node
	for _, part := range children(entry) {
		if part.Kind() == "switch_label" {
			if found, condition := creator.switchLabel(part, block, current, rule); found != nil {
				pattern, guard = found, condition
			}
		} else {
			statements = append(statements, part)
		}
	}
	if pattern != nil && len(statements) > 0 {
		creator.patternEntry(pattern, guard, subject, statements, block, current, rule)
		return
	}
	creator.statementList(statements, block, current)
}

// switchStatement lowers a switch as javasrc2cpg does: a SWITCH whose body is a flat
// BLOCK of JUMP_TARGET nodes (name "case" or "default", code the label) each
// followed by the label's expression and the statements it guards.
func (creator *creator) switchLowering(node *ts.Node, parent graph.Handle, current *scope, kind string) graph.Handle {
	selector := field(node, "condition")
	handle := creator.control(node, parent, current, kind, "switch"+creator.text(selector))
	body := field(node, "body")
	// With a pattern label the selector is matched by every pattern case: a name is referred to by
	// name, any other expression is evaluated once, as the condition of the switch, into a temporary.
	var subject *recordSubject
	var temporary recordSubject
	if hasPatternLabel(body) {
		value := selector
		if value != nil && value.Kind() == "parenthesized_expression" {
			if inner := children(value); len(inner) == 1 {
				value = inner[0]
			}
		}
		if value != nil {
			temporary = creator.recordSubjectOf(value, 0, current)
			if value.Kind() != "identifier" {
				creator.edge(schema.Condition, handle, temporary.first(handle))
				temporary.first = temporary.ref
			} else {
				creator.condition(selector, handle, current)
			}
			subject = &temporary
		}
	}
	if subject == nil {
		creator.condition(selector, handle, current)
	}
	block := creator.block(body, handle, current, "")
	if subject != nil && subject.temporary != "" {
		var none recordPlan
		creator.patternLocalNode(selector, block, current, subject.temporary, subject.typeName, &none, false)
	}
	current.push()
	defer current.pop()
	if body == nil {
		return handle
	}
	for _, entry := range children(body) {
		switch entry.Kind() {
		case "switch_block_statement_group":
			creator.switchEntry(entry, subject, block, current, false)
		case "switch_rule":
			creator.switchEntry(entry, subject, block, current, true)
		default:
			creator.unknown(entry, block, current)
		}
	}
	return handle
}

// switchLabel lowers one label. The last JUMP_TARGET of the label of an arrow rule
// ("case 1, 2 -> ...") has the parser type switch_rule: the rule ends there, with no
// fall-through into the next one.
func (creator *creator) switchLabel(label *ts.Node, block graph.Handle, current *scope, rule bool) (pattern, guard *ts.Node) {
	var values []*ts.Node
	isDefault := true
	for _, part := range children(label) {
		switch part.Kind() {
		case "guard":
			guard = part
		default:
			values = append(values, part)
			isDefault = false
		}
	}
	kind := label.Kind()
	if isDefault {
		if rule {
			kind = "switch_rule"
		}
		target := creator.add(schema.JumpTarget, label, block, current, "default")
		creator.string(target, schema.Name, "default")
		creator.string(target, schema.ParserTypeName, kind)
		return nil, nil
	}
	for position, value := range values {
		kind := label.Kind()
		if rule && position == len(values)-1 {
			kind = "switch_rule"
		}
		target := creator.add(schema.JumpTarget, label, block, current, creator.text(value))
		creator.string(target, schema.Name, "case")
		creator.string(target, schema.ParserTypeName, kind)
		if value.Kind() == "pattern" {
			pattern = value
			continue
		}
		creator.expression(value, block, current)
	}
	return pattern, guard
}

// hasPatternLabel reports whether a switch body has a case with a pattern.
func hasPatternLabel(body *ts.Node) bool {
	if body == nil {
		return false
	}
	for _, entry := range children(body) {
		for _, part := range children(entry) {
			if part.Kind() != "switch_label" {
				continue
			}
			for _, value := range children(part) {
				if value.Kind() == "pattern" {
					return true
				}
			}
		}
	}
	return false
}

// patternEntry lowers the statements of a case whose label is a pattern as javasrc2cpg does: an IF
// on the match of the selector (the bindings are LOCALs at the start of the entry), around an IF on
// the guard, if there is one, around the statements. In the colon form the variables the statements
// declare belong to the whole switch block, so they are declared there, not in the entry.
func (creator *creator) patternEntry(pattern, guard *ts.Node, subject *recordSubject, statements []*ts.Node, block graph.Handle, current *scope, rule bool) {
	if !rule {
		creator.declareLocals(statements, block, current)
	}
	entry := creator.block(pattern, block, current, "")
	current.push()
	defer current.pop()
	matched := children(pattern)
	if subject == nil || len(matched) != 1 {
		creator.unknown(pattern, entry, current)
		creator.statementList(statements, entry, current)
		return
	}
	code := "if (" + creator.text(pattern) + ")"
	test := creator.control(pattern, entry, current, "IF", code)
	var condition graph.Handle
	switch matched[0].Kind() {
	case "record_pattern":
		condition = creator.recordMatch(matched[0], *subject, creator.text(matched[0]), test, entry, current)
	case "type_pattern":
		var typeNode, nameNode *ts.Node
		for _, part := range children(matched[0]) {
			if part.Kind() == "identifier" {
				nameNode = part
			} else {
				typeNode = part
			}
		}
		if typeNode == nil || nameNode == nil {
			condition = creator.unknown(matched[0], test, current)
		} else {
			check := subject.text + " instanceof " + creator.text(typeNode)
			condition = creator.typeMatch(matched[0], typeNode, nameNode, *subject, check, creator.text(matched[0]), test, entry, current)
		}
	default:
		condition = creator.unknown(matched[0], test, current)
	}
	creator.edge(schema.Condition, test, condition)
	body := creator.block(pattern, test, current, "")
	if guard == nil {
		creator.statementList(statements, body, current)
		return
	}
	guardCode := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(creator.text(guard)), "when"))
	check := creator.control(guard, body, current, "IF", "if ("+guardCode+")")
	for _, expression := range children(guard) {
		creator.edge(schema.Condition, check, creator.expression(expression, check, current))
	}
	inner := creator.block(guard, check, current, "")
	creator.statementList(statements, inner, current)
}

func (creator *creator) tryStatement(node *ts.Node, parent graph.Handle, current *scope) {
	current.push()
	defer current.pop()
	if resources := field(node, "resources"); resources != nil {
		for _, resource := range children(resources) {
			if resource.Kind() != "resource" {
				creator.expression(resource, parent, current)
				continue
			}
			value := field(resource, "value")
			if name := field(resource, "name"); name != nil && field(resource, "type") != nil {
				typeName := creator.declaredType(field(resource, "type"), resource)
				creator.local(resource, parent, current, creator.text(name), typeName)
				target := func(parent graph.Handle) graph.Handle {
					return creator.identifier(name, parent, current, creator.text(name), typeName)
				}
				creator.assignValue(resource, value, typeName, parent, current, target, creator.text(resource))
			} else {
				for _, part := range children(resource) {
					creator.expression(part, parent, current)
				}
			}
		}
	}
	handle := creator.control(node, parent, current, "TRY", "try")
	creator.blockStatement(field(node, "body"), handle, current, "try", nil)
	for _, clause := range children(node) {
		switch clause.Kind() {
		case "catch_clause":
			catch := creator.add(schema.ControlStructure, clause, handle, current, "catch")
			creator.string(catch, schema.ControlStructureType, "CATCH")
			creator.string(catch, schema.ParserTypeName, clause.Kind())
			creator.blockStatement(field(clause, "body"), catch, current, "", func(block graph.Handle) {
				if parameter := childOfKind(clause, "catch_formal_parameter"); parameter != nil {
					typeName := "ANY"
					if types := childOfKind(parameter, "catch_type"); types != nil {
						if first := children(types); len(first) > 0 {
							typeName = creator.typeText(first[0])
						}
					}
					creator.local(parameter, block, current, creator.text(field(parameter, "name")), typeName)
				}
			})
		case "finally_clause":
			finally := creator.add(schema.ControlStructure, clause, handle, current, "finally")
			creator.string(finally, schema.ControlStructureType, "FINALLY")
			creator.string(finally, schema.ParserTypeName, clause.Kind())
			if body := childOfKind(clause, "block"); body != nil {
				creator.blockStatement(body, finally, current, "finally", nil)
			}
		}
	}
}

// explicitConstructorInvocation lowers this(...) and super(...): an <init> call on
// the implicit this, as javasrc2cpg does.
func (creator *creator) explicitConstructorInvocation(node *ts.Node, parent graph.Handle, current *scope) {
	state := creator.currentType()
	if state == nil {
		creator.unknown(node, parent, current)
		return
	}
	target := state.info.fullName
	if creator.text(field(node, "constructor")) == "super" {
		target = "java.lang.Object"
		if state.info.super != "" {
			target = state.info.super
		}
	}
	arguments := field(node, "arguments")
	count := 0
	if arguments != nil {
		count = len(children(arguments))
	}
	fullName, signature := creator.initName(target, count)
	call := creator.methodCall(node, parent, current, creator.text(node), "<init>", fullName, signature, "void", "static")
	this := creator.identifier(node, call, current, "this", target)
	creator.receiver(call, this)
	creator.arguments(arguments, call, current, 1)
}

// initName is the full name and signature of a constructor call of a type with
// the given argument count: resolved against the constructors declared in the
// file when exactly one has that many parameters.
func (creator *creator) initName(typeName string, count int) (fullName, signature string) {
	if info := creator.byName[typeName]; info != nil {
		var match []methodInfo
		for _, constructor := range info.methods["<init>"] {
			if constructor.params == count {
				match = append(match, constructor)
			}
		}
		if len(match) == 1 {
			return match[0].fullName, match[0].signature
		}
		if len(info.methods["<init>"]) == 0 && count == 0 {
			return typeName + ".<init>:void()", "void()"
		}
	}
	if count == 0 {
		return typeName + ".<init>:void()", "void()"
	}
	signature = unresolvedSignature(count)
	return typeName + ".<init>:" + signature, signature
}

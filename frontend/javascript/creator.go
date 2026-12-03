//go:build cgo

package javascript

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/treesitter"
)

func Available() bool { return true }

const (
	anyType         = "ANY"
	arrayFactory    = "__ecma.Array.factory"
	unknownFullName = "<unknownFullName>"
	maxCodeLength   = 1000
	maxDepth        = 512
)

func lowerFile(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	run := func(lower func(*ts.Node) error) error { return treesitter.WithJavaScript(ctx, source, lower) }
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".ts", ".mts", ".cts":
		run = func(lower func(*ts.Node) error) error { return treesitter.WithTypeScript(ctx, source, false, lower) }
	case ".tsx":
		run = func(lower func(*ts.Node) error) error { return treesitter.WithTypeScript(ctx, source, true, lower) }
	}
	return run(func(root *ts.Node) error {
		meter := newBudget(output, int64(len(source)))
		creator := &creator{ctx: ctx, output: meter, budget: meter, filename: filename, source: source,
			used: make(map[string]int), fullNames: make(map[string]bool),
			functions: make(map[uintptr]functionName), typeDecls: make(map[string]graph.Handle)}
		creator.lower(root)
		return creator.err
	})
}

// gen creates one node below the given AST parent and returns it, or 0.
type gen func(parent graph.Handle) graph.Handle

type parentRef struct {
	handle   graph.Handle
	kind     schema.NodeKind
	fullName string
}

type functionName struct{ name, fullName string }

// creator lowers one file. Like jssrc2cpg's AstCreator it keeps the stack of the
// AST parents of methods and type declarations, the stack of blocks that receive
// LOCAL nodes, and the scope path that forms full names.
type creator struct {
	ctx      context.Context
	output   frontend.Builder
	budget   *budget
	marked   bool
	filename string
	source   []byte
	file     graph.Handle
	orders   []uint32
	depth    int
	err      error

	methods []graph.Handle // the methods being lowered: CONTAINS edges start at the innermost
	parents []parentRef    // methodAstParentStack
	blocks  []graph.Handle // localAstParentStack
	path    []string       // names of the enclosing methods and classes

	used      map[string]int // generated variable names: _tmp_0, _tmp_1, ...
	fullNames map[string]bool
	functions map[uintptr]functionName
	typeDecls map[string]graph.Handle // the TYPE_DECL created for each function, by full name

	closures, anonymousClasses int
}

func (creator *creator) check(err error) {
	if creator.err == nil {
		creator.err = err
	}
}

func (creator *creator) text(node *ts.Node) string {
	if node == nil {
		return ""
	}
	return string(creator.source[node.StartByte():node.EndByte()])
}

// code is the text of a node as the code of a CPG node, shortened as Joern does.
func (creator *creator) code(node *ts.Node) string { return shorten(creator.text(node)) }

func shorten(code string) string { return shortenTo(code, maxCodeLength) }

func shortenTo(code string, limit int) string {
	if len(code) <= limit {
		return code
	}
	cut := limit - 3
	for cut > 0 && !utf8.RuneStart(code[cut]) {
		cut--
	}
	return code[:cut] + "..."
}

func field(node *ts.Node, name string) *ts.Node {
	if node == nil {
		return nil
	}
	return node.ChildByFieldName(name)
}

// named are the named children of a node without comments.
func named(node *ts.Node) []*ts.Node {
	if node == nil {
		return nil
	}
	var children []*ts.Node
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if child := node.NamedChild(i); child.Kind() != "comment" {
			children = append(children, child)
		}
	}
	return children
}

func same(left, right *ts.Node) bool {
	return left != nil && right != nil && left.Id() == right.Id()
}

func (creator *creator) string(node graph.Handle, key schema.StringProperty, value string) {
	if creator.err == nil && node != 0 && value != "" {
		creator.check(creator.output.SetString(node, key, value))
	}
}

func (creator *creator) edge(kind schema.EdgeKind, source, target graph.Handle) {
	if creator.err == nil && source != 0 && target != 0 {
		creator.check(creator.output.AddEdge(kind, source, target))
	}
}

func (creator *creator) add(kind schema.NodeKind, native *ts.Node, parent graph.Handle, code string) graph.Handle {
	if creator.err != nil {
		return 0
	}
	creator.check(creator.ctx.Err())
	if creator.err != nil || creator.budget.spent() {
		return 0
	}
	node, err := creator.output.AddNode(kind)
	creator.check(err)
	if err != nil {
		return 0
	}
	creator.orders = append(creator.orders, 0)
	creator.string(node, schema.Filename, creator.filename)
	creator.string(node, schema.Code, code)
	if native != nil {
		first, end := native.StartPosition(), native.EndPosition()
		if end.Column > 0 {
			end.Column--
		} else if native.EndByte() > native.StartByte() {
			end.Row--
			prefix := creator.source[:native.EndByte()-1]
			end.Column = uint(len(prefix) - bytes.LastIndexByte(prefix, '\n') - 1)
		}
		for _, property := range []struct {
			key   schema.UintProperty
			value uint
		}{{schema.LineNumber, first.Row + 1}, {schema.ColumnNumber, first.Column + 1},
			{schema.LineNumberEnd, end.Row + 1}, {schema.ColumnNumberEnd, end.Column + 1}} {
			creator.check(creator.output.SetUint(node, property.key, uint32(property.value)))
		}
	}
	if parent != 0 {
		creator.orders[parent-1]++
		creator.check(creator.output.SetUint(node, schema.Order, creator.orders[parent-1]))
		creator.edge(schema.AST, parent, node)
	}
	if len(creator.methods) > 0 {
		creator.edge(schema.Contains, creator.methods[len(creator.methods)-1], node)
	}
	// Like Joern's FileCreationPass, only the nodes that carry a file name in the
	// CPG schema are linked to their file; every node has the Filename property.
	if creator.file != 0 && (kind == schema.Method || kind == schema.TypeDecl || kind == schema.NamespaceBlock) {
		creator.edge(schema.SourceFile, node, creator.file)
	}
	return node
}

func (creator *creator) setInt(node graph.Handle, key schema.IntProperty, value int32) {
	if creator.err == nil && node != 0 {
		creator.check(creator.output.SetInt(node, key, value))
	}
}

func (creator *creator) setByte(node graph.Handle, key schema.ByteProperty, value uint8) {
	if creator.err == nil && node != 0 {
		creator.check(creator.output.SetByte(node, key, value))
	}
}

func (creator *creator) argument(call, value graph.Handle, index int32) {
	if creator.err == nil && value != 0 {
		creator.setInt(value, schema.ArgumentIndex, index)
		creator.edge(schema.Argument, call, value)
	}
}

// receiver links the callee expression of a call; like jssrc2cpg it has the
// argument index -1 and no ARGUMENT edge.
func (creator *creator) receiver(call, value graph.Handle) {
	if creator.err == nil && value != 0 {
		creator.setInt(value, schema.ArgumentIndex, -1)
		creator.edge(schema.Receiver, call, value)
	}
}

func (creator *creator) top() parentRef { return creator.parents[len(creator.parents)-1] }

func (creator *creator) currentBlock() graph.Handle { return creator.blocks[len(creator.blocks)-1] }

func (creator *creator) pushBlock(block graph.Handle) { creator.blocks = append(creator.blocks, block) }

func (creator *creator) popBlock() { creator.blocks = creator.blocks[:len(creator.blocks)-1] }

// unusedName is jssrc2cpg's generateUnusedVariableName: name_0, name_1, ...
func (creator *creator) unusedName(base string) string {
	counter, seen := creator.used[base]
	if !seen {
		counter = -1
	}
	creator.used[base] = counter + 1
	return fmt.Sprintf("%s_%d", base, counter+1)
}

// scopePath is the dotted-by-colon path of the enclosing methods and classes.
func (creator *creator) scopePath() string { return strings.Join(creator.path, ":") }

// block creates a BLOCK. Like the Python and C frontends, nodes whose type is not known
// have no type full name, which reads as unknown; jssrc2cpg writes ANY there.
func (creator *creator) block(native *ts.Node, parent graph.Handle, code string) graph.Handle {
	return creator.add(schema.Block, native, parent, code)
}

func (creator *creator) identifier(native *ts.Node, parent graph.Handle, name string) graph.Handle {
	handle := creator.add(schema.Identifier, native, parent, name)
	creator.string(handle, schema.Name, name)
	return handle
}

func (creator *creator) fieldIdentifier(native *ts.Node, parent graph.Handle, name string) graph.Handle {
	handle := creator.add(schema.FieldIdentifier, native, parent, name)
	creator.string(handle, schema.CanonicalName, name)
	creator.string(handle, schema.Name, name)
	return handle
}

func (creator *creator) literal(native *ts.Node, parent graph.Handle, code, typeName string) graph.Handle {
	handle := creator.add(schema.Literal, native, parent, code)
	creator.string(handle, schema.TypeFullName, typeName)
	return handle
}

func (creator *creator) local(native *ts.Node, parent graph.Handle, name, typeName string) graph.Handle {
	handle := creator.add(schema.Local, native, parent, name)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.TypeFullName, typeName)
	return handle
}

// callWith creates a CALL. Statically dispatched calls (operators and built-ins) have
// their name as the full name; dynamically dispatched ones <unknownFullName>.
func (creator *creator) callWith(native *ts.Node, parent graph.Handle, name, fullName, code string, dispatch uint8) graph.Handle {
	handle := creator.add(schema.Call, native, parent, code)
	creator.string(handle, schema.Name, name)
	switch {
	case fullName != "":
		creator.string(handle, schema.MethodFullName, fullName)
	case dispatch == schema.StaticDispatch:
		creator.string(handle, schema.MethodFullName, name)
	default:
		creator.string(handle, schema.MethodFullName, unknownFullName)
	}
	creator.setByte(handle, schema.DispatchType, dispatch)
	return handle
}

// operator creates a statically dispatched operator call for the construct native.
func (creator *creator) operator(native *ts.Node, parent graph.Handle, name, code string) graph.Handle {
	return creator.callWith(native, parent, name, "", code, schema.StaticDispatch)
}

// synthetic creates an operator call that the source does not contain as such.
func (creator *creator) synthetic(origin *ts.Node, parent graph.Handle, name, code string) graph.Handle {
	return creator.callWith(origin, parent, name, "", code, schema.StaticDispatch)
}

// unknown keeps a construct that is not lowered as an UNKNOWN node carrying the parser
// node type; its named children are lowered below it.
func (creator *creator) unknown(node *ts.Node, parent graph.Handle) graph.Handle {
	handle := creator.unknownLeaf(node, parent)
	for _, child := range named(node) {
		creator.statement(child, handle)
	}
	return handle
}

func (creator *creator) unknownLeaf(node *ts.Node, parent graph.Handle) graph.Handle {
	code := creator.code(node)
	if creator.budget.low() {
		code = shortenTo(code, 80)
	}
	handle := creator.add(schema.Unknown, node, parent, code)
	kind := node.Kind()
	switch {
	case node.IsError():
		kind = "ERROR"
	case node.IsMissing():
		kind = "MISSING"
	}
	creator.string(handle, schema.ParserTypeName, kind)
	return handle
}

func (creator *creator) lower(root *ts.Node) {
	creator.file = creator.add(schema.File, nil, 0, "")
	creator.string(creator.file, schema.Name, creator.filename)
	namespace := creator.add(schema.NamespaceBlock, root, creator.file, "")
	creator.string(namespace, schema.Name, "<global>")
	creator.string(namespace, schema.FullName, creator.filename+":<global>")
	creator.parents = append(creator.parents, parentRef{namespace, schema.NamespaceBlock, creator.filename + ":<global>"})

	const name = ":program"
	fullName := creator.filename + ":" + name
	typeDecl := creator.functionTypeDecl(root, name, fullName)
	method := creator.add(schema.Method, root, typeDecl, name)
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.Signature, "")
	creator.string(method, schema.ParserTypeName, root.Kind())
	creator.bind(typeDecl, method)
	creator.methods = append(creator.methods, method)
	creator.parents = append(creator.parents, parentRef{method, schema.Method, fullName})
	creator.path = append(creator.path, name)
	inputs := []parameterInput{creator.parameter(root, method, "this", "this", "this", 0, false, anyType)}
	returned := creator.add(schema.MethodReturn, nil, method, "RET")
	creator.string(returned, schema.TypeFullName, anyType)
	creator.modifier(root, method, "MODULE")
	block := creator.block(nil, method, "")
	creator.pushBlock(block)
	if root.IsError() {
		creator.unknownLeaf(root, block)
	}
	creator.statementList(named(root), block, true)
	creator.popBlock()
	creator.outputParameters(method, inputs)
}

func (creator *creator) modifier(native *ts.Node, parent graph.Handle, kind string) {
	handle := creator.add(schema.Modifier, native, parent, "")
	creator.string(handle, schema.ModifierType, kind)
}

// functionTypeDecl is the TYPE_DECL jssrc2cpg creates for every function. It is a
// child of the enclosing method or type declaration, and records it as its AST parent.
func (creator *creator) functionTypeDecl(native *ts.Node, name, fullName string) graph.Handle {
	parent := creator.top()
	handle := creator.add(schema.TypeDecl, native, parent.handle, name)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, fullName)
	creator.string(handle, schema.ASTParentType, parent.kind.String())
	creator.string(handle, schema.ASTParentFullName, parent.fullName)
	creator.typeDecls[fullName] = handle
	return handle
}

// bind gives a function's type declaration its binding to the method.
func (creator *creator) bind(typeDecl, method graph.Handle) {
	binding := creator.add(schema.Binding, nil, typeDecl, "")
	creator.edge(schema.Binds, typeDecl, binding)
	creator.edge(schema.Ref, binding, method)
}

// statementList lowers statements in jssrc2cpg's order: imports first, then function
// declarations, then the rest. Leading directives such as "use strict" are dropped as
// Babel keeps them out of the body.
func (creator *creator) statementList(statements []*ts.Node, parent graph.Handle, body bool) {
	if body {
		for len(statements) > 0 && isDirective(statements[0]) {
			statements = statements[1:]
		}
	}
	for rank := 0; rank <= 2; rank++ {
		for _, node := range statements {
			if creator.err != nil {
				return
			}
			if statementRank(node) == rank {
				creator.statement(node, parent)
			}
		}
	}
}

func statementRank(node *ts.Node) int {
	switch node.Kind() {
	case "import_statement":
		return 0
	case "function_declaration", "generator_function_declaration":
		return 1
	}
	return 2
}

func isDirective(node *ts.Node) bool {
	if node.Kind() != "expression_statement" {
		return false
	}
	children := named(node)
	return len(children) == 1 && children[0].Kind() == "string"
}

// enter counts one level of nesting. It reports false when the construct has to be
// kept coarsely: it is nested too deeply, or the file is about to use up its staging
// allowance (see budget), in which case one UNKNOWN node marks the place.
func (creator *creator) enter() bool {
	creator.depth++
	if creator.budget.low() {
		if !creator.marked && len(creator.blocks) > 0 {
			creator.marked = true
			marker := creator.add(schema.Unknown, nil, creator.currentBlock(), "")
			creator.string(marker, schema.ParserTypeName, "staging_budget")
		}
		return false
	}
	return creator.depth <= maxDepth
}

func (creator *creator) leave() { creator.depth-- }

// statement lowers one statement, or an expression where a statement is expected.
func (creator *creator) statement(node *ts.Node, parent graph.Handle) {
	if node == nil || creator.err != nil {
		return
	}
	defer creator.leave()
	if !creator.enter() {
		creator.unknownLeaf(node, parent)
		return
	}
	if node.IsError() || node.IsMissing() {
		creator.unknown(node, parent)
		return
	}
	switch node.Kind() {
	case "comment", "hash_bang_line", "empty_statement", "debugger_statement", "html_comment":
	case "expression_statement":
		for _, child := range named(node) {
			creator.expression(child, parent)
		}
	case "statement_block":
		creator.blockStatement(node, parent)
	case "variable_declaration", "lexical_declaration", "using_declaration":
		creator.variableDeclaration(node, parent)
	case "function_declaration", "generator_function_declaration":
		creator.functionDeclaration(node, parent)
	case "class_declaration", "abstract_class_declaration":
		creator.class(node, parent, true)
	case "interface_declaration", "enum_declaration", "type_alias_declaration":
		creator.typeDeclaration(node, parent)
	case "function_signature":
	case "import_alias":
		creator.unknownLeaf(node, parent)
	case "module":
		creator.namespace(node, parent)
	case "ambient_declaration":
		for _, child := range named(node) {
			creator.statement(child, parent)
		}
	case "return_statement":
		handle := creator.add(schema.Return, node, parent, strings.TrimSuffix(creator.code(node), ";"))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		for _, child := range named(node) {
			creator.argument(handle, creator.expression(child, handle), 1)
		}
	case "if_statement":
		creator.ifStatement(node, parent)
	case "for_statement":
		creator.forStatement(node, parent)
	case "for_in_statement":
		creator.forInOf(node, parent)
	case "while_statement", "do_statement":
		kind := "WHILE"
		if node.Kind() == "do_statement" {
			kind = "DO"
		}
		handle := creator.control(node, parent, kind, creator.header(node, field(node, "body")))
		creator.condition(field(node, "condition"), handle)
		creator.body(field(node, "body"), handle)
	case "switch_statement":
		creator.switchStatement(node, parent)
	case "try_statement":
		creator.tryStatement(node, parent)
	case "throw_statement":
		handle := creator.control(node, parent, "THROW", strings.TrimSuffix(creator.code(node), ";"))
		for _, child := range named(node) {
			creator.argument(handle, creator.expression(child, handle), 1)
		}
	case "break_statement", "continue_statement":
		kind := strings.ToUpper(strings.TrimSuffix(node.Kind(), "_statement"))
		handle := creator.control(node, parent, kind, strings.TrimSuffix(creator.code(node), ";"))
		if label := field(node, "label"); label != nil {
			target := creator.add(schema.JumpLabel, label, handle, creator.text(label))
			creator.string(target, schema.Name, creator.text(label))
			creator.string(target, schema.ParserTypeName, node.Kind())
		}
	case "labeled_statement":
		creator.labeled(node, parent)
	case "with_statement":
		block := creator.block(node, parent, creator.code(node))
		creator.pushBlock(block)
		creator.expression(field(node, "object"), block)
		creator.body(field(node, "body"), block)
		creator.popBlock()
	case "import_statement":
		creator.importStatement(node, parent)
	case "export_statement":
		creator.exportStatement(node, parent)
	default:
		creator.expression(node, parent)
	}
}

// body lowers the statement of a control structure. A block keeps its braces; an
// empty statement is an empty block, as jssrc2cpg does.
func (creator *creator) body(node *ts.Node, parent graph.Handle) {
	if node == nil {
		return
	}
	if node.Kind() == "empty_statement" {
		creator.block(node, parent, "")
		return
	}
	creator.statement(node, parent)
}

func (creator *creator) blockStatement(node *ts.Node, parent graph.Handle) graph.Handle {
	block := creator.block(node, parent, creator.code(node))
	creator.pushBlock(block)
	creator.statementList(named(node), block, false)
	creator.popBlock()
	return block
}

func (creator *creator) control(node *ts.Node, parent graph.Handle, kind, code string) graph.Handle {
	handle := creator.add(schema.ControlStructure, node, parent, code)
	creator.string(handle, schema.ControlStructureType, kind)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	return handle
}

// header is the code of a control structure without its body.
func (creator *creator) header(node, body *ts.Node) string {
	if body == nil || body.StartByte() < node.StartByte() {
		return creator.code(node)
	}
	return shorten(strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()])))
}

// condition lowers a condition and links it with the CONDITION edge. The
// parentheses of the grammar are not part of the expression.
func (creator *creator) condition(node *ts.Node, control graph.Handle) {
	if node == nil {
		return
	}
	creator.edge(schema.Condition, control, creator.expression(node, control))
}

func (creator *creator) ifStatement(node *ts.Node, parent graph.Handle) {
	handle := creator.control(node, parent, "IF", creator.header(node, field(node, "consequence")))
	creator.condition(field(node, "condition"), handle)
	creator.body(field(node, "consequence"), handle)
	if alternative := field(node, "alternative"); alternative != nil {
		other := creator.add(schema.ControlStructure, alternative, handle, "else")
		creator.string(other, schema.ControlStructureType, "ELSE")
		creator.string(other, schema.ParserTypeName, alternative.Kind())
		for _, child := range named(alternative) {
			creator.body(child, other)
		}
	}
}

func (creator *creator) forStatement(node *ts.Node, parent graph.Handle) {
	handle := creator.control(node, parent, "FOR", creator.header(node, field(node, "body")))
	// The initializer is a block of its own: a let declared in it is scoped to the loop.
	scope := creator.block(field(node, "initializer"), handle, "")
	creator.string(scope, schema.ParserTypeName, "for_initializer")
	creator.pushBlock(scope)
	if initializer := field(node, "initializer"); initializer != nil && initializer.Kind() != "empty_statement" {
		creator.statement(initializer, scope)
	}
	test := field(node, "condition")
	if test != nil && test.Kind() == "expression_statement" {
		if children := named(test); len(children) > 0 {
			test = children[0]
		}
	}
	if test == nil || test.Kind() == "empty_statement" {
		creator.edge(schema.Condition, handle, creator.literal(node, handle, "true", "__ecma.Boolean"))
	} else {
		creator.condition(test, handle)
	}
	creator.expression(field(node, "increment"), handle)
	creator.popBlock()
	creator.body(field(node, "body"), handle)
}

// labeled lowers "label: statement" as a block of the label's JUMP_TARGET and the statement.
func (creator *creator) labeled(node *ts.Node, parent graph.Handle) {
	label := field(node, "label")
	name := creator.text(label)
	block := creator.block(node, parent, creator.code(node))
	target := creator.add(schema.JumpTarget, node, block, name+":")
	creator.string(target, schema.Name, name)
	creator.string(target, schema.ParserTypeName, node.Kind())
	creator.pushBlock(block)
	creator.body(field(node, "body"), block)
	creator.popBlock()
}

func (creator *creator) switchStatement(node *ts.Node, parent graph.Handle) {
	handle := creator.control(node, parent, "SWITCH", creator.header(node, field(node, "body")))
	creator.condition(field(node, "value"), handle)
	body := field(node, "body")
	block := creator.block(body, handle, creator.code(body))
	creator.pushBlock(block)
	for _, clause := range named(body) {
		switch clause.Kind() {
		case "switch_case", "switch_default":
			name, code := "default", "default:"
			value := field(clause, "value")
			if value != nil {
				name, code = "case", "case "+creator.code(value)+":"
			}
			target := creator.add(schema.JumpTarget, clause, block, code)
			creator.string(target, schema.Name, name)
			creator.string(target, schema.ParserTypeName, clause.Kind())
			if value != nil {
				creator.expression(value, block)
			}
			for _, child := range named(clause) {
				if !same(child, value) {
					creator.statement(child, block)
				}
			}
		default:
			creator.statement(clause, block)
		}
	}
	creator.popBlock()
}

func (creator *creator) tryStatement(node *ts.Node, parent graph.Handle) {
	handle := creator.control(node, parent, "TRY", "try")
	creator.body(field(node, "body"), handle)
	if handler := field(node, "handler"); handler != nil {
		catch := creator.control(handler, handle, "CATCH", creator.code(handler))
		body := field(handler, "body")
		block := creator.block(handler, catch, creator.code(handler))
		creator.pushBlock(block)
		if parameter := field(handler, "parameter"); parameter != nil {
			if parameter.Kind() == "identifier" {
				name := creator.text(parameter)
				creator.local(parameter, block, name, anyType)
				creator.identifier(parameter, block, name)
			} else {
				// catch ({ message }): the caught value is a local of its own, the
				// names of the pattern are assigned from it.
				caught := creator.unusedName("_exception")
				creator.local(parameter, block, caught, anyType)
				creator.bindPattern(parameter, block, creator.identifierGen(parameter, caught), caught, true, block)
			}
		}
		creator.statementList(named(body), block, false)
		creator.popBlock()
	}
	if finalizer := field(node, "finalizer"); finalizer != nil {
		finally := creator.control(finalizer, handle, "FINALLY", creator.code(finalizer))
		creator.body(field(finalizer, "body"), finally)
	}
}

// declareNames creates a LOCAL for every name a pattern binds.
func (creator *creator) declareNames(pattern *ts.Node, block graph.Handle) {
	if pattern == nil {
		return
	}
	switch pattern.Kind() {
	case "identifier", "shorthand_property_identifier_pattern":
		creator.local(pattern, block, creator.text(pattern), anyType)
	case "member_expression", "subscript_expression":
	case "pair_pattern":
		creator.declareNames(field(pattern, "value"), block)
	case "assignment_pattern", "object_assignment_pattern":
		creator.declareNames(field(pattern, "left"), block)
	default:
		for _, child := range named(pattern) {
			creator.declareNames(child, block)
		}
	}
}

package golang

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"reflect"
	"strconv"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
)

type frame struct {
	node       ast.Node
	owner      graph.Handle
	method     graph.Handle
	methodName string
	names      map[string]bool
	// results are the named results of the function the frame is in; a bare
	// return statement returns them.
	results []string
	// inputs are the parameters of the function this frame is the root of; the
	// output parameters are created from them when the function is complete.
	inputs []parameterInput
}

// parameterInput is what the output parameter of a function parameter mirrors.
type parameterInput struct {
	handle                graph.Handle
	node                  ast.Node
	label, typeName, code string
	index                 int32
	variadic              bool
}

type argument struct {
	call  graph.Handle
	index int32
}

type creator struct {
	ctx        context.Context
	builder    frontend.Builder
	positions  *token.FileSet
	filename   string
	data       []byte
	packageID  string
	file       graph.Handle
	namespace  graph.Handle
	first      graph.Handle
	orders     []uint32
	stack      []frame
	skip       map[ast.Node]bool
	arguments  map[ast.Node]argument
	conditions map[ast.Node]graph.Handle
	// global is the frame of the file's <global> method: package-level variables
	// and constants are declared and initialized there.
	global frame
	// roles tags the first node created for a syntax node (ParserTypeName), such
	// as the initializer and the update of a for statement.
	roles map[ast.Node]string
	// receivers are the receiver expressions of method calls.
	receivers map[ast.Node]bool
	// imports maps the name an imported package is used by in this file to its path.
	imports map[string]string
	// fieldKeys are the identifiers that name a field in a struct literal;
	// elided are the composite literals without a type, true when the element
	// type they stand for is a struct.
	fieldKeys map[*ast.Ident]bool
	elided    map[*ast.CompositeLit]bool
	err       error
}

func newCreator(ctx context.Context, builder frontend.Builder, positions *token.FileSet,
	filename string, data []byte) *creator {
	return &creator{ctx: ctx, builder: builder, positions: positions, filename: filename, data: data,
		skip: make(map[ast.Node]bool), arguments: make(map[ast.Node]argument),
		conditions: make(map[ast.Node]graph.Handle), roles: make(map[ast.Node]string),
		receivers: make(map[ast.Node]bool), imports: make(map[string]string),
		fieldKeys: make(map[*ast.Ident]bool), elided: make(map[*ast.CompositeLit]bool)}
}

func (creator *creator) check(err error) {
	if creator.err == nil {
		creator.err = err
	}
}

func (creator *creator) text(node ast.Node) string {
	if node == nil {
		return ""
	}
	start, end := creator.positions.PositionFor(node.Pos(), false), creator.positions.PositionFor(node.End(), false)
	if start.Offset < 0 || end.Offset < start.Offset || end.Offset > len(creator.data) {
		return ""
	}
	return string(creator.data[start.Offset:end.Offset])
}

func (creator *creator) setString(handle graph.Handle, property schema.StringProperty, value string) {
	if creator.err == nil {
		creator.check(creator.builder.SetString(handle, property, value))
	}
}

func (creator *creator) add(kind schema.NodeKind, node ast.Node, parent frame, code string) graph.Handle {
	if creator.err != nil {
		return 0
	}
	handle, err := creator.builder.AddNode(kind)
	creator.check(err)
	if err != nil {
		return 0
	}
	if creator.first == 0 {
		creator.first = handle
	}
	creator.orders = append(creator.orders, 0)
	creator.setString(handle, schema.Filename, creator.filename)
	creator.setString(handle, schema.Code, code)
	if node != nil {
		start := creator.positions.PositionFor(node.Pos(), false)
		end := creator.positions.PositionFor(node.End(), false)
		if node.End() > node.Pos() {
			end = creator.positions.PositionFor(node.End()-1, false)
		}
		for _, property := range []struct {
			key   schema.UintProperty
			value int
		}{{schema.LineNumber, start.Line}, {schema.ColumnNumber, start.Column},
			{schema.LineNumberEnd, end.Line}, {schema.ColumnNumberEnd, end.Column}} {
			creator.check(creator.builder.SetUint(handle, property.key, uint32(property.value)))
		}
	}
	if parent.owner != 0 {
		creator.orders[parent.owner-creator.first]++
		creator.check(creator.builder.SetUint(handle, schema.Order, creator.orders[parent.owner-creator.first]))
		creator.check(creator.builder.AddEdge(schema.AST, parent.owner, handle))
	}
	if parent.method != 0 {
		creator.check(creator.builder.AddEdge(schema.Contains, parent.method, handle))
	}
	if creator.file != 0 {
		creator.check(creator.builder.AddEdge(schema.SourceFile, handle, creator.file))
	}
	if link, ok := creator.arguments[node]; ok {
		creator.check(creator.builder.SetInt(handle, schema.ArgumentIndex, link.index))
		creator.check(creator.builder.AddEdge(schema.Argument, link.call, handle))
		if creator.receivers[node] {
			creator.check(creator.builder.AddEdge(schema.Receiver, link.call, handle))
		}
	}
	if role, ok := creator.roles[node]; ok && node != nil {
		creator.setString(handle, schema.ParserTypeName, role)
		delete(creator.roles, node)
	}
	if control, ok := creator.conditions[node]; ok {
		creator.check(creator.builder.AddEdge(schema.Condition, control, handle))
	}
	return handle
}

func (creator *creator) lower(file *ast.File) error {
	creator.file = creator.add(schema.File, nil, frame{}, "")
	creator.setString(creator.file, schema.Name, creator.filename)
	creator.packageID = file.Name.Name
	if directory := path.Dir(creator.filename); directory != "." {
		creator.packageID = directory + "/" + file.Name.Name
	}
	namespace := creator.add(schema.NamespaceBlock, file.Name, frame{owner: creator.file}, "package "+file.Name.Name)
	creator.namespace = namespace
	creator.setString(namespace, schema.Name, file.Name.Name)
	creator.setString(namespace, schema.FullName, creator.filename+":"+file.Name.Name)
	creator.skip[file.Name] = true
	for _, spec := range file.Imports {
		creator.importName(spec)
	}
	creator.stack = append(creator.stack, frame{owner: namespace, names: make(map[string]bool)})
	creator.globalMethod(namespace)
	ast.Inspect(file, creator.visit)
	return creator.err
}

// globalMethod creates the file's <global> method, as c2cpg does for C: the
// package-level variables are its locals and their initializers its statements.
func (creator *creator) globalMethod(namespace graph.Handle) {
	handle := creator.add(schema.Method, nil, frame{owner: namespace}, "<global>")
	creator.setString(handle, schema.Name, "<global>")
	fullName := creator.filename + ":<global>"
	creator.setString(handle, schema.FullName, fullName)
	creator.setString(handle, schema.Signature, "<global>()")
	inner := frame{node: nil, owner: handle, method: handle, methodName: fullName, names: make(map[string]bool)}
	result := creator.add(schema.MethodReturn, nil, inner, "RET")
	creator.setString(result, schema.TypeFullName, "void")
	block := creator.add(schema.Block, nil, inner, "")
	inner.owner = block
	creator.global = inner
}

// importName records the name an import is used by: its alias, else the last
// element of the path without a version suffix (the package clause of the
// imported package is not read, so a package whose name differs is not found).
func (creator *creator) importName(spec *ast.ImportSpec) {
	importPath, err := strconv.Unquote(spec.Path.Value)
	if err != nil {
		return
	}
	name := ""
	if spec.Name != nil {
		name = spec.Name.Name
	} else {
		elements := strings.Split(importPath, "/")
		name = elements[len(elements)-1]
		if len(elements) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = elements[len(elements)-2]
		}
		name = strings.TrimPrefix(strings.SplitN(name, ".", 2)[0], "go-")
	}
	if name != "" && name != "_" && name != "." {
		creator.imports[name] = importPath
	}
}

// shadowed reports whether a name is declared in an enclosing scope of the node
// being lowered, which hides an imported package of the same name.
func (creator *creator) shadowed(name string) bool {
	for _, scope := range creator.stack {
		if scope.names[name] {
			return true
		}
	}
	return false
}

// lowerUnder lowers a subtree as a child of owner. It is used where the Go syntax
// tree has a different shape than the graph (a call's receiver, the sides of an
// assignment); the node is skipped by the ordinary traversal afterwards.
func (creator *creator) lowerUnder(node ast.Node, owner frame) {
	if node == nil || creator.err != nil {
		return
	}
	delete(creator.skip, node)
	creator.stack = append(creator.stack, owner)
	ast.Inspect(node, creator.visit)
	creator.stack = creator.stack[:len(creator.stack)-1]
	creator.skip[node] = true
}

// within is the frame of the children of a node that was created for a syntax node.
func within(parent frame, owner graph.Handle, node ast.Node) frame {
	parent.owner, parent.node = owner, node
	return parent
}

// link makes child an argument of call at the position.
func (creator *creator) link(call, child graph.Handle, index int32) {
	creator.check(creator.builder.SetInt(child, schema.ArgumentIndex, index))
	creator.check(creator.builder.AddEdge(schema.Argument, call, child))
}

func (creator *creator) visit(node ast.Node) bool {
	if node == nil {
		top := creator.stack[len(creator.stack)-1]
		creator.stack = creator.stack[:len(creator.stack)-1]
		switch top.node.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
			if top.owner == top.method {
				creator.outputs(top)
			}
		}
		return false
	}
	if creator.err != nil || creator.skip[node] {
		return false
	}
	if err := creator.ctx.Err(); err != nil {
		creator.err = err
		return false
	}
	parent := creator.stack[len(creator.stack)-1]
	current := parent
	current.node = node
	switch typed := node.(type) {
	case *ast.FuncDecl:
		creator.skip[typed.Name], creator.skip[typed.Type] = true, true
		if typed.Recv != nil {
			creator.skip[typed.Recv] = true
		}
		name := typed.Name.Name
		if typed.Recv != nil && len(typed.Recv.List) > 0 {
			name = "(" + creator.text(typed.Recv.List[0].Type) + ")." + name
		}
		current = creator.function(node, typed.Type, typed.Recv, name, parent)
		creator.setString(current.owner, schema.Name, typed.Name.Name)
		if typed.Body == nil {
			creator.check(creator.builder.SetByte(current.owner, schema.IsExternal, 1))
		}
	case *ast.FuncLit:
		creator.skip[typed.Type] = true
		location := creator.positions.PositionFor(node.Pos(), false)
		name := fmt.Sprintf("<lambda>@%s:%d:%d", creator.filename, location.Line, location.Column)
		link, argumentExists := creator.arguments[node]
		delete(creator.arguments, node)
		methodParent := parent
		methodParent.owner = parent.method
		if methodParent.owner == 0 {
			methodParent.owner = creator.namespace
		}
		current = creator.function(node, typed.Type, nil, name, methodParent)
		if argumentExists {
			creator.arguments[node] = link
		}
		reference := creator.add(schema.MethodRef, node, parent, types.ExprString(typed.Type))
		creator.setString(reference, schema.MethodFullName, current.methodName)
		// As in Joern, a closure's METHOD_REF refers to the method it creates.
		creator.check(creator.builder.AddEdge(schema.Ref, reference, current.owner))
	case *ast.TypeSpec:
		current.owner = creator.add(schema.TypeDecl, node, parent, creator.text(node))
		creator.setString(current.owner, schema.Name, typed.Name.Name)
		creator.setString(current.owner, schema.FullName, creator.packageID+"."+typed.Name.Name)
		kind := "type"
		switch typed.Type.(type) {
		case *ast.StructType:
			kind = "struct"
		case *ast.InterfaceType:
			kind = "interface"
		}
		creator.setString(current.owner, schema.ParserTypeName, kind)
		if typed.Assign.IsValid() {
			creator.setString(current.owner, schema.ParserTypeName, "alias")
			targetName := types.ExprString(typed.Type)
			ref := creator.add(schema.TypeRef, typed.Type, current, targetName)
			creator.setString(ref, schema.TypeFullName, targetName)
			creator.setString(ref, schema.ParserTypeName, "alias_of")
		}
		creator.skip[typed.Name], creator.skip[typed.Type] = true, true
		creator.members(typed.Type, current)
	case *ast.GenDecl:
		// Package-level variables and constants belong to the file's <global> method.
		if parent.method == 0 && (typed.Tok == token.VAR || typed.Tok == token.CONST) {
			current = creator.global
			current.node = node
		}
	case *ast.ValueSpec:
		creator.skip[typed.Type] = typed.Type != nil
		for i, name := range typed.Names {
			typeName := creator.text(typed.Type)
			if typeName == "" && len(typed.Names) == len(typed.Values) {
				typeName = creator.inferType(typed.Values[i])
			}
			creator.declaration(name, parent, typeName)
			if len(typed.Values) == 0 {
				creator.skip[name] = true
			}
		}
		if len(typed.Values) > 0 {
			names := make([]ast.Expr, len(typed.Names))
			for i, name := range typed.Names {
				names[i] = name
			}
			current.owner = creator.assignment(node, names, typed.Values, "<operator>.assignment", "", true, parent)
		}
	case *ast.AssignStmt:
		if typed.Tok == token.DEFINE {
			for i, expression := range typed.Lhs {
				if name, ok := expression.(*ast.Ident); ok && !parent.names[name.Name] {
					typeName := ""
					if len(typed.Lhs) == len(typed.Rhs) {
						typeName = creator.inferType(typed.Rhs[i])
					}
					creator.declaration(name, parent, typeName)
				}
			}
		}
		current.owner = creator.assignment(node, typed.Lhs, typed.Rhs, assignmentName(typed.Tok), typed.Tok.String(), typed.Tok == token.DEFINE, parent)
	case *ast.BlockStmt:
		current.owner = creator.add(schema.Block, node, parent, "")
		switch parent.node.(type) {
		case *ast.FuncDecl, *ast.FuncLit:
		default:
			current.names = make(map[string]bool)
		}
	case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
		current.owner = creator.add(schema.ControlStructure, node, parent, creator.controlCode(node))
		current.names = make(map[string]bool)
		creator.setString(current.owner, schema.ControlStructureType, controlName(node))
		creator.setString(current.owner, schema.ParserTypeName, reflect.TypeOf(node).Elem().Name())
		if expression := condition(node); expression != nil {
			creator.conditions[expression] = current.owner
		}
		if loop, ok := node.(*ast.ForStmt); ok {
			creator.role(loop.Init, "for_init")
			creator.role(loop.Post, "for_update")
		}
		if loop, ok := node.(*ast.RangeStmt); ok {
			creator.rangeLoop(loop, current)
		}
	case *ast.ReturnStmt:
		current.owner = creator.add(schema.Return, node, parent, creator.text(node))
		if len(typed.Results) == 0 {
			// A bare return returns the named results.
			for _, name := range parent.results {
				identifier := creator.add(schema.Identifier, node, within(parent, current.owner, node), name)
				creator.setString(identifier, schema.Name, name)
			}
		}
	case *ast.BranchStmt:
		current.owner = creator.add(schema.ControlStructure, node, parent, creator.text(node))
		creator.setString(current.owner, schema.ControlStructureType, strings.ToUpper(typed.Tok.String()))
		if typed.Label != nil {
			creator.skip[typed.Label] = true
			creator.setString(current.owner, schema.Name, typed.Label.Name)
		}
	case *ast.CaseClause:
		current.names = make(map[string]bool)
		heads := make([]ast.Node, len(typed.List))
		for i, expression := range typed.List {
			heads[i] = expression
		}
		current.owner = creator.clause(node, heads, typed.Body, typed.List == nil, current)
	case *ast.CommClause:
		current.names = make(map[string]bool)
		var heads []ast.Node
		if typed.Comm != nil {
			heads = []ast.Node{typed.Comm}
		}
		current.owner = creator.clause(node, heads, typed.Body, typed.Comm == nil, current)
	case *ast.LabeledStmt:
		creator.skip[typed.Label] = true
		current.owner = creator.add(schema.JumpTarget, node, parent, typed.Label.Name+":")
		creator.setString(current.owner, schema.Name, typed.Label.Name)
		creator.setString(current.owner, schema.ParserTypeName, "label")
	case *ast.ImportSpec:
		current.owner = creator.add(schema.Unknown, node, parent, creator.text(node))
		creator.setString(current.owner, schema.ParserTypeName, "ImportSpec")
		creator.skip[typed.Path] = true
		if typed.Name != nil {
			creator.skip[typed.Name] = true
		}
	default:
		current.owner = creator.expression(node, parent)
	}
	current.node = node
	creator.stack = append(creator.stack, current)
	return true
}

// role tags the node that a statement is lowered to.
func (creator *creator) role(statement ast.Stmt, role string) {
	if expression, ok := statement.(*ast.ExprStmt); ok {
		creator.roles[expression.X] = role
	} else if statement != nil {
		creator.roles[statement] = role
	}
}

// clause lowers a case or select clause: a JUMP_TARGET holding the expressions
// (or the communication) that select it, then a block with its statements. A
// clause without selectors is the default.
func (creator *creator) clause(node ast.Node, heads []ast.Node, body []ast.Stmt, isDefault bool, parent frame) graph.Handle {
	handle := creator.add(schema.JumpTarget, node, parent, "")
	name := "case"
	if isDefault {
		name = "default"
	}
	creator.setString(handle, schema.Name, name)
	creator.setString(handle, schema.ParserTypeName, name)
	inner := within(parent, handle, node)
	for _, head := range heads {
		creator.lowerUnder(head, inner)
	}
	block := creator.add(schema.Block, node, inner, "")
	for _, statement := range body {
		creator.lowerUnder(statement, within(parent, block, node))
	}
	// The statements and selectors are lowered; the traversal has nothing left here.
	return handle
}

// assignment lowers an assignment or declaration with initial values. One value
// to one target is one assignment call; one value for several targets (a call
// with several results, a comma-ok form) assigns to a tuple pattern of the
// targets, which Joern's gosrc2cpg does not model; as many values as targets are
// assigned in parallel, a block of assignments evaluated right sides first.
func (creator *creator) assignment(node ast.Node, left, right []ast.Expr, name, token string, define bool, parent frame) graph.Handle {
	sides := func(l, r ast.Expr) string {
		if token == "" {
			token = "="
		}
		return creator.text(l) + " " + token + " " + creator.text(r)
	}
	one := func(owner frame, at ast.Node, target, value ast.Expr, code string) graph.Handle {
		call := creator.add(schema.Call, at, owner, code)
		creator.setString(call, schema.Name, name)
		creator.setString(call, schema.MethodFullName, name)
		if define {
			creator.setString(call, schema.CanonicalName, "define")
		}
		inner := within(owner, call, node)
		creator.arguments[target] = argument{call, 1}
		creator.lowerUnder(target, inner)
		creator.arguments[value] = argument{call, 2}
		creator.lowerUnder(value, inner)
		return call
	}
	switch {
	case len(left) == 1 && len(right) >= 1:
		return one(parent, node, left[0], right[0], creator.text(node))
	case len(right) == 1 && len(left) > 1:
		call := creator.add(schema.Call, node, parent, creator.text(node))
		creator.setString(call, schema.Name, name)
		creator.setString(call, schema.MethodFullName, name)
		if define {
			creator.setString(call, schema.CanonicalName, "define")
		}
		inner := within(parent, call, node)
		tuple := creator.add(schema.Call, left[0], inner, creator.text(left[0])+", ...")
		creator.setString(tuple, schema.Name, "<operator>.tuple_pattern")
		creator.setString(tuple, schema.MethodFullName, "<operator>.tuple_pattern")
		creator.link(call, tuple, 1)
		for i, target := range left {
			creator.arguments[target] = argument{tuple, int32(i + 1)}
			creator.lowerUnder(target, within(parent, tuple, node))
		}
		creator.arguments[right[0]] = argument{call, 2}
		creator.lowerUnder(right[0], inner)
		return call
	case len(left) == len(right) && len(left) > 1:
		block := creator.add(schema.Block, node, parent, creator.text(node))
		creator.setString(block, schema.CanonicalName, "multi_assign")
		inner := within(parent, block, node)
		for i := range left {
			one(inner, left[i], left[i], right[i], sides(left[i], right[i]))
		}
		return block
	}
	// Mismatched counts are a compile error; keep what can be kept.
	if len(left) > 0 && len(right) > 0 {
		return one(parent, node, left[0], right[0], creator.text(node))
	}
	call := creator.add(schema.Call, node, parent, creator.text(node))
	creator.setString(call, schema.Name, name)
	return call
}

// rangeLoop lowers the header of a range loop as Joern's gosrc2cpg does: the loop
// condition assigns the iteration variables from a range operator applied to the
// ranged expression (here one assignment to a tuple pattern of the variables).
func (creator *creator) rangeLoop(loop *ast.RangeStmt, current frame) {
	if loop.Tok == token.DEFINE {
		for _, expression := range []ast.Expr{loop.Key, loop.Value} {
			if name, ok := expression.(*ast.Ident); ok {
				creator.declaration(name, current, "")
			}
		}
	}
	var variables []ast.Expr
	for _, expression := range []ast.Expr{loop.Key, loop.Value} {
		if expression != nil {
			variables = append(variables, expression)
		}
	}
	code := "range " + creator.text(loop.X)
	if len(variables) == 0 {
		call := creator.add(schema.Call, loop, current, code)
		creator.setString(call, schema.Name, "<operator>.range")
		creator.setString(call, schema.MethodFullName, "<operator>.range")
		creator.arguments[loop.X] = argument{call, 1}
		creator.lowerUnder(loop.X, within(current, call, loop))
		creator.skip[loop.Key], creator.skip[loop.Value] = true, true
		return
	}
	header := creator.text(loop.Key)
	if loop.Value != nil {
		header += ", " + creator.text(loop.Value)
	}
	header += " " + loop.Tok.String() + " " + code
	assign := creator.add(schema.Call, loop, current, header)
	creator.setString(assign, schema.Name, "<operator>.assignment")
	creator.setString(assign, schema.MethodFullName, "<operator>.assignment")
	if loop.Tok == token.DEFINE {
		creator.setString(assign, schema.CanonicalName, "define")
	}
	inside := within(current, assign, loop)
	if len(variables) == 1 {
		creator.arguments[variables[0]] = argument{assign, 1}
		creator.lowerUnder(variables[0], inside)
	} else {
		tuple := creator.add(schema.Call, loop.Key, inside, header)
		creator.setString(tuple, schema.Name, "<operator>.tuple_pattern")
		creator.setString(tuple, schema.MethodFullName, "<operator>.tuple_pattern")
		creator.link(assign, tuple, 1)
		for i, variable := range variables {
			creator.arguments[variable] = argument{tuple, int32(i + 1)}
			creator.lowerUnder(variable, within(current, tuple, loop))
		}
	}
	call := creator.add(schema.Call, loop, inside, code)
	creator.setString(call, schema.Name, "<operator>.range")
	creator.setString(call, schema.MethodFullName, "<operator>.range")
	creator.link(assign, call, 2)
	creator.arguments[loop.X] = argument{call, 1}
	creator.lowerUnder(loop.X, within(current, call, loop))
	creator.skip[loop.Key], creator.skip[loop.Value] = true, true
}

func (creator *creator) declaration(name *ast.Ident, parent frame, typeName string) {
	if name.Name == "_" {
		return
	}
	kind := schema.Local
	if parent.method == 0 {
		kind = schema.Member
	}
	handle := creator.add(kind, name, parent, name.Name)
	creator.setString(handle, schema.Name, name.Name)
	creator.setString(handle, schema.TypeFullName, typeName)
	parent.names[name.Name] = true
}

func (creator *creator) function(node ast.Node, signature *ast.FuncType, receiver *ast.FieldList,
	name string, parent frame) frame {
	start := creator.positions.PositionFor(node.Pos(), false).Offset
	end := creator.positions.PositionFor(signature.End(), false).Offset
	handle := creator.add(schema.Method, node, parent, string(creator.data[start:end]))
	creator.setString(handle, schema.Name, name)
	fullName := creator.packageID + "." + name
	if parent.methodName != "" {
		fullName = parent.methodName + "." + name
	}
	creator.setString(handle, schema.FullName, fullName)
	creator.setString(handle, schema.Signature, types.ExprString(signature))
	current := frame{node: node, owner: handle, method: handle, methodName: fullName, names: make(map[string]bool)}
	current.inputs = creator.parameters(receiver, current, 0)
	current.inputs = append(current.inputs, creator.parameters(signature.Params, current, 1)...)
	result := creator.add(schema.MethodReturn, signature, current, "RET")
	creator.setString(result, schema.TypeFullName, "void")
	if signature.Results != nil {
		creator.setString(result, schema.TypeFullName, creator.text(signature.Results))
		for _, field := range signature.Results.List {
			for _, name := range field.Names {
				creator.declaration(name, current, creator.text(field.Type))
				if name.Name != "_" {
					current.results = append(current.results, name.Name)
				}
			}
		}
	}
	return current
}

func (creator *creator) parameters(fields *ast.FieldList, parent frame, index int32) []parameterInput {
	if fields == nil {
		return nil
	}
	var inputs []parameterInput
	for _, field := range fields.List {
		names := field.Names
		if len(names) == 0 {
			names = []*ast.Ident{nil}
		}
		for _, name := range names {
			var location ast.Node = field
			label := "<unnamed>"
			if name != nil {
				location, label = name, name.Name
				parent.names[label] = true
			}
			handle := creator.add(schema.MethodParameterIn, location, parent, creator.text(field))
			creator.setString(handle, schema.Name, label)
			creator.setString(handle, schema.TypeFullName, types.ExprString(field.Type))
			creator.check(creator.builder.SetInt(handle, schema.Index, index))
			_, variadic := field.Type.(*ast.Ellipsis)
			if variadic {
				creator.check(creator.builder.SetByte(handle, schema.IsVariadic, 1))
			}
			inputs = append(inputs, parameterInput{handle: handle, node: location, label: label,
				typeName: types.ExprString(field.Type), code: creator.text(field), index: index, variadic: variadic})
			index++
		}
	}
	return inputs
}

// outputs gives every parameter an output parameter linked from it, as Joern's
// MethodDecoratorPass does; the value of the parameter when the function returns
// is read there, so a callee's change to an argument can reach the caller.
func (creator *creator) outputs(method frame) {
	for _, input := range method.inputs {
		out := creator.add(schema.MethodParameterOut, input.node, method, input.code)
		creator.setString(out, schema.Name, input.label)
		creator.setString(out, schema.TypeFullName, input.typeName)
		creator.check(creator.builder.SetInt(out, schema.Index, input.index))
		if input.variadic {
			creator.check(creator.builder.SetByte(out, schema.IsVariadic, 1))
		}
		creator.check(creator.builder.AddEdge(schema.ParameterLink, input.handle, out))
	}
}

func (creator *creator) members(expression ast.Expr, parent frame) {
	var fields *ast.FieldList
	switch typed := expression.(type) {
	case *ast.StructType:
		fields = typed.Fields
	case *ast.InterfaceType:
		fields = typed.Methods
	}
	if fields == nil {
		return
	}
	for _, field := range fields.List {
		names := field.Names
		if len(names) == 0 {
			names = []*ast.Ident{nil}
		}
		for _, name := range names {
			handle := creator.add(schema.Member, field, parent, creator.text(field))
			label := types.ExprString(field.Type)
			if name != nil {
				label = name.Name
			}
			creator.setString(handle, schema.Name, label)
			creator.setString(handle, schema.TypeFullName, types.ExprString(field.Type))
		}
	}
}

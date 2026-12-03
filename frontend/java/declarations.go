//go:build cgo

package java

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// initItem is a field initializer, an initializer block or an enum constant, run
// by every constructor (instance) or by <clinit> (static), in source order.
type initItem struct {
	node     *ts.Node
	typeName string
	static   bool
	enum     bool
}

// typeState is a type declaration being lowered.
type typeState struct {
	info     *typeInfo
	handle   graph.Handle
	instance []initItem
	static   []initItem
	// outer is the method that encloses a local or anonymous class.
	outer *scope
	// interfaceLike types have no constructors and abstract methods.
	interfaceLike bool
}

func (creator *creator) currentType() *typeState {
	if len(creator.typeStack) == 0 {
		return nil
	}
	return creator.typeStack[len(creator.typeStack)-1]
}

// typeDecl lowers a class, interface, enum, record or annotation declaration.
// outer is the method it is declared in, for a local class.
func (creator *creator) typeDecl(node *ts.Node, parent graph.Handle, outer *scope) {
	if !creator.enter() {
		creator.leave()
		creator.unknownLeaf(node, parent, outer)
		return
	}
	defer creator.leave()
	info := creator.byNode[node.Id()]
	parentType := "NAMESPACE_BLOCK"
	parentName := creator.pkg
	if creator.pkg == "" {
		parentName = "<global>"
	}
	parentName = creator.filename + ":" + parentName
	if outer != nil {
		parentType, parentName = "METHOD", outer.fullName
	} else if enclosing := creator.currentType(); enclosing != nil {
		parentType, parentName = "TYPE_DECL", enclosing.info.fullName
	}
	if info == nil {
		// A local class: its name is scoped by the method that declares it.
		name := creator.text(field(node, "name"))
		full := name
		if outer != nil {
			full = outer.base + "$" + name
		}
		creator.declared[name] = full
		info = creator.buildInfo(node, field(node, "body"), name, full)
	}
	creator.lowerType(node, field(node, "body"), info, parent, parentType, parentName, outer)
}

func (creator *creator) lowerType(node, body *ts.Node, info *typeInfo, parent graph.Handle, parentType, parentName string, outer *scope) {
	code := creator.text(node)
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	}
	handle := creator.add(schema.TypeDecl, node, parent, nil, code)
	creator.string(handle, schema.Name, info.name)
	creator.string(handle, schema.FullName, info.fullName)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	creator.string(handle, schema.ASTParentType, parentType)
	creator.string(handle, schema.ASTParentFullName, parentName)
	creator.withTypeParameters(info.tparams, func() {
		for _, base := range creator.baseTypes(node) {
			reference := creator.add(schema.TypeRef, nil, handle, nil, base)
			creator.string(reference, schema.TypeFullName, base)
			creator.string(reference, schema.ParserTypeName, "inherits_from")
		}
		interfaceLike := node.Kind() == "interface_declaration" || node.Kind() == "annotation_type_declaration"
		state := &typeState{info: info, handle: handle, outer: outer, interfaceLike: interfaceLike}
		creator.typeStack = append(creator.typeStack, state)
		creator.members(node, body, state)
		creator.typeStack = creator.typeStack[:len(creator.typeStack)-1]
		creator.typeModifiers(node, handle)
	})
}

// baseTypes are javasrc2cpg's inheritsFromTypeFullName: java.lang.Object when a
// class or interface extends nothing, java.lang.Enum or java.lang.Record, then the
// extended and implemented types.
func (creator *creator) baseTypes(node *ts.Node) []string {
	var bases []string
	collect := func(list *ts.Node) {
		for _, part := range children(list) {
			if part.Kind() == "type_list" {
				for _, base := range children(part) {
					bases = append(bases, creator.typeText(base))
				}
			}
		}
	}
	switch node.Kind() {
	case "enum_declaration":
		bases = append(bases, "java.lang.Enum")
	case "record_declaration":
		bases = append(bases, "java.lang.Record")
	case "class_declaration":
		if superclass := field(node, "superclass"); superclass != nil {
			if parts := children(superclass); len(parts) > 0 {
				bases = append(bases, creator.typeText(parts[0]))
			}
		} else {
			bases = append(bases, "java.lang.Object")
		}
	case "interface_declaration":
		if extends := childOfKind(node, "extends_interfaces"); extends == nil {
			bases = append(bases, "java.lang.Object")
		} else {
			collect(extends)
		}
	}
	if interfaces := field(node, "interfaces"); interfaces != nil {
		collect(interfaces)
	}
	return bases
}

func (creator *creator) typeModifiers(node *ts.Node, handle graph.Handle) {
	creator.annotations(node, handle)
	for _, modifier := range modifiers(creator, node) {
		switch modifier {
		case "static", "final", "public", "private", "protected", "abstract":
			creator.modifier(nil, handle, strings.ToUpper(modifier))
		}
	}
}

// members lowers the body of a type.
func (creator *creator) members(node, body *ts.Node, state *typeState) {
	info := state.info
	var members []*ts.Node
	if body != nil {
		members = bodyMembers(body)
	}
	// Pass 1: the initializers that every constructor (or <clinit>) runs.
	for _, member := range members {
		switch member.Kind() {
		case "field_declaration", "constant_declaration":
			static := state.interfaceLike || member.Kind() == "constant_declaration" || hasModifier(creator, member, "static")
			for _, declarator := range children(member) {
				if declarator.Kind() == "variable_declarator" && field(declarator, "value") != nil {
					typeName := info.fields[creator.text(field(declarator, "name"))].typeName
					item := initItem{node: declarator, typeName: typeName, static: static}
					if static {
						state.static = append(state.static, item)
					} else {
						state.instance = append(state.instance, item)
					}
				}
			}
		case "static_initializer":
			state.static = append(state.static, initItem{node: member, static: true})
		case "block":
			state.instance = append(state.instance, initItem{node: member})
		case "enum_constant":
			state.static = append(state.static, initItem{node: member, typeName: info.fullName, static: true, enum: true})
		}
	}
	if node.Kind() == "record_declaration" {
		creator.recordComponents(node, state)
	}
	if info.lombokLogger != "" {
		creator.memberNode(nil, state, "log", info.lombokLogger, "private static final "+info.lombokLogger+" log", "PRIVATE", "STATIC", "FINAL")
	}
	constructors := 0
	for _, member := range members {
		if creator.err != nil {
			return
		}
		switch member.Kind() {
		case "field_declaration", "constant_declaration":
			creator.fieldMembers(member, state)
		case "enum_constant":
			creator.enumMember(member, state)
		case "method_declaration", "annotation_type_element_declaration":
			creator.method(member, state)
		case "constructor_declaration", "compact_constructor_declaration":
			constructors++
			creator.constructor(member, state)
		case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration", "annotation_type_declaration":
			creator.typeDecl(member, state.handle, nil)
		case "static_initializer", "block":
			// Run by <clinit> or by the constructors.
		default:
			creator.unknown(member, state.handle, nil)
		}
	}
	if !state.interfaceLike && constructors == 0 {
		creator.defaultConstructor(node, state)
	} else if node.Kind() == "record_declaration" && !creator.hasCanonicalConstructor(node, members) {
		creator.defaultConstructor(node, state)
	}
	if len(state.static) > 0 {
		creator.staticInitializer(node, state)
	}
}

func (creator *creator) memberNode(native *ts.Node, state *typeState, name, typeName, code string, mods ...string) graph.Handle {
	member := creator.add(schema.Member, native, state.handle, nil, code)
	creator.string(member, schema.Name, name)
	creator.typed(member, typeName)
	for _, modifier := range mods {
		creator.modifier(nil, member, modifier)
	}
	return member
}

func (creator *creator) fieldMembers(node *ts.Node, state *typeState) {
	var mods []string
	for _, modifier := range modifiers(creator, node) {
		switch modifier {
		case "public", "private", "protected", "static", "final", "volatile", "transient":
			mods = append(mods, strings.ToUpper(modifier))
		}
	}
	if state.interfaceLike {
		mods = []string{"PUBLIC", "STATIC", "FINAL"}
	}
	for _, declarator := range children(node) {
		if declarator.Kind() != "variable_declarator" {
			continue
		}
		name := creator.text(field(declarator, "name"))
		typeName := state.info.fields[name].typeName
		member := creator.memberNode(declarator, state, name, typeName, creator.text(field(node, "type"))+" "+creator.text(declarator), mods...)
		creator.annotations(node, member)
	}
}

func (creator *creator) enumMember(node *ts.Node, state *typeState) {
	name := creator.text(field(node, "name"))
	creator.memberNode(node, state, name, state.info.fullName, creator.text(node), "PUBLIC", "STATIC", "FINAL")
}

func (creator *creator) recordComponents(node *ts.Node, state *typeState) {
	parameters := field(node, "parameters")
	if parameters == nil {
		return
	}
	explicit := state.info.methods
	for _, component := range creator.parameters(parameters) {
		creator.memberNode(component.node, state, component.name, component.typeName, component.code, "PRIVATE", "FINAL")
		declared := false
		for _, method := range explicit[component.name] {
			declared = declared || method.params == 0
		}
		if !declared {
			creator.recordAccessor(component, state)
		}
	}
}

// recordAccessor is javasrc2cpg's astForRecordParameterAccessor: a public method
// returning this.<component>.
func (creator *creator) recordAccessor(component param, state *typeState) {
	signature := component.typeName + "()"
	fullName := state.info.fullName + "." + component.name + ":" + signature
	method := creator.add(schema.Method, component.node, state.handle, nil, "public "+component.typeName+" "+component.name+"()")
	creator.methodProperties(method, component.name, fullName, signature, state)
	current := &scope{method: method, fullName: fullName, base: state.info.fullName + "." + component.name, class: state.info, frames: []map[string]string{{}}}
	this := creator.thisParameter(component.node, method, current, state)
	returns := creator.block(nil, method, current, "")
	statement := creator.add(schema.Return, component.node, returns, current, "return this."+component.name)
	access := creator.selfAccess(component.node, statement, current, "this", state.info.fullName, component.name, component.typeName)
	creator.argument(statement, access, 1, "")
	returned := creator.add(schema.MethodReturn, component.node, method, current, component.typeName)
	creator.typed(returned, component.typeName)
	creator.modifier(nil, method, "PUBLIC")
	creator.modifier(nil, method, "VIRTUAL")
	creator.outParameters(method, current, []paramNode{this})
}

func (creator *creator) hasCanonicalConstructor(node *ts.Node, members []*ts.Node) bool {
	parameters := field(node, "parameters")
	count := len(creator.parameters(parameters))
	for _, member := range members {
		switch member.Kind() {
		case "compact_constructor_declaration":
			return true
		case "constructor_declaration":
			if list := field(member, "parameters"); len(creator.parameters(list)) == count {
				return true
			}
		}
	}
	return false
}

func (creator *creator) methodProperties(method graph.Handle, name, fullName, signature string, state *typeState) {
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.Signature, signature)
	creator.string(method, schema.ParserTypeName, "method_declaration")
	creator.string(method, schema.ASTParentType, "TYPE_DECL")
	creator.string(method, schema.ASTParentFullName, state.info.fullName)
}

// paramNode is a lowered parameter, kept to create its output parameter.
type paramNode struct {
	handle   graph.Handle
	native   *ts.Node
	code     string
	name     string
	typeName string
	index    int32
	variadic bool
	kind     string
}

func isPrimitive(typeName string) bool {
	switch typeName {
	case "int", "long", "short", "byte", "char", "boolean", "double", "float":
		return true
	}
	return false
}

func (creator *creator) parameterNode(native *ts.Node, method graph.Handle, current *scope, name, typeName, code, kind string, index int32, variadic bool) paramNode {
	handle := creator.add(schema.MethodParameterIn, native, method, current, code)
	creator.string(handle, schema.Name, name)
	creator.typed(handle, typeName)
	creator.string(handle, schema.ParserTypeName, kind)
	creator.check(creator.output.SetInt(handle, schema.Index, index))
	strategy := schema.BySharing
	if isPrimitive(typeName) {
		strategy = schema.ByValue
	}
	creator.byteValue(handle, schema.EvaluationStrategy, strategy)
	if variadic {
		creator.byteValue(handle, schema.IsVariadic, 1)
	}
	current.declare(name, typeName)
	return paramNode{handle, native, code, name, typeName, index, variadic, kind}
}

func (creator *creator) thisParameter(native *ts.Node, method graph.Handle, current *scope, state *typeState) paramNode {
	return creator.parameterNode(native, method, current, "this", state.info.fullName, "this", "this", 0, false)
}

// outParameters is the MethodDecoratorPass: every parameter has a linked output parameter.
func (creator *creator) outParameters(method graph.Handle, current *scope, inputs []paramNode) {
	for _, in := range inputs {
		out := creator.add(schema.MethodParameterOut, in.native, method, current, in.code)
		creator.string(out, schema.Name, in.name)
		creator.typed(out, in.typeName)
		creator.string(out, schema.ParserTypeName, in.kind)
		creator.check(creator.output.SetInt(out, schema.Index, in.index))
		creator.byteValue(out, schema.EvaluationStrategy, schema.BySharing)
		if in.variadic {
			creator.byteValue(out, schema.IsVariadic, 1)
		}
		creator.edge(schema.ParameterLink, in.handle, out)
	}
}

// methodSpec describes a method-like declaration to lower.
type methodSpec struct {
	node   *ts.Node
	name   string
	h      header
	static bool
	ctor   bool
	body   *ts.Node
	code   string
	mods   []string
	// prologue lowers the initializers that run first in a constructor.
	prologue func(block graph.Handle, current *scope)
	// epilogue lowers what runs last (a record's field assignments).
	epilogue func(block graph.Handle, current *scope)
	// annotated is the declaration whose annotations the method carries.
	annotated *ts.Node
}

func (creator *creator) method(node *ts.Node, state *typeState) {
	h := creator.methodHeader(node, state.info.fullName)
	if node.Kind() == "annotation_type_element_declaration" {
		h = header{ret: creator.typeText(field(node, "type"))}
		h.finish(state.info.fullName, creator.text(field(node, "name")))
	}
	body := field(node, "body")
	static := hasModifier(creator, node, "static")
	code := strings.TrimSpace(creator.text(node))
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	}
	var mods []string
	declared := modifiers(creator, node)
	has := func(name string) bool {
		for _, modifier := range declared {
			if modifier == name {
				return true
			}
		}
		return false
	}
	switch {
	case has("public"):
		mods = append(mods, "PUBLIC")
	case has("private"):
		mods = append(mods, "PRIVATE")
	case has("protected"):
		mods = append(mods, "PROTECTED")
	case state.interfaceLike:
		mods = append(mods, "PUBLIC")
	}
	if has("abstract") || (state.interfaceLike && body == nil) {
		mods = append(mods, "ABSTRACT")
	}
	if static {
		mods = append(mods, "STATIC")
	} else {
		mods = append(mods, "VIRTUAL")
	}
	for _, extra := range []string{"final", "native", "synchronized", "default", "strictfp"} {
		if has(extra) {
			mods = append(mods, strings.ToUpper(extra))
		}
	}
	creator.methodLike(methodSpec{node: node, name: creator.text(field(node, "name")), h: h, static: static, body: body, code: code, mods: mods, annotated: node}, state)
}

func (creator *creator) constructor(node *ts.Node, state *typeState) {
	var h header
	if node.Kind() == "compact_constructor_declaration" {
		h = header{ret: "void"}
		creator.withTypeParameters(nil, func() {
			if parameters := field(state.info.node, "parameters"); parameters != nil {
				h.params = creator.parameters(parameters)
			}
		})
		h.finish(state.info.fullName, "<init>")
	} else {
		h = creator.constructorHeader(node, state.info.fullName)
	}
	body := field(node, "body")
	code := creator.text(node)
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	}
	var mods []string
	for _, modifier := range modifiers(creator, node) {
		switch modifier {
		case "public", "private", "protected":
			mods = append(mods, strings.ToUpper(modifier))
		}
	}
	mods = append(mods, "CONSTRUCTOR")
	spec := methodSpec{node: node, name: "<init>", h: h, ctor: true, body: body, code: code, mods: mods, annotated: node}
	if node.Kind() == "compact_constructor_declaration" {
		spec.epilogue = func(block graph.Handle, current *scope) {
			creator.recordAssignments(node, h.params, block, current, state)
		}
	}
	creator.methodLike(spec, state)
}

// defaultConstructor is the constructor javasrc2cpg adds to a class without one;
// for a record it is the canonical constructor assigning every component.
func (creator *creator) defaultConstructor(node *ts.Node, state *typeState) {
	h := header{ret: "void"}
	if node.Kind() == "record_declaration" {
		if parameters := field(node, "parameters"); parameters != nil {
			creator.withTypeParameters(state.info.tparams, func() { h.params = creator.parameters(parameters) })
		}
	}
	h.finish(state.info.fullName, "<init>")
	spec := methodSpec{node: node, name: "<init>", h: h, ctor: true, code: state.info.name + "()", mods: []string{"PUBLIC", "CONSTRUCTOR"}}
	if node.Kind() == "record_declaration" {
		spec.epilogue = func(block graph.Handle, current *scope) {
			creator.recordAssignments(node, h.params, block, current, state)
		}
	}
	creator.methodLike(spec, state)
}

func (creator *creator) recordAssignments(node *ts.Node, params []param, block graph.Handle, current *scope, state *typeState) {
	for _, component := range params {
		assignment := creator.operator(component.node, block, current, "<operator>.assignment", "this."+component.name+" = "+component.name, component.typeName)
		target := creator.selfAccess(component.node, assignment, current, "this", state.info.fullName, component.name, component.typeName)
		creator.argument(assignment, target, 1, "")
		creator.argument(assignment, creator.identifier(component.node, assignment, current, component.name, component.typeName), 2, "")
	}
}

// staticInitializer is javasrc2cpg's <clinit>: static field initializers, static
// blocks and enum constants in source order.
func (creator *creator) staticInitializer(node *ts.Node, state *typeState) {
	h := header{ret: "void"}
	h.finish(state.info.fullName, "<clinit>")
	spec := methodSpec{node: node, name: "<clinit>", h: h, static: true, code: "<clinit>", mods: []string{"STATIC"}}
	spec.prologue = func(block graph.Handle, current *scope) {
		for _, item := range state.static {
			creator.initItem(item, block, current, state)
		}
	}
	creator.methodLike(spec, state)
}

// methodLike lowers one METHOD with its parameters, body, return and modifiers.
func (creator *creator) methodLike(spec methodSpec, state *typeState) {
	if !creator.enter() {
		creator.leave()
		return
	}
	defer creator.leave()
	method := creator.add(schema.Method, spec.node, state.handle, nil, spec.code)
	creator.methodProperties(method, spec.name, spec.h.fullName, spec.h.signature, state)
	if spec.node != nil {
		creator.string(method, schema.ParserTypeName, spec.node.Kind())
	}
	current := &scope{
		method: method, fullName: spec.h.fullName, base: state.info.fullName + "." + spec.name,
		static: spec.static, class: state.info, frames: []map[string]string{{}}, parent: state.outer,
	}
	creator.withTypeParameters(spec.h.typeParams, func() {
		var inputs []paramNode
		if !spec.static {
			inputs = append(inputs, creator.thisParameter(spec.node, method, current, state))
		}
		for i, p := range spec.h.params {
			kind := "formal_parameter"
			if p.varargs {
				kind = "spread_parameter"
			}
			input := creator.parameterNode(p.node, method, current, p.name, p.typeName, p.code, kind, int32(i+1), p.varargs)
			creator.annotations(p.node, input.handle)
			inputs = append(inputs, input)
		}
		block := creator.block(spec.body, method, current, "")
		current.block = block
		creator.methodBody(spec, block, current, state)
		returned := creator.add(schema.MethodReturn, spec.node, method, current, spec.h.ret)
		creator.typed(returned, spec.h.ret)
		strategy := schema.BySharing
		if isPrimitive(spec.h.ret) {
			strategy = schema.ByValue
		}
		creator.byteValue(returned, schema.EvaluationStrategy, strategy)
		for _, modifier := range spec.mods {
			creator.modifier(nil, method, modifier)
		}
		if spec.annotated != nil {
			creator.annotations(spec.annotated, method)
		}
		creator.outParameters(method, current, inputs)
	})
}

func (creator *creator) methodBody(spec methodSpec, block graph.Handle, current *scope, state *typeState) {
	var statements []*ts.Node
	if spec.body != nil {
		statements = children(spec.body)
	}
	if spec.ctor {
		// An explicit this(...) call runs the other constructor's initializers; after
		// super(...) the initializers of this class run, then the rest of the body.
		explicit := -1
		if len(statements) > 0 && statements[0].Kind() == "explicit_constructor_invocation" {
			explicit = 0
			creator.statement(statements[0], block, current)
		}
		if explicit < 0 || creator.text(field(statements[0], "constructor")) != "this" {
			for _, item := range state.instance {
				creator.initItem(item, block, current, state)
			}
		}
		if explicit == 0 {
			statements = statements[1:]
		}
	}
	if spec.prologue != nil {
		spec.prologue(block, current)
	}
	creator.statementList(statements, block, current)
	if spec.epilogue != nil {
		spec.epilogue(block, current)
	}
}

// initItem lowers one initializer into a method body.
func (creator *creator) initItem(item initItem, block graph.Handle, current *scope, state *typeState) {
	switch {
	case item.enum:
		name := creator.text(field(item.node, "name"))
		target := func(parent graph.Handle) graph.Handle {
			return creator.selfAccess(item.node, parent, current, state.info.name, state.info.fullName, name, state.info.fullName)
		}
		creator.allocAndInit(item.node, nil, field(item.node, "arguments"), field(item.node, "body"), state.info.fullName, block, current, target,
			state.info.name+"."+name+" = new "+state.info.name+"()")
	case item.node.Kind() == "variable_declarator":
		name := creator.text(field(item.node, "name"))
		target := func(parent graph.Handle) graph.Handle {
			if item.static {
				return creator.selfAccess(item.node, parent, current, state.info.name, state.info.fullName, name, item.typeName)
			}
			return creator.selfAccess(item.node, parent, current, "this", state.info.fullName, name, item.typeName)
		}
		creator.assignValue(item.node, field(item.node, "value"), item.typeName, block, current, target, creator.text(item.node))
	default:
		blockNode := item.node
		if blockNode.Kind() == "static_initializer" {
			if inner := childOfKind(blockNode, "block"); inner != nil {
				blockNode = inner
			}
		}
		creator.statement(blockNode, block, current)
	}
}

//go:build cgo

package java

import (
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// creationType is what a class instance creation creates.
type creationType struct {
	// typeName is the full name of the created type; for an anonymous class it is
	// scope.Base$N, as javasrc2cpg names it.
	typeName string
	// base is the declared type of "new Base(...)" and anonymous the class name Base$N.
	base, anonymous string
}

func (creator *creator) creationTypeOf(typeNode *ts.Node, body *ts.Node, override string, current *scope) creationType {
	result := creationType{base: override}
	if typeNode != nil {
		result.base = creator.typeText(typeNode)
	}
	result.typeName = result.base
	if body == nil {
		return result
	}
	raw := stripGenerics(creator.text(typeNode))
	if typeNode == nil {
		raw = result.base[strings.LastIndex(result.base, ".")+1:]
	}
	state := creator.currentType()
	index := 0
	scopeName := "<unresolvedNamespace>"
	if state != nil {
		index = state.info.anonymous
		state.info.anonymous++
		scopeName = state.info.fullName
	}
	if current != nil && current.base != "" {
		scopeName = current.base
	}
	result.anonymous = raw + "$" + strconv.Itoa(index)
	result.typeName = scopeName + "." + result.anonymous
	return result
}

// allocAndInit lowers "target = alloc; target.<init>(args)", javasrc2cpg's form of
// a class instance creation, with the anonymous class declared if there is a body.
func (creator *creator) allocAndInit(native, typeNode, arguments, body *ts.Node, override string, parent graph.Handle, current *scope,
	target func(graph.Handle) graph.Handle, code string) {
	created := creator.creationTypeOf(typeNode, body, override, current)
	creator.allocAndInitWith(native, created, arguments, body, parent, current, target, code)
}

func (creator *creator) allocAndInitWith(native *ts.Node, created creationType, arguments, body *ts.Node, parent graph.Handle, current *scope,
	target func(graph.Handle) graph.Handle, code string) {
	assignment := creator.operator(native, parent, current, "<operator>.assignment", code, created.typeName)
	creator.argument(assignment, target(assignment), 1, "")
	alloc := creator.operator(native, assignment, current, "<operator>.alloc", creator.text(native), created.typeName)
	creator.argument(assignment, alloc, 2, "")
	// "outer.new Inner(args)" passes the outer instance as the first argument.
	var outer *ts.Node
	if native.Kind() == "object_creation_expression" {
		outer = creationScope(native)
	}
	count, start := argumentCount(arguments), int32(1)
	if outer != nil {
		count++
		start = 2
	}
	fullName, signature := creator.initName(created.typeName, count)
	init := creator.methodCall(native, parent, current, creator.text(native), "<init>", fullName, signature, "void", "static")
	creator.receiver(init, target(init))
	if outer != nil {
		creator.argument(init, creator.expression(outer, init, current), 1, "")
	}
	creator.arguments(arguments, init, current, start)
	if body != nil {
		creator.anonymousClass(native, body, created, current)
	}
}

// objectCreation lowers "new T(args)" in expression position as javasrc2cpg's
// BLOCK: a LOCAL $objN, its alloc assignment, the <init> call and the identifier.
func (creator *creator) objectCreation(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	body := childOfKind(node, "class_body")
	created := creator.creationTypeOf(field(node, "type"), body, "", current)
	name := "$obj" + strconv.Itoa(creator.objects)
	creator.objects++
	block := creator.block(node, parent, current, strings.TrimSpace(creator.text(node)))
	creator.typed(block, created.typeName)
	creator.local(node, block, current, name, created.typeName)
	target := func(parent graph.Handle) graph.Handle {
		return creator.identifier(node, parent, current, name, created.typeName)
	}
	creator.allocAndInitWith(node, created, field(node, "arguments"), body, block, current, target, name+" = "+strings.TrimSpace(creator.text(node)))
	creator.identifier(node, block, current, name, created.typeName)
	return block
}

// anonymousClass declares the class of "new Base() { ... }" as a TYPE_DECL of the
// enclosing type.
func (creator *creator) anonymousClass(native, body *ts.Node, created creationType, current *scope) {
	state := creator.currentType()
	if state == nil {
		creator.unknown(native, 0, current)
		return
	}
	info := creator.buildInfo(native, body, created.anonymous, created.typeName)
	info.super = created.base
	info.inherits = true
	code := strings.TrimSpace(string(creator.source[native.StartByte():body.StartByte()]))
	handle := creator.add(schema.TypeDecl, native, state.handle, nil, code)
	creator.string(handle, schema.Name, created.anonymous)
	creator.string(handle, schema.FullName, created.typeName)
	creator.string(handle, schema.ParserTypeName, native.Kind())
	creator.string(handle, schema.ASTParentType, "METHOD")
	if current != nil {
		creator.string(handle, schema.ASTParentFullName, current.fullName)
	}
	reference := creator.add(schema.TypeRef, nil, handle, nil, created.base)
	creator.string(reference, schema.TypeFullName, created.base)
	creator.string(reference, schema.ParserTypeName, "inherits_from")
	inner := &typeState{info: info, handle: handle, outer: current}
	creator.typeStack = append(creator.typeStack, inner)
	creator.withTypeParameters(nil, func() { creator.members(native, body, inner) })
	creator.typeStack = creator.typeStack[:len(creator.typeStack)-1]
}

func (creator *creator) arrayCreationType(node *ts.Node) string {
	typeName := creator.typeText(field(node, "type"))
	depth := 0
	for _, child := range children(node) {
		switch child.Kind() {
		case "dimensions_expr":
			depth++
		case "dimensions":
			depth += strings.Count(creator.text(child), "[")
		}
	}
	return typeName + strings.Repeat("[]", depth)
}

func (creator *creator) arrayCreation(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	typeName := creator.arrayCreationType(node)
	if value := field(node, "value"); value != nil {
		// "new T[] { ... }" is only the initializer, with the whole expression as its code.
		return creator.arrayInitializer(value, parent, current, typeName, code)
	}
	call := creator.operator(node, parent, current, "<operator>.alloc", code, typeName)
	position := int32(1)
	for _, child := range children(node) {
		if child.Kind() != "dimensions_expr" {
			continue
		}
		for _, dimension := range children(child) {
			if dimension.Kind() == "annotation" || dimension.Kind() == "marker_annotation" {
				continue
			}
			if value := creator.expression(dimension, call, current); value != 0 {
				creator.argument(call, value, position, "")
				position++
			}
		}
	}
	return call
}

// arrayInitializer lowers "{a, b}" to <operator>.arrayInitializer with the first
// maxInitializers elements, and a placeholder literal for the rest as javasrc2cpg does.
func (creator *creator) arrayInitializer(node *ts.Node, parent graph.Handle, current *scope, typeName, code string) graph.Handle {
	call := creator.operator(node, parent, current, "<operator>.arrayInitializer", code, typeName)
	element := strings.TrimSuffix(typeName, "[]")
	position := int32(1)
	for _, child := range children(node) {
		if creator.err != nil {
			break
		}
		if position > maxInitializers {
			placeholder := creator.literal(node, call, current, "<too-many-initializers>", "ANY")
			creator.argument(call, placeholder, position, "")
			break
		}
		var value graph.Handle
		if child.Kind() == "array_initializer" {
			value = creator.arrayInitializer(child, call, current, element, creator.text(child))
		} else {
			value = creator.expression(child, call, current)
		}
		if value != 0 {
			creator.argument(call, value, position, "")
			position++
		}
	}
	return call
}

// usesThis reports whether a lambda body refers to this, super, a method of the
// class without a receiver or a field of it, in which case javasrc2cpg gives the
// lambda a this parameter.
func (creator *creator) usesThis(node *ts.Node, current *scope, depth int) bool {
	if depth > 200 {
		return true
	}
	switch node.Kind() {
	case "this", "super":
		return true
	case "method_invocation":
		if field(node, "object") == nil {
			return true
		}
	case "identifier":
		if current != nil && current.class != nil {
			if f, ok := current.class.fields[creator.text(node)]; ok && !f.static {
				if _, local := current.lookup(creator.text(node)); !local {
					return true
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if child := node.NamedChild(i); !isComment(child) && creator.usesThis(child, current, depth+1) {
			return true
		}
	}
	return false
}

// lambda lowers a lambda as javasrc2cpg does: a METHOD named <lambda>N of the
// enclosing type (with a TYPE_DECL of the same name) and, where the lambda is, a
// METHOD_REF to it. Captured variables stay plain identifiers: there are no
// closure bindings.
func (creator *creator) lambda(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	state := creator.currentType()
	if state == nil {
		return creator.unknown(node, parent, current)
	}
	name := "<lambda>" + strconv.Itoa(creator.lambdas)
	creator.lambdas++
	var params []param
	switch list := field(node, "parameters"); {
	case list == nil:
	case list.Kind() == "identifier":
		params = []param{{name: creator.text(list), typeName: "ANY", code: creator.text(list), node: list}}
	case list.Kind() == "inferred_parameters":
		for _, identifier := range children(list) {
			params = append(params, param{name: creator.text(identifier), typeName: "ANY", code: creator.text(identifier), node: identifier})
		}
	default:
		params = creator.parameters(list)
	}
	body := field(node, "body")
	usesThis := current != nil && !current.static && body != nil && creator.usesThis(body, current, 0)
	signature := unresolvedSignature(len(params))
	fullName := state.info.fullName + "." + name + ":" + signature
	method := creator.add(schema.Method, node, state.handle, nil, "<lambda>")
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.Signature, signature)
	creator.string(method, schema.ParserTypeName, node.Kind())
	creator.string(method, schema.ASTParentType, "TYPE_DECL")
	creator.string(method, schema.ASTParentFullName, state.info.fullName)
	lscope := &scope{method: method, fullName: fullName, base: state.info.fullName + "." + name, static: !usesThis,
		class: state.info, frames: []map[string]string{{}}, parent: current}
	var inputs []paramNode
	if usesThis {
		inputs = append(inputs, creator.thisParameter(node, method, lscope, state))
	}
	for i, p := range params {
		kind := "formal_parameter"
		if p.node != nil && p.node.Kind() == "identifier" {
			kind = "inferred_parameter"
		}
		inputs = append(inputs, creator.parameterNode(p.node, method, lscope, p.name, p.typeName, p.code, kind, int32(i+1), false))
	}
	block := creator.block(body, method, lscope, "")
	lscope.block = block
	switch {
	case body == nil:
	case body.Kind() == "block":
		creator.statementList(children(body), block, lscope)
	default:
		// An expression body returns its value.
		statement := creator.add(schema.Return, body, block, lscope, "return "+creator.text(body))
		creator.string(statement, schema.ParserTypeName, body.Kind())
		creator.argument(statement, creator.expression(body, statement, lscope), 1, "")
	}
	returned := creator.add(schema.MethodReturn, node, method, lscope, "ANY")
	creator.typed(returned, "ANY")
	creator.modifier(nil, method, "VIRTUAL")
	if !usesThis {
		creator.modifier(nil, method, "STATIC")
	}
	creator.modifier(nil, method, "PRIVATE")
	creator.modifier(nil, method, "LAMBDA")
	creator.outParameters(method, lscope, inputs)
	declaration := creator.add(schema.TypeDecl, node, state.handle, nil, "<lambda>")
	creator.string(declaration, schema.Name, name)
	creator.string(declaration, schema.FullName, fullName)
	creator.string(declaration, schema.ParserTypeName, node.Kind())
	creator.string(declaration, schema.ASTParentType, "TYPE_DECL")
	creator.string(declaration, schema.ASTParentFullName, state.info.fullName)
	base := creator.add(schema.TypeRef, nil, declaration, nil, "java.lang.Object")
	creator.string(base, schema.TypeFullName, "java.lang.Object")
	creator.string(base, schema.ParserTypeName, "inherits_from")
	reference := creator.add(schema.MethodRef, node, parent, current, fullName)
	creator.string(reference, schema.MethodFullName, fullName)
	creator.string(reference, schema.ParserTypeName, node.Kind())
	creator.typed(reference, fullName)
	// Joern's method-ref linker gives a lambda's METHOD_REF a REF edge to its method.
	creator.edge(schema.Ref, reference, method)
	return reference
}

// methodReference lowers "q::name" to a METHOD_REF whose target is named from the
// qualifier's type. javasrc2cpg builds a lambda method for it; here the target
// is unresolved: its signature is <unresolvedSignature> without a parameter count.
// A qualifier that is an expression is lowered below the METHOD_REF.
func (creator *creator) methodReference(node *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	parts := children(node)
	name := "new"
	if last := node.Child(node.ChildCount() - 1); last != nil && last.Kind() == "identifier" {
		name = creator.text(last)
	}
	var qualifier *ts.Node
	if len(parts) > 0 {
		qualifier = parts[0]
	}
	namespace := "<unresolvedNamespace>"
	reference := creator.add(schema.MethodRef, node, parent, current, code)
	creator.string(reference, schema.ParserTypeName, node.Kind())
	if qualifier != nil {
		switch kind := qualifier.Kind(); {
		case kind == "identifier" && creator.isTypeReference(qualifier, current):
			full, _ := creator.isTypeName(creator.text(qualifier))
			if full == "" {
				full = creator.text(qualifier)
			}
			namespace = full
		case kind == "type_identifier" || kind == "generic_type" || kind == "scoped_type_identifier" || kind == "array_type":
			namespace = creator.typeText(qualifier)
		default:
			value := creator.expression(qualifier, reference, current)
			if typeName := creator.typeOf(value); typeName != "ANY" {
				namespace = typeName
			}
		}
	}
	creator.string(reference, schema.MethodFullName, namespace+"."+name+":<unresolvedSignature>")
	creator.typed(reference, "ANY")
	return reference
}

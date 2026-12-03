//go:build cgo

package javascript

import (
	"fmt"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type parameterInput struct {
	handle   graph.Handle
	native   *ts.Node
	code     string
	name     string
	parser   string
	index    int32
	variadic bool
	typeName string
}

func (creator *creator) parameter(native *ts.Node, method graph.Handle, name, code, parser string, index int32, variadic bool, typeName string) parameterInput {
	handle := creator.add(schema.MethodParameterIn, native, method, code)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.TypeFullName, typeName)
	creator.string(handle, schema.ParserTypeName, parser)
	creator.setInt(handle, schema.Index, index)
	creator.setByte(handle, schema.EvaluationStrategy, schema.ByValue)
	if variadic {
		creator.setByte(handle, schema.IsVariadic, 1)
	}
	return parameterInput{handle, native, code, name, parser, index, variadic, typeName}
}

// outputParameters is Joern's MethodDecoratorPass: every METHOD_PARAMETER_IN has a
// METHOD_PARAMETER_OUT that mirrors it and is linked from it.
func (creator *creator) outputParameters(method graph.Handle, inputs []parameterInput) {
	for _, input := range inputs {
		out := creator.add(schema.MethodParameterOut, input.native, method, input.code)
		creator.string(out, schema.Name, input.name)
		creator.string(out, schema.TypeFullName, input.typeName)
		creator.string(out, schema.ParserTypeName, input.parser)
		creator.setInt(out, schema.Index, input.index)
		creator.setByte(out, schema.EvaluationStrategy, schema.ByValue)
		if input.variadic {
			creator.setByte(out, schema.IsVariadic, 1)
		}
		creator.edge(schema.ParameterLink, input.handle, out)
	}
}

func hasToken(node *ts.Node, token string) bool {
	for i := uint(0); i < node.ChildCount(); i++ {
		if child := node.Child(i); !child.IsNamed() && child.Kind() == token {
			return true
		}
	}
	return false
}

// methodKey is the text of the name of a method, a computed name without brackets.
func (creator *creator) methodKey(node *ts.Node) string {
	key := field(node, "name")
	if key != nil && key.Kind() == "computed_property_name" {
		return creator.code(first(named(key)))
	}
	return creator.code(key)
}

func (creator *creator) isConstructor(node *ts.Node) bool {
	if node.Kind() != "method_definition" || hasToken(node, "static") {
		return false
	}
	parent := node.Parent()
	return parent != nil && parent.Kind() == "class_body" && creator.text(field(node, "name")) == "constructor"
}

// methodName is jssrc2cpg's calcMethodNameAndFullName: the name of a function and its
// full name, which is unique in the file. The result is kept for the node.
func (creator *creator) methodName(node *ts.Node, constructor bool) functionName {
	if cached, found := creator.functions[node.Id()]; found {
		return cached
	}
	var intended string
	switch {
	case constructor || creator.isConstructor(node):
		intended = "<init>"
	case node.Kind() == "method_definition":
		key := field(node, "name")
		switch parent := node.Parent(); {
		case key != nil && key.Kind() == "computed_property_name" && parent != nil && parent.Kind() == "object":
			intended = creator.unusedName("_computed_object_method")
		case strings.HasPrefix(creator.methodKey(node), "'"):
			intended = creator.closureName()
		default:
			intended = creator.methodKey(node)
		}
	default:
		if name := field(node, "name"); name != nil {
			intended = creator.text(name)
		} else {
			intended = creator.closureName()
		}
	}
	prefix := creator.filename + ":" + creator.scopePath() + ":"
	name := intended
	for i := 1; creator.fullNames[prefix+name]; i++ {
		name = fmt.Sprintf("%s%d", intended, i)
	}
	creator.fullNames[prefix+name] = true
	result := functionName{name, prefix + name}
	creator.functions[node.Id()] = result
	return result
}

func (creator *creator) closureName() string {
	name := fmt.Sprintf("<lambda>%d", creator.closures)
	creator.closures++
	return name
}

// functionOptions describe the function being lowered.
type functionOptions struct {
	// class is set for the constructor of a class: its field initializers run first.
	class *classState
	// synthetic is the constructor of a class that has none.
	synthetic bool
	modifiers []string
}

// function lowers a function, arrow function or method to a METHOD below the enclosing
// method or type declaration, with its TYPE_DECL and binding as jssrc2cpg does.
func (creator *creator) function(node *ts.Node, options functionOptions) (graph.Handle, functionName) {
	info := creator.methodName(node, options.class != nil)
	code := creator.code(node)
	if options.synthetic {
		code = "constructor() {}"
	}
	method := creator.add(schema.Method, node, creator.top().handle, code)
	creator.string(method, schema.Name, info.name)
	creator.string(method, schema.FullName, info.fullName)
	creator.string(method, schema.ParserTypeName, node.Kind())
	typeDecl := creator.functionTypeDecl(node, info.name, info.fullName)
	creator.bind(typeDecl, method)

	creator.methods = append(creator.methods, method)
	creator.parents = append(creator.parents, parentRef{method, schema.Method, info.fullName})
	creator.path = append(creator.path, info.name)
	defer func() {
		creator.methods = creator.methods[:len(creator.methods)-1]
		creator.parents = creator.parents[:len(creator.parents)-1]
		creator.path = creator.path[:len(creator.path)-1]
	}()

	inputs := []parameterInput{creator.parameter(node, method, "this", "this", "this", 0, false, anyType)}
	var setup []func(block graph.Handle)
	if !options.synthetic {
		inputs, setup = creator.parameters(node, method, inputs)
	}
	returned := creator.add(schema.MethodReturn, node, method, "RET")
	creator.string(returned, schema.TypeFullName, creator.declaredType(field(node, "return_type")))

	creator.modifier(node, method, "VIRTUAL")
	if strings.HasPrefix(info.name, "<lambda>") {
		creator.modifier(node, method, "LAMBDA")
	}
	for _, modifier := range options.modifiers {
		creator.modifier(node, method, modifier)
	}

	body := field(node, "body")
	if options.synthetic {
		body = nil
	}
	var native *ts.Node
	blockCode := ""
	if body != nil {
		native, blockCode = body, creator.code(body)
	}
	block := creator.block(native, method, blockCode)
	creator.pushBlock(block)
	if options.class != nil {
		if !options.synthetic && node.Kind() == "method_definition" {
			creator.parameterProperties(node, options.class, block)
		}
		creator.fieldInitializers(options.class, block)
	}
	for _, step := range setup {
		step(block)
	}
	switch {
	case body == nil:
	case body.Kind() == "statement_block":
		creator.statementList(named(body), block, true)
	default:
		// An arrow function whose body is an expression returns it.
		result := creator.add(schema.Return, body, block, strings.TrimSuffix(creator.code(body), ";"))
		creator.string(result, schema.ParserTypeName, body.Kind())
		creator.argument(result, creator.expression(body, result), 1)
	}
	creator.popBlock()
	creator.outputParameters(method, inputs)
	return method, info
}

// parameters creates the METHOD_PARAMETER_IN nodes of a function like jssrc2cpg's
// handleParameters. What a parameter needs in the body (defaults, destructuring) is
// returned as steps that run in the method's block.
func (creator *creator) parameters(node *ts.Node, method graph.Handle, inputs []parameterInput) ([]parameterInput, []func(graph.Handle)) {
	list := field(node, "parameters")
	var parameters []*ts.Node
	if list != nil {
		parameters = named(list)
	} else if single := field(node, "parameter"); single != nil {
		parameters = []*ts.Node{single}
	}
	var setup []func(graph.Handle)
	index := int32(0)
	for _, parameter := range parameters {
		code := creator.code(parameter)
		parameter := parameter
		pattern, value, typeName := parameter, (*ts.Node)(nil), anyType
		if parameter.Kind() == "required_parameter" || parameter.Kind() == "optional_parameter" {
			pattern, value = field(parameter, "pattern"), field(parameter, "value")
			typeName = creator.declaredType(field(parameter, "type"))
			if pattern == nil || pattern.Kind() == "this" {
				continue
			}
		}
		index++
		kind := pattern.Kind()
		if value != nil {
			kind = "assignment_pattern"
		}
		switch kind {
		case "identifier":
			inputs = append(inputs, creator.parameter(parameter, method, creator.text(pattern), code, pattern.Kind(), index, false, typeName))
		case "rest_pattern":
			name := strings.TrimSpace(strings.TrimPrefix(creator.text(pattern), "..."))
			inputs = append(inputs, creator.parameter(parameter, method, name, code, pattern.Kind(), index, true, typeName))
			setup = append(setup, func(block graph.Handle) { creator.local(parameter, block, name, anyType) })
		case "assignment_pattern":
			left := field(parameter, "left")
			if value != nil {
				left = pattern
			}
			if isPattern(left) {
				name := creator.unusedName(fmt.Sprintf("param%d", index))
				inputs = append(inputs, creator.parameter(parameter, method, name, code, parameter.Kind(), index, false, typeName))
				setup = append(setup, func(block graph.Handle) {
					creator.bindElement(parameter, block, parameter, creator.identifierGen(parameter, name), name, true, block)
				})
			} else {
				inputs = append(inputs, creator.parameter(parameter, method, creator.text(left), code, parameter.Kind(), index, false, typeName))
				name := creator.text(left)
				setup = append(setup, func(block graph.Handle) {
					creator.bindElement(parameter, block, parameter, creator.identifierGen(parameter, name), name, false, block)
				})
			}
		case "object_pattern", "array_pattern":
			name := creator.unusedName(fmt.Sprintf("param%d", index))
			inputs = append(inputs, creator.parameter(parameter, method, name, code, pattern.Kind(), index, false, typeName))
			setup = append(setup, func(block graph.Handle) {
				creator.bindPattern(pattern, block, creator.identifierGen(parameter, name), name, true, block)
			})
		default:
			inputs = append(inputs, creator.parameter(parameter, method, code, code, parameter.Kind(), index, false, typeName))
		}
	}
	return inputs, setup
}

// functionExpression is a function used as a value: its METHOD and a METHOD_REF.
func (creator *creator) functionExpression(node *ts.Node, parent graph.Handle) graph.Handle {
	creator.methodName(node, false) // the function is named before the functions inside it
	method, info := creator.function(node, functionOptions{modifiers: creator.memberModifiers(node)})
	return creator.methodRef(node, parent, info, method)
}

func (creator *creator) methodRef(node *ts.Node, parent graph.Handle, info functionName, method graph.Handle) graph.Handle {
	reference := creator.add(schema.MethodRef, node, parent, info.name)
	creator.string(reference, schema.MethodFullName, info.fullName)
	creator.string(reference, schema.TypeFullName, info.fullName)
	creator.edge(schema.Ref, reference, method)
	return reference
}

// functionDeclaration is a function statement: a local named like the function that is
// assigned the method reference, as jssrc2cpg's astForFunctionDeclaration with an
// assignment call.
func (creator *creator) functionDeclaration(node *ts.Node, parent graph.Handle) {
	creator.methodName(node, false) // the function is named before the functions inside it
	method, info := creator.function(node, functionOptions{})
	creator.local(node, creator.currentBlock(), info.name, info.fullName)
	code := shorten("function " + info.name + " = " + creator.text(node))
	creator.assignment(node, parent, code, creator.identifierGen(node, info.name), func(parent graph.Handle) graph.Handle {
		return creator.methodRef(node, parent, info, method)
	})
}

// memberModifiers are the modifiers a class member or method adds: STATIC, and PRIVATE
// for a name starting with #.
func (creator *creator) memberModifiers(node *ts.Node) []string {
	var modifiers []string
	switch node.Kind() {
	case "method_definition", "field_definition", "public_field_definition":
		if hasToken(node, "static") {
			modifiers = append(modifiers, "STATIC")
		}
		name := fieldKey(node)
		if name != nil && name.Kind() == "private_property_identifier" {
			modifiers = append(modifiers, "PRIVATE")
		}
	}
	return modifiers
}

// fieldKey is the name node of a class field: "property" in JavaScript, "name" in TypeScript.
func fieldKey(node *ts.Node) *ts.Node {
	if key := field(node, "property"); key != nil {
		return key
	}
	return field(node, "name")
}

func isFieldDefinition(node *ts.Node) bool {
	return node.Kind() == "field_definition" || node.Kind() == "public_field_definition"
}

// classState is what the constructor needs to know about its class.
type classState struct {
	node     *ts.Node
	typeDecl graph.Handle
	name     string
	fullName string
	fields   []*ts.Node // instance fields with an initializer
}

// class lowers a class like jssrc2cpg's astForClass: a TYPE_DECL with an <init>
// constructor, the methods as METHODs and the members as MEMBERs. A class declaration
// is a block that assigns the class (a TYPE_REF) to a local of its name; a class
// expression is the TYPE_REF.
func (creator *creator) class(node *ts.Node, parent graph.Handle, declaration bool) graph.Handle {
	name := creator.text(field(node, "name"))
	if name == "" {
		name = fmt.Sprintf("<anon-class>%d", creator.anonymousClasses)
		creator.anonymousClasses++
	}
	fullName := creator.filename + ":" + creator.scopePath() + ":" + name
	outer := creator.top()
	typeDecl := creator.add(schema.TypeDecl, node, outer.handle, "class "+name)
	creator.string(typeDecl, schema.Name, name)
	creator.string(typeDecl, schema.FullName, fullName)
	creator.string(typeDecl, schema.ASTParentType, outer.kind.String())
	creator.string(typeDecl, schema.ASTParentFullName, outer.fullName)
	creator.string(typeDecl, schema.ParserTypeName, node.Kind())
	for _, child := range named(node) {
		if child.Kind() == "class_heritage" {
			for _, base := range named(child) {
				switch base.Kind() {
				case "extends_clause":
					base = field(base, "value")
				case "implements_clause":
					continue
				}
				reference := creator.add(schema.TypeRef, base, typeDecl, creator.code(base))
				creator.string(reference, schema.TypeFullName, creator.code(base))
			}
		}
	}

	creator.parents = append(creator.parents, parentRef{typeDecl, schema.TypeDecl, fullName})
	creator.path = append(creator.path, name)
	state := &classState{node: node, typeDecl: typeDecl, name: name, fullName: fullName}
	var members, statics []*ts.Node
	var constructor *ts.Node
	for _, member := range named(field(node, "body")) {
		switch {
		case creator.isConstructor(member):
			constructor = member
		case isFieldDefinition(member) && hasToken(member, "static"), member.Kind() == "class_static_block":
			statics = append(statics, member)
		case isFieldDefinition(member) && field(member, "value") != nil:
			state.fields = append(state.fields, member)
		default:
			members = append(members, member)
		}
	}

	constructorNode, options := constructor, functionOptions{class: state, modifiers: []string{"CONSTRUCTOR"}}
	if constructor == nil {
		constructorNode, options.synthetic = node, true
	}
	_, info := creator.function(constructorNode, options)
	constructorTypeDecl := creator.typeDecls[info.fullName]
	if constructor != nil {
		creator.dynamicMembers(constructor, typeDecl)
	}
	for _, member := range members {
		switch member.Kind() {
		case "method_definition":
			_, methodInfo := creator.function(member, functionOptions{modifiers: creator.memberModifiers(member)})
			owner := typeDecl
			if hasToken(member, "static") {
				owner = constructorTypeDecl
			}
			creator.member(member, owner, methodInfo.name)
		case "field_definition", "public_field_definition":
			creator.member(member, typeDecl, creator.fieldName(member))
		case "method_signature", "abstract_method_signature":
			creator.member(member, typeDecl, stripQuotes(creator.text(field(member, "name"))))
		case "index_signature", "decorator":
		default:
			creator.unknown(member, typeDecl)
		}
	}
	if len(statics) > 0 {
		creator.staticInitializer(node, state, constructorTypeDecl, info.fullName, statics)
	}
	creator.parents = creator.parents[:len(creator.parents)-1]
	creator.path = creator.path[:len(creator.path)-1]

	if !declaration {
		reference := creator.add(schema.TypeRef, node, parent, "class "+name)
		creator.string(reference, schema.TypeFullName, info.fullName)
		return reference
	}
	block := creator.block(node, parent, creator.code(node))
	creator.local(node, creator.currentBlock(), name, anyType)
	creator.assignment(node, block, name+" = "+info.fullName, creator.identifierGen(node, name), func(parent graph.Handle) graph.Handle {
		reference := creator.add(schema.TypeRef, node, parent, "class "+name)
		creator.string(reference, schema.TypeFullName, info.fullName)
		return reference
	})
	return block
}

func (creator *creator) fieldName(member *ts.Node) string {
	return stripQuotes(creator.text(fieldKey(member)))
}

// member creates the MEMBER of a method or field below a type declaration.
func (creator *creator) member(node *ts.Node, owner graph.Handle, name string) graph.Handle {
	handle := creator.add(schema.Member, node, owner, creator.code(node))
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.TypeFullName, creator.declaredType(field(node, "type")))
	creator.string(handle, schema.ParserTypeName, node.Kind())
	for _, modifier := range creator.memberModifiers(node) {
		creator.modifier(node, handle, modifier)
	}
	return handle
}

// dynamicMembers are the members a constructor declares with "this.x = ..." statements.
func (creator *creator) dynamicMembers(constructor *ts.Node, owner graph.Handle) {
	body := field(constructor, "body")
	for _, statement := range named(body) {
		if statement.Kind() != "expression_statement" {
			continue
		}
		for _, expression := range named(statement) {
			left := field(expression, "left")
			if expression.Kind() == "assignment_expression" && left != nil && left.Kind() == "member_expression" &&
				creator.text(field(left, "object")) == "this" {
				property := creator.text(field(left, "property"))
				handle := creator.add(schema.Member, statement, owner, creator.code(statement))
				creator.string(handle, schema.Name, property)
				creator.string(handle, schema.TypeFullName, anyType)
				creator.string(handle, schema.ParserTypeName, statement.Kind())
			}
		}
	}
}

// fieldInitializers runs the instance fields with an initializer in the constructor:
// this.field = value.
func (creator *creator) fieldInitializers(class *classState, block graph.Handle) {
	for _, member := range class.fields {
		member := member
		creator.member(member, class.typeDecl, creator.fieldName(member))
		creator.fieldAssignment(member, block, func(parent graph.Handle) graph.Handle {
			return creator.identifier(member, parent, "this")
		}, "this")
	}
}

// fieldAssignment is "base.field = value" for a class field; the code is the field's.
func (creator *creator) fieldAssignment(member *ts.Node, parent graph.Handle, base gen, baseCode string) {
	property, value := fieldKey(member), field(member, "value")
	var target gen
	if property != nil && property.Kind() == "computed_property_name" {
		target = func(parent graph.Handle) graph.Handle {
			return creator.indexAccess(member, parent, baseCode+"["+creator.text(first(named(property)))+"]", base,
				func(parent graph.Handle) graph.Handle { return creator.expression(property, parent) })
		}
	} else {
		name := creator.fieldName(member)
		target = func(parent graph.Handle) graph.Handle {
			return creator.fieldAccess(member, parent, baseCode+"."+name, base, name)
		}
	}
	creator.assignment(member, parent, creator.code(member), target, func(parent graph.Handle) graph.Handle {
		return creator.expression(value, parent)
	})
}

// staticInitializer is the <clinit> method of a class: static fields are assigned to
// the class, static blocks run. It belongs to the type declaration of the constructor.
func (creator *creator) staticInitializer(node *ts.Node, class *classState, owner graph.Handle, constructorFullName string, statics []*ts.Node) {
	fullName := constructorFullName + ":<clinit>"
	method := creator.add(schema.Method, node, owner, "")
	creator.string(method, schema.Name, "<clinit>")
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.ParserTypeName, node.Kind())
	creator.methods = append(creator.methods, method)
	creator.parents = append(creator.parents, parentRef{method, schema.Method, fullName})
	creator.path = append(creator.path, "<clinit>")
	returned := creator.add(schema.MethodReturn, node, method, "RET")
	creator.string(returned, schema.TypeFullName, anyType)
	creator.modifier(node, method, "STATIC")
	creator.modifier(node, method, "CONSTRUCTOR")
	block := creator.block(nil, method, "")
	creator.pushBlock(block)
	for _, member := range statics {
		if member.Kind() == "class_static_block" {
			creator.statement(field(member, "body"), block)
			continue
		}
		creator.member(member, owner, creator.fieldName(member))
		if field(member, "value") != nil {
			name := class.name
			creator.fieldAssignment(member, block, func(parent graph.Handle) graph.Handle {
				return creator.identifier(member, parent, name)
			}, name)
		}
	}
	creator.popBlock()
	creator.path = creator.path[:len(creator.path)-1]
	creator.parents = creator.parents[:len(creator.parents)-1]
	creator.methods = creator.methods[:len(creator.methods)-1]
}

func (creator *creator) variableDeclaration(node *ts.Node, parent graph.Handle) {
	kind := "var"
	if node.Kind() == "lexical_declaration" || node.Kind() == "using_declaration" {
		kind = creator.text(field(node, "kind"))
	}
	var declarators []*ts.Node
	for _, child := range named(node) {
		if child.Kind() == "variable_declarator" {
			declarators = append(declarators, child)
		} else {
			creator.unknown(child, parent)
		}
	}
	target := parent
	if len(declarators) > 1 {
		target = creator.block(node, parent, creator.code(node))
	}
	for _, declarator := range declarators {
		creator.variableDeclarator(declarator, target, kind)
	}
}

func (creator *creator) variableDeclarator(declarator *ts.Node, parent graph.Handle, kind string) {
	id, value := field(declarator, "name"), field(declarator, "value")
	code := shorten(kind + " " + creator.text(declarator))
	if isPattern(id) {
		if value != nil {
			creator.destructure(id, parent, code, func(parent graph.Handle) graph.Handle {
				return creator.expression(value, parent)
			}, creator.code(value), true, creator.currentBlock())
		} else {
			creator.declareNames(id, creator.currentBlock())
		}
		return
	}
	name := creator.text(id)
	creator.local(declarator, creator.currentBlock(), name, creator.declaredType(field(declarator, "type")))
	if value == nil {
		return
	}
	call := creator.operator(declarator, parent, "<operator>.assignment", code)
	creator.argument(call, creator.identifier(id, call, name), 1)
	creator.argument(call, creator.expression(value, call), 2)
}

func (creator *creator) voidCall(origin *ts.Node, parent graph.Handle) graph.Handle {
	return creator.synthetic(origin, parent, "<operator>.void", "void 0")
}

// defaulted is "value === void 0 ? default : value", how jssrc2cpg lowers a default.
func (creator *creator) defaulted(origin *ts.Node, parent graph.Handle, value gen, valueCode string, dflt *ts.Node) graph.Handle {
	code := shorten(valueCode + " === void 0 ? " + creator.text(dflt) + " : " + valueCode)
	call := creator.synthetic(origin, parent, "<operator>.conditional", code)
	test := creator.synthetic(origin, call, "<operator>.equals", valueCode+" === void 0")
	creator.argument(test, value(test), 1)
	creator.argument(test, creator.voidCall(origin, test), 2)
	creator.argument(call, test, 1)
	creator.argument(call, creator.expression(dflt, call), 2)
	creator.argument(call, value(call), 3)
	return call
}

// destructure lowers an assignment or declaration of a pattern like jssrc2cpg's
// astForDeconstruction: a block that evaluates the value into a temporary and
// assigns the parts. With declare the bound names are LOCALs of outer, which
// jssrc2cpg puts into the deconstruction block instead.
func (creator *creator) destructure(pattern *ts.Node, parent graph.Handle, code string, source gen, sourceCode string, declare bool, outer ...graph.Handle) graph.Handle {
	scope := creator.currentBlock()
	if len(outer) > 0 && outer[0] != 0 {
		scope = outer[0]
	}
	block := creator.block(pattern, parent, code)
	creator.pushBlock(block)
	defer creator.popBlock()
	temporary := creator.unusedName("_tmp")
	creator.local(pattern, block, temporary, anyType)
	creator.assignment(pattern, block, temporary+" = "+sourceCode, creator.identifierGen(pattern, temporary), source)
	creator.bindPattern(pattern, block, creator.identifierGen(pattern, temporary), temporary, declare, scope)
	return block
}

// keyAccess is base.key or base[key] for the key of an object pattern property.
func (creator *creator) keyAccess(origin, key *ts.Node, base gen, baseCode string) (gen, string) {
	if key != nil && key.Kind() == "computed_property_name" {
		code := baseCode + "[" + creator.text(first(named(key))) + "]"
		return func(parent graph.Handle) graph.Handle {
			return creator.indexAccess(origin, parent, code, base, func(parent graph.Handle) graph.Handle {
				return creator.expression(key, parent)
			})
		}, code
	}
	name := stripQuotes(creator.text(key))
	code := baseCode + "." + name
	return func(parent graph.Handle) graph.Handle {
		return creator.fieldAccess(origin, parent, code, base, name)
	}, code
}

// bindPattern assigns the parts of the value base to the names a pattern binds.
func (creator *creator) bindPattern(pattern *ts.Node, parent graph.Handle, base gen, baseCode string, declare bool, outer graph.Handle) {
	switch pattern.Kind() {
	case "object_pattern":
		for _, element := range named(pattern) {
			switch element.Kind() {
			case "shorthand_property_identifier_pattern":
				value, valueCode := creator.keyAccess(element, element, base, baseCode)
				creator.bindElement(element, parent, element, value, valueCode, declare, outer)
			case "object_assignment_pattern":
				left := field(element, "left")
				value, valueCode := creator.keyAccess(element, left, base, baseCode)
				creator.bindElement(element, parent, element, value, valueCode, declare, outer)
			case "pair_pattern":
				value, valueCode := creator.keyAccess(element, field(element, "key"), base, baseCode)
				creator.bindElement(element, parent, field(element, "value"), value, valueCode, declare, outer)
			case "rest_pattern":
				creator.restElement(element, parent, base, declare, outer)
			default:
				creator.unknown(element, parent)
			}
		}
	case "array_pattern":
		index := 0
		for i := uint(0); i < pattern.ChildCount(); i++ {
			element := pattern.Child(i)
			switch {
			case !element.IsNamed():
				if element.Kind() == "," {
					index++
				}
			case element.Kind() == "comment":
			default:
				position := index
				code := fmt.Sprintf("%s[%d]", baseCode, position)
				access := func(parent graph.Handle) graph.Handle {
					return creator.indexAccess(pattern, parent, code, base, func(parent graph.Handle) graph.Handle {
						return creator.literal(pattern, parent, fmt.Sprint(position), "__ecma.Number")
					})
				}
				if element.Kind() == "rest_pattern" {
					creator.restElement(element, parent, access, declare, outer)
				} else {
					creator.bindElement(element, parent, element, access, code, declare, outer)
				}
			}
		}
	}
}

// restElement is the rest of a pattern: <operator>.spread(value, target).
func (creator *creator) restElement(element *ts.Node, parent graph.Handle, value gen, declare bool, outer graph.Handle) {
	call := creator.operator(element, parent, "<operator>.spread", creator.code(element))
	creator.argument(call, value(call), 1)
	for _, target := range named(element) {
		if declare && target.Kind() == "identifier" {
			creator.local(target, outer, creator.text(target), anyType)
		}
		creator.argument(call, creator.expression(target, call), 2)
	}
}

// bindElement assigns value to one target of a pattern.
func (creator *creator) bindElement(origin *ts.Node, parent graph.Handle, target *ts.Node, value gen, valueCode string, declare bool, outer graph.Handle) {
	if target == nil {
		return
	}
	switch target.Kind() {
	case "identifier", "shorthand_property_identifier_pattern":
		name := creator.text(target)
		if declare {
			creator.local(target, outer, name, anyType)
		}
		creator.assignment(origin, parent, shorten(name+" = "+valueCode), creator.identifierGen(target, name), value)
	case "assignment_pattern", "object_assignment_pattern", "required_parameter", "optional_parameter":
		left, right := field(target, "left"), field(target, "right")
		if left == nil {
			left, right = field(target, "pattern"), field(target, "value")
		}
		if right == nil {
			creator.bindElement(origin, parent, left, value, valueCode, declare, outer)
			return
		}
		defaultCode := shorten(valueCode + " === void 0 ? " + creator.text(right) + " : " + valueCode)
		creator.bindElement(origin, parent, left, func(parent graph.Handle) graph.Handle {
			return creator.defaulted(target, parent, value, valueCode, right)
		}, defaultCode, declare, outer)
	case "object_pattern", "array_pattern":
		creator.destructure(target, parent, creator.code(target), value, valueCode, declare, outer)
	default:
		creator.assignment(origin, parent, shorten(creator.text(target)+" = "+valueCode), func(parent graph.Handle) graph.Handle {
			return creator.expression(target, parent)
		}, value)
	}
}

// forInOf lowers for-in and for-of loops like jssrc2cpg: an iterator is created and
// a while loop assigns each value to the loop variable.
//
//	{ var _iterator = <operator>.iterator(collection); var _result;
//	  while (!(_result = _iterator.next()).done) { x = _result.value; body } }
func (creator *creator) forInOf(node *ts.Node, parent graph.Handle) {
	left, right := field(node, "left"), field(node, "right")
	if left == nil || right == nil {
		creator.unknown(node, parent)
		return
	}
	declared := field(node, "kind") != nil
	block := creator.block(node, parent, creator.code(node))
	creator.pushBlock(block)
	defer creator.popBlock()
	collectionCode := creator.text(right)

	iterator := creator.unusedName("_iterator")
	creator.local(node, block, iterator, anyType)
	creator.assignment(node, block, shorten(iterator+" = <operator>.iterator("+collectionCode+")"), creator.identifierGen(node, iterator),
		func(parent graph.Handle) graph.Handle {
			call := creator.synthetic(node, parent, "<operator>.iterator", shorten("<operator>.iterator("+collectionCode+")"))
			creator.argument(call, creator.expression(right, call), 1)
			return call
		})
	result := creator.unusedName("_result")
	creator.local(node, block, result, anyType)
	if declared && left.Kind() == "identifier" {
		creator.local(left, block, creator.text(left), anyType)
	}

	loop := creator.control(node, block, "WHILE", creator.header(node, field(node, "body")))
	next := iterator + ".next()"
	assigned := "(" + result + " = " + next + ")"
	test := creator.synthetic(node, loop, "<operator>.not", "!"+assigned+".done")
	creator.argument(test, creator.fieldAccess(node, test, assigned+".done", func(parent graph.Handle) graph.Handle {
		return creator.assignment(node, parent, assigned, creator.identifierGen(node, result), func(parent graph.Handle) graph.Handle {
			call := creator.callWith(node, parent, "next", "", next, schema.DynamicDispatch)
			creator.receiver(call, creator.fieldAccess(node, call, iterator+".next", creator.identifierGen(node, iterator), "next"))
			creator.argument(call, creator.identifier(node, call, iterator), 0)
			return call
		})
	}, "done"), 1)
	creator.edge(schema.Condition, loop, test)

	body := creator.block(node, loop, creator.code(node))
	creator.pushBlock(body)
	value := func(parent graph.Handle) graph.Handle {
		return creator.fieldAccess(node, parent, result+".value", creator.identifierGen(node, result), "value")
	}
	valueCode := result + ".value"
	if isPattern(left) {
		creator.destructure(left, body, creator.code(left)+" = "+valueCode, value, valueCode, declared, block)
	} else {
		creator.bindElement(node, body, left, value, valueCode, false, block)
	}
	creator.body(field(node, "body"), body)
	creator.popBlock()
}

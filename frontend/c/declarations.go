//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// declaratorName finds the identifier a declarator declares.
func declaratorName(node *ts.Node) *ts.Node {
	for node != nil {
		switch node.Kind() {
		case "identifier", "field_identifier", "type_identifier":
			return node
		case "init_declarator", "pointer_declarator", "array_declarator", "function_declarator", "reference_declarator",
			"parenthesized_declarator", "attributed_declarator":
			if next := field(node, "declarator"); next != nil {
				node = next
				continue
			}
			if node.NamedChildCount() > 0 {
				node = node.NamedChild(0)
				continue
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// typeText is the declared type of a declarator: the specifier plus the pointer
// and array stars that the declarator adds.
func (creator *creator) typeText(specifier, declarator *ts.Node) string {
	text := strings.TrimSpace(creator.text(specifier))
	for node := declarator; node != nil; {
		switch node.Kind() {
		case "pointer_declarator":
			text += "*"
		case "array_declarator":
			text += "[]"
		case "reference_declarator":
			text += "&"
			if strings.HasPrefix(strings.TrimSpace(creator.text(node)), "&&") {
				text += "&"
			}
		case "init_declarator", "function_declarator", "parenthesized_declarator", "attributed_declarator":
		default:
			return text
		}
		node = field(node, "declarator")
	}
	return text
}

// globalScope creates the file's <global> method on first use. Joern keeps
// variables declared outside any function in a method of that name.
func (creator *creator) globalScope(namespace graph.Handle) (*scope, graph.Handle) {
	if creator.global != nil {
		return creator.global, creator.globalBlock
	}
	method := creator.add(schema.Method, nil, namespace, nil, "<global>")
	creator.string(method, schema.Name, "<global>")
	creator.string(method, schema.FullName, creator.filename+":<global>")
	creator.string(method, schema.ParserTypeName, "translation_unit")
	current := &scope{method: method, name: "<global>"}
	returned := creator.add(schema.MethodReturn, nil, method, current, "RET")
	creator.string(returned, schema.TypeFullName, "ANY")
	block := creator.add(schema.Block, nil, method, current, "")
	creator.global, creator.globalBlock = current, block
	return current, block
}

func (creator *creator) function(node *ts.Node, namespace graph.Handle) {
	declarator := field(node, "declarator")
	var name string
	var written []string
	if creator.cpp {
		if function := functionDeclarator(declarator); function != nil {
			written, name = splitName(creator, field(function, "declarator"))
		}
	} else if identifier := declaratorName(declarator); identifier != nil {
		name = creator.text(identifier)
	}
	if name == "" {
		return
	}
	body := field(node, "body")
	code := creator.text(node)
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	} else if initializers := creator.initializerList(node); initializers != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():initializers.StartByte()]))
	}
	// C++ names a function by its scope and signature, like c2cpg: ns.A.get:int().
	owner, fullName, signature := "", name, creator.text(creator.parameterList(declarator))
	if creator.cpp {
		owner = creator.owner(written, name)
		if owner != "" && (creator.isStatic(node) || creator.isStaticMember(owner, name)) {
			owner = ""
		}
		fullName = joinName(append(append(append([]string(nil), creator.qualifier...), written...), name)...)
		signature = creator.signature(node, declarator, name)
		fullName += ":" + signature
	}
	method := creator.add(schema.Method, node, namespace, nil, code)
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.ParserTypeName, node.Kind())
	creator.string(method, schema.Signature, signature)
	current := &scope{method: method, name: name, class: owner, fullName: fullName}
	type input struct {
		handle   graph.Handle
		native   *ts.Node
		code     string
		label    string
		typeName string
		kind     string
		position int32
		variadic bool
	}
	var inputs []input
	position := int32(0)
	declare := func(native *ts.Node, code, label, typeName, kind string, variadic bool) {
		handle := creator.add(schema.MethodParameterIn, native, method, current, code)
		creator.string(handle, schema.Name, label)
		creator.string(handle, schema.TypeFullName, typeName)
		creator.string(handle, schema.ParserTypeName, kind)
		creator.check(creator.output.SetInt(handle, schema.Index, position))
		if variadic {
			creator.check(creator.output.SetByte(handle, schema.IsVariadic, 1))
		}
		inputs = append(inputs, input{handle, native, code, label, typeName, kind, position, variadic})
	}
	if owner != "" {
		// The implicit this of a member function is its parameter 0, as in c2cpg.
		declare(node, "this", "this", owner+"*", "this", false)
	}
	if parameters := creator.parameterList(declarator); parameters != nil {
		for i := uint(0); i < parameters.NamedChildCount(); i++ {
			parameter := parameters.NamedChild(i)
			label, variadic := "", false
			switch parameter.Kind() {
			case "parameter_declaration", "optional_parameter_declaration":
				if identifier := declaratorName(field(parameter, "declarator")); identifier != nil {
					label = creator.text(identifier)
				}
			case "variadic_parameter", "variadic_parameter_declaration":
				label, variadic = "...", true
				if identifier := declaratorName(field(parameter, "declarator")); identifier != nil {
					label = creator.text(identifier)
				}
			default:
				continue
			}
			position++
			if label == "" {
				// An unnamed parameter such as the void in f(void) binds nothing.
				if strings.TrimSpace(creator.text(parameter)) == "void" {
					position--
					continue
				}
			}
			declare(parameter, creator.text(parameter), label, creator.typeText(field(parameter, "type"), field(parameter, "declarator")), parameter.Kind(), variadic)
		}
	}
	returned := creator.add(schema.MethodReturn, node, method, current, "RET")
	creator.string(returned, schema.TypeFullName, strings.TrimSpace(creator.text(field(node, "type"))))
	block := creator.add(schema.Block, body, method, current, "")
	if initializers := creator.initializerList(node); initializers != nil {
		creator.memberInitializers(initializers, block, current)
	}
	creator.statements(body, block, current)
	// Joern's MethodDecoratorPass: every parameter has a linked output parameter.
	for _, in := range inputs {
		out := creator.add(schema.MethodParameterOut, in.native, method, current, in.code)
		creator.string(out, schema.Name, in.label)
		creator.string(out, schema.TypeFullName, in.typeName)
		creator.string(out, schema.ParserTypeName, in.kind)
		creator.check(creator.output.SetInt(out, schema.Index, in.position))
		if in.variadic {
			creator.check(creator.output.SetByte(out, schema.IsVariadic, 1))
		}
		creator.edge(schema.ParameterLink, in.handle, out)
	}
}

// signature is c2cpg's "ret(params)" for a C++ function, from the declared types.
func (creator *creator) signature(node, declarator *ts.Node, name string) string {
	returns := "void"
	if specifier := field(node, "type"); specifier != nil {
		returns = creator.typeText(specifier, declarator)
		if function := functionDeclarator(declarator); function != nil {
			for i := uint(0); i < function.NamedChildCount(); i++ {
				if trailing := function.NamedChild(i); trailing.Kind() == "trailing_return_type" && trailing.NamedChildCount() > 0 {
					returns = strings.TrimSpace(creator.text(trailing.NamedChild(0)))
				}
			}
		}
	}
	var types []string
	if parameters := creator.parameterList(declarator); parameters != nil {
		for i := uint(0); i < parameters.NamedChildCount(); i++ {
			parameter := parameters.NamedChild(i)
			switch parameter.Kind() {
			case "parameter_declaration", "optional_parameter_declaration":
				if text := creator.typeText(field(parameter, "type"), field(parameter, "declarator")); text != "void" {
					types = append(types, text)
				}
			case "variadic_parameter", "variadic_parameter_declaration":
				types = append(types, "...")
			}
		}
	}
	return returns + "(" + strings.Join(types, ",") + ")"
}

// initializerList is the constructor's member initializer list, or nil.
func (creator *creator) initializerList(node *ts.Node) *ts.Node {
	if !creator.cpp {
		return nil
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if child := node.NamedChild(i); child.Kind() == "field_initializer_list" {
			return child
		}
	}
	return nil
}

// parameterList finds the parameter_list of a function declarator, which may be
// wrapped in pointer declarators (a function returning a pointer).
func (creator *creator) parameterList(declarator *ts.Node) *ts.Node {
	if function := functionDeclarator(declarator); function != nil {
		return field(function, "parameters")
	}
	return nil
}

// typeDeclarations lowers a file-level declaration or typedef: struct, union
// and enum bodies become TYPE_DECLs, variables with initializers become
// assignments in the <global> method.
func (creator *creator) typeDeclarations(node *ts.Node, namespace graph.Handle) {
	if node.Kind() == "type_definition" {
		creator.typedef(node, namespace)
		return
	}
	if specifier := field(node, "type"); specifier != nil {
		if isCompositeSpecifier(specifier.Kind()) {
			creator.declarationSpecifier(node, specifier, namespace)
		}
	}
	if node.Kind() != "declaration" {
		return
	}
	current, block := creator.globalScope(namespace)
	creator.declaration(node, block, current)
}

func (creator *creator) typeSpecifier(node *ts.Node, parent graph.Handle) graph.Handle {
	handle, _ := creator.typeSpecifierAs(node, parent, "")
	return handle
}

// typeSpecifierAs lowers a struct, union, enum or class with a body. A composite without a name takes the
// anonymous name, which is the typedef name it is declared with; with none, it is not lowered. It returns the
// TYPE_DECL and its full name.
func (creator *creator) typeSpecifierAs(node *ts.Node, parent graph.Handle, anonymous string) (graph.Handle, string) {
	body := field(node, "body")
	name := creator.text(field(node, "name"))
	if creator.cpp {
		name = stripTemplateTags(name)
	}
	if name == "" {
		name = anonymous
	}
	if body == nil || name == "" {
		return 0, ""
	}
	fullName := name
	savedQualifier, savedClass := creator.qualifier, creator.class
	if creator.cpp {
		parts := scopeParts(name)
		name = parts[len(parts)-1]
		creator.qualifier = append(append([]string(nil), creator.qualifier...), parts...)
		fullName = joinName(creator.qualifier...)
		creator.class = fullName
		defer func() { creator.qualifier, creator.class = savedQualifier, savedClass }()
	}
	handle := creator.add(schema.TypeDecl, node, parent, nil, strings.SplitN(creator.text(node), "{", 2)[0])
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, fullName)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	if creator.cpp {
		creator.baseClasses(node, handle)
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		creator.member(body.NamedChild(i), handle)
	}
	return handle, fullName
}

// baseClasses records the bases of a class as TypeRef children tagged base_class;
// the base may be declared in another file, so the linker resolves them by name.
func (creator *creator) baseClasses(node *ts.Node, handle graph.Handle) {
	for i := uint(0); i < node.NamedChildCount(); i++ {
		clause := node.NamedChild(i)
		if clause.Kind() != "base_class_clause" {
			continue
		}
		for j := uint(0); j < clause.NamedChildCount(); j++ {
			base := clause.NamedChild(j)
			if base.Kind() == "access_specifier" || base.Kind() == "virtual" {
				continue
			}
			reference := creator.add(schema.TypeRef, base, handle, nil, creator.text(base))
			creator.string(reference, schema.TypeFullName, joinName(scopeParts(creator.text(base))...))
			creator.string(reference, schema.ParserTypeName, "base_class")
		}
	}
}

// member lowers one member of a struct, union, enum or class body.
func (creator *creator) member(member *ts.Node, handle graph.Handle) {
	switch member.Kind() {
	case "field_declaration":
		specifier := field(member, "type")
		if specifier != nil && creator.cpp {
			switch specifier.Kind() {
			case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
				creator.typeSpecifier(specifier, handle)
			}
		}
		for j := uint(0); j < member.NamedChildCount(); j++ {
			declarator := member.NamedChild(j)
			if specifier != nil && declarator.Id() == specifier.Id() {
				continue
			}
			if functionDeclarator(declarator) != nil {
				// A member function declared here is lowered where it is defined.
				continue
			}
			if identifier := declaratorName(declarator); identifier != nil {
				local := creator.add(schema.Member, identifier, handle, nil, creator.text(identifier))
				creator.string(local, schema.Name, creator.text(identifier))
				creator.string(local, schema.TypeFullName, creator.typeText(specifier, declarator))
			}
		}
	case "enumerator":
		local := creator.add(schema.Member, member, handle, nil, creator.text(member))
		creator.string(local, schema.Name, creator.text(field(member, "name")))
	case "function_definition":
		if creator.cpp {
			creator.function(member, handle)
		}
	case "template_declaration":
		for j := uint(0); j < member.NamedChildCount(); j++ {
			if inner := member.NamedChild(j); inner.Kind() != "template_parameter_list" {
				creator.member(inner, handle)
			}
		}
	case "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		if creator.cpp {
			creator.typeSpecifier(member, handle)
		}
	case "type_definition":
		creator.typedef(member, handle)
	case "alias_declaration":
		creator.aliasDeclaration(member, handle)
	case "friend_declaration":
		creator.friendDeclaration(member, handle)
	}
}

// declaration lowers "T a = x, *b;" to a LOCAL per declarator and an
// <operator>.assignment for every initializer, in order.
func (creator *creator) declaration(node *ts.Node, parent graph.Handle, current *scope) {
	specifier := field(node, "type")
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		declarator := node.NamedChild(i)
		if specifier != nil && declarator.Id() == specifier.Id() {
			continue
		}
		switch declarator.Kind() {
		case "init_declarator", "identifier", "pointer_declarator", "array_declarator", "parenthesized_declarator", "attributed_declarator",
			"reference_declarator":
		case "structured_binding_declarator":
			creator.structuredBinding(declarator, nil, parent, current)
			continue
		case "function_declarator":
			// "int f(int);" is a prototype and declares no variable, but
			// "void (*fp)(int);" declares the function pointer fp.
			inner := field(declarator, "declarator")
			if creator.cpp && current != creator.global && inner != nil && inner.Kind() == "identifier" && creator.isVexing(field(declarator, "parameters")) {
				creator.vexingDeclaration(declarator, inner, specifier, parent, current)
				continue
			}
			if inner == nil || inner.Kind() != "parenthesized_declarator" {
				continue
			}
		default:
			continue
		}
		if declarator.Kind() == "init_declarator" && creator.cpp {
			if inner := field(declarator, "declarator"); inner != nil && inner.Kind() == "structured_binding_declarator" {
				creator.structuredBinding(inner, field(declarator, "value"), parent, current)
				continue
			}
		}
		identifier := declaratorName(declarator)
		if identifier == nil {
			continue
		}
		name := creator.text(identifier)
		local := creator.add(schema.Local, identifier, parent, current, name)
		creator.string(local, schema.Name, name)
		creator.string(local, schema.TypeFullName, creator.typeText(specifier, declarator))
		if declarator.Kind() != "init_declarator" {
			continue
		}
		if value := field(declarator, "value"); creator.cpp && value != nil && constructorStyle(value) && !scalarType(specifier) {
			creator.constructorCall(declarator, identifier, specifier, value, parent, current)
			continue
		} else if creator.cpp && value != nil && constructorStyle(value) && value.NamedChildCount() == 1 {
			// "int x(5);" and "int x{5};" assign.
			assignment := creator.call(declarator, parent, current, "<operator>.assignment")
			target := creator.add(schema.Identifier, identifier, assignment, current, name)
			creator.string(target, schema.Name, name)
			creator.argument(assignment, target, 1, "")
			creator.argument(assignment, creator.expression(value.NamedChild(0), assignment, current), 2, "")
			continue
		}
		assignment := creator.call(declarator, parent, current, "<operator>.assignment")
		creator.string(assignment, schema.Code, creator.initializerCode(declarator))
		target := creator.add(schema.Identifier, identifier, assignment, current, name)
		creator.string(target, schema.Name, name)
		creator.argument(assignment, target, 1, "")
		creator.argument(assignment, creator.expression(field(declarator, "value"), assignment, current), 2, "")
	}
}

// initializerCode is the code of the assignment a declaration with an initializer lowers to. c2cpg
// writes it from the declared name on, without the pointer or reference operators of the declarator:
// `char *p = q;` is `p = q`, `char buf[2] = "a"` is `buf[2] = "a"`.
func (creator *creator) initializerCode(declarator *ts.Node) string {
	inner := field(declarator, "declarator")
	for inner != nil && (inner.Kind() == "pointer_declarator" || inner.Kind() == "reference_declarator") {
		inner = field(inner, "declarator")
	}
	if inner == nil || inner.StartByte() < declarator.StartByte() || inner.StartByte() > declarator.EndByte() {
		return creator.text(declarator)
	}
	return string(creator.source[inner.StartByte():declarator.EndByte()])
}

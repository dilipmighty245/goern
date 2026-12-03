//go:build cgo

package c

import (
	"fmt"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

const (
	unresolvedNamespace = "<unresolvedNamespace>"
	unresolvedSignature = "<unresolvedSignature>"
)

// unresolved is the full name c2cpg gives a C++ call whose target it cannot bind.
func unresolved(name string, arguments int) string {
	return fmt.Sprintf("%s.%s:%s(%d)", unresolvedNamespace, name, unresolvedSignature, arguments)
}

func constructorStyle(value *ts.Node) bool {
	return value.Kind() == "argument_list" || value.Kind() == "initializer_list"
}

// scalarType reports whether a declaration's type is built in or deduced, so that
// "T x(a)" initializes a value instead of calling a constructor.
func scalarType(specifier *ts.Node) bool {
	if specifier == nil {
		return true
	}
	switch specifier.Kind() {
	case "primitive_type", "sized_type_specifier", "placeholder_type_specifier", "decltype":
		return true
	}
	return false
}

// typeShortName is the last scope of a possibly qualified or templated type name.
func (creator *creator) typeShortName(node *ts.Node) string {
	parts := scopeParts(creator.text(node))
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

func (creator *creator) typeFullName(node *ts.Node) string {
	return joinName(scopeParts(creator.text(node))...)
}

// temp is a compiler-generated local name unique within the method.
func (creator *creator) temp(current *scope, prefix string) string {
	name := fmt.Sprintf("%s%d", prefix, current.temps)
	current.temps++
	return name
}

func (creator *creator) identifier(native *ts.Node, name string, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Identifier, native, parent, current, name)
	creator.string(handle, schema.Name, name)
	return handle
}

// methodCall builds a call with an optional receiver: the receiver is argument 0
// and the target of a RECEIVER edge, as for c2cpg's instance calls.
func (creator *creator) methodCall(native *ts.Node, parent graph.Handle, current *scope, code, name string,
	receiver func(graph.Handle) graph.Handle, arguments func(graph.Handle) int) graph.Handle {
	handle := creator.add(schema.Call, native, parent, current, code)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.ParserTypeName, native.Kind())
	count := 0
	if receiver != nil {
		if object := receiver(handle); object != 0 {
			creator.argument(handle, object, 0, "")
			creator.edge(schema.Receiver, handle, object)
		}
	}
	if arguments != nil {
		count = arguments(handle)
	}
	creator.string(handle, schema.MethodFullName, unresolved(name, count))
	return handle
}

func (creator *creator) assignment(native *ts.Node, parent graph.Handle, current *scope, code string,
	target, value func(graph.Handle) graph.Handle) graph.Handle {
	handle := creator.add(schema.Call, native, parent, current, code)
	creator.string(handle, schema.Name, "<operator>.assignment")
	creator.string(handle, schema.MethodFullName, "<operator>.assignment")
	creator.string(handle, schema.ParserTypeName, native.Kind())
	creator.argument(handle, target(handle), 1, "")
	creator.argument(handle, value(handle), 2, "")
	return handle
}

// constructorCall lowers "T x(a, b);" and "T x{a, b};" to a call of T's constructor
// with x as its receiver, which is what binds the object to the constructor's this.
func (creator *creator) constructorCall(declarator, identifier, specifier, value *ts.Node, parent graph.Handle, current *scope) {
	name := creator.typeShortName(specifier)
	creator.methodCall(declarator, parent, current, creator.text(declarator), name,
		func(call graph.Handle) graph.Handle {
			return creator.identifier(identifier, creator.text(identifier), call, current)
		},
		func(call graph.Handle) int { return creator.expressionArguments(value, call, current) })
}

// structuredBinding lowers "auto [a, b] = value;": a temporary takes the value and
// each name is assigned an element of it. A nil value declares the names only.
func (creator *creator) structuredBinding(binding, value *ts.Node, parent graph.Handle, current *scope) {
	var make func(graph.Handle) graph.Handle
	code := ""
	if value != nil {
		code = creator.text(value)
		make = func(call graph.Handle) graph.Handle { return creator.expression(value, call, current) }
	}
	creator.bind(binding, code, make, parent, current)
}

// bind is structuredBinding for a value that is built rather than parsed.
func (creator *creator) bind(binding *ts.Node, code string, value func(graph.Handle) graph.Handle, parent graph.Handle, current *scope) {
	var names []*ts.Node
	for i := uint(0); i < binding.NamedChildCount(); i++ {
		if name := binding.NamedChild(i); name.Kind() == "identifier" {
			names = append(names, name)
		}
	}
	for _, name := range names {
		local := creator.add(schema.Local, name, parent, current, creator.text(name))
		creator.string(local, schema.Name, creator.text(name))
		creator.string(local, schema.TypeFullName, "ANY")
	}
	if value == nil {
		return
	}
	tmp := creator.temp(current, "_tmp_")
	local := creator.add(schema.Local, binding, parent, current, tmp)
	creator.string(local, schema.Name, tmp)
	creator.string(local, schema.TypeFullName, "ANY")
	creator.assignment(binding, parent, current, tmp+" = "+code,
		func(call graph.Handle) graph.Handle { return creator.identifier(binding, tmp, call, current) }, value)
	for index, name := range names {
		creator.assignment(name, parent, current, creator.text(name)+" = "+tmp+fmt.Sprintf("[%d]", index),
			func(call graph.Handle) graph.Handle {
				return creator.identifier(name, creator.text(name), call, current)
			},
			func(call graph.Handle) graph.Handle {
				access := creator.add(schema.Call, name, call, current, fmt.Sprintf("%s[%d]", tmp, index))
				creator.string(access, schema.Name, "<operator>.indirectIndexAccess")
				creator.string(access, schema.MethodFullName, "<operator>.indirectIndexAccess")
				creator.argument(access, creator.identifier(name, tmp, access, current), 1, "")
				literal := creator.add(schema.Literal, name, access, current, fmt.Sprint(index))
				creator.string(literal, schema.TypeFullName, "int")
				creator.argument(access, literal, 2, "")
				return access
			})
	}
}

// memberInitializers lowers a constructor's ": a(x), Base(y)" list in front of the
// body: a member becomes an assignment to this->a, a base class a call of the
// base's constructor on this.
func (creator *creator) memberInitializers(list *ts.Node, block graph.Handle, current *scope) {
	for i := uint(0); i < list.NamedChildCount() && creator.err == nil; i++ {
		initializer := list.NamedChild(i)
		if initializer.Kind() != "field_initializer" || initializer.NamedChildCount() == 0 {
			continue
		}
		name := initializer.NamedChild(0)
		var arguments *ts.Node
		for j := uint(1); j < initializer.NamedChildCount(); j++ {
			if candidate := initializer.NamedChild(j); constructorStyle(candidate) {
				arguments = candidate
			}
		}
		this := func(call graph.Handle) graph.Handle { return creator.identifier(name, "this", call, current) }
		if name.Kind() == "field_identifier" {
			member := creator.text(name)
			creator.assignment(initializer, block, current, creator.text(initializer),
				func(call graph.Handle) graph.Handle {
					access := creator.add(schema.Call, name, call, current, "this->"+member)
					creator.string(access, schema.Name, "<operator>.indirectFieldAccess")
					creator.string(access, schema.MethodFullName, "<operator>.indirectFieldAccess")
					creator.argument(access, this(access), 1, "")
					identifier := creator.add(schema.FieldIdentifier, name, access, current, member)
					creator.string(identifier, schema.CanonicalName, member)
					creator.string(identifier, schema.Name, member)
					creator.argument(access, identifier, 2, "")
					return access
				},
				func(call graph.Handle) graph.Handle {
					switch {
					case arguments == nil:
						return creator.add(schema.Literal, initializer, call, current, "0")
					case arguments.NamedChildCount() == 1:
						return creator.expression(arguments.NamedChild(0), call, current)
					}
					return creator.expression(arguments, call, current)
				})
			continue
		}
		creator.methodCall(initializer, block, current, creator.text(initializer), creator.typeShortName(name), this,
			func(call graph.Handle) int {
				if arguments == nil {
					return 0
				}
				return creator.expressionArguments(arguments, call, current)
			})
	}
}

var castOperators = map[string]bool{"static_cast": true, "dynamic_cast": true, "reinterpret_cast": true, "const_cast": true}

// memberOf finds a member function of a class or of its bases declared in this
// file, and reports whether it is static.
func (creator *creator) memberOf(class, name string, depth int) (found, static bool) {
	info := creator.symbols.classes[class]
	if info == nil || depth > 8 {
		return false, false
	}
	if static, found := info.methods[name]; found {
		return true, static
	}
	for _, base := range info.bases {
		if found, static := creator.memberOf(base, name, depth+1); found {
			return true, static
		}
	}
	return false, false
}

// cppCall lowers the calls that C++ adds to C: instance calls, qualified and
// templated names, casts written as templates. It reports false for the C forms.
func (creator *creator) cppCall(node *ts.Node, parent graph.Handle, current *scope) (graph.Handle, bool) {
	function := field(node, "function")
	arguments := field(node, "arguments")
	count := func(call graph.Handle) int {
		if arguments == nil {
			return 0
		}
		return creator.expressionArguments(arguments, call, current)
	}
	if function == nil {
		return 0, false
	}
	switch function.Kind() {
	case "primitive_type", "sized_type_specifier":
		// uint8_t(x) and unsigned(x): a function-style cast.
		handle := creator.call(node, parent, current, "<operator>.cast")
		reference := creator.add(schema.TypeRef, function, handle, current, creator.text(function))
		creator.string(reference, schema.TypeFullName, creator.text(function))
		creator.argument(handle, reference, 1, "")
		if arguments != nil && arguments.NamedChildCount() > 0 {
			creator.argument(handle, creator.expression(arguments.NamedChild(0), handle, current), 2, "")
		}
		return handle, true
	case "template_function":
		name := creator.text(field(function, "name"))
		if castOperators[name] {
			handle := creator.call(node, parent, current, "<operator>.cast")
			target := creator.castType(function)
			reference := creator.add(schema.TypeRef, target, handle, current, creator.text(target))
			creator.string(reference, schema.TypeFullName, creator.text(target))
			creator.argument(handle, reference, 1, "")
			if arguments != nil && arguments.NamedChildCount() > 0 {
				creator.argument(handle, creator.expression(arguments.NamedChild(0), handle, current), 2, "")
			}
			return handle, true
		}
		return creator.methodCall(node, parent, current, creator.text(node), stripTemplateTags(name), nil, count), true
	case "field_expression":
		name := normalizeSpace(stripTemplateTags(creator.text(field(function, "field"))))
		return creator.methodCall(node, parent, current, creator.text(node), name,
			func(call graph.Handle) graph.Handle {
				return creator.expression(field(function, "argument"), call, current)
			},
			count), true
	case "qualified_identifier":
		_, name := splitName(creator, function)
		return creator.methodCall(node, parent, current, creator.text(node), name, nil, count), true
	case "identifier":
		name := creator.text(function)
		var receiver func(graph.Handle) graph.Handle
		if current != nil && current.class != "" {
			if found, static := creator.memberOf(current.class, name, 0); found && !static {
				receiver = func(call graph.Handle) graph.Handle { return creator.identifier(function, "this", call, current) }
			}
		}
		return creator.methodCall(node, parent, current, creator.text(node), name, receiver, count), true
	}
	return 0, false
}

func (creator *creator) castType(function *ts.Node) *ts.Node {
	if list := field(function, "arguments"); list != nil && list.NamedChildCount() > 0 {
		return list.NamedChild(0)
	}
	return function
}

// cppExpression lowers the expressions that only C++ has.
func (creator *creator) cppExpression(node *ts.Node, parent graph.Handle, current *scope) (graph.Handle, bool) {
	switch node.Kind() {
	case "this":
		return creator.identifier(node, "this", parent, current), true
	case "qualified_identifier":
		_, name := splitName(creator, node)
		handle := creator.add(schema.Identifier, node, parent, current, creator.text(node))
		creator.string(handle, schema.Name, name)
		return handle, true
	case "template_function", "template_method":
		_, name := splitName(creator, node)
		handle := creator.add(schema.Identifier, node, parent, current, creator.text(node))
		creator.string(handle, schema.Name, name)
		return handle, true
	case "raw_string_literal", "user_defined_literal":
		handle := creator.add(schema.Literal, node, parent, current, creator.text(node))
		creator.string(handle, schema.TypeFullName, "char*")
		return handle, true
	case "condition_clause":
		value := field(node, "value")
		if value != nil && value.Kind() == "declaration" {
			return creator.conditionDeclaration(value, parent, current), true
		}
		return creator.expression(value, parent, current), true
	case "delete_expression":
		name := "<operator>.delete"
		if strings.Contains(creator.text(node), "[") {
			name = "<operator>.deleteArray"
		}
		handle := creator.call(node, parent, current, name)
		if node.NamedChildCount() > 0 {
			creator.argument(handle, creator.expression(node.NamedChild(node.NamedChildCount()-1), handle, current), 1, "")
		}
		return handle, true
	case "new_expression":
		return creator.newExpression(node, parent, current), true
	case "lambda_expression":
		return creator.lambda(node, parent, current), true
	case "throw_statement":
		return creator.throw(node, parent, current), true
	case "co_await_expression", "co_yield_expression", "parameter_pack_expansion", "fold_expression":
		handle := creator.call(node, parent, current, "<operator>."+strings.TrimSuffix(node.Kind(), "_expression"))
		creator.expressionArguments(node, handle, current)
		return handle, true
	}
	return 0, false
}

// conditionDeclaration lowers "T x = value" in a condition to the assignment x = value;
// the local itself was declared in front of the statement.
func (creator *creator) conditionDeclaration(declaration *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	identifier := declaratorName(field(declaration, "declarator"))
	if identifier == nil {
		return creator.unknown(declaration, parent, current)
	}
	return creator.assignment(declaration, parent, current, creator.text(declaration),
		func(call graph.Handle) graph.Handle {
			return creator.identifier(identifier, creator.text(identifier), call, current)
		},
		func(call graph.Handle) graph.Handle {
			return creator.expression(field(declaration, "value"), call, current)
		})
}

func (creator *creator) throw(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.ControlStructure, node, parent, current, creator.text(node))
	creator.string(handle, schema.ControlStructureType, "THROW")
	creator.string(handle, schema.ParserTypeName, node.Kind())
	for i := uint(0); i < node.NamedChildCount(); i++ {
		creator.expression(node.NamedChild(i), handle, current)
	}
	return handle
}

// newExpression lowers "new T(args)" to <operator>.new around a block that
// allocates a temporary, calls T's constructor on it and yields it, and
// "new int[n]" to <operator>.new around <operator>.alloc, as c2cpg does.
func (creator *creator) newExpression(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.call(node, parent, current, "<operator>.new")
	specifier := field(node, "type")
	arguments := field(node, "arguments")
	declarator := field(node, "declarator")
	if declarator != nil || scalarType(specifier) {
		alloc := creator.call(node, handle, current, "<operator>.alloc")
		creator.argument(handle, alloc, 1, "")
		position := int32(1)
		if specifier != nil {
			creator.argument(alloc, creator.identifier(specifier, creator.text(specifier), alloc, current), position, "")
			position++
		}
		if arguments != nil {
			for i := uint(0); i < arguments.NamedChildCount(); i++ {
				creator.argument(alloc, creator.expression(arguments.NamedChild(i), alloc, current), position, "")
				position++
			}
		}
		if declarator != nil {
			for i := uint(0); i < declarator.NamedChildCount(); i++ {
				creator.argument(alloc, creator.expression(declarator.NamedChild(i), alloc, current), position, "")
				position++
			}
		}
		return handle
	}
	block := creator.add(schema.Block, node, handle, current, "")
	creator.argument(handle, block, 1, "")
	tmp := creator.temp(current, "_tmp_")
	typeName := creator.typeFullName(specifier)
	local := creator.add(schema.Local, node, block, current, tmp)
	creator.string(local, schema.Name, tmp)
	creator.string(local, schema.TypeFullName, typeName+"*")
	creator.assignment(node, block, current, tmp+" = alloc",
		func(call graph.Handle) graph.Handle { return creator.identifier(node, tmp, call, current) },
		func(call graph.Handle) graph.Handle {
			alloc := creator.call(node, call, current, "<operator>.alloc")
			return alloc
		})
	creator.methodCall(node, block, current, creator.text(node), creator.typeShortName(specifier),
		func(call graph.Handle) graph.Handle { return creator.identifier(node, tmp, call, current) },
		func(call graph.Handle) int {
			if arguments == nil {
				return 0
			}
			return creator.expressionArguments(arguments, call, current)
		})
	creator.identifier(node, tmp, block, current)
	return handle
}

// lambda lowers a lambda expression to a method named <lambda>N, a child of the
// enclosing method, and a METHOD_REF to it.
func (creator *creator) lambda(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	owner := graph.Handle(0)
	enclosing := ""
	if current != nil {
		owner = current.method
		enclosing = current.fullName
	}
	name := fmt.Sprintf("<lambda>%d", creator.lambdas)
	creator.lambdas++
	declarator := field(node, "declarator")
	body := field(node, "body")
	code := creator.text(node)
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	}
	signature := "ANY()"
	if declarator != nil {
		signature = "ANY" + creator.text(creator.parameterList(declarator))
	}
	fullName := joinName(enclosing, name) + ":" + signature
	method := creator.add(schema.Method, node, owner, current, code)
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.Signature, signature)
	creator.string(method, schema.ParserTypeName, node.Kind())
	inner := &scope{method: method, name: name, fullName: fullName}
	if current != nil {
		inner.class = current.class
	}
	position := int32(0)
	var parameters []*ts.Node
	if list := creator.lambdaParameters(declarator); list != nil {
		for i := uint(0); i < list.NamedChildCount(); i++ {
			parameters = append(parameters, list.NamedChild(i))
		}
	}
	type input struct {
		in, native *ts.Node
		handle     graph.Handle
		label      string
		typeName   string
		position   int32
	}
	var inputs []input
	for _, parameter := range parameters {
		if parameter.Kind() != "parameter_declaration" && parameter.Kind() != "optional_parameter_declaration" {
			continue
		}
		identifier := declaratorName(field(parameter, "declarator"))
		if identifier == nil {
			continue
		}
		position++
		handle := creator.add(schema.MethodParameterIn, parameter, method, inner, creator.text(parameter))
		typeName := creator.typeText(field(parameter, "type"), field(parameter, "declarator"))
		creator.string(handle, schema.Name, creator.text(identifier))
		creator.string(handle, schema.TypeFullName, typeName)
		creator.string(handle, schema.ParserTypeName, parameter.Kind())
		creator.check(creator.output.SetInt(handle, schema.Index, position))
		inputs = append(inputs, input{native: parameter, handle: handle, label: creator.text(identifier), typeName: typeName, position: position})
	}
	returned := creator.add(schema.MethodReturn, node, method, inner, "RET")
	creator.string(returned, schema.TypeFullName, "ANY")
	block := creator.add(schema.Block, body, method, inner, "")
	creator.statements(body, block, inner)
	for _, in := range inputs {
		out := creator.add(schema.MethodParameterOut, in.native, method, inner, creator.text(in.native))
		creator.string(out, schema.Name, in.label)
		creator.string(out, schema.TypeFullName, in.typeName)
		creator.string(out, schema.ParserTypeName, in.native.Kind())
		creator.check(creator.output.SetInt(out, schema.Index, in.position))
		creator.edge(schema.ParameterLink, in.handle, out)
	}
	reference := creator.add(schema.MethodRef, node, parent, current, code)
	creator.string(reference, schema.MethodFullName, fullName)
	creator.string(reference, schema.TypeFullName, fullName)
	creator.edge(schema.Ref, reference, method)
	return reference
}

func (creator *creator) lambdaParameters(declarator *ts.Node) *ts.Node {
	if declarator == nil {
		return nil
	}
	return field(declarator, "parameters")
}

// conditionScope gives "if (init; cond)" and "if (T x = v)" a block of their own,
// holding the initializer and the declared local, as c2cpg does. It returns the
// block, or zero when the condition declares nothing.
func (creator *creator) conditionScope(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	condition := field(node, "condition")
	if condition == nil || condition.Kind() != "condition_clause" {
		return 0
	}
	initializer, value := field(condition, "initializer"), field(condition, "value")
	declares := value != nil && value.Kind() == "declaration"
	if initializer == nil && !declares {
		return 0
	}
	block := creator.add(schema.Block, node, parent, current, "")
	if initializer != nil {
		creator.statements(initializer, block, current)
	}
	if declares {
		if identifier := declaratorName(field(value, "declarator")); identifier != nil {
			local := creator.add(schema.Local, identifier, block, current, creator.text(identifier))
			creator.string(local, schema.Name, creator.text(identifier))
			creator.string(local, schema.TypeFullName, creator.typeText(field(value, "type"), field(value, "declarator")))
		}
	}
	return block
}

// rangeFor de-sugars "for (T x : c) body" the way c2cpg does:
// { it = c.iterator(); T x; while (it.hasNext()) { x = it.next(); body } }.
func (creator *creator) rangeFor(node *ts.Node, parent graph.Handle, current *scope) {
	block := creator.add(schema.Block, node, parent, current, "")
	if initializer := field(node, "initializer"); initializer != nil {
		creator.statement(initializer, block, current)
	}
	collection, declarator, body := field(node, "right"), field(node, "declarator"), field(node, "body")
	iterator := creator.temp(current, "_iterator")
	local := creator.add(schema.Local, node, block, current, iterator)
	creator.string(local, schema.Name, iterator)
	creator.string(local, schema.TypeFullName, "ANY")
	creator.assignment(node, block, current, iterator+" = "+creator.text(collection)+".iterator()",
		func(call graph.Handle) graph.Handle { return creator.identifier(node, iterator, call, current) },
		func(call graph.Handle) graph.Handle {
			return creator.methodCall(node, call, current, creator.text(collection)+".iterator()", "iterator",
				func(inner graph.Handle) graph.Handle { return creator.expression(collection, inner, current) }, nil)
		})
	var binding *ts.Node
	variable := ""
	if declarator != nil && declarator.Kind() == "structured_binding_declarator" {
		binding = declarator
	} else if identifier := declaratorName(declarator); identifier != nil {
		variable = creator.text(identifier)
		local := creator.add(schema.Local, identifier, block, current, variable)
		creator.string(local, schema.Name, variable)
		creator.string(local, schema.TypeFullName, creator.typeText(field(node, "type"), declarator))
	}
	code := "for (" + strings.TrimSpace(string(creator.source[field(node, "type").StartByte():collection.StartByte()])) + creator.text(collection) + ")"
	loop := creator.add(schema.ControlStructure, node, block, current, code)
	creator.string(loop, schema.ControlStructureType, "WHILE")
	creator.string(loop, schema.ParserTypeName, node.Kind())
	creator.edge(schema.Condition, loop, creator.methodCall(node, loop, current, iterator+".hasNext()", "hasNext",
		func(call graph.Handle) graph.Handle { return creator.identifier(node, iterator, call, current) }, nil))
	inner := creator.add(schema.Block, body, loop, current, "")
	next := func(call graph.Handle) graph.Handle {
		return creator.methodCall(node, call, current, iterator+".next()", "next",
			func(inner graph.Handle) graph.Handle { return creator.identifier(node, iterator, inner, current) }, nil)
	}
	if binding != nil {
		creator.bind(binding, iterator+".next()", next, inner, current)
	} else if variable != "" {
		creator.assignment(node, inner, current, variable+" = "+iterator+".next()",
			func(call graph.Handle) graph.Handle { return creator.identifier(declarator, variable, call, current) }, next)
	}
	if body != nil {
		if body.Kind() == "compound_statement" {
			creator.statements(body, inner, current)
		} else {
			creator.statement(body, inner, current)
		}
	}
}

// tryStatement lowers try and its handlers: TRY holds the body block and one CATCH
// per handler, whose block declares the caught variable.
func (creator *creator) tryStatement(node *ts.Node, parent graph.Handle, current *scope) {
	handle := creator.add(schema.ControlStructure, node, parent, current, "try")
	creator.string(handle, schema.ControlStructureType, "TRY")
	creator.string(handle, schema.ParserTypeName, node.Kind())
	creator.block(field(node, "body"), handle, current)
	for i := uint(0); i < node.NamedChildCount(); i++ {
		clause := node.NamedChild(i)
		if clause.Kind() != "catch_clause" {
			continue
		}
		catch := creator.add(schema.ControlStructure, clause, handle, current, "catch")
		creator.string(catch, schema.ControlStructureType, "CATCH")
		creator.string(catch, schema.ParserTypeName, clause.Kind())
		block := creator.add(schema.Block, field(clause, "body"), catch, current, "")
		if parameters := field(clause, "parameters"); parameters != nil {
			for j := uint(0); j < parameters.NamedChildCount(); j++ {
				parameter := parameters.NamedChild(j)
				if identifier := declaratorName(field(parameter, "declarator")); identifier != nil {
					local := creator.add(schema.Local, identifier, block, current, creator.text(identifier))
					creator.string(local, schema.Name, creator.text(identifier))
					creator.string(local, schema.TypeFullName, creator.typeText(field(parameter, "type"), field(parameter, "declarator")))
				}
			}
		}
		creator.statements(field(clause, "body"), block, current)
	}
}

// The most vexing parse. Tree-sitter reads "P p(s);" and "P q(f(a));" as
// declarations of functions p and q whose parameters have the types s and f, since
// without symbol tables it cannot tell a type from a variable. Inside a function
// body a function declaration with such parameters is, in practice, a variable
// initialized by a constructor call, so it is lowered as one. A declaration with
// a primitive parameter type, or with an empty list, stays a prototype.

// isVexing reports whether every parameter is only a name, or a name applied to
// parameters that are themselves such.
func (creator *creator) isVexing(parameters *ts.Node) bool {
	if parameters == nil || parameters.NamedChildCount() == 0 {
		return false
	}
	for i := uint(0); i < parameters.NamedChildCount(); i++ {
		parameter := parameters.NamedChild(i)
		if parameter.Kind() != "parameter_declaration" || parameter.NamedChildCount() > 2 {
			return false
		}
		if kind := field(parameter, "type"); kind == nil || kind.Kind() != "type_identifier" {
			return false
		}
		switch declarator := field(parameter, "declarator"); {
		case declarator == nil:
		case declarator.Kind() == "abstract_function_declarator":
			if inner := field(declarator, "parameters"); inner.NamedChildCount() > 0 && !creator.isVexing(inner) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// vexingArguments lowers the parameters of a vexing declaration as call arguments.
func (creator *creator) vexingArguments(parameters *ts.Node, call graph.Handle, current *scope) int {
	count := int32(0)
	for i := uint(0); i < parameters.NamedChildCount(); i++ {
		count++
		creator.argument(call, creator.vexingExpression(parameters.NamedChild(i), call, current), count, "")
	}
	return int(count)
}

func (creator *creator) vexingExpression(parameter *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	kind := field(parameter, "type")
	declarator := field(parameter, "declarator")
	if declarator == nil {
		return creator.identifier(kind, creator.text(kind), parent, current)
	}
	return creator.methodCall(parameter, parent, current, creator.text(parameter), creator.text(kind), nil,
		func(call graph.Handle) int {
			return creator.vexingArguments(field(declarator, "parameters"), call, current)
		})
}

func (creator *creator) vexingDeclaration(declarator, identifier, specifier *ts.Node, parent graph.Handle, current *scope) {
	name := creator.text(identifier)
	local := creator.add(schema.Local, identifier, parent, current, name)
	creator.string(local, schema.Name, name)
	creator.string(local, schema.TypeFullName, creator.typeText(specifier, declarator))
	parameters := field(declarator, "parameters")
	if scalarType(specifier) {
		if parameters.NamedChildCount() == 1 {
			creator.assignment(declarator, parent, current, creator.text(declarator),
				func(call graph.Handle) graph.Handle { return creator.identifier(identifier, name, call, current) },
				func(call graph.Handle) graph.Handle {
					return creator.vexingExpression(parameters.NamedChild(0), call, current)
				})
		}
		return
	}
	creator.methodCall(declarator, parent, current, creator.text(declarator), creator.typeShortName(specifier),
		func(call graph.Handle) graph.Handle { return creator.identifier(identifier, name, call, current) },
		func(call graph.Handle) int { return creator.vexingArguments(parameters, call, current) })
}

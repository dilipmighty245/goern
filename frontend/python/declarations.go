//go:build cgo

package python

import (
	"fmt"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func (creator *creator) function(node *ts.Node, parent graph.Handle, outer *scope, name string) graph.Handle {
	if name == "" {
		name = creator.text(field(node, "name"))
	}
	if name == "" {
		point := node.StartPosition()
		name = fmt.Sprintf("<lambda>@%d:%d", point.Row+1, point.Column+1)
	}
	body := field(node, "body")
	code := creator.text(node)
	if body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	}
	if outer.class != 0 {
		parent = outer.class
	}
	method := creator.add(schema.Method, node, parent, outer, code)
	fullName := outer.fullName + "." + name
	creator.string(method, schema.Name, name)
	creator.string(method, schema.FullName, fullName)
	creator.string(method, schema.Signature, creator.text(field(node, "parameters")))
	creator.string(method, schema.ParserTypeName, node.Kind())
	current := &scope{method: method, owner: method, fullName: fullName, locals: make(map[string]bool)}
	parameters := field(node, "parameters")
	static := false
	if decorated := node.Parent(); decorated != nil && decorated.Kind() == "decorated_definition" {
		for i := uint(0); i < decorated.NamedChildCount(); i++ {
			child := decorated.NamedChild(i)
			if child.Kind() == "decorator" && strings.TrimSpace(creator.text(child)) == "@staticmethod" {
				static = true
			}
		}
	}
	type parameterIn struct {
		handle   graph.Handle
		native   *ts.Node
		label    string
		position int32
		variadic bool
	}
	var inputs []parameterIn
	index := int32(1)
	if parameters != nil {
		for i := uint(0); i < parameters.NamedChildCount(); i++ {
			parameter := parameters.NamedChild(i)
			if parameter.Kind() == "positional_separator" || parameter.Kind() == "keyword_separator" {
				continue
			}
			identifier := parameterIdentifier(parameter)
			if identifier == nil {
				continue
			}
			label := creator.text(identifier)
			position := index
			if i == 0 && outer.class != 0 && !static {
				position = 0
			} else {
				index++
			}
			handle := creator.add(schema.MethodParameterIn, parameter, method, current, creator.text(parameter))
			creator.string(handle, schema.Name, label)
			creator.string(handle, schema.TypeFullName, creator.text(field(parameter, "type")))
			creator.string(handle, schema.ParserTypeName, parameter.Kind())
			creator.check(creator.output.SetInt(handle, schema.Index, position))
			current.locals[label] = true
			variadic := strings.Contains(creator.text(parameter), "*") &&
				strings.HasPrefix(strings.TrimSpace(creator.text(parameter)), "*")
			if variadic {
				creator.check(creator.output.SetByte(handle, schema.IsVariadic, 1))
			}
			inputs = append(inputs, parameterIn{handle, parameter, label, position, variadic})
			if value := field(parameter, "value"); value != nil {
				creator.string(handle, schema.Value, creator.text(value))
				creator.expression(value, handle, outer)
			}
		}
	}
	returned := creator.add(schema.MethodReturn, node, method, current, "RET")
	returnType := creator.text(field(node, "return_type"))
	if returnType == "" {
		returnType = "ANY"
	}
	creator.string(returned, schema.TypeFullName, returnType)
	block := creator.add(schema.Block, body, method, current, "")
	current.owner = block
	if body != nil && body.Kind() == "block" {
		creator.statements(body, block, current)
	} else if body != nil {
		result := creator.add(schema.Return, body, block, current, creator.text(body))
		creator.expression(body, result, current)
	}
	// Joern's MethodDecoratorPass gives every METHOD_PARAMETER_IN a METHOD_PARAMETER_OUT
	// that mirrors it and is linked from it. The value of the parameter when the method
	// returns is read there, so a callee's change to an argument can reach the caller.
	for _, input := range inputs {
		out := creator.add(schema.MethodParameterOut, input.native, method, current, creator.text(input.native))
		creator.string(out, schema.Name, input.label)
		creator.string(out, schema.TypeFullName, creator.text(field(input.native, "type")))
		creator.string(out, schema.ParserTypeName, input.native.Kind())
		creator.check(creator.output.SetInt(out, schema.Index, input.position))
		if input.variadic {
			creator.check(creator.output.SetByte(out, schema.IsVariadic, 1))
		}
		creator.edge(schema.ParameterLink, input.handle, out)
	}
	return method
}

func parameterIdentifier(node *ts.Node) *ts.Node {
	if node == nil {
		return nil
	}
	if node.Kind() == "identifier" {
		return node
	}
	if name := field(node, "name"); name != nil {
		return parameterIdentifier(name)
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if child.Kind() == "identifier" || child.Kind() == "list_splat_pattern" || child.Kind() == "dictionary_splat_pattern" {
			return parameterIdentifier(child)
		}
	}
	return nil
}

func (creator *creator) classDefinition(node *ts.Node, parent graph.Handle, outer *scope) graph.Handle {
	name := creator.text(field(node, "name"))
	handle := creator.add(schema.TypeDecl, node, parent, outer, "class "+name)
	creator.string(handle, schema.Name, name)
	creator.string(handle, schema.FullName, outer.fullName+"."+name)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	if bases := field(node, "superclasses"); bases != nil {
		for i := uint(0); i < bases.NamedChildCount(); i++ {
			base := bases.NamedChild(i)
			reference := creator.add(schema.TypeRef, base, handle, outer, creator.text(base))
			creator.string(reference, schema.TypeFullName, creator.text(base))
		}
	}
	method := creator.add(schema.Method, node, handle, nil, "<classbody>")
	creator.string(method, schema.Name, "<classbody>")
	creator.string(method, schema.FullName, outer.fullName+"."+name+".<classbody>")
	creator.string(method, schema.ParserTypeName, "class_body")
	current := &scope{method: method, owner: method, fullName: outer.fullName + "." + name,
		locals: make(map[string]bool), class: handle}
	creator.add(schema.MethodReturn, nil, method, current, "RET")
	body := field(node, "body")
	block := creator.add(schema.Block, body, method, current, "")
	current.owner = block
	creator.statements(body, block, current)
	return handle
}

func (creator *creator) imports(node *ts.Node, parent graph.Handle, current *scope) {
	module := field(node, "module_name")
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if module != nil && child.Id() == module.Id() {
			continue
		}
		original := child
		alias := ""
		if child.Kind() == "aliased_import" {
			alias = creator.text(field(child, "alias"))
			child = field(child, "name")
		}
		if child == nil {
			continue
		}
		name := creator.text(child)
		if alias == "" {
			alias = name
			if module == nil {
				alias = strings.Split(name, ".")[0]
			}
		}
		handle := creator.add(schema.Unknown, original, parent, current, creator.text(node))
		creator.string(handle, schema.Name, alias)
		creator.string(handle, schema.ParserTypeName, node.Kind())
		if module != nil {
			creator.string(handle, schema.FullName, creator.text(module))
			creator.string(handle, schema.Value, name)
		} else {
			creator.string(handle, schema.FullName, name)
		}
		if !current.locals[alias] {
			local := creator.add(schema.Local, original, current.owner, current, alias)
			creator.string(local, schema.Name, alias)
			creator.string(local, schema.ParserTypeName, "import_binding")
			current.locals[alias] = true
		}
	}
}

func (creator *creator) control(node *ts.Node, parent graph.Handle, current *scope) {
	code := creator.text(node)
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if child.Kind() == "block" {
			code = strings.TrimSpace(string(creator.source[node.StartByte():child.StartByte()]))
			break
		}
	}
	handle := creator.add(schema.ControlStructure, node, parent, current, code)
	name := map[string]string{"if_statement": "IF", "elif_clause": "IF", "else_clause": "ELSE",
		"for_statement": "FOR", "while_statement": "WHILE", "try_statement": "TRY",
		"except_clause": "CATCH", "finally_clause": "FINALLY", "with_statement": "WITH",
		"match_statement": "SWITCH", "case_clause": "CASE"}[node.Kind()]
	creator.string(handle, schema.ControlStructureType, name)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	condition := field(node, "condition")
	if node.Kind() == "for_statement" {
		creator.declare(field(node, "left"), current.owner, current, "")
	}
	async := false
	for i := uint(0); i < node.ChildCount(); i++ {
		async = async || node.Child(i).Kind() == "async"
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if node.Kind() == "with_statement" && child.Kind() == "with_clause" {
			for j := uint(0); j < child.NamedChildCount(); j++ {
				creator.withItem(child.NamedChild(j), handle, current, async)
			}
		} else if condition != nil && child.Id() == condition.Id() {
			value := creator.expression(child, handle, current)
			creator.edge(schema.Condition, handle, value)
		} else {
			creator.statement(child, handle, current)
		}
	}
}

// withItem lowers "with manager as target" to an assignment of the manager
// expression to the target. The assignment is tagged "with_item" (or
// "async_with_item") so that analyses know the stored value is what __enter__
// (or __aenter__) returns, not the manager itself. Items without a target keep
// the generic expression lowering.
func (creator *creator) withItem(item *ts.Node, parent graph.Handle, current *scope, async bool) {
	if item == nil || creator.err != nil {
		return
	}
	value := field(item, "value")
	if value == nil || value.Kind() != "as_pattern" || value.NamedChildCount() < 2 {
		creator.statement(item, parent, current)
		return
	}
	manager, target := value.NamedChild(0), field(value, "alias")
	if target == nil {
		target = value.NamedChild(value.NamedChildCount() - 1)
	}
	if target.Kind() == "as_pattern_target" && target.NamedChildCount() == 1 {
		target = target.NamedChild(0)
	}
	creator.declare(target, current.owner, current, "")
	parser := "with_item"
	if async {
		parser = "async_with_item"
	}
	handle := creator.callAs(item, parent, current, "<operator>.assignment", parser)
	creator.argument(handle, creator.expression(target, handle, current), 1, "")
	creator.argument(handle, creator.expression(manager, handle, current), 2, "")
}

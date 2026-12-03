//go:build cgo

package python

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/treesitter"
)

func Available() bool { return true }

func lowerFile(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	return treesitter.WithPython(ctx, source, func(root *ts.Node) error {
		creator := &creator{ctx: ctx, output: output, filename: filename, source: source}
		creator.lower(root)
		return creator.err
	})
}

type scope struct {
	method, owner graph.Handle
	fullName      string
	locals        map[string]bool
	class         graph.Handle
}

type creator struct {
	ctx      context.Context
	output   frontend.Builder
	filename string
	source   []byte
	file     graph.Handle
	orders   []uint32
	depth    int
	err      error

	// comprehensions numbers the comprehensions of the file; bound is the names the
	// comprehensions being lowered bind, innermost last.
	comprehensions int
	bound          []comprehensionScope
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

func field(node *ts.Node, name string) *ts.Node {
	if node == nil {
		return nil
	}
	return node.ChildByFieldName(name)
}

func (creator *creator) string(node graph.Handle, key schema.StringProperty, value string) {
	if creator.err == nil {
		creator.check(creator.output.SetString(node, key, value))
	}
}

func (creator *creator) edge(kind schema.EdgeKind, source, target graph.Handle) {
	if creator.err == nil && source != 0 && target != 0 {
		creator.check(creator.output.AddEdge(kind, source, target))
	}
}

func (creator *creator) add(kind schema.NodeKind, native *ts.Node, parent graph.Handle,
	current *scope, code string) graph.Handle {
	if creator.err != nil {
		return 0
	}
	creator.check(creator.ctx.Err())
	if creator.err != nil {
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
	if current != nil && current.method != 0 {
		creator.edge(schema.Contains, current.method, node)
	}
	if creator.file != 0 {
		creator.edge(schema.SourceFile, node, creator.file)
	}
	return node
}

func (creator *creator) argument(call, value graph.Handle, index int32, name string) {
	if creator.err == nil && value != 0 {
		creator.check(creator.output.SetInt(value, schema.ArgumentIndex, index))
		creator.string(value, schema.ArgumentName, name)
		creator.edge(schema.Argument, call, value)
	}
}

func (creator *creator) call(native *ts.Node, parent graph.Handle, current *scope, name string) graph.Handle {
	return creator.callAs(native, parent, current, name, native.Kind())
}

func (creator *creator) callAs(native *ts.Node, parent graph.Handle, current *scope, name, parser string) graph.Handle {
	node := creator.add(schema.Call, native, parent, current, creator.text(native))
	creator.string(node, schema.Name, name)
	creator.string(node, schema.ParserTypeName, parser)
	if strings.HasPrefix(name, "<operator>.") {
		creator.string(node, schema.MethodFullName, name)
	}
	return node
}

func (creator *creator) lower(root *ts.Node) {
	creator.file = creator.add(schema.File, nil, 0, nil, "")
	creator.string(creator.file, schema.Name, creator.filename)
	namespace := creator.add(schema.NamespaceBlock, root, creator.file, nil, "")
	creator.string(namespace, schema.Name, strings.TrimSuffix(path.Base(creator.filename), path.Ext(creator.filename)))
	creator.string(namespace, schema.FullName, creator.filename)
	method := creator.add(schema.Method, root, namespace, nil, "<module>")
	creator.string(method, schema.Name, "<module>")
	creator.string(method, schema.ParserTypeName, "module")
	creator.string(method, schema.FullName, creator.filename+":<module>")
	current := &scope{method: method, owner: method, fullName: creator.filename + ":<module>",
		locals: make(map[string]bool)}
	returned := creator.add(schema.MethodReturn, nil, method, current, "RET")
	creator.string(returned, schema.TypeFullName, "ANY")
	block := creator.add(schema.Block, root, method, current, "")
	current.owner = block
	creator.statements(root, block, current)
}

func (creator *creator) statements(node *ts.Node, parent graph.Handle, current *scope) {
	if node == nil || creator.err != nil {
		return
	}
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		creator.statement(node.NamedChild(i), parent, current)
	}
}

func (creator *creator) statement(node *ts.Node, parent graph.Handle, current *scope) {
	if node == nil || creator.err != nil {
		return
	}
	switch node.Kind() {
	case "comment":
	case "expression_statement":
		creator.statements(node, parent, current)
	case "function_definition":
		creator.function(node, parent, current, "")
	case "class_definition":
		creator.classDefinition(node, parent, current)
	case "decorated_definition":
		definition := field(node, "definition")
		handle := creator.statementDefinition(definition, parent, current)
		for i := uint(0); i < node.NamedChildCount(); i++ {
			child := node.NamedChild(i)
			if child.Kind() == "decorator" {
				annotation := creator.add(schema.Annotation, child, handle, current, creator.text(child))
				creator.statements(child, annotation, current)
			}
		}
	case "assignment", "augmented_assignment", "named_expression":
		creator.assignment(node, parent, current)
	case "return_statement", "raise_statement", "yield":
		kind := schema.Return
		if node.Kind() != "return_statement" {
			kind = schema.ControlStructure
		}
		handle := creator.add(kind, node, parent, current, creator.text(node))
		creator.string(handle, schema.ControlStructureType, strings.ToUpper(strings.TrimSuffix(node.Kind(), "_statement")))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		creator.statements(node, handle, current)
	case "if_statement", "elif_clause", "else_clause", "for_statement", "while_statement", "try_statement",
		"except_clause", "finally_clause", "with_statement", "match_statement", "case_clause":
		creator.control(node, parent, current)
	case "break_statement", "continue_statement", "pass_statement":
		handle := creator.add(schema.ControlStructure, node, parent, current, creator.text(node))
		creator.string(handle, schema.ControlStructureType, strings.ToUpper(strings.TrimSuffix(node.Kind(), "_statement")))
		creator.string(handle, schema.ParserTypeName, node.Kind())
	case "import_statement", "import_from_statement", "future_import_statement":
		creator.imports(node, parent, current)
	case "block":
		block := creator.add(schema.Block, node, parent, current, "")
		creator.statements(node, block, current)
	case "global_statement", "nonlocal_statement":
		handle := creator.add(schema.Unknown, node, parent, current, creator.text(node))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		// A name declared global or nonlocal belongs to an enclosing scope: an assignment
		// to it in this function binds that variable and creates no local of its own.
		if current.method != 0 {
			for i := uint(0); i < node.NamedChildCount(); i++ {
				if child := node.NamedChild(i); child.Kind() == "identifier" {
					current.locals[creator.text(child)] = true
				}
			}
		}
	case "assert_statement", "delete_statement":
		handle := creator.call(node, parent, current, "<operator>."+strings.TrimSuffix(node.Kind(), "_statement"))
		creator.expressionArguments(node, handle, current)
	default:
		creator.expression(node, parent, current)
	}
}

func (creator *creator) statementDefinition(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if node == nil {
		creator.check(fmt.Errorf("decorated definition has no body"))
		return 0
	}
	if node.Kind() == "class_definition" {
		return creator.classDefinition(node, parent, current)
	}
	return creator.function(node, parent, current, "")
}

func (creator *creator) declare(pattern *ts.Node, parent graph.Handle, current *scope, typeName string) {
	if pattern == nil || creator.err != nil {
		return
	}
	switch pattern.Kind() {
	case "identifier":
		name := creator.text(pattern)
		if !current.locals[name] {
			kind := schema.Local
			if current.method == 0 {
				kind = schema.Member
			}
			handle := creator.add(kind, pattern, parent, current, name)
			creator.string(handle, schema.Name, name)
			creator.string(handle, schema.TypeFullName, typeName)
			current.locals[name] = true
		}
	case "attribute", "subscript":
	default:
		for i := uint(0); i < pattern.NamedChildCount(); i++ {
			creator.declare(pattern.NamedChild(i), parent, current, typeName)
		}
	}
}

func (creator *creator) assignment(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	left := field(node, "left")
	if left == nil {
		left = field(node, "name")
	}
	creator.declare(left, current.owner, current, creator.text(field(node, "type")))
	name := "<operator>.assignment"
	if node.Kind() == "augmented_assignment" {
		name = assignmentOperator(creator.text(field(node, "operator")))
	}
	handle := creator.call(node, parent, current, name)
	creator.argument(handle, creator.expression(left, handle, current), 1, "")
	right := field(node, "right")
	if right == nil {
		right = field(node, "value")
	}
	creator.argument(handle, creator.expression(right, handle, current), 2, "")
	return handle
}

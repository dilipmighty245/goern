//go:build cgo

package c

import (
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func (creator *creator) statements(node *ts.Node, parent graph.Handle, current *scope) {
	if node == nil {
		return
	}
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		creator.statement(node.NamedChild(i), parent, current)
	}
}

// block lowers a statement as a BLOCK, whether or not it was written with braces.
func (creator *creator) block(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	if node == nil {
		return 0
	}
	block := creator.add(schema.Block, node, parent, current, "")
	if node.Kind() == "compound_statement" {
		creator.statements(node, block, current)
	} else {
		creator.statement(node, block, current)
	}
	return block
}

func (creator *creator) control(node *ts.Node, parent graph.Handle, current *scope, kind string) graph.Handle {
	code := creator.text(node)
	if body := field(node, "body"); body != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():body.StartByte()]))
	} else if consequence := field(node, "consequence"); consequence != nil {
		code = strings.TrimSpace(string(creator.source[node.StartByte():consequence.StartByte()]))
	}
	handle := creator.add(schema.ControlStructure, node, parent, current, code)
	creator.string(handle, schema.ControlStructureType, kind)
	creator.string(handle, schema.ParserTypeName, node.Kind())
	return handle
}

func (creator *creator) condition(node *ts.Node, handle graph.Handle, current *scope) {
	if node == nil {
		return
	}
	creator.edge(schema.Condition, handle, creator.expression(node, handle, current))
}

func (creator *creator) statement(node *ts.Node, parent graph.Handle, current *scope) {
	if node == nil || creator.err != nil {
		return
	}
	creator.depth++
	defer func() { creator.depth-- }()
	if !creator.depthCheck() {
		return
	}
	if creator.cpp {
		switch node.Kind() {
		case "if_statement", "while_statement", "switch_statement":
			if wrapper := creator.conditionScope(node, parent, current); wrapper != 0 {
				parent = wrapper
			}
		case "for_range_loop":
			creator.rangeFor(node, parent, current)
			return
		case "try_statement":
			creator.tryStatement(node, parent, current)
			return
		case "alias_declaration":
			creator.aliasDeclaration(node, parent)
			return
		case "using_declaration", "namespace_alias_definition", "static_assert_declaration",
			"attribute_declaration":
			return
		case "class_specifier", "struct_specifier", "union_specifier":
			// A local class: its type declaration and member functions are lowered below the
			// enclosing method.
			creator.typeSpecifier(node, current.method)
			return
		case "co_return_statement":
			handle := creator.add(schema.Return, node, parent, current, creator.text(node))
			creator.string(handle, schema.ParserTypeName, node.Kind())
			for i := uint(0); i < node.NamedChildCount(); i++ {
				creator.argument(handle, creator.expression(node.NamedChild(i), handle, current), 1, "")
			}
			return
		}
	}
	switch node.Kind() {
	case "comment", "preproc_include", "preproc_def", "preproc_function_def", "preproc_call", ";", "attribute_declaration":
	case "compound_statement":
		creator.block(node, parent, current)
	case "expression_statement":
		if strings.HasPrefix(strings.TrimSpace(creator.text(node)), "_Pragma") {
			return
		}
		creator.statements(node, parent, current)
	case "attributed_statement":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "attribute_declaration" {
				creator.statement(child, parent, current)
			}
		}
	case "declaration":
		creator.declaration(node, parent, current)
	case "return_statement":
		handle := creator.add(schema.Return, node, parent, current, creator.text(node))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "comment" {
				creator.argument(handle, creator.expression(child, handle, current), 1, "")
			}
		}
	case "if_statement":
		handle := creator.control(node, parent, current, "IF")
		creator.condition(field(node, "condition"), handle, current)
		creator.block(field(node, "consequence"), handle, current)
		if alternative := field(node, "alternative"); alternative != nil {
			other := creator.add(schema.ControlStructure, alternative, handle, current, "else")
			creator.string(other, schema.ControlStructureType, "ELSE")
			creator.string(other, schema.ParserTypeName, alternative.Kind())
			for i := uint(0); i < alternative.NamedChildCount(); i++ {
				child := alternative.NamedChild(i)
				if child.Kind() == "if_statement" {
					creator.statement(child, other, current)
				} else {
					creator.block(child, other, current)
				}
			}
		}
	case "while_statement", "do_statement":
		kind := "WHILE"
		if node.Kind() == "do_statement" {
			kind = "DO"
		}
		handle := creator.control(node, parent, current, kind)
		creator.condition(field(node, "condition"), handle, current)
		creator.block(field(node, "body"), handle, current)
	case "for_statement":
		handle := creator.control(node, parent, current, "FOR")
		// Children keep source order: initializer, condition, update, body.
		if initializer := field(node, "initializer"); initializer != nil {
			// The initializer is a block of its own: a variable declared in it is
			// scoped to the loop.
			block := creator.add(schema.Block, initializer, handle, current, "")
			creator.string(block, schema.ParserTypeName, "for_initializer")
			if initializer.Kind() == "declaration" {
				creator.declaration(initializer, block, current)
			} else {
				creator.expression(initializer, block, current)
			}
		}
		creator.condition(field(node, "condition"), handle, current)
		creator.expression(field(node, "update"), handle, current)
		creator.block(field(node, "body"), handle, current)
	case "switch_statement":
		handle := creator.control(node, parent, current, "SWITCH")
		creator.condition(field(node, "condition"), handle, current)
		creator.block(field(node, "body"), handle, current)
	case "case_statement":
		handle := creator.add(schema.ControlStructure, node, parent, current, strings.TrimSpace(creator.caseLabel(node)))
		kind := "CASE"
		if field(node, "value") == nil {
			kind = "DEFAULT"
		}
		creator.string(handle, schema.ControlStructureType, kind)
		creator.string(handle, schema.ParserTypeName, node.Kind())
		creator.expression(field(node, "value"), handle, current)
		for i := uint(0); i < node.NamedChildCount(); i++ {
			child := node.NamedChild(i)
			if value := field(node, "value"); value != nil && child.Id() == value.Id() {
				continue
			}
			creator.statement(child, parent, current)
		}
	case "break_statement", "continue_statement", "goto_statement":
		handle := creator.add(schema.ControlStructure, node, parent, current, creator.text(node))
		creator.string(handle, schema.ControlStructureType, strings.ToUpper(strings.TrimSuffix(node.Kind(), "_statement")))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		if node.Kind() == "goto_statement" {
			creator.string(handle, schema.Name, creator.text(field(node, "label")))
		}
	case "labeled_statement":
		handle := creator.add(schema.JumpTarget, node, parent, current, creator.text(field(node, "label"))+":")
		creator.string(handle, schema.Name, creator.text(field(node, "label")))
		creator.string(handle, schema.ParserTypeName, node.Kind())
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "statement_identifier" {
				creator.statement(child, parent, current)
			}
		}
	case "preproc_ifdef", "preproc_if", "preproc_else", "preproc_elif", "preproc_elifdef":
		// Every branch is lowered: no macro is evaluated.
		creator.statements(node, parent, current)
	case "type_definition":
		creator.typedef(node, parent)
	case "struct_specifier", "union_specifier", "enum_specifier":
	default:
		creator.expression(node, parent, current)
	}
}

// caseLabel is the text of a case or default label without its statements.
func (creator *creator) caseLabel(node *ts.Node) string {
	for i := uint(0); i < node.ChildCount(); i++ {
		if child := node.Child(i); child.Kind() == ":" {
			return string(creator.source[node.StartByte():child.EndByte()])
		}
	}
	return creator.text(node)
}

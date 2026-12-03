//go:build cgo

package c

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/treesitter"
)

func Available() bool { return true }

func lowerFile(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	cpp := IsCpp(filename)
	if !cpp && strings.HasSuffix(strings.ToLower(filename), ".h") {
		var err error
		if cpp, err = headerIsCpp(ctx, source); err != nil {
			return err
		}
	}
	parse := treesitter.WithC
	if cpp {
		parse = treesitter.WithCpp
	}
	return parse(ctx, source, func(root *ts.Node) error {
		creator := &creator{ctx: ctx, output: output, filename: filename, source: source, cpp: cpp}
		if cpp {
			creator.symbols = symbols{namespaces: make(map[string]bool), classes: make(map[string]*classInfo)}
			creator.collect(root, nil)
		}
		creator.lower(root)
		return creator.err
	})
}

// syntaxErrors counts the regions of a tree that did not parse.
func syntaxErrors(root *ts.Node) int {
	if !root.HasError() {
		return 0
	}
	count := 0
	var walk func(*ts.Node)
	walk = func(node *ts.Node) {
		if node.IsError() || node.IsMissing() {
			count++
			return
		}
		if node.HasError() {
			for i := uint(0); i < node.ChildCount(); i++ {
				walk(node.Child(i))
			}
		}
	}
	walk(root)
	return count
}

// scope is the method being lowered. block is where the next declaration's LOCAL goes.
type scope struct {
	method graph.Handle
	name   string
	// fullName is the method's full name, the prefix of the lambdas below it.
	fullName string
	// class is the dotted name of the class whose member function this is, or "".
	class string
	// temps numbers the compiler-generated locals of the method (range-for iterators).
	temps int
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

	global      *scope
	globalBlock graph.Handle

	// C++ state: the grammar in use, what the prepass found, the namespaces and
	// classes being lowered, and the lambda counter that names <lambda>N.
	cpp       bool
	symbols   symbols
	qualifier []string
	class     string
	lambdas   int

	// typedefs maps a typedef name met in this file to the type it stands for, so that a later typedef of it
	// spells the same alias as c2cpg, which resolves the chain.
	typedefs map[string]string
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

func (creator *creator) add(kind schema.NodeKind, native *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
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
	node := creator.add(schema.Call, native, parent, current, creator.text(native))
	creator.string(node, schema.Name, name)
	creator.string(node, schema.ParserTypeName, native.Kind())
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
	if root.IsError() {
		marker := creator.add(schema.Unknown, root, namespace, nil, "")
		creator.string(marker, schema.ParserTypeName, "ERROR")
	}
	// Like c2cpg, every file has a <global> method for its file-level variables.
	creator.globalScope(namespace)
	creator.declarations(root, namespace)
}

// declarations lowers the top level of a translation unit. Conditional
// compilation keeps every branch, since no macro is evaluated.
func (creator *creator) declarations(node *ts.Node, namespace graph.Handle) {
	for i := uint(0); i < node.NamedChildCount() && creator.err == nil; i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "function_definition":
			creator.function(child, namespace)
		case "declaration", "type_definition":
			creator.typeDeclarations(child, namespace)
		case "struct_specifier", "union_specifier", "enum_specifier":
			creator.declarationSpecifier(child, child, namespace)
		case "preproc_ifdef", "preproc_if", "preproc_else", "preproc_elif", "preproc_elifdef", "linkage_specification", "declaration_list":
			creator.declarations(child, namespace)
		case "comment", "preproc_include", "preproc_def", "preproc_function_def", "preproc_call", "string_literal":
			// A string literal here is the language of an extern "C" block.
		default:
			if creator.cpp && creator.cppDeclaration(child, namespace) {
				continue
			}
			// A region that did not parse, usually because of a macro, or a construct
			// that has no lowering at file level: kept, not dropped.
			creator.unknown(child, namespace, nil)
		}
	}
}

// cppDeclaration lowers the file-level constructs that only C++ has. It reports
// false for a construct it does not know.
func (creator *creator) cppDeclaration(node *ts.Node, namespace graph.Handle) bool {
	switch node.Kind() {
	case "namespace_definition":
		parts := creator.namespaceName(node)
		saved := creator.qualifier
		parent := namespace
		for _, part := range parts {
			creator.qualifier = append(append([]string(nil), creator.qualifier...), part)
			block := creator.add(schema.NamespaceBlock, node, parent, nil, strings.SplitN(creator.text(node), "{", 2)[0])
			creator.string(block, schema.Name, part)
			creator.string(block, schema.FullName, joinName(creator.qualifier...))
			creator.string(block, schema.ParserTypeName, node.Kind())
			parent = block
		}
		if body := field(node, "body"); body != nil {
			creator.declarations(body, parent)
		}
		creator.qualifier = saved
	case "class_specifier":
		creator.declarationSpecifier(node, node, namespace)
	case "template_declaration":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if child := node.NamedChild(i); child.Kind() != "template_parameter_list" {
				creator.declarationsOf(child, namespace)
			}
		}
	case "alias_declaration":
		creator.aliasDeclaration(node, namespace)
	case "using_declaration", "namespace_alias_definition", "static_assert_declaration",
		"access_specifier", "friend_declaration", "template_parameter_list", "concept_definition",
		"explicit_instantiation", "attribute_declaration", "empty_declaration":
	default:
		return false
	}
	return true
}

// declarationsOf lowers one declaration as a translation unit member.
func (creator *creator) declarationsOf(child *ts.Node, namespace graph.Handle) {
	switch child.Kind() {
	case "function_definition":
		creator.function(child, namespace)
	case "declaration", "type_definition":
		creator.typeDeclarations(child, namespace)
	case "struct_specifier", "union_specifier", "enum_specifier":
		creator.declarationSpecifier(child, child, namespace)
	default:
		if !creator.cppDeclaration(child, namespace) {
			creator.unknown(child, namespace, nil)
		}
	}
}

func (creator *creator) depthCheck() bool {
	if creator.depth > 512 {
		creator.check(fmt.Errorf("C nesting exceeds 512"))
		return false
	}
	return true
}

// cppMarker finds what only C++ has: keywords, templates, scope resolution and the
// access labels of a class. Comments are blanked by the preprocessor already.
var cppMarker = regexp.MustCompile(`\b(namespace|constexpr|nullptr|noexcept|typename|static_cast|dynamic_cast|reinterpret_cast|const_cast)\b|\btemplate\s*<|\b(public|private|protected)\s*:|\bclass\s+\w+\s*[{:]|[A-Za-z_]\w*\s*::\s*[A-Za-z_~]`)

// headerIsCpp decides how a ".h" header is read. c2cpg parses a header with the
// language of the files that include it; a file is lowered in isolation here, so
// the text decides: C++ when it uses C++ constructs and parses with no more
// errors than as C, or when it has errors as C and fewer as C++.
func headerIsCpp(ctx context.Context, source []byte) (bool, error) {
	errorsWith := func(parse func(context.Context, []byte, func(*ts.Node) error) error) (count int, err error) {
		err = parse(ctx, source, func(root *ts.Node) error { count = syntaxErrors(root); return nil })
		return count, err
	}
	if cppMarker.Match(source) {
		asCpp, err := errorsWith(treesitter.WithCpp)
		if err != nil || asCpp == 0 {
			return err == nil, err
		}
		asC, err := errorsWith(treesitter.WithC)
		return asCpp <= asC, err
	}
	asC, err := errorsWith(treesitter.WithC)
	if err != nil || asC == 0 {
		return false, err
	}
	asCpp, err := errorsWith(treesitter.WithCpp)
	return asCpp < asC, err
}

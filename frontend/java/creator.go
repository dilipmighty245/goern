//go:build cgo

package java

import (
	"bytes"
	"context"
	"strings"
	"unicode/utf8"

	ts "github.com/tree-sitter/go-tree-sitter"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/treesitter"
)

func Available() bool { return true }

func lowerFile(ctx context.Context, filename string, source []byte, output frontend.Builder, siblings map[string]struct{}) error {
	return treesitter.WithJava(ctx, source, func(root *ts.Node) error {
		creator := &creator{
			ctx: ctx, output: output, filename: filename, source: source, siblings: siblings,
			imports: make(map[string]string), declared: make(map[string]string), staticImports: make(map[string]string), patternLocals: make(map[patternKey]bool),
			byNode: make(map[uintptr]*typeInfo), byName: make(map[string]*typeInfo), hoisted: make(map[uintptr]bool), reported: make(map[uintptr]bool), nodeTypes: make(map[graph.Handle]string),
		}
		creator.lower(root)
		return creator.err
	})
}

// maxDepth bounds the recursion of lowering. A construct nested deeper is kept as
// one UNKNOWN node of parser type "depth_limit" instead of failing the file.
const maxDepth = 512

// maxInitializers is javasrc2cpg's cap on the elements of one array initializer.
const maxInitializers = 1000

// scope is the method (or lambda, or initializer) being lowered.
type scope struct {
	method graph.Handle
	// fullName is the method's full name; base is it without the signature, the
	// prefix of the anonymous and local classes declared in the method.
	fullName, base string
	static         bool
	class          *typeInfo
	// frames are the block scopes of the method, innermost last: name to type.
	frames []map[string]string
	// block is the method's body block, where pattern variables get their LOCAL.
	block graph.Handle
	// parent is the method that encloses a lambda, anonymous or local class.
	parent *scope
}

func (current *scope) lookup(name string) (string, bool) {
	for s := current; s != nil; s = s.parent {
		for i := len(s.frames) - 1; i >= 0; i-- {
			if typeName, ok := s.frames[i][name]; ok {
				return typeName, true
			}
		}
	}
	return "", false
}

func (current *scope) declare(name, typeName string) {
	if current != nil && len(current.frames) > 0 {
		current.frames[len(current.frames)-1][name] = typeName
	}
}

func (current *scope) push() {
	if current != nil {
		current.frames = append(current.frames, map[string]string{})
	}
}

func (current *scope) pop() {
	if current != nil && len(current.frames) > 1 {
		current.frames = current.frames[:len(current.frames)-1]
	}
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

	namespace graph.Handle
	pkg       string
	// imports maps a simple name to the full name of a single-type import;
	// declared maps the simple name of a type declared in this file to its full name.
	imports  map[string]string
	declared map[string]string
	// staticImports maps a method name to the class of its single static import;
	// staticWildcards lists the classes of the on-demand static imports, in source order.
	staticImports   map[string]string
	staticWildcards []string
	// siblings are the simple names of the classes of the other files of the directory, which share
	// the package of this file and beat an on-demand import.
	siblings map[string]struct{}
	// wildcards lists the packages of the on-demand imports (import java.util.*;), in source order.
	wildcards []string
	byNode    map[uintptr]*typeInfo
	byName    map[string]*typeInfo
	// tparams are the type parameters in scope (name to the bound), innermost last.
	tparams []map[string]string
	// types being lowered, innermost last.
	typeStack []*typeState
	// hoisted are the local variable declarations whose LOCAL nodes were created at
	// the top of their block, as javasrc2cpg does.
	hoisted map[uintptr]bool
	// reported are the ERROR and MISSING nodes already kept as UNKNOWN nodes.
	reported map[uintptr]bool

	// nodeTypes is the type of expression nodes created so far.
	nodeTypes map[graph.Handle]string
	// Counters of javasrc2cpg's generated names, per file: <lambda>N, $objN,
	// $iterLocalN, $idxN.
	lambdas, objects, iterators, indexes, patternTemps int
	// patternLocals records the pattern-variable LOCALs already created, by parent, name and type.
	patternLocals map[patternKey]bool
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

func isComment(node *ts.Node) bool {
	kind := node.Kind()
	return kind == "line_comment" || kind == "block_comment"
}

// children are the named children of a node without comments.
func children(node *ts.Node) []*ts.Node {
	if node == nil {
		return nil
	}
	var result []*ts.Node
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if child := node.NamedChild(i); !isComment(child) {
			result = append(result, child)
		}
	}
	return result
}

func childOfKind(node *ts.Node, kind string) *ts.Node {
	for _, child := range children(node) {
		if child.Kind() == kind {
			return child
		}
	}
	return nil
}

func (creator *creator) string(node graph.Handle, key schema.StringProperty, value string) {
	if creator.err == nil && node != 0 {
		creator.check(creator.output.SetString(node, key, value))
	}
}

func (creator *creator) byteValue(node graph.Handle, key schema.ByteProperty, value uint8) {
	if creator.err == nil && node != 0 {
		creator.check(creator.output.SetByte(node, key, value))
	}
}

func (creator *creator) edge(kind schema.EdgeKind, source, target graph.Handle) {
	if creator.err == nil && source != 0 && target != 0 {
		creator.check(creator.output.AddEdge(kind, source, target))
	}
}

// typed sets the type of a node and remembers it for the nodes built from it.
func (creator *creator) typed(node graph.Handle, typeName string) {
	if node == 0 {
		return
	}
	if typeName == "" {
		typeName = "ANY"
	}
	creator.string(node, schema.TypeFullName, typeName)
	creator.nodeTypes[node] = typeName
}

func (creator *creator) typeOf(node graph.Handle) string {
	if typeName, ok := creator.nodeTypes[node]; ok {
		return typeName
	}
	return "ANY"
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
	creator.string(node, schema.Code, shorten(code))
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

// maxCodeLength is x2cpg's default cap on the code of a node (JOERN_MAX_CODE_LENGTH).
const maxCodeLength = 1000

// shorten abbreviates code to maxCodeLength as x2cpg's shortenCode does.
func shorten(code string) string {
	if len(code) <= maxCodeLength {
		return code
	}
	cut := maxCodeLength - 3
	for cut > 0 && !utf8.RuneStart(code[cut]) {
		cut--
	}
	return code[:cut] + "..."
}

func (creator *creator) argument(call, value graph.Handle, index int32, name string) {
	if creator.err == nil && value != 0 {
		creator.check(creator.output.SetInt(value, schema.ArgumentIndex, index))
		creator.string(value, schema.ArgumentName, name)
		creator.edge(schema.Argument, call, value)
	}
}

// operator creates an <operator> call of the given type with static dispatch.
func (creator *creator) operator(native *ts.Node, parent graph.Handle, current *scope, name, code, typeName string) graph.Handle {
	node := creator.add(schema.Call, native, parent, current, code)
	creator.string(node, schema.Name, name)
	creator.string(node, schema.MethodFullName, name)
	creator.byteValue(node, schema.DispatchType, schema.StaticDispatch)
	if native != nil {
		creator.string(node, schema.ParserTypeName, native.Kind())
	}
	creator.typed(node, typeName)
	return node
}

func (creator *creator) identifier(native *ts.Node, parent graph.Handle, current *scope, name, typeName string) graph.Handle {
	node := creator.add(schema.Identifier, native, parent, current, name)
	creator.string(node, schema.Name, name)
	creator.typed(node, typeName)
	return node
}

func (creator *creator) fieldIdentifier(native *ts.Node, parent graph.Handle, current *scope, name string) graph.Handle {
	node := creator.add(schema.FieldIdentifier, native, parent, current, name)
	creator.string(node, schema.CanonicalName, name)
	creator.string(node, schema.Name, name)
	return node
}

func (creator *creator) typeRef(native *ts.Node, parent graph.Handle, current *scope, code, typeName string) graph.Handle {
	node := creator.add(schema.TypeRef, native, parent, current, code)
	creator.typed(node, typeName)
	return node
}

func (creator *creator) literal(native *ts.Node, parent graph.Handle, current *scope, code, typeName string) graph.Handle {
	node := creator.add(schema.Literal, native, parent, current, code)
	creator.typed(node, typeName)
	return node
}

func (creator *creator) local(native *ts.Node, parent graph.Handle, current *scope, name, typeName string) graph.Handle {
	node := creator.add(schema.Local, native, parent, current, name)
	creator.string(node, schema.Name, name)
	creator.typed(node, typeName)
	current.declare(name, typeName)
	return node
}

func (creator *creator) modifier(native *ts.Node, parent graph.Handle, kind string) {
	node := creator.add(schema.Modifier, native, parent, nil, "")
	creator.string(node, schema.ModifierType, kind)
}

func (creator *creator) block(native *ts.Node, parent graph.Handle, current *scope, code string) graph.Handle {
	node := creator.add(schema.Block, native, parent, current, code)
	creator.typed(node, "ANY")
	return node
}

// unknown keeps a construct that has no lowering so that nothing is silently
// dropped; its named children are lowered as expressions below it.
func (creator *creator) unknown(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.unknownLeaf(node, parent, current)
	for _, child := range children(node) {
		if creator.err != nil {
			break
		}
		creator.expression(child, handle, current)
	}
	return handle
}

func (creator *creator) unknownLeaf(node *ts.Node, parent graph.Handle, current *scope) graph.Handle {
	handle := creator.add(schema.Unknown, node, parent, current, creator.text(node))
	kind := node.Kind()
	switch {
	case node.IsError():
		kind = "ERROR"
	case node.IsMissing():
		kind = "MISSING"
	}
	creator.string(handle, schema.ParserTypeName, kind)
	if node.IsError() || node.IsMissing() {
		creator.reported[node.Id()] = true
	}
	return handle
}

// reportErrors keeps the syntax errors that lowering did not reach, such as the
// missing token of an unclosed parameter list, as UNKNOWN nodes below the
// NAMESPACE_BLOCK.
func (creator *creator) reportErrors(root *ts.Node) {
	if !root.HasError() {
		return
	}
	stack := []*ts.Node{root}
	kept := 0
	for len(stack) > 0 && kept < 10000 && creator.err == nil {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if node.IsError() || node.IsMissing() {
			if !creator.reported[node.Id()] {
				creator.unknownLeaf(node, creator.namespace, nil)
				kept++
			}
			if node.IsMissing() {
				continue
			}
		}
		if node.HasError() || node.IsError() {
			for i := uint(0); i < node.ChildCount(); i++ {
				stack = append(stack, node.Child(i))
			}
		}
	}
}

func (creator *creator) enter() bool {
	creator.depth++
	return creator.depth <= maxDepth
}

func (creator *creator) leave() { creator.depth-- }

// lower lowers one compilation unit: FILE, the NAMESPACE_BLOCK of the package,
// the type declarations and, last as in javasrc2cpg, the imports.
func (creator *creator) lower(root *ts.Node) {
	creator.file = creator.add(schema.File, nil, 0, nil, "")
	creator.string(creator.file, schema.Name, creator.filename)
	var imports []*ts.Node
	var types []*ts.Node
	for _, child := range children(root) {
		switch child.Kind() {
		case "package_declaration":
			creator.pkg = packageName(creator, child)
		case "import_declaration":
			imports = append(imports, child)
		case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration", "annotation_type_declaration":
			types = append(types, child)
		}
	}
	for _, node := range imports {
		creator.registerImport(node)
	}
	creator.collect(types, "")
	name, fullName := creator.pkg, creator.filename+":"+creator.pkg
	if creator.pkg == "" {
		name, fullName = "<global>", creator.filename+":<global>"
	}
	creator.namespace = creator.add(schema.NamespaceBlock, root, creator.file, nil, "")
	creator.string(creator.namespace, schema.Name, name)
	creator.string(creator.namespace, schema.FullName, fullName)
	if root.IsError() {
		creator.unknownLeaf(root, creator.namespace, nil)
	}
	for _, child := range children(root) {
		if creator.err != nil {
			return
		}
		switch child.Kind() {
		case "package_declaration", "import_declaration":
		case "class_declaration", "interface_declaration", "enum_declaration", "record_declaration", "annotation_type_declaration":
			creator.typeDecl(child, creator.namespace, nil)
		default:
			// A module declaration, a statement or method in a jshell-style file, an
			// ERROR region: kept, not dropped.
			creator.unknown(child, creator.namespace, nil)
		}
	}
	for _, node := range imports {
		creator.importNode(node)
	}
	creator.reportErrors(root)
}

func packageName(creator *creator, node *ts.Node) string {
	for _, child := range children(node) {
		if child.Kind() == "identifier" || child.Kind() == "scoped_identifier" {
			return creator.text(child)
		}
	}
	return ""
}

// importParts reads an import declaration: the imported entity, the name it is
// imported as ("*" for a wildcard), and whether it is static.
func (creator *creator) importParts(node *ts.Node) (entity, as string, static, wildcard bool) {
	for i := uint(0); i < node.ChildCount(); i++ {
		child := node.Child(i)
		switch child.Kind() {
		case "static":
			static = true
		case "asterisk":
			wildcard = true
		case "identifier", "scoped_identifier":
			entity = creator.text(child)
		}
	}
	as = entity[strings.LastIndex(entity, ".")+1:]
	if wildcard {
		as = "*"
	}
	return entity, as, static, wildcard
}

func (creator *creator) registerImport(node *ts.Node) {
	entity, as, static, wildcard := creator.importParts(node)
	switch {
	case entity == "":
	case static && wildcard:
		creator.staticWildcards = append(creator.staticWildcards, entity)
	case static:
		if dot := strings.LastIndex(entity, "."); dot > 0 {
			creator.staticImports[as] = entity[:dot]
		}
	case wildcard:
		creator.wildcards = append(creator.wildcards, entity)
	default:
		creator.imports[as] = entity
	}
}

// importNode keeps an import as an UNKNOWN node tagged import_declaration, as the
// Python frontend keeps its imports: Goern's graph has no IMPORT node kind.
func (creator *creator) importNode(node *ts.Node) {
	entity, as, static, _ := creator.importParts(node)
	handle := creator.add(schema.Unknown, node, creator.namespace, nil, creator.text(node))
	creator.string(handle, schema.Name, as)
	creator.string(handle, schema.FullName, entity)
	creator.string(handle, schema.ParserTypeName, "import_declaration")
	if static {
		creator.string(handle, schema.Value, "static")
	}
}

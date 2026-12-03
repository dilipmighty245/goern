//go:build cgo

package javascript

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func parseFile(tester testing.TB, name, code string) *graph.Graph {
	tester.Helper()
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	store, report, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	if report.Language != "JSSRC" {
		tester.Fatalf("language %q", report.Language)
	}
	return store
}

func parse(tester testing.TB, code string) *graph.Graph {
	tester.Helper()
	return parseFile(tester, "a.js", code)
}

func namedNodes(store *graph.Graph, kind schema.NodeKind, name string) []schema.NodeID {
	var found []schema.NodeID
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			found = append(found, id)
		}
	}
	return found
}

func one(tester testing.TB, store *graph.Graph, kind schema.NodeKind, name string) schema.NodeID {
	tester.Helper()
	found := namedNodes(store, kind, name)
	if len(found) != 1 {
		tester.Fatalf("%s %q: %d found", kind, name, len(found))
	}
	return found[0]
}

// children are the AST children of a node in order.
func children(store *graph.Graph, parent schema.NodeID) []schema.NodeID {
	var found []schema.NodeID
	cursor := store.Out(parent, schema.AST)
	for cursor.Next() {
		found = append(found, cursor.Node())
	}
	slices.SortStableFunc(found, func(left, right schema.NodeID) int {
		return int(store.Uint(left, schema.Order)) - int(store.Uint(right, schema.Order))
	})
	return found
}

func arguments(store *graph.Graph, call schema.NodeID) map[int32]schema.NodeID {
	result := map[int32]schema.NodeID{}
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		result[store.Int(cursor.Node(), schema.ArgumentIndex)] = cursor.Node()
	}
	return result
}

func target(store *graph.Graph, source schema.NodeID, kind schema.EdgeKind) schema.NodeID {
	cursor := store.Out(source, kind)
	if cursor.Next() {
		return cursor.Node()
	}
	return 0
}

// astParent finds the AST parent of a node by scanning, which is fine for tests.
func astParent(store *graph.Graph, child schema.NodeID) schema.NodeID {
	for id := schema.NodeID(1); id <= schema.NodeID(store.NodeCount()); id++ {
		cursor := store.Out(id, schema.AST)
		for cursor.Next() {
			if cursor.Node() == child {
				return id
			}
		}
	}
	return 0
}

func calls(store *graph.Graph, name string) []schema.NodeID {
	return namedNodes(store, schema.Call, name)
}

func nodeKinds(store *graph.Graph, ids []schema.NodeID) []string {
	var kinds []string
	for _, id := range ids {
		kinds = append(kinds, store.NodeKind(id).String())
	}
	return kinds
}

func codeOf(store *graph.Graph, id schema.NodeID) string { return store.String(id, schema.Code) }

func TestProgramMethodAndFunctionShapes(tester *testing.T) {
	store := parse(tester, `function foo(a, b) { return a + b; }
const arrow = (x) => x * 2;
const anonymous = function () {};
var named = function inner() {};
`)
	program := one(tester, store, schema.Method, ":program")
	if store.String(program, schema.FullName) != "a.js::program" {
		tester.Fatalf("program %q", store.String(program, schema.FullName))
	}
	if declaration := one(tester, store, schema.TypeDecl, ":program"); store.String(declaration, schema.FullName) != "a.js::program" {
		tester.Fatal("program type declaration")
	}
	if global := one(tester, store, schema.NamespaceBlock, "<global>"); store.String(global, schema.FullName) != "a.js:<global>" {
		tester.Fatalf("namespace %q", store.String(global, schema.FullName))
	}
	foo := one(tester, store, schema.Method, "foo")
	if store.String(foo, schema.FullName) != "a.js::program:foo" {
		tester.Fatalf("foo %q", store.String(foo, schema.FullName))
	}
	var parameters []string
	var indexes []int32
	for _, child := range children(store, foo) {
		if store.NodeKind(child) == schema.MethodParameterIn {
			parameters = append(parameters, store.String(child, schema.Name))
			indexes = append(indexes, store.Int(child, schema.Index))
			if target(store, child, schema.ParameterLink) == 0 {
				tester.Fatalf("parameter %q has no out-parameter", store.String(child, schema.Name))
			}
		}
	}
	if !reflect.DeepEqual(parameters, []string{"this", "a", "b"}) || !reflect.DeepEqual(indexes, []int32{0, 1, 2}) {
		tester.Fatalf("parameters %v %v", parameters, indexes)
	}
	// A function declaration is a local assigned its method reference.
	assignment := calls(store, "<operator>.assignment")
	var declared bool
	for _, call := range assignment {
		if codeOf(store, call) == "function foo = function foo(a, b) { return a + b; }" {
			declared = true
			if reference := arguments(store, call)[2]; store.NodeKind(reference) != schema.MethodRef ||
				store.String(reference, schema.MethodFullName) != "a.js::program:foo" {
				tester.Fatal("declaration does not assign the method reference")
			}
		}
	}
	if !declared {
		tester.Fatalf("no declaration assignment")
	}
	if len(namedNodes(store, schema.Local, "foo")) != 1 {
		tester.Fatal("function declaration local")
	}
	// Anonymous functions are <lambda>N, a named function expression keeps its name.
	one(tester, store, schema.Method, "<lambda>0")
	one(tester, store, schema.Method, "<lambda>1")
	inner := one(tester, store, schema.Method, "inner")
	if store.String(inner, schema.FullName) != "a.js::program:inner" {
		tester.Fatalf("inner %q", store.String(inner, schema.FullName))
	}
	// The arrow function with an expression body returns it.
	arrow := one(tester, store, schema.Method, "<lambda>0")
	var returns int
	first, end := store.NodeRange(schema.Return)
	for id := first; id < end; id++ {
		if target(store, id, schema.Contains) == 0 && store.String(id, schema.Code) == "x * 2" {
			returns++
		}
	}
	if returns != 1 || arrow == 0 {
		tester.Fatalf("arrow returns %d", returns)
	}
	// Every function has a TYPE_DECL with a binding to its method.
	if declaration := one(tester, store, schema.TypeDecl, "foo"); target(store, declaration, schema.Binds) == 0 {
		tester.Fatal("function type declaration has no binding")
	}
	modifiers := map[string]int{}
	first, end = store.NodeRange(schema.Modifier)
	for id := first; id < end; id++ {
		modifiers[store.String(id, schema.ModifierType)]++
	}
	if modifiers["MODULE"] != 1 || modifiers["VIRTUAL"] != 4 || modifiers["LAMBDA"] != 2 {
		tester.Fatalf("modifiers %v", modifiers)
	}
}

func TestNestedFunctionNames(tester *testing.T) {
	store := parse(tester, `function outer() { function inner() {} return () => inner; }
function outer2() {}
function dup() {}
function dup() {}
`)
	inner := one(tester, store, schema.Method, "inner")
	if store.String(inner, schema.FullName) != "a.js::program:outer:inner" {
		tester.Fatalf("inner %q", store.String(inner, schema.FullName))
	}
	closure := one(tester, store, schema.Method, "<lambda>0")
	if store.String(closure, schema.FullName) != "a.js::program:outer:<lambda>0" {
		tester.Fatalf("closure %q", store.String(closure, schema.FullName))
	}
	one(tester, store, schema.Method, "dup")
	if second := one(tester, store, schema.Method, "dup1"); store.String(second, schema.FullName) != "a.js::program:dup1" {
		tester.Fatalf("second dup %q", store.String(second, schema.FullName))
	}
}

func TestCallsReceiversAndArguments(tester *testing.T) {
	store := parse(tester, `foo(1, "two");
obj.method(a, b);
this.run(x);
a.b.c(d);
JSON.parse("1");
parseInt("7");
`)
	foo := calls(store, "foo")
	if len(foo) != 1 {
		tester.Fatalf("foo calls %d", len(foo))
	}
	if store.Byte(foo[0], schema.DispatchType) != schema.DynamicDispatch {
		tester.Fatal("foo is not dynamically dispatched")
	}
	if store.String(foo[0], schema.MethodFullName) != "<unknownFullName>" {
		tester.Fatalf("foo full name %q", store.String(foo[0], schema.MethodFullName))
	}
	args := arguments(store, foo[0])
	if store.String(args[0], schema.Name) != "this" || store.NodeKind(args[0]) != schema.Identifier ||
		store.NodeKind(args[1]) != schema.Literal || store.String(args[2], schema.Code) != `"two"` ||
		store.String(args[2], schema.TypeFullName) != "__ecma.String" {
		tester.Fatalf("foo arguments %v", args)
	}
	if receiver := target(store, foo[0], schema.Receiver); store.NodeKind(receiver) != schema.Identifier ||
		store.String(receiver, schema.Name) != "foo" {
		tester.Fatal("foo receiver")
	}

	method := calls(store, "method")
	if len(method) != 1 {
		tester.Fatal("obj.method call")
	}
	args = arguments(store, method[0])
	if store.String(args[0], schema.Name) != "obj" || store.String(args[1], schema.Name) != "a" || store.String(args[2], schema.Name) != "b" {
		tester.Fatalf("method arguments %v", args)
	}
	receiver := target(store, method[0], schema.Receiver)
	if store.String(receiver, schema.Name) != "<operator>.fieldAccess" || codeOf(store, receiver) != "obj.method" {
		tester.Fatalf("receiver %q", codeOf(store, receiver))
	}
	if store.Int(receiver, schema.ArgumentIndex) != -1 {
		tester.Fatal("the receiver has no argument index")
	}
	access := arguments(store, receiver)
	if store.NodeKind(access[2]) != schema.FieldIdentifier || store.String(access[2], schema.CanonicalName) != "method" {
		tester.Fatal("field access member")
	}

	run := calls(store, "run")
	if args = arguments(store, run[0]); store.String(args[0], schema.Name) != "this" {
		tester.Fatal("this.run base")
	}
	// a.b.c(d): the base object is a temporary assigned the object expression.
	chained := calls(store, "c")
	if len(chained) != 1 {
		tester.Fatal("a.b.c call")
	}
	base := arguments(store, chained[0])[0]
	if store.String(base, schema.Name) != "_tmp_0" {
		tester.Fatalf("chained base %q", store.String(base, schema.Name))
	}
	if receiver = target(store, chained[0], schema.Receiver); codeOf(store, receiver) != "(_tmp_0 = a.b).c" {
		tester.Fatalf("chained receiver %q", codeOf(store, receiver))
	}
	// Builtins are static calls named after their callee.
	if max := calls(store, "parse"); len(max) != 1 || store.Byte(max[0], schema.DispatchType) != schema.StaticDispatch ||
		store.String(max[0], schema.MethodFullName) != "JSON.parse" {
		tester.Fatal("JSON.parse is not a builtin static call")
	}
	if parseInt := calls(store, "parseInt"); len(parseInt) != 1 || store.String(parseInt[0], schema.MethodFullName) != "parseInt" ||
		len(arguments(store, parseInt[0])) != 1 {
		tester.Fatal("parseInt is not a builtin static call")
	}
}

func TestNewExpression(tester *testing.T) {
	store := parse(tester, `const f = new Foo(1, 2);`)
	constructor := calls(store, "<operator>.new")
	if len(constructor) != 1 {
		tester.Fatal("no <operator>.new call")
	}
	args := arguments(store, constructor[0])
	if store.String(args[0], schema.Name) != "_tmp_0" || store.NodeKind(args[1]) != schema.Literal || store.NodeKind(args[2]) != schema.Literal {
		tester.Fatalf("new arguments %v", args)
	}
	if receiver := target(store, constructor[0], schema.Receiver); store.String(receiver, schema.Name) != "Foo" {
		tester.Fatal("new receiver")
	}
	block := astParent(store, constructor[0])
	if store.NodeKind(block) != schema.Block {
		tester.Fatal("new is not lowered into a block")
	}
	if len(calls(store, "<operator>.alloc")) != 1 {
		tester.Fatal("no alloc")
	}
	kinds := nodeKinds(store, children(store, block))
	if !reflect.DeepEqual(kinds, []string{"LOCAL", "CALL", "CALL", "IDENTIFIER"}) {
		tester.Fatalf("new block %v", kinds)
	}
}

func TestOperatorNames(tester *testing.T) {
	cases := map[string]string{
		"a + b": "addition", "a - b": "subtraction", "a * b": "multiplication", "a / b": "division",
		"a % b": "modulo", "a ** b": "exponentiation", "a & b": "and", "a | b": "or", "a ^ b": "xor",
		"a << b": "shiftLeft", "a >> b": "arithmeticShiftRight", "a >>> b": "logicalShiftRight",
		"a == b": "equals", "a === b": "equals", "a != b": "notEquals", "a !== b": "notEquals",
		"a < b": "lessThan", "a > b": "greaterThan", "a <= b": "lessEqualsThan", "a >= b": "greaterEqualsThan",
		"a && b": "logicalAnd", "a || b": "logicalOr", "a ?? b": "logicalOr", "a in b": "in",
		"a instanceof b": "instanceOf", "a = b": "assignment", "a += b": "assignmentPlus",
		"a -= b": "assignmentMinus", "a *= b": "assignmentMultiplication", "a /= b": "assignmentDivision",
		"a %= b": "assignmentModulo", "a **= b": "assignmentExponentiation", "a &= b": "assignmentAnd",
		"a &&= b": "assignmentAnd", "a |= b": "assignmentOr", "a ||= b": "assignmentOr", "a ^= b": "assignmentXor",
		"a <<= b": "assignmentShiftLeft", "a >>= b": "assignmentArithmeticShiftRight",
		"a >>>= b": "assignmentLogicalShiftRight", "a ??= b": "notNullAssert",
		"a ? b : c": "conditional", "!a": "logicalNot", "-a": "minus", "+a": "plus", "~a": "bitNot",
		"typeof a": "instanceOf", "void a": "void", "delete a.b": "delete", "a++": "postIncrement",
		"++a": "preIncrement", "a--": "postIncrement", "--a": "preIncrement", "a.b": "fieldAccess",
		"a[b]": "indexAccess", "a?.b": "fieldAccess", "a?.[b]": "indexAccess", "await a": "await",
		"`x${a}y`": "formatString", "[...a]": "spread", "({...a})": "spread", "f(...a)": "spread",
		"a, b": "",
	}
	for source, operator := range cases {
		store := parse(tester, source+";")
		if operator == "" {
			continue
		}
		if len(calls(store, "<operator>."+operator)) == 0 {
			tester.Errorf("%q: no <operator>.%s call", source, operator)
		}
		if first, end := store.NodeRange(schema.Unknown); first != end {
			tester.Errorf("%q: unknown node", source)
		}
	}
}

func TestOperatorArguments(tester *testing.T) {
	store := parse(tester, `x = a + 1;`)
	assignment := calls(store, "<operator>.assignment")[0]
	if store.String(assignment, schema.MethodFullName) != "<operator>.assignment" || store.Byte(assignment, schema.DispatchType) != schema.StaticDispatch {
		tester.Fatal("operator call is not static with its own full name")
	}
	args := arguments(store, assignment)
	if store.String(args[1], schema.Name) != "x" || store.String(args[2], schema.Name) != "<operator>.addition" {
		tester.Fatalf("assignment arguments %v", args)
	}
	if codeOf(store, assignment) != "x = a + 1" {
		tester.Fatalf("code %q", codeOf(store, assignment))
	}
}

func TestVariableDeclarations(tester *testing.T) {
	store := parse(tester, `var a = 1, b;
let c = a;
const d = "s";
function f() { var e = 2; if (e) { let g = 3; } }
`)
	for _, name := range []string{"a", "b", "c", "d", "e", "g"} {
		if got := namedNodes(store, schema.Local, name); len(got) != 1 || store.String(got[0], schema.TypeFullName) != "ANY" {
			tester.Fatalf("local %s: %v", name, got)
		}
	}
	// A declaration with an initializer is a local and an assignment.
	var codes []string
	for _, call := range calls(store, "<operator>.assignment") {
		codes = append(codes, codeOf(store, call))
	}
	for _, expected := range []string{"var a = 1", "let c = a", `const d = "s"`, "var e = 2", "let g = 3"} {
		if !slices.Contains(codes, expected) {
			tester.Fatalf("assignments %q lack %q", codes, expected)
		}
	}
	// g is declared in the block of the if statement, not in the method block.
	g := one(tester, store, schema.Local, "g")
	if parent := astParent(store, g); store.NodeKind(parent) != schema.Block || store.String(parent, schema.Code) != "{ let g = 3; }" {
		tester.Fatal("g is not scoped to its block")
	}
	// a and b share a declaration: a block of both assignments is not created for b without initializer.
	if len(calls(store, "<operator>.assignment")) < 5 {
		tester.Fatal("missing assignments")
	}
}

func TestControlStructures(tester *testing.T) {
	store := parse(tester, `function f(xs) {
  if (a) { b(); } else if (c) { d(); } else { e(); }
  for (let i = 0; i < 3; i++) { g(i); }
  while (h()) { break; }
  do { continue; } while (k);
  switch (m) { case 1: n(); break; default: p(); }
  try { q(); } catch (err) { r(err); } finally { s(); }
  throw new Error("x");
  outer: for (;;) { break outer; }
  return 1;
}`)
	count := map[string]int{}
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		count[store.String(id, schema.ControlStructureType)]++
	}
	for kind, want := range map[string]int{"IF": 2, "ELSE": 2, "FOR": 2, "WHILE": 1, "DO": 1, "SWITCH": 1, "TRY": 1, "CATCH": 1,
		"FINALLY": 1, "THROW": 1, "BREAK": 3, "CONTINUE": 1} {
		if count[kind] != want {
			tester.Errorf("%s: %d, want %d (%v)", kind, count[kind], want, count)
		}
	}
	// The condition has a CONDITION edge and the for loop keeps its parts in order.
	first, end = store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		if store.String(id, schema.ControlStructureType) == "IF" {
			if condition := target(store, id, schema.Condition); store.NodeKind(condition) != schema.Identifier {
				tester.Fatalf("if condition is %s", store.NodeKind(condition))
			}
			break
		}
	}
	first, end = store.NodeRange(schema.Return)
	if first == end {
		tester.Fatal("no return")
	}
	// Cases are jump targets, a label is a jump target, break has a label argument.
	targets := map[string]int{}
	first, end = store.NodeRange(schema.JumpTarget)
	for id := first; id < end; id++ {
		targets[store.String(id, schema.Name)]++
	}
	if targets["case"] != 1 || targets["default"] != 1 || targets["outer"] != 1 {
		tester.Fatalf("jump targets %v", targets)
	}
	first, end = store.NodeRange(schema.JumpLabel)
	if end-first != 1 {
		tester.Fatalf("jump labels %d", end-first)
	}
}

func TestForInOfIsLoweredWithAnIterator(tester *testing.T) {
	store := parse(tester, `for (const x of items) { use(x); }
for (var key in object) { use(key); }
`)
	if got := len(calls(store, "<operator>.iterator")); got != 2 {
		tester.Fatalf("iterator calls %d", got)
	}
	if got := len(namedNodes(store, schema.Local, "_iterator_0")) + len(namedNodes(store, schema.Local, "_iterator_1")); got != 2 {
		tester.Fatalf("iterator locals %d", got)
	}
	var whiles int
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		if store.String(id, schema.ControlStructureType) == "WHILE" {
			whiles++
		}
	}
	if whiles != 2 {
		tester.Fatalf("while loops %d", whiles)
	}
	if got := len(calls(store, "next")); got != 2 {
		tester.Fatalf("next calls %d", got)
	}
	if len(namedNodes(store, schema.Local, "x")) != 1 || len(namedNodes(store, schema.Local, "key")) != 1 {
		tester.Fatal("loop variables are not locals")
	}
}

func TestClassShapes(tester *testing.T) {
	store := parse(tester, `class Base {}
class Child extends Base {
  field = 1;
  static count = 0;
  constructor(a) { super(a); this.a = a; }
  method(x) { return this.field + x; }
  static make() { return new Child(1); }
  get value() { return this.a; }
}
const Anon = class {};
`)
	child := one(tester, store, schema.TypeDecl, "Child")
	if store.String(child, schema.FullName) != "a.js::program:Child" {
		tester.Fatalf("child %q", store.String(child, schema.FullName))
	}
	one(tester, store, schema.TypeDecl, "Base")
	one(tester, store, schema.TypeDecl, "<anon-class>0")
	// The superclass is a TYPE_REF child of the class declaration.
	var bases []string
	for _, id := range children(store, child) {
		if store.NodeKind(id) == schema.TypeRef {
			bases = append(bases, store.String(id, schema.TypeFullName))
		}
	}
	if !reflect.DeepEqual(bases, []string{"Base"}) {
		tester.Fatalf("bases %v", bases)
	}
	// Constructor and methods are methods of the class, constructor is <init>.
	init := namedNodes(store, schema.Method, "<init>")
	if len(init) != 3 {
		tester.Fatalf("<init> methods %d", len(init))
	}
	method := one(tester, store, schema.Method, "method")
	if store.String(method, schema.FullName) != "a.js::program:Child:method" {
		tester.Fatalf("method %q", store.String(method, schema.FullName))
	}
	if store.String(one(tester, store, schema.Method, "make"), schema.FullName) != "a.js::program:Child:make" {
		tester.Fatal("static method name")
	}
	one(tester, store, schema.Method, "value")
	one(tester, store, schema.Method, "<clinit>")
	var members []string
	for _, id := range children(store, child) {
		if store.NodeKind(id) == schema.Member {
			members = append(members, store.String(id, schema.Name))
		}
	}
	for _, want := range []string{"field", "method", "value"} {
		if !slices.Contains(members, want) {
			tester.Fatalf("members %v lack %s", members, want)
		}
	}
	// Static members belong to the constructor function.
	var staticMembers []string
	for _, id := range namedNodes(store, schema.TypeDecl, "<init>") {
		if store.String(id, schema.FullName) == "a.js::program:Child:<init>" {
			for _, member := range children(store, id) {
				if store.NodeKind(member) == schema.Member {
					staticMembers = append(staticMembers, store.String(member, schema.Name))
				}
			}
		}
	}
	if !slices.Contains(staticMembers, "make") || !slices.Contains(staticMembers, "count") {
		tester.Fatalf("static members %v", staticMembers)
	}
	// The instance field initializer runs in the constructor: this.field = 1.
	var found bool
	for _, call := range calls(store, "<operator>.assignment") {
		if codeOf(store, call) == "field = 1" {
			args := arguments(store, call)
			found = store.String(args[1], schema.Name) == "<operator>.fieldAccess"
		}
	}
	if !found {
		tester.Fatal("field initializer is not an assignment to this.field")
	}
	// The class declaration assigns a type reference to a local of the same name.
	first, end := store.NodeRange(schema.TypeRef)
	if end-first != 4 {
		tester.Fatalf("type references %d", end-first)
	}
}

func TestUnknownConstructsKeepTheirParserType(tester *testing.T) {
	store := parse(tester, `import fs, { readFile as rf } from "fs";
export const value = 1;
export default function main() {}
export * from "other";
const element = <div className="a">{value}</div>;
label: with (obj) { x; }
`)
	counts := map[string]int{}
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		kind := store.String(id, schema.ParserTypeName)
		if kind == "" {
			tester.Fatalf("unknown node without parser type: %q", store.String(id, schema.Code))
		}
		counts[kind]++
	}
	if counts["import_statement"] != 2 || counts["export_statement"] != 3 {
		tester.Fatalf("unknown constructs %v", counts)
	}
	// The declaration of an export is still lowered, and imports bind locals.
	one(tester, store, schema.Method, "main")
	if len(namedNodes(store, schema.Local, "value")) != 1 || len(namedNodes(store, schema.Local, "fs")) != 1 ||
		len(namedNodes(store, schema.Local, "rf")) != 1 {
		tester.Fatal("locals of exports and imports")
	}
	var module string
	first, end = store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) == "import_statement" {
			module = store.String(id, schema.FullName)
		}
	}
	if module != "fs" {
		tester.Fatalf("import module %q", module)
	}
}

func TestDestructuringTemplatesAndSpread(tester *testing.T) {
	store := parse(tester, "const { a, b: c = 2, ...rest } = obj;\nconst [x, , y] = list;\nfunction f({ p }, [q], r = 1, ...more) { return `${p}-${q}`; }\n")
	for _, name := range []string{"a", "c", "rest", "x", "y"} {
		if len(namedNodes(store, schema.Local, name)) != 1 {
			tester.Errorf("local %s", name)
		}
	}
	var assignments []string
	for _, call := range calls(store, "<operator>.assignment") {
		assignments = append(assignments, codeOf(store, call))
	}
	for _, want := range []string{"_tmp_0 = obj", "a = _tmp_0.a", "x = _tmp_1[0]", "y = _tmp_1[2]"} {
		if !slices.Contains(assignments, want) {
			tester.Errorf("assignments %q lack %q", assignments, want)
		}
	}
	f := one(tester, store, schema.Method, "f")
	var parameters []string
	for _, child := range children(store, f) {
		if store.NodeKind(child) == schema.MethodParameterIn {
			parameters = append(parameters, store.String(child, schema.Name))
			if store.String(child, schema.Name) == "more" && store.Byte(child, schema.IsVariadic) != 1 {
				tester.Error("rest parameter is not variadic")
			}
		}
	}
	if !reflect.DeepEqual(parameters, []string{"this", "param1_0", "param2_0", "r", "more"}) {
		tester.Errorf("parameters %v", parameters)
	}
	format := calls(store, "<operator>.formatString")
	if len(format) != 1 {
		tester.Fatal("template literal")
	}
	args := arguments(store, format[0])
	if len(args) != 5 || store.String(args[1], schema.TypeFullName) != "__ecma.String" || store.String(args[2], schema.Name) != "p" {
		tester.Fatalf("template arguments %v", args)
	}
}

func TestArrayAndObjectLiterals(tester *testing.T) {
	store := parse(tester, `const a = [1, 2];
const o = { k: 1, m() {}, ["c"]: 2, s };
const e = [];
`)
	if len(calls(store, "__ecma.Array.factory")) != 2 {
		tester.Fatal("array literals are not Array.factory calls")
	}
	if len(calls(store, "push")) != 2 {
		tester.Fatalf("push calls %d", len(calls(store, "push")))
	}
	var accesses []string
	for _, call := range calls(store, "<operator>.assignment") {
		accesses = append(accesses, codeOf(store, call))
	}
	for _, want := range []string{"_tmp_1.k = 1", "_tmp_1.s = s"} {
		if !slices.Contains(accesses, want) {
			tester.Errorf("assignments %q lack %q", accesses, want)
		}
	}
	if len(calls(store, "<operator>.indexAccess")) != 1 {
		tester.Error("computed property is not an index access")
	}
	one(tester, store, schema.Method, "m")
}

func TestTaggedTemplateAwaitYieldAndOptionalCall(tester *testing.T) {
	store := parse(tester, "async function f() { const r = await g(); }\nfunction* h() { yield 1; }\ntag`a${b}c`;\nobj?.run(1);\n")
	if len(calls(store, "<operator>.await")) != 1 {
		tester.Fatal("await")
	}
	if len(calls(store, "tag")) != 1 || len(calls(store, "run")) != 1 {
		tester.Fatal("tagged template or optional call")
	}
	tagged := calls(store, "tag")[0]
	if args := arguments(store, tagged); len(args) != 3 {
		tester.Fatalf("tagged template arguments %v", args)
	}
	first, end := store.NodeRange(schema.Return)
	var yields int
	for id := first; id < end; id++ {
		if strings.HasPrefix(store.String(id, schema.Code), "yield") {
			yields++
		}
	}
	if yields != 1 {
		tester.Fatalf("yield %d", yields)
	}
}

func TestSyntaxErrorsAreKeptNotDropped(tester *testing.T) {
	store := parse(tester, "function good() { return 1; }\nfunction ( { \nvar x = ;\n")
	one(tester, store, schema.Method, "good")
	var errors int
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) == "ERROR" {
			errors++
		}
	}
	if errors == 0 {
		tester.Fatal("syntax error was dropped")
	}
}

func TestExtensionsAndDeterminism(tester *testing.T) {
	dir := tester.TempDir()
	for name, code := range map[string]string{"a.js": "x();", "b.jsx": "y();", "c.mjs": "z();", "d.cjs": "w();", "e.ts": "u();", "f.txt": "v();"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	first, report, err := Parse(context.Background(), dir, Options{Workers: 4})
	if err != nil {
		tester.Fatal(err)
	}
	if len(report.Files) != 5 {
		tester.Fatalf("files %v", report.Files)
	}
	second, _, err := Parse(context.Background(), dir, Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	if first.NodeCount() != second.NodeCount() || first.EdgeCount() != second.EdgeCount() {
		tester.Fatalf("not deterministic: %d/%d vs %d/%d", first.NodeCount(), first.EdgeCount(), second.NodeCount(), second.EdgeCount())
	}
	for _, name := range []string{"x", "y", "z", "w", "u"} {
		if len(calls(first, name)) != 1 {
			tester.Fatalf("call %s", name)
		}
	}
}

func TestDeepNestingFailsCleanly(tester *testing.T) {
	code := strings.Repeat("(", 700) + "1" + strings.Repeat(")", 700) + ";"
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "deep.js"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	if _, _, err := Parse(context.Background(), dir, Options{}); err == nil {
		tester.Log("deep nesting accepted")
	}
}

func FuzzParse(fuzz *testing.F) {
	for _, seed := range []string{
		"function f(a, b = 1, ...r) { return a + b; }",
		"class A extends B { #p = 1; static s; constructor() { super(); } get x() { return 1; } }",
		"const { a, b: [c] = [], ...d } = e; for (const [k, v] of m) { if (k) break; else continue; }",
		"try { x?.y?.[z]?.(w); } catch ({ message }) { throw new Error(`${message}`); } finally { }",
		"label: switch (a) { case 1: case 2: b(); default: c(); }",
		"import a, * as b from 'c'; export { a as d }; export default class {}",
		"const e = <A b={c} {...d}>text {f}</A>; async function* g() { yield* await h; }",
		"function (", "}{", "a ? b : c ? d : e", "`${`${`${a}`}`}`", "x = y => z => w;",
	} {
		fuzz.Add(seed)
	}
	fuzz.Fuzz(func(tester *testing.T, code string) {
		if len(code) > 8192 {
			return
		}
		dir := tester.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "fuzz.js"), []byte(code), 0600); err != nil {
			tester.Fatal(err)
		}
		store, _, err := Parse(context.Background(), dir, Options{})
		if err != nil {
			return
		}
		defer store.Close()
		if store.NodeCount() == 0 {
			tester.Fatal("empty graph")
		}
	})
}

// coverage has one of nearly every ES2022 construct; none may be an unknown construct
// except imports, exports and JSX, which are kept as UNKNOWN on purpose.
const coverage = `
'use strict';
import def, * as ns from "mod";
import { a as b, c } from 'mod2';
import "side-effect";
export { b as d, c };
export * from "other";
export * as star from "other";
export default function () {}
export const exported = 1, again = 2;
export class Exported {}
var v1 = 1, v2;
let l1 = [1, , 3, ...rest];
const o1 = { a, b: 2, [c]: 3, 'q': 4, 5: 6, get g() { return 1; }, set g(x) {}, async am() {}, *gen() {}, ...spread, f: function () {}, h: () => 1 };
function* gen1(a = 1, { b, c: [d] }, [e, ...f], ...g) { yield a; yield* gen1(); const x = yield; }
async function af() { await Promise.all([1]); for await (const x of y) { } }
const arrow1 = async (a) => a, arrow2 = a => ({ a }), arrow3 = ({ a }, [b]) => a + b;
class K extends mixin(Base) {
  #priv = 1; static sf = 2; static #sp = 3; pub; [computed] = 4;
  static { K.init = 1; }
  constructor(x) { super(x); this.x = x; new.target; }
  get acc() { return this.#priv; }
  set acc(v) { this.#priv = v; }
  static sm() { return super.sm(); }
  #pm() { return #priv in this; }
  async *ag() {}
  ['computed' + 1]() {}
  'quoted'() {}
}
label1: for (var i = 0, j = 1; i < 2; i++, j--) { if (i) continue label1; else break label1; }
for (;;) { break; }
for (x in obj) ;
for (const [k, v] of Object.entries(obj)) {}
for (var p of items) {}
do x++; while (x < 3)
while (a) b();
switch (a) { case 1: case 2: b(); break; default: c() }
try { t() } catch { u() }
try { t() } catch ({ message }) { u(message) } finally { w() }
if (a) b(); else if (c) d(); else e();
with (obj) { prop; }
a = b ? c : d ? e : f;
a ??= b; a ||= c; a &&= d; a **= 2; a >>>= 1;
x = a?.b?.[c]?.(d);
x = typeof a === 'undefined', void 0, delete a.b;
x = a ** b ** c;
x = /re[g]ex/gi.test(s) + 10n;
x = new Foo, new Foo(1), new (getClass())(), new a.b.C();
x = (1, 2, 3);
x = ` + "`outer ${`inner ${deep} text`} end`" + `;
x = tag` + "`a${1}b`" + `;
x = import("dynamic");
x = import.meta.url;
x = (function () { return 1; })();
x = (() => 2)();
x = ((a, b) => a)(1, 2);
[a, b] = [b, a];
({ a, b: { c } } = obj);
const { aa = 1, bb: { cc } = {}, ...rr } = obj;
const [aa1 = 1, [bb1], ...rr1] = arr;
a.b.c.d(e).f(g)(h);
f(...args, last);
(a, b);
;
debugger;
throw new Error("x");
`

func TestEveryConstructIsLowered(tester *testing.T) {
	store := parse(tester, coverage)
	counts := map[string]int{}
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		counts[store.String(id, schema.ParserTypeName)]++
	}
	for kind := range counts {
		if kind != "import_statement" && kind != "export_statement" {
			tester.Errorf("unknown construct %q: %d (%v)", kind, counts[kind], counts)
		}
	}
	if counts["import_statement"] != 5 || counts["export_statement"] != 6 {
		tester.Errorf("imports and exports %v", counts)
	}
	for _, name := range []string{"K", "Exported", "gen1", "af"} {
		if len(namedNodes(store, schema.TypeDecl, name)) != 1 {
			tester.Errorf("type declaration %s", name)
		}
	}
	// get and set acc are two methods of the class with distinct full names.
	if len(namedNodes(store, schema.Method, "acc")) != 1 || len(namedNodes(store, schema.Method, "acc1")) != 1 {
		tester.Errorf("accessor methods")
	}
	if len(namedNodes(store, schema.Method, "<clinit>")) != 1 {
		tester.Errorf("static initializer")
	}
}

func TestStagingBudgetKeepsDenseFilesWithinTheirAllowance(tester *testing.T) {
	// A table of array literals is the densest thing jssrc2cpg's shapes produce.
	var code strings.Builder
	for i := 0; i < 400; i++ {
		code.WriteString("check(1, [1, 2, 3]);\n")
	}
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dense.js"), []byte(code.String()), 0600); err != nil {
		tester.Fatal(err)
	}
	store, _, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatalf("a dense file must not fail the run: %v", err)
	}
	var marked bool
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		marked = marked || store.String(id, schema.ParserTypeName) == "staging_budget"
	}
	if !marked {
		tester.Fatal("the coarse part of a dense file is not marked")
	}
}

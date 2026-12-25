//go:build cgo

package java

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func parse(tester testing.TB, code string) *graph.Graph {
	tester.Helper()
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Sample.java"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	store, _, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	return store
}

func named(store *graph.Graph, kind schema.NodeKind, name string) []schema.NodeID {
	var found []schema.NodeID
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			found = append(found, id)
		}
	}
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

func one(tester *testing.T, store *graph.Graph, kind schema.NodeKind, name string) schema.NodeID {
	tester.Helper()
	found := named(store, kind, name)
	if len(found) != 1 {
		tester.Fatalf("%s %q: %d nodes", kind, name, len(found))
	}
	return found[0]
}

func parameters(store *graph.Graph, method schema.NodeID) (names, types []string) {
	cursor := store.Out(method, schema.AST)
	byIndex := map[int32]schema.NodeID{}
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == schema.MethodParameterIn {
			byIndex[store.Int(cursor.Node(), schema.Index)] = cursor.Node()
		}
	}
	for index := int32(0); index < int32(len(byIndex))+1; index++ {
		if id, ok := byIndex[index]; ok {
			names = append(names, store.String(id, schema.Name))
			types = append(types, store.String(id, schema.TypeFullName))
		}
	}
	return names, types
}

const sample = `package a.b;

import java.util.List;
import static java.lang.Math.*;

public class Foo extends Base implements Runnable {
    private int x;
    static final String NAME = "foo";
    String s = "a";

    public Foo(int x) { this.x = x; }

    public void m(String a, int[] b, List<String> c) {
        int n = b.length;
        n = n + x;
    }

    static int sm() { return 1; }
    public void run() { m("a", null, null); }
}
`

func TestPackageTypeMembersAndMethods(tester *testing.T) {
	store := parse(tester, sample)
	block := one(tester, store, schema.NamespaceBlock, "a.b")
	if store.String(block, schema.FullName) != "Sample.java:a.b" {
		tester.Fatalf("namespace full name %q", store.String(block, schema.FullName))
	}
	decl := one(tester, store, schema.TypeDecl, "Foo")
	if store.String(decl, schema.FullName) != "a.b.Foo" {
		tester.Fatalf("type full name %q", store.String(decl, schema.FullName))
	}
	for _, name := range []string{"x", "NAME", "s"} {
		one(tester, store, schema.Member, name)
	}
	if store.String(one(tester, store, schema.Member, "x"), schema.TypeFullName) != "int" {
		tester.Fatal("member type")
	}
	method := one(tester, store, schema.Method, "m")
	if got := store.String(method, schema.FullName); got != "a.b.Foo.m:void(java.lang.String,int[],java.util.List)" {
		tester.Fatalf("method full name %q", got)
	}
	names, types := parameters(store, method)
	if strings.Join(names, ",") != "this,a,b,c" || types[0] != "a.b.Foo" || types[2] != "int[]" {
		tester.Fatalf("parameters %v %v", names, types)
	}
	static := one(tester, store, schema.Method, "sm")
	if got := store.String(static, schema.FullName); got != "a.b.Foo.sm:int()" {
		tester.Fatalf("static method %q", got)
	}
	if names, _ := parameters(store, static); len(names) != 0 {
		tester.Fatalf("static method has parameters %v", names)
	}
	init := one(tester, store, schema.Method, "<init>")
	if got := store.String(init, schema.FullName); got != "a.b.Foo.<init>:void(int)" {
		tester.Fatalf("constructor %q", got)
	}
	// Both field initializers run in the constructor, and the static one in <clinit>.
	if len(named(store, schema.Method, "<clinit>")) != 1 {
		tester.Fatal("static initializer method missing")
	}
	if got := store.String(one(tester, store, schema.Local, "n"), schema.TypeFullName); got != "int" {
		tester.Fatalf("local type %q", got)
	}
	// Every method has output parameters linked to its inputs.
	first, end := store.NodeRange(schema.MethodParameterIn)
	for id := first; id < end; id++ {
		if cursor := store.Out(id, schema.ParameterLink); !cursor.Next() {
			tester.Fatalf("parameter %q has no output parameter", store.String(id, schema.Name))
		}
	}
}

func TestImportsAreUnknownNodesTagged(tester *testing.T) {
	store := parse(tester, sample)
	imports := 0
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) == "import_declaration" {
			imports++
			if store.String(id, schema.FullName) == "" {
				tester.Fatal("import without a name")
			}
		}
	}
	if imports != 2 {
		tester.Fatalf("imports %d", imports)
	}
}

func TestCallsHaveReceiverAndArguments(tester *testing.T) {
	store := parse(tester, `package p;
class C {
    int f(int a) { return a; }
    void g(Object o, C c) {
        o.toString();
        c.f(1);
        f(2);
        System.out.println("x", c.f(3));
        C.h(1, 2);
    }
    static void h(int a, int b) {}
}
`)
	toString := one(tester, store, schema.Call, "toString")
	args := arguments(store, toString)
	if len(args) != 1 || store.String(args[0], schema.Name) != "o" {
		tester.Fatalf("toString arguments %v", args)
	}
	if cursor := store.Out(toString, schema.Receiver); !cursor.Next() || cursor.Node() != args[0] {
		tester.Fatal("no RECEIVER edge to argument 0")
	}
	// c.f(1) resolves by name and arity to the method declared in this file.
	var resolved, implicit int
	first, end := store.NodeRange(schema.Call)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) != "f" {
			continue
		}
		if store.String(id, schema.MethodFullName) != "p.C.f:int(int)" {
			tester.Fatalf("f call full name %q", store.String(id, schema.MethodFullName))
		}
		resolved++
		if a := arguments(store, id); len(a) == 2 && store.String(a[0], schema.Name) == "this" && store.String(a[1], schema.Code) == "2" {
			implicit++
		}
	}
	if resolved < 2 || implicit != 1 {
		tester.Fatalf("resolved %d, implicit-this %d", resolved, implicit)
	}
	println := one(tester, store, schema.Call, "println")
	if got := store.String(println, schema.MethodFullName); got != "<unresolvedNamespace>.println:<unresolvedSignature>(2)" {
		tester.Fatalf("println %q", got)
	}
	args = arguments(store, println)
	if len(args) != 3 || store.String(args[0], schema.Name) != "<operator>.fieldAccess" || store.String(args[1], schema.Code) != `"x"` {
		tester.Fatalf("println arguments %v", args)
	}
	static := named(store, schema.Call, "h")
	if len(static) != 1 || store.String(static[0], schema.MethodFullName) != "p.C.h:void(int,int)" {
		tester.Fatalf("static call %v", static)
	}
	if store.Byte(static[0], schema.DispatchType) != schema.StaticDispatch {
		tester.Fatal("static call is not static dispatch")
	}
}

func TestOperatorsFollowJavasrc2cpgNames(tester *testing.T) {
	store := parse(tester, `class C {
    int[] a; int f; String s;
    int g(int i, Object o, long l) {
        int x = a[i] + this.f * 2 - 1 / i % 3;
        x += i; x <<= 1; x >>>= 1; x = x >> 1 >>> 2;
        x = (int) l;
        x = i > 0 && i < 3 || i == 4 ? -x : ~x;
        boolean b = o instanceof String;
        if (!b) x++;
        --x;
        int[] arr = new int[5];
        int[] init = {1, 2};
        s = "a" + i;
        Class<?> k = String.class;
        return a.length + (x & 1 | 2 ^ 3);
    }
}
`)
	for _, name := range []string{"indexAccess", "addition", "fieldAccess", "multiplication", "subtraction", "division", "modulo",
		"assignment", "assignmentPlus", "assignmentShiftLeft", "assignmentLogicalShiftRight", "arithmeticShiftRight",
		"logicalShiftRight", "cast", "greaterThan", "lessThan", "logicalAnd", "logicalOr", "equals", "conditional", "minus",
		"not", "instanceOf", "logicalNot", "postIncrement", "preDecrement", "alloc", "arrayInitializer", "sizeOf", "and", "or", "xor"} {
		if len(named(store, schema.Call, "<operator>."+name)) == 0 {
			tester.Errorf("no call <operator>.%s", name)
		}
	}
	// "int[] arr = new int[5]" assigns an alloc call whose argument is the dimension.
	alloc := named(store, schema.Call, "<operator>.alloc")[0]
	if args := arguments(store, alloc); len(args) != 1 || store.String(args[1], schema.Code) != "5" {
		tester.Fatalf("alloc arguments %v", args)
	}
	for _, id := range named(store, schema.Call, "<operator>.fieldAccess") {
		args := arguments(store, id)
		if len(args) != 2 || store.NodeKind(args[2]) != schema.FieldIdentifier {
			tester.Fatalf("field access arguments %v", args)
		}
	}
}

func TestControlStructures(tester *testing.T) {
	store := parse(tester, `class C {
    int f(int n) throws Exception {
        int s = 0;
        for (int i = 0; i < n; i++) { if (i == 3) continue; s += i; }
        while (s > 10) s--;
        do { s++; } while (s < 5);
        switch (n) { case 1: s = 1; break; default: s = 2; }
        if (s > 0) { s = 1; } else if (n > 0) { s = 2; } else { s = 3; }
        try { s = 1; } catch (RuntimeException | Error e) { throw e; } finally { s = 0; }
        outer: while (true) { break outer; }
        return s;
    }
}
`)
	counts := map[string]int{}
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		counts[store.String(id, schema.ControlStructureType)]++
	}
	want := map[string]int{"FOR": 1, "WHILE": 2, "DO": 1, "SWITCH": 1, "IF": 3, "ELSE": 2, "CONTINUE": 1, "BREAK": 2, "TRY": 1,
		"CATCH": 1, "FINALLY": 1, "THROW": 1}
	for kind, count := range want {
		if counts[kind] != count {
			tester.Errorf("%s: %d want %d (all %v)", kind, counts[kind], count, counts)
		}
	}
	conditions := 0
	for id := first; id < end; id++ {
		if cursor := store.Out(id, schema.Condition); cursor.Next() {
			conditions++
		}
	}
	if conditions != 8 { // for, two whiles, do, switch, three ifs
		tester.Errorf("condition edges %d", conditions)
	}
	if len(named(store, schema.JumpTarget, "case")) != 1 || len(named(store, schema.JumpTarget, "default")) != 1 ||
		len(named(store, schema.JumpTarget, "outer")) != 1 {
		tester.Error("switch labels or statement label are not JUMP_TARGET nodes")
	}
	if returns := store.NodeCount(); returns == 0 {
		tester.Fatal("empty graph")
	}
	if first, end := store.NodeRange(schema.Return); end-first != 1 {
		tester.Errorf("returns %d", end-first)
	}
}

func TestEnhancedForLowersLikeJavasrc2cpg(tester *testing.T) {
	store := parse(tester, `import java.util.List;
class C {
    void f(int[] arr, List<String> list) {
        for (int v : arr) { use(v); }
        for (String s : list) { use(s); }
    }
    void use(Object o) {}
}
`)
	if len(named(store, schema.Local, "$idx0")) != 1 {
		tester.Fatal("array loop has no $idx0 local")
	}
	if len(named(store, schema.Call, "<operator>.indexAccess")) != 1 || len(named(store, schema.Call, "<operator>.sizeOf")) != 1 {
		tester.Fatal("array loop needs indexAccess and the length as sizeOf")
	}
	iterator := one(tester, store, schema.Call, "iterator")
	if got := store.String(iterator, schema.MethodFullName); got != "java.util.List.iterator:java.util.Iterator()" {
		tester.Fatalf("iterator call %q", got)
	}
	if got := store.String(one(tester, store, schema.Call, "hasNext"), schema.MethodFullName); got != "java.util.Iterator.hasNext:boolean()" {
		tester.Fatalf("hasNext %q", got)
	}
	if got := store.String(one(tester, store, schema.Call, "next"), schema.MethodFullName); got != "java.util.Iterator.next:java.lang.Object()" {
		tester.Fatalf("next %q", got)
	}
	if len(named(store, schema.Local, "$iterLocal0")) != 1 {
		tester.Fatal("iterator local missing")
	}
	fors := 0
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		if store.String(id, schema.ControlStructureType) == "FOR" {
			fors++
		}
	}
	if fors != 2 {
		tester.Fatalf("FOR loops %d", fors)
	}
}

func TestLambdaObjectCreationAndAnonymousClass(tester *testing.T) {
	store := parse(tester, `package p;
class C {
    Runnable r = () -> System.out.println("hi");
    void f() {
        java.util.function.Function<Integer, Integer> g = (x) -> { return x + 1; };
        C c = new C();
        Object o = new Object() { public String toString() { return "a"; } };
        Runnable q = this::f;
    }
}
`)
	lambda := one(tester, store, schema.Method, "<lambda>0")
	if got := store.String(lambda, schema.FullName); !strings.HasPrefix(got, "p.C.<lambda>0:") {
		tester.Fatalf("lambda full name %q", got)
	}
	refs, end := store.NodeRange(schema.MethodRef)
	if end-refs < 2 {
		tester.Fatalf("method refs %d", end-refs)
	}
	if store.String(refs, schema.MethodFullName) == "" {
		tester.Fatal("method ref without a target")
	}
	// "C c = new C()" is alloc + <init> on c.
	init := named(store, schema.Call, "<init>")
	if len(init) == 0 {
		tester.Fatal("no constructor call")
	}
	if got := store.String(init[0], schema.MethodFullName); got != "p.C.<init>:void()" {
		tester.Fatalf("init call %q", got)
	}
	if args := arguments(store, init[0]); len(args) != 1 || store.String(args[0], schema.Name) != "c" {
		tester.Fatalf("init receiver %v", args)
	}
	anonymous := named(store, schema.TypeDecl, "Object$0")
	if len(anonymous) != 1 {
		tester.Fatalf("anonymous class %v", anonymous)
	}
	if len(named(store, schema.Method, "toString")) != 1 {
		tester.Fatal("anonymous class method missing")
	}
}

func TestEnumRecordInterface(tester *testing.T) {
	store := parse(tester, `package p;
enum Color { RED, GREEN(1); Color() {} Color(int v) {} }
record Point(int x, int y) { int sum() { return x + y; } }
interface Shape { double area(); default int sides() { return 0; } }
`)
	if one(tester, store, schema.TypeDecl, "Color") == 0 || len(named(store, schema.Member, "RED")) != 1 || len(named(store, schema.Member, "GREEN")) != 1 {
		tester.Fatal("enum constants are not members")
	}
	if len(named(store, schema.Member, "x")) != 1 || len(named(store, schema.Method, "x")) != 1 || len(named(store, schema.Method, "y")) != 1 {
		tester.Fatal("record components need members and accessors")
	}
	area := one(tester, store, schema.Method, "area")
	if got := store.String(area, schema.FullName); got != "p.Shape.area:double()" {
		tester.Fatalf("interface method %q", got)
	}
	names, _ := parameters(store, area)
	if len(names) != 1 || names[0] != "this" {
		tester.Fatalf("interface method parameters %v", names)
	}
}

func TestSyntaxErrorsKeepTheRestOfTheFile(tester *testing.T) {
	store := parse(tester, "class A { int ok() { return 1; } int bad( { return ; } int after() { return 2; } }\n")
	if len(named(store, schema.Method, "ok")) != 1 {
		tester.Fatal("method before the error was lost")
	}
	errors := 0
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if kind := store.String(id, schema.ParserTypeName); kind == "ERROR" || kind == "MISSING" {
			errors++
		}
	}
	if errors == 0 {
		tester.Fatal("the region that did not parse is not kept as an unknown construct")
	}
}

func TestUnsupportedConstructsAreKept(tester *testing.T) {
	store := parse(tester, `class C {
    int f(int v) {
        return switch (v) { case 1 -> { yield 2; } default -> 3; };
    }
}
`)
	kept := false
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) == "yield_statement" {
			kept = true
		}
	}
	if !kept {
		tester.Fatal("yield statement dropped")
	}
	if len(named(store, schema.JumpTarget, "case")) != 1 {
		tester.Fatal("switch expression rules not lowered")
	}
}

func TestDeterminism(tester *testing.T) {
	first, second := parse(tester, sample), parse(tester, sample)
	if first.NodeCount() != second.NodeCount() {
		tester.Fatal("node counts differ between runs")
	}
}

func TestInitializerCap(tester *testing.T) {
	var code strings.Builder
	code.WriteString("class C { int[] a = {")
	for i := 0; i < 1100; i++ {
		code.WriteString("1,")
	}
	code.WriteString("}; }")
	store := parse(tester, code.String())
	if len(named(store, schema.Call, "<operator>.arrayInitializer")) != 1 {
		tester.Fatal("initializer missing")
	}
	first, end := store.NodeRange(schema.Literal)
	placeholder := false
	for id := first; id < end; id++ {
		if store.String(id, schema.Code) == "<too-many-initializers>" {
			placeholder = true
		}
	}
	if end-first > 1002 || !placeholder {
		tester.Fatalf("literals %d, placeholder %v", end-first, placeholder)
	}
}

// checkInvariants verifies what every graph of this frontend must satisfy.
func checkInvariants(tester *testing.T, store *graph.Graph) {
	tester.Helper()
	hasParent := map[schema.NodeID]bool{}
	for id := schema.NodeID(1); id <= schema.NodeID(store.NodeCount()); id++ {
		cursor := store.Out(id, schema.AST)
		for cursor.Next() {
			hasParent[cursor.Node()] = true
		}
	}
	for id := schema.NodeID(1); id <= schema.NodeID(store.NodeCount()); id++ {
		kind := store.NodeKind(id)
		switch kind {
		case schema.MetaData, schema.File, schema.NamespaceBlock:
			continue
		}
		if !hasParent[id] {
			tester.Errorf("%s %q has no AST parent", kind, store.String(id, schema.Code))
		}
		switch kind {
		case schema.Call:
			if store.String(id, schema.Name) == "" || store.String(id, schema.MethodFullName) == "" {
				tester.Errorf("call %q lacks a name or full name", store.String(id, schema.Code))
			}
			seen := map[int32]bool{}
			cursor := store.Out(id, schema.Argument)
			for cursor.Next() {
				index := store.Int(cursor.Node(), schema.ArgumentIndex)
				if seen[index] {
					tester.Errorf("call %q has two arguments with index %d", store.String(id, schema.Code), index)
				}
				seen[index] = true
			}
		case schema.Method:
			if !strings.Contains(store.String(id, schema.FullName), ":") || store.String(id, schema.Signature) == "" {
				tester.Errorf("method %q has full name %q", store.String(id, schema.Name), store.String(id, schema.FullName))
			}
		case schema.Identifier, schema.Local, schema.Literal:
			if store.String(id, schema.TypeFullName) == "" {
				tester.Errorf("%s %q has no type", kind, store.String(id, schema.Code))
			}
		case schema.TypeDecl:
			if store.String(id, schema.FullName) == "" {
				tester.Errorf("type %q has no full name", store.String(id, schema.Name))
			}
		}
	}
}

func TestModernJavaHasOnlyKnownUnknowns(tester *testing.T) {
	code, err := os.ReadFile("testdata/Stress.java")
	if err != nil {
		tester.Fatal(err)
	}
	store := parse(tester, string(code))
	checkInvariants(tester, parse(tester, sample))
	checkInvariants(tester, store)
	unknown := map[string]int{}
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		unknown[store.String(id, schema.ParserTypeName)]++
	}
	// yield has no javasrc2cpg lowering either; the imports are UNKNOWN by design.
	if unknown["import_declaration"] != 3 || unknown["yield_statement"] != 1 || len(unknown) != 2 {
		tester.Errorf("unknown constructs %v", unknown)
	}
	for _, name := range []string{"<lambda>0", "<lambda>1", "<lambda>2"} {
		one(tester, store, schema.Method, name)
	}
	if got := len(named(store, schema.TypeDecl, "Object$0")) + len(named(store, schema.TypeDecl, "Iterator$0")); got != 1 {
		tester.Errorf("anonymous iterator class: %d", got)
	}
	if len(named(store, schema.Method, "<clinit>")) != 2 { // Stress and Level
		tester.Errorf("<clinit> methods %d", len(named(store, schema.Method, "<clinit>")))
	}
	if first, end := store.NodeRange(schema.ControlStructure); end == first {
		tester.Fatal("no control structures")
	}
	matches := 0
	first, end = store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		if store.String(id, schema.ControlStructureType) == "MATCH" {
			matches++
		}
	}
	if matches != 1 {
		tester.Errorf("MATCH %d", matches)
	}
}

func TestDeepNestingIsKeptNotFatal(tester *testing.T) {
	store := parse(tester, "class C { int f(int a) { return a"+strings.Repeat(" + a", 3000)+"; } }\n")
	depth := 0
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) != "" {
			depth++
		}
	}
	if depth == 0 || len(named(store, schema.Method, "f")) != 1 {
		tester.Fatalf("deep expression: %d unknown nodes", depth)
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		sample,
		"class A { void f() { for (int i : xs) { try { g(); } catch (E e) {} finally {} } } }\n",
		"enum E { A, B(1) { void m() {} }; E() {} E(int x) {} }\n",
		"record R(int a) { R { if (a < 0) throw new X(); } }\n",
		"interface I { int f(); default void g() { Runnable r = () -> {}; } }\n",
		"class A { Object o = new Object() { int x; }; int[][] m = new int[2][3]; Object f(Object o) { return o instanceof String s ? s : switch (1) { case 1 -> 2; default -> 3; }; } }\n",
		"import a.B;\n@B(x = {@B, @a.B(1), \"s\", 'c', 1 + 2, -1, (3), true ? 1 : 2, C.D, int.class, {}}, y = @B({}))\n@interface T { String[] v() default {\"a\"}; }\n@B class A { @B int f; @B(\"v\") void m(@B final int a, @B(value = {}) String... b) {} }\nrecord R(@B int a) {}\n",
		"@A(\n/* c */ x\n=\n{\n\"\"\"\n t\n\"\"\" ,@B ( ) , }) class A {}\n@A(@) class B {}\n@A( class C {}\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(tester *testing.T, code string) {
		if len(code) > 4096 {
			return
		}
		dir := tester.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Fuzz.java"), []byte(code), 0600); err != nil {
			tester.Fatal(err)
		}
		store, _, err := Parse(context.Background(), dir, Options{})
		if err != nil {
			return
		}
		store.Close()
	})
}

// A large enum is a few kilobytes of source and lowers to a field and an allocation per
// constant, more than the 1 MiB allowance reserved for a small file. The pipeline lowers
// such a file again with the free budget instead of failing the run.
func TestEnumWithManyConstantsIsParsed(tester *testing.T) {
	const constants = 300
	var code strings.Builder
	code.WriteString("package p;\npublic enum Template {\n")
	for i := 0; i < constants; i++ {
		code.WriteString("  T" + strings.Repeat("x", i%3) + string(rune('A'+i/26%26)) + string(rune('a'+i%26)) +
			strings.Repeat("0", i/676) + "(\"q\"),\n")
	}
	code.WriteString("  LAST(\"q\");\n  private final String text;\n  Template(String text) { this.text = text; }\n}\n")
	if code.Len() > 64<<10 {
		tester.Fatalf("fixture is %d bytes, the point is that it is small", code.Len())
	}
	store := parse(tester, code.String())
	defer store.Close()
	if got := len(named(store, schema.Member, "LAST")); got != 1 {
		tester.Fatalf("enum constant LAST: %d members", got)
	}
	first, end := store.NodeRange(schema.Member)
	if int(end-first) < constants {
		tester.Fatalf("%d members for %d enum constants", end-first, constants)
	}
}

func TestStaticInitializerHasFilename(tester *testing.T) {
	store := parse(tester, "class Sample { static int counter = 1; static { counter++; } }\nenum Kind { A }\n")
	initializers := named(store, schema.Method, "<clinit>")
	if len(initializers) != 2 {
		tester.Fatalf("<clinit> methods: got %d want 2", len(initializers))
	}
	for _, initializer := range initializers {
		if got := store.String(initializer, schema.Filename); got != "Sample.java" {
			tester.Errorf("<clinit> %s FILENAME: got %q want Sample.java", store.String(initializer, schema.FullName), got)
		}
	}
}

func typeRefNames(store *graph.Graph) []string {
	var names []string
	first, end := store.NodeRange(schema.TypeRef)
	for id := first; id < end; id++ {
		names = append(names, store.String(id, schema.TypeFullName))
	}
	return names
}

func TestStaticWildcardImportDoesNotCaptureTypeQualifier(tester *testing.T) {
	store := parse(tester, `package repro;

import static org.example.Helpers.*;

public class Sample {
    public void report(int value) {
        int doubled = value * 2;
        System.out.println(doubled);
    }
}
`)
	for _, name := range typeRefNames(store) {
		if name == "org.example.Helpers" {
			tester.Errorf("System was read as a field of the wildcard-imported class: TYPE_REF %s", name)
		}
	}
	for _, id := range named(store, schema.Identifier, "System") {
		if got := store.String(id, schema.TypeFullName); got != "java.lang.System" {
			tester.Errorf("System TYPE_FULL_NAME: got %q want java.lang.System", got)
		}
	}
	for _, id := range named(store, schema.FieldIdentifier, "System") {
		tester.Errorf("System became a FIELD_IDENTIFIER %d", id)
	}
}

func TestStaticWildcardImportStillGuessesUnknownName(tester *testing.T) {
	store := parse(tester, `package repro;

import static org.example.Helpers.*;

public class Sample {
    public int report() {
        return FOO;
    }
}
`)
	if len(named(store, schema.FieldIdentifier, "FOO")) != 1 {
		tester.Fatalf("an unknown name after a static wildcard import should be a field of the imported class; refs=%v", typeRefNames(store))
	}
}

func TestStaticWildcardImportKeepsUnresolvedTypeQualifier(tester *testing.T) {
	store := parse(tester, `package repro;

import static org.example.Helpers.*;

public class Sample {
    public void report() {
        Missing.run();
        int before = Missing.count;
        int size = LIMIT.size;
    }
}
`)
	if len(named(store, schema.FieldIdentifier, "Missing")) != 0 {
		tester.Error("Missing in Missing.run() or Missing.count was guessed as a statically imported field")
	}
	if len(named(store, schema.FieldIdentifier, "LIMIT")) != 1 {
		tester.Error("an all-upper-case name used as the object of a field access should still be a statically imported field")
	}
}

func TestSingleStaticImportOfFieldIsFieldAccess(tester *testing.T) {
	store := parse(tester, `package repro;

import static org.example.Limits.MAX;

public class Sample {
    public int report() {
        return MAX;
    }
}
`)
	if len(named(store, schema.FieldIdentifier, "MAX")) != 1 {
		tester.Fatal("a singly statically imported field should be a field of the imported class")
	}
}

func callTypes(store *graph.Graph, name string) []string {
	var types []string
	for _, id := range named(store, schema.Call, name) {
		types = append(types, store.String(id, schema.TypeFullName))
	}
	return types
}

func TestOverloadsOfOneArityAgreeOnReturnType(tester *testing.T) {
	store := parse(tester, `class Sample {
    String add(Object json, String path, Object data) { return null; }
    String add(String json, String path, Object data) { return null; }
    Integer add(Object json, String path, Object data, boolean flag) { return null; }
    int run(Object json) {
        return add(json, "p", json).length();
    }
}
`)
	got := callTypes(store, "add")
	if len(got) != 1 || got[0] != "java.lang.String" {
		tester.Fatalf("add(..) TYPE_FULL_NAME: got %v want [java.lang.String]", got)
	}
	for _, id := range named(store, schema.Call, "length") {
		if full := store.String(id, schema.MethodFullName); full != "java.lang.String.length:<unresolvedSignature>(0)" {
			tester.Errorf("length METHOD_FULL_NAME: got %q", full)
		}
	}
}

func TestOverloadsOfOneArityDisagreeOnReturnType(tester *testing.T) {
	store := parse(tester, `class Sample {
    String add(Object json, String path) { return null; }
    Integer add(String json, String path) { return null; }
    void run(Object json) {
        add(json, "p");
    }
}
`)
	got := callTypes(store, "add")
	if len(got) != 1 || got[0] != "ANY" {
		tester.Fatalf("add(..) TYPE_FULL_NAME: got %v want [ANY]", got)
	}
}

func TestOverloadReturnTypeIsStableAcrossParses(tester *testing.T) {
	source := `class Sample {
    String add(Object a, String b) { return null; }
    String add(String a, String b) { return null; }
    void run(Object a) { add(a, "x").trim(); }
}
`
	first := callTypes(parse(tester, source), "trim")
	for i := 0; i < 10; i++ {
		if again := callTypes(parse(tester, source), "trim"); len(again) != len(first) || (len(first) > 0 && again[0] != first[0]) {
			tester.Fatalf("parse %d: trim TYPE_FULL_NAME %v differs from %v", i, again, first)
		}
	}
}

func inheritsFromTypeRefs(store *graph.Graph, declaration schema.NodeID) []string {
	var bases []string
	cursor := store.Out(declaration, schema.AST)
	for cursor.Next() {
		child := cursor.Node()
		if store.NodeKind(child) == schema.TypeRef && store.String(child, schema.ParserTypeName) == "inherits_from" {
			bases = append(bases, store.String(child, schema.TypeFullName))
		}
	}
	return bases
}

func TestAnonymousAndConstantBodyBases(tester *testing.T) {
	store := parse(tester, `class Sample {
    Runnable first = new Runnable() { public void run() {} };
    Object second = new Object() { };
    enum Mode {
        FAST { void go() {} },
        SLOW;
        void go() {}
    }
    Runnable third = () -> {};
}
`)
	want := map[string]string{
		"Runnable$0":    "java.lang.Runnable",
		"Object$1":      "java.lang.Object",
		"Mode":          "java.lang.Enum",
		"Sample$Mode$0": "Sample$Mode",
		"<lambda>0":     "java.lang.Object",
	}
	first, end := store.NodeRange(schema.TypeDecl)
	seen := map[string][]string{}
	for id := first; id < end; id++ {
		seen[store.String(id, schema.Name)] = inheritsFromTypeRefs(store, id)
	}
	for name, base := range want {
		got, ok := seen[name]
		if !ok {
			tester.Errorf("no TYPE_DECL named %s", name)
			continue
		}
		if len(got) != 1 || got[0] != base {
			tester.Errorf("%s inherits_from: got %v want [%s]", name, got, base)
		}
	}
}

func callsNamed(store *graph.Graph, name string) []schema.NodeID {
	return named(store, schema.Call, name)
}

func localNames(store *graph.Graph) map[string]string {
	locals := map[string]string{}
	first, end := store.NodeRange(schema.Local)
	for id := first; id < end; id++ {
		locals[store.String(id, schema.Name)] = store.String(id, schema.TypeFullName)
	}
	return locals
}

func unknownKinds(store *graph.Graph) map[string]int {
	kinds := map[string]int{}
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		kinds[store.String(id, schema.ParserTypeName)]++
	}
	return kinds
}

func TestRecordPatternInstanceof(tester *testing.T) {
	store := parse(tester, `record Point(int x, int y) {}
class Sample {
    int f(Object o) {
        if (o instanceof Point(int a, int b)) { return a + b; }
        return 0;
    }
}
`)
	if kinds := unknownKinds(store); kinds["record_pattern"] != 0 {
		tester.Errorf("record pattern still UNKNOWN: %v", kinds)
	}
	locals := localNames(store)
	if locals["a"] != "int" || locals["b"] != "int" {
		tester.Errorf("binding LOCALs: %v", locals)
	}
	if len(callsNamed(store, "<operator>.logicalAnd")) != 1 || len(callsNamed(store, "<operator>.instanceOf")) != 1 {
		tester.Errorf("want one logicalAnd and one instanceOf, got %d and %d",
			len(callsNamed(store, "<operator>.logicalAnd")), len(callsNamed(store, "<operator>.instanceOf")))
	}
	for _, instanceOf := range callsNamed(store, "<operator>.instanceOf") {
		args := arguments(store, instanceOf)
		if store.NodeKind(args[2]) != schema.TypeRef || store.String(args[2], schema.TypeFullName) != "Point" {
			tester.Errorf("instanceOf type argument: kind %v type %q", store.NodeKind(args[2]), store.String(args[2], schema.TypeFullName))
		}
	}
	for _, accessor := range []string{"x", "y"} {
		calls := callsNamed(store, accessor)
		if len(calls) != 1 {
			tester.Errorf("accessor %s: %d calls", accessor, len(calls))
			continue
		}
		if full := store.String(calls[0], schema.MethodFullName); full != "Point."+accessor+":int()" {
			tester.Errorf("accessor %s METHOD_FULL_NAME %q", accessor, full)
		}
	}
	if len(callsNamed(store, "<operator>.cast")) != 2 {
		tester.Errorf("want a cast of o to Point per accessor, got %d", len(callsNamed(store, "<operator>.cast")))
	}
	bound := map[string]bool{}
	for _, assignment := range callsNamed(store, "<operator>.assignment") {
		if target := arguments(store, assignment)[1]; store.NodeKind(target) == schema.Identifier {
			bound[store.String(target, schema.Name)] = true
		}
	}
	if !bound["a"] || !bound["b"] || len(bound) != 2 {
		tester.Errorf("want one assignment to each binding a and b, got targets %v", bound)
	}
	checkInvariants(tester, store)
}

func TestRecordPatternNestedVarAndUnderscore(tester *testing.T) {
	store := parse(tester, `record Point(int x, int y) {}
record Line(Point from, int width) {}
class Sample {
    int f(Object o) {
        if (o instanceof Line(Point(var a, _), int w)) { return a + w; }
        return 0;
    }
}
`)
	if kinds := unknownKinds(store); kinds["record_pattern"] != 0 {
		tester.Errorf("record pattern still UNKNOWN: %v", kinds)
	}
	locals := localNames(store)
	if locals["a"] != "int" || locals["w"] != "int" {
		tester.Errorf("binding LOCALs (var takes the declared type): %v", locals)
	}
	if locals["$obj0"] != "Point" {
		tester.Errorf("nested pattern needs a temporary of the nested record type: %v", locals)
	}
	if len(locals) != 3 {
		tester.Errorf("the underscore must bind nothing, LOCALs: %v", locals)
	}
	if len(callsNamed(store, "<operator>.instanceOf")) != 2 {
		tester.Errorf("want an instanceOf for Line and one for the nested Point, got %d", len(callsNamed(store, "<operator>.instanceOf")))
	}
	if len(callsNamed(store, "from")) != 1 || len(callsNamed(store, "x")) != 1 || len(callsNamed(store, "width")) != 1 || len(callsNamed(store, "y")) != 0 {
		tester.Error("accessors from, x, width expected once each and no accessor for the underscore")
	}
	checkInvariants(tester, store)
}

func TestRecordPatternOfUnknownRecordStillBinds(tester *testing.T) {
	store := parse(tester, `class Sample {
    String f(Object o) {
        if (o instanceof Missing(String s)) { return s; }
        return null;
    }
}
`)
	if kinds := unknownKinds(store); kinds["record_pattern"] != 0 {
		tester.Errorf("record pattern still UNKNOWN: %v", kinds)
	}
	if localNames(store)["s"] != "java.lang.String" {
		tester.Errorf("binding LOCALs: %v", localNames(store))
	}
	if len(callsNamed(store, "<operator>.instanceOf")) != 1 {
		tester.Error("want the instanceOf check for the unknown record type")
	}
	checkInvariants(tester, store)
}

func TestRecordPatternInSwitch(tester *testing.T) {
	store := parse(tester, `record Point(int x, int y) {}
class Sample {
    int f(Object o) {
        return switch (o) {
            case Point(int a, int b) when a > 0 -> a + b;
            default -> 0;
        };
    }
}
`)
	if kinds := unknownKinds(store); kinds["record_pattern"] != 0 {
		tester.Errorf("record pattern still UNKNOWN: %v", kinds)
	}
	locals := localNames(store)
	if locals["a"] != "int" || locals["b"] != "int" {
		tester.Errorf("binding LOCALs: %v", locals)
	}
	if len(callsNamed(store, "x")) != 1 || len(callsNamed(store, "y")) != 1 {
		tester.Error("want one accessor call per component in the case label")
	}
	checkInvariants(tester, store)
}

func TestRecordPatternSwitchOverExpression(tester *testing.T) {
	store := parse(tester, `record R(int a, Object b) {}
class Sample {
    Object get() { return null; }
    int f() {
        switch (get()) {
            case R(var a, var b): return a;
            default: return 0;
        }
    }
}
`)
	if len(callsNamed(store, "a")) != 1 || len(callsNamed(store, "b")) != 1 {
		tester.Error("a switch over a call must still read the components through their accessors")
	}
	if localNames(store)["$obj0"] != "java.lang.Object" {
		tester.Errorf("the selector expression is evaluated into a temporary: %v", localNames(store))
	}
	checkInvariants(tester, store)
}

func TestRecordPatternBindingDoesNotShadowTheSubject(tester *testing.T) {
	store := parse(tester, `record P(int x, int y) {}
class Sample {
    Object x;
    int k() {
        if (x instanceof P(var x, var z)) { return 3; }
        return 0;
    }
}
`)
	for _, instanceOf := range callsNamed(store, "<operator>.instanceOf") {
		subject := arguments(store, instanceOf)[1]
		if got := store.String(subject, schema.TypeFullName); got != "java.lang.Object" {
			tester.Errorf("the matched value x is typed %q, a binding named x must not shadow it", got)
		}
	}
}

func TestRecordPatternGenericComponentUsesErasure(tester *testing.T) {
	store := parse(tester, `record Box<T>(T v) {}
class Sample {
    boolean t(Object o) { return o instanceof Box<String>(var s); }
}
`)
	if got := localNames(store)["s"]; got != "java.lang.Object" {
		tester.Errorf("binding of a type-variable component: got %q want java.lang.Object", got)
	}
	for _, call := range callsNamed(store, "v") {
		if full := store.String(call, schema.MethodFullName); strings.Contains(full, ":T(") {
			tester.Errorf("accessor named after the type variable: %s", full)
		}
	}
}

func TestRecordPatternSameBindingInTwoCasesHasOneLocalPerCase(tester *testing.T) {
	store := parse(tester, `record Pt(int a, int b) {}
class Sample {
    void s(Object x) {
        switch (x) {
            case Pt(var a, var b) -> { a++; }
            case Pt(var a, var b) -> { b++; }
            default -> {}
        }
    }
}
`)
	parents := map[schema.NodeID]int{}
	first, end := store.NodeRange(schema.Block)
	for id := first; id < end; id++ {
		cursor := store.Out(id, schema.AST)
		for cursor.Next() {
			if child := cursor.Node(); store.NodeKind(child) == schema.Local && store.String(child, schema.Name) == "a" {
				parents[id]++
			}
		}
	}
	if len(parents) != 2 {
		tester.Errorf("want the binding a as a LOCAL of two different case blocks, got parents %v", parents)
	}
	for parent, count := range parents {
		if count != 1 {
			tester.Errorf("case block %d holds LOCAL a %d times, want once", parent, count)
		}
	}
}

func controlStructures(store *graph.Graph, kind string) []schema.NodeID {
	var found []schema.NodeID
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		if store.String(id, schema.ControlStructureType) == kind {
			found = append(found, id)
		}
	}
	return found
}

func TestTypePatternInstanceofBindsTheValue(tester *testing.T) {
	store := parse(tester, `class Sample {
    int f(Object o) {
        if (o instanceof String s && s.length() > 0) { return s.length(); }
        return 0;
    }
}
`)
	if len(callsNamed(store, "<operator>.logicalAnd")) < 2 {
		tester.Error("want the type pattern lowered to logicalAnd(instanceOf, { s = (String) o; true })")
	}
	var bound bool
	for _, assignment := range callsNamed(store, "<operator>.assignment") {
		args := arguments(store, assignment)
		if store.NodeKind(args[1]) == schema.Identifier && store.String(args[1], schema.Name) == "s" {
			bound = store.NodeKind(args[2]) == schema.Call && store.String(args[2], schema.Name) == "<operator>.cast"
		}
	}
	if !bound {
		tester.Error("s must be assigned from o cast to String")
	}
	if localNames(store)["s"] != "java.lang.String" {
		tester.Errorf("LOCALs: %v", localNames(store))
	}
	checkInvariants(tester, store)
}

func TestSwitchTypePatternWithGuardIsNestedIfs(tester *testing.T) {
	store := parse(tester, `class Sample {
    int f(Object o) {
        switch (o) {
            case String s when s.isEmpty() -> { return 1; }
            case Integer n -> { return n; }
            default -> { return 0; }
        }
    }
}
`)
	ifs := controlStructures(store, "IF")
	if len(ifs) != 3 {
		tester.Fatalf("want an IF per pattern case plus one for the guard, got %d", len(ifs))
	}
	targets := 0
	first, end := store.NodeRange(schema.JumpTarget)
	for id := first; id < end; id++ {
		targets++
		if cursor := store.Out(id, schema.AST); cursor.Next() {
			tester.Errorf("JUMP_TARGET %q must not hold the match or the guard", store.String(id, schema.Code))
		}
	}
	if targets != 3 {
		tester.Errorf("JUMP_TARGETs: got %d want 3", targets)
	}
	locals := localNames(store)
	if locals["s"] != "java.lang.String" || locals["n"] != "java.lang.Integer" {
		tester.Errorf("LOCALs: %v", locals)
	}
	checkInvariants(tester, store)
}

func TestColonPatternCaseLocalsStayVisibleToLaterCases(tester *testing.T) {
	store := parse(tester, `class Sample {
    int m(Object o) {
        switch (o) {
            case String s: int k = 1; System.out.println(k); break;
            case Integer i: k = i; System.out.println(k); break;
            default: k = 2; System.out.println(k);
        }
        return 0;
    }
}
`)
	count := 0
	typed := true
	first, end := store.NodeRange(schema.Identifier)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == "k" {
			count++
			typed = typed && store.String(id, schema.TypeFullName) == "int"
		}
	}
	if count == 0 || !typed {
		tester.Errorf("k identifiers: %d, all typed int: %v (later cases must see the declaration of the first)", count, typed)
	}
	locals := 0
	first, end = store.NodeRange(schema.Local)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == "k" {
			locals++
		}
	}
	if locals != 1 {
		tester.Errorf("LOCAL k declared %d times, want once", locals)
	}
	checkInvariants(tester, store)
}

func TestPatternSwitchEvaluatesItsSelectorOnce(tester *testing.T) {
	store := parse(tester, `class Sample {
    Object foo() { return null; }
    void m() {
        switch (foo()) {
            case String s -> s.length();
            case Integer i -> i.intValue();
            default -> {}
        }
    }
}
`)
	if got := len(callsNamed(store, "foo")); got != 1 {
		tester.Errorf("the selector foo() appears in %d calls, want 1", got)
	}
	if got := localNames(store)["$obj0"]; got != "java.lang.Object" || len(localNames(store)) < 3 {
		tester.Errorf("one temporary for the selector, LOCALs: %v", localNames(store))
	}
	for name := range localNames(store) {
		if name == "$obj1" {
			tester.Error("every case must read the same temporary, not make its own")
		}
	}
	checkInvariants(tester, store)
}

func TestPatternCodeText(tester *testing.T) {
	store := parse(tester, `class Sample {
    boolean f(Object o) { return o instanceof String s; }
    void g(Object o) {
        switch (o) {
            case Long l when l > 1 -> {}
            default -> {}
        }
    }
}
`)
	var texts []string
	for _, call := range callsNamed(store, "<operator>.instanceOf") {
		texts = append(texts, store.String(call, schema.Code))
	}
	if !slices.Contains(texts, "o instanceof String") || !slices.Contains(texts, "o instanceof Long") {
		tester.Errorf("instanceOf code: %v", texts)
	}
	for _, id := range controlStructures(store, "IF") {
		if strings.Contains(store.String(id, schema.Code), "when") {
			tester.Errorf("guard IF code keeps the keyword: %q", store.String(id, schema.Code))
		}
	}
}

func methodParameterTypes(store *graph.Graph, method string) []string {
	var types []string
	for _, id := range named(store, schema.Method, method) {
		cursor := store.Out(id, schema.AST)
		for cursor.Next() {
			if child := cursor.Node(); store.NodeKind(child) == schema.MethodParameterIn && store.String(child, schema.Name) != "this" {
				types = append(types, store.String(child, schema.TypeFullName))
			}
		}
	}
	return types
}

func TestWildcardImportResolvesJdkTypes(tester *testing.T) {
	store := parse(tester, `import javax.net.ssl.*;
import java.util.*;

class Sample {
    void f(SSLEngine engine, SSLSession session, List<String> names, Map<String, Integer> counts) {}
    int g(Object o) {
        ArrayList<String> list = new ArrayList<>();
        return Collections.max(list).length();
    }
}
`)
	want := []string{"javax.net.ssl.SSLEngine", "javax.net.ssl.SSLSession", "java.util.List", "java.util.Map"}
	if got := methodParameterTypes(store, "f"); !slices.Equal(got, want) {
		tester.Errorf("parameter types through wildcard imports: got %v want %v", got, want)
	}
	if got := callTypes(store, "max"); len(got) != 1 {
		tester.Fatalf("max calls: %v", got)
	}
	for _, id := range callsNamed(store, "max") {
		if full := store.String(id, schema.MethodFullName); !strings.HasPrefix(full, "java.util.Collections.max:") {
			tester.Errorf("static call through a wildcard import: METHOD_FULL_NAME %q", full)
		}
	}
	for _, id := range named(store, schema.Local, "list") {
		if got := store.String(id, schema.TypeFullName); got != "java.util.ArrayList" {
			tester.Errorf("local type: %q", got)
		}
	}
}

func TestWildcardImportPrecedence(tester *testing.T) {
	store := parse(tester, `import java.util.*;
import java.awt.*;
import java.sql.Date;
import java.util.concurrent.*;

class List {}
class Sample {
    void f(List own, Date explicit, Map<String, String> unique, Queue<String> queue, Frame frame, Missing unknown) {}
}
`)
	want := []string{"List", "java.sql.Date", "java.util.Map", "java.util.Queue", "java.awt.Frame", "Missing"}
	if got := methodParameterTypes(store, "f"); !slices.Equal(got, want) {
		tester.Errorf("precedence: a declared type, then a single-type import, then the wildcards: got %v want %v", got, want)
	}
}

func TestWildcardImportAmbiguousNameStaysUnresolved(tester *testing.T) {
	store := parse(tester, `import java.util.*;
import java.awt.*;

class Sample {
    void f(List names) {}
}
`)
	if got := methodParameterTypes(store, "f"); len(got) != 1 || got[0] != "List" {
		tester.Errorf("List is in java.util and java.awt: got %v want [List]", got)
	}
}

func parseFiles(tester testing.TB, files map[string]string) *graph.Graph {
	tester.Helper()
	dir := tester.TempDir()
	for name, code := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	store, _, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	return store
}

func memberTypes(store *graph.Graph, name string) []string {
	var types []string
	for _, id := range named(store, schema.Member, name) {
		types = append(types, store.String(id, schema.TypeFullName))
	}
	return types
}

func TestSamePackageClassBeatsJdkClass(tester *testing.T) {
	store := parseFiles(tester, map[string]string{
		"z/Module.java": "package z; public class Module { static void x() {} }\n",
		"z/Timer.java":  "package z; public class Timer { static void tick() {} }\n",
		"z/H.java":      "package z; import java.util.*; public class H { Module m; Timer t; void f() { Module.x(); Timer.tick(); } }\n",
		"y/Q.java":      "package y; import java.util.*; public class Q { Timer t; Module m; }\n",
	})
	for _, id := range append(named(store, schema.Call, "x"), named(store, schema.Call, "tick")...) {
		if full := store.String(id, schema.MethodFullName); strings.HasPrefix(full, "java.") {
			tester.Errorf("a class of the same package was resolved to the JDK: %s", full)
		}
	}
	if got := memberTypes(store, "m"); !slices.Contains(got, "Module") || slices.Contains(got, "java.lang.Module") {
		tester.Errorf("member m types %v: the same-package Module must not become java.lang.Module", got)
	}
	// In another directory, nothing hides java.util.Timer.
	if got := memberTypes(store, "t"); !slices.Contains(got, "java.util.Timer") {
		tester.Errorf("member t types %v: a Timer with no sibling named so resolves through java.util.*", got)
	}
}

func TestJavaLangNamesAreNotGuessedWithoutAWildcard(tester *testing.T) {
	store := parse(tester, "class H { Module m; Compiler c; }\n")
	if got := memberTypes(store, "m"); len(got) != 1 || got[0] != "Module" {
		tester.Errorf("Module: got %v, java.lang is covered by the curated list only", got)
	}
}

func TestStaticImportedMemberClassBeatsWildcard(tester *testing.T) {
	store := parseFiles(tester, map[string]string{
		"Outer.java": "package z; class Outer { static class Timer { static void go() {} } }\n",
		"G.java":     "package z; import java.util.*; import static z.Outer.Timer; class G { Timer t; void f() { Timer.go(); } }\n",
	})
	if got := memberTypes(store, "t"); slices.Contains(got, "java.util.Timer") {
		tester.Errorf("member t types %v: a static-imported member class must beat the on-demand import", got)
	}
	for _, id := range named(store, schema.Call, "go") {
		if full := store.String(id, schema.MethodFullName); strings.HasPrefix(full, "java.util.") {
			tester.Errorf("call resolved to the JDK class: %s", full)
		}
	}
}

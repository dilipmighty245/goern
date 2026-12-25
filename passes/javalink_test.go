//go:build cgo

package passes_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
	"goern/frontend/java"
	"goern/passes"
	"goern/semantics"
)

// callsOf are the full names of the methods that the call on a line reaches, sorted.
func javaCallees(store *graph.Graph, name string, line uint32) []string {
	var result []string
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if store.String(call, schema.Name) != name || store.Uint(call, schema.LineNumber) != line {
			continue
		}
		cursor := store.Out(call, schema.CallEdge)
		for cursor.Next() {
			result = append(result, store.String(cursor.Node(), schema.FullName))
		}
	}
	sort.Strings(result)
	return result
}

func javaCall(tester testing.TB, store *graph.Graph, name string, line uint32) schema.NodeID {
	tester.Helper()
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if store.String(call, schema.Name) == name && store.Uint(call, schema.LineNumber) == line {
			return call
		}
	}
	tester.Fatalf("no call %s on line %d", name, line)
	return 0
}

func TestJavaCallsResolveByFullNameHierarchyAndName(tester *testing.T) {
	store, report := analyzeJava(tester, []sourceFile{
		{"p/B.java", "package p;\npublic class B {\n    public int get(int x) { return x; }\n    public static int make() { return 1; }\n}\n"},
		{"p/D.java", "package p;\npublic class D extends B {\n    public int get(int x) { return -x; }\n}\n"},
		{"p/E.java", "package p;\npublic class E extends B {\n    public void other() { }\n}\n"},
		{"p/I.java", "package p;\npublic interface I {\n    int run();\n}\n"},
		{"p/Impl.java", "package p;\npublic class Impl implements I {\n    public int run() { return 1; }\n}\n"},
		{"p/Use.java", "package p;\npublic class Use {\n" +
			"    void a(B b) { b.get(1); }\n" + // 3: B.get and the override D.get
			"    void b(E e) { e.get(1); }\n" + // 4: inherited B.get, not D.get
			"    void c(I i) { i.run(); }\n" + // 5: Impl.run, the interface method has no body
			"    void d() { B.make(); }\n" + // 6: static, exact
			"    void e(java.util.List<String> l) { l.get(0); }\n" + // 7: a library receiver
			"    void f() { new D().get(2); }\n" + // 8
			"}\n"},
	})
	for _, test := range []struct {
		name string
		line uint32
		want []string
	}{
		{"get", 3, []string{"p.B.get:int(int)", "p.D.get:int(int)"}},
		{"get", 4, []string{"p.B.get:int(int)"}},
		{"run", 5, []string{"p.Impl.run:int()"}},
		{"make", 6, []string{"p.B.make:int()"}},
		{"get", 7, nil},
		{"<init>", 8, []string{"p.D.<init>:void()"}},
	} {
		if got := javaCallees(store, test.name, test.line); fmt.Sprint(got) != fmt.Sprint(test.want) {
			tester.Errorf("%s on line %d reaches %v, want %v", test.name, test.line, got, test.want)
		}
	}
	if report.UnresolvedCalls == 0 {
		tester.Fatal("the call on a library receiver is counted unresolved")
	}
}

func TestJavaUnresolvedCallsAreFlagged(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{{"A.java", "class A {\n    void f(String s) {\n        s.trim();\n        g();\n    }\n    void g() { }\n}\n"}})
	if flags := store.Byte(javaCall(tester, store, "trim", 3), schema.Flags); flags&passes.UnknownCall == 0 {
		tester.Fatalf("an unresolved call is not flagged: %d", flags)
	}
	if flags := store.Byte(javaCall(tester, store, "g", 4), schema.Flags); flags&passes.UnknownCall != 0 {
		tester.Fatalf("a resolved call is flagged: %d", flags)
	}
}

func TestJavaReferencesFollowScopes(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{{"A.java", `class A {
    int f;
    void run(int p) {
        int x = p;
        for (int i = 0; i < p; i++) { x = i; }
        Runnable r = () -> use(x);
        Object o = new Object() { void m() { use(p); } };
        use(f);
        { int y = x; }
        { int y = 1; use(y); }
    }
    void use(int v) { }
}
`}})
	kindOfReference := func(name string, line uint32, wantKind schema.NodeKind, wantLine uint32) {
		tester.Helper()
		first, end := store.NodeRange(schema.Identifier)
		for id := first; id < end; id++ {
			if store.String(id, schema.Name) != name || store.Uint(id, schema.LineNumber) != line {
				continue
			}
			cursor := store.Out(id, schema.Ref)
			if !cursor.Next() {
				continue
			}
			target := cursor.Node()
			if store.NodeKind(target) != wantKind || store.Uint(target, schema.LineNumber) != wantLine {
				tester.Errorf("%s on line %d refers to a %s on line %d, want a %s on line %d", name, line, store.NodeKind(target), store.Uint(target, schema.LineNumber), wantKind, wantLine)
			}
			return
		}
		tester.Errorf("%s on line %d has no REF edge", name, line)
	}
	kindOfReference("p", 4, schema.MethodParameterIn, 3)
	kindOfReference("i", 5, schema.Local, 5)
	kindOfReference("x", 6, schema.Local, 4)             // captured by the lambda
	kindOfReference("p", 7, schema.MethodParameterIn, 3) // captured by the anonymous class
	kindOfReference("x", 9, schema.Local, 4)
	kindOfReference("y", 10, schema.Local, 10) // not the y of the block before
	kindOfReference("this", 8, schema.MethodParameterIn, 3)
	// f is written as a plain name: the frontend names it this.f, which refers to the this parameter.
	first, end := store.NodeRange(schema.Identifier)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == "this" && store.Uint(id, schema.LineNumber) == 8 {
			cursor := store.Out(id, schema.Ref)
			if !cursor.Next() {
				tester.Error("this has no REF edge")
			}
		}
	}
}

func TestJavaLambdaCallsReachTheLambda(tester *testing.T) {
	store, report := analyzeJava(tester, []sourceFile{{"A.java", `class A {
    void run() {
        java.util.function.Function<Integer, Integer> g = a -> a;
        g.apply(1);
        Runnable r = () -> { };
        Runnable other = r;
        other.run();
        unknown.go();
    }
}
`}})
	if got := javaCallees(store, "apply", 4); len(got) != 1 || !strings.Contains(got[0], "<lambda>0") {
		tester.Fatalf("apply reaches %v", got)
	}
	if got := javaCallees(store, "run", 7); len(got) != 1 || !strings.Contains(got[0], "<lambda>1") {
		tester.Fatalf("run through an alias reaches %v", got)
	}
	if got := javaCallees(store, "go", 8); len(got) != 0 {
		tester.Fatalf("a call of an unknown variable reaches %v", got)
	}
	if report.IndirectCallsResolved != 2 {
		tester.Fatalf("indirect calls resolved: %d", report.IndirectCallsResolved)
	}
}

func TestJavaCandidateCap(tester *testing.T) {
	var files []sourceFile
	var uses strings.Builder
	uses.WriteString("class Use {\n    void f(Object o) {\n        o.size(1);\n    }\n}\n")
	for i := 0; i < 10; i++ {
		files = append(files, sourceFile{fmt.Sprintf("C%d.java", i), fmt.Sprintf("class C%d {\n    int size(int x) { return x; }\n}\n", i)})
	}
	files = append(files, sourceFile{"Use.java", uses.String()})
	// The receiver o is an Object: a library type, so nothing analyzed can be meant.
	store, _ := analyzeJava(tester, files)
	if got := javaCallees(store, "size", 3); len(got) != 0 {
		tester.Fatalf("size on an Object reaches %v", got)
	}
	// Without a type the name decides, up to the cap.
	files[len(files)-1] = sourceFile{"Use.java", "class Use {\n    void f() {\n        make().size(1);\n    }\n}\n"}
	store, report := analyzeJava(tester, files)
	if got := javaCallees(store, "size", 3); len(got) != 0 {
		tester.Fatalf("a name with 10 methods reaches %v", got)
	}
	if report.CandidateCapHits == 0 {
		tester.Fatal("the candidate cap was not reported")
	}
	store, _ = analyzeJavaWith(tester, files, passes.Options{MaxCandidates: 16})
	if got := javaCallees(store, "size", 3); len(got) != 10 {
		tester.Fatalf("with a cap of 16 the call reaches %d methods", len(got))
	}
}

func TestJavaLibrarySignaturesTakeTheNameOfJoernsSummary(tester *testing.T) {
	code := "class A {\n    void f(String s, java.io.PrintStream out) {\n        String[] parts = s.split(\",\");\n        out.println(s);\n        s.trim();\n    }\n}\n"
	store, _ := analyzeJava(tester, []sourceFile{{"A.java", code}})
	for _, test := range []struct {
		name string
		line uint32
		want string
	}{
		{"split", 3, "java.lang.String.split:java.lang.String[](java.lang.String)"},
		{"println", 4, "java.io.PrintStream.println:void(java.lang.String)"},
		{"trim", 5, "java.lang.String.trim:<unresolvedSignature>(0)"},
	} {
		if got := store.String(javaCall(tester, store, test.name, test.line), schema.MethodFullName); got != test.want {
			tester.Errorf("%s: full name %q, want %q", test.name, got, test.want)
		}
	}
	// A user rule for the same method wins over Joern's summary.
	rules, err := semantics.Load(strings.NewReader(`{"version":1,"functions":[{"name":"split","flows":[{"from":0,"to":-1}]}]}`), "json")
	if err != nil {
		tester.Fatal(err)
	}
	store, _ = analyzeJavaWith(tester, []sourceFile{{"A.java", "class A {\n    void f(String s) {\n        String[] parts = s.split(\",\");\n        sink(parts);\n    }\n}\n"}}, passes.Options{Semantics: rules})
	if result := flow(tester, store, javaCall(tester, store, "split", 3), sinkArgument(tester, store, 4)); len(result.Paths) == 0 {
		tester.Fatal("a user rule for split does not apply")
	}
}

// Fields are shared by the methods of a class and its subclasses, and a static field by every
// method of the program.
func TestJavaFieldsAreSharedAcrossFilesAndSubclasses(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{
		{"p/Base.java", "package p;\npublic class Base {\n    protected int v;\n    public static int g;\n    public void put(int x) { v = x; }\n}\n"},
		{"p/Sub.java", "package p;\npublic class Sub extends Base {\n    public int read() { return this.v; }\n    public int readStatic() { return Base.g; }\n}\n"},
		{"p/Use.java", "package p;\npublic class Use {\n    void a(Sub s) {\n        s.put(source());\n        sink(s.read());\n    }\n    void b() {\n        Base.g = source();\n        sink(new Sub().readStatic());\n    }\n}\n"},
	})
	for _, line := range []uint32{5, 9} {
		first, end := store.NodeRange(schema.Call)
		var sinkCall, sourceCall schema.NodeID
		for call := first; call < end; call++ {
			if store.String(call, schema.Name) == "sink" && store.Uint(call, schema.LineNumber) == line {
				sinkCall = call
			}
			if store.String(call, schema.Name) == "source" && store.Uint(call, schema.LineNumber) == line-1 {
				sourceCall = call
			}
		}
		if sinkCall == 0 || sourceCall == 0 {
			tester.Fatalf("line %d: sink %d source %d", line, sinkCall, sourceCall)
		}
		cursor := store.Out(sinkCall, schema.Argument)
		var argument schema.NodeID
		for cursor.Next() {
			if store.Int(cursor.Node(), schema.ArgumentIndex) == 1 {
				argument = cursor.Node()
			}
		}
		if result := flow(tester, store, sourceCall, argument); len(result.Paths) == 0 {
			tester.Errorf("line %d: no flow through the shared field", line)
		}
	}
}

func TestJavaAnalysisIsDeterministic(tester *testing.T) {
	var reports []string
	for i := 0; i < 2; i++ {
		store, report := analyzeJavaCase(tester, javaCases[len(javaCases)-5].code)
		report.Limitations = nil
		reports = append(reports, fmt.Sprintf("%+v %+v", report, store.Stats()))
	}
	if reports[0] != reports[1] {
		tester.Fatalf("two runs differ:\n%s\n%s", reports[0], reports[1])
	}
}

func TestJavaProvenanceNamesTheLinker(tester *testing.T) {
	store, report := analyzeJavaCase(tester, "void f() { }\n")
	provenance, err := passes.ReadProvenance(store)
	if err != nil {
		tester.Fatal(err)
	}
	if provenance.Report.Language != "JAVASRC" || report.Language != "JAVASRC" || provenance.Passes[0] != "java-linker" {
		tester.Fatalf("provenance: %+v", provenance)
	}
	if report.DefaultSemanticsDigest != semantics.JoernJava().Digest() {
		tester.Fatalf("default semantics digest %s", report.DefaultSemanticsDigest)
	}
	_, off := analyzeJavaWith(tester, []sourceFile{{"A.java", "class A { }\n"}}, passes.Options{NoDefaultSemantics: true})
	if off.DefaultSemanticsDigest != "none" {
		tester.Fatalf("with --no-default-semantics the digest is %s", off.DefaultSemanticsDigest)
	}
}

// A graph is analyzed only for the language it was parsed from, and imports are not unknown
// constructs.
func TestJavaImportsAreNotUnknownConstructs(tester *testing.T) {
	_, report := analyzeJava(tester, []sourceFile{{"A.java", "import java.util.List;\nclass A { }\n"}})
	if report.UnknownConstructs != 0 {
		tester.Fatalf("unknown constructs: %d", report.UnknownConstructs)
	}
}

// FuzzAnalyzeJava feeds arbitrary text to the Java frontend and the passes: unparsable regions,
// odd statements and unusual control flow must neither panic nor hang.
func FuzzAnalyzeJava(f *testing.F) {
	for _, seed := range []string{
		"class A { int f; void g(int x) { this.f = x; for (int i = 0; i < x; i++) { if (i > 1) continue; else break; } } }\n",
		"class A { static int g; int f() { return A.g + g; } }\n",
		"class A extends B { void m() { super.m(); Runnable r = () -> m(); r.run(); } }\n",
		"class A { void f(int n) { outer: for (;;) { for (;;) { break outer; } } switch (n) { case 1 -> f(1); default -> f(2); } } }\n",
		"class A { void f() { try { throw new RuntimeException(); } catch (RuntimeException e) { f(); } finally { f(); } } }\n",
		"class A { void f(java.util.List<String> l) { for (String s : l) { g(s); } for (String s : new String[1]) { g(s); } } void g(String s) { } }\n",
		"interface I { int m(); } class A implements I { public int m() { return new I() { public int m() { return 1; } }.m(); } }\n",
		"enum E { X, Y; E() { } } record R(int a) { int b() { return a; } }\n",
		"class A { void f() { x y ( { [ ;\n", "class A { A() { this(); } }\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 8192 {
			t.Skip()
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "A.java"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		base, _, err := java.Parse(context.Background(), root, frontend.Options{Workers: 1})
		if err != nil {
			return
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			base.Close()
			return
		}
		store.Close()
	})
}

// A call on the result of a chain that starts in a type that is not analyzed (a library builder,
// generated code) gets its receiver from outside the analyzed source: build() of such a chain is
// not the build() of an analyzed class that happens to have the name. A receiver whose type is
// merely unknown (an untyped local, a chain of analyzed calls) still links by name.
func TestJavaCallsOnLibraryRootedChainsAreNotLinkedByName(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{
		{"p/QB.java", "package p;\npublic class QB {\n    public QB name(String n) { return this; }\n    public Object build() { return null; }\n}\n"},
		{"p/Use.java", "package p;\nimport com.google.CacheBuilder;\nimport static gen.Filters.filter;\npublic class Use {\n" +
			"    void a() { CacheBuilder.newBuilder().maximumSize(1).build(); }\n" + // 5: static factory of a library class
			"    void b(Foo foo) { foo.make().build(); }\n" + // 6: a variable of a library type
			"    void c() { filter().field(\"x\").build(); }\n" + // 7: a statically imported factory
			"    void d() { var v = unknown(); v.build(); }\n" + // 8: unknown type
			"    void e() { new QB().name(\"a\").build(); }\n" + // 9: analyzed receiver
			"    void f() { Resp.builder().query(\"q\").build(); }\n" + // 10: a factory that only generated code declares
			"    void g() { Resp.make().build(); }\n" + // 11: a factory the source declares
			"}\n"},
		{"p/Resp.java", "package p;\npublic class Resp {\n    public static QB make() { return null; }\n}\n"},
	})
	for _, line := range []uint32{5, 6, 7, 10} {
		if got := javaCallees(store, "build", line); len(got) != 0 {
			tester.Errorf("build on line %d reaches %v", line, got)
		}
	}
	for _, line := range []uint32{8, 9, 11} {
		if got := javaCallees(store, "build", line); fmt.Sprint(got) != "[p.QB.build:java.lang.Object()]" {
			tester.Errorf("build on line %d reaches %v", line, got)
		}
	}
}

func TestJavaCallRepairsSignatureAndReturnTypeFromTheLinkedMethod(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{
		{"p/A.java", "package p;\npublic class A {\n    public String name(int x) { return \"\"; }\n    public Object name(String s) { return s; }\n    public int size() { return 1; }\n}\n"},
		{"p/Sub.java", "package p;\npublic class Sub extends A {\n}\n"},
		{"p/Use.java", "package p;\npublic class Use {\n" +
			"    void a(A a) { a.name(1); }\n" + // 3: the overloads differ by argument type; one fits
			"    void b(A a) { a.size(); }\n" + // 4: one method of the name
			"    void c(Sub s) { s.size(); }\n" + // 5: inherited: another class declares it
			"}\n"},
	})
	call := javaCall(tester, store, "name", 3)
	if got := store.String(call, schema.MethodFullName); got != "p.A.name:java.lang.String(int)" {
		tester.Errorf("name(1) METHOD_FULL_NAME %q", got)
	}
	if got := store.String(call, schema.Signature); got != "java.lang.String(int)" {
		tester.Errorf("name(1) SIGNATURE %q, the unresolved placeholder must be replaced", got)
	}
	if got := store.String(call, schema.TypeFullName); got != "java.lang.String" {
		tester.Errorf("name(1) TYPE_FULL_NAME %q, want the return type of the linked method", got)
	}
	size := javaCall(tester, store, "size", 4)
	if got := store.String(size, schema.TypeFullName); got != "int" || store.String(size, schema.Signature) != "int()" {
		tester.Errorf("size() TYPE_FULL_NAME %q SIGNATURE %q", got, store.String(size, schema.Signature))
	}
	inherited := javaCall(tester, store, "size", 5)
	if got := store.String(inherited, schema.Signature); !strings.HasPrefix(got, "<unresolvedSignature>") {
		tester.Errorf("an inherited method is not repaired (the receiver class is not the declaring one): SIGNATURE %q", got)
	}
}

func TestJavaCallRepairIsConservative(tester *testing.T) {
	store, _ := analyzeJava(tester, []sourceFile{
		{"p/Over.java", "package p;\npublic class Over {\n    public String ser(java.io.Serializable s) { return \"\"; }\n    public int ser(Number[] n) { return 1; }\n    public Object get() { return null; }\n}\n"},
		{"p/Use.java", "package p;\npublic class Use {\n" +
			"    void a(Over o, String[] sa) { o.ser(sa); }\n" + // 3: String[] is Serializable; the lenient narrowing keeps the other overload
			"    void c(Over o) { o.get(); }\n" + // 4: a return of java.lang.Object may be an erased type variable
			"}\n"},
	})
	overloaded := javaCall(tester, store, "ser", 3)
	if got := store.String(overloaded, schema.Signature); !strings.HasPrefix(got, "<unresolvedSignature>") {
		tester.Errorf("an overloaded call whose arguments match no overload exactly is not repaired: SIGNATURE %q", got)
	}
	if got := store.String(overloaded, schema.TypeFullName); got != "ANY" {
		tester.Errorf("overloaded call TYPE_FULL_NAME %q, want ANY", got)
	}
	erased := javaCall(tester, store, "get", 4)
	if got := store.String(erased, schema.TypeFullName); got != "ANY" {
		tester.Errorf("a repaired return of java.lang.Object is left ANY: TYPE_FULL_NAME %q", got)
	}
}

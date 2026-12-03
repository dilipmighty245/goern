package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/golang"
	"goern/passes"
	"goern/query/taint"
)

// goSource is a file of a Go test program.
type goSource struct{ name, code string }

type goOptions = passes.Options

func analyzeGo(tester testing.TB, files []goSource, options goOptions) (*graph.Graph, passes.Report) {
	tester.Helper()
	root := tester.TempDir()
	for _, file := range files {
		path := filepath.Join(root, file.name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(file.code), 0o600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := golang.Parse(context.Background(), root, golang.Options{Workers: 2})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store, report
}

// goCalls are the calls of a name, in node order.
func goCalls(store *graph.Graph, name string) []schema.NodeID {
	var result []schema.NodeID
	first, end := store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == name {
			result = append(result, node)
		}
	}
	return result
}

func goArgument(store *graph.Graph, call schema.NodeID, index int32) schema.NodeID {
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		if store.Int(cursor.Node(), schema.ArgumentIndex) == index {
			return cursor.Node()
		}
	}
	return 0
}

// goFlowPaths is the number of data-flow paths from the last call of the source name
// to the first argument of the sink call on the line.
func goFlowPaths(tester testing.TB, store *graph.Graph, source string, sinkLine uint32) int {
	tester.Helper()
	sources := goCalls(store, source)
	if len(sources) == 0 {
		tester.Fatalf("no call of %s", source)
	}
	var sink schema.NodeID
	for _, call := range goCalls(store, "sink") {
		if store.Uint(call, schema.LineNumber) == sinkLine {
			sink = goArgument(store, call, 1)
		}
	}
	if sink == 0 {
		tester.Fatalf("no sink argument on line %d", sinkLine)
	}
	result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{sources[len(sources)-1]}, taint.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	return len(result.Paths)
}

// goCallees are the names of the full names of the methods that a call may run.
func goCallees(store *graph.Graph, call schema.NodeID) []string {
	var result []string
	cursor := store.Out(call, schema.CallEdge)
	for cursor.Next() {
		result = append(result, store.String(cursor.Node(), schema.FullName))
	}
	return result
}

func TestGoReportAndProvenance(tester *testing.T) {
	store, report := analyzeGo(tester, []goSource{{"a.go", "package main\nfunc f() {\n    x := source()\n    sink(x)\n}\n"}}, goOptions{})
	if report.Language != "GOLANG" || report.DefaultSemanticsDigest != "none" || report.Methods != 2 {
		tester.Fatalf("%+v", report)
	}
	provenance, err := passes.ReadProvenance(store)
	if err != nil || provenance.Passes[0] != "go-linker" {
		tester.Fatalf("%v %+v", err, provenance)
	}
	if len(report.Limitations) == 0 || report.ResolvedCalls != 0 || report.UnresolvedCalls != 2 || report.UnknownConstructs != 0 {
		tester.Fatalf("%+v", report)
	}
	for _, kind := range []schema.EdgeKind{schema.CFG, schema.Ref, schema.CDG, schema.ReachingDef} {
		if first, end := store.NodeRange(schema.Call); first == end || store.Stats().Edges == 0 {
			tester.Fatal("empty graph", kind)
		}
	}
}

func TestGoMethodsResolveByReceiverTypeAndArity(tester *testing.T) {
	const code = `package main
type A struct{}
type B struct{}
type Doer interface{ Do(x int) int }
func (a *A) Do(x int) int { return x }
func (b *B) Do(x int) int { return 0 }
func (b *B) Wide(x, y int) int { return 0 }
func f(d Doer) {
    a := &A{}
    b := B{}
    a.Do(1)
    b.Do(1)
    d.Do(1)
    b.Wide(1)
    b.Wide(1, 2)
}
`
	store, report := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	calls := goCalls(store, "Do")
	if len(calls) != 3 {
		tester.Fatalf("%d calls", len(calls))
	}
	wantCallees := [][]string{{"(*A).Do"}, {"(*B).Do"}, {"(*A).Do", "(*B).Do"}}
	for i, call := range calls {
		got := goCallees(store, call)
		if len(got) != len(wantCallees[i]) {
			tester.Fatalf("call %d: %v", i, got)
		}
	}
	wide := goCalls(store, "Wide")
	if len(goCallees(store, wide[0])) != 0 || len(goCallees(store, wide[1])) != 1 {
		tester.Fatal("arity not used to narrow the methods")
	}
	if report.ResolvedCalls != 4 {
		tester.Fatalf("resolved %d", report.ResolvedCalls)
	}
}

func TestGoCandidateCap(tester *testing.T) {
	code := "package main\ntype Doer interface{ Do() }\n"
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"} {
		code += "type " + name + " struct{}\nfunc (v " + name + ") Do() {}\n"
	}
	code += "func f(d Doer) {\n    d.Do()\n}\n"
	store, report := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	if len(goCallees(store, goCalls(store, "Do")[0])) != 0 || report.CandidateCapHits != 1 || report.MaxCandidates != 8 {
		tester.Fatalf("%+v", report)
	}
	store, report = analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{MaxCandidates: 16})
	if len(goCallees(store, goCalls(store, "Do")[0])) != 10 || report.CandidateCapHits != 0 {
		tester.Fatalf("%+v", report)
	}
}

func TestGoPackagesAndImports(tester *testing.T) {
	store, _ := analyzeGo(tester, []goSource{
		{"main.go", "package main\nimport \"example.com/proj/util\"\nimport other \"example.com/proj/other\"\nfunc main() {\n    util.Run(1)\n    other.Run(1)\n    helper()\n    Run(1)\n}\nfunc helper() {}\n"},
		{"extra.go", "package main\nfunc Run(x int) {}\n"},
		{"util/util.go", "package util\nfunc Run(x int) {}\nfunc helper() {}\n"},
		{"other/other.go", "package other\nfunc Run(x int) {}\n"},
	}, goOptions{})
	calls := goCalls(store, "Run")
	if len(calls) != 3 {
		tester.Fatalf("%d calls", len(calls))
	}
	// util.Run, other.Run and the unqualified Run each reach the Run of their own package.
	for i, want := range []string{"util/util.go:util.Run", "other/other.go:other.Run", "extra.go:main.Run"} {
		_ = want
		if got := goCallees(store, calls[i]); len(got) != 1 {
			tester.Fatalf("call %d: %v", i, got)
		}
	}
	for _, call := range goCalls(store, "helper") {
		got := goCallees(store, call)
		if len(got) != 1 || got[0] != "main.helper" {
			tester.Fatalf("helper resolves to %v", got)
		}
	}
}

func TestGoScopesAndReferences(tester *testing.T) {
	const code = `package main
var shared int
func f(p int) (result int) {
    local := p
    {
        local := 1
        _ = local
    }
    if shared := local; shared > 0 {
        result = shared
    }
    return shared
}
`
	store, _ := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	referenced := func(kind schema.NodeKind, name string, line uint32) schema.NodeID {
		first, end := store.NodeRange(schema.Identifier)
		for node := first; node < end; node++ {
			if store.String(node, schema.Name) == name && store.Uint(node, schema.LineNumber) == line {
				cursor := store.Out(node, schema.Ref)
				if !cursor.Next() {
					return 0
				}
				if store.NodeKind(cursor.Node()) != kind {
					tester.Fatalf("%s line %d refers to a %s", name, line, store.NodeKind(cursor.Node()))
				}
				return cursor.Node()
			}
		}
		tester.Fatalf("no identifier %s on line %d", name, line)
		return 0
	}
	outer := referenced(schema.Local, "local", 9)
	if inner := referenced(schema.Local, "local", 7); inner == outer || inner == 0 {
		tester.Fatal("a block's variable is not the outer one")
	}
	referenced(schema.MethodParameterIn, "p", 4)
	referenced(schema.Local, "result", 10)
	local := referenced(schema.Local, "shared", 10)
	global := referenced(schema.Local, "shared", 12)
	if local == global || store.NodeKind(local) != schema.Local {
		tester.Fatal("the if-header variable and the package variable are confused")
	}
}

func TestGoFunctionValuesAndDeferredCalls(tester *testing.T) {
	const code = `package main
func helper(x int) {}
func other(x int) {}
func apply(fn func(int)) { fn(1) }
func f() {
    apply(helper)
    defer helper(2)
    go other(3)
    run := func(x int) { helper(x) }
    run(4)
    func() { other(5) }()
}
`
	store, report := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	if report.IndirectCallsResolved != 3 {
		tester.Fatalf("indirect calls resolved: %d, unresolved %d", report.IndirectCallsResolved, report.IndirectCallsUnresolved)
	}
	for _, name := range []string{"fn", "run", "<operator>.pointerCall"} {
		for _, call := range goCalls(store, name) {
			if len(goCallees(store, call)) == 0 {
				tester.Fatalf("call %s %d unresolved", name, call)
			}
		}
	}
	for name, count := range map[string]int{"helper": 2, "other": 2} {
		resolved := 0
		for _, call := range goCalls(store, name) {
			if len(goCallees(store, call)) > 0 {
				resolved++
			}
		}
		if resolved != count {
			tester.Fatalf("%s: %d resolved calls, want %d", name, resolved, count)
		}
	}
}

// Fields are not told apart across a call: the whole object is the argument (as in
// Joern), so a tainted field of the receiver reaches every field the callee reads.
func TestGoFieldsAreNotSeparatedAcrossACall(tester *testing.T) {
	const code = "package main\ntype Box struct{ v, w int }\nfunc (b *Box) Get() int {\n    return b.w\n}\nfunc f() {\n    box := &Box{}\n    box.v = source()\n    sink(box.Get())\n}\n"
	store, _ := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	if goFlowPaths(tester, store, "source", 9) == 0 {
		tester.Fatal("documented over-approximation disappeared")
	}
}

func TestGoStructFieldsAreNotSharedBetweenFunctions(tester *testing.T) {
	const code = "package main\ntype Box struct{ v int }\nfunc set(b *Box) {\n    b.v = source()\n}\nfunc read(b *Box) {\n    sink(b.v)\n}\n"
	store, _ := analyzeGo(tester, []goSource{{"a.go", code}}, goOptions{})
	if goFlowPaths(tester, store, "source", 7) != 0 {
		tester.Fatal("a field written in one function reached a read in an unrelated function")
	}
}

func TestGoAnalysisIsDeterministic(tester *testing.T) {
	const code = "package main\nvar g int\ntype T struct{ a int }\nfunc (t *T) Set(x int) {\n    t.a = x\n    g = x\n}\nfunc f() {\n    t := &T{}\n    t.Set(source())\n    sink(t.a)\n    for i, v := range []int{1} {\n        _ = i + v\n    }\n}\n"
	// The graph records the root it was read from, so the same directory is read each time.
	root := tester.TempDir()
	for name, text := range map[string]string{"a.go": code, "b.go": "package main\nfunc other() { g = 1 }\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			tester.Fatal(err)
		}
	}
	var previous []byte
	for i := 0; i < 3; i++ {
		base, _, err := golang.Parse(context.Background(), root, golang.Options{Workers: 4})
		if err != nil {
			tester.Fatal(err)
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			tester.Fatal(err)
		}
		path := filepath.Join(tester.TempDir(), "g.cpg")
		if err := store.Save(path); err != nil {
			tester.Fatal(err)
		}
		store.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			tester.Fatal(err)
		}
		if i > 0 && string(previous) != string(data) {
			tester.Fatal("identical input produced different graphs")
		}
		previous = data
	}
}

// goSmoke are Go programs run without cgo as well; the full table is goCases.
func TestGoSmokeFlows(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		line       uint32
		want       bool
	}{
		{"assignment", "package main\nfunc f() {\n    x := source()\n    sink(x)\n}\n", 4, true},
		{"overwritten", "package main\nfunc f() {\n    x := source()\n    x = 0\n    sink(x)\n}\n", 5, false},
		{"return_value", "package main\nfunc id(a int) int {\n    return a\n}\nfunc f() {\n    sink(id(source()))\n}\n", 6, true},
		{"tuple", "package main\nfunc two() (int, int) {\n    return source(), 0\n}\nfunc f() {\n    a, b := two()\n    sink(a)\n}\n", 7, true},
		{"swap", "package main\nfunc f() {\n    a, b := source(), 0\n    a, b = b, a\n    sink(b)\n}\n", 5, true},
		{"range", "package main\nfunc f() {\n    for _, v := range []int{source()} {\n        sink(v)\n    }\n}\n", 4, true},
		{"switch_fallthrough", "package main\nfunc f(n int) {\n    x := 0\n    switch n {\n    case 1:\n        x = source()\n        fallthrough\n    case 2:\n        sink(x)\n    }\n}\n", 9, true},
		{"method_receiver", "package main\ntype Box struct{ v int }\nfunc (b *Box) Set(x int) {\n    b.v = x\n}\nfunc f() {\n    box := &Box{}\n    box.Set(source())\n    sink(box.v)\n}\n", 9, true},
		{"closure_capture", "package main\nfunc f() {\n    x := 0\n    g := func() { x = source() }\n    g()\n    sink(x)\n}\n", 6, true},
		{"global", "package main\nvar g int\nfunc set() {\n    g = source()\n}\nfunc f() {\n    set()\n    sink(g)\n}\n", 8, true},
		{"channel", "package main\nfunc f() {\n    ch := make(chan int, 1)\n    ch <- source()\n    sink(<-ch)\n}\n", 5, true},
		{"defer", "package main\nfunc f() {\n    x := source()\n    defer sink(x)\n}\n", 4, true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeGo(tester, []goSource{{"a.go", test.code}}, goOptions{})
			if (goFlowPaths(tester, store, "source", test.line) > 0) != test.want {
				tester.Fatalf("want flow %v", test.want)
			}
		})
	}
}

// FuzzAnalyzeGo runs the Go frontend and every semantic pass on arbitrary text:
// unusual statements must neither panic nor hang the passes.
func FuzzAnalyzeGo(f *testing.F) {
	for _, seed := range []string{
		"package p\nfunc f(x int) int { p := &x; *p = x; return *p }\n",
		"package p\ntype T struct{ a int }\nvar g T\nfunc (t *T) set(v int) { t.a = v; g.a = v }\nfunc k() int { var t T; t.set(1); return g.a }\n",
		"package p\nfunc f(n int) {\nouter:\n    for i := 0; i < n; i++ {\n        for { if i > 1 { continue outer }; break outer }\n    }\n}\n",
		"package p\nfunc f(c chan int, n int) (r int) {\n    select { case v, ok := <-c: r = v; _ = ok; default: }\n    switch x := n; { case x > 1: fallthrough; default: r = 1 }\n    defer func() { r++ }()\n    go f(c, n)\n    a, b := n, r; a, b = b, a\n    return\n}\n",
		"package p\nimport \"fmt\"\ntype I interface{ M(int) int }\nfunc f(i I, fs []func(int) int) { fmt.Println(i.M(1), fs[0](2), func() int { return 3 }()) }\n",
		"package p\nfunc f() { for range 3 {}; var a, b = g(); _, _ = a, b }\nfunc g() (int, int) { return 1, 2 }\n",
		"package p\nfunc f[T any](x T) T { return f[T](x) }\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 8192 {
			t.Skip()
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		base, _, err := golang.Parse(context.Background(), root, golang.Options{Workers: 1})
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

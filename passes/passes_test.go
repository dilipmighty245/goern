//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/python"
	"goern/passes"
	"goern/query/taint"
	"goern/semantics"
)

func analyze(tester testing.TB, source string) *graph.Graph {
	tester.Helper()
	filename := filepath.Join(tester.TempDir(), "sample.py")
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), filename, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}
func find(tester testing.TB, store *graph.Graph, kind schema.NodeKind, name string, line uint32) schema.NodeID {
	tester.Helper()
	first, end := store.NodeRange(kind)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == name && (line == 0 || store.Uint(node, schema.LineNumber) == line) {
			return node
		}
	}
	tester.Fatalf("missing %s %s line %d", kind, name, line)
	return 0
}
func sinkArgument(tester testing.TB, store *graph.Graph, line uint32) schema.NodeID {
	call := find(tester, store, schema.Call, "sink", line)
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		if store.Int(cursor.Node(), schema.ArgumentIndex) == 1 {
			return cursor.Node()
		}
	}
	tester.Fatal("missing argument")
	return 0
}
func flow(tester testing.TB, store *graph.Graph, source, sink schema.NodeID) taint.Result {
	tester.Helper()
	result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{source}, taint.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	return result
}
func TestKillsJoinsLoopsAndNoImplicitTaint(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sink       uint32
		want       bool
	}{
		{"alias", "def run():\n    value = source()\n    copy = value\n    sink(copy)\n", 4, true},
		{"kill", "def run():\n    value = source()\n    value = 'safe'\n    sink(value)\n", 4, false},
		{"branch_join", "def run(flag):\n    value = source()\n    if flag:\n        value = 'safe'\n    sink(value)\n", 5, true},
		{"both_branches_kill", "def run(flag):\n    value = source()\n    if flag:\n        value = 'safe'\n    else:\n        value = 'also safe'\n    sink(value)\n", 7, false},
		{"control_only", "def run():\n    value = source()\n    if value:\n        other = 'safe'\n    else:\n        other = 'safe too'\n    sink(other)\n", 7, false},
		{"loop", "def run(items):\n    value = source()\n    for item in items:\n        value = value + item\n    sink(value)\n", 5, true},
		{"unreachable", "def run():\n    value = source()\n    return 0\n    sink(value)\n", 4, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store := analyze(tester, test.code)
			result := flow(tester, store, find(tester, store, schema.Call, "source", 2), sinkArgument(tester, store, test.sink))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%+v want %v", result, test.want)
			}
		})
	}
}
func TestContextSensitiveCallsAndKeywordArguments(tester *testing.T) {
	code := "def echo(value):\n    return value\ndef constant(value):\n    return 'safe'\ndef run():\n    data = source()\n    safe = echo('safe')\n    unsafe = echo(value=data)\n    sanitized = constant(data)\n    sink(safe)\n    sink(unsafe)\n    sink(sanitized)\n"
	store := analyze(tester, code)
	source := find(tester, store, schema.Call, "source", 6)
	for _, test := range []struct {
		line uint32
		want bool
	}{{10, false}, {11, true}, {12, false}} {
		result := flow(tester, store, source, sinkArgument(tester, store, test.line))
		if (len(result.Paths) > 0) != test.want {
			tester.Fatalf("line %d: %+v", test.line, result)
		}
	}
}
func TestHelperSinkAndImportReexport(tester *testing.T) {
	root := tester.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dependency"), 0700); err != nil {
		tester.Fatal(err)
	}
	files := []struct{ name, code string }{{"app.py", "import dependency as dep\ndef helper(value):\n    sink(value)\ndef run():\n    value = source()\n    helper(value)\n    dep.forward(value)\n"}, {"dependency/__init__.py", "from .api import forward\n"}, {"dependency/api.py", "def forward(value):\n    sink(value)\n"}}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(root, file.name), []byte(file.code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := python.Parse(context.Background(), root, python.Options{Workers: 2})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	defer store.Close()
	if report.ResolvedCalls != 2 {
		tester.Fatalf("resolved calls: %+v", report)
	}
	source := find(tester, store, schema.Call, "source", 5)
	for _, line := range []uint32{2, 3} {
		if result := flow(tester, store, source, sinkArgument(tester, store, line)); len(result.Paths) == 0 {
			tester.Fatalf("helper sink %d unreachable: %+v", line, result)
		}
	}
}
func TestControlDependenceOnBranchAndMerge(tester *testing.T) {
	store := analyze(tester, "def run(flag):\n    if flag:\n        yes()\n    else:\n        no()\n    merged()\n")
	first, end := store.NodeRange(schema.ControlStructure)
	var control schema.NodeID
	for node := first; node < end; node++ {
		if store.String(node, schema.ControlStructureType) == "IF" {
			control = node
		}
	}
	cursor := store.Out(control, schema.CDG)
	targets := make(map[schema.NodeID]bool)
	for cursor.Next() {
		targets[cursor.Node()] = true
	}
	if !targets[find(tester, store, schema.Call, "yes", 3)] || !targets[find(tester, store, schema.Call, "no", 5)] || targets[find(tester, store, schema.Call, "merged", 6)] {
		tester.Fatalf("CDG targets: %v", targets)
	}
}

func TestSemanticsOverrideAndReenrichment(tester *testing.T) {
	store := analyze(tester, "def clean(value):\n    return value\ndef run():\n    value = source()\n    sink(clean(value))\n")
	rules, err := semantics.Load(strings.NewReader(`{"version":1,"functions":[{"name":"clean","flows":[]}]}`), "json")
	if err != nil {
		tester.Fatal(err)
	}
	modeled, _, err := passes.Run(context.Background(), store, passes.Options{Semantics: rules})
	if err != nil {
		tester.Fatal(err)
	}
	defer modeled.Close()
	source := find(tester, modeled, schema.Call, "source", 4)
	sink := sinkArgument(tester, modeled, 5)
	if result := flow(tester, modeled, source, sink); len(result.Paths) != 0 {
		tester.Fatal("empty summary did not suppress return taint")
	}
	restored, _, err := passes.Run(context.Background(), modeled, passes.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	defer restored.Close()
	if result := flow(tester, restored, source, sink); len(result.Paths) == 0 {
		tester.Fatal("removing summary did not restore body analysis")
	}
}

func TestBudgetFailureKeepsBaseGraph(tester *testing.T) {
	filename := filepath.Join(tester.TempDir(), "large.py")
	source := "def handler():\n"
	for i := 0; i < 100; i++ {
		source += "    value = input()\n"
	}
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), filename, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	defer base.Close()
	count := base.NodeCount()
	enriched, _, err := passes.Run(context.Background(), base, passes.Options{MaxMethodBytes: 1024})
	if err == nil || enriched != nil || base.NodeCount() != count {
		tester.Fatalf("non-atomic budget failure: %v", err)
	}
	if _, err := passes.ReadProvenance(base); err == nil {
		tester.Fatal("failed overlay was published")
	}
	enriched, _, err = passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	defer enriched.Close()
}

func TestStaticMethodAndUnusualReceiverName(tester *testing.T) {
	store := analyze(tester, "class Handler:\n    @staticmethod\n    def echo(self):\n        return self\n    def forward(receiver, value):\n        return value\ndef run():\n    value = source()\n    handler = Handler()\n    sink(Handler.echo(value))\n    sink(handler.forward(value))\n")
	source := find(tester, store, schema.Call, "source", 8)
	for _, line := range []uint32{10, 11} {
		result := flow(tester, store, source, sinkArgument(tester, store, line))
		if len(result.Paths) != 1 {
			tester.Fatalf("line %d: %+v", line, result)
		}
	}
}
func BenchmarkPythonDataFlow(basis *testing.B) {
	filename := filepath.Join(basis.TempDir(), "sample.py")
	os.WriteFile(filename, []byte("def run(flag):\n    value = source()\n    if flag:\n        value = value + 'suffix'\n    sink(value)\n"), 0600)
	basis.ReportAllocs()
	basis.ResetTimer()
	for basis.Loop() {
		base, _, err := python.Parse(context.Background(), filename, python.Options{Workers: 1})
		if err != nil {
			basis.Fatal(err)
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			base.Close()
			basis.Fatal(err)
		}
		store.Close()
	}
}

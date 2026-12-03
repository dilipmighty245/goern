//go:build cgo

package passes_test

import (
	"context"
	"testing"

	"goern/cpg/schema"
	"goern/query/taint"
)

func TestFrontierIsAContextFreeOverApproximationOfTheSearch(tester *testing.T) {
	// The value enters pass() from one call and the result of the other call
	// is the sink: a matched search rejects the route, the closure keeps it.
	code := "def pass_through(item):\n    return item\n" +
		"def run():\n    tainted = pass_through(source())\n    sink(pass_through('constant'))\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	source, sink := lastCall(store, "source"), sinkArgument(tester, store, 5)
	closure, err := taint.Frontier(context.Background(), store, []schema.NodeID{sink})
	if err != nil {
		tester.Fatal(err)
	}
	path := closure.Path(source)
	if len(path) == 0 || path[0] != source || path[len(path)-1] != sink {
		tester.Fatalf("closure path=%v", path)
	}
	if paths := flow(tester, store, source, sink).Paths; len(paths) != 0 {
		tester.Fatalf("matched search found %d paths through mismatched contexts", len(paths))
	}
	if len(closure.Frontier) == 0 {
		tester.Fatal("closure has no end nodes")
	}
}

func TestFrontierExcludesWhatNothingFlowsTo(tester *testing.T) {
	code := "def run():\n    data = source()\n    sink('constant')\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	closure, err := taint.Frontier(context.Background(), store, []schema.NodeID{sinkArgument(tester, store, 3)})
	if err != nil {
		tester.Fatal(err)
	}
	if closure.Path(lastCall(store, "source")) != nil {
		tester.Fatal("source is in the closure of an unrelated sink")
	}
}

//go:build cgo

package taint_test

import (
	"context"
	"errors"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/python"
	"goern/passes"
	"goern/query"
	"goern/query/taint"
	"os"
	"path/filepath"
	"testing"
)

func fixture(tester testing.TB) (*graph.Graph, schema.NodeID, schema.NodeID) {
	tester.Helper()
	filename := filepath.Join(tester.TempDir(), "flow.py")
	os.WriteFile(filename, []byte("def handler():\n    value = source()\n    alias = value\n    sink(alias)\n"), 0600)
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
	sources, _ := query.Select(context.Background(), store, query.Selector{Kind: schema.Call, Name: "source"}, 10)
	sinks, _ := query.Select(context.Background(), store, query.Selector{Kind: schema.Call, Name: "sink"}, 10)
	cursor := store.Out(sinks[0], schema.Argument)
	cursor.Next()
	return store, sources[0], cursor.Node()
}
func TestTaintBudgetsCancellationAndDuplicateSinks(tester *testing.T) {
	store, source, sink := fixture(tester)
	for _, limits := range []taint.Options{{MaxStates: 1}, {MaxDepth: 1}} {
		result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{source}, limits)
		if err != nil || !result.Truncated {
			tester.Fatalf("budget: %+v %v", result, err)
		}
	}
	if _, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{source}, taint.Options{MaxScratchBytes: 1024}); err == nil {
		tester.Fatal("scratch budget ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := taint.ReachableByFlows(ctx, store, []schema.NodeID{sink}, []schema.NodeID{source}, taint.Options{}); !errors.Is(err, context.Canceled) {
		tester.Fatal(err)
	}
	result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink, sink}, []schema.NodeID{source}, taint.Options{})
	if err != nil || len(result.Paths) != 1 || !result.Paths[0].IntermediateValues {
		tester.Fatalf("dedup/classification: %+v %v", result, err)
	}
}
func BenchmarkBackwardTaint(basis *testing.B) {
	store, source, sink := fixture(basis)
	basis.ReportAllocs()
	basis.ResetTimer()
	for basis.Loop() {
		result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, []schema.NodeID{source}, taint.Options{})
		if err != nil || len(result.Paths) != 1 {
			basis.Fatalf("%+v %v", result, err)
		}
	}
}

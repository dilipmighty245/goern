//go:build cgo

package taint_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend/python"
	"goern/passes"
	"goern/query"
	"goern/query/taint"
)

// starvationFixture has a heavy sink whose search costs far more states than the budget of the
// tests, followed by a light sink that one assignment separates from a source.
func starvationFixture(tester testing.TB) (store *graph.Graph, heavy, light, sources []schema.NodeID) {
	tester.Helper()
	var code strings.Builder
	code.WriteString("def handler():\n    v0 = source()\n")
	for step := 1; step <= 40; step++ {
		fmt.Fprintf(&code, "    v%d = v%d\n", step, step-1)
	}
	code.WriteString("    heavy(v40)\n    other = source()\n    light(other)\n")
	filename := filepath.Join(tester.TempDir(), "starve.py")
	if err := os.WriteFile(filename, []byte(code.String()), 0600); err != nil {
		tester.Fatal(err)
	}
	base, _, err := python.Parse(context.Background(), filename, python.Options{Workers: 1})
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err = passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	argument := func(name string) []schema.NodeID {
		calls, err := query.Select(context.Background(), store, query.Selector{Kind: schema.Call, Name: name}, 10)
		if err != nil || len(calls) != 1 {
			tester.Fatalf("%s: %v %v", name, calls, err)
		}
		cursor := store.Out(calls[0], schema.Argument)
		for cursor.Next() {
			if store.Int(cursor.Node(), schema.ArgumentIndex) > 0 {
				return []schema.NodeID{cursor.Node()}
			}
		}
		tester.Fatalf("%s has no argument", name)
		return nil
	}
	sources, err = query.Select(context.Background(), store, query.Selector{Kind: schema.Call, Name: "source"}, 10)
	if err != nil || len(sources) != 2 {
		tester.Fatalf("sources: %v %v", sources, err)
	}
	return store, argument("heavy"), argument("light"), sources
}

func reaches(result taint.Result, sink schema.NodeID) bool {
	for _, path := range result.Paths {
		if path.Nodes[len(path.Nodes)-1] == sink {
			return true
		}
	}
	return false
}

func TestBatchedFlowsGiveEachBatchItsOwnBudget(tester *testing.T) {
	store, heavy, light, sources := starvationFixture(tester)
	sinks := append(append([]schema.NodeID(nil), heavy...), light...)
	options := taint.Options{MaxStates: 30}

	shared, err := taint.ReachableByFlows(context.Background(), store, sinks, sources, options)
	if err != nil || !shared.Truncated || reaches(shared, light[0]) || shared.Batches != 1 {
		tester.Fatalf("a shared budget must be spent by the heavy sink before the light one: %+v %v", shared, err)
	}

	options.BatchSize = 1
	batched, err := taint.ReachableByFlows(context.Background(), store, sinks, sources, options)
	if err != nil || !reaches(batched, light[0]) || reaches(batched, heavy[0]) {
		tester.Fatalf("batched: want the light sink found and the heavy one not: %+v %v", batched, err)
	}
	if batched.Batches != 2 || batched.TruncatedBatches != 1 || !batched.Truncated || len(batched.Reasons) != 1 || batched.Reasons[0] != "states" {
		tester.Fatalf("batched truncation accounting: %+v", batched)
	}

	options.MaxStates = 0
	whole, err := taint.ReachableByFlows(context.Background(), store, sinks, sources, options)
	if err != nil || whole.Truncated || !reaches(whole, heavy[0]) || !reaches(whole, light[0]) {
		tester.Fatalf("with the default budget both sinks are reached: %+v %v", whole, err)
	}
}

func TestBatchedFlowsMatchUnbatchedWhenNothingIsTruncated(tester *testing.T) {
	store, heavy, light, sources := starvationFixture(tester)
	sinks := append(append([]schema.NodeID(nil), heavy...), light...)
	single, err := taint.ReachableByFlows(context.Background(), store, sinks, sources, taint.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	for _, size := range []int{1, 2, 7} {
		batched, err := taint.ReachableByFlows(context.Background(), store, sinks, sources, taint.Options{BatchSize: size})
		if err != nil || batched.Truncated || len(batched.Paths) != len(single.Paths) || batched.Visited != single.Visited {
			tester.Fatalf("batch size %d: %+v vs %+v (%v)", size, batched, single, err)
		}
	}
	if err := taint.ValidateOptions(taint.Options{BatchSize: -1}); err == nil {
		tester.Fatal("a negative batch size must be rejected")
	}
}

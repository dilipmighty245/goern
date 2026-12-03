//go:build cgo

package passes_test

import (
	"context"
	"testing"

	"goern/cpg/schema"
	"goern/query/taint"
)

// Joern's TaskSolver continues past a source into its parents, so a source that
// lies upstream of another source is reported as well (Case 1 of results()).
func TestSearchContinuesPastASource(tester *testing.T) {
	code := "def run():\n    first = source()\n    second = other(first)\n    sink(second)\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	sink := sinkArgument(tester, store, 4)
	sources := []schema.NodeID{lastCall(store, "source"), lastCall(store, "other")}
	result, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, sources, taint.Options{})
	if err != nil {
		tester.Fatal(err)
	}
	reached := map[schema.NodeID]bool{}
	for _, path := range result.Paths {
		reached[path.Nodes[0]] = true
	}
	if !reached[sources[0]] || !reached[sources[1]] {
		tester.Fatalf("reached %v of %v", reached, sources)
	}
	one, err := taint.ReachableByFlows(context.Background(), store, []schema.NodeID{sink}, sources[:1], taint.Options{})
	if err != nil || len(one.Paths) == 0 {
		tester.Fatalf("single source: %v %d", err, len(one.Paths))
	}
}

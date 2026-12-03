package graph

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"goern/cpg/schema"
)

func TestCSRMatchesReferenceWithInterleavedKinds(tester *testing.T) {
	builder := NewBuilder(Options{})
	random := rand.New(rand.NewPCG(7, 29))
	kinds := [...]schema.NodeKind{schema.Call, schema.Identifier, schema.Local, schema.Method}
	for i := 0; i < 257; i++ {
		addNode(tester, builder, kinds[random.IntN(len(kinds))])
	}
	type referenceEdge struct {
		source Handle
		target Handle
		kind   schema.EdgeKind
		value  string
	}
	var reference []referenceEdge
	for i := 0; i < 8000; i++ {
		edge := referenceEdge{source: Handle(random.IntN(257) + 1), target: Handle(random.IntN(257) + 1),
			kind: schema.EdgeKind(random.IntN(4) + 1)}
		if i > 100 && i%3 != 0 {
			edge.value = fmt.Sprintf("variable-%d", random.IntN(7))
		}
		require(tester, builder.AddEdgeWithProperty(edge.kind, edge.source, edge.target, edge.value))
		reference = append(reference, edge)
	}
	graph, mapping, err := builder.Freeze()
	require(tester, err)
	defer graph.Close()
	require(tester, graph.validateEdges())
	type pair struct {
		target schema.NodeID
		value  string
	}
	compare := func(left, right pair) int {
		if left.target < right.target {
			return -1
		}
		if left.target > right.target {
			return 1
		}
		if left.value < right.value {
			return -1
		}
		if left.value > right.value {
			return 1
		}
		return 0
	}
	for handle := Handle(1); handle <= 257; handle++ {
		for kind := schema.EdgeKind(1); kind <= schema.CDG; kind++ {
			var expected, actual []pair
			for _, edge := range reference {
				if edge.source == handle && edge.kind == kind {
					expected = append(expected, pair{mapping.Resolve(edge.target), edge.value})
				}
			}
			cursor := graph.Out(mapping.Resolve(handle), kind)
			for cursor.Next() {
				actual = append(actual, pair{cursor.Node(), graph.InternedString(cursor.Property())})
			}
			slices.SortFunc(expected, compare)
			slices.SortFunc(actual, compare)
			if !reflect.DeepEqual(expected, actual) {
				tester.Fatalf("CSR mismatch at handle=%d kind=%s", handle, kind)
			}
		}
	}
}

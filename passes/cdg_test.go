package passes

import (
	"context"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"math/rand/v2"
	"testing"
)

func TestPostDominatorsAgainstSetOracle(tester *testing.T) {
	random := rand.New(rand.NewPCG(71, 23))
	for iteration := 0; iteration < 50; iteration++ {
		builder := graph.NewBuilder(graph.Options{})
		handles := make([]graph.Handle, 9)
		for position := range handles {
			kind := schema.Call
			if position == 0 {
				kind = schema.Method
			}
			if position == 8 {
				kind = schema.MethodReturn
			}
			handles[position], _ = builder.AddNode(kind)
		}
		base, ids, err := builder.Freeze()
		if err != nil {
			tester.Fatal(err)
		}
		nodes := make([]schema.NodeID, len(handles))
		for position, handle := range handles {
			nodes[position] = ids.Resolve(handle)
		}
		var pairs []uint64
		successors := make([][]int, len(nodes))
		for source := 0; source < 8; source++ {
			for target := 0; target < 9; target++ {
				if target == 8 || random.IntN(5) == 0 {
					pairs = append(pairs, analysis.Pair(nodes[source], nodes[target]))
					successors[source] = append(successors[source], target)
				}
			}
		}
		owner, exit := make([]schema.NodeID, 10), make([]schema.NodeID, 10)
		for _, node := range nodes {
			owner[node] = nodes[0]
		}
		exit[nodes[0]] = nodes[8]
		overlay, _ := graph.NewOverlay(base, schema.CDG)
		runner := &runner{ctx: context.Background(), store: base, index: &analysis.Index{Owner: owner, Exit: exit, Methods: []schema.NodeID{nodes[0]}}, overlay: overlay, cfg: analysis.BuildRelation(base.NodeCount(), pairs), options: Options{MaxEdges: 10000}}
		runner.controlDependence()
		if runner.err != nil {
			tester.Fatal(runner.err)
		}
		store, err := overlay.Commit(context.Background())
		if err != nil {
			tester.Fatal(err)
		}
		postdom := make([]uint16, len(nodes))
		for position := range postdom {
			postdom[position] = (1 << 9) - 1
		}
		postdom[8] = 1 << 8
		changed := true
		for changed {
			changed = false
			for source := 0; source < 8; source++ {
				value := uint16((1 << 9) - 1)
				for _, target := range successors[source] {
					value &= postdom[target]
				}
				value |= 1 << uint(source)
				if value != postdom[source] {
					postdom[source] = value
					changed = true
				}
			}
		}
		for source := 0; source < 8; source++ {
			actual := make(map[schema.NodeID]bool)
			cursor := store.Out(nodes[source], schema.CDG)
			for cursor.Next() {
				actual[cursor.Node()] = true
			}
			for target := 0; target < 9; target++ {
				expected := false
				if len(successors[source]) > 1 && (source == target || postdom[source]&(1<<uint(target)) == 0) {
					for _, successor := range successors[source] {
						if postdom[successor]&(1<<uint(target)) != 0 {
							expected = true
						}
					}
				}
				if actual[nodes[target]] != expected {
					tester.Fatalf("iteration %d CDG %d -> %d: got %v want %v", iteration, source, target, actual[nodes[target]], expected)
				}
			}
		}
		store.Close()
	}
}

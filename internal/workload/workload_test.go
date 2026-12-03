package workload

import (
	"testing"

	"goern/cpg/schema"
)

func TestWorkloadShape(tester *testing.T) {
	const nodes = 23
	store, err := Build(nodes)
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()
	stats := store.Stats()
	if stats.Nodes != nodes || stats.Edges != nodes*5 || stats.Strings != 7 || stats.PropertyBytes != nodes*33 {
		tester.Fatalf("workload shape changed: %+v", stats)
	}
	for id := schema.NodeID(1); id <= nodes; id++ {
		for _, kind := range []schema.EdgeKind{schema.AST, schema.CFG, schema.ReachingDef, schema.CDG, schema.CallEdge} {
			cursor := store.Out(id, kind)
			if cursor.Count() != 1 || !cursor.Next() || cursor.Node() == 0 || cursor.Node() > nodes {
				tester.Fatal("missing workload row")
			}
			if kind == schema.ReachingDef && store.InternedString(cursor.Property()) != "input" {
				tester.Fatal("missing edge properties")
			}
		}
	}
	if Touch(store) == 0 {
		tester.Fatal("empty traversal checksum")
	}
	if _, err := Build(0); err == nil {
		tester.Fatal("empty workload accepted")
	}
}

package passes

import (
	"context"
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"testing"
)

// TestDominanceDiamond builds a small diamond CFG:
//
//	method -> entry -> {left, right} -> join -> exit
//
// and checks the immediate dominator and immediate post-dominator of every node.
func TestDominanceDiamond(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	names := []string{"method", "entry", "left", "right", "join", "exit"}
	handles := make([]graph.Handle, len(names))
	for position, name := range names {
		kind := schema.Call
		switch name {
		case "method":
			kind = schema.Method
		case "exit":
			kind = schema.MethodReturn
		}
		handles[position], _ = builder.AddNode(kind)
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	nodes := make(map[string]schema.NodeID, len(names))
	for position, name := range names {
		nodes[name] = ids.Resolve(handles[position])
	}
	edges := [][2]string{
		{"method", "entry"},
		{"entry", "left"},
		{"entry", "right"},
		{"left", "join"},
		{"right", "join"},
		{"join", "exit"},
	}
	var pairs []uint64
	for _, edge := range edges {
		pairs = append(pairs, analysis.Pair(nodes[edge[0]], nodes[edge[1]]))
	}
	owner, exit := make([]schema.NodeID, int(base.NodeCount())+1), make([]schema.NodeID, int(base.NodeCount())+1)
	for _, node := range nodes {
		owner[node] = nodes["method"]
	}
	exit[nodes["method"]] = nodes["exit"]
	overlay, err := graph.NewOverlay(base, schema.Dominate, schema.PostDominate)
	if err != nil {
		tester.Fatal(err)
	}
	runner := &runner{
		ctx:     context.Background(),
		store:   base,
		index:   &analysis.Index{Owner: owner, Exit: exit, Methods: []schema.NodeID{nodes["method"]}},
		overlay: overlay,
		cfg:     analysis.BuildRelation(base.NodeCount(), pairs),
		options: Options{MaxEdges: 10000},
	}
	runner.dominance()
	if runner.err != nil {
		tester.Fatal(runner.err)
	}
	store, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()

	immediateDominator := map[string]string{
		"entry": "method",
		"left":  "entry",
		"right": "entry",
		"join":  "entry",
		"exit":  "join",
	}
	for name, expected := range immediateDominator {
		cursor := store.Out(nodes[name], schema.Dominate)
		var got []schema.NodeID
		for cursor.Next() {
			got = append(got, cursor.Node())
		}
		if len(got) != 1 || got[0] != nodes[expected] {
			tester.Fatalf("DOMINATE %s: got %v want [%s]", name, got, expected)
		}
	}
	if cursor := store.Out(nodes["method"], schema.Dominate); cursor.Count() != 0 {
		tester.Fatalf("DOMINATE method: root must have no immediate dominator")
	}

	immediatePostDominator := map[string]string{
		"method": "entry",
		"entry":  "join",
		"left":   "join",
		"right":  "join",
		"join":   "exit",
	}
	for name, expected := range immediatePostDominator {
		cursor := store.Out(nodes[name], schema.PostDominate)
		var got []schema.NodeID
		for cursor.Next() {
			got = append(got, cursor.Node())
		}
		if len(got) != 1 || got[0] != nodes[expected] {
			tester.Fatalf("POST_DOMINATE %s: got %v want [%s]", name, got, expected)
		}
	}
	if cursor := store.Out(nodes["exit"], schema.PostDominate); cursor.Count() != 0 {
		tester.Fatalf("POST_DOMINATE exit: root must have no immediate post-dominator")
	}
}

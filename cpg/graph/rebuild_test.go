package graph

import (
	"testing"

	"goern/cpg/schema"
)

func buildRebuildFixture(tester *testing.T) (*Graph, Handle, Handle) {
	builder := NewBuilder(Options{})
	methodNode, err := builder.AddNode(schema.Method)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(methodNode, schema.FullName, "pkg.Method"); err != nil {
		tester.Fatal(err)
	}
	callNode, err := builder.AddNode(schema.Call)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdgeWithProperty(schema.AST, methodNode, callNode, "child"); err != nil {
		tester.Fatal(err)
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	return base, Handle(ids.Resolve(methodNode)), Handle(ids.Resolve(callNode))
}

// TestRebuildPreservesContent rebuilds a graph with no new nodes or edges and
// checks that node count, properties and edges are unchanged.
func TestRebuildPreservesContent(tester *testing.T) {
	base, methodID, callID := buildRebuildFixture(tester)
	defer base.Close()

	rebuilder, err := Rebuild(base, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	rebuilt, ids, err := rebuilder.Builder().Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	defer rebuilt.Close()

	if rebuilt.NodeCount() != base.NodeCount() {
		tester.Fatalf("NodeCount: got %d want %d", rebuilt.NodeCount(), base.NodeCount())
	}

	newMethod := ids.Resolve(rebuilder.Old(schema.NodeID(methodID)))
	newCall := ids.Resolve(rebuilder.Old(schema.NodeID(callID)))
	if rebuilt.NodeKind(newMethod) != schema.Method {
		tester.Fatalf("restaged method has kind %v want Method", rebuilt.NodeKind(newMethod))
	}
	if rebuilt.NodeKind(newCall) != schema.Call {
		tester.Fatalf("restaged call has kind %v want Call", rebuilt.NodeKind(newCall))
	}
	if got := rebuilt.String(newMethod, schema.FullName); got != "pkg.Method" {
		tester.Fatalf("FullName: got %q want %q", got, "pkg.Method")
	}

	cursor := rebuilt.Out(newMethod, schema.AST)
	var targets []schema.NodeID
	for cursor.Next() {
		targets = append(targets, cursor.Node())
		if got := rebuilt.InternedString(cursor.Property()); got != "child" {
			tester.Fatalf("AST edge property: got %q want %q", got, "child")
		}
	}
	if len(targets) != 1 || targets[0] != newCall {
		tester.Fatalf("AST targets: got %v want [%d]", targets, newCall)
	}
}

// TestRebuildAddsNewNodesAndEdges adds a node and an edge connecting it to a
// restaged base-graph node, and checks that both old and new content resolve
// correctly after Freeze.
func TestRebuildAddsNewNodesAndEdges(tester *testing.T) {
	base, methodID, _ := buildRebuildFixture(tester)
	defer base.Close()

	rebuilder, err := Rebuild(base, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	builder := rebuilder.Builder()
	newCall, err := builder.AddNode(schema.Call)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(newCall, schema.FullName, "pkg.NewCall"); err != nil {
		tester.Fatal(err)
	}
	oldMethod := rebuilder.Old(schema.NodeID(methodID))
	if err := builder.AddEdge(schema.AST, oldMethod, newCall); err != nil {
		tester.Fatal(err)
	}

	rebuilt, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	defer rebuilt.Close()

	if want := base.NodeCount() + 1; rebuilt.NodeCount() != want {
		tester.Fatalf("NodeCount: got %d want %d", rebuilt.NodeCount(), want)
	}

	resolvedMethod := ids.Resolve(oldMethod)
	resolvedNewCall := ids.Resolve(newCall)
	if got := rebuilt.String(resolvedNewCall, schema.FullName); got != "pkg.NewCall" {
		tester.Fatalf("FullName: got %q want %q", got, "pkg.NewCall")
	}

	cursor := rebuilt.Out(resolvedMethod, schema.AST)
	var targets []schema.NodeID
	for cursor.Next() {
		targets = append(targets, cursor.Node())
	}
	if len(targets) != 2 {
		tester.Fatalf("AST targets from method: got %v want 2 edges (old call + new call)", targets)
	}
	var sawNewCall bool
	for _, target := range targets {
		if target == resolvedNewCall {
			sawNewCall = true
		}
	}
	if !sawNewCall {
		tester.Fatalf("AST targets from method: got %v want new call %d among them", targets, resolvedNewCall)
	}
}

// TestRebuildRejectsClosedGraph confirms Rebuild refuses a closed base graph
// instead of reading from freed state.
func TestRebuildRejectsClosedGraph(tester *testing.T) {
	base, _, _ := buildRebuildFixture(tester)
	base.Close()

	if _, err := Rebuild(base, Options{}); err != ErrClosed {
		tester.Fatalf("Rebuild on closed graph: got err %v want %v", err, ErrClosed)
	}
}

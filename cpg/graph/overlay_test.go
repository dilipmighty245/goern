package graph_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func TestOverlayOwnershipAndPersistence(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	source, _ := builder.AddNode(schema.Call)
	target, _ := builder.AddNode(schema.Method)
	if err := builder.SetString(source, schema.Name, "before"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, target, source); err != nil {
		tester.Fatal(err)
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	sourceID, targetID := ids.Resolve(source), ids.Resolve(target)
	path := filepath.Join(tester.TempDir(), "base.cpg")
	if err := base.Save(path); err != nil {
		tester.Fatal(err)
	}
	base.Close()
	base, err = graph.Open(path)
	if err != nil {
		tester.Fatal(err)
	}
	defer base.Close()
	overlay, err := graph.NewOverlay(base, schema.CallEdge)
	if err != nil {
		tester.Fatal(err)
	}
	value, err := overlay.Intern("after")
	if err != nil {
		tester.Fatal(err)
	}
	if err := overlay.SetStringID(sourceID, schema.Name, value); err != nil {
		tester.Fatal(err)
	}
	if base.String(sourceID, schema.Name) != "before" {
		tester.Fatal("input changed before commit")
	}
	for range 2 {
		if err := overlay.AddEdge(schema.CallEdge, sourceID, targetID, value); err != nil {
			tester.Fatal(err)
		}
	}
	result, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	defer result.Close()
	if base.NodeCount() != 0 {
		tester.Fatal("commit did not consume input")
	}
	if err := base.Close(); err != nil {
		tester.Fatal(err)
	}
	if result.String(sourceID, schema.Name) != "after" {
		tester.Fatal("property lost after ownership transfer")
	}
	cursor := result.Out(sourceID, schema.CallEdge)
	if cursor.Count() != 1 || !cursor.Next() || cursor.Node() != targetID || result.InternedString(cursor.Property()) != "after" {
		tester.Fatal("overlay edge mismatch")
	}
	ast := result.Out(targetID, schema.AST)
	if ast.Count() != 1 {
		tester.Fatal("unmodified relation lost")
	}
	output := filepath.Join(tester.TempDir(), "enriched.cpg")
	if err := result.Save(output); err != nil {
		tester.Fatal(err)
	}
	loaded, err := graph.Open(output)
	if err != nil {
		tester.Fatal(err)
	}
	defer loaded.Close()
	loadedEdges := loaded.Out(sourceID, schema.CallEdge)
	if loaded.String(sourceID, schema.Name) != "after" || loadedEdges.Count() != 1 {
		tester.Fatal("overlay persistence")
	}
}

func TestOverlayAbortAndCanceledCommit(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	node, _ := builder.AddNode(schema.Call)
	builder.SetString(node, schema.Name, "original")
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	defer base.Close()
	overlay, _ := graph.NewOverlay(base, schema.CFG)
	if err := overlay.AddEdge(schema.CallEdge, ids.Resolve(node), ids.Resolve(node), 0); err == nil {
		tester.Fatal("undeclared relation accepted")
	}
	value, _ := overlay.Intern("replacement")
	overlay.SetStringID(ids.Resolve(node), schema.Name, value)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if result, err := overlay.Commit(ctx); result != nil || !errors.Is(err, context.Canceled) {
		tester.Fatalf("canceled commit: %v", err)
	}
	overlay.Abort()
	if base.String(ids.Resolve(node), schema.Name) != "original" {
		tester.Fatal("canceled transaction changed input")
	}
	if _, err := overlay.Commit(context.Background()); !errors.Is(err, graph.ErrClosed) {
		tester.Fatalf("reuse: %v", err)
	}
}

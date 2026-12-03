package passes

import (
	"context"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// buildEvalTypeGraph creates a graph with the specified nodes. Each node gets
// TypeFullName set when typeFull is non-empty. Returns the frozen graph and the
// resolved NodeIDs in the same order as the input slice.
func buildEvalTypeGraph(tester *testing.T, nodes []struct {
	kind     schema.NodeKind
	typeFull string
}) (*graph.Graph, []schema.NodeID) {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})
	handles := make([]graph.Handle, len(nodes))
	for i, n := range nodes {
		h, err := builder.AddNode(n.kind)
		if err != nil {
			tester.Fatal(err)
		}
		if n.typeFull != "" {
			if err := builder.SetString(h, schema.TypeFullName, n.typeFull); err != nil {
				tester.Fatal(err)
			}
		}
		handles[i] = h
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	resolved := make([]schema.NodeID, len(handles))
	for i, h := range handles {
		resolved[i] = ids.Resolve(h)
	}
	return base, resolved
}

// collectTypeNodes returns a full→NodeID map for all schema.Type nodes in store.
func collectTypeNodes(store *graph.Graph) map[string]schema.NodeID {
	result := make(map[string]schema.NodeID)
	first, end := store.NodeRange(schema.Type)
	for id := first; id < end; id++ {
		if full := store.String(id, schema.FullName); full != "" {
			result[full] = id
		}
	}
	return result
}

// evalTypeEdgesFrom returns all schema.EvalType edge targets from source.
func evalTypeEdgesFrom(store *graph.Graph, source schema.NodeID) []schema.NodeID {
	cursor := store.Out(source, schema.EvalType)
	var got []schema.NodeID
	for cursor.Next() {
		got = append(got, cursor.Node())
	}
	return got
}

// runEvalType calls addTypeStubs then runs runner.evalType on base, returning
// the committed result graph.
func runEvalType(tester *testing.T, base *graph.Graph, language string) *graph.Graph {
	tester.Helper()
	augmented, _, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if augmented != base {
		tester.Cleanup(func() { augmented.Close() })
		base = augmented
	}
	index, err := analysis.NewIndex(context.Background(), base)
	if err != nil {
		tester.Fatal(err)
	}
	overlay, err := graph.NewOverlay(base, schema.EvalType)
	if err != nil {
		tester.Fatal(err)
	}
	runner := &runner{
		ctx:      context.Background(),
		store:    base,
		index:    index,
		overlay:  overlay,
		language: language,
		options:  Options{MaxEdges: 10000},
	}
	runner.evalType()
	if runner.err != nil {
		tester.Fatal(runner.err)
	}
	store, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}

// --- addTypeStubs unit tests ---

func TestAddTypeStubsNoneNeeded(tester *testing.T) {
	// Graph with one Identifier node TypeFullName "pkg.Foo" and an existing
	// Type node FullName "pkg.Foo" — addTypeStubs must short-circuit.
	builder := graph.NewBuilder(graph.Options{})
	h, err := builder.AddNode(schema.Identifier)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(h, schema.TypeFullName, "pkg.Foo"); err != nil {
		tester.Fatal(err)
	}
	th, err := builder.AddNode(schema.Type)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(th, schema.FullName, "pkg.Foo"); err != nil {
		tester.Fatal(err)
	}
	base, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer when no stubs needed")
	}
	if count != 0 {
		tester.Fatalf("count: got %d want 0", count)
	}
}

func TestAddTypeStubsCreatesTypeNode(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Local, "pkg.Bar"},
	})
	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got == base {
		tester.Fatal("expected new graph pointer when stubs needed")
	}
	tester.Cleanup(func() { got.Close() })
	if count != 1 {
		tester.Fatalf("count: got %d want 1", count)
	}
	types := collectTypeNodes(got)
	node, ok := types["pkg.Bar"]
	if !ok {
		tester.Fatalf("Type node pkg.Bar not found; got %v", types)
	}
	if name := got.String(node, schema.Name); name != "Bar" {
		tester.Fatalf("Name: got %q want %q", name, "Bar")
	}
	if tdFull := got.String(node, schema.TypeDeclFullName); tdFull != "pkg.Bar" {
		tester.Fatalf("TypeDeclFullName: got %q want %q", tdFull, "pkg.Bar")
	}
}

func TestAddTypeStubsDeduplication(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "pkg.Baz"},
		{schema.Identifier, "pkg.Baz"},
	})
	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	if count != 1 {
		tester.Fatalf("count: got %d want 1", count)
	}
	types := collectTypeNodes(got)
	if len(types) != 1 {
		tester.Fatalf("Type node count: got %d want 1; %v", len(types), types)
	}
	if _, ok := types["pkg.Baz"]; !ok {
		tester.Fatalf("Type node pkg.Baz not found; got %v", types)
	}
}

func TestAddTypeStubsMultipleKinds(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "a.X"},
		{schema.Local, "b.Y"},
		{schema.Call, "c.Z"},
	})
	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	if count != 3 {
		tester.Fatalf("count: got %d want 3", count)
	}
	types := collectTypeNodes(got)
	for _, full := range []string{"a.X", "b.Y", "c.Z"} {
		if _, ok := types[full]; !ok {
			tester.Fatalf("Type node %q not found; got %v", full, types)
		}
	}
}

func TestAddTypeStubsSentinelsSkipped(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "ANY"},
		{schema.Identifier, "<operator>.plus"},
		{schema.Local, "<unresolvedNamespace>"},
		{schema.Local, "<unresolvedNamespace>.pkg"},
		{schema.Call, ""},
	})
	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer when only sentinels/empty present")
	}
	if count != 0 {
		tester.Fatalf("count: got %d want 0", count)
	}
}

func TestAddTypeStubsTypeRefNotScanned(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.TypeRef, "pkg.ShouldBeIgnored"},
	})
	got, count, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer; TypeRef nodes are not scanned")
	}
	if count != 0 {
		tester.Fatalf("count: got %d want 0", count)
	}
}

func TestAddTypeStubsDeterminism(tester *testing.T) {
	build := func() *graph.Graph {
		b, _ := buildEvalTypeGraph(tester, []struct {
			kind     schema.NodeKind
			typeFull string
		}{
			{schema.Local, "z.Z"},
			{schema.Local, "a.A"},
			{schema.Local, "m.M"},
		})
		return b
	}

	base1 := build()
	got1, count1, err := addTypeStubs(base1)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got1.Close() })

	base2 := build()
	got2, count2, err := addTypeStubs(base2)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got2.Close() })

	if count1 != count2 {
		tester.Fatalf("non-deterministic counts: %d vs %d", count1, count2)
	}

	types1 := collectTypeNodes(got1)
	types2 := collectTypeNodes(got2)
	for full := range types1 {
		if _, ok := types2[full]; !ok {
			tester.Fatalf("run2 missing Type node %q", full)
		}
	}
	for full := range types2 {
		if _, ok := types1[full]; !ok {
			tester.Fatalf("run1 missing Type node %q", full)
		}
	}

	// Nodes must appear in sorted order in NodeRange(schema.Type).
	var names1 []string
	first, end := got1.NodeRange(schema.Type)
	for id := first; id < end; id++ {
		if full := got1.String(id, schema.FullName); full != "" {
			names1 = append(names1, full)
		}
	}
	for i := 1; i < len(names1); i++ {
		if names1[i] < names1[i-1] {
			tester.Fatalf("Type nodes not in sorted order: %v", names1)
		}
	}
}

func TestAddTypeStubsIdempotent(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Local, "pkg.Foo"},
	})
	got1, count1, err := addTypeStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got1.Close() })
	if count1 == 0 {
		tester.Fatal("first run: expected at least one Type node added")
	}

	got2, count2, err := addTypeStubs(got1)
	if err != nil {
		tester.Fatal(err)
	}
	if got2 != got1 {
		got2.Close()
		tester.Fatal("second run: expected same graph pointer (idempotent)")
	}
	if count2 != 0 {
		tester.Fatalf("second run count: got %d want 0", count2)
	}
}

// --- runner.evalType unit tests ---

func TestEvalTypeBasicLocal(tester *testing.T) {
	base, ids := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Local, "pkg.Foo"},
	})
	store := runEvalType(tester, base, languageC)
	types := collectTypeNodes(store)
	typeNode, ok := types["pkg.Foo"]
	if !ok {
		tester.Fatal("Type node pkg.Foo not found after evalType")
	}
	// NodeIDs shift after addTypeStubs rebuilds the graph; find the Local by scanning.
	var localID schema.NodeID
	first, end := store.NodeRange(schema.Local)
	for id := first; id < end; id++ {
		if store.String(id, schema.TypeFullName) == "pkg.Foo" {
			localID = id
			break
		}
	}
	if localID == 0 {
		tester.Fatalf("Local node with TypeFullName pkg.Foo not found (original id %d)", ids[0])
	}
	edges := evalTypeEdgesFrom(store, localID)
	if len(edges) != 1 || edges[0] != typeNode {
		tester.Fatalf("EVAL_TYPE edges from Local: got %v want [%d]", edges, typeNode)
	}
}

func TestEvalTypeMultipleSourceKinds(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "pkg.T"},
		{schema.Call, "pkg.T"},
		{schema.Literal, "pkg.T"},
		{schema.MethodReturn, "pkg.T"},
		{schema.MethodParameterIn, "pkg.T"},
		{schema.MethodParameterOut, "pkg.T"},
		{schema.Member, "pkg.T"},
	})
	store := runEvalType(tester, base, languageC)
	types := collectTypeNodes(store)
	typeNode, ok := types["pkg.T"]
	if !ok {
		tester.Fatal("Type node pkg.T not found")
	}

	sourceKinds := []schema.NodeKind{
		schema.Identifier, schema.Call, schema.Literal,
		schema.MethodReturn, schema.MethodParameterIn, schema.MethodParameterOut,
		schema.Member,
	}
	totalEdges := 0
	for _, kind := range sourceKinds {
		first, end := store.NodeRange(kind)
		for id := first; id < end; id++ {
			if store.String(id, schema.TypeFullName) == "pkg.T" {
				edges := evalTypeEdgesFrom(store, id)
				if len(edges) != 1 || edges[0] != typeNode {
					tester.Fatalf("kind %v id %d: EVAL_TYPE edges: got %v want [%d]", kind, id, edges, typeNode)
				}
				totalEdges++
			}
		}
	}
	if totalEdges != 7 {
		tester.Fatalf("total EVAL_TYPE edges: got %d want 7", totalEdges)
	}
}

func TestEvalTypeTypeRefExcluded(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.TypeRef, "pkg.T"},
		{schema.Identifier, "pkg.T"},
	})
	store := runEvalType(tester, base, languageC)

	// TypeRef must have no outgoing EVAL_TYPE edges.
	first, end := store.NodeRange(schema.TypeRef)
	for id := first; id < end; id++ {
		if edges := evalTypeEdgesFrom(store, id); len(edges) != 0 {
			tester.Fatalf("TypeRef %d: expected no EVAL_TYPE edges, got %v", id, edges)
		}
	}

	// Identifier must have exactly one EVAL_TYPE edge.
	var identEdges int
	first, end = store.NodeRange(schema.Identifier)
	for id := first; id < end; id++ {
		identEdges += len(evalTypeEdgesFrom(store, id))
	}
	if identEdges != 1 {
		tester.Fatalf("Identifier EVAL_TYPE edges: got %d want 1", identEdges)
	}
}

func TestEvalTypeSentinelSkipped(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "ANY"},
		{schema.Local, "<operator>.cast"},
	})
	store := runEvalType(tester, base, languageC)

	if types := collectTypeNodes(store); len(types) != 0 {
		tester.Fatalf("expected no Type nodes for sentinels; got %v", types)
	}
	first, end := store.NodeRange(schema.Identifier)
	for id := first; id < end; id++ {
		if edges := evalTypeEdgesFrom(store, id); len(edges) != 0 {
			tester.Fatalf("Identifier %d: unexpected EVAL_TYPE edges %v", id, edges)
		}
	}
	first, end = store.NodeRange(schema.Local)
	for id := first; id < end; id++ {
		if edges := evalTypeEdgesFrom(store, id); len(edges) != 0 {
			tester.Fatalf("Local %d: unexpected EVAL_TYPE edges %v", id, edges)
		}
	}
}

func TestEvalTypeEmptySkipped(tester *testing.T) {
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Call, ""},
	})
	store := runEvalType(tester, base, languageC)

	if types := collectTypeNodes(store); len(types) != 0 {
		tester.Fatalf("expected no Type nodes for empty TypeFullName; got %v", types)
	}
	first, end := store.NodeRange(schema.Call)
	for id := first; id < end; id++ {
		if edges := evalTypeEdgesFrom(store, id); len(edges) != 0 {
			tester.Fatalf("Call %d: unexpected EVAL_TYPE edges %v", id, edges)
		}
	}
}

func TestEvalTypeMissingTypeNodeDefensive(tester *testing.T) {
	// addTypeStubs is NOT called; Type nodes are absent. evalType must not crash.
	base, _ := buildEvalTypeGraph(tester, []struct {
		kind     schema.NodeKind
		typeFull string
	}{
		{schema.Identifier, "pkg.X"},
	})
	index, err := analysis.NewIndex(context.Background(), base)
	if err != nil {
		tester.Fatal(err)
	}
	overlay, err := graph.NewOverlay(base, schema.EvalType)
	if err != nil {
		tester.Fatal(err)
	}
	runner := &runner{
		ctx:      context.Background(),
		store:    base,
		index:    index,
		overlay:  overlay,
		language: languageC,
		options:  Options{MaxEdges: 10000},
	}
	runner.evalType()
	if runner.err != nil {
		tester.Fatalf("unexpected error: %v", runner.err)
	}
	store, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })

	first, end := store.NodeRange(schema.Identifier)
	for id := first; id < end; id++ {
		if edges := evalTypeEdgesFrom(store, id); len(edges) != 0 {
			tester.Fatalf("Identifier %d: expected no EVAL_TYPE edges (no Type nodes), got %v", id, edges)
		}
	}
}

// TestEvalTypeRunIntegration exercises the full passes.Run pipeline on a minimal
// C graph with a Local node whose TypeFullName is "int".
func TestEvalTypeRunIntegration(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	meta, err := builder.AddNode(schema.MetaData)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(meta, schema.Language, languageC); err != nil {
		tester.Fatal(err)
	}

	method, err := builder.AddNode(schema.Method)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.FullName, "main"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.Name, "main"); err != nil {
		tester.Fatal(err)
	}

	ret, err := builder.AddNode(schema.MethodReturn)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ret, schema.TypeFullName, "int"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, ret); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, ret); err != nil {
		tester.Fatal(err)
	}

	local, err := builder.AddNode(schema.Local)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(local, schema.TypeFullName, "int"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, local); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, local); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	_ = ids

	result, report, err := Run(context.Background(), base, Options{MaxEdges: 100_000})
	if err != nil {
		tester.Fatalf("passes.Run: %v", err)
	}
	tester.Cleanup(func() { result.Close() })

	if report.TypeNodes < 1 {
		tester.Fatalf("TypeNodes: got %d want >= 1", report.TypeNodes)
	}
	if report.EvalTypeEdges < 1 {
		tester.Fatalf("EvalTypeEdges: got %d want >= 1", report.EvalTypeEdges)
	}

	// Result graph must contain a Type node with FullName "int".
	types := collectTypeNodes(result)
	intTypeNode, ok := types["int"]
	if !ok {
		tester.Fatalf("Type node with FullName \"int\" not found in result graph; types: %v", types)
	}

	// The Local node must have an outgoing EVAL_TYPE edge to the "int" Type node.
	var localFound bool
	first, end := result.NodeRange(schema.Local)
	for id := first; id < end; id++ {
		if result.String(id, schema.TypeFullName) == "int" {
			edges := evalTypeEdgesFrom(result, id)
			if len(edges) != 1 || edges[0] != intTypeNode {
				tester.Fatalf("Local EVAL_TYPE edges: got %v want [%d]", edges, intTypeNode)
			}
			localFound = true
		}
	}
	if !localFound {
		tester.Fatal("Local node with TypeFullName \"int\" not found in result graph")
	}
}

package query_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
)

func callPathGraph(tester *testing.T) *graph.Graph {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})
	add := func(kind schema.NodeKind) graph.Handle {
		node, err := builder.AddNode(kind)
		if err != nil {
			tester.Fatal(err)
		}
		return node
	}
	set := func(node graph.Handle, key schema.StringProperty, value string) {
		if err := builder.SetString(node, key, value); err != nil {
			tester.Fatal(err)
		}
	}
	edge := func(kind schema.EdgeKind, source, target graph.Handle) {
		if err := builder.AddEdge(kind, source, target); err != nil {
			tester.Fatal(err)
		}
	}
	method := func(name, annotationName string) graph.Handle {
		node := add(schema.Method)
		set(node, schema.FullName, name)
		if annotationName != "" {
			annotation := add(schema.Annotation)
			set(annotation, schema.FullName, annotationName)
			edge(schema.AST, node, annotation)
		}
		return node
	}
	first := method("one.App.entry:void()", "GetMapping")
	second := method("two.App.entry:void()", "custom.GetMapping")
	helper := method("one.App.helper:void()", "")
	call := func(owner graph.Handle, target string, resolved graph.Handle) {
		node := add(schema.Call)
		set(node, schema.MethodFullName, target)
		edge(schema.Contains, owner, node)
		if resolved != 0 {
			edge(schema.CallEdge, node, resolved)
		}
	}
	call(first, "one.App.helper:void()", helper)
	call(second, "one.App.helper:void()", 0)
	call(helper, "lib.Logger.warn:void()", 0)
	call(helper, "lib.Logger.error:void()", 0)
	reference := add(schema.MethodRef)
	set(reference, schema.MethodFullName, "one.App.helper:void()")
	edge(schema.Contains, second, reference)
	store, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}

func callPathOptions() query.CallPathOptions {
	return query.CallPathOptions{SinkFullNameRegex: "lib[.]Logger[.].*", MaxDepth: 6, MaxEdges: 100, MaxStates: 100, MaxPaths: 100}
}

func TestCallPathsDoNotInventInvocationEdges(tester *testing.T) {
	store := callPathGraph(tester)
	options := callPathOptions()
	result, err := query.BuildCallPaths(context.Background(), store, options)
	if err != nil {
		tester.Fatal(err)
	}
	if result.EntryPoints != 1 || len(result.Paths) != 2 || result.Truncated {
		tester.Fatalf("only the simple annotation is a candidate entry, not custom.GetMapping: %+v", result)
	}
	for _, path := range result.Paths {
		if path.EntryPoint.Evidence != "annotation-name-only" || len(path.Steps) != 2 {
			tester.Fatalf("candidate evidence: %+v", path)
		}
	}
	options.EntryFullNameRegex = "two[.]App[.]entry:.*"
	result, err = query.BuildCallPaths(context.Background(), store, options)
	if err != nil || len(result.Paths) != 0 || result.Truncated || result.EntryPoints != 1 {
		tester.Fatalf("an inferred intermediate name and a function reference are not invocation edges: %+v, %v", result, err)
	}
	options.EntryFullNameRegex = "one[.]App[.]entry:void"
	result, err = query.BuildCallPaths(context.Background(), store, options)
	if err != nil || result.EntryPoints != 0 || len(result.Paths) != 0 {
		tester.Fatalf("entry regex must match the whole signature: %+v, %v", result, err)
	}
}

func TestCallPathsCancellationAndExactBounds(tester *testing.T) {
	store := callPathGraph(tester)
	options := callPathOptions()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := query.BuildCallPaths(ctx, store, options); !errors.Is(err, context.Canceled) {
		tester.Fatalf("canceled query: %v", err)
	}
	options.MaxPaths = 2
	options.MaxDepth = 2
	result, err := query.BuildCallPaths(context.Background(), store, options)
	if err != nil || result.Truncated || len(result.Paths) != 2 {
		tester.Fatalf("exact path/depth caps with no further paths are complete: %+v, %v", result, err)
	}
	options.MaxDepth = 1
	result, err = query.BuildCallPaths(context.Background(), store, options)
	if err != nil || !result.Truncated || !slices.Contains(result.Reasons, "depth") || len(result.Paths) != 0 {
		tester.Fatalf("depth bound before the selected entry: %+v, %v", result, err)
	}
	options.SinkFullNameRegex = "absent"
	result, err = query.BuildCallPaths(context.Background(), store, options)
	if err != nil || result.Truncated || len(result.Paths) != 0 || result.SinkSites != 0 {
		tester.Fatalf("no matching sink is an empty result, not an error: %+v, %v", result, err)
	}
}

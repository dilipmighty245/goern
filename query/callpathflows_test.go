package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"goern/cpg/schema"
	"goern/query"
	"goern/query/taint"
)

func TestCallPathFlowsEmptySelectionAndCancellation(tester *testing.T) {
	store := callPathGraph(tester)
	paths, err := query.BuildCallPaths(context.Background(), store, callPathOptions())
	if err != nil {
		tester.Fatal(err)
	}
	options := query.CallPathFlowOptions{SourceKind: schema.Call, SourceCodeRegex: ".*", SinkArgument: 99}
	if err := query.CorrelateCallPathFlows(context.Background(), store, &paths, options); err != nil {
		tester.Fatal(err)
	}
	if paths.Flow.NoArgumentPaths != 2 || !paths.Flow.SelectionComplete || paths.Flow.Truncated {
		tester.Fatalf("a known missing argument must not be invented: %+v", paths.Flow)
	}
	options.SourceKind = schema.MethodParameterIn
	if err := query.CorrelateCallPathFlows(context.Background(), store, &paths, options); err != nil {
		tester.Fatal(err)
	}
	if paths.Flow.NoSourcePaths != 2 || paths.Flow.NoArgumentPaths != 0 {
		tester.Fatalf("repeated correlation must reset the summary: %+v", paths.Flow)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	if err := query.CorrelateCallPathFlows(ctx, store, &paths, options); err != nil || !paths.Flow.Truncated || paths.Flow.NotEstablishedPaths != 2 || paths.Flow.SelectionComplete {
		tester.Fatalf("a deadline before source selection must not claim absence: %+v, %v", paths.Flow, err)
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if err := query.CorrelateCallPathFlows(canceled, store, &paths, options); !errors.Is(err, context.Canceled) {
		tester.Fatalf("explicit cancellation must propagate: %v", err)
	}
}

func TestCallPathFlowOptionsRejectInvalidSelections(tester *testing.T) {
	for _, options := range []query.CallPathFlowOptions{
		{SourceKind: schema.Literal, SourceCodeRegex: ".*"},
		{SourceKind: schema.Call},
		{SourceKind: schema.Call, SourceCodeRegex: "["},
		{SourceKind: schema.Call, SourceName: "source", SinkArgument: -1},
		{SourceKind: schema.Call, SourceName: "source", Traversal: taint.Options{MaxStates: -1}},
		{SourceKind: schema.Call, SourceName: "source", Traversal: taint.Options{BatchSize: 1}},
	} {
		if err := query.ValidateCallPathFlowOptions(options); err == nil {
			tester.Fatalf("accepted invalid flow selection: %+v", options)
		}
	}
}

// Command goern-measure reports counts and data-flow results of a Goern graph in
// the shape of joern_measure.sc, for evaluation/compare/compare.py.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/query/taint"
)

type flowSpec struct {
	Source   string `json:"source"`
	Sink     string `json:"sink"`
	Argument int32  `json:"argument"`
}

type flowResult struct {
	Source        string   `json:"source"`
	Sink          string   `json:"sink"`
	Argument      int32    `json:"argument"`
	Sources       int      `json:"sources"`
	SinkArguments int      `json:"sinkArguments"`
	Paths         int      `json:"paths"`
	Truncated     bool     `json:"truncated"`
	Pairs         []string `json:"pairs"`
	Millis        float64  `json:"millis"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	graphPath := flag.String("graph", "", "Goern graph")
	specPath := flag.String("spec", "", "JSON {\"flows\": [{source, sink, argument}]}")
	outputPath := flag.String("output", "", "output JSON")
	flag.Parse()
	if *graphPath == "" || *specPath == "" || *outputPath == "" {
		return fmt.Errorf("require -graph, -spec and -output")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	store, err := graph.Open(*graphPath)
	if err != nil {
		return err
	}
	defer store.Close()
	count := func(kind schema.NodeKind) int {
		first, end := store.NodeRange(kind)
		return int(end - first)
	}
	calls, operators, withName := 0, 0, 0
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		calls++
		if strings.HasPrefix(store.String(call, schema.Name), "<operator>.") {
			operators++
		} else {
			withName++
		}
	}
	counts := map[string]any{
		"nodes": store.NodeCount(), "edges": store.EdgeCount(), "files": count(schema.File), "methods": count(schema.Method),
		"typeDecls": count(schema.TypeDecl), "calls": calls, "operatorCalls": operators, "identifiers": count(schema.Identifier),
		"locals": count(schema.Local), "parameters": count(schema.MethodParameterIn), "controlStructures": count(schema.ControlStructure),
		"literals": count(schema.Literal), "unknown": count(schema.Unknown),
	}
	data, err := os.ReadFile(*specPath)
	if err != nil {
		return err
	}
	var spec struct {
		Flows []flowSpec `json:"flows"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return err
	}
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return err
	}
	_ = index
	named := func(pattern string) ([]schema.NodeID, error) {
		expression, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil {
			return nil, err
		}
		var found []schema.NodeID
		first, end := store.NodeRange(schema.Call)
		for call := first; call < end; call++ {
			if expression.MatchString(store.String(call, schema.Name)) {
				found = append(found, call)
			}
		}
		return found, nil
	}
	where := func(id schema.NodeID) string {
		return fmt.Sprintf("%s:%d", store.String(id, schema.Filename), store.Uint(id, schema.LineNumber))
	}
	var flows []flowResult
	for _, item := range spec.Flows {
		started := time.Now()
		sources, err := named(item.Source)
		if err != nil {
			return err
		}
		sinkCalls, err := named(item.Sink)
		if err != nil {
			return err
		}
		var sinks []schema.NodeID
		for _, call := range sinkCalls {
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				if store.Int(cursor.Node(), schema.ArgumentIndex) == item.Argument {
					sinks = append(sinks, cursor.Node())
				}
			}
		}
		result := flowResult{Source: item.Source, Sink: item.Sink, Argument: item.Argument, Sources: len(sources), SinkArguments: len(sinks)}
		if len(sources) > 0 && len(sinks) > 0 {
			// Sinks are searched in batches so that the query scratch stays bounded.
			seen := map[string]bool{}
			for start := 0; start < len(sinks); start += 50 {
				batch := sinks[start:min(len(sinks), start+50)]
				found, err := taint.ReachableByFlows(ctx, store, batch, sources, taint.Options{MaxScratchBytes: 1 << 30, MaxPaths: 10000, MaxStates: 5000000})
				if err != nil {
					return fmt.Errorf("%s -> %s: %w", item.Source, item.Sink, err)
				}
				result.Paths += len(found.Paths)
				result.Truncated = result.Truncated || found.Truncated
				for _, path := range found.Paths {
					if len(path.Nodes) > 0 {
						seen[where(path.Nodes[0])+" -> "+where(path.Nodes[len(path.Nodes)-1])] = true
					}
				}
			}
			for pair := range seen {
				result.Pairs = append(result.Pairs, pair)
			}
			sort.Strings(result.Pairs)
		}
		result.Millis = float64(time.Since(started).Microseconds()) / 1000
		flows = append(flows, result)
	}
	encoded, err := json.MarshalIndent(map[string]any{"counts": counts, "flows": flows}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*outputPath, encoded, 0o600)
}

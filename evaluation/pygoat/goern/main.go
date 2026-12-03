// Command goern-evaluate runs the pinned PyGoat case inventory against a Goern
// graph. It never executes analyzed Python code or changes the target checkout.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/passes"
	"goern/query"
	"goern/query/taint"
)

type testCase struct {
	ID               string `json:"id"`
	Scope            string `json:"scope"`
	File             string `json:"file"`
	SourceLine       uint32 `json:"sourceLine"`
	SourceRegex      string `json:"sourceRegex"`
	SourceKind       string `json:"sourceKind"`
	SourceMethod     string `json:"sourceMethod"`
	SourceName       string `json:"sourceName"`
	SinkFile         string `json:"sinkFile"`
	SinkLine         uint32 `json:"sinkLine"`
	SinkName         string `json:"sinkName"`
	SinkArgument     int32  `json:"sinkArgument"`
	SinkArgumentName string `json:"sinkArgumentName"`
	Expectation      string `json:"expectation"`
	Shape            string `json:"shape"`
	Category         string `json:"category"`
}
type node struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Code    string   `json:"code"`
	Line    uint32   `json:"line"`
	File    string   `json:"file"`
	Method  string   `json:"method"`
	Callees []string `json:"calleeFullNames,omitempty"`
}
type path struct {
	Elements                      []node          `json:"elements"`
	DependencyPackages            []string        `json:"dependencyPackages"`
	ApplicationInterprocedural    bool            `json:"applicationInterprocedural"`
	ApplicationIntermediateValues bool            `json:"applicationIntermediateValues"`
	UncertainCalls                []schema.NodeID `json:"uncertainCalls,omitempty"`
	UnknownConstructs             []schema.NodeID `json:"unknownConstructs,omitempty"`
	CallSites                     []node          `json:"callSites,omitempty"`
	ArgumentFlowCalls             []node          `json:"argumentFlowCalls,omitempty"`
}
type caseResult struct {
	Case              testCase `json:"case"`
	SourceCount       int      `json:"sourceCount"`
	SinkCallCount     int      `json:"sinkCallCount"`
	SinkArgumentCount int      `json:"sinkArgumentCount"`
	Sources           []node   `json:"sources"`
	SinkCalls         []node   `json:"sinkCalls"`
	PathCount         int      `json:"pathCount"`
	ExportTruncated   bool     `json:"exportTruncated"`
	TruncationReasons []string `json:"truncationReasons,omitempty"`
	ElapsedMillis     float64  `json:"elapsedMillis"`
	Paths             []path   `json:"paths"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	graphPath := flag.String("graph", "", "Input Goern graph")
	casesPath := flag.String("cases", "evaluation/pygoat/cases.json", "Case inventory")
	outputPath := flag.String("output", "", "Output JSON")
	scope := flag.String("scope", "application", "application or with-dependencies")
	frontier := flag.Bool("frontier", false, "For cases with no paths, print where the context-free backward closure from the sinks ends")
	closureCase := flag.String("closure-case", "", "With -frontier, list every closure node of this case")
	callDepth := flag.Int("call-depth", 0, "Maximum nested call-site contexts (zero uses the engine default of 8)")
	nested := flag.Bool("nested-outputs", false, "Also follow what a callee stores into an argument inside an open call context")
	recursion := flag.String("recursion", "groups", "Recursion treatment of the search: groups, self or none")
	profile := flag.Bool("profile", false, "Print per-case search-state measurements to standard error")
	flag.Parse()
	if *graphPath == "" || *outputPath == "" || (*scope != "application" && *scope != "with-dependencies") {
		return fmt.Errorf("require -graph, -output and valid -scope")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	store, err := graph.Open(*graphPath)
	if err != nil {
		return err
	}
	defer store.Close()
	provenance, err := passes.ReadProvenance(store)
	if err != nil {
		return err
	}
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return err
	}
	describe := func(id schema.NodeID) node {
		item := node{ID: strconv.FormatUint(uint64(id), 10), Kind: store.NodeKind(id).String(), Code: store.String(id, schema.Code), Line: store.Uint(id, schema.LineNumber), File: store.String(id, schema.Filename), Method: store.String(index.Owner[id], schema.FullName)}
		cursor := store.Out(id, schema.CallEdge)
		for cursor.Next() {
			item.Callees = append(item.Callees, store.String(cursor.Node(), schema.FullName))
		}
		return item
	}
	data, err := os.ReadFile(*casesPath)
	if err != nil {
		return err
	}
	var cases []testCase
	if err := json.Unmarshal(data, &cases); err != nil {
		return err
	}
	results := make([]caseResult, 0, len(cases))
	for _, test := range cases {
		if *scope == "application" && test.Scope != "application" {
			continue
		}
		started := time.Now()
		selector := query.Selector{Kind: schema.Call, File: test.File, Line: test.SourceLine, CodeRegex: "^(?:" + test.SourceRegex + ")$"}
		if test.SourceKind == "parameter" {
			selector.CodeRegex = ""
			selector.Kind = schema.MethodParameterIn
			selector.Name = test.SourceName
			selector.Method = test.SourceMethod
			selector.Line = 0
		}
		if _, err := regexp.Compile(test.SourceRegex); err != nil {
			return err
		}
		sources, err := query.Select(ctx, store, selector, 10000)
		if err != nil {
			return err
		}
		sinkFile := test.SinkFile
		if sinkFile == "" {
			sinkFile = test.File
		}
		sinkCalls, err := query.Select(ctx, store, query.Selector{Kind: schema.Call, File: sinkFile, Line: test.SinkLine, Name: test.SinkName}, 10000)
		if err != nil {
			return err
		}
		var sinks []schema.NodeID
		for _, call := range sinkCalls {
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				argument := cursor.Node()
				if (test.SinkArgumentName != "" && store.String(argument, schema.ArgumentName) == test.SinkArgumentName) || (test.SinkArgumentName == "" && store.Int(argument, schema.ArgumentIndex) == test.SinkArgument) {
					sinks = append(sinks, argument)
				}
			}
		}
		options := taint.Options{MaxScratchBytes: 256 << 20, MaxCallDepth: *callDepth, NestedOutputArguments: *nested}
		switch *recursion {
		case "groups":
		case "self":
			options.Recursion = taint.RecursionSelf
		case "none":
			options.Recursion = taint.RecursionNone
		default:
			return fmt.Errorf("unknown -recursion %q", *recursion)
		}
		if *profile {
			options.Profile = &taint.Profile{}
		}
		flows, err := taint.ReachableByFlows(ctx, store, sinks, sources, options)
		if err != nil {
			return fmt.Errorf("%s: %w", test.ID, err)
		}
		if options.Profile != nil {
			if encoded, encodeErr := json.Marshal(options.Profile); encodeErr == nil {
				fmt.Fprintf(os.Stderr, "profile %s: %s\n", test.ID, encoded)
			}
		}
		if *frontier && len(flows.Paths) == 0 {
			closure, closureErr := taint.Frontier(ctx, store, sinks)
			if closureErr != nil {
				return fmt.Errorf("%s: %w", test.ID, closureErr)
			}
			inClosure := false
			for _, node := range closure.Nodes {
				for _, source := range sources {
					inClosure = inClosure || node == source
				}
			}
			fmt.Fprintf(os.Stderr, "frontier %s: closure=%d nodes, source in closure=%v, ends=%d\n", test.ID, len(closure.Nodes), inClosure, len(closure.Frontier))
			if *frontier && test.ID == *closureCase {
				for _, node := range closure.Nodes {
					d := describe(node)
					fmt.Fprintf(os.Stderr, "  node %s:%d %s %q\n", d.File, d.Line, d.Kind, d.Code)
				}
			}
			for _, source := range sources {
				for _, node := range closure.Path(source) {
					d := describe(node)
					fmt.Fprintf(os.Stderr, "  via %s:%d %s %q\n", d.File, d.Line, d.Kind, d.Code)
				}
			}
		}
		result := caseResult{Case: test, SourceCount: len(sources), SinkCallCount: len(sinkCalls), SinkArgumentCount: len(sinks), PathCount: len(flows.Paths), ExportTruncated: flows.Truncated, TruncationReasons: flows.Reasons, Paths: make([]path, 0, len(flows.Paths))}
		for _, source := range sources {
			result.Sources = append(result.Sources, describe(source))
		}
		for _, call := range sinkCalls {
			result.SinkCalls = append(result.SinkCalls, describe(call))
		}
		for _, flow := range flows.Paths {
			item := path{DependencyPackages: []string{}, UncertainCalls: flow.UncertainCalls, UnknownConstructs: flow.UnknownConstructs}
			for _, id := range flow.CallSites {
				item.CallSites = append(item.CallSites, describe(id))
			}
			packages := make(map[string]bool)
			methods := make(map[schema.NodeID]bool)
			for _, id := range flow.Nodes {
				element := describe(id)
				item.Elements = append(item.Elements, element)
				dependency := false
				for _, name := range []string{"requests", "urllib3"} {
					if strings.HasPrefix(element.File, name+"/") {
						packages[name] = true
						dependency = true
					}
				}
				if !dependency && index.Owner[id] != 0 {
					methods[index.Owner[id]] = true
				}
				if store.NodeKind(id) == schema.Call && strings.HasPrefix(store.String(id, schema.Name), "<operator>.assignment") {
					item.ApplicationIntermediateValues = true
				}
			}
			for name := range packages {
				item.DependencyPackages = append(item.DependencyPackages, name)
			}
			sort.Strings(item.DependencyPackages)
			item.ApplicationInterprocedural = len(methods) > 1
			for _, call := range flow.ArgumentFlows {
				item.ArgumentFlowCalls = append(item.ArgumentFlowCalls, describe(call))
			}
			result.Paths = append(result.Paths, item)
		}
		result.ElapsedMillis = float64(time.Since(started).Microseconds()) / 1000
		results = append(results, result)
		fmt.Printf("%s: sources=%d sinks=%d paths=%d truncated=%t\n", test.ID, len(sources), len(sinks), len(flows.Paths), flows.Truncated)
	}
	output, err := json.MarshalIndent(struct {
		Engine          string            `json:"engine"`
		Scope           string            `json:"scope"`
		Nodes           uint32            `json:"nodes"`
		Edges           uint32            `json:"edges"`
		Overlay         passes.Provenance `json:"overlay"`
		MaxCallDepth    int               `json:"maxCallDepth"`
		ExportPathLimit int               `json:"exportPathLimit"`
		Results         []caseResult      `json:"results"`
	}{"Goern", *scope, store.NodeCount(), store.EdgeCount(), provenance, 8, 200, results}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*outputPath, append(output, '\n'), 0600)
}

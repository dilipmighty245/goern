package query

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query/taint"
)

// CallPathFlowOptions selects sources within returned entry methods and arguments
// of their terminal sink symbols. SinkArgument zero selects all positive indexes.
type CallPathFlowOptions struct {
	SourceKind                  schema.NodeKind
	SourceName, SourceCodeRegex string
	SinkArgument                int32
	Traversal                   taint.Options
}

type CallPathFlowNode struct {
	Node schema.NodeID `json:"node"`
	Kind string        `json:"kind"`
	Code string        `json:"code"`
	File string        `json:"file,omitempty"`
	Line uint32        `json:"line,omitempty"`
}

// CallPathFlowWitness preserves the taint engine's path and reported assumptions.
// It relates an entry method and sink argument, not necessarily the displayed call route.
type CallPathFlowWitness struct {
	Source            CallPathFlowNode `json:"source"`
	SinkArgument      CallPathFlowNode `json:"sink_argument"`
	ArgumentIndex     int32            `json:"argument_index"`
	Nodes             []schema.NodeID  `json:"nodes"`
	CallSites         []schema.NodeID  `json:"call_sites,omitempty"`
	UncertainCalls    []schema.NodeID  `json:"uncertain_calls,omitempty"`
	ArgumentFlows     []schema.NodeID  `json:"argument_flows,omitempty"`
	UnknownConstructs []schema.NodeID  `json:"unknown_constructs,omitempty"`
}

type CallPathFlow struct {
	Status        string                `json:"status"`
	SourceCount   int                   `json:"source_count"`
	ArgumentCount int                   `json:"argument_count"`
	RouteVerified bool                  `json:"route_verified"`
	Truncated     bool                  `json:"truncated"`
	Reasons       []string              `json:"reasons,omitempty"`
	Witnesses     []CallPathFlowWitness `json:"witnesses,omitempty"`
}

type CallPathFlowSummary struct {
	Scope               string   `json:"scope"`
	SourceKind          string   `json:"source_kind"`
	SourceName          string   `json:"source_name,omitempty"`
	SourceCodeRegex     string   `json:"source_code_regex,omitempty"`
	SinkArgument        int32    `json:"sink_argument"`
	SelectionComplete   bool     `json:"selection_complete"`
	SourceCount         int      `json:"source_count"`
	SinkArgumentCount   int      `json:"sink_argument_count"`
	WitnessCount        int      `json:"witness_count"`
	PathsWithFlows      int      `json:"paths_with_flows"`
	NoFlowFoundPaths    int      `json:"no_flow_found_paths"`
	NotEstablishedPaths int      `json:"not_established_paths"`
	NoSourcePaths       int      `json:"no_selected_source_paths"`
	NoArgumentPaths     int      `json:"no_selected_argument_paths"`
	States              int      `json:"states"`
	Truncated           bool     `json:"truncated"`
	Reasons             []string `json:"reasons,omitempty"`
}

func ValidateCallPathFlowOptions(options CallPathFlowOptions) error {
	if options.SourceKind != schema.MethodParameterIn && options.SourceKind != schema.Call {
		return fmt.Errorf("query: flow source kind must be METHOD_PARAMETER_IN or CALL")
	}
	if options.SourceName == "" && options.SourceCodeRegex == "" {
		return fmt.Errorf("query: a flow source name or code regex is required")
	}
	if _, err := regexp.Compile(options.SourceCodeRegex); err != nil {
		return fmt.Errorf("query: invalid flow source regex: %w", err)
	}
	if options.SinkArgument < 0 {
		return fmt.Errorf("query: flow sink argument must be nonnegative (0 selects all positive indexes)")
	}
	if options.Traversal.BatchSize != 0 {
		return fmt.Errorf("query: call path flow correlation uses shared budgets; batch size must be zero")
	}
	return taint.ValidateOptions(options.Traversal)
}

// CorrelateCallPathFlows annotates and ranks only the already returned candidates.
// A global, bounded taint search is correlated by source-owning entry method and
// exact sink argument, preventing another handler's flow from becoming evidence.
// A timeout or scratch refusal leaves unmatched eligible candidates not_established.
func CorrelateCallPathFlows(ctx context.Context, store *graph.Graph, result *CallPathResult, options CallPathFlowOptions) error {
	if err := ValidateCallPathFlowOptions(options); err != nil {
		return err
	}
	summary := &CallPathFlowSummary{
		Scope:      "returned candidate entry methods and terminal sink arguments; displayed call routes are not verified",
		SourceKind: options.SourceKind.String(), SourceName: options.SourceName,
		SourceCodeRegex: options.SourceCodeRegex, SinkArgument: options.SinkArgument,
	}
	result.Flow = summary
	for index := range result.Paths {
		result.Paths[index].Flow = &CallPathFlow{Status: "not_established"}
	}
	defer summarizeCallPathFlows(result)
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			summary.Truncated, summary.Reasons = true, []string{"deadline"}
			return nil
		}
		return err
	}
	selection, err := selectCallPathFlowNodes(ctx, store, result, options)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			summary.Truncated, summary.Reasons = true, []string{"deadline"}
			return nil
		}
		return err
	}
	summary.SelectionComplete = true
	summary.SourceCount, summary.SinkArgumentCount = len(selection.sources), len(selection.arguments)
	for index := range result.Paths {
		path := &result.Paths[index]
		flow := path.Flow
		flow.SourceCount = selection.sourceCounts[path.EntryPoint.Method]
		if len(path.Steps) > 0 {
			flow.ArgumentCount = selection.argumentCounts[path.Steps[len(path.Steps)-1].Call]
		}
		switch {
		case flow.SourceCount == 0:
			flow.Status = "no_selected_sources"
		case flow.ArgumentCount == 0:
			flow.Status = "no_selected_arguments"
		default:
			flow.Status = "no_flow_found"
		}
	}
	if len(selection.sources) == 0 || len(selection.arguments) == 0 {
		return nil
	}
	flows, err := taint.ReachableByFlows(ctx, store, selection.arguments, selection.sources, options.Traversal)
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		flows.Truncated = true
		if !slices.Contains(flows.Reasons, "deadline") {
			flows.Reasons = append(flows.Reasons, "deadline")
		}
	case strings.HasPrefix(err.Error(), "taint: scratch reservation"):
		flows.Truncated, flows.Reasons = true, []string{"scratch_bytes"}
	default:
		return err
	}
	summary.States, summary.Truncated, summary.Reasons = flows.Visited, flows.Truncated, slices.Clone(flows.Reasons)
	type pair struct {
		entry, call schema.NodeID
	}
	witnesses := make(map[pair][]CallPathFlowWitness)
	pairs := make(map[pair]bool)
	for _, path := range result.Paths {
		if len(path.Steps) > 0 {
			pairs[pair{path.EntryPoint.Method, path.Steps[len(path.Steps)-1].Call}] = true
		}
	}
	for _, flow := range flows.Paths {
		if len(flow.Nodes) == 0 {
			continue
		}
		source, argument := flow.Nodes[0], flow.Nodes[len(flow.Nodes)-1]
		entry, call := selection.sourceOwners[source], selection.argumentCalls[argument]
		if entry == 0 || call == 0 {
			continue
		}
		key := pair{entry, call}
		if !pairs[key] {
			continue
		}
		witnesses[key] = append(witnesses[key], CallPathFlowWitness{
			Source: describeCallPathFlowNode(store, source), SinkArgument: describeCallPathFlowNode(store, argument),
			ArgumentIndex: store.Int(argument, schema.ArgumentIndex), Nodes: flow.Nodes, CallSites: flow.CallSites,
			UncertainCalls: flow.UncertainCalls, ArgumentFlows: flow.ArgumentFlows, UnknownConstructs: flow.UnknownConstructs,
		})
		summary.WitnessCount++
	}
	for index := range result.Paths {
		path := &result.Paths[index]
		if len(path.Steps) == 0 || path.Flow.SourceCount == 0 || path.Flow.ArgumentCount == 0 {
			continue
		}
		flow := path.Flow
		flow.Truncated, flow.Reasons = flows.Truncated, slices.Clone(flows.Reasons)
		if flows.Truncated {
			flow.Status = "not_established"
		}
		flow.Witnesses = witnesses[pair{path.EntryPoint.Method, path.Steps[len(path.Steps)-1].Call}]
		if len(flow.Witnesses) > 0 {
			flow.Status = "flow_found"
		}
	}
	return nil
}

type callPathFlowSelection struct {
	sources, arguments           []schema.NodeID
	sourceOwners, argumentCalls  map[schema.NodeID]schema.NodeID
	sourceCounts, argumentCounts map[schema.NodeID]int
}

func selectCallPathFlowNodes(ctx context.Context, store *graph.Graph, result *CallPathResult, options CallPathFlowOptions) (callPathFlowSelection, error) {
	selection := callPathFlowSelection{
		sourceOwners: make(map[schema.NodeID]schema.NodeID), argumentCalls: make(map[schema.NodeID]schema.NodeID),
		sourceCounts: make(map[schema.NodeID]int), argumentCounts: make(map[schema.NodeID]int),
	}
	pattern := regexp.MustCompile(options.SourceCodeRegex)
	entries, calls := make(map[schema.NodeID]bool), make(map[schema.NodeID]bool)
	for _, path := range result.Paths {
		if err := ctx.Err(); err != nil {
			return selection, err
		}
		entry := path.EntryPoint.Method
		if !entries[entry] {
			entries[entry] = true
			nodes := store.Out(entry, schema.Contains)
			for nodes.Next() {
				if err := ctx.Err(); err != nil {
					return selection, err
				}
				node := nodes.Node()
				if store.NodeKind(node) != options.SourceKind || !pattern.MatchString(store.String(node, schema.Code)) ||
					(options.SourceName != "" && store.String(node, schema.Name) != options.SourceName) {
					continue
				}
				if selection.sourceOwners[node] == 0 {
					selection.sources = append(selection.sources, node)
					selection.sourceOwners[node] = entry
					selection.sourceCounts[entry]++
				}
			}
		}
		if len(path.Steps) == 0 {
			continue
		}
		call := path.Steps[len(path.Steps)-1].Call
		if calls[call] {
			continue
		}
		calls[call] = true
		arguments := store.Out(call, schema.Argument)
		for arguments.Next() {
			node := arguments.Node()
			index := store.Int(node, schema.ArgumentIndex)
			if index <= 0 || (options.SinkArgument != 0 && index != options.SinkArgument) {
				continue
			}
			selection.arguments = append(selection.arguments, node)
			selection.argumentCalls[node] = call
			selection.argumentCounts[call]++
		}
	}
	slices.Sort(selection.sources)
	slices.Sort(selection.arguments)
	return selection, ctx.Err()
}

func summarizeCallPathFlows(result *CallPathResult) {
	for _, path := range result.Paths {
		switch path.Flow.Status {
		case "flow_found":
			result.Flow.PathsWithFlows++
		case "no_flow_found":
			result.Flow.NoFlowFoundPaths++
		case "no_selected_sources":
			result.Flow.NoSourcePaths++
		case "no_selected_arguments":
			result.Flow.NoArgumentPaths++
		default:
			result.Flow.NotEstablishedPaths++
		}
		if !result.Flow.SelectionComplete {
			path.Flow.Truncated, path.Flow.Reasons = result.Flow.Truncated, slices.Clone(result.Flow.Reasons)
		}
	}
	slices.SortStableFunc(result.Paths, func(left, right CallPath) int {
		return callPathFlowRank(left.Flow) - callPathFlowRank(right.Flow)
	})
}

func callPathFlowRank(flow *CallPathFlow) int {
	switch flow.Status {
	case "flow_found":
		for _, witness := range flow.Witnesses {
			if len(witness.ArgumentFlows) == 0 && len(witness.UncertainCalls) == 0 && len(witness.UnknownConstructs) == 0 {
				return 0
			}
		}
		return 1
	case "not_established":
		return 2
	case "no_flow_found":
		return 3
	default:
		return 4
	}
}

func describeCallPathFlowNode(store *graph.Graph, node schema.NodeID) CallPathFlowNode {
	code := store.String(node, schema.Code)
	return CallPathFlowNode{Node: node, Kind: store.NodeKind(node).String(), Code: code,
		File: store.String(node, schema.Filename), Line: store.Uint(node, schema.LineNumber)}
}

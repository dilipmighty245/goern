package opengrep

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query/taint"
)

// scratchRefusal starts the error taint returns when the scratch estimate exceeds the budget before any search runs.
const scratchRefusal = "taint: scratch reservation"

// Options bound a run.
type Options struct {
	Taint taint.Options
}

// Result is the outcome of one rule.
type Result struct {
	Rule Compiled
	// Sources and Sinks count the nodes the patterns selected.
	Sources int
	Sinks   int
	// Findings are the sink calls a source reaches, in file, line, column order.
	Findings []Finding
	// Truncated is set when the flow search hit a bound; Reasons name the bounds. Without findings a
	// truncated run does not establish that the rule does not match.
	Truncated bool
	Reasons   []string
}

// Finding is one sink call reached by a source.
type Finding struct {
	Sink   schema.NodeID
	Source schema.NodeID
	// Path is the data-flow path from the source to the sink argument.
	Path []schema.NodeID
	// SinkArgument is the argument of the sink call the path ends at.
	SinkArgument schema.NodeID
	// Evidence is cpg-resolved when the sink's full name was resolved, cpg-name-only otherwise.
	Evidence string
}

// Run evaluates every rule against the graph.
func Run(ctx context.Context, store *graph.Graph, rules []Compiled, options Options) ([]Result, error) {
	results := make([]Result, 0, len(rules))
	for _, rule := range rules {
		result, err := runRule(ctx, store, rule, options)
		if err != nil {
			return nil, fmt.Errorf("opengrep: rule %s: %w", rule.Rule.ID, err)
		}
		results = append(results, result)
	}
	return results, nil
}

func runRule(ctx context.Context, store *graph.Graph, rule Compiled, options Options) (Result, error) {
	result := Result{Rule: rule}
	sources, err := selectAll(ctx, store, rule.Sources)
	if err != nil {
		return result, err
	}
	sinks, err := selectAll(ctx, store, rule.Sinks)
	if err != nil {
		return result, err
	}
	result.Sources, result.Sinks = len(sources), len(sinks)
	if len(sources) == 0 || len(sinks) == 0 {
		return result, nil
	}
	var arguments []schema.NodeID
	argumentCall := map[schema.NodeID]schema.NodeID{}
	for _, call := range sinks {
		cursor := store.Out(call, schema.Argument)
		for cursor.Next() {
			node := cursor.Node()
			if store.Int(node, schema.ArgumentIndex) > 0 {
				arguments = append(arguments, node)
				argumentCall[node] = call
			}
		}
	}
	if len(arguments) == 0 {
		return result, nil
	}
	flows, err := taint.ReachableByFlows(ctx, store, arguments, sources, options.Taint)
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		flows.Truncated, flows.Reasons = true, append(flows.Reasons, "deadline")
	case strings.HasPrefix(err.Error(), scratchRefusal):
		flows = taint.Result{Truncated: true, Reasons: []string{"scratch_bytes"}}
	default:
		return result, err
	}
	result.Truncated = flows.Truncated
	result.Reasons = slices.Clone(flows.Reasons)
	sort.Strings(result.Reasons)
	best := map[schema.NodeID]Finding{}
	for _, path := range flows.Paths {
		if len(path.Nodes) == 0 {
			continue
		}
		argument := path.Nodes[len(path.Nodes)-1]
		call, ok := argumentCall[argument]
		if !ok {
			continue
		}
		candidate := Finding{Sink: call, Source: path.Nodes[0], Path: path.Nodes, SinkArgument: argument, Evidence: evidence(store, call)}
		if current, seen := best[call]; seen && !better(candidate, current) {
			continue
		}
		best[call] = candidate
	}
	for _, finding := range best {
		result.Findings = append(result.Findings, finding)
	}
	sort.Slice(result.Findings, func(i, j int) bool {
		return locationLess(store, result.Findings[i].Sink, result.Findings[j].Sink)
	})
	return result, nil
}

// better prefers the shorter path, then the earlier source and argument, so a run is deterministic.
func better(candidate, current Finding) bool {
	if len(candidate.Path) != len(current.Path) {
		return len(candidate.Path) < len(current.Path)
	}
	if candidate.Source != current.Source {
		return candidate.Source < current.Source
	}
	return candidate.SinkArgument < current.SinkArgument
}

func locationLess(store *graph.Graph, left, right schema.NodeID) bool {
	if a, b := store.String(left, schema.Filename), store.String(right, schema.Filename); a != b {
		return a < b
	}
	if a, b := store.Uint(left, schema.LineNumber), store.Uint(right, schema.LineNumber); a != b {
		return a < b
	}
	if a, b := store.Uint(left, schema.ColumnNumber), store.Uint(right, schema.ColumnNumber); a != b {
		return a < b
	}
	return left < right
}

func evidence(store *graph.Graph, call schema.NodeID) string {
	if strings.Contains(store.String(call, schema.MethodFullName), "<unresolved") {
		return "cpg-name-only"
	}
	return "cpg-resolved"
}

// selectAll returns the nodes of every selector, deduplicated and in id order.
func selectAll(ctx context.Context, store *graph.Graph, selectors []Selector) ([]schema.NodeID, error) {
	seen := map[schema.NodeID]bool{}
	var nodes []schema.NodeID
	for _, selector := range selectors {
		found, err := selectOne(ctx, store, selector)
		if err != nil {
			return nil, err
		}
		for _, node := range found {
			if !seen[node] {
				seen[node] = true
				nodes = append(nodes, node)
			}
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i] < nodes[j] })
	return nodes, nil
}

func selectOne(ctx context.Context, store *graph.Graph, selector Selector) ([]schema.NodeID, error) {
	first, end := store.NodeRange(selector.Kind)
	var allowed map[schema.NodeID]bool
	if selector.Kind == schema.MethodParameterIn && selector.Method != "" {
		allowed = parametersOf(store, selector.Method)
	}
	var nodes []schema.NodeID
	for node := first; node < end; node++ {
		if node&0x3ff == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		switch selector.Kind {
		case schema.Call:
			if !matchesCall(store, node, selector) {
				continue
			}
		case schema.MethodParameterIn:
			if allowed != nil && !allowed[node] {
				continue
			}
			if !matchesParameter(store, node, selector) {
				continue
			}
		default:
			return nil, fmt.Errorf("selector kind %s is not supported", selector.Kind)
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func matchesCall(store *graph.Graph, node schema.NodeID, selector Selector) bool {
	if selector.Name != "" && store.String(node, schema.Name) != selector.Name {
		return false
	}
	if selector.FullName != nil && !selector.FullName.MatchString(store.String(node, schema.MethodFullName)) {
		return false
	}
	return selector.Code == nil || selector.Code.MatchString(store.String(node, schema.Code))
}

// parametersOf returns the parameters of the methods with the name.
func parametersOf(store *graph.Graph, name string) map[schema.NodeID]bool {
	out := map[schema.NodeID]bool{}
	first, end := store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		if store.String(method, schema.Name) != name {
			continue
		}
		cursor := store.Out(method, schema.AST)
		for cursor.Next() {
			if store.NodeKind(cursor.Node()) == schema.MethodParameterIn {
				out[cursor.Node()] = true
			}
		}
	}
	return out
}

// matchesParameter reports whether the parameter carries every annotation of the selector. A parameter
// matches no selector without annotations: such a pattern would select every parameter of the program.
func matchesParameter(store *graph.Graph, node schema.NodeID, selector Selector) bool {
	if len(selector.Annotations) == 0 {
		return false
	}
	type seen struct {
		name, fullName string
		parens         bool
	}
	var present []seen
	cursor := store.Out(node, schema.AST)
	for cursor.Next() {
		child := cursor.Node()
		if store.NodeKind(child) != schema.Annotation {
			continue
		}
		present = append(present, seen{
			name:     store.String(child, schema.Name),
			fullName: store.String(child, schema.FullName),
			parens:   strings.Contains(store.String(child, schema.Code), "("),
		})
	}
	for _, want := range selector.Annotations {
		found := false
		for _, have := range present {
			if want.Name != "" && want.Name != have.name && want.Name != have.fullName {
				continue
			}
			if (want.Parens < 0 && have.parens) || (want.Parens > 0 && !have.parens) {
				continue
			}
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

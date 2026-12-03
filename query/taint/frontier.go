package taint

import (
	"context"
	"slices"
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/passes"
)

// Closure is the result of Frontier: every node from which a sink can be reached
// when call contexts are ignored, and the nodes of it that have no predecessor.
// Ignoring contexts only adds paths, so a source that is not in Nodes cannot be
// found by ReachableByFlows with any budget.
type Closure struct {
	Nodes []schema.NodeID
	// Frontier are the closure nodes that nothing flows into (no reaching
	// definition, heap edge, callee exit or parameter binding leads to them).
	Frontier []schema.NodeID
	// next[node] is the successor of a closure node on a shortest context-free
	// path to a sink (zero for a sink).
	next map[schema.NodeID]schema.NodeID
}

// Path is a shortest context-free path from a closure node to a sink, source
// first, or nil when the node is not in the closure.
func (closure Closure) Path(from schema.NodeID) []schema.NodeID {
	var path []schema.NodeID
	for node := from; node != 0; node = closure.next[node] {
		if _, ok := closure.next[node]; !ok {
			return nil
		}
		path = append(path, node)
	}
	return path
}

// Frontier computes the context-free backward closure of the sinks over the same
// relations that ReachableByFlows follows: reaching definitions, heap edges,
// the exits of resolved callees and the actual arguments of every caller.
func Frontier(ctx context.Context, store *graph.Graph, sinks []schema.NodeID) (Closure, error) {
	var result Closure
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return result, err
	}
	load := func(keep func(string) bool) (analysis.Relation, error) {
		forward, err := analysis.LoadRelationWhere(ctx, store, schema.ReachingDef, keep)
		if err != nil {
			return forward, err
		}
		return forward.ReverseContext(ctx, store.NodeCount())
	}
	local, err := load(func(property string) bool { return !passes.IsHeapEdge(property) })
	if err != nil {
		return result, err
	}
	heap, err := load(passes.IsHeapEdge)
	if err != nil {
		return result, err
	}
	calls, err := analysis.LoadRelationContext(ctx, store, schema.CallEdge)
	if err != nil {
		return result, err
	}
	callers, err := calls.ReverseContext(ctx, store.NodeCount())
	if err != nil {
		return result, err
	}
	links, err := analysis.LoadRelationContext(ctx, store, schema.ParameterLink)
	if err != nil {
		return result, err
	}
	seen := make(map[schema.NodeID]bool)
	result.next = make(map[schema.NodeID]schema.NodeID)
	var queue []schema.NodeID
	var current schema.NodeID
	predecessors := 0
	add := func(node schema.NodeID) {
		if node != 0 {
			predecessors++
		}
		if node != 0 && !seen[node] {
			seen[node] = true
			result.next[node] = current
			queue = append(queue, node)
		}
	}
	for _, sink := range sinks {
		add(sink)
	}
	for head := 0; head < len(queue); head++ {
		node := queue[head]
		current = node
		predecessors = 0
		for _, parent := range local.Out(node) {
			add(parent)
		}
		for _, parent := range heap.Out(node) {
			add(parent)
		}
		if store.NodeKind(node) == schema.Call && store.Byte(node, schema.Flags)&passes.ModeledCall == 0 {
			for _, method := range calls.Out(node) {
				add(index.Exit[method])
			}
		}
		if isOutputCandidate(store, node) {
			if call := index.Parent[node]; call != 0 && store.NodeKind(call) == schema.Call &&
				store.Byte(call, schema.Flags)&passes.ModeledCall == 0 && !strings.HasPrefix(store.String(call, schema.Name), "<operator>.") {
				for _, method := range calls.Out(call) {
					for _, parameter := range index.AST(method) {
						if store.NodeKind(parameter) == schema.MethodParameterIn && slices.Contains(actuals(index, call, parameter), node) {
							for _, out := range links.Out(parameter) {
								add(out)
							}
						}
					}
				}
			}
		}
		if store.NodeKind(node) == schema.MethodParameterIn {
			for _, call := range callers.Out(index.Owner[node]) {
				for _, actual := range actuals(index, call, node) {
					add(actual)
				}
			}
		}
		if predecessors == 0 {
			result.Frontier = append(result.Frontier, node)
		}
	}
	result.Nodes = append(result.Nodes, queue...)
	sort.Slice(result.Nodes, func(i, j int) bool { return result.Nodes[i] < result.Nodes[j] })
	sort.Slice(result.Frontier, func(i, j int) bool { return result.Frontier[i] < result.Frontier[j] })
	return result, nil
}

// isOutputCandidate reports whether a node can be an argument that a callee changes:
// an identifier, or an attribute or subscript path such as self.items.
func isOutputCandidate(store *graph.Graph, node schema.NodeID) bool {
	switch store.NodeKind(node) {
	case schema.Identifier:
		return true
	case schema.Call:
		name := store.String(node, schema.Name)
		return name == "<operator>.fieldAccess" || name == "<operator>.indexAccess" ||
			name == "<operator>.indirectFieldAccess" || name == "<operator>.indirectIndexAccess"
	}
	return false
}

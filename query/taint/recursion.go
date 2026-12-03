package taint

import (
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// RecursionMode says how a search treats calls inside a recursive part of the
// call graph.
type RecursionMode int

const (
	// RecursionGroups (the default) collapses every strongly connected component of
	// the call graph: a call inside one keeps the current call context. It is the
	// cheapest and merges all recursion levels of the group, so a value may be
	// matched with a level that exact matching would reject.
	RecursionGroups RecursionMode = iota
	// RecursionSelf collapses only methods that call themselves directly. Mutual
	// recursion keeps its call contexts apart, up to the call-depth limit.
	RecursionSelf
	// RecursionNone keeps every call context apart, up to the call-depth limit.
	RecursionNone
)

// recursionGroups numbers the strongly connected components of the call graph
// that contain a cycle, one number (from 1) per component, indexed by method
// node. A method that is not part of any cycle has the number 0.
//
// A call between two methods of one group does not push a call context (see
// ReachableByFlows). Contexts that only record how many times a recursive call
// was taken multiply with every recursive call site, up to the call-depth
// limit, without telling the search anything new.
func recursionGroups(index *analysis.Index, calls analysis.Relation, nodeCount uint32, mode RecursionMode) []uint32 {
	count := int(nodeCount) + 1
	if mode == RecursionNone {
		return make([]uint32, count)
	}
	successors := make(map[schema.NodeID][]schema.NodeID)
	first, end := index.Graph.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		owner := index.Owner[call]
		if owner == 0 {
			continue
		}
		successors[owner] = append(successors[owner], calls.Out(call)...)
	}
	groups := make([]uint32, count)
	order := make([]int32, count)
	low := make([]int32, count)
	onStack := make([]bool, count)
	var stack []schema.NodeID
	var counter int32
	var next uint32
	var visit func(method schema.NodeID)
	visit = func(method schema.NodeID) {
		counter++
		order[method], low[method] = counter, counter
		stack = append(stack, method)
		onStack[method] = true
		cyclic := false
		for _, callee := range successors[method] {
			if callee == method {
				cyclic = true
			}
			if order[callee] == 0 {
				visit(callee)
				low[method] = min(low[method], low[callee])
			} else if onStack[callee] {
				low[method] = min(low[method], order[callee])
			}
		}
		if low[method] != order[method] {
			return
		}
		var members []schema.NodeID
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			members = append(members, top)
			if top == method {
				break
			}
		}
		if len(members) > 1 && mode == RecursionSelf {
			return
		}
		if len(members) > 1 || cyclic {
			next++
			for _, member := range members {
				groups[member] = next
			}
		}
	}
	for method := range successors {
		if order[method] == 0 {
			visit(method)
		}
	}
	return groups
}

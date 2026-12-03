package taint

import (
	"sort"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// Profile describes the states that a search created, summed over its sinks. It
// separates the causes of a large state space: many distinct nodes (the flow
// really is wide), many call contexts per node (context fan-out), and heap
// edges (which restart the call context).
type Profile struct {
	States          int            `json:"states"`
	DistinctNodes   int            `json:"distinct_nodes"`
	DistinctStacks  int            `json:"distinct_call_contexts"`
	HeapStates      int            `json:"states_reached_through_heap_edges"`
	MaxStatesOfNode int            `json:"max_states_of_one_node"`
	ByCallDepth     map[int]int    `json:"states_by_call_depth"`
	TopMethods      []MethodStates `json:"top_methods"`
	TopNodes        []NodeStates   `json:"top_nodes"`
}

// MethodStates counts states whose node belongs to a method.
type MethodStates struct {
	Method string `json:"method"`
	States int    `json:"states"`
}

// NodeStates counts the states that one node has, one per call context.
type NodeStates struct {
	Code   string `json:"code"`
	File   string `json:"file"`
	Line   uint32 `json:"line"`
	States int    `json:"states"`
}

const profileTop = 10

func (profile *Profile) add(store *graph.Graph, index *analysis.Index, states []state, frames []frame) {
	if profile.ByCallDepth == nil {
		profile.ByCallDepth = make(map[int]int)
	}
	perNode := make(map[schema.NodeID]int)
	perMethod := make(map[schema.NodeID]int)
	stacks := make(map[uint32]bool)
	for _, item := range states {
		profile.States++
		perNode[item.node]++
		perMethod[index.Owner[item.node]]++
		stacks[item.stack] = true
		profile.ByCallDepth[frames[item.stack].depth]++
		if item.heap {
			profile.HeapStates++
		}
	}
	profile.DistinctNodes += len(perNode)
	profile.DistinctStacks += len(stacks)
	nodes := make([]NodeStates, 0, len(perNode))
	for node, count := range perNode {
		profile.MaxStatesOfNode = max(profile.MaxStatesOfNode, count)
		nodes = append(nodes, NodeStates{store.String(node, schema.Code), store.String(node, schema.Filename), store.Uint(node, schema.LineNumber), count})
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].States != nodes[j].States {
			return nodes[i].States > nodes[j].States
		}
		return nodes[i].File+string(rune(nodes[i].Line)) < nodes[j].File+string(rune(nodes[j].Line))
	})
	profile.TopNodes = nodes[:min(profileTop, len(nodes))]
	methods := make([]MethodStates, 0, len(perMethod))
	for method, count := range perMethod {
		methods = append(methods, MethodStates{store.String(method, schema.FullName), count})
	}
	sort.Slice(methods, func(i, j int) bool {
		if methods[i].States != methods[j].States {
			return methods[i].States > methods[j].States
		}
		return methods[i].Method < methods[j].Method
	})
	profile.TopMethods = methods[:min(profileTop, len(methods))]
}

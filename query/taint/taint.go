// Package taint finds representative backward value-flow paths under explicit
// resource limits. CALL edges are interpreted through actual/formal bindings;
// they are never treated as unrestricted value-flow edges.
package taint

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/passes"
)

type Options struct {
	DependencyPrefixes                          []string
	MaxStates, MaxDepth, MaxCallDepth, MaxPaths int
	MaxScratchBytes                             int64
	// Profile, when non-nil, is filled with measurements of the states the search
	// created. It exists to analyze truncated searches and does not change them.
	Profile *Profile
	// Recursion is how calls inside recursive parts of the call graph are treated
	// (see RecursionMode). The zero value collapses recursion groups.
	Recursion RecursionMode
	// NestedOutputArguments also follows what a callee stores into an argument when
	// the argument is reached inside an open call context (a store made by a callee of
	// a callee), with the call sites matched. Joern does so only while no call context
	// is open, which is the default here.
	NestedOutputArguments bool
	// BatchSize, when positive, searches the sinks in ordered batches of that many nodes.
	// Every batch has its own MaxStates and MaxPaths, so heavy sinks cannot starve the
	// sinks behind them; the graph indexes are built once for all batches. Zero searches
	// every sink under one shared budget.
	BatchSize int
}
type Path struct {
	Nodes             []schema.NodeID `json:"nodes"`
	CallSites         []schema.NodeID `json:"call_sites,omitempty"`
	UncertainCalls    []schema.NodeID `json:"uncertain_calls,omitempty"`
	UnknownConstructs []schema.NodeID `json:"unknown_constructs,omitempty"`
	// ArgumentFlows are the calls whose arguments the path crosses from one
	// argument to another under Joern's call-site assumption (a value passed in may
	// have been stored into the receiver or another argument). Such a hop
	// over-approximates. A call that a flow summary describes is not listed: its
	// hop is a modeled flow.
	ArgumentFlows              []schema.NodeID `json:"argument_flows,omitempty"`
	ApplicationInterprocedural bool            `json:"application_interprocedural"`
	IntermediateValues         bool            `json:"intermediate_values"`
	DependencyPackages         []string        `json:"dependency_packages,omitempty"`
}
type Result struct {
	Paths       []Path   `json:"paths"`
	Visited     int      `json:"visited_states"`
	Truncated   bool     `json:"truncated"`
	Reasons     []string `json:"truncation_reasons,omitempty"`
	Enumeration string   `json:"enumeration"`
	// Batches is the number of sink batches searched and TruncatedBatches the number
	// that hit a bound.
	Batches          int `json:"batches,omitempty"`
	TruncatedBatches int `json:"truncated_batches,omitempty"`
}
type state struct {
	node   schema.NodeID
	stack  uint32
	parent int
	depth  int
	call   schema.NodeID
	heap   bool // reached through a heap edge, which drops the call context
	// assumed is set when the edge into this state is an assumed argument flow;
	// hops counts those along the best path found to it.
	assumed bool
	hops    int32
	// demand is the access path, interned in the search's table, that the flow into this node has
	// to end in; zero is no restriction. See passes.ParseAccessEdge.
	demand uint32
}
type stateKey struct {
	node   schema.NodeID
	stack  uint32
	demand uint32
}
type frame struct {
	call, method schema.NodeID
	outer        uint32
	depth        int
}
type frameKey struct {
	call, method schema.NodeID
	outer        uint32
}

// ValidateOptions accepts zero defaults and rejects invalid explicit budgets.
func ValidateOptions(options Options) error {
	if options.MaxStates < 0 || options.MaxStates > 5_000_000 || options.MaxDepth < 0 || options.MaxDepth > 65536 || options.MaxCallDepth < 0 || options.MaxCallDepth > 256 || options.MaxPaths < 0 || options.MaxPaths > 10000 || options.MaxScratchBytes < 0 || (options.MaxScratchBytes > 0 && options.MaxScratchBytes < 1024) || options.BatchSize < 0 {
		return fmt.Errorf("taint: invalid traversal budget")
	}
	if options.Recursion < RecursionGroups || options.Recursion > RecursionNone {
		return fmt.Errorf("taint: invalid recursion mode")
	}
	if len(options.DependencyPrefixes) > 256 {
		return fmt.Errorf("taint: too many dependency prefixes")
	}
	for _, prefix := range options.DependencyPrefixes {
		if len(prefix) == 0 || len(prefix) > 512 || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") {
			return fmt.Errorf("taint: invalid dependency prefix %q", prefix)
		}
	}
	return nil
}

// ReachableByFlows returns a shortest representative per source, sink and
// reached call context. It does not enumerate every possible CFG path. Graph
// ownership stays with the caller; all returned data consists of detached IDs.
func ReachableByFlows(ctx context.Context, store *graph.Graph, sinks, sources []schema.NodeID, options Options) (Result, error) {
	result := Result{Paths: make([]Path, 0), Enumeration: "shortest representative per source/sink/context; branch predicates are not solved"}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if _, err := passes.ReadProvenance(store); err != nil {
		return result, err
	}
	if err := ValidateOptions(options); err != nil {
		return result, err
	}
	if options.MaxStates == 0 {
		options.MaxStates = 100_000
	}
	if options.MaxDepth == 0 {
		options.MaxDepth = 256
	}
	if options.MaxCallDepth == 0 {
		options.MaxCallDepth = 8
	}
	if options.MaxPaths == 0 {
		options.MaxPaths = 200
	}
	if options.MaxScratchBytes == 0 {
		options.MaxScratchBytes = 128 << 20
	}
	if options.MaxStates < 1 || options.MaxStates > 5_000_000 || options.MaxDepth < 1 || options.MaxDepth > 65536 || options.MaxCallDepth < 1 || options.MaxCallDepth > 256 || options.MaxPaths < 1 || options.MaxPaths > 10000 || options.MaxScratchBytes < 1024 {
		return result, fmt.Errorf("taint: invalid traversal budget")
	}
	if len(options.DependencyPrefixes) > 256 {
		return result, fmt.Errorf("taint: too many dependency prefixes")
	}
	for _, prefix := range options.DependencyPrefixes {
		if len(prefix) == 0 || len(prefix) > 512 || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") {
			return result, fmt.Errorf("taint: invalid dependency prefix %q", prefix)
		}
	}
	// Includes graph indexes, reverse RD/CALL pairs during construction, hash
	// tables and state/path scratch. The process also owns the graph and runtime.
	estimate := (int64(store.NodeCount())+1)*64 + int64(store.EdgeCount())*24 + int64(options.MaxStates)*160
	if estimate > options.MaxScratchBytes {
		return result, fmt.Errorf("taint: scratch reservation %d exceeds budget %d", estimate, options.MaxScratchBytes)
	}
	valid := func(node schema.NodeID) bool { return node != 0 && uint32(node) <= store.NodeCount() }
	for _, nodes := range [][]schema.NodeID{sinks, sources} {
		for _, node := range nodes {
			if !valid(node) {
				return result, fmt.Errorf("taint: invalid node %d", node)
			}
		}
	}
	if len(sinks) == 0 || len(sources) == 0 {
		return result, ctx.Err()
	}
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return result, err
	}
	// Reaching definitions are kept per assignment call: the call is the definition and
	// the edges leave from and arrive at it. Joern also has them at the target (`x` of
	// `x = y`), so a source or sink that is the target of an assignment stands for the
	// assignment call; the path then shows the same statement.
	sinks, sources = assignmentTargetsAsCalls(index, store, sinks), assignmentTargetsAsCalls(index, store, sources)
	forward, err := analysis.LoadLabeledRelationWhere(ctx, store, schema.ReachingDef, func(property string) bool { return !passes.IsHeapEdge(property) && !passes.IsAssumedEdge(property) })
	if err != nil {
		return result, err
	}
	incoming, err := forward.ReverseContext(ctx, store.NodeCount())
	if err != nil {
		return result, err
	}
	access := newAccessEdges(store, incoming)
	incoming.Labels = nil
	forward, err = analysis.LoadRelationWhere(ctx, store, schema.ReachingDef, passes.IsHeapEdge)
	if err != nil {
		return result, err
	}
	heapIncoming, err := forward.ReverseContext(ctx, store.NodeCount())
	if err != nil {
		return result, err
	}
	forward, err = analysis.LoadRelationWhere(ctx, store, schema.ReachingDef, passes.IsAssumedEdge)
	if err != nil {
		return result, err
	}
	assumedIncoming, err := forward.ReverseContext(ctx, store.NodeCount())
	if err != nil {
		return result, err
	}
	forward = analysis.Relation{}
	calls, err := analysis.LoadRelationContext(ctx, store, schema.CallEdge)
	if err != nil {
		return result, err
	}
	callers, err := calls.ReverseContext(ctx, store.NodeCount())
	if err != nil {
		return result, err
	}
	recursive := recursionGroups(index, calls, store.NodeCount(), options.Recursion)
	links, err := analysis.LoadRelationContext(ctx, store, schema.ParameterLink)
	if err != nil {
		return result, err
	}
	callbackReceivers := callbackReceivers(index, store)
	sourceSet := make(map[schema.NodeID]bool, len(sources))
	for _, node := range sources {
		sourceSet[node] = true
	}
	orderedSinks := append([]schema.NodeID(nil), sinks...)
	sort.Slice(orderedSinks, func(i, j int) bool { return orderedSinks[i] < orderedSinks[j] })
	orderedSinks = slices.Compact(orderedSinks)
	searchBatch := func(batch []schema.NodeID, result *Result) error {
		truncate := func(reason string) {
			result.Truncated = true
			for _, previous := range result.Reasons {
				if previous == reason {
					return
				}
			}
			result.Reasons = append(result.Reasons, reason)
		}
		for _, sink := range batch {
			states := []state{{node: sink, parent: -1}}
			best := map[stateKey]cost{{node: sink}: {}}
			demands := newDemands()
			var open priority
			open.push(0, cost{})
			frames := []frame{{}}
			frameIDs := make(map[frameKey]uint32)
			push := func(call, method schema.NodeID, outer uint32) (uint32, bool) {
				// A call inside one recursion group keeps the current context.
				if group := recursive[method]; group != 0 && outer != 0 && recursive[frames[outer].method] == group && recursive[index.Owner[call]] == group {
					return outer, true
				}
				if frames[outer].depth >= options.MaxCallDepth {
					truncate("call_depth")
					return 0, false
				}
				key := frameKey{call, method, outer}
				if id, ok := frameIDs[key]; ok {
					return id, true
				}
				id := uint32(len(frames))
				frames = append(frames, frame{call: call, method: method, outer: outer, depth: frames[outer].depth + 1})
				frameIDs[key] = id
				return id, true
			}
			visit := func(node schema.NodeID, stack uint32, parent int, call schema.NodeID, viaHeap, viaAssumed bool, demand uint32) {
				if node == 0 {
					return
				}
				depth := states[parent].depth + 1
				if depth > options.MaxDepth {
					truncate("path_depth")
					return
				}
				key := stateKey{node, stack, demand}
				hops := states[parent].hops
				if viaAssumed {
					hops++
				}
				next := cost{hops, int32(depth)}
				if known, seen := best[key]; seen && !next.less(known) {
					return
				}
				if result.Visited+len(states) >= options.MaxStates {
					truncate("states")
					return
				}
				best[key] = next
				states = append(states, state{node: node, stack: stack, parent: parent, depth: depth, call: call, heap: viaHeap, assumed: viaAssumed, hops: hops, demand: demand})
				open.push(len(states)-1, next)
			}
			enqueue := func(node schema.NodeID, stack uint32, parent int, call schema.NodeID, viaHeap, viaAssumed bool) {
				visit(node, stack, parent, call, viaHeap, viaAssumed, 0)
			}
			for popped := 0; open.len() > 0; popped++ {
				if popped&255 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				head, order := open.pop()
				current := states[head]
				if best[stateKey{current.node, current.stack, current.demand}] != order {
					continue
				}
				if sourceSet[current.node] {
					path := Path{}
					for position := head; position >= 0; position = states[position].parent {
						item := states[position]
						path.Nodes = append(path.Nodes, item.node)
						if item.call != 0 {
							path.CallSites = append(path.CallSites, item.call)
						}
						if item.assumed {
							path.ArgumentFlows = append(path.ArgumentFlows, index.Parent[item.node])
						}
						if store.NodeKind(item.node) == schema.Call && store.Byte(item.node, schema.Flags)&passes.UnknownCall != 0 && !sourceSet[item.node] {
							path.UncertainCalls = append(path.UncertainCalls, item.node)
						}
						if store.NodeKind(item.node) == schema.Unknown {
							path.UnknownConstructs = append(path.UnknownConstructs, item.node)
						}
					}
					// Walking the predecessor chain above already yields source -> sink.
					methods := make(map[schema.NodeID]bool)
					packages := make(map[string]bool)
					for _, node := range path.Nodes {
						filename := store.String(node, schema.Filename)
						dependency := false
						for _, prefix := range options.DependencyPrefixes {
							if strings.HasPrefix(filename, strings.TrimSuffix(prefix, "/")+"/") {
								packages[strings.TrimSuffix(prefix, "/")] = true
								dependency = true
							}
						}
						if !dependency && index.Owner[node] != 0 {
							methods[index.Owner[node]] = true
						}
						if store.NodeKind(node) == schema.Call && strings.HasPrefix(store.String(node, schema.Name), "<operator>.assignment") {
							path.IntermediateValues = true
						}
					}
					path.ApplicationInterprocedural = len(methods) > 1
					for name := range packages {
						path.DependencyPackages = append(path.DependencyPackages, name)
					}
					sort.Strings(path.DependencyPackages)
					result.Paths = append(result.Paths, path)
					if len(result.Paths) >= options.MaxPaths {
						truncate("paths")
						result.Visited += popped + 1
						return nil
					}
					// Joern keeps expanding into the parents of a source (TaskSolver, case 1),
					// so a source behind another one is reported too. With a single source
					// nothing else can be found there.
					if len(sourceSet) == 1 {
						continue
					}
				}
				first, end := incoming.Span(current.node)
				for position := first; position < end; position++ {
					parent := incoming.Targets[position]
					if demand, follow := access.step(store, demands, position, current.node, parent, current.demand); follow {
						visit(parent, current.stack, head, 0, false, false, demand)
					}
				}
				for _, parent := range assumedIncoming.Out(current.node) {
					enqueue(parent, current.stack, head, 0, false, true)
				}
				// A field write is visible to a read in any call context, so the
				// traversal continues without one and binds to every caller later.
				for _, parent := range heapIncoming.Out(current.node) {
					enqueue(parent, 0, head, 0, true, false)
				}
				// An argument that a resolved call defines may have been changed by the
				// callee: continue in the out-parameter that its position names. Joern
				// does this only while no call context is open (tasksForUnresolvedOutArgs);
				// Options.NestedOutputArguments lifts that.
				if (current.stack == 0 || options.NestedOutputArguments) && isOutputCandidate(store, current.node) {
					// In C, &x passes x for the callee to write: the argument is the &x.
					actual := current.node
					if parent := index.Parent[actual]; parent != 0 && store.NodeKind(parent) == schema.Call &&
						store.String(parent, schema.Name) == "<operator>.addressOf" {
						actual = parent
					}
					if call := index.Parent[actual]; call != 0 && store.NodeKind(call) == schema.Call &&
						store.Byte(call, schema.Flags)&passes.ModeledCall == 0 && !isOperatorOther(store.String(call, schema.Name)) {
						for _, method := range calls.Out(call) {
							for _, parameter := range index.AST(method) {
								if store.NodeKind(parameter) != schema.MethodParameterIn || !slices.Contains(actuals(index, call, parameter), actual) {
									continue
								}
								for _, out := range links.Out(parameter) {
									if frameID, ok := push(call, method, current.stack); ok {
										visit(out, frameID, head, call, false, false, current.demand)
									}
								}
							}
						}
					}
				}
				if store.NodeKind(current.node) == schema.Call && store.Byte(current.node, schema.Flags)&passes.ModeledCall == 0 {
					for _, method := range calls.Out(current.node) {
						if frameID, ok := push(current.node, method, current.stack); ok {
							enqueue(index.Exit[method], frameID, head, current.node, false, false)
						}
					}
				}
				if store.NodeKind(current.node) == schema.MethodParameterIn {
					method := index.Owner[current.node]
					bind := func(call schema.NodeID, outer uint32) {
						for _, actual := range actuals(index, call, current.node) {
							visit(actual, outer, head, call, false, false, current.demand)
						}
					}
					if current.stack != 0 {
						top := frames[current.stack]
						if top.method == method {
							bind(top.call, top.outer)
						}
						// The parameter may also be bound by any call of its recursion
						// group, which did not push a context.
						if group := recursive[method]; group != 0 && recursive[top.method] == group {
							for _, call := range callers.Out(method) {
								if recursive[index.Owner[call]] == group {
									bind(call, current.stack)
								}
							}
						}
					} else {
						for _, call := range callers.Out(method) {
							bind(call, 0)
						}
						// Joern's paramToMethodRefCallReceivers: a function passed as a value
						// to a call receives what the receiver of that call holds.
						for _, receiver := range callbackReceivers[method] {
							enqueue(receiver, 0, head, index.Parent[receiver], false, false)
						}
					}
				}
			}
			if options.Profile != nil {
				options.Profile.add(store, index, states, frames)
			}
			result.Visited += len(states)
			if result.Visited >= options.MaxStates {
				truncate("states")
				break
			}
		}
		return ctx.Err()
	}
	batchSize := options.BatchSize
	if batchSize <= 0 {
		batchSize = len(orderedSinks)
	}
	for from := 0; from < len(orderedSinks); from += batchSize {
		batch := Result{Paths: make([]Path, 0)}
		err := searchBatch(orderedSinks[from:min(from+batchSize, len(orderedSinks))], &batch)
		result.Batches++
		result.Visited += batch.Visited
		result.Paths = append(result.Paths, batch.Paths...)
		if batch.Truncated {
			result.Truncated = true
			result.TruncatedBatches++
			for _, reason := range batch.Reasons {
				if !slices.Contains(result.Reasons, reason) {
					result.Reasons = append(result.Reasons, reason)
				}
			}
		}
		if err != nil {
			return result, err
		}
	}
	return result, ctx.Err()
}

// isOperatorOther reports whether a call name is an operator that has no callee to write
// its arguments. JavaScript's new A(...) calls the constructor, which may write the object.
func isOperatorOther(name string) bool {
	return strings.HasPrefix(name, "<operator>.") && name != "<operator>.new"
}

// callbackReceivers maps a method to the receivers (argument 0) of the calls
// that take a reference to it as an argument, such as the lambda in
// "items.each(lambda x: ...)".
func callbackReceivers(index *analysis.Index, store *graph.Graph) map[schema.NodeID][]schema.NodeID {
	var result map[schema.NodeID][]schema.NodeID
	first, end := store.NodeRange(schema.MethodRef)
	for reference := first; reference < end; reference++ {
		call := index.Parent[reference]
		if call == 0 || store.NodeKind(call) != schema.Call {
			continue
		}
		receiver := index.Argument(call, 0)
		if receiver == 0 {
			continue
		}
		cursor := store.Out(reference, schema.Ref)
		for cursor.Next() {
			if result == nil {
				result = make(map[schema.NodeID][]schema.NodeID)
			}
			result[cursor.Node()] = append(result[cursor.Node()], receiver)
		}
	}
	return result
}

func actuals(index *analysis.Index, call, parameter schema.NodeID) []schema.NodeID {
	store := index.Graph
	name := store.String(parameter, schema.Name)
	position := store.Int(parameter, schema.Index)
	arguments := index.Arguments(call)
	for _, argument := range arguments {
		if store.String(argument, schema.ArgumentName) == name {
			return []schema.NodeID{argument}
		}
	}
	var result []schema.NodeID
	for _, argument := range arguments {
		actual := store.Int(argument, schema.ArgumentIndex)
		if actual == position || (store.Byte(parameter, schema.IsVariadic) != 0 && actual >= position && actual > 0) {
			result = append(result, argument)
		}
	}
	if len(result) == 0 && store.String(parameter, schema.Value) != "" {
		result = append(result, index.AST(parameter)...)
	}
	return result
}

// assignmentTargetsAsCalls replaces each node that is the first argument of an assignment call by the call.
func assignmentTargetsAsCalls(index *analysis.Index, store *graph.Graph, nodes []schema.NodeID) []schema.NodeID {
	result := make([]schema.NodeID, len(nodes))
	for position, node := range nodes {
		result[position] = node
		if parent := index.Parent[node]; parent != 0 && store.NodeKind(parent) == schema.Call && store.Int(node, schema.ArgumentIndex) == 1 &&
			strings.HasPrefix(store.String(parent, schema.Name), "<operator>.assignment") && index.Argument(parent, 1) == node {
			result[position] = parent
		}
	}
	return result
}

// accessEdges holds the access edges among the reaching-definition edges that the search follows
// backward, by their position in the reversed relation. See passes.ParseAccessEdge.
type accessEdges struct {
	codes []uint32
	infos []accessInfo
}

type accessInfo struct {
	call bool
	path string
}

// newAccessEdges reads the labels of the relation. A graph without access edges, which is any
// that is not of Java, gets a value whose step always follows the edge without a demand.
func newAccessEdges(store *graph.Graph, relation analysis.Relation) accessEdges {
	var result accessEdges
	known := make(map[schema.StringID]uint32)
	for position, label := range relation.Labels {
		code, seen := known[label]
		if !seen {
			if call, path, ok := passes.ParseAccessEdge(store.InternedString(label)); ok {
				result.infos = append(result.infos, accessInfo{call, path})
				code = uint32(len(result.infos))
			}
			known[label] = code
		}
		if code == 0 {
			continue
		}
		if result.codes == nil {
			result.codes = make([]uint32, len(relation.Labels))
		}
		result.codes[position] = code
	}
	return result
}

// step decides whether the search at node, wanting the demand, follows the edge at position of
// the incoming relation, and what it wants of the edge's source.
//
// An edge into an out-parameter is about what the callee wrote: it is not followed when the
// callee wrote a member other than the one demanded, and it passes on the demand that is left
// when the definition is a call's that handed the variable on. An edge into a read that a
// call's definition reaches starts the demand: the call may have written any member of the
// argument, and the read wants one. The edge from a parameter to its out-parameter keeps the
// demand; every other edge asks nothing.
func (edges accessEdges) step(store *graph.Graph, demands *demands, position uint32, node, parent schema.NodeID, demand uint32) (uint32, bool) {
	if edges.codes == nil || edges.codes[position] == 0 {
		// What a callee did not write is what its parameter held: the demand goes on to the
		// call's actual, which the call may have defined again, for what the callee did write.
		if demand != 0 && store.NodeKind(node) == schema.MethodParameterOut && store.NodeKind(parent) == schema.MethodParameterIn {
			return demand, true
		}
		return 0, true
	}
	info := edges.infos[edges.codes[position]-1]
	if store.NodeKind(node) != schema.MethodParameterOut {
		return demands.intern(info.path), true
	}
	wanted := demands.path(demand)
	if demand != 0 && !passes.AccessRelated(info.path, wanted) {
		return 0, false
	}
	if !info.call {
		return 0, true
	}
	return demands.intern(passes.RelativeAccess(info.path, wanted)), true
}

// demands interns access paths; zero is the empty path, which is no demand.
type demands struct {
	paths []string
	ids   map[string]uint32
}

func newDemands() *demands { return &demands{paths: []string{""}, ids: map[string]uint32{}} }

func (table *demands) intern(path string) uint32 {
	if path == "" {
		return 0
	}
	if id, ok := table.ids[path]; ok {
		return id
	}
	id := uint32(len(table.paths))
	table.paths = append(table.paths, path)
	table.ids[path] = id
	return id
}

func (table *demands) path(id uint32) string { return table.paths[id] }

package query

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Direction selects which way a call graph is followed from the root methods.
type Direction uint8

const (
	// Callees follows the calls made by a method.
	Callees Direction = iota
	// Callers follows the methods that call a target, up to the entry points.
	Callers
)

const (
	// MaxCallGraphDepth bounds the number of call hops a request may ask for.
	MaxCallGraphDepth = 256
	// MaxCallGraphEdges bounds the number of call sites a request may return.
	MaxCallGraphEdges = 1000000
)

// CallGraphOptions describes one call-graph traversal.
type CallGraphOptions struct {
	// Roots must match the whole full name of the starting methods. For Callers it also matches
	// the full name of a call target that has no method node, such as a library method.
	Roots     string
	Direction Direction
	// MaxDepth is the number of call hops to follow; 1 returns only the direct calls.
	MaxDepth int
	// MaxEdges is the number of call sites to return before the result is truncated.
	MaxEdges int
}

// CallSite is one edge of the call graph: a call expression in Caller that targets Callee.
type CallSite struct {
	// Depth is the number of hops from the root; direct calls have depth 1.
	Depth  int
	Caller string
	Callee string
	// Resolved is false when the call has no CALL edge to a method node of the graph, for
	// example a call into a library. Callee is then the full name the frontend inferred.
	Resolved bool
	Call     schema.NodeID
}

// CallGraph is the result of a traversal. Edges are ordered by depth, then by the method
// being expanded, then by source position, so equal inputs give equal output.
type CallGraph struct {
	Roots     []string
	Edges     []CallSite
	Truncated bool
	// Reasons names the bounds that cut the traversal: "depth" or "edges".
	Reasons []string
}

type callEntry struct {
	site   CallSite
	line   uint32
	column uint32
}

// BuildCallGraph follows CALL edges from the methods selected by options.Roots. Calls to
// operators are not part of the call graph. A method is expanded once, so recursion and
// shared callees terminate; every call site appears once, at the shallowest depth.
func BuildCallGraph(ctx context.Context, store *graph.Graph, options CallGraphOptions) (CallGraph, error) {
	if options.Roots == "" {
		return CallGraph{}, fmt.Errorf("query: call graph roots must not be empty")
	}
	if options.MaxDepth < 1 || options.MaxDepth > MaxCallGraphDepth {
		return CallGraph{}, fmt.Errorf("query: call graph depth must be 1..%d", MaxCallGraphDepth)
	}
	if options.MaxEdges < 1 || options.MaxEdges > MaxCallGraphEdges {
		return CallGraph{}, fmt.Errorf("query: call graph edge limit must be 1..%d", MaxCallGraphEdges)
	}
	pattern, err := regexp.Compile(`^(?:` + options.Roots + `)$`)
	if err != nil {
		return CallGraph{}, err
	}
	walk := &callWalk{store: store, options: options}
	methods, err := walk.indexMethods(ctx)
	if err != nil {
		return CallGraph{}, err
	}
	var frontier []string
	var expand func(context.Context, string) ([]callEntry, error)
	switch options.Direction {
	case Callees:
		for name := range methods {
			if pattern.MatchString(name) {
				frontier = append(frontier, name)
			}
		}
		expand = func(ctx context.Context, name string) ([]callEntry, error) {
			return walk.callsOf(ctx, methods[name])
		}
	case Callers:
		callers, err := walk.indexCallers(ctx)
		if err != nil {
			return CallGraph{}, err
		}
		for name := range callers {
			if pattern.MatchString(name) {
				frontier = append(frontier, name)
			}
		}
		expand = func(_ context.Context, name string) ([]callEntry, error) { return callers[name], nil }
	default:
		return CallGraph{}, fmt.Errorf("query: unknown call graph direction %d", options.Direction)
	}
	slices.Sort(frontier)
	result := CallGraph{Roots: slices.Clone(frontier)}
	seen := make(map[string]bool, len(frontier))
	for _, name := range frontier {
		seen[name] = true
	}
	for depth := 1; len(frontier) > 0; depth++ {
		if depth > options.MaxDepth {
			for _, name := range frontier {
				if err := ctx.Err(); err != nil {
					return CallGraph{}, err
				}
				entries, err := expand(ctx, name)
				if err != nil {
					return CallGraph{}, err
				}
				if len(entries) > 0 {
					result.Truncated = true
					result.Reasons = append(result.Reasons, "depth")
					break
				}
			}
			break
		}
		var next []string
		for _, name := range frontier {
			entries, err := expand(ctx, name)
			if err != nil {
				return CallGraph{}, err
			}
			for _, entry := range entries {
				if len(result.Edges) == options.MaxEdges {
					result.Truncated = true
					result.Reasons = append(result.Reasons, "edges")
					return result, nil
				}
				entry.site.Depth = depth
				result.Edges = append(result.Edges, entry.site)
				follow := entry.site.Callee
				if options.Direction == Callers {
					follow = entry.site.Caller
				}
				if !seen[follow] {
					seen[follow] = true
					next = append(next, follow)
				}
			}
		}
		slices.Sort(next)
		frontier = next
	}
	return result, nil
}

type callWalk struct {
	store   *graph.Graph
	options CallGraphOptions
}

// indexMethods maps each method full name to its nodes. Several nodes share a name only when
// the frontend emits the same signature twice, and their calls are then merged.
func (walk *callWalk) indexMethods(ctx context.Context) (map[string][]schema.NodeID, error) {
	methods := map[string][]schema.NodeID{}
	first, end := walk.store.NodeRange(schema.Method)
	for node := first; node < end; node++ {
		if uint32(node)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if name := walk.store.String(node, schema.FullName); name != "" {
			methods[name] = append(methods[name], node)
		}
	}
	return methods, nil
}

// callsOf lists the call sites directly inside the given method nodes, in source order.
func (walk *callWalk) callsOf(ctx context.Context, methods []schema.NodeID) ([]callEntry, error) {
	var entries []callEntry
	for _, method := range methods {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		caller := walk.store.String(method, schema.FullName)
		entries = walk.appendCalls(entries, caller, method)
	}
	sortEntries(entries)
	return entries, nil
}

func (walk *callWalk) indexCallers(ctx context.Context) (map[string][]callEntry, error) {
	callers := map[string][]callEntry{}
	first, end := walk.store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		if uint32(method)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		caller := walk.store.String(method, schema.FullName)
		for _, entry := range walk.appendCalls(nil, caller, method) {
			callers[entry.site.Callee] = append(callers[entry.site.Callee], entry)
		}
	}
	for _, entries := range callers {
		sortEntries(entries)
	}
	return callers, nil
}

// appendCalls adds one entry per resolved target of each call below method, and one
// unresolved entry for a call that has no CALL edge.
func (walk *callWalk) appendCalls(entries []callEntry, caller string, method schema.NodeID) []callEntry {
	contained := walk.store.Out(method, schema.Contains)
	for contained.Next() {
		call := contained.Node()
		if walk.store.NodeKind(call) != schema.Call {
			continue
		}
		name := walk.store.String(call, schema.MethodFullName)
		if strings.HasPrefix(name, "<operator>.") {
			continue
		}
		line, column := walk.store.Uint(call, schema.LineNumber), walk.store.Uint(call, schema.ColumnNumber)
		resolved := false
		targets := walk.store.Out(call, schema.CallEdge)
		for targets.Next() {
			callee := walk.store.String(targets.Node(), schema.FullName)
			if callee == "" {
				continue
			}
			resolved = true
			entries = append(entries, callEntry{CallSiteOf(caller, callee, true, call), line, column})
		}
		if !resolved && name != "" {
			entries = append(entries, callEntry{CallSiteOf(caller, name, false, call), line, column})
		}
	}
	return entries
}

// CallSiteOf builds a call site that is not yet placed at a depth.
func CallSiteOf(caller, callee string, resolved bool, call schema.NodeID) CallSite {
	return CallSite{Caller: caller, Callee: callee, Resolved: resolved, Call: call}
}

func sortEntries(entries []callEntry) {
	slices.SortStableFunc(entries, func(left, right callEntry) int {
		if order := strings.Compare(left.site.Caller, right.site.Caller); order != 0 {
			return order
		}
		if left.line != right.line {
			return int(left.line) - int(right.line)
		}
		if left.column != right.column {
			return int(left.column) - int(right.column)
		}
		if order := strings.Compare(left.site.Callee, right.site.Callee); order != 0 {
			return order
		}
		return int(left.site.Call) - int(right.site.Call)
	})
}

package passes

import (
	"sort"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// addTypeStubs synthesises one schema.Type node per distinct non-sentinel
// TypeFullName string observed on EVAL_TYPE source node kinds (Identifier,
// Local, Member, MethodReturn, Call, Literal, MethodParameterIn,
// MethodParameterOut). Returns base unchanged (count=0) when no new Type nodes
// are needed; otherwise returns a fresh graph from graph.Rebuild.
//
// Note: this may incur a second full graph.Rebuild if addExternalStubs already
// ran; for very large graphs this double-rebuild may be a bottleneck. Merge
// into addExternalStubs if profiling shows the cost is significant.
func addTypeStubs(base *graph.Graph) (*graph.Graph, int, error) {
	existingTypes := make(map[string]struct{})
	first, end := base.NodeRange(schema.Type)
	for id := first; id < end; id++ {
		if full := base.String(id, schema.FullName); full != "" {
			existingTypes[full] = struct{}{}
		}
	}

	sourceKinds := []schema.NodeKind{
		schema.Identifier, schema.Local, schema.Member,
		schema.MethodReturn, schema.Call, schema.Literal,
		schema.MethodParameterIn, schema.MethodParameterOut,
	}
	seen := make(map[string]struct{})
	for _, kind := range sourceKinds {
		first, end := base.NodeRange(kind)
		for id := first; id < end; id++ {
			full := base.String(id, schema.TypeFullName)
			if full == "" || isStubSentinel(full) {
				continue
			}
			if _, ok := existingTypes[full]; ok {
				continue
			}
			seen[full] = struct{}{}
		}
	}

	if len(seen) == 0 {
		return base, 0, nil
	}

	sorted := make([]string, 0, len(seen))
	for full := range seen {
		sorted = append(sorted, full)
	}
	sort.Strings(sorted)

	rebuilder, err := graph.Rebuild(base, graph.Options{})
	if err != nil {
		return nil, 0, err
	}
	builder := rebuilder.Builder()

	for _, full := range sorted {
		handle, err := builder.AddNode(schema.Type)
		if err != nil {
			return nil, 0, err
		}
		if err := builder.SetString(handle, schema.FullName, full); err != nil {
			return nil, 0, err
		}
		if err := builder.SetString(handle, schema.Name, baseName(full)); err != nil {
			return nil, 0, err
		}
		if err := builder.SetString(handle, schema.TypeDeclFullName, full); err != nil {
			return nil, 0, err
		}
	}

	augmented, _, err := builder.Freeze()
	if err != nil {
		return nil, 0, err
	}
	return augmented, len(sorted), nil
}

// evalType emits one schema.EvalType edge from each EVAL_TYPE source node with
// a non-sentinel TypeFullName to the corresponding schema.Type node.
// addTypeStubs must have run before evalType so that every TypeFullName has a
// backing Type node.
func (runner *runner) evalType() {
	byFull := make(map[string]schema.NodeID)
	first, end := runner.store.NodeRange(schema.Type)
	for id := first; id < end; id++ {
		if full := runner.store.String(id, schema.FullName); full != "" {
			byFull[full] = id
		}
	}

	sourceKinds := []schema.NodeKind{
		schema.Identifier, schema.Local, schema.Member,
		schema.MethodReturn, schema.Call, schema.Literal,
		schema.MethodParameterIn, schema.MethodParameterOut,
	}
	for _, kind := range sourceKinds {
		first, end := runner.store.NodeRange(kind)
		for id := first; id < end; id++ {
			if runner.err != nil {
				return
			}
			full := runner.store.String(id, schema.TypeFullName)
			if repaired, ok := runner.callTypes[id]; ok {
				full = repaired
			}
			if full == "" || isStubSentinel(full) {
				continue
			}
			typeNode, ok := byFull[full]
			if !ok {
				continue
			}
			runner.edge(schema.EvalType, id, typeNode, 0)
		}
	}
}

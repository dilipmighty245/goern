package passes

import (
	"slices"
	"sort"

	"goern/cpg/schema"
)

// usedTypes types an identifier at one use. It differs from variableTypes in a
// single way: a definition that cannot reach this use does not count. The
// definitions that reach it come from the control-flow graph (reachingDefinitions);
// where that cannot be trusted the structural rule below applies, and failing that
// the flow-insensitive answer. Uses of variables that are not defined only in this
// method, and variables with a single definition, never take this path.
func (res *resolver) usedTypes(use, declaration schema.NodeID) classSet {
	defining := res.definitions[declaration]
	if len(defining) < 2 || res.opaque[declaration] || res.runner.kind(declaration) != schema.Local {
		return res.variableTypes(declaration)
	}
	live, ok := res.reachingDefinitions(use, defining)
	if !ok {
		live = nil
		for _, definition := range defining {
			if !res.excludesDefinition(definition, use) {
				live = append(live, definition)
			}
		}
	}
	if len(live) == len(defining) || len(live) == 0 {
		return res.variableTypes(declaration)
	}
	return res.uses.get(use, func() classSet {
		sets := make([]classSet, 0, len(live))
		for _, definition := range live {
			set := res.definitionTypes(definition, declaration)
			if set == nil {
				return nil
			}
			sets = append(sets, set)
		}
		return res.union(sets...)
	})
}

// trustedControl are the control structures whose control flow the CFG models
// faithfully: both outcomes of a branch, loops that may run zero times, handlers
// that start at any call of the protected body. A with statement may swallow an
// exception, a match lays its alternatives out in sequence, and the CFG is
// not exact about either.
var trustedControl = map[string]bool{"IF": true, "ELSE": true, "FOR": true, "WHILE": true, "TRY": true, "CATCH": true,
	"FINALLY": true}

// kills reports whether a definition certainly replaces the earlier ones when it
// is reached: it is not nested in a construct that the CFG does not model
// faithfully, and not in an operand that a short circuit may skip.
func (res *resolver) kills(definition schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	owner := index.Owner[definition]
	for node := index.Parent[definition]; node != 0 && node != owner; node = index.Parent[node] {
		switch runner.kind(node) {
		case schema.Unknown:
			return false
		case schema.ControlStructure:
			if !trustedControl[runner.store.String(node, schema.ControlStructureType)] {
				return false
			}
		case schema.Call:
			switch runner.name(node) {
			case "<operator>.logicalAnd", "<operator>.logicalOr", "<operator>.conditional":
				return false
			}
		}
	}
	return true
}

// inFinally reports whether the node lies in a finally clause. Control also gets
// there through return, break and continue, which the CFG does not route through it.
func (res *resolver) inFinally(node schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	owner := index.Owner[node]
	for parent := index.Parent[node]; parent != 0 && parent != owner; parent = index.Parent[parent] {
		if runner.kind(parent) == schema.ControlStructure && runner.store.String(parent, schema.ControlStructureType) == "FINALLY" {
			return true
		}
	}
	return false
}

// reachingDefinitions finds the definitions of one variable that can reach a use
// by walking the control-flow graph backwards from the use. A killing definition
// ends a path; a weak one (see kills) is recorded and the path goes on. It reports
// false, so that the caller falls back, when the answer cannot be trusted: a
// definition lies in another method (global, nonlocal, closures), the use is in a
// finally clause or not in the CFG, or a path reaches the entry of the method
// without a definition, which in a valid program means the CFG is missing an edge.
func (res *resolver) reachingDefinitions(use schema.NodeID, defining []schema.NodeID) ([]schema.NodeID, bool) {
	runner := res.runner
	owner := runner.index.Owner[use]
	isDefinition := make(map[schema.NodeID]bool, len(defining))
	for _, definition := range defining {
		if runner.index.Owner[definition] != owner {
			return nil, false
		}
		isDefinition[definition] = true
	}
	if res.inFinally(use) {
		return nil, false
	}
	if !res.hasPredecessors {
		predecessors, err := runner.cfg.ReverseContext(runner.ctx, runner.store.NodeCount())
		if err != nil {
			return nil, false
		}
		res.predecessors, res.hasPredecessors = predecessors, true
	}
	if len(res.predecessors.Out(use)) == 0 {
		return nil, false
	}
	visited := map[schema.NodeID]bool{use: true}
	stack := []schema.NodeID{use}
	var live []schema.NodeID
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, parent := range res.predecessors.Out(node) {
			if runner.kind(parent) == schema.Method {
				return nil, false
			}
			if isDefinition[parent] {
				live = append(live, parent)
				if res.kills(parent) {
					continue
				}
			}
			if !visited[parent] {
				visited[parent] = true
				stack = append(stack, parent)
			}
		}
	}
	sort.Slice(live, func(i, j int) bool { return live[i] < live[j] })
	return slices.Compact(live), true
}

// excludesDefinition reports whether the definition lies in a different arm of
// an if statement than the use, with no loop around that statement.
func (res *resolver) excludesDefinition(definition, use schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	if index.Owner[definition] != index.Owner[use] || runner.kind(definition) != schema.Call {
		return false
	}
	below := make(map[schema.NodeID]schema.NodeID)
	for node, child := definition, schema.NodeID(0); node != 0; child, node = node, index.Parent[node] {
		below[node] = child
	}
	for node, child := use, schema.NodeID(0); node != 0; child, node = node, index.Parent[node] {
		other, shared := below[node]
		if !shared {
			continue
		}
		if runner.kind(node) != schema.ControlStructure || runner.store.String(node, schema.ParserTypeName) != "if_statement" ||
			!res.isArm(child) || !res.isArm(other) || child == other {
			return false
		}
		return !res.insideLoop(node)
	}
	return false
}

// isArm reports whether a child of an if statement is one of its alternative
// bodies rather than its condition.
func (res *resolver) isArm(node schema.NodeID) bool {
	runner := res.runner
	switch runner.kind(node) {
	case schema.Block:
		return true
	case schema.ControlStructure:
		parser := runner.store.String(node, schema.ParserTypeName)
		return parser == "elif_clause" || parser == "else_clause"
	}
	return false
}

// insideLoop reports whether a loop statement encloses the node within its method.
func (res *resolver) insideLoop(node schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	owner := index.Owner[node]
	for parent := index.Parent[node]; parent != 0 && parent != owner; parent = index.Parent[parent] {
		if runner.kind(parent) == schema.ControlStructure {
			switch runner.store.String(parent, schema.ParserTypeName) {
			case "for_statement", "while_statement":
				return true
			}
		}
	}
	return false
}

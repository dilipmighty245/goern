package scan

import (
	"context"
	"regexp"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// program is the read-only view of an analyzed C graph that the queries share. It
// stands for the parts of Joern's traversal language that its C queries use:
// AST ancestors and descendants, the declaration an identifier refers to, the
// type of an expression, and the dominators and post-dominators of a CFG node.
type program struct {
	store *graph.Graph
	index *analysis.Index
	cfg   analysis.Relation

	referencing map[schema.NodeID][]schema.NodeID
	trees       map[schema.NodeID]*dominance
}

func newProgram(ctx context.Context, store *graph.Graph) (*program, error) {
	index, err := analysis.NewIndex(ctx, store)
	if err != nil {
		return nil, err
	}
	cfg, err := analysis.LoadRelationContext(ctx, store, schema.CFG)
	if err != nil {
		return nil, err
	}
	return &program{store: store, index: index, cfg: cfg, trees: make(map[schema.NodeID]*dominance)}, nil
}

func (p *program) kind(node schema.NodeID) schema.NodeKind { return p.store.NodeKind(node) }
func (p *program) name(node schema.NodeID) string          { return p.store.String(node, schema.Name) }
func (p *program) code(node schema.NodeID) string          { return p.store.String(node, schema.Code) }
func (p *program) argument(call schema.NodeID, position int32) schema.NodeID {
	return p.index.Argument(call, position)
}

// descendants are the nodes of the AST rooted at node, the node first (Joern's ast).
func (p *program) descendants(node schema.NodeID) []schema.NodeID {
	result := []schema.NodeID{node}
	for i := 0; i < len(result) && len(result) < 1<<20; i++ {
		result = append(result, p.index.AST(result[i])...)
	}
	return result
}

// ancestors are the AST parents of node, nearest first, node excluded (inAstMinusLeaf).
func (p *program) ancestors(node schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for parent, steps := p.index.Parent[node], 0; parent != 0 && steps < 4096; parent, steps = p.index.Parent[parent], steps+1 {
		result = append(result, parent)
	}
	return result
}

// calls are the calls of a method that are not operators.
func (p *program) calls(method schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for _, node := range p.index.Members(method) {
		if p.kind(node) == schema.Call {
			result = append(result, node)
		}
	}
	return result
}

// controlStructures are the control structures in the AST of a method.
func (p *program) controlStructures(method schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for _, node := range p.index.Members(method) {
		if p.kind(node) == schema.ControlStructure {
			result = append(result, node)
		}
	}
	return result
}

// condition is the condition expression of a control structure, or zero.
func (p *program) condition(node schema.NodeID) schema.NodeID {
	cursor := p.store.Out(node, schema.Condition)
	if cursor.Next() {
		return cursor.Node()
	}
	return 0
}

// declaration is the local or parameter an identifier refers to.
func (p *program) declaration(identifier schema.NodeID) schema.NodeID {
	cursor := p.store.Out(identifier, schema.Ref)
	if cursor.Next() {
		return cursor.Node()
	}
	return 0
}

// referencingIdentifiers are the identifiers that refer to a declaration.
func (p *program) referencingIdentifiers(declaration schema.NodeID) []schema.NodeID {
	if p.referencing == nil {
		p.referencing = make(map[schema.NodeID][]schema.NodeID)
		first, end := p.store.NodeRange(schema.Identifier)
		for node := first; node < end; node++ {
			if d := p.declaration(node); d != 0 {
				p.referencing[d] = append(p.referencing[d], node)
			}
		}
	}
	return p.referencing[declaration]
}

// parameters are the parameters of a method, in order.
func (p *program) parameters(method schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for _, node := range p.index.AST(method) {
		if p.kind(node) == schema.MethodParameterIn {
			result = append(result, node)
		}
	}
	return result
}

// locals are the local variables declared in a method.
func (p *program) locals(method schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for _, node := range p.index.Members(method) {
		if p.kind(node) == schema.Local {
			result = append(result, node)
		}
	}
	return result
}

// regular matches the whole string, as Joern's name and code steps do.
func regular(pattern string) *regexp.Regexp { return regexp.MustCompile("^(?:" + pattern + ")$") }

var typeQualifiers = map[string]bool{"const": true, "volatile": true, "static": true, "register": true, "extern": true, "auto": true, "restrict": true}

// typeOf is the declared type of an expression where it is known: an identifier's
// variable, a literal, a cast. The empty string means unknown.
func (p *program) typeOf(node schema.NodeID) string {
	switch p.kind(node) {
	case schema.Identifier:
		if declaration := p.declaration(node); declaration != 0 {
			return normalizeType(p.store.String(declaration, schema.TypeFullName))
		}
	case schema.Literal:
		return normalizeType(p.store.String(node, schema.TypeFullName))
	case schema.Call:
		if p.name(node) == "<operator>.cast" {
			if reference := p.argument(node, 1); reference != 0 && p.kind(reference) == schema.TypeRef {
				return normalizeType(p.store.String(reference, schema.TypeFullName))
			}
		}
	}
	return ""
}

// normalizeType drops storage and cv qualifiers and collapses blanks.
func normalizeType(text string) string {
	var kept []string
	for _, word := range strings.Fields(text) {
		if !typeQualifiers[word] {
			kept = append(kept, word)
		}
	}
	return strings.Join(kept, " ")
}

func isAssignmentName(name string) bool {
	switch name {
	case "<operator>.assignment", "<operator>.assignmentOr", "<operator>.assignmentAnd", "<operator>.assignmentXor",
		"<operator>.assignmentArithmeticShiftRight", "<operator>.assignmentLogicalShiftRight", "<operator>.assignmentShiftLeft":
		return true
	}
	return isAssignmentArithmetic(name)
}

// isAssignmentArithmetic are Joern's assignmentAndArithmetic operators.
func isAssignmentArithmetic(name string) bool {
	switch name {
	case "<operator>.assignmentPlus", "<operator>.assignmentMinus", "<operator>.assignmentMultiplication",
		"<operator>.assignmentDivision", "<operator>.assignmentExponentiation", "<operator>.assignmentModulo",
		"<operator>.preIncrement", "<operator>.postIncrement", "<operator>.preDecrement", "<operator>.postDecrement":
		return true
	}
	return false
}

func isArithmeticName(name string) bool {
	switch name {
	case "<operator>.addition", "<operator>.subtraction", "<operator>.division", "<operator>.multiplication",
		"<operator>.exponentiation", "<operator>.modulo":
		return true
	}
	return isAssignmentArithmetic(name)
}

func isArrayAccessName(name string) bool {
	switch name {
	case "<operator>.computedMemberAccess", "<operator>.indirectComputedMemberAccess", "<operator>.indexAccess", "<operator>.indirectIndexAccess":
		return true
	}
	return false
}

// dominance holds the immediate dominators and post-dominators of one method's CFG.
type dominance struct {
	idom, ipdom map[schema.NodeID]schema.NodeID
}

func (p *program) dominance(method schema.NodeID) *dominance {
	if tree := p.trees[method]; tree != nil {
		return tree
	}
	exit := p.index.Exit[method]
	nodes := []schema.NodeID{method}
	position := map[schema.NodeID]int{method: 0}
	for head := 0; head < len(nodes); head++ {
		for _, target := range p.cfg.Out(nodes[head]) {
			if _, seen := position[target]; !seen && p.index.Owner[target] == method {
				position[target] = len(nodes)
				nodes = append(nodes, target)
			}
		}
	}
	succ := make([][]int, len(nodes))
	pred := make([][]int, len(nodes))
	for i, node := range nodes {
		for _, target := range p.cfg.Out(node) {
			if j, ok := position[target]; ok {
				succ[i] = append(succ[i], j)
				pred[j] = append(pred[j], i)
			}
		}
	}
	tree := &dominance{idom: make(map[schema.NodeID]schema.NodeID), ipdom: make(map[schema.NodeID]schema.NodeID)}
	for i, d := range immediateDominators(len(nodes), 0, succ, pred) {
		if d >= 0 && i != 0 {
			tree.idom[nodes[i]] = nodes[d]
		}
	}
	if j, ok := position[exit]; ok {
		for i, d := range immediateDominators(len(nodes), j, pred, succ) {
			if d >= 0 && i != j {
				tree.ipdom[nodes[i]] = nodes[d]
			}
		}
	}
	p.trees[method] = tree
	return tree
}

// dominatedBy are the nodes that dominate node, nearest first, node excluded
// (Joern's dominatedBy). postDominatedBy are those that post-dominate it.
func (p *program) dominatedBy(node schema.NodeID) []schema.NodeID {
	return chain(p.dominance(p.index.Owner[node]).idom, node)
}

func (p *program) postDominatedBy(node schema.NodeID) []schema.NodeID {
	return chain(p.dominance(p.index.Owner[node]).ipdom, node)
}

func chain(parent map[schema.NodeID]schema.NodeID, node schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	for next, ok := parent[node]; ok && len(result) < 1<<20; next, ok = parent[next] {
		result = append(result, next)
	}
	return result
}

// immediateDominators is the Cooper-Harvey-Kennedy algorithm: idom[i] for every
// node reachable from entry along succ, -1 for the rest.
func immediateDominators(n, entry int, succ, pred [][]int) []int {
	order := make([]int, 0, n)
	state := make([]uint8, n)
	type frame struct{ node, next int }
	stack := []frame{{entry, 0}}
	state[entry] = 1
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next < len(succ[top.node]) {
			child := succ[top.node][top.next]
			top.next++
			if state[child] == 0 {
				state[child] = 1
				stack = append(stack, frame{child, 0})
			}
			continue
		}
		order = append(order, top.node)
		stack = stack[:len(stack)-1]
	}
	rank := make([]int, n)
	for i := range rank {
		rank[i] = -1
	}
	for i, node := range order {
		rank[node] = i
	}
	idom := make([]int, n)
	for i := range idom {
		idom[i] = -1
	}
	idom[entry] = entry
	intersect := func(a, b int) int {
		for a != b {
			for rank[a] < rank[b] {
				a = idom[a]
			}
			for rank[b] < rank[a] {
				b = idom[b]
			}
		}
		return a
	}
	for changed := true; changed; {
		changed = false
		for i := len(order) - 2; i >= 0; i-- {
			node := order[i]
			next := -1
			for _, q := range pred[node] {
				if rank[q] < 0 || idom[q] < 0 {
					continue
				}
				if next < 0 {
					next = q
				} else {
					next = intersect(q, next)
				}
			}
			if next >= 0 && idom[node] != next {
				idom[node] = next
				changed = true
			}
		}
	}
	return idom
}

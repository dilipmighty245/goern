package passes

import (
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// dominance computes immediate dominators and immediate post-dominators with the
// Cooper-Harvey-Kennedy algorithm, one method at a time, and emits DOMINATE and
// POST_DOMINATE edges from each node to its immediate (post-)dominator. The
// method node itself is the dominance root; the METHOD_RETURN node is the
// post-dominance root. A node without a path from the root, or without a path to
// the exit, gets no edge rather than an invented one.
func (runner *runner) dominance() {
	count := int(runner.store.NodeCount()) + 1
	reverse, err := runner.cfg.ReverseContext(runner.ctx, runner.store.NodeCount())
	if err != nil {
		runner.err = err
		return
	}
	rank := make([]uint32, count)
	immediate := make([]schema.NodeID, count)
	seen := make([]bool, count)
	type frame struct {
		node     schema.NodeID
		finished bool
	}
	intersect := func(left, right schema.NodeID) schema.NodeID {
		for left != right {
			for rank[left] > rank[right] {
				left = immediate[left]
			}
			for rank[right] > rank[left] {
				right = immediate[right]
			}
		}
		return left
	}
	// walk computes immediate dominators of root over the forward relation
	// (successors), using predecessors to intersect candidate dominators, and
	// emits one DOMINATE/POST_DOMINATE edge per reachable non-root node.
	walk := func(method, root schema.NodeID, forward, predecessors analysis.Relation, kind schema.EdgeKind) {
		var postorder []schema.NodeID
		stack := []frame{{node: root}}
		for len(stack) > 0 {
			item := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if item.finished {
				postorder = append(postorder, item.node)
				continue
			}
			if seen[item.node] {
				continue
			}
			seen[item.node] = true
			stack = append(stack, frame{node: item.node, finished: true})
			for _, successor := range forward.Out(item.node) {
				if runner.index.Owner[successor] == method && !seen[successor] {
					stack = append(stack, frame{node: successor})
				}
			}
		}
		for i := 0; i < len(postorder)/2; i++ {
			last := len(postorder) - 1 - i
			postorder[i], postorder[last] = postorder[last], postorder[i]
		}
		for i, node := range postorder {
			rank[node] = uint32(i + 1)
		}
		immediate[root] = root
		changed := true
		for changed {
			if err := runner.ctx.Err(); err != nil {
				runner.err = err
				return
			}
			changed = false
			for _, node := range postorder {
				if node == root {
					continue
				}
				var parent schema.NodeID
				for _, predecessor := range predecessors.Out(node) {
					if immediate[predecessor] != 0 {
						if parent == 0 {
							parent = predecessor
						} else {
							parent = intersect(parent, predecessor)
						}
					}
				}
				if parent != 0 && immediate[node] != parent {
					immediate[node] = parent
					changed = true
				}
			}
		}
		for _, node := range postorder {
			if node != root && immediate[node] != 0 {
				runner.edge(kind, node, immediate[node], 0)
			}
		}
		for _, node := range postorder {
			rank[node], immediate[node], seen[node] = 0, 0, false
		}
	}
	for _, method := range runner.index.Methods {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		walk(method, method, runner.cfg, reverse, schema.Dominate)
		if runner.err != nil {
			return
		}
		exit := runner.index.Exit[method]
		if exit != 0 {
			walk(method, exit, reverse, runner.cfg, schema.PostDominate)
			if runner.err != nil {
				return
			}
		}
	}
}

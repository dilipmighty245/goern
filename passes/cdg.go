package passes

import (
	"goern/cpg/schema"
)

// controlDependence computes post-dominators with the Cooper-Harvey-Kennedy
// algorithm on the reversed CFG. Nodes without an exit-reaching path have no
// post-dominator/CDG result rather than an invented edge to the exit.
func (runner *runner) controlDependence() {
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
	for _, method := range runner.index.Methods {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		exit := runner.index.Exit[method]
		var postorder []schema.NodeID
		stack := []frame{{node: exit}}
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
			for _, parent := range reverse.Out(item.node) {
				if runner.index.Owner[parent] == method && !seen[parent] {
					stack = append(stack, frame{node: parent})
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
		immediate[exit] = exit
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
		changed := true
		for changed {
			if err := runner.ctx.Err(); err != nil {
				runner.err = err
				return
			}
			changed = false
			for _, node := range postorder {
				if node == exit {
					continue
				}
				var parent schema.NodeID
				for _, successor := range runner.cfg.Out(node) {
					if immediate[successor] != 0 {
						if parent == 0 {
							parent = successor
						} else {
							parent = intersect(parent, successor)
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
			if len(runner.cfg.Out(node)) < 2 {
				continue
			}
			for _, successor := range runner.cfg.Out(node) {
				if rank[successor] == 0 {
					continue
				}
				for dependent := successor; dependent != immediate[node]; dependent = immediate[dependent] {
					if dependent == 0 {
						break
					}
					runner.edge(schema.CDG, node, dependent, 0)
					if immediate[dependent] == dependent {
						break
					}
				}
			}
		}
		for _, node := range postorder {
			rank[node], immediate[node] = 0, 0
		}
	}
}

package taint

// cost orders the states of a search: first by the assumed argument hops on the
// path that reached them, then by the length of that path. Without assumed edges
// the length alone orders them and the search is the plain breadth-first one.
type cost struct{ hops, depth int32 }

func (left cost) less(right cost) bool {
	if left.hops != right.hops {
		return left.hops < right.hops
	}
	return left.depth < right.depth
}

type entry struct {
	index int
	cost  cost
}

// priority is a binary min-heap of state indexes. Ties are broken by the index,
// which is the order of discovery, so the search is deterministic.
type priority struct{ items []entry }

func (heap *priority) len() int { return len(heap.items) }

func (heap *priority) before(i, j int) bool {
	left, right := heap.items[i], heap.items[j]
	if left.cost != right.cost {
		return left.cost.less(right.cost)
	}
	return left.index < right.index
}

func (heap *priority) push(index int, order cost) {
	heap.items = append(heap.items, entry{index, order})
	for child := len(heap.items) - 1; child > 0; {
		parent := (child - 1) / 2
		if !heap.before(child, parent) {
			break
		}
		heap.items[child], heap.items[parent] = heap.items[parent], heap.items[child]
		child = parent
	}
}

func (heap *priority) pop() (int, cost) {
	top := heap.items[0]
	last := len(heap.items) - 1
	heap.items[0] = heap.items[last]
	heap.items = heap.items[:last]
	for parent := 0; ; {
		small, left, right := parent, 2*parent+1, 2*parent+2
		if left < last && heap.before(left, small) {
			small = left
		}
		if right < last && heap.before(right, small) {
			small = right
		}
		if small == parent {
			break
		}
		heap.items[parent], heap.items[small] = heap.items[small], heap.items[parent]
		parent = small
	}
	return top.index, top.cost
}

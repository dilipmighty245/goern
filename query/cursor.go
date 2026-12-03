// Package query implements lazy value cursors over snapshot-owned NodeIDs.
// Cursor traversal allocates nothing; regex compilation and result encoding
// are separate setup/output costs. Close the graph only after all cursors end.
package query

import (
	"fmt"
	"regexp"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

const maxStages = 8

type CPG struct{ store *graph.Graph }

func New(store *graph.Graph) CPG { return CPG{store} }
func (cpg CPG) Nodes(kind schema.NodeKind) NodeCursor {
	first, end := cpg.store.NodeRange(kind)
	cursor := NodeCursor{store: cpg.store, next: first, end: end}
	cursor.stages[0].kind = kind
	return cursor
}
func (cpg CPG) Method() NodeCursor { return cpg.Nodes(schema.Method) }
func (cpg CPG) Call() NodeCursor   { return cpg.Nodes(schema.Call) }

type stage struct {
	edge        schema.EdgeKind
	kind        schema.NodeKind
	name        string
	exact       bool
	pattern     *regexp.Regexp
	argument    int32
	hasArgument bool
}
type NodeCursor struct {
	store           *graph.Graph
	stages          [maxStages]stage
	frames          [maxStages]graph.NeighborCursor
	last, depth     int
	next, end, node schema.NodeID
	err             error
	done            bool
}

func (cursor NodeCursor) NameExact(name string) NodeCursor {
	cursor.stages[cursor.last].name = name
	cursor.stages[cursor.last].exact = true
	return cursor
}
func (cursor NodeCursor) NameRegex(pattern string) NodeCursor {
	if cursor.err != nil {
		return cursor
	}
	cursor.stages[cursor.last].pattern, cursor.err = regexp.Compile(pattern)
	return cursor
}
func (cursor NodeCursor) Out(kind schema.EdgeKind) NodeCursor {
	if !kind.Valid() {
		cursor.err = fmt.Errorf("query: invalid relation")
		return cursor
	}
	if cursor.last+1 == maxStages {
		cursor.err = fmt.Errorf("query: traversal exceeds %d stages", maxStages)
		return cursor
	}
	cursor.last++
	cursor.stages[cursor.last].edge = kind
	return cursor
}
func (cursor NodeCursor) Call() NodeCursor {
	cursor = cursor.Out(schema.Contains)
	cursor.stages[cursor.last].kind = schema.Call
	return cursor
}
func (cursor NodeCursor) Argument(position int32) NodeCursor {
	cursor = cursor.Out(schema.Argument)
	cursor.stages[cursor.last].argument = position
	cursor.stages[cursor.last].hasArgument = true
	return cursor
}
func (cursor *NodeCursor) Next() bool {
	if cursor.err != nil || cursor.done {
		return false
	}
	for {
		var node schema.NodeID
		if cursor.depth == 0 {
			if cursor.next >= cursor.end {
				cursor.done = true
				return false
			}
			node = cursor.next
			cursor.next++
		} else {
			if !cursor.frames[cursor.depth].Next() {
				cursor.depth--
				continue
			}
			node = cursor.frames[cursor.depth].Node()
		}
		filter := &cursor.stages[cursor.depth]
		if filter.kind.Valid() && cursor.store.NodeKind(node) != filter.kind {
			continue
		}
		if filter.exact || filter.pattern != nil {
			name := cursor.store.String(node, schema.Name)
			if filter.exact && filter.name != name {
				continue
			}
			if filter.pattern != nil && !filter.pattern.MatchString(name) {
				continue
			}
		}
		if filter.hasArgument && cursor.store.Int(node, schema.ArgumentIndex) != filter.argument {
			continue
		}
		if cursor.depth == cursor.last {
			cursor.node = node
			return true
		}
		cursor.depth++
		cursor.frames[cursor.depth] = cursor.store.Out(node, cursor.stages[cursor.depth].edge)
	}
}
func (cursor *NodeCursor) Node() schema.NodeID { return cursor.node }
func (cursor *NodeCursor) Err() error          { return cursor.err }

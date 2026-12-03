package graph

import "goern/cpg/schema"

// Rebuilder stages a base graph's full contents into a Builder so new nodes and
// edges can be added to an effectively frozen graph. Node insertion requires
// pre-freeze planning: a kind's ID range is only ever assigned once, by Freeze,
// so inserting a node after that would shift every later kind's range and
// invalidate every NodeID already recorded anywhere downstream. Rebuild restages
// the base graph's nodes and edges as ordinary Builder input instead of mutating
// the frozen arrays in place, and relies on Freeze to assign a fresh, consistent
// layout across old and new nodes together. The base graph is read but not
// modified or closed; it remains usable after Rebuild returns.
type Rebuilder struct {
	builder *Builder
	handles []Handle
}

// Rebuild restages every node and edge of base into a new Builder, preserving
// each node's kind, properties and participation in every edge kind, including
// ones base did not declare as overlay-replaceable. Old() translates a NodeID
// from base into the Handle of its restaged copy; combine it with the
// Builder's ordinary AddNode/AddEdge to plan new nodes and edges that reference
// existing ones, then call Freeze to obtain the rebuilt graph. IDs are not
// stable across the rebuild: resolve every root freshly through the returned
// IDMap after Freeze rather than reusing NodeIDs from base.
func Rebuild(base *Graph, options Options) (*Rebuilder, error) {
	if base == nil || base.closed {
		return nil, ErrClosed
	}
	builder := NewBuilder(options)
	handles := make([]Handle, base.nodeCount+1)
	for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
		first, end := base.NodeRange(kind)
		for id := first; id < end; id++ {
			handle, err := builder.AddNode(kind)
			if err != nil {
				return nil, err
			}
			handles[id] = handle
			if err := restageProperties(builder, base, id, handle); err != nil {
				return nil, err
			}
		}
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		adjacency := &base.edges[kind]
		if len(adjacency.offsets) == 0 {
			continue
		}
		for source := schema.NodeID(1); uint32(source) <= base.nodeCount; source++ {
			cursor := base.Out(source, kind)
			for cursor.Next() {
				value := base.InternedString(cursor.Property())
				if err := builder.AddEdgeWithProperty(kind, handles[source], handles[cursor.Node()], value); err != nil {
					return nil, err
				}
			}
		}
	}
	return &Rebuilder{builder: builder, handles: handles}, nil
}

func restageProperties(builder *Builder, base *Graph, id schema.NodeID, handle Handle) error {
	for property := schema.StringProperty(1); property < schema.StringPropertyCount; property++ {
		if value := base.String(id, property); value != "" {
			if err := builder.SetString(handle, property, value); err != nil {
				return err
			}
		}
	}
	for property := schema.UintProperty(1); property < schema.UintPropertyCount; property++ {
		if value := base.Uint(id, property); value != 0 {
			if err := builder.SetUint(handle, property, value); err != nil {
				return err
			}
		}
	}
	for property := schema.IntProperty(1); property < schema.IntPropertyCount; property++ {
		if value := base.Int(id, property); value != 0 {
			if err := builder.SetInt(handle, property, value); err != nil {
				return err
			}
		}
	}
	for property := schema.ByteProperty(1); property < schema.BytePropertyCount; property++ {
		if value := base.Byte(id, property); value != 0 {
			if err := builder.SetByte(handle, property, value); err != nil {
				return err
			}
		}
	}
	return nil
}

// Builder exposes the underlying Builder so callers can add new nodes/edges
// alongside the restaged base graph, then call its Freeze.
func (rebuilder *Rebuilder) Builder() *Builder { return rebuilder.builder }

// Old translates a NodeID from the graph passed to Rebuild into the Handle of
// its restaged copy in Builder(). It returns 0 for an invalid or out-of-range
// ID, matching IDMap.Resolve's treatment of an unknown Handle.
func (rebuilder *Rebuilder) Old(id schema.NodeID) Handle {
	if id == 0 || uint64(id) >= uint64(len(rebuilder.handles)) {
		return 0
	}
	return rebuilder.handles[id]
}

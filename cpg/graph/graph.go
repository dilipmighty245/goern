// Package graph implements an immutable CPG with per-kind, typed property
// columns and per-label CSR adjacency. Graphs are safe for concurrent readers.
// Close requires exclusive ownership: all readers, cursors and borrowed strings
// must stop using mapped data before Close is called.
package graph

import (
	"goern/cpg/intern"
	"goern/cpg/schema"
)

type csr struct {
	offsets    []uint32
	targets    []schema.NodeID
	properties []schema.StringID
}

// Graph owns a frozen snapshot and, when opened from disk, its mapping. It must
// not be copied after first use; pass *Graph to share read access.
type Graph struct {
	starts    [schema.NodeKindCount + 1]uint32
	parts     [schema.NodeKindCount]columns
	edges     [schema.EdgeKindCount]csr
	strings   intern.Table
	nodeCount uint32
	edgeCount uint32
	mapped    []byte
	closed    bool
}

func (graph *Graph) NodeCount() uint32 { return graph.nodeCount }
func (graph *Graph) EdgeCount() uint32 { return graph.edgeCount }
func (graph *Graph) IsMapped() bool    { return graph.mapped != nil }

// NodeRange returns a half-open interval. NodeID(0) is never in a valid range.
func (graph *Graph) NodeRange(kind schema.NodeKind) (schema.NodeID, schema.NodeID) {
	if graph.closed || !kind.Valid() {
		return 0, 0
	}
	return schema.NodeID(graph.starts[kind]), schema.NodeID(graph.starts[kind+1])
}

func (graph *Graph) NodeKind(id schema.NodeID) schema.NodeKind {
	if id == 0 || uint32(id) > graph.nodeCount {
		return schema.InvalidNode
	}
	lower, upper := 1, int(schema.NodeKindCount)
	for lower+1 < upper {
		middle := (lower + upper) / 2
		if graph.starts[middle] <= uint32(id) {
			lower = middle
		} else {
			upper = middle
		}
	}
	return schema.NodeKind(lower)
}

func (graph *Graph) locate(id schema.NodeID) (*columns, uint32) {
	kind := graph.NodeKind(id)
	if kind == schema.InvalidNode {
		return nil, 0
	}
	return &graph.parts[kind], uint32(id) - graph.starts[kind]
}

func valueAt[Element any](column []Element, local uint32) Element {
	if uint64(local) < uint64(len(column)) {
		return column[local]
	}
	var zero Element
	return zero
}

func (graph *Graph) StringID(id schema.NodeID, property schema.StringProperty) schema.StringID {
	part, local := graph.locate(id)
	if part == nil || !property.Valid() {
		return 0
	}
	return valueAt(part.strings[property], local)
}

// String returns a borrowed, zero-copy string. Clone it before closing a mapping
// if it must outlive the graph. Missing properties and invalid IDs return "".
func (graph *Graph) String(id schema.NodeID, property schema.StringProperty) string {
	return graph.strings.At(graph.StringID(id, property))
}

func (graph *Graph) InternedString(id schema.StringID) string { return graph.strings.At(id) }

func (graph *Graph) Uint(id schema.NodeID, property schema.UintProperty) uint32 {
	part, local := graph.locate(id)
	if part == nil || !property.Valid() {
		return 0
	}
	return valueAt(part.uints[property], local)
}

func (graph *Graph) Int(id schema.NodeID, property schema.IntProperty) int32 {
	part, local := graph.locate(id)
	if part == nil || !property.Valid() {
		return 0
	}
	return valueAt(part.ints[property], local)
}

func (graph *Graph) Byte(id schema.NodeID, property schema.ByteProperty) uint8 {
	part, local := graph.locate(id)
	if part == nil || !property.Valid() {
		return 0
	}
	return valueAt(part.bytes[property], local)
}

// NeighborCursor is a value iterator; construction and iteration allocate
// nothing. Edge properties are StringIDs into the graph's shared string pool.
type NeighborCursor struct {
	targets    []schema.NodeID
	properties []schema.StringID
	position   int
	node       schema.NodeID
	property   schema.StringID
}

func (graph *Graph) Out(id schema.NodeID, kind schema.EdgeKind) NeighborCursor {
	if id == 0 || uint32(id) > graph.nodeCount || !kind.Valid() {
		return NeighborCursor{}
	}
	adjacency := &graph.edges[kind]
	if len(adjacency.offsets) == 0 {
		return NeighborCursor{}
	}
	start, end := adjacency.offsets[id-1], adjacency.offsets[id]
	cursor := NeighborCursor{targets: adjacency.targets[start:end]}
	if len(adjacency.properties) > 0 {
		cursor.properties = adjacency.properties[start:end]
	}
	return cursor
}

func (cursor *NeighborCursor) Next() bool {
	if cursor.position == len(cursor.targets) {
		return false
	}
	cursor.node = cursor.targets[cursor.position]
	if len(cursor.properties) != 0 {
		cursor.property = cursor.properties[cursor.position]
	}
	cursor.position++
	return true
}

func (cursor *NeighborCursor) Node() schema.NodeID       { return cursor.node }
func (cursor *NeighborCursor) Property() schema.StringID { return cursor.property }
func (cursor *NeighborCursor) Count() int                { return len(cursor.targets) }

type Stats struct {
	Nodes          uint32
	Edges          uint32
	Strings        uint32
	StringBytes    uint32
	PropertyBytes  uint64
	AdjacencyBytes uint64
	StorageBytes   uint64
}

// Stats counts logical array bytes, excluding capacity slack, graph metadata,
// the temporary IDMap, allocator overhead and mapped file padding. Measure RSS
// in an isolated process to evaluate the actual working set.
func (graph *Graph) Stats() Stats {
	stats := Stats{Nodes: graph.nodeCount, Edges: graph.edgeCount,
		Strings: graph.strings.Len(), StringBytes: graph.strings.ByteLen()}
	for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
		part := &graph.parts[kind]
		for _, column := range part.strings {
			stats.PropertyBytes += uint64(len(column)) * 4
		}
		for _, column := range part.uints {
			stats.PropertyBytes += uint64(len(column)) * 4
		}
		for _, column := range part.ints {
			stats.PropertyBytes += uint64(len(column)) * 4
		}
		for _, column := range part.bytes {
			stats.PropertyBytes += uint64(len(column))
		}
	}
	for _, adjacency := range graph.edges {
		stats.AdjacencyBytes += uint64(len(adjacency.offsets)+len(adjacency.targets)+len(adjacency.properties)) * 4
	}
	stats.StorageBytes = stats.PropertyBytes + stats.AdjacencyBytes + uint64(stats.StringBytes) +
		uint64(stats.Strings+1)*4 + uint64(len(graph.starts))*4
	return stats
}

// Close is idempotent. It unmaps borrowed data; callers must coordinate readers.
func (graph *Graph) Close() error {
	if graph.closed {
		return nil
	}
	if graph.mapped != nil {
		if err := unmapFile(graph.mapped); err != nil {
			return err
		}
	}
	*graph = Graph{closed: true}
	return nil
}

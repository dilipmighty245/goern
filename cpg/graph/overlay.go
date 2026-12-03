package graph

import (
	"context"
	"fmt"
	"math"
	"sort"

	"goern/cpg/intern"
	"goern/cpg/schema"
)

// OverlayBuilder builds replacement relations and copy-on-write string/byte
// columns over an exclusively owned snapshot. Commit consumes the input Graph
// and transfers its mapping to the result. No readers/cursors/strings may be
// retained across Commit; Abort leaves the input unchanged. Node IDs are stable.
// This API adds no nodes and never mutates the input's mapped arrays. Intern
// lazily copies the string arena when new strings are needed.
type OverlayBuilder struct {
	base        *Graph
	parts       [schema.NodeKindCount]columns
	edges       [schema.EdgeKindCount]edgeBuffer
	replace     [schema.EdgeKindCount]bool
	strings     [schema.NodeKindCount][schema.StringPropertyCount]bool
	bytes       [schema.NodeKindCount][schema.BytePropertyCount]bool
	closed      bool
	pool        *intern.Builder
	stringCount uint32
}

func NewOverlay(base *Graph, kinds ...schema.EdgeKind) (*OverlayBuilder, error) {
	if base == nil || base.closed {
		return nil, ErrClosed
	}
	overlay := &OverlayBuilder{base: base, parts: base.parts, stringCount: base.strings.Len()}
	for _, kind := range kinds {
		if !kind.Valid() {
			return nil, ErrKind
		}
		overlay.replace[kind] = true
	}
	return overlay, nil
}

func (overlay *OverlayBuilder) AddEdge(kind schema.EdgeKind, source, target schema.NodeID,
	property schema.StringID) error {
	if overlay.closed || overlay.base.closed {
		return ErrClosed
	}
	if !kind.Valid() || !overlay.replace[kind] {
		return fmt.Errorf("graph: overlay relation was not declared for replacement")
	}
	if source == 0 || target == 0 || uint32(source) > overlay.base.nodeCount || uint32(target) > overlay.base.nodeCount {
		return ErrNode
	}
	if uint32(property) >= overlay.stringCount {
		return ErrProperty
	}
	buffer := &overlay.edges[kind]
	if uint64(len(buffer.values)) >= math.MaxUint32 {
		return ErrLimit
	}
	if property != 0 && buffer.properties == nil {
		buffer.properties = make([]schema.StringID, len(buffer.values), max(len(buffer.values)+1, cap(buffer.values)))
	}
	buffer.values = append(buffer.values, stagedEdge{uint32(source), uint32(target)})
	if buffer.properties != nil {
		buffer.properties = append(buffer.properties, property)
	}
	return nil
}

func (overlay *OverlayBuilder) SetStringID(id schema.NodeID, property schema.StringProperty,
	value schema.StringID) error {
	if overlay.closed || overlay.base.closed {
		return ErrClosed
	}
	kind := overlay.base.NodeKind(id)
	if !kind.Valid() {
		return ErrNode
	}
	if !property.Valid() || uint32(value) >= overlay.stringCount {
		return ErrProperty
	}
	if !overlay.strings[kind][property] {
		first, end := overlay.base.NodeRange(kind)
		column := make([]schema.StringID, end-first)
		copy(column, overlay.parts[kind].strings[property])
		overlay.parts[kind].strings[property] = column
		overlay.strings[kind][property] = true
	}
	overlay.parts[kind].strings[property][uint32(id)-overlay.base.starts[kind]] = value
	return nil
}

func (overlay *OverlayBuilder) SetByte(id schema.NodeID, property schema.ByteProperty, value uint8) error {
	if overlay.closed || overlay.base.closed {
		return ErrClosed
	}
	kind := overlay.base.NodeKind(id)
	if !kind.Valid() {
		return ErrNode
	}
	if !property.Valid() || ((property == schema.IsExternal || property == schema.IsVariadic) && value > 1) ||
		(property == schema.EvaluationStrategy && value > schema.BySharing) ||
		(property == schema.DispatchType && value > schema.InlinedDispatch) {
		return ErrProperty
	}
	if !overlay.bytes[kind][property] {
		first, end := overlay.base.NodeRange(kind)
		column := make([]uint8, end-first)
		copy(column, overlay.parts[kind].bytes[property])
		overlay.parts[kind].bytes[property] = column
		overlay.bytes[kind][property] = true
	}
	overlay.parts[kind].bytes[property][uint32(id)-overlay.base.starts[kind]] = value
	return nil
}

func (overlay *OverlayBuilder) Abort() {
	overlay.closed = true
	overlay.edges = [schema.EdgeKindCount]edgeBuffer{}
	overlay.parts = [schema.NodeKindCount]columns{}
	overlay.base, overlay.pool = nil, nil
}

// Intern preserves old StringIDs. The first invocation copies the base arena
// once; callers must account for this transient memory when enriching a graph.
func (overlay *OverlayBuilder) Intern(value string) (schema.StringID, error) {
	if overlay.closed || overlay.base.closed {
		return 0, ErrClosed
	}
	if overlay.pool == nil {
		overlay.pool = intern.New(overlay.base.strings.Len(), overlay.base.strings.ByteLen())
		for id := schema.StringID(1); uint32(id) < overlay.base.strings.Len(); id++ {
			actual, err := overlay.pool.Intern(overlay.base.strings.At(id))
			if err != nil {
				return 0, err
			}
			if actual != id {
				return 0, fmt.Errorf("graph: noncanonical string arena")
			}
		}
	}
	id, err := overlay.pool.Intern(value)
	if uint32(id) >= overlay.stringCount {
		overlay.stringCount = uint32(id) + 1
	}
	return id, err
}

func (overlay *OverlayBuilder) Commit(ctx context.Context) (*Graph, error) {
	if overlay.closed || overlay.base.closed {
		return nil, ErrClosed
	}
	base := overlay.base
	result := &Graph{starts: base.starts, parts: overlay.parts, strings: base.strings,
		nodeCount: base.nodeCount, edges: base.edges}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !overlay.replace[kind] {
			continue
		}
		buffer := &overlay.edges[kind]
		sort.Sort(buffer)
		if len(buffer.values) == 0 {
			result.edges[kind] = csr{}
			continue
		}
		adjacency := csr{offsets: make([]uint32, int(base.nodeCount)+1),
			targets: make([]schema.NodeID, 0, len(buffer.values))}
		if len(buffer.properties) > 0 {
			adjacency.properties = make([]schema.StringID, 0, len(buffer.values))
		}
		var previous stagedEdge
		var previousProperty schema.StringID
		for i, edge := range buffer.values {
			if i&4095 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			var property schema.StringID
			if len(buffer.properties) > 0 {
				property = buffer.properties[i]
			}
			if i > 0 && edge == previous && property == previousProperty {
				continue
			}
			adjacency.offsets[edge.source]++
			adjacency.targets = append(adjacency.targets, schema.NodeID(edge.target))
			if len(buffer.properties) > 0 {
				adjacency.properties = append(adjacency.properties, property)
			}
			previous, previousProperty = edge, property
		}
		for i := 1; i < len(adjacency.offsets); i++ {
			adjacency.offsets[i] += adjacency.offsets[i-1]
		}
		result.edges[kind] = adjacency
	}
	var total uint64
	for _, edges := range result.edges {
		total += uint64(len(edges.targets))
	}
	if total > math.MaxUint32 {
		return nil, ErrLimit
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if overlay.pool != nil {
		var err error
		result.strings, err = overlay.pool.Freeze()
		if err != nil {
			return nil, err
		}
	}
	result.edgeCount, result.mapped = uint32(total), base.mapped
	*base = Graph{closed: true}
	overlay.closed = true
	overlay.base = nil
	overlay.pool = nil
	overlay.parts = [schema.NodeKindCount]columns{}
	overlay.edges = [schema.EdgeKindCount]edgeBuffer{}
	return result, nil
}

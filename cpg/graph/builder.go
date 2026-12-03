package graph

import (
	"errors"
	"math"
	"slices"
	"sort"

	"goern/cpg/intern"
	"goern/cpg/schema"
)

var (
	ErrFrozen   = errors.New("graph: builder has been frozen")
	ErrNode     = errors.New("graph: invalid node handle")
	ErrKind     = errors.New("graph: invalid kind")
	ErrProperty = errors.New("graph: invalid property")
	ErrLimit    = errors.New("graph: uint32 node or edge limit exceeded")
	ErrClosed   = errors.New("graph: graph is closed")
)

// Handle identifies a node during ingestion. Handles are not persistent NodeIDs.
type Handle uint32

// Options are capacity hints, not limits. ReserveNodes additionally reserves
// per-kind property capacity, avoiding growth when file sizes are known.
type Options struct {
	NodeCapacity uint32
	EdgeCapacity [schema.EdgeKindCount]uint32
	Strings      uint32
	StringBytes  uint32
}

type columns struct {
	strings [schema.StringPropertyCount][]schema.StringID
	uints   [schema.UintPropertyCount][]uint32
	ints    [schema.IntPropertyCount][]int32
	bytes   [schema.BytePropertyCount][]uint8
}

type partition struct {
	columns
	count   uint32
	reserve uint32
}

type stagedEdge struct {
	source uint32
	target uint32
}

type edgeBuffer struct {
	values     []stagedEdge
	properties []schema.StringID
}

func (buffer *edgeBuffer) Len() int { return len(buffer.values) }

func (buffer *edgeBuffer) Less(left, right int) bool {
	first, second := buffer.values[left], buffer.values[right]
	if first.source != second.source {
		return first.source < second.source
	}
	if first.target != second.target {
		return first.target < second.target
	}
	return len(buffer.properties) > 0 && buffer.properties[left] < buffer.properties[right]
}

func (buffer *edgeBuffer) Swap(left, right int) {
	buffer.values[left], buffer.values[right] = buffer.values[right], buffer.values[left]
	if len(buffer.properties) > 0 {
		buffer.properties[left], buffer.properties[right] = buffer.properties[right], buffer.properties[left]
	}
}

// Builder is single-writer. Parallel frontends must merge staging buffers in a
// deterministic order. Freeze consumes it and transfers column ownership.
type Builder struct {
	parts     [schema.NodeKindCount]partition
	edges     [schema.EdgeKindCount]edgeBuffer
	kinds     []schema.NodeKind
	locals    []schema.NodeID
	strings   *intern.Builder
	edgeCount uint32
	frozen    bool
}

func NewBuilder(options Options) *Builder {
	builder := &Builder{
		kinds:   make([]schema.NodeKind, 0, int(options.NodeCapacity)),
		locals:  make([]schema.NodeID, 0, int(options.NodeCapacity)),
		strings: intern.New(options.Strings, options.StringBytes),
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		if options.EdgeCapacity[kind] > 0 {
			builder.edges[kind].values = make([]stagedEdge, 0, int(options.EdgeCapacity[kind]))
		}
	}
	return builder
}

func (builder *Builder) ReserveNodes(kind schema.NodeKind, count uint32) error {
	if builder.frozen {
		return ErrFrozen
	}
	if !kind.Valid() {
		return ErrKind
	}
	builder.parts[kind].reserve = max(builder.parts[kind].reserve, count)
	return nil
}

func (builder *Builder) AddNode(kind schema.NodeKind) (Handle, error) {
	if builder.frozen {
		return 0, ErrFrozen
	}
	if !kind.Valid() {
		return 0, ErrKind
	}
	if uint64(len(builder.locals)) >= math.MaxUint32-1 {
		return 0, ErrLimit
	}
	builder.kinds = append(builder.kinds, kind)
	builder.locals = append(builder.locals, schema.NodeID(builder.parts[kind].count))
	builder.parts[kind].count++
	return Handle(len(builder.locals)), nil
}

func (builder *Builder) locate(handle Handle) (*partition, uint32, error) {
	if builder.frozen {
		return nil, 0, ErrFrozen
	}
	if handle == 0 || uint64(handle) > uint64(len(builder.locals)) {
		return nil, 0, ErrNode
	}
	return &builder.parts[builder.kinds[handle-1]], uint32(builder.locals[handle-1]), nil
}

func setColumn[Element comparable](column *[]Element, local, reserve uint32, value Element) {
	var zero Element
	if *column == nil && value == zero {
		return
	}
	length := int(local) + 1
	if *column == nil {
		*column = make([]Element, length, max(length, int(reserve)))
	} else if len(*column) < length {
		*column = slices.Grow(*column, length-len(*column))[:length]
	}
	(*column)[local] = value
}

func (builder *Builder) SetString(handle Handle, property schema.StringProperty, value string) error {
	part, local, err := builder.locate(handle)
	if err != nil {
		return err
	}
	if !property.Valid() {
		return ErrProperty
	}
	id, err := builder.strings.Intern(value)
	if err != nil {
		return err
	}
	setColumn(&part.strings[property], local, part.reserve, id)
	return nil
}

func (builder *Builder) SetUint(handle Handle, property schema.UintProperty, value uint32) error {
	part, local, err := builder.locate(handle)
	if err != nil {
		return err
	}
	if !property.Valid() {
		return ErrProperty
	}
	setColumn(&part.uints[property], local, part.reserve, value)
	return nil
}

func (builder *Builder) SetInt(handle Handle, property schema.IntProperty, value int32) error {
	part, local, err := builder.locate(handle)
	if err != nil {
		return err
	}
	if !property.Valid() {
		return ErrProperty
	}
	setColumn(&part.ints[property], local, part.reserve, value)
	return nil
}

func (builder *Builder) SetByte(handle Handle, property schema.ByteProperty, value uint8) error {
	part, local, err := builder.locate(handle)
	if err != nil {
		return err
	}
	if !property.Valid() ||
		((property == schema.IsExternal || property == schema.IsVariadic) && value > 1) ||
		(property == schema.EvaluationStrategy && value > schema.BySharing) ||
		(property == schema.DispatchType && value > schema.InlinedDispatch) {
		return ErrProperty
	}
	setColumn(&part.bytes[property], local, part.reserve, value)
	return nil
}

func (builder *Builder) AddEdge(kind schema.EdgeKind, source, target Handle) error {
	return builder.AddEdgeWithProperty(kind, source, target, "")
}

// AddEdgeWithProperty stores the VARIABLE label for REACHING_DEF edges (or a
// caller-defined string attribute for other edge kinds). Parallel edges survive.
func (builder *Builder) AddEdgeWithProperty(kind schema.EdgeKind, source, target Handle, value string) error {
	if builder.frozen {
		return ErrFrozen
	}
	if !kind.Valid() {
		return ErrKind
	}
	if source == 0 || target == 0 || uint64(source) > uint64(len(builder.locals)) ||
		uint64(target) > uint64(len(builder.locals)) {
		return ErrNode
	}
	if builder.edgeCount == math.MaxUint32 {
		return ErrLimit
	}
	property, err := builder.strings.Intern(value)
	if err != nil {
		return err
	}
	buffer := &builder.edges[kind]
	if property != 0 && buffer.properties == nil {
		buffer.properties = make([]schema.StringID, len(buffer.values), max(cap(buffer.values), len(buffer.values)+1))
	}
	buffer.values = append(buffer.values, stagedEdge{uint32(source), uint32(target)})
	if buffer.properties != nil {
		buffer.properties = append(buffer.properties, property)
	}
	builder.edgeCount++
	return nil
}

// IDMap translates ingestion handles to persistent, kind-partitioned IDs.
// Discard it after resolving application roots to release four bytes per node.
type IDMap struct{ ids []schema.NodeID }

func (mapping IDMap) Resolve(handle Handle) schema.NodeID {
	if handle == 0 || uint64(handle) > uint64(len(mapping.ids)) {
		return 0
	}
	return mapping.ids[handle-1]
}

func finishColumn[Element any](column []Element, count uint32) []Element {
	if column == nil {
		return nil
	}
	return slices.Grow(column, int(count)-len(column))[:count]
}

// Freeze assigns IDs in NodeKind order, preserving ingestion order within each
// kind. It sorts edges by (source, target, property) in place, then builds CSR.
// No mutable builder buffers alias the returned graph through a public API.
func (builder *Builder) Freeze() (*Graph, IDMap, error) {
	if builder.frozen {
		return nil, IDMap{}, ErrFrozen
	}
	strings, err := builder.strings.Freeze()
	if err != nil {
		return nil, IDMap{}, err
	}
	result := &Graph{strings: strings, nodeCount: uint32(len(builder.locals)), edgeCount: builder.edgeCount}
	result.starts[0] = 1
	next := uint32(1)
	for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
		part := &builder.parts[kind]
		result.starts[kind] = next
		next += part.count
		for property := schema.StringProperty(1); property < schema.StringPropertyCount; property++ {
			part.strings[property] = finishColumn(part.strings[property], part.count)
		}
		for property := schema.UintProperty(1); property < schema.UintPropertyCount; property++ {
			part.uints[property] = finishColumn(part.uints[property], part.count)
		}
		for property := schema.IntProperty(1); property < schema.IntPropertyCount; property++ {
			part.ints[property] = finishColumn(part.ints[property], part.count)
		}
		for property := schema.ByteProperty(1); property < schema.BytePropertyCount; property++ {
			part.bytes[property] = finishColumn(part.bytes[property], part.count)
		}
		result.parts[kind] = part.columns
	}
	result.starts[schema.NodeKindCount] = next
	for i := range builder.locals {
		builder.locals[i] += schema.NodeID(result.starts[builder.kinds[i]])
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		buffer := &builder.edges[kind]
		if len(buffer.values) == 0 {
			continue
		}
		for i := range buffer.values {
			buffer.values[i].source = uint32(builder.locals[buffer.values[i].source-1])
			buffer.values[i].target = uint32(builder.locals[buffer.values[i].target-1])
		}
		sort.Sort(buffer)
		adjacency := csr{offsets: make([]uint32, int(result.nodeCount)+1),
			targets: make([]schema.NodeID, len(buffer.values)), properties: buffer.properties}
		for i, edge := range buffer.values {
			adjacency.offsets[edge.source]++
			adjacency.targets[i] = schema.NodeID(edge.target)
		}
		for i := 1; i < len(adjacency.offsets); i++ {
			adjacency.offsets[i] += adjacency.offsets[i-1]
		}
		result.edges[kind] = adjacency
		builder.edges[kind] = edgeBuffer{}
	}
	mapping := IDMap{ids: builder.locals}
	*builder = Builder{frozen: true}
	return result, mapping, nil
}

package frontend

import (
	"context"
	"errors"
	"fmt"
	"math"

	"goern/cpg/graph"
	"goern/cpg/intern"
	"goern/cpg/schema"
)

type stringWrite struct {
	node     graph.Handle
	property schema.StringProperty
	value    schema.StringID
}

type scalarWrite[Property ~uint8, Value ~uint32 | ~int32 | ~uint8] struct {
	node     graph.Handle
	property Property
	value    Value
}

type edgeWrite struct {
	source, target graph.Handle
	kind           schema.EdgeKind
	value          schema.StringID
}

// DiffGraph records owned typed writes without exposing graph storage. Charge
// is a conservative allocation allowance, not a measurement of native heap/RSS.
// It includes growth/headroom and charges repeated string writes conservatively.
type DiffGraph struct {
	nodes   []schema.NodeKind
	strings []stringWrite
	uints   []scalarWrite[schema.UintProperty, uint32]
	ints    []scalarWrite[schema.IntProperty, int32]
	bytes   []scalarWrite[schema.ByteProperty, uint8]
	edges   []edgeWrite
	pool    *intern.Builder
	charge  int64
	maximum int64
}

// ErrAllowanceExceeded is wrapped by the error a DiffGraph returns when a file stages
// more than its allowance. The pipeline answers it by lowering the file again with
// whatever staging budget the other files leave free.
var ErrAllowanceExceeded = errors.New("frontend: file staging allowance exceeded")

func (diff *DiffGraph) reset(maximum int64) {
	if diff.charge > 1<<20 {
		*diff = DiffGraph{}
	}
	diff.nodes, diff.strings, diff.uints = diff.nodes[:0], diff.strings[:0], diff.uints[:0]
	diff.ints, diff.bytes, diff.edges = diff.ints[:0], diff.bytes[:0], diff.edges[:0]
	diff.pool = intern.New(0, 0)
	diff.charge, diff.maximum = 0, maximum
}

func (diff *DiffGraph) reserve(bytes int64) error {
	if bytes < 0 || bytes > diff.maximum-diff.charge {
		return fmt.Errorf("%w (%d bytes)", ErrAllowanceExceeded, diff.maximum)
	}
	diff.charge += bytes
	return nil
}

func (diff *DiffGraph) node(handle graph.Handle) bool {
	return handle > 0 && uint64(handle) <= uint64(len(diff.nodes))
}

func (diff *DiffGraph) AddNode(kind schema.NodeKind) (graph.Handle, error) {
	if !kind.Valid() {
		return 0, graph.ErrKind
	}
	if uint64(len(diff.nodes)) >= math.MaxUint32-1 {
		return 0, graph.ErrLimit
	}
	if err := diff.reserve(16); err != nil {
		return 0, err
	}
	diff.nodes = append(diff.nodes, kind)
	return graph.Handle(len(diff.nodes)), nil
}

func (diff *DiffGraph) SetString(node graph.Handle, property schema.StringProperty, value string) error {
	if !diff.node(node) {
		return graph.ErrNode
	}
	if !property.Valid() {
		return graph.ErrProperty
	}
	if err := diff.reserve(64 + 2*int64(len(value))); err != nil {
		return err
	}
	id, err := diff.pool.Intern(value)
	if err == nil {
		diff.strings = append(diff.strings, stringWrite{node, property, id})
	}
	return err
}

func recordScalar[Property ~uint8, Value ~uint32 | ~int32 | ~uint8](diff *DiffGraph,
	column *[]scalarWrite[Property, Value], node graph.Handle, property Property, value Value) error {
	if !diff.node(node) {
		return graph.ErrNode
	}
	if err := diff.reserve(32); err != nil {
		return err
	}
	*column = append(*column, scalarWrite[Property, Value]{node, property, value})
	return nil
}

func (diff *DiffGraph) SetUint(node graph.Handle, property schema.UintProperty, value uint32) error {
	if !property.Valid() {
		return graph.ErrProperty
	}
	return recordScalar(diff, &diff.uints, node, property, value)
}

func (diff *DiffGraph) SetInt(node graph.Handle, property schema.IntProperty, value int32) error {
	if !property.Valid() {
		return graph.ErrProperty
	}
	return recordScalar(diff, &diff.ints, node, property, value)
}

func (diff *DiffGraph) SetByte(node graph.Handle, property schema.ByteProperty, value uint8) error {
	if !property.Valid() || ((property == schema.IsExternal || property == schema.IsVariadic) && value > 1) ||
		(property == schema.EvaluationStrategy && value > schema.BySharing) ||
		(property == schema.DispatchType && value > schema.InlinedDispatch) {
		return graph.ErrProperty
	}
	return recordScalar(diff, &diff.bytes, node, property, value)
}

func (diff *DiffGraph) AddEdge(kind schema.EdgeKind, source, target graph.Handle) error {
	return diff.AddEdgeWithProperty(kind, source, target, "")
}

func (diff *DiffGraph) AddEdgeWithProperty(kind schema.EdgeKind, source, target graph.Handle, value string) error {
	if !kind.Valid() {
		return graph.ErrKind
	}
	if !diff.node(source) || !diff.node(target) {
		return graph.ErrNode
	}
	if err := diff.reserve(96 + 2*int64(len(value))); err != nil {
		return err
	}
	id, err := diff.pool.Intern(value)
	if err == nil {
		diff.edges = append(diff.edges, edgeWrite{source, target, kind, id})
	}
	return err
}

func (diff *DiffGraph) merge(ctx context.Context, output *graph.Builder) error {
	strings, err := diff.pool.Freeze()
	if err != nil {
		return err
	}
	handles := make([]graph.Handle, len(diff.nodes)+1)
	for i, kind := range diff.nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		handles[i+1], err = output.AddNode(kind)
		if err != nil {
			return err
		}
	}
	for _, write := range diff.strings {
		if err := output.SetString(handles[write.node], write.property, strings.At(write.value)); err != nil {
			return err
		}
	}
	for _, write := range diff.uints {
		if err := output.SetUint(handles[write.node], write.property, write.value); err != nil {
			return err
		}
	}
	for _, write := range diff.ints {
		if err := output.SetInt(handles[write.node], write.property, write.value); err != nil {
			return err
		}
	}
	for _, write := range diff.bytes {
		if err := output.SetByte(handles[write.node], write.property, write.value); err != nil {
			return err
		}
	}
	for _, write := range diff.edges {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := output.AddEdgeWithProperty(write.kind, handles[write.source], handles[write.target],
			strings.At(write.value)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

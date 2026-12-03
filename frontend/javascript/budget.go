//go:build cgo

package javascript

import (
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
)

// budget keeps the staging charge of a file, with the formula of the shared pipeline's
// DiffGraph (16 bytes per node, 64 plus twice the length per string, 32 per scalar,
// 96 per edge), against the allowance the pipeline reserves for the file: 768 bytes per
// source byte and 64 KiB, at least 1 MiB. jssrc2cpg's shapes are verbose (a call has a
// receiver and a base, an array literal pushes every element, every node has three
// edges), and a dense file such as a table of calls with array literals needs more than
// that. The pipeline fails the whole run when a file exceeds its allowance, so the
// creator keeps what comes after the soft limit coarsely, as UNKNOWN nodes, and stops
// writing at the hard limit.
type budget struct {
	frontend.Builder
	charge, soft, hard int64
}

// allowancePerByte is the pipeline's reservation per source byte; tests that measure the
// unbounded shapes raise it.
var allowancePerByte int64 = 768

func newBudget(output frontend.Builder, size int64) *budget {
	allowance := max(1<<20, size*allowancePerByte+65536)
	return &budget{Builder: output, soft: allowance * 88 / 100, hard: allowance * 97 / 100}
}

func (budget *budget) low() bool   { return budget.charge > budget.soft }
func (budget *budget) spent() bool { return budget.charge > budget.hard }

func (budget *budget) AddNode(kind schema.NodeKind) (graph.Handle, error) {
	budget.charge += 16
	return budget.Builder.AddNode(kind)
}

func (budget *budget) SetString(node graph.Handle, key schema.StringProperty, value string) error {
	budget.charge += 64 + 2*int64(len(value))
	return budget.Builder.SetString(node, key, value)
}

func (budget *budget) SetUint(node graph.Handle, key schema.UintProperty, value uint32) error {
	budget.charge += 32
	return budget.Builder.SetUint(node, key, value)
}

func (budget *budget) SetInt(node graph.Handle, key schema.IntProperty, value int32) error {
	budget.charge += 32
	return budget.Builder.SetInt(node, key, value)
}

func (budget *budget) SetByte(node graph.Handle, key schema.ByteProperty, value uint8) error {
	budget.charge += 32
	return budget.Builder.SetByte(node, key, value)
}

func (budget *budget) AddEdge(kind schema.EdgeKind, source, target graph.Handle) error {
	budget.charge += 96
	return budget.Builder.AddEdge(kind, source, target)
}

func (budget *budget) AddEdgeWithProperty(kind schema.EdgeKind, source, target graph.Handle, value string) error {
	budget.charge += 96 + 2*int64(len(value))
	return budget.Builder.AddEdgeWithProperty(kind, source, target, value)
}

// Package frontend provides deterministic, bounded source ingestion shared by
// language-specific AST creators. Parsers own file-local resources; only typed,
// owned staging buffers cross the ordered merge boundary.
package frontend

import (
	"context"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

const (
	DefaultMaxFileBytes int64 = 16 << 20
	DefaultStagingBytes int64 = 128 << 20
)

// Builder is the write-only lowering contract. Both file-local DiffGraph and
// the global graph builder implement it. No parser-owned values may be retained.
type Builder interface {
	AddNode(schema.NodeKind) (graph.Handle, error)
	SetString(graph.Handle, schema.StringProperty, string) error
	SetUint(graph.Handle, schema.UintProperty, uint32) error
	SetInt(graph.Handle, schema.IntProperty, int32) error
	SetByte(graph.Handle, schema.ByteProperty, uint8) error
	AddEdge(schema.EdgeKind, graph.Handle, graph.Handle) error
	AddEdgeWithProperty(schema.EdgeKind, graph.Handle, graph.Handle, string) error
}

// AstCreator must be safe for concurrent independent Lower calls and release
// every per-file parser/tree/cursor before returning. source expires on return.
type AstCreator interface {
	Lower(ctx context.Context, filename string, source []byte, output Builder) error
}

type Frontend struct {
	Language   string
	Extensions []string
	Creator    AstCreator
	// StagingPerByte is the staging allowance reserved per source byte; zero means
	// DefaultStagingPerByte. Languages whose lowering is verbose ask for more.
	StagingPerByte int64
}

// DefaultStagingPerByte is the staging allowance per source byte of a file.
const DefaultStagingPerByte int64 = 256

type Options struct {
	IncludeTests bool
	// ExcludeTests skips test sources: for Java every file below a src/test directory. Languages
	// without a rule for it reject the option instead of ignoring it.
	ExcludeTests    bool
	MaxFileBytes    int64
	Workers         int
	MaxStagingBytes int64
	MaxInFlight     int
}

type Report struct {
	Language          string   `json:"language"`
	Files             []string `json:"files"`
	Bytes             int64    `json:"source_bytes"`
	Workers           int      `json:"workers"`
	PeakReservedBytes int64    `json:"peak_reserved_bytes"`
}

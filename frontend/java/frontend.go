// Package java lowers Java source through the shared deterministic ingestion
// pipeline, following the shape of Joern's javasrc2cpg: a NAMESPACE_BLOCK per
// package, TYPE_DECLs with MEMBERs and METHODs, <operator> calls, control
// structures and the javasrc2cpg lowering of enhanced for, object creation and
// lambdas. Tree-sitter parses with error recovery: a region that does not parse
// becomes an UNKNOWN node of parser type ERROR (or MISSING).
//
// There is no symbol solver. Joern resolves types with JavaParser's symbol
// solver; here a type name is resolved only through the file's own imports,
// its own type declarations, the package and java.lang, and anything else keeps
// its declared text. Method calls are resolved only to methods declared in the
// same file, by name and arity. See the package notes in types.go.
package java

import (
	"context"
	"errors"

	"goern/cpg/graph"
	"goern/frontend"
)

var ErrUnavailable = errors.New("Java parsing requires a CGo-enabled Goern build")

type Options = frontend.Options
type Report = frontend.Report

// Parse lowers the Java files below input (or the one file) into a base graph.
func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	if !Available() {
		return nil, Report{}, ErrUnavailable
	}
	return frontend.Parse(ctx, input, options, frontend.Frontend{
		Language: "JAVASRC", Extensions: []string{".java"}, Creator: astCreator{},
	})
}

type astCreator struct{}

func (astCreator) Lower(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	return lowerFile(ctx, filename, source, output)
}

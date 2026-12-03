// Package javascript lowers JavaScript sources through the shared deterministic
// ingestion pipeline, following the shape of Joern's jssrc2cpg: every file is the
// method ":program", functions and arrow functions are METHODs with a METHOD_REF
// where they are used as values, classes are TYPE_DECLs with an "<init>"
// constructor, and operators are "<operator>.*" calls. The grammar and the runtime
// are embedded at build time with CGo. TypeScript (.ts, .tsx, .mts, .cts) goes through the same lowering, as it does in jssrc2cpg. See Parse for
// the extensions read, and the package tests for the shapes.
package javascript

import (
	"context"
	"errors"

	"goern/cpg/graph"
	"goern/frontend"
)

var ErrUnavailable = errors.New("JavaScript parsing requires a CGo-enabled Goern build")

type Options = frontend.Options
type Report = frontend.Report

// Language is the metadata language of the graphs this package writes, as in Joern.
const Language = "JSSRC"

// Extensions are the file extensions Parse reads.
var Extensions = []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts"}

// Parse lowers the JavaScript and TypeScript files below input (or the one file) into a base graph.
func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	if !Available() {
		return nil, Report{}, ErrUnavailable
	}
	return frontend.Parse(ctx, input, options, frontend.Frontend{
		Language: Language, Extensions: Extensions, Creator: astCreator{}, StagingPerByte: allowancePerByte,
	})
}

type astCreator struct{}

func (astCreator) Lower(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	return lowerFile(ctx, filename, source, output)
}

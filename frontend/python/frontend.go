// Package python lowers Python CSTs through the shared deterministic ingestion
// pipeline. The Python grammar/runtime are embedded at build time with CGo.
package python

import (
	"context"
	"errors"

	"goern/cpg/graph"
	"goern/frontend"
)

var ErrUnavailable = errors.New("Python parsing requires a CGo-enabled Goern build")

type Options = frontend.Options
type Report = frontend.Report

func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	if !Available() {
		return nil, Report{}, ErrUnavailable
	}
	return frontend.Parse(ctx, input, options, frontend.Frontend{
		Language: "PYTHONSRC", Extensions: []string{".py", ".pyi"}, Creator: astCreator{},
	})
}

type astCreator struct{}

func (astCreator) Lower(ctx context.Context, filename string, source []byte, output frontend.Builder) error {
	return lowerFile(ctx, filename, source, output)
}

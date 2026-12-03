// Package golang lowers Go syntax without invoking a compiler or executing the
// input. The shared ingestion pipeline owns deterministic parallel staging.
package golang

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"

	"goern/cpg/graph"
	"goern/frontend"
)

const DefaultMaxFileBytes = frontend.DefaultMaxFileBytes

type Options = frontend.Options
type Report = frontend.Report

func Parse(ctx context.Context, input string, options Options) (*graph.Graph, Report, error) {
	return frontend.Parse(ctx, input, options, frontend.Frontend{
		Language: "GOLANG", Extensions: []string{".go"}, Creator: astCreator{},
	})
}

type astCreator struct{}

func (astCreator) Lower(ctx context.Context, filename string, data []byte, output frontend.Builder) error {
	positions := token.NewFileSet()
	parsed, err := parser.ParseFile(positions, filename, data, parser.AllErrors|parser.SkipObjectResolution)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	return newCreator(ctx, output, positions, filename, data).lower(parsed)
}

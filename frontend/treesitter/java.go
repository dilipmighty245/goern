//go:build cgo

package treesitter

import (
	"context"

	ts "github.com/tree-sitter/go-tree-sitter"
	java "github.com/tree-sitter/tree-sitter-java/bindings/go"
)

// WithJava parses Java with the embedded Java grammar. Like WithC it recovers
// from syntax errors instead of failing the file: the tree keeps ERROR and MISSING
// nodes around the regions that did not parse, and the caller lowers them as
// unknown constructs.
func WithJava(ctx context.Context, source []byte, lower func(*ts.Node) error) error {
	return with(ctx, source, "Java", java.Language(), false, lower)
}

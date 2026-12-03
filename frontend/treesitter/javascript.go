//go:build cgo

package treesitter

import (
	"context"

	ts "github.com/tree-sitter/go-tree-sitter"
	javascript "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
)

// WithJavaScript parses JavaScript (including JSX) with the embedded grammar. Like
// WithC it recovers from syntax errors: the tree keeps ERROR nodes around the
// regions that did not parse, and the caller lowers them as unknown constructs.
func WithJavaScript(ctx context.Context, source []byte, lower func(*ts.Node) error) error {
	return with(ctx, source, "JavaScript", javascript.Language(), false, lower)
}

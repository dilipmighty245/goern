//go:build cgo

package treesitter

import (
	"context"

	ts "github.com/tree-sitter/go-tree-sitter"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// WithTypeScript parses TypeScript with the embedded grammar, with the error
// recovery of WithJavaScript. The TSX flavor also reads JSX.
func WithTypeScript(ctx context.Context, source []byte, tsx bool, lower func(*ts.Node) error) error {
	if tsx {
		return with(ctx, source, "TSX", typescript.LanguageTSX(), false, lower)
	}
	return with(ctx, source, "TypeScript", typescript.LanguageTypescript(), false, lower)
}

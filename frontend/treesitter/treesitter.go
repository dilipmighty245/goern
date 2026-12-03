//go:build cgo

// Package treesitter owns native parser lifetimes. A tree is borrowed only for
// one callback; callers must copy all values into owned staging before returning.
package treesitter

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	ts "github.com/tree-sitter/go-tree-sitter"
	c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	cpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	grammar "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

var activeParsers atomic.Int64
var activeTrees atomic.Int64

// ActiveResources reports resources owned by this adapter, for lifecycle tests.
// It does not estimate the native allocator's retained pages or process RSS.
func ActiveResources() (parsers, trees int64) { return activeParsers.Load(), activeTrees.Load() }

func WithPython(ctx context.Context, source []byte, lower func(*ts.Node) error) error {
	return with(ctx, source, "Python", grammar.Language(), true, lower)
}

// WithC parses C (and the C subset of headers) with the embedded C grammar. C is
// rarely parsable without a preprocessor, so a syntax error does not fail the
// file: the tree keeps ERROR nodes around the regions that did not parse, and the
// caller lowers them as unknown constructs.
func WithC(ctx context.Context, source []byte, lower func(*ts.Node) error) error {
	return with(ctx, source, "C", c.Language(), false, lower)
}

// WithCpp parses C++ with the embedded C++ grammar, with the same error recovery
// as WithC.
func WithCpp(ctx context.Context, source []byte, lower func(*ts.Node) error) error {
	return with(ctx, source, "C++", cpp.Language(), false, lower)
}

func with(ctx context.Context, source []byte, name string, language unsafe.Pointer, strict bool, lower func(*ts.Node) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parser := ts.NewParser()
	activeParsers.Add(1)
	defer func() { parser.Close(); activeParsers.Add(-1) }()
	if err := parser.SetLanguage(ts.NewLanguage(language)); err != nil {
		return err
	}
	budget := 30 * time.Second
	if deadline, exists := ctx.Deadline(); exists {
		budget = min(budget, time.Until(deadline))
	}
	if budget <= 0 {
		return context.DeadlineExceeded
	}
	parser.SetTimeoutMicros(uint64(max(1, budget.Microseconds())))
	// The native parser keeps this scalar pointer until it is detached. Pin it
	// explicitly, and join the cancellation watcher before unpinning or closing.
	var flag uintptr
	var pin runtime.Pinner
	pin.Pin(&flag)
	parser.SetCancellationFlag(&flag)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			atomic.StoreUintptr(&flag, 1)
		case <-stop:
		}
	}()
	defer func() { close(stop); <-stopped; parser.SetCancellationFlag(nil); pin.Unpin() }()
	// v0.25.0 retains a Go handle with non-nil ParseOptions. Nil options and
	// bounded read chunks avoid that path. The explicitly installed flag avoids
	// ParseCtx's unset-pointer path. The C timeout also bounds parser-only work.
	tree := parser.ParseWithOptions(func(offset int, _ ts.Point) []byte {
		if ctx.Err() != nil || offset >= len(source) {
			return nil
		}
		return source[offset:min(len(source), offset+16384)]
	}, nil, nil)
	if tree != nil {
		activeTrees.Add(1)
		defer func() { tree.Close(); activeTrees.Add(-1) }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if tree == nil {
		return fmt.Errorf("Tree-sitter parsing exceeded its time budget")
	}
	root := tree.RootNode()
	if strict && root.HasError() {
		return fmt.Errorf("%s syntax error near %s", name, firstError(root))
	}
	return lower(root)
}

func firstError(node *ts.Node) string {
	for node != nil {
		if node.IsError() || node.IsMissing() {
			break
		}
		var child *ts.Node
		for i := uint(0); i < node.ChildCount(); i++ {
			candidate := node.Child(i)
			if candidate.HasError() || candidate.IsMissing() {
				child = candidate
				break
			}
		}
		if child == nil {
			break
		}
		node = child
	}
	point := node.StartPosition()
	return fmt.Sprintf("line %d, column %d", point.Row+1, point.Column+1)
}

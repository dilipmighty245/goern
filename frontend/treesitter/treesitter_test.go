//go:build cgo

package treesitter

import (
	"context"
	"errors"
	ts "github.com/tree-sitter/go-tree-sitter"
	"strings"
	"testing"
	"time"
)

func TestCancelDuringNativeParse(tester *testing.T) {
	source := []byte(strings.Repeat("value = compute(1, 2, 3)\n", 200000))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- WithPython(ctx, source, func(*ts.Node) error { tester.Error("lowering started after cancellation"); return nil })
	}()
	deadline := time.After(5 * time.Second)
	for activeParsers.Load() == 0 {
		select {
		case err := <-result:
			tester.Fatalf("parse exited before cancellation: %v", err)
		case <-deadline:
			tester.Fatal("parser did not start")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			tester.Fatalf("cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		tester.Fatal("native parser ignored cancellation")
	}
	if parsers, trees := ActiveResources(); parsers != 0 || trees != 0 {
		tester.Fatalf("native handles leaked: %d %d", parsers, trees)
	}
}

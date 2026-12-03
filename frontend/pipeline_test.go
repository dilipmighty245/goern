package frontend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type creatorFunc func(context.Context, string, []byte, Builder) error

func (function creatorFunc) Lower(ctx context.Context, name string, source []byte, output Builder) error {
	return function(ctx, name, source, output)
}

func fixtureSource(tester testing.TB, root, name string) {
	tester.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
		tester.Fatal(err)
	}
}

func simpleLower(_ context.Context, name string, source []byte, output Builder) error {
	file, err := output.AddNode(schema.File)
	if err != nil {
		return err
	}
	if err := output.SetString(file, schema.Name, name); err != nil {
		return err
	}
	call, err := output.AddNode(schema.Call)
	if err != nil {
		return err
	}
	if err := output.SetString(call, schema.Code, string(source)); err != nil {
		return err
	}
	return output.AddEdge(schema.AST, file, call)
}

func TestOrderedMergeAndBoundedSlowFirstFile(tester *testing.T) {
	root := tester.TempDir()
	for i := 0; i < 12; i++ {
		fixtureSource(tester, root, fmt.Sprintf("%02d.src", i))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first := make(chan struct{})
	laterDone := make(chan struct{}, 12)
	var started atomic.Int32
	lower := creatorFunc(func(ctx context.Context, name string, source []byte, output Builder) error {
		started.Add(1)
		if name == "00.src" {
			select {
			case <-first:
			case <-ctx.Done():
				return ctx.Err()
			}
		} else {
			laterDone <- struct{}{}
		}
		return simpleLower(ctx, name, source, output)
	})
	type parsed struct {
		store  *graph.Graph
		report Report
		err    error
	}
	finished := make(chan parsed, 1)
	go func() {
		store, report, err := Parse(ctx, root, Options{Workers: 4, MaxInFlight: 3, MaxStagingBytes: 3 << 20},
			Frontend{Language: "TEST", Extensions: []string{".src"}, Creator: lower})
		finished <- parsed{store, report, err}
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-laterDone:
		case <-ctx.Done():
			tester.Fatal("later files could not finish while the first was blocked")
		}
	}
	if started.Load() != 3 {
		tester.Fatal("ordinal window admitted extra files")
	}
	close(first)
	result := <-finished
	if result.err != nil {
		tester.Fatal(result.err)
	}
	defer result.store.Close()
	if result.report.PeakReservedBytes > 3<<20 || len(result.report.Files) != 12 {
		tester.Fatalf("budget/report: %+v", result.report)
	}
	parallelPath := filepath.Join(tester.TempDir(), "parallel.cpg")
	if err := result.store.Save(parallelPath); err != nil {
		tester.Fatal(err)
	}
	serial, _, err := Parse(ctx, root, Options{Workers: 1}, Frontend{Language: "TEST", Extensions: []string{".src"}, Creator: creatorFunc(simpleLower)})
	if err != nil {
		tester.Fatal(err)
	}
	defer serial.Close()
	serialPath := filepath.Join(tester.TempDir(), "serial.cpg")
	if err := serial.Save(serialPath); err != nil {
		tester.Fatal(err)
	}
	left, err := os.ReadFile(parallelPath)
	if err != nil {
		tester.Fatal(err)
	}
	right, err := os.ReadFile(serialPath)
	if err != nil || !bytes.Equal(left, right) {
		tester.Fatal("worker completion changed persistent IDs, strings or edges")
	}
}

func TestCancellationDrainsWorkers(tester *testing.T) {
	root := tester.TempDir()
	for i := 0; i < 8; i++ {
		fixtureSource(tester, root, fmt.Sprintf("%02d.src", i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	var active atomic.Int32
	entered := make(chan struct{}, 2)
	lower := creatorFunc(func(ctx context.Context, _ string, _ []byte, _ Builder) error {
		active.Add(1)
		defer active.Add(-1)
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	finished := make(chan error, 1)
	go func() {
		store, _, err := Parse(ctx, root, Options{Workers: 2}, Frontend{Language: "TEST", Extensions: []string{".src"}, Creator: lower})
		if store != nil {
			_ = store.Close()
		}
		finished <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) || active.Load() != 0 {
			tester.Fatalf("cancellation leaked workers: %v, active=%d", err, active.Load())
		}
	case <-time.After(5 * time.Second):
		tester.Fatal("cancellation did not drain workers")
	}
}

func TestDiffBudgetAndReplay(tester *testing.T) {
	diff := &DiffGraph{}
	diff.reset(4096)
	first, _ := diff.AddNode(schema.Identifier)
	second, _ := diff.AddNode(schema.Local)
	if err := diff.SetString(first, schema.Name, "value"); err != nil {
		tester.Fatal(err)
	}
	if err := diff.SetInt(first, schema.ArgumentIndex, -1); err != nil {
		tester.Fatal(err)
	}
	if err := diff.AddEdgeWithProperty(schema.ReachingDef, second, first, "value"); err != nil {
		tester.Fatal(err)
	}
	output := graph.NewBuilder(graph.Options{})
	_, _ = output.AddNode(schema.Method)
	if err := diff.merge(context.Background(), output); err != nil {
		tester.Fatal(err)
	}
	store, _, err := output.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	defer store.Close()
	identifier, _ := store.NodeRange(schema.Identifier)
	local, _ := store.NodeRange(schema.Local)
	cursor := store.Out(local, schema.ReachingDef)
	if store.String(identifier, schema.Name) != "value" || store.Int(identifier, schema.ArgumentIndex) != -1 ||
		!cursor.Next() || cursor.Node() != identifier || store.InternedString(cursor.Property()) != "value" {
		tester.Fatal("local handles or edge/property strings were not remapped")
	}
	diff.reset(16)
	if _, err := diff.AddNode(schema.Call); err != nil {
		tester.Fatal(err)
	}
	if err := diff.SetString(1, schema.Name, "exceeds allowance"); err == nil {
		tester.Fatal("unbounded file staging")
	}
}

func TestStagingReservationFollowsTheLanguageFactor(tester *testing.T) {
	root := tester.TempDir()
	if err := os.WriteFile(filepath.Join(root, "big.src"), bytes.Repeat([]byte("x"), 100<<10), 0600); err != nil {
		tester.Fatal(err)
	}
	peak := func(perByte int64) int64 {
		options := Options{Workers: 1, MaxStagingBytes: 128 << 20}
		store, report, err := Parse(context.Background(), root, options, Frontend{
			Language: "TEST", Extensions: []string{".src"}, Creator: creatorFunc(simpleLower), StagingPerByte: perByte,
		})
		if err != nil {
			tester.Fatal(err)
		}
		store.Close()
		return report.PeakReservedBytes
	}
	const size = 100 << 10
	if got, want := peak(0), size*DefaultStagingPerByte+65536; got != want {
		tester.Fatalf("default reservation %d, want %d", got, want)
	}
	if got, want := peak(768), int64(size*768+65536); got != want {
		tester.Fatalf("language reservation %d, want %d", got, want)
	}
}

// heavyLower stages about 1.4 MiB for a file named heavy*, far above the 1 MiB allowance a
// tiny file is reserved, and a few bytes for every other file.
func heavyLower(attempts *atomic.Int32) creatorFunc {
	return func(ctx context.Context, name string, source []byte, output Builder) error {
		if err := simpleLower(ctx, name, source, output); err != nil {
			return err
		}
		if len(name) < 5 || name[:5] != "heavy" {
			return nil
		}
		attempts.Add(1)
		node, err := output.AddNode(schema.Comment)
		if err != nil {
			return err
		}
		return output.SetString(node, schema.Code, string(bytes.Repeat([]byte("x"), 700<<10)))
	}
}

func TestFileOverItsAllowanceIsLoweredAgainWithTheFreeBudget(tester *testing.T) {
	root := tester.TempDir()
	for i := 0; i < 9; i++ {
		fixtureSource(tester, root, fmt.Sprintf("%02d.src", i))
	}
	fixtureSource(tester, root, "heavy4.src")
	var attempts atomic.Int32
	language := Frontend{Language: "TEST", Extensions: []string{".src"}, Creator: heavyLower(&attempts)}
	save := func(options Options) ([]byte, Report) {
		tester.Helper()
		store, report, err := Parse(context.Background(), root, options, language)
		if err != nil {
			tester.Fatal(err)
		}
		defer store.Close()
		path := filepath.Join(tester.TempDir(), "out.cpg")
		if err := store.Save(path); err != nil {
			tester.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			tester.Fatal(err)
		}
		return data, report
	}
	parallel, report := save(Options{Workers: 4, MaxStagingBytes: 8 << 20})
	if len(report.Files) != 10 || report.PeakReservedBytes > 8<<20 {
		tester.Fatalf("report: %+v", report)
	}
	if got := attempts.Load(); got != 2 {
		tester.Fatalf("heavy file lowered %d times, want 2 (first allowance, then the free budget)", got)
	}
	serial, _ := save(Options{Workers: 1, MaxStagingBytes: 8 << 20})
	if !bytes.Equal(parallel, serial) {
		tester.Fatal("the retry changed the graph with the worker count")
	}
}

func TestFileThatFitsNoBudgetStillFails(tester *testing.T) {
	root := tester.TempDir()
	fixtureSource(tester, root, "00.src")
	fixtureSource(tester, root, "heavy1.src")
	var attempts atomic.Int32
	_, _, err := Parse(context.Background(), root, Options{Workers: 2, MaxStagingBytes: 1 << 20},
		Frontend{Language: "TEST", Extensions: []string{".src"}, Creator: heavyLower(&attempts)})
	if !errors.Is(err, ErrAllowanceExceeded) || !strings.Contains(err.Error(), "heavy1.src") {
		tester.Fatalf("got %v", err)
	}
}

func TestExcludeTestsSkipsJavaTestSourcesOnly(tester *testing.T) {
	root := tester.TempDir()
	for _, name := range []string{"src/main/java/A.java", "src/test/java/ATest.java", "module/src/test/java/BTest.java",
		"module/src/main/java/B.java", "src/testing/C.java", "contest/D.java", "src/testIntegration/java/E.java",
		"module/src/integrationTest/java/F.java", "src/testFixtures/java/G.java"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700); err != nil {
			tester.Fatal(err)
		}
		fixtureSource(tester, root, name)
	}
	java := Frontend{Language: "JAVASRC", Extensions: []string{".java"}, Creator: creatorFunc(simpleLower)}
	_, report, err := Parse(context.Background(), root, Options{ExcludeTests: true, Workers: 1}, java)
	if err != nil {
		tester.Fatal(err)
	}
	want := []string{"contest/D.java", "module/src/main/java/B.java", "src/main/java/A.java", "src/testing/C.java"}
	if strings.Join(report.Files, ",") != strings.Join(want, ",") {
		tester.Fatalf("files %v, want %v", report.Files, want)
	}
	_, report, err = Parse(context.Background(), root, Options{Workers: 1}, java)
	if err != nil || len(report.Files) != 9 {
		tester.Fatalf("without the option every file stays: %v %v", report.Files, err)
	}
}

func TestExcludeTestsIsRejectedWhereThereIsNoRule(tester *testing.T) {
	root := tester.TempDir()
	fixtureSource(tester, root, "a.py")
	python := Frontend{Language: "PYTHONSRC", Extensions: []string{".py"}, Creator: creatorFunc(simpleLower)}
	if _, _, err := Parse(context.Background(), root, Options{ExcludeTests: true}, python); err == nil ||
		!strings.Contains(err.Error(), "not supported for PYTHONSRC") {
		tester.Fatalf("a language without a test rule must reject the option, got %v", err)
	}
}

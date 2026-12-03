package golang

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func require(tester testing.TB, err error) {
	tester.Helper()
	if err != nil {
		tester.Fatal(err)
	}
}

func sourceFile(tester testing.TB, root, name, code string) string {
	tester.Helper()
	path := filepath.Join(root, name)
	require(tester, os.MkdirAll(filepath.Dir(path), 0700))
	require(tester, os.WriteFile(path, []byte(code), 0600))
	return path
}

func named(store *graph.Graph, kind schema.NodeKind, name string) []schema.NodeID {
	var ids []schema.NodeID
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestCanonicalAST(tester *testing.T) {
	root := tester.TempDir()
	sourceFile(tester, root, "main.go", `package example
type Box struct { Value int }
func (box *Box) Add(delta int, rest ...int) int {
    total := box.Value + delta
    if (total > 0) { total = total + 1 } else { total = 0 }
    for i := 0; i < 2; i++ { total += i }
    return total
}
func apply(callback func(int) int, value int) int { return callback(value) }
func main() {
    result := apply(func(value int) int { return value + 1 }, 2)
    _ = result
}
`)
	store, report, err := Parse(context.Background(), root, Options{})
	require(tester, err)
	defer store.Close()
	if !reflect.DeepEqual(report.Files, []string{"main.go"}) || report.Language != "GOLANG" || report.Bytes == 0 {
		tester.Fatalf("unexpected report: %+v", report)
	}
	for _, entry := range []struct {
		kind schema.NodeKind
		name string
	}{{schema.Method, "Add"}, {schema.Method, "apply"}, {schema.TypeDecl, "Box"}, {schema.Member, "Value"},
		{schema.Local, "total"}, {schema.Local, "i"}, {schema.Local, "result"},
		{schema.Call, "<operator>.addition"}, {schema.Call, "apply"}} {
		if len(named(store, entry.kind, entry.name)) == 0 {
			tester.Fatalf("missing %s %s", entry.kind, entry.name)
		}
	}
	if len(named(store, schema.Local, "_")) != 0 || len(named(store, schema.Local, "total")) != 1 {
		tester.Fatal("blank or repeated assignment created a declaration")
	}
	method := named(store, schema.Method, "Add")[0]
	if !strings.Contains(store.String(method, schema.FullName), "(*Box).Add") {
		tester.Fatal("receiver missing from method identity")
	}
	for _, parameter := range []struct {
		name  string
		index int32
	}{{"box", 0}, {"delta", 1}, {"rest", 2}} {
		ids := named(store, schema.MethodParameterIn, parameter.name)
		if len(ids) != 1 || store.Int(ids[0], schema.Index) != parameter.index {
			tester.Fatalf("bad parameter %s", parameter.name)
		}
	}
	variadic := named(store, schema.MethodParameterIn, "rest")[0]
	if store.Byte(variadic, schema.IsVariadic) != 1 {
		tester.Fatal("variadic strategy missing")
	}
	first, end := store.NodeRange(schema.ControlStructure)
	conditions := 0
	for id := first; id < end; id++ {
		cursor := store.Out(id, schema.Condition)
		conditions += cursor.Count()
	}
	if conditions != 2 {
		tester.Fatalf("expected conditions for if and for; got %d", conditions)
	}
	first, end = store.NodeRange(schema.MethodRef)
	if end-first != 1 {
		tester.Fatal("closure must have a method reference expression")
	}
	for id := schema.NodeID(1); uint32(id) <= store.NodeCount(); id++ {
		var orders []uint32
		children := store.Out(id, schema.AST)
		for children.Next() {
			orders = append(orders, store.Uint(children.Node(), schema.Order))
		}
		slices.Sort(orders)
		for i, order := range orders {
			if order != uint32(i+1) {
				tester.Fatalf("non-contiguous AST orders at %d: %v", id, orders)
			}
		}
		arguments := store.Out(id, schema.Argument)
		for arguments.Next() {
			if store.NodeKind(arguments.Node()) == schema.Local || store.NodeKind(arguments.Node()) == schema.Method {
				tester.Fatal("a declaration was used instead of an argument expression")
			}
		}
	}
}

func TestDiscoveryDeterminismAndPersistence(tester *testing.T) {
	root := tester.TempDir()
	sourceFile(tester, root, "z/z.go", "package z\nfunc Last() {}\n")
	sourceFile(tester, root, "a.go", "package demo\nfunc First() {}\n")
	for _, name := range []string{"a_test.go", ".hidden/x.go", "vendor/x.go", "node_modules/x.go"} {
		sourceFile(tester, root, name, "this is deliberately invalid Go")
	}
	var previous []byte
	for i := 0; i < 2; i++ {
		store, report, err := Parse(context.Background(), root, Options{})
		require(tester, err)
		if !reflect.DeepEqual(report.Files, []string{"a.go", "z/z.go"}) {
			tester.Fatalf("discovery: %v", report.Files)
		}
		path := filepath.Join(tester.TempDir(), "graph.cpg")
		require(tester, store.Save(path))
		require(tester, store.Close())
		data, err := os.ReadFile(path)
		require(tester, err)
		if i > 0 && !bytes.Equal(previous, data) {
			tester.Fatal("identical input did not produce identical files")
		}
		previous = data
		mapped, err := graph.Open(path)
		require(tester, err)
		if len(named(mapped, schema.Method, "First")) != 1 || len(named(mapped, schema.Method, "Last")) != 1 {
			tester.Fatal("methods lost after persistence")
		}
		require(tester, mapped.Close())
	}
	if _, _, err := Parse(context.Background(), root, Options{IncludeTests: true}); err == nil {
		tester.Fatal("included invalid test source was accepted")
	}
}

func TestParseErrorsAndCancellation(tester *testing.T) {
	root := tester.TempDir()
	path := sourceFile(tester, root, "ok.go", "package example\nfunc valid() {}\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := Parse(ctx, root, Options{}); !errors.Is(err, context.Canceled) {
		tester.Fatalf("cancellation: %v", err)
	}
	if _, _, err := Parse(context.Background(), path, Options{MaxFileBytes: 4}); err == nil {
		tester.Fatal("oversized source accepted")
	}
	if _, _, err := Parse(context.Background(), path, Options{MaxFileBytes: -1}); err == nil {
		tester.Fatal("negative file budget accepted")
	}
	if _, _, err := Parse(context.Background(), tester.TempDir(), Options{}); err == nil {
		tester.Fatal("empty input accepted")
	}
	invalid := sourceFile(tester, root, "invalid.go", "package example\nfunc broken(\n")
	if store, _, err := Parse(context.Background(), invalid, Options{}); err == nil || store != nil {
		tester.Fatal("partial syntax-error graph escaped")
	}
}

func BenchmarkParseGo(basis *testing.B) {
	root := basis.TempDir()
	sourceFile(basis, root, "main.go", `package example
func Handler(input string) string { value := input + "!"; return value }
`)
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		store, _, err := Parse(context.Background(), root, Options{})
		require(basis, err)
		require(basis, store.Close())
	}
}

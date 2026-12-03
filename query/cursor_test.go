package query_test

import (
	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/query"
	"testing"
)

func fixture(tester testing.TB) *graph.Graph {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})
	method, _ := builder.AddNode(schema.Method)
	builder.SetString(method, schema.Name, "RequestHandler")
	for i := 0; i < 3; i++ {
		call, _ := builder.AddNode(schema.Call)
		builder.SetString(call, schema.Name, "exec")
		builder.AddEdge(schema.Contains, method, call)
		for j := int32(0); j < 3; j++ {
			argument, _ := builder.AddNode(schema.Identifier)
			builder.SetInt(argument, schema.ArgumentIndex, j)
			builder.AddEdge(schema.Argument, call, argument)
		}
	}
	store, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}
func TestLazyCursorAndZeroAllocations(tester *testing.T) {
	store := fixture(tester)
	cursor := query.New(store).Method().NameRegex(".*Handler").Call().NameExact("exec").Argument(1)
	count := 0
	for cursor.Next() {
		count++
		if store.Int(cursor.Node(), schema.ArgumentIndex) != 1 {
			tester.Fatal("wrong argument")
		}
	}
	if count != 3 || cursor.Err() != nil {
		tester.Fatalf("cursor: %d %v", count, cursor.Err())
	}
	allocations := testing.AllocsPerRun(100, func() {
		cursor := query.New(store).Method().NameExact("RequestHandler").Call().NameExact("exec").Argument(1)
		for cursor.Next() {
			if cursor.Node() == 0 {
				panic("invalid node")
			}
		}
	})
	if allocations != 0 {
		tester.Fatalf("cursor allocated %f", allocations)
	}
	broken := query.New(store).Method().NameRegex("[")
	if broken.Next() || broken.Err() == nil {
		tester.Fatal("invalid regex ignored")
	}
}
func BenchmarkFluentCursor(basis *testing.B) {
	store := fixture(basis)
	basis.ReportAllocs()
	basis.ResetTimer()
	for basis.Loop() {
		cursor := query.New(store).Method().NameExact("RequestHandler").Call().NameExact("exec").Argument(1)
		for cursor.Next() {
			_ = cursor.Node()
		}
	}
}

package graph

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"goern/cpg/schema"
)

func require(tester testing.TB, err error) {
	tester.Helper()
	if err != nil {
		tester.Fatal(err)
	}
}

func addNode(tester testing.TB, builder *Builder, kind schema.NodeKind) Handle {
	tester.Helper()
	handle, err := builder.AddNode(kind)
	require(tester, err)
	return handle
}

func fixture(tester testing.TB) (*Graph, IDMap) {
	tester.Helper()
	builder := NewBuilder(Options{})
	first := addNode(tester, builder, schema.Call)
	method := addNode(tester, builder, schema.Method)
	identifier := addNode(tester, builder, schema.Identifier)
	second := addNode(tester, builder, schema.Call)
	block := addNode(tester, builder, schema.Block)
	require(tester, builder.SetString(first, schema.Name, "execute"))
	require(tester, builder.SetString(first, schema.Code, "execute"))
	require(tester, builder.SetString(method, schema.Name, "handler"))
	require(tester, builder.SetString(method, schema.FullName, "module.handler"))
	require(tester, builder.SetString(identifier, schema.Name, "input"))
	require(tester, builder.SetUint(first, schema.LineNumber, math.MaxUint32))
	require(tester, builder.SetInt(first, schema.ArgumentIndex, -1))
	require(tester, builder.SetByte(first, schema.Flags, 255))
	require(tester, builder.SetByte(first, schema.DispatchType, schema.DynamicDispatch))
	require(tester, builder.AddEdge(schema.AST, method, first))
	require(tester, builder.AddEdge(schema.AST, method, block))
	require(tester, builder.AddEdge(schema.AST, block, second))
	require(tester, builder.AddEdge(schema.CFG, first, second))
	require(tester, builder.AddEdgeWithProperty(schema.ReachingDef, first, identifier, "input"))
	require(tester, builder.AddEdge(schema.ReachingDef, first, identifier))
	require(tester, builder.AddEdgeWithProperty(schema.ReachingDef, first, identifier, "input"))
	require(tester, builder.AddEdgeWithProperty(schema.ReachingDef, identifier, identifier, "input"))
	graph, mapping, err := builder.Freeze()
	require(tester, err)
	tester.Cleanup(func() { require(tester, graph.Close()) })
	return graph, mapping
}

func TestPartitionedIDsAndTypedColumns(tester *testing.T) {
	graph, mapping := fixture(tester)
	expected := []schema.NodeID{3, 1, 5, 4, 2}
	for i, id := range expected {
		if mapping.Resolve(Handle(i+1)) != id {
			tester.Fatalf("handle %d: want %d, got %d", i+1, id, mapping.Resolve(Handle(i+1)))
		}
	}
	if mapping.Resolve(0) != 0 || mapping.Resolve(99) != 0 {
		tester.Fatal("invalid handles resolved")
	}
	start, end := graph.NodeRange(schema.Call)
	if start != 3 || end != 5 || graph.NodeCount() != 5 || graph.EdgeCount() != 8 {
		tester.Fatalf("unexpected range or counts: %d..%d, %+v", start, end, graph.Stats())
	}
	if graph.NodeKind(1) != schema.Method || graph.NodeKind(2) != schema.Block ||
		graph.NodeKind(3) != schema.Call || graph.NodeKind(4) != schema.Call ||
		graph.NodeKind(5) != schema.Identifier || graph.NodeKind(6) != schema.InvalidNode {
		tester.Fatal("incorrect partition lookup")
	}
	if graph.String(3, schema.Name) != "execute" || graph.StringID(3, schema.Name) != graph.StringID(3, schema.Code) ||
		graph.Uint(3, schema.LineNumber) != math.MaxUint32 || graph.Int(3, schema.ArgumentIndex) != -1 ||
		graph.Byte(3, schema.Flags) != 255 || graph.Byte(3, schema.DispatchType) != schema.DynamicDispatch {
		tester.Fatal("typed properties lost or strings not deduplicated")
	}
	if graph.String(4, schema.Name) != "" || graph.Uint(4, schema.LineNumber) != 0 ||
		graph.Int(4, schema.ArgumentIndex) != 0 || graph.Byte(4, schema.Flags) != 0 {
		tester.Fatal("unset trailing properties must be zero filled")
	}
	for _, id := range []schema.NodeID{0, 6, math.MaxUint32} {
		if graph.String(id, schema.Name) != "" || graph.Uint(id, schema.LineNumber) != 0 ||
			graph.Int(id, schema.Index) != 0 || graph.Byte(id, schema.Flags) != 0 {
			tester.Fatal("invalid node read")
		}
	}
}

func TestCSRParallelEdgesAndCycles(tester *testing.T) {
	graph, _ := fixture(tester)
	cursor := graph.Out(1, schema.AST)
	var targets []schema.NodeID
	for cursor.Next() {
		targets = append(targets, cursor.Node())
	}
	if !reflect.DeepEqual(targets, []schema.NodeID{2, 3}) {
		tester.Fatalf("CSR order: %v", targets)
	}
	cursor = graph.Out(3, schema.ReachingDef)
	var properties []string
	for cursor.Next() {
		if cursor.Node() != 5 {
			tester.Fatal("endpoint not remapped")
		}
		properties = append(properties, graph.InternedString(cursor.Property()))
	}
	if !reflect.DeepEqual(properties, []string{"", "input", "input"}) {
		tester.Fatalf("parallel edges lost: %v", properties)
	}
	cursor = graph.Out(5, schema.ReachingDef)
	if !cursor.Next() || cursor.Node() != 5 || cursor.Next() {
		tester.Fatal("self-edge lost")
	}
	for _, cursor := range []NeighborCursor{graph.Out(0, schema.AST), graph.Out(99, schema.AST),
		graph.Out(1, schema.InvalidEdge), graph.Out(1, schema.CallEdge), graph.Out(5, schema.AST)} {
		if cursor.Next() || cursor.Count() != 0 {
			tester.Fatal("expected empty row")
		}
	}
}

func TestBuilderValidationAndOwnership(tester *testing.T) {
	builder := NewBuilder(Options{})
	if _, err := builder.AddNode(schema.NodeKindCount); !errors.Is(err, ErrKind) {
		tester.Fatal(err)
	}
	require(tester, builder.ReserveNodes(schema.Call, 10))
	first := addNode(tester, builder, schema.Call)
	_ = addNode(tester, builder, schema.Call)
	last := addNode(tester, builder, schema.Call)
	require(tester, builder.SetString(first, schema.Name, "first"))
	require(tester, builder.SetString(last, schema.Name, "last"))
	require(tester, builder.SetString(first, schema.Name, ""))
	checks := []struct {
		err  error
		want error
	}{
		{builder.SetString(0, schema.Name, "x"), ErrNode},
		{builder.SetUint(99, schema.LineNumber, 1), ErrNode},
		{builder.SetInt(first, schema.IntPropertyCount, 1), ErrProperty},
		{builder.SetString(first, schema.StringPropertyCount, "x"), ErrProperty},
		{builder.SetUint(first, schema.UintPropertyCount, 1), ErrProperty},
		{builder.SetByte(first, schema.BytePropertyCount, 1), ErrProperty},
		{builder.SetByte(first, schema.IsExternal, 2), ErrProperty},
		{builder.SetByte(first, schema.EvaluationStrategy, 255), ErrProperty},
		{builder.SetByte(first, schema.DispatchType, 255), ErrProperty},
		{builder.AddEdge(schema.InvalidEdge, first, first), ErrKind},
		{builder.AddEdge(schema.AST, first, 0), ErrNode},
		{builder.AddEdge(schema.AST, first, 99), ErrNode},
		{builder.ReserveNodes(schema.InvalidNode, 1), ErrKind},
	}
	for _, check := range checks {
		if !errors.Is(check.err, check.want) {
			tester.Fatalf("want %v, got %v", check.want, check.err)
		}
	}
	graph, _, err := builder.Freeze()
	require(tester, err)
	defer graph.Close()
	if graph.String(1, schema.Name) != "" || graph.String(2, schema.Name) != "" || graph.String(3, schema.Name) != "last" {
		tester.Fatal("sparse column update or gap filling failed")
	}
	if _, err := builder.AddNode(schema.Call); !errors.Is(err, ErrFrozen) {
		tester.Fatal("frozen builder accepted node")
	}
	if !errors.Is(builder.SetString(first, schema.Name, "changed"), ErrFrozen) ||
		!errors.Is(builder.AddEdge(schema.AST, first, first), ErrFrozen) ||
		!errors.Is(builder.ReserveNodes(schema.Call, 1), ErrFrozen) {
		tester.Fatal("frozen builder accepted mutation")
	}
	if _, _, err := builder.Freeze(); !errors.Is(err, ErrFrozen) {
		tester.Fatal("second freeze accepted")
	}
}

func TestEmptyGraphAndClose(tester *testing.T) {
	builder := NewBuilder(Options{})
	graph, _, err := builder.Freeze()
	require(tester, err)
	path := filepath.Join(tester.TempDir(), "empty.cpg")
	require(tester, graph.Save(path))
	mapped, err := Open(path)
	require(tester, err)
	if mapped.NodeCount() != 0 || mapped.EdgeCount() != 0 || mapped.Stats().Strings != 1 || !mapped.IsMapped() {
		tester.Fatal("invalid empty graph")
	}
	require(tester, mapped.Close())
	require(tester, mapped.Close())
	require(tester, graph.Close())
	if mapped.String(1, schema.Name) != "" || mapped.NodeKind(1) != schema.InvalidNode || mapped.IsMapped() {
		tester.Fatal("closed graph still exposes data")
	}
	if err := mapped.Save(path); !errors.Is(err, ErrClosed) {
		tester.Fatalf("closed save: %v", err)
	}
}

func TestAllKindsAndColumnsRoundTrip(tester *testing.T) {
	builder := NewBuilder(Options{})
	handles := make([]Handle, int(schema.NodeKindCount)-1)
	for i := range handles {
		kind := schema.NodeKind(len(handles) - i)
		handle := addNode(tester, builder, kind)
		handles[i] = handle
		for property := schema.StringProperty(1); property < schema.StringPropertyCount; property++ {
			require(tester, builder.SetString(handle, property, fmt.Sprintf("property-%d", property)))
		}
		for property := schema.UintProperty(1); property < schema.UintPropertyCount; property++ {
			require(tester, builder.SetUint(handle, property, math.MaxUint32-uint32(property)))
		}
		for property := schema.IntProperty(1); property < schema.IntPropertyCount; property++ {
			require(tester, builder.SetInt(handle, property, math.MinInt32+int32(property)))
		}
		for property := schema.ByteProperty(1); property < schema.BytePropertyCount; property++ {
			require(tester, builder.SetByte(handle, property, 1))
		}
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		require(tester, builder.AddEdgeWithProperty(kind, handles[0], handles[len(handles)-1], "flow"))
	}
	graph, _, err := builder.Freeze()
	require(tester, err)
	defer graph.Close()
	path := filepath.Join(tester.TempDir(), "all.cpg")
	require(tester, graph.Save(path))
	mapped, err := Open(path)
	require(tester, err)
	defer mapped.Close()
	if graph.Stats() != mapped.Stats() {
		tester.Fatalf("statistics changed: %+v vs %+v", graph.Stats(), mapped.Stats())
	}
	for id := schema.NodeID(1); uint32(id) <= graph.NodeCount(); id++ {
		if graph.NodeKind(id) != mapped.NodeKind(id) {
			tester.Fatal("kind changed")
		}
		for property := schema.StringProperty(1); property < schema.StringPropertyCount; property++ {
			if graph.String(id, property) != mapped.String(id, property) {
				tester.Fatal("string changed")
			}
		}
		for property := schema.UintProperty(1); property < schema.UintPropertyCount; property++ {
			if graph.Uint(id, property) != mapped.Uint(id, property) {
				tester.Fatal("unsigned integer changed")
			}
		}
		for property := schema.IntProperty(1); property < schema.IntPropertyCount; property++ {
			if graph.Int(id, property) != mapped.Int(id, property) {
				tester.Fatal("signed integer changed")
			}
		}
		for property := schema.ByteProperty(1); property < schema.BytePropertyCount; property++ {
			if graph.Byte(id, property) != mapped.Byte(id, property) {
				tester.Fatal("byte changed")
			}
		}
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		cursor := mapped.Out(schema.NodeID(schema.NodeKindCount-1), kind)
		if !cursor.Next() || cursor.Node() != 1 || mapped.InternedString(cursor.Property()) != "flow" || cursor.Next() {
			tester.Fatalf("edge %s changed", kind)
		}
	}
}

func TestConcurrentMappedReadsAndNoAllocation(tester *testing.T) {
	graph, _ := fixture(tester)
	path := filepath.Join(tester.TempDir(), "parallel.cpg")
	require(tester, graph.Save(path))
	mapped, err := Open(path)
	require(tester, err)
	defer mapped.Close()
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 1000; j++ {
				cursor := mapped.Out(3, schema.ReachingDef)
				if cursor.Count() != 3 || mapped.String(3, schema.Name) != "execute" {
					tester.Error("concurrent read changed")
					return
				}
				for cursor.Next() {
					if cursor.Node() != 5 {
						tester.Error("concurrent cursor changed")
					}
				}
			}
		}()
	}
	workers.Wait()
	allocations := testing.AllocsPerRun(1000, func() {
		cursor := mapped.Out(3, schema.ReachingDef)
		for cursor.Next() {
			_ = mapped.String(cursor.Node(), schema.Name)
			_ = mapped.InternedString(cursor.Property())
		}
	})
	if allocations != 0 {
		tester.Fatalf("traversal allocated %f times", allocations)
	}
}

// Package workload defines the reproducible synthetic storage benchmark. It
// exercises five edge labels and populated columns, not language semantics.
package workload

import (
	"fmt"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// Build creates five edges per node, with five string columns, three uint32
// columns, a byte column and labeled reaching-definition edges. Its intentionally
// shared vocabulary isolates structural overhead from source-text cardinality.
func Build(nodes uint32) (*graph.Graph, error) {
	if nodes == 0 || nodes > 100000000 {
		return nil, fmt.Errorf("workload: invalid node count %d", nodes)
	}
	kinds := [...]schema.EdgeKind{schema.AST, schema.CFG, schema.ReachingDef, schema.CDG, schema.CallEdge}
	options := graph.Options{NodeCapacity: nodes, Strings: 16, StringBytes: 256}
	for _, kind := range kinds {
		options.EdgeCapacity[kind] = nodes
	}
	builder := graph.NewBuilder(options)
	if err := builder.ReserveNodes(schema.Call, nodes); err != nil {
		return nil, err
	}
	for i := uint32(0); i < nodes; i++ {
		handle, err := builder.AddNode(schema.Call)
		if err != nil {
			return nil, err
		}
		for _, property := range []struct {
			key   schema.StringProperty
			value string
		}{
			{schema.Code, "process(input)"}, {schema.Name, "process"}, {schema.Filename, "src/main.go"},
			{schema.Signature, "void(string)"}, {schema.TypeFullName, "void"},
		} {
			if err := builder.SetString(handle, property.key, property.value); err != nil {
				return nil, err
			}
		}
		for _, property := range []struct {
			key   schema.UintProperty
			value uint32
		}{{schema.LineNumber, i + 1}, {schema.ColumnNumber, 1}, {schema.Order, i % 8}} {
			if err := builder.SetUint(handle, property.key, property.value); err != nil {
				return nil, err
			}
		}
		if err := builder.SetByte(handle, schema.Flags, 1); err != nil {
			return nil, err
		}
	}
	for i := uint32(0); i < nodes; i++ {
		for j, kind := range kinds {
			target := (uint64(i)*17+uint64(j)*13+1)%uint64(nodes) + 1
			var err error
			if kind == schema.ReachingDef {
				err = builder.AddEdgeWithProperty(kind, graph.Handle(i+1), graph.Handle(target), "input")
			} else {
				err = builder.AddEdge(kind, graph.Handle(i+1), graph.Handle(target))
			}
			if err != nil {
				return nil, err
			}
		}
	}
	result, _, err := builder.Freeze()
	return result, err
}

// Touch reads populated columns and every edge, faulting mapped pages into RAM.
func Touch(store *graph.Graph) uint64 {
	var checksum uint64
	for id := schema.NodeID(1); uint32(id) <= store.NodeCount(); id++ {
		for _, property := range []schema.StringProperty{
			schema.Code, schema.Name, schema.Filename, schema.Signature, schema.TypeFullName,
		} {
			checksum += uint64(len(store.String(id, property)))
		}
		checksum += uint64(store.Uint(id, schema.LineNumber)) + uint64(store.Uint(id, schema.Order)) +
			uint64(store.Uint(id, schema.ColumnNumber)) + uint64(store.Byte(id, schema.Flags))
		for _, kind := range []schema.EdgeKind{schema.AST, schema.CFG, schema.ReachingDef, schema.CDG, schema.CallEdge} {
			cursor := store.Out(id, kind)
			for cursor.Next() {
				checksum += uint64(cursor.Node()) + uint64(len(store.InternedString(cursor.Property())))
			}
		}
	}
	return checksum
}

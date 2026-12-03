package graph_test

import (
	"fmt"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func ExampleBuilder() {
	builder := graph.NewBuilder(graph.Options{})
	method, err := builder.AddNode(schema.Method)
	if err != nil {
		panic(err)
	}
	call, err := builder.AddNode(schema.Call)
	if err != nil {
		panic(err)
	}
	if err := builder.SetString(call, schema.Name, "execute"); err != nil {
		panic(err)
	}
	if err := builder.AddEdge(schema.AST, method, call); err != nil {
		panic(err)
	}
	store, mapping, err := builder.Freeze()
	if err != nil {
		panic(err)
	}
	defer store.Close()
	cursor := store.Out(mapping.Resolve(method), schema.AST)
	for cursor.Next() {
		fmt.Println(store.NodeKind(cursor.Node()), store.String(cursor.Node(), schema.Name))
	}
	// Output: CALL execute
}

// Command goern-types dumps the type structure of a Goern graph in the shape of joern_types.sc, for
// evaluation/compare/compare_types.py: the TYPE_DECLs with their alias targets, the TYPE nodes, the ALIAS_OF and
// INHERITS_FROM edges, and edge counts per kind and per source node kind.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type typeDecl struct {
	FullName string `json:"fullName"`
	Name     string `json:"name"`
	External bool   `json:"external"`
	Alias    string `json:"alias"`
	Code     string `json:"code"`
	Line     uint32 `json:"line"`
	File     string `json:"file"`
}

type dump struct {
	TypeDecls    []typeDecl          `json:"typeDecls"`
	Types        []string            `json:"types"`
	Edges        map[string][]string `json:"edges"`
	Counts       map[string]int      `json:"counts"`
	EvalTypeFrom map[string]int      `json:"evalTypeBySource"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	graphPath := flag.String("graph", "", "Goern graph")
	outputPath := flag.String("output", "", "output JSON")
	flag.Parse()
	if *graphPath == "" || *outputPath == "" {
		return fmt.Errorf("require -graph and -output")
	}
	store, err := graph.Open(*graphPath)
	if err != nil {
		return err
	}
	defer store.Close()

	result := dump{Edges: map[string][]string{"ALIAS_OF": {}, "INHERITS_FROM": {}}, Counts: map[string]int{}, EvalTypeFrom: map[string]int{}}
	first, end := store.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		result.TypeDecls = append(result.TypeDecls, typeDecl{
			FullName: store.String(id, schema.FullName), Name: store.String(id, schema.Name),
			External: store.Byte(id, schema.IsExternal) != 0, Alias: store.String(id, schema.AliasTypeFullName),
			Code: store.String(id, schema.Code), Line: store.Uint(id, schema.LineNumber), File: store.String(id, schema.Filename),
		})
	}
	first, end = store.NodeRange(schema.Type)
	for id := first; id < end; id++ {
		result.Types = append(result.Types, store.String(id, schema.FullName))
	}
	for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
		name := kind.String()
		if name != "ALIAS_OF" && name != "INHERITS_FROM" && name != "EVAL_TYPE" && name != "DOMINATE" && name != "POST_DOMINATE" && name != "REF" {
			continue
		}
		for node := schema.NodeKind(1); node < schema.NodeKindCount; node++ {
			from, to := store.NodeRange(node)
			for id := from; id < to; id++ {
				cursor := store.Out(id, kind)
				for cursor.Next() {
					if name == "REF" && node != schema.Type {
						continue
					}
					result.Counts[name]++
					switch name {
					case "EVAL_TYPE":
						result.EvalTypeFrom[node.String()]++
					case "ALIAS_OF", "INHERITS_FROM":
						result.Edges[name] = append(result.Edges[name],
							store.String(id, schema.Filename)+"|"+store.String(id, schema.FullName)+">"+store.String(cursor.Node(), schema.FullName))
					}
				}
			}
		}
	}
	sort.Strings(result.Types)
	for _, edges := range result.Edges {
		sort.Strings(edges)
	}
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*outputPath, data, 0o644)
}

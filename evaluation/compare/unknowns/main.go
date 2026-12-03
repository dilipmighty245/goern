// Command goern-unknowns lists the constructs a frontend left as UNKNOWN nodes in a
// Goern graph, by parser node type with the count and one example, most frequent
// first. It is how gaps of a frontend are found on a real corpus.
package main

import (
	"fmt"
	"os"
	"sort"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func main() {
	store, err := graph.Open(os.Args[1])
	if err != nil {
		panic(err)
	}
	counts := map[string]int{}
	example := map[string]string{}
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		kind := store.String(id, schema.ParserTypeName)
		counts[kind]++
		if example[kind] == "" {
			code := store.String(id, schema.Code)
			if len(code) > 70 {
				code = code[:70]
			}
			example[kind] = fmt.Sprintf("%s:%d %q", store.String(id, schema.Filename), store.Uint(id, schema.LineNumber), code)
		}
	}
	var kinds []string
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	sort.Slice(kinds, func(i, j int) bool { return counts[kinds[i]] > counts[kinds[j]] })
	for _, kind := range kinds {
		fmt.Println(counts[kind], kind, example[kind])
	}
}

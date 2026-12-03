package query

import (
	"context"
	"fmt"
	"regexp"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type Selector struct {
	Kind                          schema.NodeKind
	File, Name, Method, CodeRegex string
	// FullNameRegex must match the whole METHOD_FULL_NAME of a node, as a call has one.
	FullNameRegex string
	Line          uint32
}

func Select(ctx context.Context, store *graph.Graph, selector Selector, limit int) ([]schema.NodeID, error) {
	if limit < 1 {
		return nil, fmt.Errorf("query: selection limit must be positive")
	}
	var pattern *regexp.Regexp
	var err error
	if selector.CodeRegex != "" {
		pattern, err = regexp.Compile(selector.CodeRegex)
		if err != nil {
			return nil, err
		}
	}
	var fullName *regexp.Regexp
	if selector.FullNameRegex != "" {
		fullName, err = regexp.Compile(`^(?:` + selector.FullNameRegex + `)$`)
		if err != nil {
			return nil, err
		}
	}
	first, end := schema.NodeID(1), schema.NodeID(store.NodeCount()+1)
	if selector.Kind.Valid() {
		first, end = store.NodeRange(selector.Kind)
	}
	var nodes []schema.NodeID
	for node := first; node < end; node++ {
		if uint32(node)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if selector.Name != "" && store.String(node, schema.Name) != selector.Name {
			continue
		}
		if selector.File != "" && store.String(node, schema.Filename) != selector.File {
			continue
		}
		if selector.Line != 0 && store.Uint(node, schema.LineNumber) != selector.Line {
			continue
		}
		if pattern != nil && !pattern.MatchString(store.String(node, schema.Code)) {
			continue
		}
		if fullName != nil && !fullName.MatchString(store.String(node, schema.MethodFullName)) {
			continue
		}
		if selector.Method != "" {
			found := false
			methodFirst, methodEnd := store.NodeRange(schema.Method)
			for method := methodFirst; method < methodEnd; method++ {
				if store.String(method, schema.Name) == selector.Method {
					cursor := store.Out(method, schema.Contains)
					for cursor.Next() {
						if cursor.Node() == node {
							found = true
							break
						}
					}
				}
				if found {
					break
				}
			}
			if !found {
				continue
			}
		}
		if len(nodes) == limit {
			return nil, fmt.Errorf("query: selection exceeds %d nodes", limit)
		}
		nodes = append(nodes, node)
	}
	return nodes, ctx.Err()
}

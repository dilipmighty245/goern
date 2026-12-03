package passes

import (
	"sort"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// addExternalStubs synthesises stub Method and TypeDecl nodes for every symbol
// referenced from Call and TypeRef nodes whose full name does not resolve to an
// existing definition.  Stubs are marked with IsExternal=1 so downstream passes
// and query callers can distinguish them from analysed code.
//
// Nodes are added via graph.Rebuild so the returned graph is a fresh allocation
// with new NodeIDs.  The function short-circuits and returns base unchanged when
// no stubs are needed, avoiding an O(graph-size) rebuild for graphs that are
// already complete.
func addExternalStubs(base *graph.Graph) (*graph.Graph, int, int, error) {
	existingMethods := make(map[string]struct{})
	first, end := base.NodeRange(schema.Method)
	for id := first; id < end; id++ {
		if full := base.String(id, schema.FullName); full != "" {
			existingMethods[full] = struct{}{}
		}
	}

	existingTypeDecls := make(map[string]struct{})
	first, end = base.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		if full := base.String(id, schema.FullName); full != "" {
			existingTypeDecls[full] = struct{}{}
		}
	}

	missingMethods := make(map[string]struct{})
	first, end = base.NodeRange(schema.Call)
	for id := first; id < end; id++ {
		full := base.String(id, schema.MethodFullName)
		if full == "" || isStubSentinel(full) {
			continue
		}
		if _, ok := existingMethods[full]; !ok {
			missingMethods[full] = struct{}{}
		}
	}

	missingTypeDecls := make(map[string]struct{})
	first, end = base.NodeRange(schema.TypeRef)
	for id := first; id < end; id++ {
		full := base.String(id, schema.TypeFullName)
		if full == "" || isStubSentinel(full) {
			continue
		}
		if _, ok := existingTypeDecls[full]; !ok {
			missingTypeDecls[full] = struct{}{}
		}
	}

	// An alias names a type the project may never declare: `typedef struct _IO_FILE FILE;`, `typedef char *str;`.
	first, end = base.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		if base.Byte(id, schema.IsExternal) != 0 {
			continue
		}
		full := base.String(id, schema.AliasTypeFullName)
		if full == "" || isStubSentinel(full) {
			continue
		}
		if _, ok := existingTypeDecls[full]; !ok {
			missingTypeDecls[full] = struct{}{}
		}
	}

	if len(missingMethods) == 0 && len(missingTypeDecls) == 0 {
		return base, 0, 0, nil
	}

	// Sort for deterministic node insertion order; graph output must not vary
	// with Go map iteration order.
	sortedMethods := make([]string, 0, len(missingMethods))
	for full := range missingMethods {
		sortedMethods = append(sortedMethods, full)
	}
	sort.Strings(sortedMethods)

	sortedTypeDecls := make([]string, 0, len(missingTypeDecls))
	for full := range missingTypeDecls {
		sortedTypeDecls = append(sortedTypeDecls, full)
	}
	sort.Strings(sortedTypeDecls)

	rebuilder, err := graph.Rebuild(base, graph.Options{})
	if err != nil {
		return nil, 0, 0, err
	}
	builder := rebuilder.Builder()

	for _, full := range sortedMethods {
		handle, err := builder.AddNode(schema.Method)
		if err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.FullName, full); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.Name, methodShortName(full)); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetByte(handle, schema.IsExternal, 1); err != nil {
			return nil, 0, 0, err
		}
	}

	for _, full := range sortedTypeDecls {
		handle, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.FullName, full); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.Name, baseName(full)); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetByte(handle, schema.IsExternal, 1); err != nil {
			return nil, 0, 0, err
		}
	}

	augmented, _, err := builder.Freeze()
	if err != nil {
		return nil, 0, 0, err
	}
	return augmented, len(sortedMethods), len(sortedTypeDecls), nil
}

// isStubSentinel reports whether full should be excluded from stub generation.
// Operator full names, the Java "ANY" placeholder, and unresolved-namespace
// markers are internal bookkeeping values that do not name real external symbols.
func isStubSentinel(full string) bool {
	return full == "ANY" ||
		strings.HasPrefix(full, "<operator>.") ||
		full == "<unresolvedNamespace>" ||
		strings.HasPrefix(full, "<unresolvedNamespace>.")
}

// methodShortName returns the simple identifier portion of a method full name:
// it strips everything from the first ':' (parameter list / signature marker),
// then returns the final '.'-separated component.
func methodShortName(full string) string {
	if colon := strings.IndexByte(full, ':'); colon >= 0 {
		full = full[:colon]
	}
	if dot := strings.LastIndexByte(full, '.'); dot >= 0 {
		return full[dot+1:]
	}
	return full
}

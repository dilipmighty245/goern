package passes

import (
	"sort"
	"strconv"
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

	missingMethods := make(map[string]*callShape)
	first, end = base.NodeRange(schema.Call)
	for id := first; id < end; id++ {
		full := base.String(id, schema.MethodFullName)
		if full == "" || isStubSentinel(full) {
			continue
		}
		if _, ok := existingMethods[full]; !ok {
			shape := missingMethods[full]
			if shape == nil {
				shape = &callShape{name: base.String(id, schema.Name), signature: base.String(id, schema.Signature)}
				missingMethods[full] = shape
			}
			shape.add(base, id)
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
	// (sorted above: the stub order, and so every node ID, must not depend on map order)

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
		if err := addMethodStub(builder, full, missingMethods[full]); err != nil {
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
		if err := builder.SetString(handle, schema.ASTParentType, stubParentType); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.ASTParentFullName, stubParentFullName); err != nil {
			return nil, 0, 0, err
		}
		if err := builder.SetString(handle, schema.Filename, stubFilename); err != nil {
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

const (
	stubParentType     = "NAMESPACE_BLOCK"
	stubParentFullName = "<global>"
	stubFilename       = "<unknown>"
	stubAnyType        = "ANY"
)

// callShape is what the calls of one unresolved method say about it: its name and signature, and
// the range of argument indexes they use (0 is the receiver) with how many arguments they pass.
type callShape struct {
	name, signature string
	minArgument     int32
	maxArgument     int32
	variants        []argumentRange
	seen            map[argumentRange]struct{}
}

type argumentRange struct{ min, max, count int32 }

func (shape *callShape) add(base *graph.Graph, call schema.NodeID) {
	var variant argumentRange
	cursor := base.Out(call, schema.Argument)
	for cursor.Next() {
		index := base.Int(cursor.Node(), schema.ArgumentIndex)
		if variant.count == 0 || index < variant.min {
			variant.min = index
		}
		if variant.count == 0 || index > variant.max {
			variant.max = index
		}
		variant.count++
	}
	if shape.seen == nil {
		shape.seen = make(map[argumentRange]struct{})
	}
	if _, ok := shape.seen[variant]; !ok {
		shape.seen[variant] = struct{}{}
		shape.variants = append(shape.variants, variant)
	}
}

// parameterOrders are the orders of the stub's parameters p<order>, as Joern's method stub creator
// derives them. A single consistent call fixes them; calls that disagree are reconciled to the widest
// range. A method that no call passes an argument to has no parameters.
func (shape *callShape) parameterOrders() []int32 {
	var low, high int32
	found := false
	for _, variant := range shape.variants {
		if variant.count == 0 {
			continue
		}
		if !found || variant.min < low {
			low = variant.min
		}
		if !found || variant.max > high {
			high = variant.max
		}
		found = true
	}
	if !found {
		return nil
	}
	first := int32(1)
	if low <= 0 {
		first = 0
	}
	var orders []int32
	for order := first; order <= high; order++ {
		orders = append(orders, order)
	}
	return orders
}

// addMethodStub adds the stub of an unresolved method as Joern's method stub creator does: the
// method with its signature, a parameter p<n> of type ANY for each argument, an empty block and a
// METHOD_RETURN, all external and without a source position.
func addMethodStub(builder *graph.Builder, full string, shape *callShape) error {
	method, err := builder.AddNode(schema.Method)
	if err != nil {
		return err
	}
	name := shape.name
	if name == "" {
		name = methodShortName(full)
	}
	for property, value := range map[schema.StringProperty]string{
		schema.FullName: full, schema.Name: name, schema.Signature: shape.signature,
		schema.ASTParentType: stubParentType, schema.ASTParentFullName: stubParentFullName,
	} {
		if err := builder.SetString(method, property, value); err != nil {
			return err
		}
	}
	if err := builder.SetByte(method, schema.IsExternal, 1); err != nil {
		return err
	}
	for _, order := range shape.parameterOrders() {
		param, err := builder.AddNode(schema.MethodParameterIn)
		if err != nil {
			return err
		}
		label := "p" + strconv.Itoa(int(order))
		for property, value := range map[schema.StringProperty]string{schema.Name: label, schema.Code: label, schema.TypeFullName: stubAnyType} {
			if err := builder.SetString(param, property, value); err != nil {
				return err
			}
		}
		if err := builder.SetInt(param, schema.Index, order); err != nil {
			return err
		}
		if err := builder.SetUint(param, schema.Order, uint32(order)); err != nil {
			return err
		}
		if err := builder.SetByte(param, schema.EvaluationStrategy, schema.ByValue); err != nil {
			return err
		}
		if err := builder.AddEdge(schema.AST, method, param); err != nil {
			return err
		}
	}
	block, err := builder.AddNode(schema.Block)
	if err != nil {
		return err
	}
	if err := builder.SetString(block, schema.TypeFullName, stubAnyType); err != nil {
		return err
	}
	if err := builder.SetUint(block, schema.Order, 1); err != nil {
		return err
	}
	if err := builder.SetInt(block, schema.ArgumentIndex, 1); err != nil {
		return err
	}
	if err := builder.AddEdge(schema.AST, method, block); err != nil {
		return err
	}
	returned, err := builder.AddNode(schema.MethodReturn)
	if err != nil {
		return err
	}
	if err := builder.SetString(returned, schema.Code, "RET"); err != nil {
		return err
	}
	if err := builder.SetString(returned, schema.TypeFullName, stubAnyType); err != nil {
		return err
	}
	if err := builder.SetUint(returned, schema.Order, 2); err != nil {
		return err
	}
	if err := builder.SetByte(returned, schema.EvaluationStrategy, schema.ByValue); err != nil {
		return err
	}
	return builder.AddEdge(schema.AST, method, returned)
}

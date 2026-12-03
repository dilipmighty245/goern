package passes

import (
	"sort"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

// linkC resolves identifiers and calls of a C graph. An identifier refers to the
// nearest enclosing declaration (a LOCAL declared earlier in an enclosing block,
// a for-loop initializer, a parameter, then a file-level variable of the same
// file, then one of any file); a call refers to every analyzed function of its
// name. Functions are global: static linkage is not modeled.
func (runner *runner) linkC() {
	store, index := runner.store, runner.index
	functions := make(map[string][]schema.NodeID)
	globals := make(map[string][]schema.NodeID)
	for _, method := range index.Methods {
		name := runner.name(method)
		if name == "<global>" {
			for _, node := range index.Members(method) {
				if runner.kind(node) == schema.Local {
					globals[runner.name(node)] = append(globals[runner.name(node)], node)
				}
			}
			continue
		}
		functions[name] = append(functions[name], method)
	}
	cpp := newCppLinker(runner)
	runner.cpp = cpp
	// declared maps a block to the locals it declares, by name.
	declared := make(map[schema.NodeID]map[string]schema.NodeID)
	declarations := func(block schema.NodeID) map[string]schema.NodeID {
		if names, done := declared[block]; done {
			return names
		}
		var names map[string]schema.NodeID
		for _, child := range index.AST(block) {
			if runner.kind(child) == schema.Local {
				if names == nil {
					names = make(map[string]schema.NodeID)
				}
				names[runner.name(child)] = child
			}
		}
		declared[block] = names
		return names
	}
	var lookupFrom func(start schema.NodeID, name string) schema.NodeID
	lookupFrom = func(start schema.NodeID, name string) schema.NodeID {
		child := start
		for parent := index.Parent[child]; parent != 0; child, parent = parent, index.Parent[parent] {
			switch runner.kind(parent) {
			case schema.Block:
				if local := declarations(parent)[name]; local != 0 && store.Uint(local, schema.Order) <= store.Uint(child, schema.Order) {
					return local
				}
			case schema.ControlStructure:
				// A variable declared in a for-loop initializer is visible to the whole loop.
				for _, member := range index.AST(parent) {
					if runner.kind(member) == schema.Block && store.String(member, schema.ParserTypeName) == "for_initializer" {
						if local := declarations(member)[name]; local != 0 {
							return local
						}
					}
				}
			case schema.Method:
				for _, member := range index.AST(parent) {
					if runner.kind(member) == schema.MethodParameterIn && runner.name(member) == name {
						return member
					}
				}
				// A lambda sees what is declared before it in the function it is written in.
				if ref := cpp.lambdaRefs[parent]; ref != 0 {
					return lookupFrom(ref, name)
				}
			}
		}
		candidates := globals[name]
		for _, candidate := range candidates {
			if store.String(candidate, schema.Filename) == store.String(start, schema.Filename) {
				return candidate
			}
		}
		if len(candidates) > 0 {
			return candidates[0]
		}
		return 0
	}
	lookup := func(node schema.NodeID) schema.NodeID { return lookupFrom(node, runner.name(node)) }
	type implicitKey struct {
		method schema.NodeID
		name   string
	}
	implicit := make(map[implicitKey]schema.NodeID)
	first, end := store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		declaration := lookup(node)
		if declaration == 0 {
			// Inside a member function, a name that is no local, parameter or global may
			// be a data member of the class (or of a base): this->name.
			declaration = cpp.member(cpp.enclosingClass(index.Owner[node]), runner.name(node), 0)
		}
		if declaration != 0 {
			runner.refs[node] = declaration
			runner.edge(schema.Ref, node, declaration, 0)
		} else if len(functions[runner.name(node)]) == 0 && index.Owner[node] != 0 {
			// Joern follows a variable by its name, so `x = source(); sink(x)` flows even where x is never
			// declared (a missing header, a macro). The first identifier of the name in the function stands for
			// the variable, with no REF edge, since nothing declares it.
			key := implicitKey{index.Owner[node], runner.name(node)}
			if symbol, ok := implicit[key]; ok {
				runner.refs[node] = symbol
			} else {
				implicit[key] = node
				runner.refs[node] = node
			}
		}
	}
	for _, methods := range functions {
		sort.Slice(methods, func(i, j int) bool { return methods[i] < methods[j] })
	}
	pointers := runner.newPointerAnalysis(functions)
	var pairs []uint64
	first, end = store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		name := runner.name(node)
		if len(name) >= 11 && name[:11] == "<operator>." && name != "<operator>.pointerCall" {
			continue
		}
		if runner.err == nil {
			runner.err = runner.overlay.SetByte(node, schema.Flags, store.Byte(node, schema.Flags)&^(UnknownCall|ModeledCall|NameModeledCall))
		}
		var callees []schema.NodeID
		indirect := false
		switch {
		case name == "<operator>.pointerCall":
			indirect = true
			callees, _ = pointers.resolve(node, index.Argument(node, 0), 0)
		default:
			// A variable of the name, in scope, hides the function: the call goes through it.
			if declaration := runner.hiddenBy(node, lookup); declaration != 0 {
				indirect = true
				callees, _ = pointers.resolve(node, 0, declaration)
			} else {
				callees = cpp.refine(node, functions[name])
			}
		}
		if len(callees) > 0 {
			for _, callee := range callees {
				runner.edge(schema.CallEdge, node, callee, 0)
				pairs = append(pairs, analysis.Pair(node, callee))
			}
			runner.report.ResolvedCalls++
			if indirect {
				runner.report.IndirectCallsResolved++
			}
			if len(callees) == 1 && runner.err == nil {
				runner.err = runner.overlay.SetStringID(node, schema.MethodFullName, store.StringID(callees[0], schema.FullName))
			}
		} else {
			runner.report.UnresolvedCalls++
			if indirect {
				runner.report.IndirectCallsUnresolved++
			}
			if runner.err == nil {
				runner.err = runner.overlay.SetByte(node, schema.Flags, store.Byte(node, schema.Flags)|UnknownCall)
			}
		}
	}
	runner.callees = analysis.BuildRelation(store.NodeCount(), pairs)
}

// hiddenBy is the variable that a call of the same name goes through, if any. A
// call with a receiver, a method call, names a member function, not a variable.
func (runner *runner) hiddenBy(call schema.NodeID, lookup func(schema.NodeID) schema.NodeID) schema.NodeID {
	if runner.index.Argument(call, 0) != 0 {
		return 0
	}
	return lookup(call)
}

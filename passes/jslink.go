package passes

import (
	"sort"
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

// languageJS is the metadata language the JavaScript frontend writes.
const languageJS = "JSSRC"

// linkJS resolves identifiers and calls of a JavaScript graph. An identifier refers to the
// nearest enclosing declaration by name (a local of an enclosing block, a parameter, then the
// scopes of the functions the closure is written in up to the module); declaration order is
// ignored, as var and function declarations are hoisted. A call of a plain name refers to the
// functions the variable of that name is assigned, or else to the functions of that name; x.m(...)
// to every function named m; new A(...) to the constructors named A and the <init> of the classes
// named A. A name shared by more than --max-candidates callees stays unresolved.
func (runner *runner) linkJS() {
	store, index := runner.store, runner.index
	lambdaRefs := make(map[schema.NodeID]schema.NodeID)
	refTarget := make(map[schema.NodeID]schema.NodeID)
	first, end := store.NodeRange(schema.MethodRef)
	for ref := first; ref < end; ref++ {
		cursor := store.Out(ref, schema.Ref)
		for cursor.Next() {
			lambdaRefs[cursor.Node()] = ref
			refTarget[ref] = cursor.Node()
		}
	}
	byName := make(map[string][]schema.NodeID)
	constructors := make(map[string][]schema.NodeID)
	for _, method := range index.Methods {
		name := runner.name(method)
		if strings.HasSuffix(name, ":program") || strings.HasPrefix(name, "<lambda>") {
			continue
		}
		if parent := index.Parent[method]; parent != 0 && runner.kind(parent) == schema.TypeDecl && name == "<init>" {
			constructors[runner.name(parent)] = append(constructors[runner.name(parent)], method)
			continue
		}
		byName[name] = append(byName[name], method)
	}
	for _, list := range byName {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	}
	for _, list := range constructors {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	}
	runner.cpp = &cppLinker{runner: runner, members: make(map[string]map[string]schema.NodeID), bases: make(map[string][]string),
		derived: make(map[string][]string), classOf: make(map[schema.NodeID]string), lambdaRefs: lambdaRefs, arity: make(map[schema.NodeID]arity)}

	declared := make(map[schema.NodeID]map[string]schema.NodeID)
	declarations := func(container schema.NodeID) map[string]schema.NodeID {
		if names, done := declared[container]; done {
			return names
		}
		var names map[string]schema.NodeID
		for _, child := range index.AST(container) {
			if runner.kind(child) == schema.Local {
				if names == nil {
					names = make(map[string]schema.NodeID)
				}
				if _, seen := names[runner.name(child)]; !seen {
					names[runner.name(child)] = child
				}
			}
		}
		declared[container] = names
		return names
	}
	var lookupFrom func(start schema.NodeID, name string) schema.NodeID
	lookupFrom = func(start schema.NodeID, name string) schema.NodeID {
		for parent := index.Parent[start]; parent != 0; parent = index.Parent[parent] {
			switch runner.kind(parent) {
			case schema.Block, schema.ControlStructure, schema.JumpTarget:
				if local := declarations(parent)[name]; local != 0 {
					return local
				}
			case schema.Method:
				for _, member := range index.AST(parent) {
					switch runner.kind(member) {
					case schema.MethodParameterIn, schema.Local:
						if runner.name(member) == name {
							return member
						}
					case schema.Block:
						if local := declarations(member)[name]; local != 0 {
							return local
						}
					}
				}
				if ref := lambdaRefs[parent]; ref != 0 {
					return lookupFrom(ref, name)
				}
			}
		}
		return 0
	}
	first, end = store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if declaration := lookupFrom(node, runner.name(node)); declaration != 0 {
			runner.refs[node] = declaration
			runner.edge(schema.Ref, node, declaration, 0)
		}
	}

	// holders maps a variable to the functions assigned to it: f = function() {...}.
	holders := make(map[schema.NodeID][]schema.NodeID)
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if runner.name(call) != "<operator>.assignment" {
			continue
		}
		target, value := index.Argument(call, 1), index.Argument(call, 2)
		if target == 0 || value == 0 || runner.kind(target) != schema.Identifier || runner.kind(value) != schema.MethodRef {
			continue
		}
		if declaration, method := runner.refs[target], refTarget[value]; declaration != 0 && method != 0 {
			holders[declaration] = append(holders[declaration], method)
		}
	}

	modules := newJSModules(runner)
	var pairs []uint64
	for node := first; node < end; node++ {
		name := runner.name(node)
		construct := name == "<operator>.new"
		if strings.HasPrefix(name, "<operator>.") && !construct {
			continue
		}
		if !construct && runner.err == nil {
			runner.err = runner.overlay.SetByte(node, schema.Flags, store.Byte(node, schema.Flags)&^(UnknownCall|ModeledCall|NameModeledCall))
		}
		var callees []schema.NodeID
		var target schema.NodeID
		if receiver := store.Out(node, schema.Receiver); receiver.Next() {
			target = receiver.Node()
		}
		var binding jsBinding
		bound := false
		switch {
		case construct:
			if target != 0 && runner.kind(target) == schema.Identifier {
				name := runner.name(target)
				if binding, bound = modules.moduleOf(target); bound && binding.imported != "*" && binding.imported != "default" {
					name = binding.imported
				}
				callees = append(callees, constructors[name]...)
				callees = append(callees, byName[name]...)
			}
		case target != 0 && runner.kind(target) == schema.Call && isMemberOperator(runner.name(target)):
			callees = byName[name]
			if object := index.Argument(target, 1); object != 0 {
				binding, bound = modules.moduleOf(object)
			}
		case target != 0 && runner.kind(target) == schema.Identifier:
			if declaration := runner.refs[target]; declaration != 0 && len(holders[declaration]) > 0 {
				callees = holders[declaration]
			} else {
				callees = byName[name]
				if binding, bound = modules.moduleOf(target); bound && binding.imported != "*" && binding.imported != "default" {
					callees = byName[binding.imported]
				}
			}
		default:
			callees = byName[name]
		}
		if bound {
			callees = modules.restrict(dedupeNodes(callees), binding, node)
		}
		callees = dedupeNodes(callees)
		if len(callees) > runner.options.MaxCandidates {
			runner.report.CandidateCapHits++
			callees = nil
		}
		if len(callees) > 0 {
			for _, callee := range callees {
				runner.edge(schema.CallEdge, node, callee, 0)
				pairs = append(pairs, analysis.Pair(node, callee))
			}
			runner.report.ResolvedCalls++
			if len(callees) == 1 && !construct && runner.err == nil {
				runner.err = runner.overlay.SetStringID(node, schema.MethodFullName, store.StringID(callees[0], schema.FullName))
			}
		} else if !construct {
			runner.report.UnresolvedCalls++
			if runner.err == nil {
				runner.err = runner.overlay.SetByte(node, schema.Flags, store.Byte(node, schema.Flags)|UnknownCall)
			}
		}
	}
	runner.callees = analysis.BuildRelation(store.NodeCount(), pairs)
}

// dedupeNodes returns the nodes in order without repeats.
func dedupeNodes(nodes []schema.NodeID) []schema.NodeID {
	if len(nodes) < 2 {
		return nodes
	}
	seen := make(map[schema.NodeID]bool, len(nodes))
	result := nodes[:0:0]
	for _, node := range nodes {
		if !seen[node] {
			seen[node] = true
			result = append(result, node)
		}
	}
	return result
}

var jsLimitations = []string{
	"JavaScript analysis follows Joern's jssrc2cpg lowering and Goern's C passes. It is flow-sensitive for variables and context-sensitive for the calls the linker resolves, and has no type checker: a name is looked up lexically (declaration order is ignored, as var and function declarations are hoisted), and require and import are followed only to relative files of the analyzed sources (not to packages, tsconfig paths or package.json exports).",
	"A call of a plain name resolves to the functions assigned to the variable of that name, or else to the functions of that name in any file; x.m(...) and new A(...) resolve by name alone (every function or method named m, every constructor of a class named A), so a name shared by more than --max-candidates callees stays unresolved. Calls through computed members, callbacks passed as arguments, prototype assignment, call and apply, getters and setters, dynamic code (eval, Function) and modules loaded by a computed require are not resolved. An unresolved call (a library, a builtin, a dependency that is not analyzed) is not a safe verdict: every argument is assumed to flow to its result.",
	"The analysis has no default semantics for JavaScript library calls, as Joern has none. A variable captured by a closure and a module variable used by a function are shared by the functions that use them through context-free heap edges; a property of an object is not shared between aliases of the object, and promises, async ordering, generators, exceptions thrown across calls and the event loop are not modeled.",
}

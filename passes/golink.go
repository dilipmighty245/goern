package passes

import (
	"path"
	"sort"
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

// languageGo is the metadata language the Go frontend writes.
const languageGo = "GOLANG"

// cLikeAccess reports whether member paths are access paths in the sense of
// caccess.go (fields, indexes, dereferences) rather than Python attribute chains.
// Go shares C's algebra: a.f, a[i] and *p; Java's access paths are a.f and a[i]. Go has no -> (a pointer's field is
// written p.f) and the pass keeps no pointer alias map for Go.
func (runner *runner) cLikeAccess() bool {
	return runner.language == languageC || runner.language == languageGo || runner.language == languageJava || runner.language == languageJS
}

// goFunction is what linking needs to know about a function or method.
type goFunction struct {
	receiver   schema.NodeID // the receiver parameter, or zero
	receiverTy string        // base type name of the receiver, "" for a function
	parameters int           // parameters other than the receiver and a variadic one
	variadic   bool
	dir        string // directory of the file: the package
}

// linkGo resolves identifiers and calls of a Go graph, in the order Joern's
// gosrc2cpg and the C linker work: an identifier refers to the nearest enclosing
// declaration (a local declared earlier in an enclosing block, if/for/switch
// header or case clause, a named result, a parameter, the enclosing function of a
// closure), then a package-level variable of its package; a call of a plain name
// refers to the functions of that name in its package (or to the variable of that
// name that holds a function), a call of pkg.f to the functions f of the analyzed
// package with that import path, and a call x.m(...) to the methods m with the
// receiver's type, or, when the type is unknown or an interface, to every method
// m of compatible arity, up to the candidate cap.
func (runner *runner) linkGo() {
	store, index := runner.store, runner.index
	functions := make(map[string][]schema.NodeID)
	methods := make(map[string][]schema.NodeID)
	globals := make(map[string][]schema.NodeID)
	shapes := make(map[schema.NodeID]*goFunction)
	lambdaRefs := make(map[schema.NodeID]schema.NodeID)
	first, end := store.NodeRange(schema.MethodRef)
	for ref := first; ref < end; ref++ {
		cursor := store.Out(ref, schema.Ref)
		for cursor.Next() {
			lambdaRefs[cursor.Node()] = ref
		}
	}
	interfaces := make(map[string]bool)
	types := make(map[string]bool)
	first, end = store.NodeRange(schema.TypeDecl)
	for declaration := first; declaration < end; declaration++ {
		if store.Byte(declaration, schema.IsExternal) != 0 {
			continue
		}
		types[runner.name(declaration)] = true
		if store.String(declaration, schema.ParserTypeName) == "interface" {
			interfaces[runner.name(declaration)] = true
		}
	}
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
		shape := &goFunction{dir: path.Dir(store.String(method, schema.Filename))}
		for _, parameter := range index.AST(method) {
			if runner.kind(parameter) != schema.MethodParameterIn {
				continue
			}
			switch {
			case store.Int(parameter, schema.Index) == 0:
				shape.receiver = parameter
				shape.receiverTy = baseTypeName(store.String(parameter, schema.TypeFullName))
			case store.Byte(parameter, schema.IsVariadic) != 0:
				shape.variadic = true
			default:
				shape.parameters++
			}
		}
		shapes[method] = shape
		switch {
		case strings.HasPrefix(name, "<lambda>"):
		case shape.receiver != 0:
			methods[name] = append(methods[name], method)
		default:
			functions[name] = append(functions[name], method)
		}
	}
	// The closure of a name is looked up in the function it is written in.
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
				names[runner.name(child)] = child
			}
		}
		declared[container] = names
		return names
	}
	var lookupFrom func(start schema.NodeID, name string) schema.NodeID
	lookupFrom = func(start schema.NodeID, name string) schema.NodeID {
		chain := []schema.NodeID{start}
		for parent := index.Parent[start]; parent != 0; parent = index.Parent[parent] {
			chain = append(chain, parent)
		}
		for i := 1; i < len(chain); i++ {
			parent, child := chain[i], chain[i-1]
			switch runner.kind(parent) {
			case schema.Block, schema.ControlStructure, schema.JumpTarget:
				local := declarations(parent)[name]
				if local != 0 && store.Uint(local, schema.Order) <= store.Uint(child, schema.Order) && !runner.goInitializerOf(chain, i-1, name) {
					return local
				}
			case schema.Method:
				for _, member := range index.AST(parent) {
					switch runner.kind(member) {
					case schema.MethodParameterIn, schema.Local:
						if runner.name(member) == name {
							return member
						}
					}
				}
				if ref := lambdaRefs[parent]; ref != 0 {
					return lookupFrom(ref, name)
				}
			}
		}
		dir := path.Dir(store.String(start, schema.Filename))
		for _, candidate := range globals[name] {
			if path.Dir(store.String(candidate, schema.Filename)) == dir {
				return candidate
			}
		}
		return 0
	}
	lookup := func(node schema.NodeID) schema.NodeID { return lookupFrom(node, runner.name(node)) }
	first, end = store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if declaration := lookup(node); declaration != 0 {
			runner.refs[node] = declaration
			runner.edge(schema.Ref, node, declaration, 0)
		}
	}
	for _, list := range functions {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	}
	for _, list := range methods {
		sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	}
	pointers := runner.newPointerAnalysis(functions)
	// A field of a struct literal is a store into the field of that name.
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if runner.name(call) != "<operator>.keyValue" {
			continue
		}
		if key := index.Argument(call, 1); key != 0 && runner.kind(key) == schema.FieldIdentifier {
			pointers.fields[runner.name(key)] = append(pointers.fields[runner.name(key)], index.Argument(call, 2))
		}
	}
	var pairs []uint64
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
		receiver := index.Argument(node, 0)
		switch {
		case name == "<operator>.pointerCall":
			indirect = true
			callees, _ = pointers.resolve(node, receiver, 0)
		case receiver != 0:
			callees = runner.goMethodCandidates(node, receiver, methods[name], shapes, interfaces, types)
			if len(callees) == 0 && len(methods[name]) == 0 {
				// A field that holds a function: x.handler(a).
				callees, indirect = runner.goFieldCall(node, name, pointers)
			}
		case store.String(node, schema.MethodFullName) != "":
			// pkg.f(a): the analyzed package with that import path, if any.
			importPath := strings.TrimSuffix(store.String(node, schema.MethodFullName), "."+name)
			for _, candidate := range functions[name] {
				if dir := shapes[candidate].dir; dir != "." && (importPath == dir || strings.HasSuffix(importPath, "/"+dir)) {
					callees = append(callees, candidate)
				}
			}
			callees = runner.goArity(node, callees, shapes)
		default:
			if declaration := lookup(node); declaration != 0 {
				// A variable of the name in scope holds the function: f := func(...) {...}; f(a).
				indirect = true
				callees, _ = pointers.resolve(node, 0, declaration)
			} else {
				dir := path.Dir(store.String(node, schema.Filename))
				for _, candidate := range functions[name] {
					if shapes[candidate].dir == dir {
						callees = append(callees, candidate)
					}
				}
				callees = runner.goArity(node, callees, shapes)
			}
		}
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

// goInitializerOf reports whether the identifier at the bottom of the chain is
// inside the initializer of the declaration that declares name, as the second x in
// "x := x + 1", which refers to the outer x. at is the index in the chain of the
// statement that is a child of the scope being searched.
func (runner *runner) goInitializerOf(chain []schema.NodeID, at int, name string) bool {
	statement := chain[at]
	if runner.kind(statement) == schema.Block && runner.store.String(statement, schema.CanonicalName) == "multi_assign" && at >= 2 {
		// x, y := y, x: every right side is evaluated before either is declared.
		if runner.store.Int(chain[at-2], schema.ArgumentIndex) < 2 {
			return false
		}
		for _, call := range runner.index.AST(statement) {
			if runner.goDefines(call, name) {
				return true
			}
		}
		return false
	}
	return at >= 1 && runner.goDefines(statement, name) && runner.store.Int(chain[at-1], schema.ArgumentIndex) >= 2
}

// goDefines reports whether a call is a declaring assignment (:=, var) of name.
func (runner *runner) goDefines(call schema.NodeID, name string) bool {
	if runner.kind(call) != schema.Call || runner.store.String(call, schema.CanonicalName) != "define" {
		return false
	}
	target := runner.index.Argument(call, 1)
	switch {
	case runner.kind(target) == schema.Identifier:
		return runner.name(target) == name
	case runner.name(target) == "<operator>.tuple_pattern":
		for _, member := range runner.index.AST(target) {
			if runner.kind(member) == schema.Identifier && runner.name(member) == name {
				return true
			}
		}
	}
	return false
}

// baseTypeName reduces a declared type such as "*pkg.Box[int]" to the name Box.
func baseTypeName(text string) string {
	text = strings.TrimLeft(text, "*&")
	if cut := strings.IndexByte(text, '['); cut == 0 {
		return "" // a slice, array or map
	} else if cut > 0 {
		text = text[:cut]
	}
	if dot := strings.LastIndexByte(text, '.'); dot >= 0 {
		text = text[dot+1:]
	}
	if strings.ContainsAny(text, " (){}<-") {
		return ""
	}
	return text
}

// goArity keeps the functions that can be called with the call's number of
// arguments. The exception is a call with one argument that is itself a call,
// f(g()), which may spread the results of g over the parameters: nothing is
// rejected there.
func (runner *runner) goArity(call schema.NodeID, candidates []schema.NodeID, shapes map[schema.NodeID]*goFunction) []schema.NodeID {
	arguments := 0
	var only schema.NodeID
	for _, argument := range runner.index.Arguments(call) {
		if runner.store.Int(argument, schema.ArgumentIndex) >= 1 {
			arguments++
			only = argument
		}
	}
	if arguments == 1 && runner.kind(only) == schema.Call && !strings.HasPrefix(runner.name(only), "<operator>.") {
		return candidates
	}
	var kept []schema.NodeID
	for _, candidate := range candidates {
		shape := shapes[candidate]
		if arguments == shape.parameters || (shape.variadic && arguments >= shape.parameters) {
			kept = append(kept, candidate)
		}
	}
	return kept
}

// goMethodCandidates are the methods a call x.m(...) can run: those of the name and
// arity, narrowed to the receiver's declared type when it names an analyzed type
// that is not an interface and has the method. Without a declared type, or for an
// interface, every method of the name is a candidate (an implementation is not
// checked against the interface).
func (runner *runner) goMethodCandidates(call, receiver schema.NodeID, candidates []schema.NodeID, shapes map[schema.NodeID]*goFunction, interfaces, types map[string]bool) []schema.NodeID {
	if len(candidates) == 0 {
		return nil
	}
	candidates = runner.goArity(call, candidates, shapes)
	if declaration := runner.refs[receiver]; declaration != 0 {
		if class := baseTypeName(runner.store.String(declaration, schema.TypeFullName)); class != "" && types[class] && !interfaces[class] {
			var kept []schema.NodeID
			for _, candidate := range candidates {
				if shapes[candidate].receiverTy == class {
					kept = append(kept, candidate)
				}
			}
			if len(kept) > 0 {
				return kept
			}
		}
	}
	return candidates
}

// goFieldCall resolves a call x.f(...) of a struct field that holds a function by
// the values stored into fields of that name.
func (runner *runner) goFieldCall(call schema.NodeID, name string, pointers *pointerAnalysis) ([]schema.NodeID, bool) {
	pointers.work, pointers.exhausted = queryWork, false
	set, _ := pointers.fieldOf(name, 0, make(map[schema.NodeID]bool))
	arguments := 0
	for _, argument := range runner.index.Arguments(call) {
		if runner.store.Int(argument, schema.ArgumentIndex) >= 1 {
			arguments++
		}
	}
	var callees []schema.NodeID
	seen := make(map[schema.NodeID]bool)
	for _, method := range set {
		if !seen[method] && pointers.compatible(method, arguments) {
			seen[method] = true
			callees = append(callees, method)
		}
	}
	sort.Slice(callees, func(i, j int) bool { return callees[i] < callees[j] })
	return callees, len(callees) > 0
}

// goSendTargets are what a channel send defines: the channel variable (or a member
// path of one), which the sent value flows into, so that a later receive from the
// channel sees it.
func (runner *runner) goSendTargets(call schema.NodeID) []schema.NodeID {
	channel := runner.index.Argument(call, 1)
	if channel == 0 {
		return nil
	}
	if _, _, ok := runner.memberPath(channel); ok {
		return []schema.NodeID{channel}
	}
	if runner.kind(channel) == schema.Identifier {
		switch runner.kind(runner.refs[channel]) {
		case schema.Local, schema.MethodParameterIn:
			return []schema.NodeID{channel}
		}
	}
	return nil
}

// goValueEdges adds the edges of the Go operators that need more than the default
// "every argument flows to the result". It reports whether the call is done.
func (runner *runner) goValueEdges(call schema.NodeID) bool {
	if runner.name(call) != "<operator>.send" {
		return false
	}
	// ch <- v: the value is stored into the channel.
	value := runner.index.Argument(call, 2)
	for _, target := range runner.goSendTargets(call) {
		runner.edge(schema.ReachingDef, value, target, 0)
	}
	runner.edge(schema.ReachingDef, value, call, 0)
	return true
}

var goLimitations = []string{
	"Go analysis follows Joern's gosrc2cpg lowering and Goern's C passes. It is flow-sensitive for local variables and context-sensitive for the calls the linker resolves, and has no type checker: types are read only where the syntax states them (a declared type, a composite literal, new(T), a parameter, a receiver). The Go compiler is not run, so a package whose name differs from the last element of its import path, build tags, cgo, generated code that is not on disk and dot imports are not followed.",
	"Following Joern, a variable is defined by assignment and by being an argument of a call, and an access path (x.f, a[i], *p) is defined by a store into it; a use sees the definitions of the variable, of the same path, of a path that contains it and of a path inside it, unless it is only the base of a longer path. Passing &x defines x, and the receiver of a method call is argument 0 and defined by the call, so a method that stores into its receiver or a parameter that is a pointer, slice, map or struct is seen at the call site. There is no pointer alias map for Go (p := &s; p.f = v does not reach s.f), and a value receiver is treated like a pointer receiver.",
	"A call of a plain name resolves to the functions of that name in its package, pkg.f to the analyzed package with that import path, x.m to the methods named m of compatible arity narrowed to the receiver's declared type, and for an interface or an unknown type to every method of that name; a name shared by more than --max-candidates callees stays unresolved. Closures are functions values: a call through a variable, a parameter, a struct field or a function literal is resolved by following the function values that reach it, within a work bound. Method values (x.m passed unbound), promoted methods of embedded fields, generics instantiations by type and calls through interface embedding are not resolved. An unresolved call (the standard library, a dependency that is not analyzed, a builtin such as append or copy) is not a safe verdict: every argument is assumed to flow to its identifier arguments and to its result, and a path through such an assumption reports it. Joern has no semantics for Go calls either.",
	"Multiple results are one value: a call's result is the union of what every return statement returns, so a, b := f() defines both from everything f returns (Joern's gosrc2cpg drops all but the first variable). Parallel assignment evaluates every right side first. A deferred or started call is placed where the statement is (its arguments are evaluated there, its body is not delayed to the function's exit or run concurrently), and a send defines the channel variable that a receive reads. Package-level variables and closure captures are shared by the functions that use them through context-free heap edges; struct fields are not shared between instances, goroutines, panics, recover and select ordering are not modeled, and a store to a member path inside a tuple assignment (x.f, err = g()) is not a definition.",
}

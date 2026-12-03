package passes

import (
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

// target is what a call expression provably denotes: the methods that may
// receive control, and the classes when the expression constructs instances.
// Every callee is a possible target of the one call; a call with several callees
// is a multi-candidate dispatch, and the call is resolved only when every
// candidate is proven. Both slices are sorted and must not be modified.
type target struct{ callees, classes []schema.NodeID }

func (value target) empty() bool { return len(value.callees) == 0 && len(value.classes) == 0 }

// has reports whether a method is one of the candidates.
func (value target) has(method schema.NodeID) bool {
	for _, callee := range value.callees {
		if callee == method {
			return true
		}
	}
	return false
}

// hasClass reports whether a class is one of the constructed classes.
func (value target) hasClass(class schema.NodeID) bool {
	for _, constructed := range value.classes {
		if constructed == class {
			return true
		}
	}
	return false
}

// cycleState follows the computations that run inside one another. A parameter
// whose callers are only known through itself (see parameterTypes) is open while
// it is computed, and every value that was derived from its provisional set is
// valid for that round only. lowest is the shallowest open parameter that the
// current computation read, and noCycle when it read none.
type cycleState struct {
	depth  int
	lowest int
}

const noCycle = int(^uint(0) >> 1)

func newCycleState() *cycleState { return &cycleState{lowest: noCycle} }

// read records that the running computation depends on the open parameter at
// the given depth.
func (state *cycleState) read(depth int) {
	if depth < state.lowest {
		state.lowest = depth
	}
}

// track runs a computation one level deeper and also reports whether its value
// may be cached: it must not depend on a parameter that is still open.
func track[Value any](state *cycleState, compute func() Value) (Value, bool) {
	depth := state.depth
	saved := state.lowest
	state.depth++
	state.lowest = noCycle
	value := compute()
	state.depth--
	own := state.lowest
	state.lowest = min(saved, own)
	return value, own >= depth
}

// memo caches one value per key. A key that is requested while it is still
// being computed yields the zero value, so every dependency cycle resolves to
// "unknown" instead of recursing. A value that depends on an open parameter is
// returned but not cached.
type memo[Key comparable, Value any] struct {
	done  map[Key]Value
	busy  map[Key]bool
	state *cycleState
}

func newMemo[Key comparable, Value any](state *cycleState) memo[Key, Value] {
	return memo[Key, Value]{done: make(map[Key]Value), busy: make(map[Key]bool), state: state}
}

func (cache *memo[Key, Value]) get(key Key, compute func() Value) Value {
	if value, ok := cache.done[key]; ok {
		return value
	}
	var zero Value
	if cache.busy[key] {
		return zero
	}
	cache.busy[key] = true
	value, cacheable := track(cache.state, compute)
	delete(cache.busy, key)
	if cacheable {
		cache.done[key] = value
	}
	return value
}

// resolver derives call targets and receiver classes from source facts only:
// constructor calls, the single provable return class of a function, the
// __enter__ protocol of with-as bindings, and aliases of those values. A
// variable has a class only when every definition in its scope agrees on it;
// any disagreement, unknown definition or dependency cycle leaves it unknown.
// The bounded heap model in heap.go adds attribute, dict-element and parameter
// classes under a closed-world assumption.
type resolver struct {
	runner       *runner
	declarations map[symbolKey]schema.NodeID
	methods      map[symbolKey]schema.NodeID
	classMethods map[symbolKey]schema.NodeID
	classes      map[symbolKey]schema.NodeID
	modules      map[string]schema.NodeID
	imports      map[symbolKey]imported
	definitions  map[schema.NodeID][]schema.NodeID
	opaque       map[schema.NodeID]bool
	targets      memo[schema.NodeID, target]
	variables    memo[schema.NodeID, classSet]
	returns      memo[schema.NodeID, classSet]
	uses         memo[schema.NodeID, classSet]
	cycles       *cycleState
	open         map[schema.NodeID]*parameterFrame
	assumed      int
	reasons      map[schema.NodeID]blocker // non-nil only while diagnosing
	// capHits counts the class unions dropped for exceeding maxCandidates, capLargest
	// is the size of the largest, and selfOverflows counts the self calls whose set
	// of overriding methods exceeded it.
	capHits, capLargest, selfOverflows int
	limit                              int // the cap on a class set, Options.MaxCandidates
	// predecessors is the reverse CFG, built on first use by reachingDefinitions.
	predecessors    analysis.Relation
	hasPredecessors bool
	heap
}

func newResolver(runner *runner) *resolver {
	state := newCycleState()
	return &resolver{limit: runner.options.MaxCandidates, runner: runner, definitions: make(map[schema.NodeID][]schema.NodeID),
		opaque: make(map[schema.NodeID]bool), targets: newMemo[schema.NodeID, target](state),
		variables: newMemo[schema.NodeID, classSet](state), returns: newMemo[schema.NodeID, classSet](state),
		uses: newMemo[schema.NodeID, classSet](state), cycles: state,
		open: make(map[schema.NodeID]*parameterFrame), heap: newHeap(state)}
}

// collectDefinitions records, per declaration, the plain assignments that
// define it, and the for loops that bind it. Definitions the resolver cannot
// evaluate (augmented assignment and destructuring) make the declaration opaque.
func (res *resolver) collectDefinitions() {
	runner := res.runner
	first, end := runner.store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		name := runner.name(node)
		if !strings.HasPrefix(name, "<operator>.assignment") {
			continue
		}
		left := runner.index.Argument(node, 1)
		if runner.kind(left) == schema.Identifier && name == "<operator>.assignment" {
			if declaration := runner.refs[left]; declaration != 0 {
				res.definitions[declaration] = append(res.definitions[declaration], node)
			}
			continue
		}
		res.markOpaque(left)
	}
	first, end = runner.store.NodeRange(schema.ControlStructure)
	for node := first; node < end; node++ {
		if runner.store.String(node, schema.ControlStructureType) == "FOR" {
			if children := runner.index.AST(node); len(children) > 0 {
				for _, identifier := range runner.patternIdentifiers(children[0]) {
					if declaration := runner.refs[identifier]; declaration != 0 {
						res.definitions[declaration] = append(res.definitions[declaration], node)
					}
				}
			}
		}
	}
	res.collectHeap()
}

func (res *resolver) markOpaque(pattern schema.NodeID) {
	for _, identifier := range res.runner.patternIdentifiers(pattern) {
		if declaration := res.runner.refs[identifier]; declaration != 0 {
			res.opaque[declaration] = true
		}
	}
}

// exported resolves a name defined by, or re-exported from, a module.
func (res *resolver) exported(module, name string, depth int) target {
	if depth > 32 {
		return target{}
	}
	owner := res.modules[module]
	if owner == 0 {
		return target{}
	}
	if method := res.methods[symbolKey{owner, name}]; method != 0 {
		return target{callees: []schema.NodeID{method}}
	}
	if class := res.classes[symbolKey{owner, name}]; class != 0 {
		return res.constructor([]schema.NodeID{class})
	}
	if item, ok := res.imports[symbolKey{owner, name}]; ok && item.name != "" {
		return res.exported(item.module, item.name, depth+1)
	}
	return target{}
}

func (res *resolver) importedName(method schema.NodeID, name string) (imported, bool) {
	for scope, depth := method, 0; scope != 0 && depth < 512; scope, depth = res.runner.index.Lexical[scope], depth+1 {
		if item, ok := res.imports[symbolKey{scope, name}]; ok {
			return item, true
		}
		if res.declarations[symbolKey{scope, name}] != 0 {
			return imported{}, false
		}
	}
	return imported{}, false
}

// moduleOf reports the module that an import binding names. "import pkg" and
// "from pkg import submodule" both bind a module; the second only when the
// package does not define an attribute of the same name.
func (res *resolver) moduleOf(item imported) (string, bool) {
	if item.name == "" {
		return item.module, true
	}
	module := strings.Trim(item.module+"."+item.name, ".")
	if res.modules[module] == 0 {
		return "", false
	}
	if owner := res.modules[item.module]; owner != 0 {
		key := symbolKey{owner, item.name}
		if res.methods[key] != 0 || res.classes[key] != 0 {
			return "", false
		}
		if _, ok := res.imports[key]; ok {
			return "", false
		}
	}
	return module, true
}

func (res *resolver) resolveClass(method schema.NodeID, name string) schema.NodeID {
	for scope, depth := method, 0; scope != 0 && depth < 512; scope, depth = res.runner.index.Lexical[scope], depth+1 {
		if class := res.classes[symbolKey{scope, name}]; class != 0 {
			return class
		}
	}
	return 0
}

// constructor is the target of a call that builds an instance of one of the
// classes. The callees are the __init__ methods, but only when every class has
// one: a partial list would hide the classes that run no analyzed initializer
// from the conservative argument-to-result flow of unresolved calls.
func (res *resolver) constructor(classes []schema.NodeID) target {
	classes = sortedUnique(append([]schema.NodeID(nil), classes...))
	var callees []schema.NodeID
	complete := len(classes) > 0
	for _, class := range classes {
		initializer := res.methodOf(class, "__init__")
		if initializer == 0 {
			complete = false
			break
		}
		callees = append(callees, initializer)
	}
	if !complete {
		callees = nil
	}
	return target{callees: sortedUnique(callees), classes: classes}
}

// methodsOn looks a method up on every class. It gives up (nil) when any class
// does not provably define it, because the call could then reach something else.
func (res *resolver) methodsOn(classes []schema.NodeID, name string) []schema.NodeID {
	var callees []schema.NodeID
	for _, class := range classes {
		callee := res.methodOf(class, name)
		if callee == 0 {
			return nil
		}
		callees = append(callees, callee)
	}
	return sortedUnique(callees)
}

func isIdentifier(name string) bool {
	for i, character := range name {
		letter := character == '_' || (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			character > 127
		if !letter && (i == 0 || character < '0' || character > '9') {
			return false
		}
	}
	return name != ""
}

// target resolves the callees of an ordinary call and, for constructor calls,
// the constructed classes.
func (res *resolver) target(call schema.NodeID) target {
	return res.targets.get(call, func() target { return res.computeTarget(call) })
}

func (res *resolver) computeTarget(call schema.NodeID) target {
	runner := res.runner
	index := runner.index
	name, method := runner.name(call), index.Owner[call]
	receiver := index.Argument(call, 0)
	if receiver == 0 {
		return res.plainTarget(name, method)
	}
	if !isIdentifier(name) {
		if classes := res.typesOf(receiver); classes.objects() {
			return res.constructor(classes.classes())
		}
		return target{}
	}
	var result target
	if runner.kind(receiver) == schema.Identifier {
		if item, ok := res.importedName(method, runner.name(receiver)); ok {
			if module, isModule := res.moduleOf(item); isModule {
				result = res.exported(module, name, 0)
			}
		}
	}
	if classes := res.typesOf(receiver); classes.instances() {
		if callees := res.methodsOn(classes.classes(), name); len(callees) > 0 {
			result = target{callees: callees}
		}
	}
	if runner.kind(receiver) == schema.Identifier {
		receiverName := runner.name(receiver)
		if receiverName == "self" || receiverName == "cls" {
			if parent := index.Parent[method]; runner.kind(parent) == schema.TypeDecl {
				callees, overflow := res.overridesOf(parent, name)
				if overflow {
					result = target{}
				} else if len(callees) > 0 {
					result = target{callees: callees}
				}
			}
		}
		if class := res.resolveClass(method, receiverName); class != 0 {
			if callee := res.methodOf(class, name); callee != 0 {
				result = target{callees: []schema.NodeID{callee}}
			}
		}
	}
	if runner.kind(receiver) == schema.Call {
		if callee := res.superMethod(receiver, name); callee != 0 {
			result = target{callees: []schema.NodeID{callee}}
		}
	}
	return result
}

// plainTarget resolves a call of a bare name: an imported function or class, a
// function or class of an enclosing scope, or a local that holds class objects.
func (res *resolver) plainTarget(name string, method schema.NodeID) target {
	index := res.runner.index
	for scope, depth := method, 0; scope != 0 && depth < 512; scope, depth = index.Lexical[scope], depth+1 {
		if declaration := res.declarations[symbolKey{scope, name}]; declaration != 0 {
			if item, ok := res.imports[symbolKey{scope, name}]; ok {
				return res.exported(item.module, item.name, 0)
			}
			if classes := res.variableTypes(declaration); classes.objects() {
				return res.constructor(classes.classes())
			}
			return target{}
		}
		if candidate := res.methods[symbolKey{scope, name}]; candidate != 0 {
			return target{callees: []schema.NodeID{candidate}}
		}
		if class := res.classes[symbolKey{scope, name}]; class != 0 {
			return res.constructor([]schema.NodeID{class})
		}
	}
	return target{}
}

// overridesOf lists the methods that "self.name()" may run inside a method of
// class: the one it inherits, and every override in an analyzed subclass, since
// self may be an instance of any of them. The second result is true when there
// are more of them than the cap: they are not enumerated and the call must stay
// unresolved, not be resolved to the one method of the enclosing class.
func (res *resolver) overridesOf(class schema.NodeID, name string) ([]schema.NodeID, bool) {
	primary := res.methodOf(class, name)
	if primary == 0 {
		return nil, false
	}
	callees := []schema.NodeID{primary}
	for _, subclass := range res.subclassesOf(class) {
		if callee := res.methodOf(subclass, name); callee != 0 {
			callees = append(callees, callee)
		}
	}
	callees = sortedUnique(callees)
	if len(callees) > res.limit {
		res.selfOverflows++
		return nil, true
	}
	return callees, false
}

// superMethod resolves "super().name()" and "super(Class, self).name()" inside a
// method of a class with exactly one base: the lookup starts above the class.
// A base that is not an analyzed class leaves the call unresolved.
func (res *resolver) superMethod(receiver schema.NodeID, name string) schema.NodeID {
	runner := res.runner
	index := runner.index
	if runner.name(receiver) != "super" || index.Argument(receiver, 0) != 0 {
		return 0
	}
	method := index.Owner[receiver]
	class := index.Parent[method]
	if runner.kind(class) != schema.TypeDecl {
		return 0
	}
	arguments := index.Arguments(receiver)
	if len(arguments) != 0 {
		first, second := index.Argument(receiver, 1), index.Argument(receiver, 2)
		if len(arguments) != 2 || first == 0 || second == 0 || runner.kind(first) != schema.Identifier ||
			runner.kind(second) != schema.Identifier || res.resolveClass(method, runner.name(first)) != class ||
			runner.name(second) != runner.name(res.firstParameter(method)) {
			return 0
		}
	}
	bases := 0
	for _, child := range index.AST(class) {
		if runner.kind(child) == schema.TypeRef && baseName(runner.store.String(child, schema.TypeFullName)) != "object" {
			bases++
		}
	}
	if bases != 1 {
		return 0
	}
	return res.methodBases(class, name, 0)
}

func (res *resolver) firstParameter(method schema.NodeID) schema.NodeID {
	for _, member := range res.runner.index.AST(method) {
		if res.runner.kind(member) == schema.MethodParameterIn && res.runner.store.Int(member, schema.Index) == 0 {
			return member
		}
	}
	return 0
}

// typeOf returns the class of the value an expression evaluates to, or zero
// when that class is not one provable instance class.
func (res *resolver) typeOf(expression schema.NodeID) schema.NodeID {
	return res.typesOf(expression).single()
}

// typesOf returns every class the expression may be an instance of (or, with the
// classObject bit, every class it may be). A nil result means nothing is proven.
func (res *resolver) typesOf(expression schema.NodeID) classSet {
	if expression == 0 {
		return nil
	}
	runner := res.runner
	switch runner.kind(expression) {
	case schema.Identifier:
		if declaration := runner.refs[expression]; declaration != 0 {
			return res.usedTypes(expression, declaration)
		}
		if class := res.resolveClass(runner.index.Owner[expression], runner.name(expression)); class != 0 {
			return singleton(class | classObject)
		}
	case schema.Call:
		if runner.name(expression) == "<operator>.assignment" {
			return res.typesOf(runner.index.Argument(expression, 2))
		}
		if types := res.readTypes(expression); types != nil || strings.HasPrefix(runner.name(expression), "<operator>.") {
			return types
		}
		resolved := res.target(expression)
		if len(resolved.classes) > 0 {
			return res.union(singletonSets(resolved.classes)...)
		}
		return res.returnsOf(resolved.callees)
	}
	return nil
}

func singletonSets(classes []schema.NodeID) []classSet {
	sets := make([]classSet, len(classes))
	for i, class := range classes {
		sets[i] = singleton(class)
	}
	return sets
}

// returnsOf is the union of what every callee returns.
func (res *resolver) returnsOf(callees []schema.NodeID) classSet {
	if len(callees) == 0 {
		return nil
	}
	sets := make([]classSet, len(callees))
	for i, callee := range callees {
		sets[i] = res.returnTypes(callee)
	}
	return res.union(sets...)
}

func (res *resolver) variableTypes(declaration schema.NodeID) classSet {
	if declaration == 0 || res.opaque[declaration] {
		return nil
	}
	if frame := res.open[declaration]; frame != nil {
		return res.readOpen(frame)
	}
	return res.variables.get(declaration, func() classSet {
		runner := res.runner
		defining := res.definitions[declaration]
		switch runner.kind(declaration) {
		case schema.MethodParameterIn:
			method := runner.index.Owner[declaration]
			if len(defining) == 0 && runner.store.Int(declaration, schema.Index) == 0 &&
				runner.name(declaration) != "cls" && runner.kind(runner.index.Parent[method]) == schema.TypeDecl {
				return singleton(runner.index.Parent[method])
			}
			if len(defining) == 0 {
				return res.parameterTypes(declaration)
			}
			return nil
		case schema.Local:
			if runner.store.String(declaration, schema.ParserTypeName) == "import_binding" {
				return res.importedClass(declaration)
			}
		default:
			return nil
		}
		sets := make([]classSet, 0, len(defining))
		for _, assignment := range defining {
			set := res.definitionTypes(assignment, declaration)
			if set == nil {
				return nil
			}
			sets = append(sets, set)
		}
		return res.union(sets...)
	})
}

// importedClass types a name bound by "from module import Class" as that class
// object, unless the name is assigned again.
func (res *resolver) importedClass(declaration schema.NodeID) classSet {
	runner := res.runner
	item, ok := res.imports[symbolKey{runner.index.Owner[declaration], runner.name(declaration)}]
	if !ok || item.name == "" || len(res.definitions[declaration]) > 0 {
		return nil
	}
	if resolved := res.exported(item.module, item.name, 0); len(resolved.classes) == 1 {
		return singleton(resolved.classes[0] | classObject)
	}
	return nil
}

// definitionTypes is the set of classes that an assignment stores. A with-as
// binding stores what __enter__ returns, which is the manager itself only when
// __enter__ says so.
func (res *resolver) definitionTypes(assignment, declaration schema.NodeID) classSet {
	runner := res.runner
	if runner.kind(assignment) == schema.ControlStructure {
		return res.forDefinitionType(assignment, declaration)
	}
	classes := res.typesOf(runner.index.Argument(assignment, 2))
	switch runner.store.String(assignment, schema.ParserTypeName) {
	case "async_with_item":
		return nil
	case "with_item":
		if !classes.instances() {
			return nil
		}
		entered := make([]schema.NodeID, 0, len(classes))
		for _, class := range classes {
			enter := res.methodOf(class, "__enter__")
			if enter == 0 {
				return nil
			}
			entered = append(entered, enter)
		}
		return res.returnsOf(sortedUnique(entered))
	}
	return classes
}

// returnTypes is the union of the classes that the return statements of a method
// yield. Async functions, generators and bare returns have none.
func (res *resolver) returnTypes(method schema.NodeID) classSet {
	if method == 0 {
		return nil
	}
	return res.returns.get(method, func() classSet {
		runner := res.runner
		if strings.HasPrefix(runner.store.String(method, schema.Code), "async") {
			return nil
		}
		var sets []classSet
		for _, node := range runner.index.Members(method) {
			switch runner.kind(node) {
			case schema.Return:
				children := runner.index.AST(node)
				if len(children) == 0 {
					return nil
				}
				set := res.typesOf(children[0])
				if set == nil {
					return nil
				}
				sets = append(sets, set)
			case schema.ControlStructure, schema.Unknown:
				parser := runner.store.String(node, schema.ParserTypeName)
				if parser == "yield" || parser == "yield_statement" {
					return nil
				}
			}
		}
		return res.union(sets...)
	})
}

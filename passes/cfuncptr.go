package passes

import (
	"sort"
	"strings"

	"goern/cpg/schema"
)

// pointerAnalysis resolves the calls of a C program that go through a function
// pointer. Joern leaves them unresolved; Goern follows the function values that
// reach the pointer: a variable's assignments and initializers, the values stored
// into a struct field of that name or into an array, and, for a parameter, the
// arguments of the calls that name its function. A pointer whose origin cannot be
// followed is any address-taken function of a compatible arity, and more
// candidates than the cap leave the call unresolved, as in the Python dispatch.
type pointerAnalysis struct {
	runner    *runner
	functions map[string][]schema.NodeID
	// taken are the functions used as values somewhere, sorted.
	taken []schema.NodeID
	// assigned maps a variable to the values assigned to it, initializers included.
	assigned map[schema.NodeID][]schema.NodeID
	// elements maps an array variable to the values stored into its elements.
	elements map[schema.NodeID][]schema.NodeID
	// fields maps a field name to the values stored into a field of that name.
	fields map[string][]schema.NodeID
	// callers maps a function to the calls that name it.
	callers map[schema.NodeID][]schema.NodeID
	limit   int

	// fieldValues and declaredValues memoize what the values of a field or a variable
	// are: they do not depend on which call asks. inProgress breaks cycles, and a
	// result computed while a cycle was cut is not kept, since it may be incomplete.
	fieldValues    map[string]*pointerValues
	declaredValues map[schema.NodeID]*pointerValues
	inProgress     map[string]bool
	cuts           int
	// work is what the current query may still spend: the origin of a function
	// value is followed through variables, parameters and every caller, and in a
	// large program that is not bounded by anything else. A query that runs out
	// leaves its value inexact, which the arity fallback and the cap then handle.
	work      int
	exhausted bool
}

// queryWork is the number of expressions one call site's pointer query may visit.
const queryWork = 20000

type pointerValues struct {
	set   []schema.NodeID
	exact bool
}

func (runner *runner) newPointerAnalysis(functions map[string][]schema.NodeID) *pointerAnalysis {
	a := &pointerAnalysis{
		runner: runner, functions: functions,
		assigned: make(map[schema.NodeID][]schema.NodeID), elements: make(map[schema.NodeID][]schema.NodeID),
		fields: make(map[string][]schema.NodeID), callers: make(map[schema.NodeID][]schema.NodeID),
		limit:       runner.options.MaxCandidates,
		fieldValues: make(map[string]*pointerValues), declaredValues: make(map[schema.NodeID]*pointerValues),
		inProgress: make(map[string]bool),
	}
	store, index := runner.store, runner.index
	taken := make(map[schema.NodeID]bool)
	first, end := store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if runner.refs[node] == 0 {
			for _, method := range functions[runner.name(node)] {
				taken[method] = true
			}
		}
	}
	for method := range taken {
		a.taken = append(a.taken, method)
	}
	sort.Slice(a.taken, func(i, j int) bool { return a.taken[i] < a.taken[j] })
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		name := runner.name(call)
		if !strings.HasPrefix(name, "<operator>.") {
			for _, method := range functions[name] {
				a.callers[method] = append(a.callers[method], call)
			}
			continue
		}
		if name != "<operator>.assignment" {
			continue
		}
		target, value := index.Argument(call, 1), index.Argument(call, 2)
		switch {
		case runner.kind(target) == schema.Identifier:
			if declaration := runner.refs[target]; declaration != 0 {
				a.assigned[declaration] = append(a.assigned[declaration], value)
			}
		case runner.kind(target) == schema.FieldIdentifier:
			a.fields[runner.name(target)] = append(a.fields[runner.name(target)], value)
		case runner.kind(target) == schema.Call && isMemberOperator(runner.name(target)):
			switch runner.name(target) {
			case "<operator>.fieldAccess", "<operator>.indirectFieldAccess":
				if member := index.Argument(target, 2); member != 0 {
					a.fields[runner.name(member)] = append(a.fields[runner.name(member)], value)
				}
			case "<operator>.indexAccess", "<operator>.indirectIndexAccess":
				if root := runner.memberRoot(target); root != 0 {
					a.elements[root] = append(a.elements[root], value)
				}
			}
		}
	}
	return a
}

// values are the functions a function-valued expression may hold. exact is false
// when some origin of the value could not be followed.
func (a *pointerAnalysis) values(expression schema.NodeID, depth int, seen map[schema.NodeID]bool) (set []schema.NodeID, exact bool) {
	runner, index := a.runner, a.runner.index
	if expression == 0 || depth > 8 {
		return nil, false
	}
	if a.work--; a.work < 0 {
		a.exhausted = true
		return nil, false
	}
	switch runner.kind(expression) {
	case schema.MethodRef:
		// A lambda expression is the function it creates.
		var methods []schema.NodeID
		cursor := runner.store.Out(expression, schema.Ref)
		for cursor.Next() {
			methods = append(methods, cursor.Node())
		}
		return methods, len(methods) > 0
	case schema.Identifier:
		declaration := runner.refs[expression]
		if declaration == 0 {
			if methods := a.functions[runner.name(expression)]; len(methods) > 0 {
				return methods, true
			}
			return nil, false
		}
		return a.declared(declaration, depth, seen)
	case schema.Call:
		switch runner.name(expression) {
		case "<operator>.addressOf", "<operator>.indirection":
			return a.values(index.Argument(expression, 1), depth+1, seen)
		case "<operator>.cast", "<operator>.assignment":
			return a.values(index.Argument(expression, 2), depth+1, seen)
		case "<operator>.conditional":
			left, leftExact := a.values(index.Argument(expression, 2), depth+1, seen)
			right, rightExact := a.values(index.Argument(expression, 3), depth+1, seen)
			return append(left, right...), leftExact && rightExact
		case "<operator>.arrayInitializer":
			exact = true
			for _, element := range index.Arguments(expression) {
				part, partExact := a.values(element, depth+1, seen)
				set = append(set, part...)
				exact = exact && partExact
			}
			return set, exact
		case "<operator>.fieldAccess", "<operator>.indirectFieldAccess":
			member := index.Argument(expression, 2)
			if member == 0 {
				return nil, false
			}
			return a.fieldOf(runner.name(member), depth, seen)
		case "<operator>.indexAccess", "<operator>.indirectIndexAccess":
			root := runner.memberRoot(expression)
			if root == 0 {
				return nil, false
			}
			return a.declared(root, depth, seen)
		}
	}
	return nil, false
}

// fieldOf are the values stored into a field of the name.
func (a *pointerAnalysis) fieldOf(name string, depth int, seen map[schema.NodeID]bool) ([]schema.NodeID, bool) {
	if cached := a.fieldValues[name]; cached != nil {
		return cached.set, cached.exact
	}
	key := "f:" + name
	if a.inProgress[key] {
		a.cuts++
		return nil, true
	}
	a.inProgress[key] = true
	before := a.cuts
	set, exact := a.union(a.fields[name], depth, seen)
	delete(a.inProgress, key)
	if a.cuts == before && !a.exhausted {
		a.fieldValues[name] = &pointerValues{set: set, exact: exact}
	}
	return set, exact
}

// union is the values of several expressions; with none, nothing is known.
func (a *pointerAnalysis) union(expressions []schema.NodeID, depth int, seen map[schema.NodeID]bool) ([]schema.NodeID, bool) {
	if len(expressions) == 0 {
		return nil, false
	}
	var set []schema.NodeID
	exact := true
	for _, expression := range expressions {
		part, partExact := a.values(expression, depth+1, seen)
		set = append(set, part...)
		exact = exact && partExact
	}
	return set, exact
}

// declared are the values of a variable or parameter.
func (a *pointerAnalysis) declared(declaration schema.NodeID, depth int, seen map[schema.NodeID]bool) ([]schema.NodeID, bool) {
	if cached := a.declaredValues[declaration]; cached != nil {
		return cached.set, cached.exact
	}
	if seen[declaration] {
		a.cuts++
		return nil, true
	}
	seen[declaration] = true
	before := a.cuts
	set, exact := a.declaredUncached(declaration, depth, seen)
	delete(seen, declaration)
	if a.cuts == before && depth <= 8 && !a.exhausted {
		a.declaredValues[declaration] = &pointerValues{set: set, exact: exact}
	}
	return set, exact
}

func (a *pointerAnalysis) declaredUncached(declaration schema.NodeID, depth int, seen map[schema.NodeID]bool) ([]schema.NodeID, bool) {
	runner, index := a.runner, a.runner.index
	if runner.kind(declaration) == schema.MethodParameterIn {
		method := index.Owner[declaration]
		position := runner.store.Int(declaration, schema.Index)
		calls := a.callers[method]
		if len(calls) == 0 || runner.store.Byte(declaration, schema.IsVariadic) != 0 {
			return nil, false
		}
		var set []schema.NodeID
		exact := true
		for _, call := range calls {
			actual := index.Argument(call, position)
			part, partExact := a.values(actual, depth+1, seen)
			set = append(set, part...)
			exact = exact && partExact && actual != 0
		}
		return set, exact
	}
	return a.union(append(append([]schema.NodeID(nil), a.assigned[declaration]...), a.elements[declaration]...), depth, seen)
}

// compatible reports whether a function can be called with the given number of
// arguments.
func (a *pointerAnalysis) compatible(method schema.NodeID, arguments int) bool {
	parameters, variadic := 0, false
	for _, child := range a.runner.index.AST(method) {
		if a.runner.kind(child) != schema.MethodParameterIn {
			continue
		}
		if a.runner.store.Byte(child, schema.IsVariadic) != 0 {
			variadic = true
		} else {
			parameters++
		}
	}
	return parameters == arguments || (variadic && arguments >= parameters)
}

// resolve returns the functions a call through a pointer may reach. receiver is
// the expression that holds the pointer, or zero with declaration set for a call
// written "fp(x)" of a variable. ok is false when the call stays unresolved.
func (a *pointerAnalysis) resolve(call, receiver, declaration schema.NodeID) (callees []schema.NodeID, ok bool) {
	var set []schema.NodeID
	var exact bool
	seen := make(map[schema.NodeID]bool)
	a.work, a.exhausted = queryWork, false
	if receiver != 0 {
		set, exact = a.values(receiver, 0, seen)
	} else {
		set, exact = a.declared(declaration, 0, seen)
	}
	arguments := 0
	for _, argument := range a.runner.index.Arguments(call) {
		if a.runner.store.Int(argument, schema.ArgumentIndex) >= 1 {
			arguments++
		}
	}
	chosen := make(map[schema.NodeID]bool, len(set))
	for _, method := range set {
		chosen[method] = true
	}
	if !exact {
		for _, method := range a.taken {
			if a.compatible(method, arguments) {
				chosen[method] = true
			}
		}
	}
	if a.exhausted {
		// The set is incomplete, so it is not exact: take the arity fallback as well.
		for _, method := range a.taken {
			if a.compatible(method, arguments) {
				chosen[method] = true
			}
		}
	}
	for method := range chosen {
		callees = append(callees, method)
	}
	sort.Slice(callees, func(i, j int) bool { return callees[i] < callees[j] })
	if len(callees) > a.limit {
		a.runner.report.CandidateCapHits++
		return nil, false
	}
	return callees, len(callees) > 0
}

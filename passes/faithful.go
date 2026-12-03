package passes

import "goern/cpg/schema"

// mappingBases are the bases that a user-defined mapping may have. They are the
// abstract base classes of collections, whose mixin methods are written in terms
// of __getitem__, __setitem__ and __delitem__. A base that stores through other
// means (dict and its subclasses, whose get and update bypass the overrides) or
// that is not known cannot be trusted.
var mappingBases = map[string]bool{"object": true, "Mapping": true, "MutableMapping": true, "Collection": true,
	"Iterable": true, "Sized": true, "Container": true}

// faithfulMapping checks the assumption that userElements relies on: that the
// class is a faithful mapping, so that whatever is read out of an instance was
// stored into it by an assignment through [] somewhere in the program.
//
// It holds when
//   - every base class is one of mappingBases;
//   - __getitem__ and __setitem__ work on exactly one attribute of self, the
//     container;
//   - the container is created empty (an empty literal or a call without
//     arguments) by __init__, assigned nowhere else, never aliased or handed out,
//     and not touched through another receiver outside the class;
//   - the only elements that any method of the class stores into it are the value
//     parameter of __setitem__ and values that were read out of the container;
//   - every value that __getitem__ returns was read out of the container, without
//     a default.
//
// The residual assumption is that a call without arguments that creates the
// container (self.ContainerCls()) creates an empty one.
func (res *resolver) faithfulMapping(class schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	for _, child := range index.AST(class) {
		if runner.kind(child) == schema.TypeRef && !mappingBases[baseName(runner.store.String(child, schema.TypeFullName))] {
			return false
		}
	}
	getter, setter := res.classMethods[symbolKey{class, "__getitem__"}], res.classMethods[symbolKey{class, "__setitem__"}]
	if getter == 0 || setter == 0 {
		return false
	}
	var methods []schema.NodeID
	for _, child := range index.AST(class) {
		if runner.kind(child) == schema.Method {
			methods = append(methods, child)
		}
	}
	attribute := ""
	for _, method := range []schema.NodeID{getter, setter} {
		for _, node := range index.Members(method) {
			name, ok := res.selfAttribute(node, method)
			if !ok || !res.containerBase(node) {
				continue
			}
			if attribute != "" && attribute != name {
				return false
			}
			attribute = name
		}
	}
	if attribute == "" {
		return false
	}
	valueParameter := res.parameterAt(setter, 2)
	inside := make(map[schema.NodeID]bool)
	for _, method := range methods {
		for _, node := range index.Members(method) {
			inside[node] = true
			name, ok := res.selfAttribute(node, method)
			if !ok || name != attribute {
				continue
			}
			kind, stored := res.classifyUse(node)
			switch kind {
			case useEscape:
				if !res.passedReadOnly(node) {
					return false
				}
			case useRead:
				if res.isAssignmentTarget(node) && !(runner.name(method) == "__init__" && res.startsEmpty(index.Argument(index.Parent[node], 2))) {
					return false
				}
			case useStore:
				if !res.storesOnlyGivenValues(stored, method, setter, valueParameter, attribute) {
					return false
				}
			}
		}
	}
	for _, access := range res.accesses[attribute] {
		if inside[access] {
			continue
		}
		if owner := res.typeOf(index.Argument(access, 1)); owner == 0 || res.related(owner, class) {
			return false
		}
	}
	for _, node := range index.Members(getter) {
		if runner.kind(node) != schema.Return {
			continue
		}
		if children := index.AST(node); len(children) > 0 && !res.readFromContainer(children[0], getter, attribute) {
			return false
		}
	}
	return true
}

// parameterAt is the parameter of a method at a positional index.
func (res *resolver) parameterAt(method schema.NodeID, position int32) schema.NodeID {
	runner := res.runner
	for _, child := range runner.index.AST(method) {
		if runner.kind(child) == schema.MethodParameterIn && runner.store.Int(child, schema.Index) == position {
			return child
		}
	}
	return 0
}

// selfAttribute recognizes "self.name" inside a method, where self is its first
// parameter, and returns the attribute name.
func (res *resolver) selfAttribute(node, method schema.NodeID) (string, bool) {
	runner := res.runner
	if runner.kind(node) != schema.Call || !res.isFieldAccess(node) {
		return "", false
	}
	receiver := runner.index.Argument(node, 1)
	if receiver == 0 || runner.kind(receiver) != schema.Identifier || runner.refs[receiver] == 0 ||
		runner.refs[receiver] != res.parameterAt(method, 0) {
		return "", false
	}
	return res.fieldName(node), true
}

// containerBase reports whether an attribute access is subscripted or used as
// the receiver of a method that reads the container: it is a container.
func (res *resolver) containerBase(access schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	parent := index.Parent[access]
	if runner.kind(parent) != schema.Call {
		return false
	}
	name := runner.name(parent)
	if name == "<operator>.indexAccess" {
		return index.Argument(parent, 1) == access
	}
	return index.Argument(parent, 0) == access && containerReaders[name]
}

// startsEmpty recognizes the value that creates an empty container: an empty
// dict or list, or a call that is given no argument.
func (res *resolver) startsEmpty(value schema.NodeID) bool {
	runner := res.runner
	if value == 0 || runner.kind(value) != schema.Call {
		return false
	}
	if res.emptyDict(value) || res.emptyList(value) {
		return true
	}
	if runner.name(value) == "<operator>.set" || runner.name(value) == "<operator>.dictionary" || runner.name(value) == "<operator>.list" {
		return len(runner.index.AST(value)) == 0
	}
	for _, argument := range runner.index.Arguments(value) {
		if runner.store.Int(argument, schema.ArgumentIndex) != 0 {
			return false
		}
	}
	return !hasOperatorPrefix(runner.name(value))
}

func hasOperatorPrefix(name string) bool { return len(name) >= 11 && name[:11] == "<operator>." }

// storesOnlyGivenValues checks a value stored into the container: the value
// parameter of __setitem__ inside __setitem__, or a variable all of whose
// definitions read out of the container.
func (res *resolver) storesOnlyGivenValues(stored, method, setter, valueParameter schema.NodeID, attribute string) bool {
	runner := res.runner
	if stored == 0 || runner.kind(stored) != schema.Identifier || runner.refs[stored] == 0 {
		return res.readFromContainer(stored, method, attribute)
	}
	declaration := runner.refs[stored]
	if declaration == valueParameter && method == setter {
		return true
	}
	return res.readFromContainer(stored, method, attribute)
}

// readFromContainer reports whether an expression is a value read out of the
// container: container[key], container.get(key) or container.pop(key) without
// a default, or a variable whose definitions all are.
func (res *resolver) readFromContainer(expression, method schema.NodeID, attribute string) bool {
	runner := res.runner
	index := runner.index
	if expression == 0 {
		return false
	}
	onContainer := func(node schema.NodeID) bool {
		name, ok := res.selfAttribute(node, method)
		return ok && name == attribute
	}
	switch runner.kind(expression) {
	case schema.Call:
		name := runner.name(expression)
		switch {
		case name == "<operator>.indexAccess":
			key := index.Argument(expression, 2)
			return onContainer(index.Argument(expression, 1)) &&
				!(key != 0 && runner.kind(key) == schema.Call && runner.name(key) == "<operator>.slice")
		case name == "get" || name == "pop":
			return len(index.Arguments(expression)) == 2 && onContainer(index.Argument(expression, 0)) &&
				runner.store.String(index.Argument(expression, 1), schema.ArgumentName) == ""
		}
	case schema.Identifier:
		declaration := runner.refs[expression]
		if declaration == 0 || res.opaque[declaration] || len(res.definitions[declaration]) == 0 {
			return false
		}
		for _, definition := range res.definitions[declaration] {
			if runner.kind(definition) != schema.Call || runner.name(definition) != "<operator>.assignment" ||
				!res.readFromContainer(index.Argument(definition, 2), method, attribute) {
				return false
			}
		}
		return true
	}
	return false
}

// maxReadOnlyDepth bounds how many calls deep a container may be handed on.
const maxReadOnlyDepth = 4

// passedReadOnly reports whether a value is an argument of a call that cannot
// change it: the call resolves to analyzed functions, and in every one of them
// the parameter that the argument binds is only read.
func (res *resolver) passedReadOnly(value schema.NodeID) bool {
	runner := res.runner
	call := runner.index.Parent[value]
	if call == 0 || runner.kind(call) != schema.Call || hasOperatorPrefix(runner.name(call)) {
		return false
	}
	return res.readOnlyArgument(call, value, 0)
}

func (res *resolver) readOnlyArgument(call, argument schema.NodeID, depth int) bool {
	runner := res.runner
	target := res.target(call)
	if len(target.callees) == 0 || depth >= maxReadOnlyDepth {
		return false
	}
	for _, callee := range target.callees {
		bound := false
		for _, child := range runner.index.AST(callee) {
			if runner.kind(child) != schema.MethodParameterIn || res.actual(call, child) != argument {
				continue
			}
			bound = true
			if runner.store.Byte(child, schema.IsVariadic) != 0 || !res.readOnlyParameter(child, depth+1) {
				return false
			}
		}
		if !bound {
			return false
		}
	}
	return true
}

// readOnlyParameter reports whether a function only reads the value it is
// given: every use is a read of the container, or hands it to another function
// that only reads it. A parameter that is assigned, aliased, returned, stored
// into or passed to an unresolved call is not read-only.
func (res *resolver) readOnlyParameter(parameter schema.NodeID, depth int) bool {
	runner := res.runner
	method := runner.index.Owner[parameter]
	if res.opaque[parameter] || len(res.definitions[parameter]) != 0 {
		return false
	}
	for _, member := range runner.index.Members(method) {
		if runner.kind(member) != schema.Identifier || runner.refs[member] != parameter {
			continue
		}
		kind, _ := res.classifyUse(member)
		switch kind {
		case useRead:
			if res.isAssignmentTarget(member) {
				return false
			}
		case useEscape:
			call := runner.index.Parent[member]
			if call == 0 || runner.kind(call) != schema.Call || hasOperatorPrefix(runner.name(call)) ||
				!res.readOnlyArgument(call, member, depth) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

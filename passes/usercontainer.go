package passes

import (
	"sort"
	"strings"

	"goern/cpg/schema"
)

// userElements types an element read out of a user-defined mapping, such as a
// class that implements __getitem__ and __setitem__ on top of an ordered dict
// and a lock. The container is an attribute that holds an instance of the class.
//
// The model needs the class to be a faithful mapping: __getitem__ returns, for a
// key, what __setitem__ stored for it, and the methods it inherits behave as the
// builtin ones do. faithfulMapping checks that against the class's own code. The
// model is only applied to a class when the rest of the program provably cannot
// put another object into one of its instances:
// the instances are only built into attributes, the attributes are only
// subscripted, read through the dict API or iterated, and the class is never
// used as a value, subclassed or leaked through its own self.
func (res *resolver) userElements(container schema.NodeID) classSet {
	if !res.isFieldAccess(container) {
		return nil
	}
	index := res.runner.index
	holderClass := res.typeOf(index.Argument(container, 1))
	if holderClass == 0 {
		return nil
	}
	class := res.field(holderClass, res.fieldName(container)).value
	if class == 0 {
		return nil
	}
	return res.containers.get(class, func() classSet { return res.containerElements(class) })
}

// containerElements is the union of the classes stored into any instance of the
// user-defined container class, or nil when the model does not apply.
func (res *resolver) containerElements(class schema.NodeID) classSet {
	fields, ok := res.containerFields(class)
	if !ok {
		return nil
	}
	runner := res.runner
	index := runner.index
	var sets []classSet
	for _, name := range fields.names {
		for _, access := range res.accesses[name] {
			owner := res.typeOf(index.Argument(access, 1))
			if owner != 0 && !fields.relatedToHolder(res, owner) {
				continue
			}
			if fields.stores[index.Parent[access]] {
				continue
			}
			kind, stored := res.classifyUse(access)
			switch kind {
			case useRead:
				if res.isAssignmentTarget(access) {
					return nil
				}
			case useStore:
				types, skip := res.storedTypes(stored, access)
				if skip {
					continue
				}
				if types == nil {
					return nil
				}
				sets = append(sets, types)
			default:
				if !res.readsOwnField(access, class) {
					return nil
				}
			}
		}
	}
	return res.union(sets...)
}

// containerFacts describes where the instances of a container class live.
type containerFacts struct {
	names   []string
	holders []schema.NodeID
	stores  map[schema.NodeID]bool
}

func (facts containerFacts) relatedToHolder(res *resolver, owner schema.NodeID) bool {
	for _, holderClass := range facts.holders {
		if res.related(owner, holderClass) {
			return true
		}
	}
	return false
}

// containerFields validates a user-defined container class and returns the
// attributes that hold its instances.
func (res *resolver) containerFields(class schema.NodeID) (containerFacts, bool) {
	runner := res.runner
	index := runner.index
	facts := containerFacts{stores: make(map[schema.NodeID]bool)}
	if res.classMethods[symbolKey{class, "__getitem__"}] == 0 || res.classMethods[symbolKey{class, "__setitem__"}] == 0 ||
		res.hasDescendants(class) || res.methodOf(class, "get") != 0 || res.methodOf(class, "pop") != 0 {
		return facts, false
	}
	name := runner.name(class)
	names := map[string]bool{name: true}
	for key, item := range res.imports {
		if item.name == name {
			names[key.name] = true
		}
	}
	seenName := make(map[string]bool)
	for _, constructed := range sortedNames(names) {
		for _, call := range res.callsByName[constructed] {
			if !res.target(call).hasClass(class) {
				continue
			}
			parent := index.Parent[call]
			if runner.kind(parent) != schema.Call || runner.name(parent) != "<operator>.assignment" ||
				index.Argument(parent, 2) != call || !res.isFieldAccess(index.Argument(parent, 1)) {
				return facts, false
			}
			left := index.Argument(parent, 1)
			field := res.fieldName(left)
			holderClass := res.typeOf(index.Argument(left, 1))
			if holderClass == 0 || res.opaqueNames[field] || res.valueNames[field] {
				return facts, false
			}
			facts.stores[parent] = true
			facts.holders = append(facts.holders, holderClass)
			if !seenName[field] {
				seenName[field] = true
				facts.names = append(facts.names, field)
			}
		}
	}
	if len(facts.names) == 0 || res.usedAsValue(names) || !res.selfStaysInside(class) || !res.faithfulMapping(class) {
		return facts, false
	}
	return facts, true
}

// usedAsValue reports whether an identifier with one of the names occurs. Calls
// of a plain name have no identifier for the callee, so any occurrence is a use
// of the class as a value.
func (res *resolver) usedAsValue(names map[string]bool) bool {
	runner := res.runner
	first, end := runner.store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if names[runner.name(node)] {
			return true
		}
	}
	return false
}

// selfStaysInside checks that the methods of the class only use self to reach
// its attributes or to call its methods, so no instance can be handed out.
func (res *resolver) selfStaysInside(class schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	for _, child := range index.AST(class) {
		if runner.kind(child) != schema.Method {
			continue
		}
		for _, member := range index.Members(child) {
			if runner.kind(member) != schema.Identifier {
				continue
			}
			parameter := runner.refs[member]
			if parameter == 0 || runner.kind(parameter) != schema.MethodParameterIn ||
				index.Owner[parameter] != child || runner.store.Int(parameter, schema.Index) != 0 {
				continue
			}
			parent := index.Parent[member]
			if runner.kind(parent) != schema.Call {
				return false
			}
			if res.isFieldAccess(parent) && index.Argument(parent, 1) == member {
				continue
			}
			if !strings.HasPrefix(runner.name(parent), "<operator>.") && index.Argument(parent, 0) == member {
				continue
			}
			return false
		}
	}
	return true
}

func (res *resolver) isAssignmentTarget(access schema.NodeID) bool {
	index := res.runner.index
	parent := index.Parent[access]
	return res.runner.kind(parent) == schema.Call && strings.HasPrefix(res.runner.name(parent), "<operator>.assignment") &&
		index.Argument(parent, 1) == access
}

// readsOwnField recognizes "holder.attr.lock": reading an attribute that the
// container class stores for itself does not touch the elements.
func (res *resolver) readsOwnField(access, class schema.NodeID) bool {
	index := res.runner.index
	parent := index.Parent[access]
	if !res.isFieldAccess(parent) || index.Argument(parent, 1) != access {
		return false
	}
	for _, site := range res.storeSites[res.fieldName(parent)] {
		if res.typeOf(index.Argument(index.Argument(site, 1), 1)) == class {
			return true
		}
	}
	return false
}

// storedTypes types the value that is stored into a container. A variable that
// was read out of the same container contributes nothing new, so
// "pool = self.pools.get(key) ... self.pools[key] = pool" stores whatever the
// other definitions of pool provide. The second result is true when nothing is
// contributed at all.
func (res *resolver) storedTypes(stored, access schema.NodeID) (classSet, bool) {
	runner := res.runner
	index := runner.index
	if res.sameContainerRead(stored, access) {
		return nil, true
	}
	declaration := schema.NodeID(0)
	if stored != 0 && runner.kind(stored) == schema.Identifier {
		declaration = runner.refs[stored]
	}
	if declaration == 0 || res.opaque[declaration] || len(res.definitions[declaration]) == 0 {
		return res.typesOf(stored), false
	}
	var sets []classSet
	for _, definition := range res.definitions[declaration] {
		if runner.kind(definition) == schema.Call && res.sameContainerRead(index.Argument(definition, 2), access) {
			continue
		}
		sets = append(sets, res.definitionTypes(definition, declaration))
	}
	if len(sets) == 0 {
		return nil, true
	}
	return res.union(sets...), false
}

func sortedNames(names map[string]bool) []string {
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	return sorted
}

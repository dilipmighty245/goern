package passes

import (
	"sort"

	"goern/cpg/schema"
)

// holder names a variable or an attribute that may hold a dict. A variable is
// identified by its declaration; an attribute by its name alone, because the
// resolver does not tell the attributes of different classes apart.
type holder struct {
	declaration schema.NodeID
	field       string
}

// tableState caches the tables of classes. identifierUses indexes the uses of
// the variables that are initialized with a dict literal.
type tableState struct {
	tables         map[holder]classSet
	identifierUses map[schema.NodeID][]schema.NodeID
	tracked        map[schema.NodeID]bool
}

// tableClasses types a read out of a dict whose values are all classes:
// HANDLERS = {"a": A, "b": B}. The container is a variable or an attribute.
// The result holds class objects, and is only produced when every holder that
// the dict can flow into is read-only, so the literal is the complete content of
// the table. Dicts that are mutated, escape into a call, or are redefined from
// anything other than another table stay unknown.
func (res *resolver) tableClasses(container schema.NodeID) classSet {
	start, ok := res.holderOf(container)
	if !ok {
		return nil
	}
	if res.tables.tables == nil {
		res.tables.tables = make(map[holder]classSet)
	}
	if classes, done := res.tables.tables[start]; done {
		return classes
	}
	group, cacheable := track(res.cycles, func() holderGroup { return res.holderGroup(start) })
	if cacheable {
		for _, member := range group.members {
			res.tables.tables[member] = group.classes
		}
	}
	return group.classes
}

// holderOf is the holder that an expression reads, when it is one.
func (res *resolver) holderOf(expression schema.NodeID) (holder, bool) {
	runner := res.runner
	switch {
	case expression == 0:
	case runner.kind(expression) == schema.Identifier:
		if declaration := runner.refs[expression]; declaration != 0 {
			return holder{declaration: declaration}, true
		}
	case res.isFieldAccess(expression):
		name := res.fieldName(expression)
		if !res.opaqueNames[name] && !res.valueNames[name] {
			return holder{field: name}, true
		}
	}
	return holder{}, false
}

type holderGroup struct {
	members []holder
	classes classSet
}

// holderGroup follows the alias assignments between holders. The classes are
// known only when every member of the group is valid.
func (res *resolver) holderGroup(start holder) holderGroup {
	seen := map[holder]bool{start: true}
	queue := []holder{start}
	var sets []classSet
	valid := true
	join := func(next holder) {
		if !seen[next] {
			seen[next] = true
			queue = append(queue, next)
		}
	}
	for len(queue) > 0 && valid {
		current := queue[0]
		queue = queue[1:]
		valid = res.tableMember(current, join, &sets)
	}
	members := make([]holder, 0, len(seen))
	for member := range seen {
		members = append(members, member)
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].declaration != members[j].declaration {
			return members[i].declaration < members[j].declaration
		}
		return members[i].field < members[j].field
	})
	if !valid || len(sets) == 0 {
		return holderGroup{members: members}
	}
	return holderGroup{members: members, classes: res.union(sets...)}
}

// tableMember checks one holder: its definitions must be dict literals of
// classes or aliases of other holders, and every use must only read it.
func (res *resolver) tableMember(current holder, join func(holder), sets *[]classSet) bool {
	runner := res.runner
	index := runner.index
	var definitions, uses []schema.NodeID
	if current.field != "" {
		definitions, uses = res.storeSites[current.field], res.accesses[current.field]
	} else {
		if res.opaque[current.declaration] {
			return false
		}
		var tracked bool
		if uses, tracked = res.identifierUsesOf(current.declaration); !tracked {
			return false
		}
		definitions = res.definitions[current.declaration]
	}
	if len(definitions) == 0 {
		return false
	}
	defining := make(map[schema.NodeID]bool, len(definitions))
	for _, definition := range definitions {
		if runner.kind(definition) != schema.Call {
			return false
		}
		defining[index.Argument(definition, 1)] = true
		stored := index.Argument(definition, 2)
		if literal, ok := res.classLiteral(stored); ok {
			if literal == nil {
				return false
			}
			*sets = append(*sets, literal)
			continue
		}
		next, ok := res.holderOf(stored)
		if !ok {
			return false
		}
		join(next)
	}
	for _, use := range uses {
		if defining[use] {
			continue
		}
		kind, _ := res.classifyUse(use)
		if kind == useRead {
			continue
		}
		parent := index.Parent[use]
		if kind != useEscape || runner.kind(parent) != schema.Call || runner.name(parent) != "<operator>.assignment" ||
			index.Argument(parent, 2) != use {
			return false
		}
		alias, ok := res.holderOf(index.Argument(parent, 1))
		if !ok {
			return false
		}
		join(alias)
	}
	return true
}

// classLiteral reads a dict literal whose values are all classes. The boolean
// says whether the expression is a dict literal at all; a nil set with true means
// a literal that is not a table of classes.
func (res *resolver) classLiteral(expression schema.NodeID) (classSet, bool) {
	runner := res.runner
	if expression == 0 || runner.kind(expression) != schema.Call || runner.name(expression) != "<operator>.dictionary" {
		return nil, false
	}
	var sets []classSet
	for _, entry := range runner.index.AST(expression) {
		if runner.kind(entry) != schema.Call || runner.name(entry) != "<operator>.keyValue" {
			return nil, true
		}
		value := res.typesOf(runner.index.Argument(entry, 2))
		if !value.objects() {
			return nil, true
		}
		sets = append(sets, value)
	}
	return res.union(sets...), true
}

// dictLiteral reports whether an expression is a non-empty dict display.
func (res *resolver) dictLiteral(expression schema.NodeID) bool {
	runner := res.runner
	return expression != 0 && runner.kind(expression) == schema.Call && runner.name(expression) == "<operator>.dictionary" &&
		len(runner.index.AST(expression)) > 0
}

// identifierUsesOf lists the identifiers that refer to a variable. Only the
// variables that a dict literal can reach are indexed, which are the variables
// initialized with one and, transitively, the variables and attributes assigned
// from them. The boolean is false for every other variable.
func (res *resolver) identifierUsesOf(declaration schema.NodeID) ([]schema.NodeID, bool) {
	runner := res.runner
	index := runner.index
	if res.tables.identifierUses == nil {
		res.tables.identifierUses = make(map[schema.NodeID][]schema.NodeID)
		res.tables.tracked = make(map[schema.NodeID]bool)
		fields := make(map[string]bool)
		reaches := func(stored schema.NodeID) bool {
			if res.dictLiteral(stored) {
				return true
			}
			switch {
			case stored == 0:
			case runner.kind(stored) == schema.Identifier:
				return res.tables.tracked[runner.refs[stored]]
			case res.isFieldAccess(stored):
				return fields[res.fieldName(stored)]
			}
			return false
		}
		for changed := true; changed; {
			changed = false
			for declared, definitions := range res.definitions {
				for _, definition := range definitions {
					if !res.tables.tracked[declared] && runner.kind(definition) == schema.Call &&
						reaches(index.Argument(definition, 2)) {
						res.tables.tracked[declared] = true
						changed = true
					}
				}
			}
			for name, sites := range res.storeSites {
				for _, site := range sites {
					if !fields[name] && reaches(index.Argument(site, 2)) {
						fields[name] = true
						changed = true
					}
				}
			}
		}
		first, end := runner.store.NodeRange(schema.Identifier)
		for node := first; node < end; node++ {
			if target := runner.refs[node]; res.tables.tracked[target] {
				res.tables.identifierUses[target] = append(res.tables.identifierUses[target], node)
			}
		}
	}
	return res.tables.identifierUses[declaration], res.tables.tracked[declaration]
}

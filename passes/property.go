package passes

import (
	"sort"
	"strings"

	"goern/cpg/schema"
)

// propertyEdges links the value that a property getter returns to every read of
// that attribute name that may call the getter, and the value stored through a
// property with a setter to the setter's value parameter. A read "obj.name" where
// name is a getter is a call, not a field read, so without these edges nothing
// flows into it: the heap model only links stored fields.
//
// The model is name-based like the field model, and deliberately narrow:
//
//   - A class defines a property as one getter, decorated exactly "@property" or
//     "@cached_property"/"@functools.cached_property", optionally one setter
//     decorated exactly "@name.setter" and any number of "@name.deleter"s, which
//     only delete and are ignored. Every other decorator, an undecorated or
//     repeated definition of the name, or a setter without a getter in the same
//     class leaves the class unmodeled, and the name keeps the field-based flow.
//   - A plain property (no setter) cannot be assigned, so a store that could
//     reach it is a conflict and the name is not modeled. A cached property is
//     overridden by a store like a field, so the getter value and the stored value
//     both flow into the reads (the second through the field-based heap edges).
//   - A read whose receiver class is provable links to the getters of classes
//     that are the receiver class, its bases or its subclasses; it is skipped
//     when any of them is unmodeled.
//   - A read or a store whose receiver class is unknown links only when every
//     analyzed definition of the name is a modeled property and they all belong
//     to one family of related classes, a guess from the name alone like an
//     unknown-receiver field read.
//   - Through a setter the stored value reaches the setter's body, so the
//     field-based edge from the store to the reads of the name, which would bypass
//     the body, is dropped for every class of a setter's family (see heapEdges).
//
// The edges carry the heap edge property, so a traversal that crosses one has no
// call context left, exactly as for a field write.
func (runner *runner) propertyEdges() {
	res := runner.resolve
	index := runner.index
	definitions := make(map[string]map[schema.NodeID][]schema.NodeID)
	for _, method := range index.Methods {
		class := index.Parent[method]
		if runner.kind(class) != schema.TypeDecl {
			continue
		}
		name := runner.name(method)
		if definitions[name] == nil {
			definitions[name] = make(map[schema.NodeID][]schema.NodeID)
		}
		definitions[name][class] = append(definitions[name][class], method)
	}
	names := make([]string, 0, len(definitions))
	for name, byClass := range definitions {
		for class, methods := range byClass {
			if res.propertyOf(name, class, methods).getter != 0 {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		runner.linkProperty(name, definitions[name])
		if runner.err != nil {
			return
		}
	}
}

// property is what one class defines under a name. getter is zero when the class
// does not define a modeled property (the name is then a method or something this
// pass does not model there).
type property struct {
	class, getter, setter schema.NodeID
	cached                bool
}

// propertyOf classifies the definitions of one name in one class.
func (res *resolver) propertyOf(name string, class schema.NodeID, methods []schema.NodeID) property {
	result := property{class: class}
	for _, method := range methods {
		switch kind := res.accessor(method, name); kind {
		case accessorGetter, accessorCached:
			if result.getter != 0 {
				return property{class: class}
			}
			result.getter, result.cached = method, kind == accessorCached
		case accessorSetter:
			if result.setter != 0 {
				return property{class: class}
			}
			result.setter = method
		case accessorDeleter:
		default:
			return property{class: class}
		}
	}
	if result.getter == 0 || (result.cached && result.setter != 0) {
		return property{class: class}
	}
	return result
}

func (runner *runner) linkProperty(name string, byClass map[schema.NodeID][]schema.NodeID) {
	res := runner.resolve
	index := runner.index
	classes := make([]schema.NodeID, 0, len(byClass))
	for class := range byClass {
		classes = append(classes, class)
	}
	sort.Slice(classes, func(i, j int) bool { return classes[i] < classes[j] })
	properties := make(map[schema.NodeID]property, len(classes))
	allModeled := true
	for _, class := range classes {
		properties[class] = res.propertyOf(name, class, byClass[class])
		allModeled = allModeled && properties[class].getter != 0
	}
	if res.opaqueNames[name] {
		return
	}
	// A store that may reach a plain property is a conflict.
	for _, store := range res.storeSites[name] {
		owner := res.typeOf(index.Argument(index.Argument(store, 1), 1))
		for _, class := range classes {
			plain := properties[class].getter != 0 && properties[class].setter == 0 && !properties[class].cached
			if (owner == 0 && plain) || (owner != 0 && res.related(owner, class) && (plain || properties[class].getter == 0)) {
				return
			}
		}
		if owner == 0 && !allModeled {
			return
		}
	}
	family := allModeled && res.oneFamily(classes)
	property, err := runner.overlay.Intern(HeapEdgePrefix + name)
	if err != nil {
		runner.err = err
		return
	}
	for _, read := range res.fieldReads(name) {
		readClass := res.typeOf(index.Argument(read, 1))
		var defining []schema.NodeID
		switch {
		case readClass == 0 && family:
			defining = classes
		case readClass != 0:
			mixed := false
			for _, class := range classes {
				if res.related(class, readClass) {
					defining = append(defining, class)
					mixed = mixed || properties[class].getter == 0
				}
			}
			if mixed {
				defining = nil
			}
		}
		linked := false
		for _, class := range defining {
			for _, node := range index.Members(properties[class].getter) {
				if runner.kind(node) != schema.Return {
					continue
				}
				if children := index.AST(node); len(children) > 0 {
					runner.edge(schema.ReachingDef, children[0], read, property)
					linked = true
				}
			}
		}
		if linked {
			runner.report.PropertyReadsLinked++
		}
	}
	// A store through a setter flows into the setter's value parameter.
	var setters []schema.NodeID
	for _, class := range classes {
		if properties[class].setter != 0 {
			setters = append(setters, class)
		}
	}
	if len(setters) == 0 {
		return
	}
	for _, store := range res.storeSites[name] {
		left := index.Argument(store, 1)
		owner := res.typeOf(index.Argument(left, 1))
		var targets []schema.NodeID
		switch {
		case owner == 0 && family:
			targets = setters
		case owner != 0:
			mixed := false
			for _, class := range classes {
				if res.related(owner, class) {
					mixed = mixed || properties[class].getter == 0
					if properties[class].setter != 0 {
						targets = append(targets, class)
					}
				}
			}
			if mixed {
				targets = nil
			}
		}
		linked := false
		for _, class := range targets {
			if parameter := res.parameterAt(properties[class].setter, 1); parameter != 0 {
				runner.edge(schema.ReachingDef, index.Argument(store, 2), parameter, property)
				linked = true
			}
		}
		if linked {
			runner.report.PropertyStoresLinked++
		}
	}
	res.setterClasses[name] = setters
}

type accessor uint8

const (
	accessorOther accessor = iota
	accessorGetter
	accessorCached
	accessorSetter
	accessorDeleter
)

// accessor classifies a method of a class by its decorators: it must have exactly
// one, and a synchronous body.
func (res *resolver) accessor(method schema.NodeID, name string) accessor {
	runner := res.runner
	if strings.HasPrefix(runner.store.String(method, schema.Code), "async") {
		return accessorOther
	}
	var decorator string
	count := 0
	for _, child := range runner.index.AST(method) {
		if runner.kind(child) == schema.Annotation {
			decorator = runner.store.String(child, schema.Code)
			count++
		}
	}
	if count != 1 {
		return accessorOther
	}
	switch decorator {
	case "@property":
		return accessorGetter
	case "@cached_property", "@functools.cached_property":
		return accessorCached
	case "@" + name + ".setter":
		return accessorSetter
	case "@" + name + ".deleter":
		return accessorDeleter
	}
	return accessorOther
}

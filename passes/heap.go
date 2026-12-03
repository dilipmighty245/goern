package passes

import (
	"strings"

	"goern/cpg/schema"
)

// The heap model is deliberately small and closed-world. It types four kinds
// of facts, each only from complete evidence over the analyzed sources, and a
// fact is a set of at most maxCandidates classes (nil means unknown):
//
//   - an instance field holds the union of the classes of every store to a
//     field of that name, through any receiver;
//   - a dict-valued instance field has the union of the classes of its element
//     stores when the field is only ever created empty and never aliased,
//     escaped or mutated by an unmodeled method;
//   - a user-defined mapping container (usercontainer.go) has the union of the
//     classes stored into its instances, assuming that the class is a faithful
//     mapping, which is not checked;
//   - a parameter has the union of the classes that every analyzed call site
//     passes. A call that may reach the method without being resolved to it, or
//     an unpacked argument that may supply the parameter, makes it unknown.
//     Parameters that depend on each other through a call cycle are solved as
//     an optimistic least fixpoint over the calls outside the cycle; a result
//     is accepted only when a strict recomputation reproduces it, and a cycle
//     without a caller outside it stays unknown;
//
// Limits, all resolving to "unknown" rather than to a guess: list, set and
// tuple contents are not modeled; an attribute store through a receiver of
// unknown class poisons that attribute name everywhere; inheritance is
// followed only through base classes that are defined in the analyzed sources
// and named by their last identifier; class-level attributes, setattr and
// other reflection, and callers outside the analyzed sources are not modeled.

// fieldKey names one field of one class.
type fieldKey struct {
	class schema.NodeID
	name  string
}

// fieldFact is what a field provably holds. A zero value means nothing is
// proven. A container field holds a dict whose values are instances of one of
// the classes of element, or none is proven when element is nil.
type fieldFact struct {
	value     schema.NodeID
	container bool
	// list is set for a container created as an empty list: iterating it yields its
	// elements, where iterating a dict yields keys.
	list    bool
	element classSet
}

type useKind uint8

const (
	useRead useKind = iota
	useStore
	useEscape
)

// heap holds the program-wide indexes that the field, container and parameter
// analyses consult, plus their caches.
type heap struct {
	storeSites  map[string][]schema.NodeID
	opaqueNames map[string]bool
	accesses    map[string][]schema.NodeID
	callsByName map[string][]schema.NodeID
	valueNames  map[string]bool
	// setterClasses are, per property name that propertyEdges modeled, the classes
	// whose property has a setter. The stores that reach them go through the setter.
	setterClasses map[string][]schema.NodeID
	classList     []schema.NodeID
	classesNamed  map[string][]schema.NodeID
	ancestry      memo[schema.NodeID, map[schema.NodeID]bool]
	descendants   memo[schema.NodeID, bool]
	subclasses    memo[schema.NodeID, []schema.NodeID]
	fields        memo[fieldKey, fieldFact]
	tables        tableState
	containers    memo[schema.NodeID, classSet]
}

func newHeap(state *cycleState) heap {
	return heap{storeSites: make(map[string][]schema.NodeID), opaqueNames: make(map[string]bool),
		accesses: make(map[string][]schema.NodeID), callsByName: make(map[string][]schema.NodeID),
		valueNames: make(map[string]bool), setterClasses: make(map[string][]schema.NodeID), classesNamed: make(map[string][]schema.NodeID),
		ancestry: newMemo[schema.NodeID, map[schema.NodeID]bool](state), descendants: newMemo[schema.NodeID, bool](state),
		subclasses: newMemo[schema.NodeID, []schema.NodeID](state), fields: newMemo[fieldKey, fieldFact](state), containers: newMemo[schema.NodeID, classSet](state)}
}

var patternOperators = map[string]bool{"<operator>.tuple_pattern": true, "<operator>.list_pattern": true,
	"<operator>.pattern_list": true, "<operator>.tuple": true, "<operator>.list": true}

// containerReaders are the dict methods that only read the container. Every
// other method call on a modeled container, and every use not listed in
// classifyUse, makes the container opaque.
var containerReaders = map[string]bool{"get": true, "pop": true, "keys": true, "values": true, "items": true,
	"copy": true, "clear": true, "popitem": true, "__contains__": true, "__len__": true, "__iter__": true,
	"__getitem__": true, "iterkeys": true, "itervalues": true, "iteritems": true, "viewkeys": true, "viewvalues": true,
	"viewitems": true, "has_key": true}

// listReaders are the list methods that do not add an element.
var listReaders = map[string]bool{"index": true, "count": true, "remove": true, "reverse": true, "sort": true}

// containerCopiers are builtins that read a container and return a new value.
var containerCopiers = map[string]bool{"len": true, "bool": true, "sorted": true, "list": true, "tuple": true,
	"set": true, "reversed": true, "enumerate": true, "iter": true}

func (res *resolver) isFieldAccess(node schema.NodeID) bool {
	runner := res.runner
	return node != 0 && runner.kind(node) == schema.Call && runner.name(node) == "<operator>.fieldAccess" &&
		runner.index.Argument(node, 2) != 0
}

func (res *resolver) fieldName(access schema.NodeID) string {
	return res.runner.name(res.runner.index.Argument(access, 2))
}

// collectHeap indexes the attribute stores, attribute reads, calls and classes
// of the program.
func (res *resolver) collectHeap() {
	runner := res.runner
	store := runner.store
	methodNames := make(map[string]bool)
	for _, method := range runner.index.Methods {
		methodNames[runner.name(method)] = true
	}
	first, end := store.NodeRange(schema.TypeDecl)
	for node := first; node < end; node++ {
		if store.Byte(node, schema.IsExternal) != 0 {
			continue
		}
		res.classList = append(res.classList, node)
		res.classesNamed[runner.name(node)] = append(res.classesNamed[runner.name(node)], node)
	}
	first, end = store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if name := runner.name(node); methodNames[name] && !res.namesVariable(node) {
			res.valueNames[name] = true
		}
	}
	first, end = store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		name := runner.name(node)
		switch {
		case name == "<operator>.fieldAccess":
			if res.isFieldAccess(node) {
				field := res.fieldName(node)
				res.accesses[field] = append(res.accesses[field], node)
				if methodNames[field] {
					res.valueNames[field] = true
				}
			}
		case strings.HasPrefix(name, "<operator>.assignment"):
			res.collectStore(node, name)
		case !strings.HasPrefix(name, "<operator>."):
			res.callsByName[name] = append(res.callsByName[name], node)
		}
	}
	first, end = store.NodeRange(schema.ControlStructure)
	for node := first; node < end; node++ {
		if store.String(node, schema.ControlStructureType) == "FOR" {
			if children := runner.index.AST(node); len(children) > 0 {
				res.poisonPatternFields(children[0])
			}
		}
	}
}

// namesVariable reports whether an identifier resolves to a parameter or a local
// variable. Such a reference reads that variable, so it is not a use of a
// method that merely has the same name; a method can only reach the variable
// through an assignment, whose right-hand side is itself checked. Imported
// bindings may denote functions and are not variables here.
func (res *resolver) namesVariable(identifier schema.NodeID) bool {
	declaration := res.runner.refs[identifier]
	switch res.runner.kind(declaration) {
	case schema.MethodParameterIn:
		return true
	case schema.Local:
		return res.runner.store.String(declaration, schema.ParserTypeName) != "import_binding"
	}
	return false
}

// collectStore records an assignment whose target is an attribute. Plain
// stores become candidate field definitions; any other way of writing an
// attribute (augmented, with-as, destructuring) makes the attribute name
// opaque.
func (res *resolver) collectStore(assignment schema.NodeID, name string) {
	runner := res.runner
	left := runner.index.Argument(assignment, 1)
	if res.isFieldAccess(left) {
		parser := runner.store.String(assignment, schema.ParserTypeName)
		if name == "<operator>.assignment" && parser != "with_item" && parser != "async_with_item" {
			field := res.fieldName(left)
			res.storeSites[field] = append(res.storeSites[field], assignment)
		} else {
			res.opaqueNames[res.fieldName(left)] = true
		}
		return
	}
	res.poisonPatternFields(left)
}

func (res *resolver) poisonPatternFields(pattern schema.NodeID) {
	if pattern == 0 {
		return
	}
	if res.isFieldAccess(pattern) {
		res.opaqueNames[res.fieldName(pattern)] = true
		return
	}
	if res.runner.kind(pattern) == schema.Call && patternOperators[res.runner.name(pattern)] {
		for _, child := range res.runner.index.AST(pattern) {
			res.poisonPatternFields(child)
		}
	}
}

// baseName reduces a base class expression to the identifier that names it.
func baseName(text string) string {
	if cut := strings.IndexAny(text, "[("); cut >= 0 {
		text = text[:cut]
	}
	if cut := strings.LastIndex(text, "."); cut >= 0 {
		text = text[cut+1:]
	}
	return strings.TrimSpace(text)
}

// ancestors are the analyzed classes that a class derives from, by base name.
func (res *resolver) ancestors(class schema.NodeID) map[schema.NodeID]bool {
	return res.ancestry.get(class, func() map[schema.NodeID]bool {
		result := make(map[schema.NodeID]bool)
		for _, child := range res.runner.index.AST(class) {
			if res.runner.kind(child) != schema.TypeRef {
				continue
			}
			for _, base := range res.classesNamed[baseName(res.runner.store.String(child, schema.TypeFullName))] {
				if base == class || result[base] {
					continue
				}
				result[base] = true
				for ancestor := range res.ancestors(base) {
					result[ancestor] = true
				}
			}
		}
		return result
	})
}

// methodOf looks a method up on a class and then along its base classes in
// declaration order, depth first. The lookup gives up (zero) when it meets a
// base that is not exactly one analyzed class before it finds the method,
// because that base could define the method itself. "object" is the one
// external base that defines no analyzed method.
func (res *resolver) methodOf(class schema.NodeID, name string) schema.NodeID {
	return res.methodAlong(class, name, 0)
}

func (res *resolver) methodAlong(class schema.NodeID, name string, depth int) schema.NodeID {
	if class == 0 || depth > 32 {
		return 0
	}
	if method := res.classMethods[symbolKey{class, name}]; method != 0 {
		return method
	}
	return res.methodBases(class, name, depth)
}

// methodBases looks a method up along the bases of a class, skipping the
// methods of the class itself.
func (res *resolver) methodBases(class schema.NodeID, name string, depth int) schema.NodeID {
	if class == 0 || depth > 32 {
		return 0
	}
	for _, child := range res.runner.index.AST(class) {
		if res.runner.kind(child) != schema.TypeRef {
			continue
		}
		base := baseName(res.runner.store.String(child, schema.TypeFullName))
		if base == "object" {
			continue
		}
		candidates := res.classesNamed[base]
		if len(candidates) != 1 || candidates[0] == class {
			return 0
		}
		if method := res.methodAlong(candidates[0], name, depth+1); method != 0 {
			return method
		}
		if res.hasUnresolvedBase(candidates[0], depth+1) {
			return 0
		}
	}
	return 0
}

// subclassesOf lists the analyzed classes that derive from a class, in node order.
func (res *resolver) subclassesOf(class schema.NodeID) []schema.NodeID {
	return res.subclasses.get(class, func() []schema.NodeID {
		var result []schema.NodeID
		for _, other := range res.classList {
			if other != class && res.ancestors(other)[class] {
				result = append(result, other)
			}
		}
		return result
	})
}

// hasUnresolvedBase reports whether a class has, anywhere above it, a base that
// is not exactly one analyzed class.
func (res *resolver) hasUnresolvedBase(class schema.NodeID, depth int) bool {
	if depth > 32 {
		return true
	}
	for _, child := range res.runner.index.AST(class) {
		if res.runner.kind(child) != schema.TypeRef {
			continue
		}
		base := baseName(res.runner.store.String(child, schema.TypeFullName))
		if base == "object" {
			continue
		}
		candidates := res.classesNamed[base]
		if len(candidates) != 1 || candidates[0] == class || res.hasUnresolvedBase(candidates[0], depth+1) {
			return true
		}
	}
	return false
}

func (res *resolver) related(left, right schema.NodeID) bool {
	return left == right || res.ancestors(left)[right] || res.ancestors(right)[left]
}

func (res *resolver) hasDescendants(class schema.NodeID) bool {
	return res.descendants.get(class, func() bool {
		for _, other := range res.classList {
			if other != class && res.ancestors(other)[class] {
				return true
			}
		}
		return false
	})
}

// field returns what the named field of a class provably holds.
func (res *resolver) field(class schema.NodeID, name string) fieldFact {
	if class == 0 || res.opaqueNames[name] {
		return fieldFact{}
	}
	return res.fields.get(fieldKey{class, name}, func() fieldFact { return res.computeField(class, name) })
}

func (res *resolver) computeField(class schema.NodeID, name string) fieldFact {
	index := res.runner.index
	var value schema.NodeID
	container, scalar, listed, stores := false, false, false, 0
	sawDict := false
	for _, site := range res.storeSites[name] {
		owner := res.typeOf(index.Argument(index.Argument(site, 1), 1))
		if owner == 0 {
			return fieldFact{}
		}
		if owner != class {
			if res.related(class, owner) {
				return fieldFact{}
			}
			continue
		}
		stores++
		stored := index.Argument(site, 2)
		if res.emptyDict(stored) {
			container, sawDict = true, true
			continue
		}
		if res.emptyList(stored) {
			container, listed = true, true
			continue
		}
		scalar = true
		storedClass := res.typeOf(stored)
		if storedClass == 0 || (value != 0 && value != storedClass) {
			return fieldFact{}
		}
		value = storedClass
	}
	if stores == 0 || (container && scalar) || (sawDict && listed) {
		return fieldFact{}
	}
	if !container {
		return fieldFact{value: value}
	}
	return fieldFact{container: true, list: listed, element: res.elementClass(class, name)}
}

// emptyDict recognizes the stores that create a fresh, empty dict.
func (res *resolver) emptyDict(expression schema.NodeID) bool {
	runner := res.runner
	if expression == 0 || runner.kind(expression) != schema.Call {
		return false
	}
	name := runner.name(expression)
	if name == "<operator>.dictionary" {
		return len(runner.index.AST(expression)) == 0
	}
	if name != "dict" && name != "OrderedDict" {
		return false
	}
	for _, argument := range runner.index.Arguments(expression) {
		if runner.store.Int(argument, schema.ArgumentIndex) != 0 {
			return false
		}
	}
	if !res.target(expression).empty() {
		return false
	}
	receiver := runner.index.Argument(expression, 0)
	if receiver == 0 {
		return true
	}
	if runner.kind(receiver) != schema.Identifier {
		return false
	}
	_, imported := res.importedName(runner.index.Owner[expression], runner.name(receiver))
	return imported
}

// emptyList recognizes the stores that create a fresh, empty list: "[]" and
// "list()" where list is not a name that the program defines.
func (res *resolver) emptyList(expression schema.NodeID) bool {
	runner := res.runner
	if expression == 0 || runner.kind(expression) != schema.Call {
		return false
	}
	name := runner.name(expression)
	if name == "<operator>.list" {
		return len(runner.index.AST(expression)) == 0
	}
	if name != "list" || len(runner.index.Arguments(expression)) != 0 || !res.target(expression).empty() {
		return false
	}
	return true
}

// elementClass is the set of classes that the element stores into the dict held
// by the field put there, or nil when a use is unmodeled or a stored value is not
// provably an instance.
func (res *resolver) elementClass(class schema.NodeID, name string) classSet {
	index := res.runner.index
	var stores []classSet
	for _, access := range res.accesses[name] {
		owner := res.typeOf(index.Argument(access, 1))
		if owner != 0 && owner != class && !res.related(class, owner) {
			continue
		}
		kind, stored := res.classifyUse(access)
		switch kind {
		case useEscape:
			return nil
		case useStore:
			if res.sameContainerRead(stored, access) {
				continue
			}
			storedClasses := res.typesOf(stored)
			if !storedClasses.instances() {
				return nil
			}
			stores = append(stores, storedClasses)
		}
	}
	return res.union(stores...)
}

// classifyUse says how one read of a container field uses the container.
func (res *resolver) classifyUse(access schema.NodeID) (useKind, schema.NodeID) {
	runner := res.runner
	index := runner.index
	parent := index.Parent[access]
	switch runner.kind(parent) {
	case schema.Call:
		name := runner.name(parent)
		switch {
		case name == "<operator>.indexAccess":
			if index.Argument(parent, 1) != access {
				return useEscape, 0
			}
			return res.classifyIndexUse(parent)
		case strings.HasPrefix(name, "<operator>.assignment"):
			if index.Argument(parent, 1) == access {
				return useRead, 0
			}
			return useEscape, 0
		case name == "<operator>.in" || name == "<operator>.notIn" || name == "<operator>.not":
			return useRead, 0
		case strings.HasPrefix(name, "<operator>."):
			return useEscape, 0
		}
		receiver := index.Argument(parent, 0)
		if receiver == access && containerReaders[name] {
			return useRead, 0
		}
		if receiver == access {
			// A list changes only through append and insert (one positional value) or
			// an index store; extend and every other mutator is not modeled.
			arguments := index.Arguments(parent)
			plain := true
			for _, argument := range arguments {
				plain = plain && runner.store.String(argument, schema.ArgumentName) == ""
			}
			switch {
			case listReaders[name]:
				return useRead, 0
			case name == "append" && len(arguments) == 2 && plain:
				return useStore, index.Argument(parent, 1)
			case name == "insert" && len(arguments) == 3 && plain:
				return useStore, index.Argument(parent, 2)
			}
		}
		if receiver == 0 && containerCopiers[name] && res.target(parent).empty() {
			return useRead, 0
		}
	case schema.ControlStructure:
		switch runner.store.String(parent, schema.ControlStructureType) {
		case "FOR":
			if children := index.AST(parent); len(children) > 1 && children[1] == access {
				return useRead, 0
			}
		case "IF", "WHILE":
			return useRead, 0
		}
	case schema.Unknown:
		if runner.store.String(parent, schema.ParserTypeName) == "for_in_clause" &&
			runner.store.Uint(access, schema.Order) > 1 {
			return useRead, 0
		}
	}
	return useEscape, 0
}

// classifyIndexUse classifies "container[key]": a plain assignment target is an
// element store, any other write is opaque, and everything else is a read.
func (res *resolver) classifyIndexUse(subscript schema.NodeID) (useKind, schema.NodeID) {
	runner := res.runner
	index := runner.index
	grand := index.Parent[subscript]
	switch runner.kind(grand) {
	case schema.Call:
		name := runner.name(grand)
		if strings.HasPrefix(name, "<operator>.assignment") && index.Argument(grand, 1) == subscript {
			parser := runner.store.String(grand, schema.ParserTypeName)
			if name == "<operator>.assignment" && parser != "with_item" && parser != "async_with_item" {
				return useStore, index.Argument(grand, 2)
			}
			return useEscape, 0
		}
		if patternOperators[name] {
			return useEscape, 0
		}
	case schema.ControlStructure:
		if children := index.AST(grand); len(children) > 0 && children[0] == subscript {
			return useEscape, 0
		}
	}
	return useRead, 0
}

// sameContainerRead recognizes "box[k] = box.pop(k)" and "box[k] = box[j]": a
// store of an element that came out of the same container adds no new class.
func (res *resolver) sameContainerRead(stored, access schema.NodeID) bool {
	runner := res.runner
	index := runner.index
	if stored == 0 || runner.kind(stored) != schema.Call {
		return false
	}
	var source schema.NodeID
	switch name := runner.name(stored); {
	case name == "<operator>.indexAccess":
		source = index.Argument(stored, 1)
	case name == "get" || name == "pop":
		source = index.Argument(stored, 0)
	}
	if !res.isFieldAccess(source) || res.fieldName(source) != res.fieldName(access) ||
		index.Owner[source] != index.Owner[access] {
		return false
	}
	return runner.store.String(index.Argument(source, 1), schema.Code) ==
		runner.store.String(index.Argument(access, 1), schema.Code)
}

// elementOf is the element classes of the dict held by a field access.
func (res *resolver) elementOf(access schema.NodeID) classSet {
	if !res.isFieldAccess(access) {
		return nil
	}
	fact := res.field(res.typeOf(res.runner.index.Argument(access, 1)), res.fieldName(access))
	if !fact.container {
		return nil
	}
	return fact.element
}

// readTypes types the expressions that read a field, an element of a container
// field, an entry of a table of classes, or an element of a user-defined
// container.
func (res *resolver) readTypes(expression schema.NodeID) classSet {
	runner := res.runner
	index := runner.index
	name := runner.name(expression)
	switch {
	case name == "<operator>.fieldAccess":
		if !res.isFieldAccess(expression) {
			return nil
		}
		return singleton(res.field(res.typeOf(index.Argument(expression, 1)), res.fieldName(expression)).value)
	case name == "<operator>.indexAccess":
		if key := index.Argument(expression, 2); key != 0 && runner.kind(key) == schema.Call && runner.name(key) == "<operator>.slice" {
			return nil
		}
		return res.elementTypes(index.Argument(expression, 1))
	case name == "pop" && len(index.Arguments(expression)) == 1 && index.Argument(expression, 0) != 0:
		return res.elementTypes(index.Argument(expression, 0))
	case name == "get" || name == "pop":
		arguments := index.Arguments(expression)
		if len(arguments) != 2 || index.Argument(expression, 0) == 0 || index.Argument(expression, 1) == 0 ||
			runner.store.String(arguments[1], schema.ArgumentName) != "" {
			return nil
		}
		return res.elementTypes(index.Argument(expression, 0))
	}
	return nil
}

// elementTypes types an element read out of the container expression: a dict
// field that only holds one class, a table of classes, or a user-defined
// container.
func (res *resolver) elementTypes(container schema.NodeID) classSet {
	if element := res.elementOf(container); element != nil {
		return element
	}
	if table := res.tableClasses(container); table != nil {
		return table
	}
	return res.userElements(container)
}

// forDefinitionType is the classes a for loop binds to one of its target
// variables: the element class when iterating "box.values()" with one target,
// or the second target of "box.items()". Iterating a dict directly yields keys,
// which are never typed.
func (res *resolver) forDefinitionType(loop, declaration schema.NodeID) classSet {
	runner := res.runner
	index := runner.index
	children := index.AST(loop)
	if len(children) < 2 || runner.kind(children[1]) != schema.Call {
		return nil
	}
	pattern, iterable := children[0], children[1]
	name := runner.name(iterable)
	if name == "<operator>.fieldAccess" && res.isFieldAccess(iterable) {
		// Iterating a list field yields its elements, to a single target.
		fact := res.field(res.typeOf(index.Argument(iterable, 1)), res.fieldName(iterable))
		if fact.container && fact.list && runner.kind(pattern) == schema.Identifier && runner.refs[pattern] == declaration {
			return fact.element
		}
		return nil
	}
	source := index.Argument(iterable, 0)
	if (name != "values" && name != "items") || source == 0 || len(index.Arguments(iterable)) != 1 {
		return nil
	}
	element := res.elementOf(source)
	if element == nil {
		return nil
	}
	if name == "values" {
		if runner.kind(pattern) == schema.Identifier && runner.refs[pattern] == declaration {
			return element
		}
		return nil
	}
	if runner.kind(pattern) != schema.Call || !patternOperators[runner.name(pattern)] {
		return nil
	}
	pair := index.AST(pattern)
	if len(pair) == 2 && runner.kind(pair[1]) == schema.Identifier && runner.refs[pair[1]] == declaration &&
		runner.refs[pair[0]] != declaration {
		return element
	}
	return nil
}

// parameterFrame is the provisional type of a parameter while its callers are
// being typed. A call that passes the parameter on, directly or through other
// methods, needs the type that is being computed; the cycle is solved from the
// calls outside it.
type parameterFrame struct {
	depth  int
	set    classSet
	bottom bool
	used   bool
}

// readOpen answers a request for the type of a parameter that is being
// computed. In the first round nothing is assumed: the request counts as an
// assumption (see callerTypes) and yields unknown. In the later rounds it yields
// the set that the previous round computed.
func (res *resolver) readOpen(frame *parameterFrame) classSet {
	frame.used = true
	res.cycles.read(frame.depth)
	if frame.bottom {
		res.assumed++
	}
	return frame.set
}

// parameterTypes is the set of classes that the analyzed call sites pass for a
// positional-or-keyword parameter. A call that may reach the method but is not
// resolved to it, an omitted or unpacked argument, a method that escapes as a
// value, or a decorated definition leaves the parameter unknown.
//
// When a call site passes a value derived from the parameter itself, the type is
// a fixed point: the first round leaves those calls out and the following rounds
// assume the previous result, until the set that the callers pass equals the set
// that was assumed. That set is then closed under the callers, so it holds every
// class the parameter can have if some call outside the cycle starts it, and the
// parameter stays unknown when none does. Nothing that was computed from an
// assumption is cached.
func (res *resolver) parameterTypes(parameter schema.NodeID) classSet {
	frame := &parameterFrame{depth: res.cycles.depth - 1, bottom: true}
	res.open[parameter] = frame
	defer delete(res.open, parameter)
	for round := 0; ; round++ {
		frame.used = false
		value := res.callerTypes(parameter)
		if !frame.used {
			return value
		}
		if value == nil || (!frame.bottom && value.same(frame.set)) {
			return value
		}
		if round > maxCandidates {
			return nil
		}
		frame.bottom, frame.set = false, value
	}
}

// callerTypes is one round of parameterTypes. In the first round a call whose
// target or argument depends on the parameter itself is left out instead of
// making the parameter unknown, because the later rounds account for it.
func (res *resolver) callerTypes(parameter schema.NodeID) classSet {
	value, why := res.callerTypesWhy(parameter)
	if res.reasons != nil {
		if value == nil {
			res.reasons[parameter] = why
		} else {
			delete(res.reasons, parameter)
		}
	}
	return value
}

// callerTypesWhy is callerTypes plus, when the result is unknown, the reason.
func (res *resolver) callerTypesWhy(parameter schema.NodeID) (classSet, blocker) {
	runner := res.runner
	index := runner.index
	if runner.store.Byte(parameter, schema.IsVariadic) != 0 {
		return nil, blocker{reason: BlockVariadic}
	}
	method := index.Owner[parameter]
	name := runner.name(method)
	owner := index.Parent[method]
	names := []string{name}
	if runner.kind(owner) == schema.TypeDecl {
		if res.valueNames[name] {
			return nil, blocker{reason: BlockEscapes}
		}
		if name == "__init__" {
			if res.hasDescendants(owner) {
				return nil, blocker{reason: BlockDescendants}
			}
			names = append(names, runner.name(owner))
		}
	} else if res.valueNames[name] {
		return nil, blocker{reason: BlockEscapes}
	}
	for _, child := range index.AST(method) {
		if runner.kind(child) == schema.Annotation {
			if code := runner.store.String(child, schema.Code); code != "@staticmethod" && code != "@classmethod" {
				return nil, blocker{reason: BlockDecorated, argument: child}
			}
		}
	}
	var sets []classSet
	for _, candidate := range names {
		for _, call := range res.callsByName[candidate] {
			assumed := res.assumed
			resolved := res.target(call)
			if !resolved.has(method) {
				if resolved.empty() || res.mayRunInitializer(resolved, method) {
					if res.assumed != assumed {
						continue
					}
					if resolved.empty() {
						return nil, blocker{reason: BlockUnresolvedCall, call: call}
					}
					return nil, blocker{reason: BlockInitializer, call: call}
				}
				continue
			}
			argument := res.actual(call, parameter)
			if argument == 0 {
				return nil, blocker{reason: BlockUnbound, call: call}
			}
			set := res.typesOf(argument)
			if set == nil {
				if res.assumed != assumed {
					continue
				}
				return nil, blocker{reason: BlockArgument, call: call, argument: argument}
			}
			sets = append(sets, set)
		}
	}
	return res.union(sets...), blocker{}
}

// mayRunInitializer reports whether a constructor call, whose callee list was
// withheld because some class has no analyzed initializer, can still run the
// given method as the initializer of one of its classes.
func (res *resolver) mayRunInitializer(resolved target, method schema.NodeID) bool {
	for _, class := range resolved.classes {
		if res.methodOf(class, "__init__") == method {
			return true
		}
	}
	return false
}

// actual is the argument that a resolved call binds to a parameter, or zero
// when the binding is not certain.
//
// An unpacked argument only makes the binding uncertain where it can take part
// in it. "f(x, **options)" binds x to the first parameter whatever options
// holds, because a key of options that named that parameter as well would be a
// TypeError. A "*items" unpacking shifts every positional argument after it,
// and either kind may supply a parameter that no other argument names or
// positions, which is never bound here.
func (res *resolver) actual(call, parameter schema.NodeID) schema.NodeID {
	runner := res.runner
	index := runner.index
	arguments := index.Arguments(call)
	firstUnpacked := int32(-1)
	for _, argument := range arguments {
		if runner.name(argument) == "<operator>.list_splat" {
			if position := runner.store.Int(argument, schema.ArgumentIndex); firstUnpacked < 0 || position < firstUnpacked {
				firstUnpacked = position
			}
		}
	}
	if receiver := index.Argument(call, 0); receiver != 0 && runner.kind(receiver) == schema.Identifier &&
		res.resolveClass(index.Owner[call], runner.name(receiver)) != 0 {
		for _, member := range index.AST(index.Owner[parameter]) {
			if runner.kind(member) == schema.MethodParameterIn && runner.store.Int(member, schema.Index) == 0 {
				return 0
			}
		}
	}
	label := runner.name(parameter)
	for _, argument := range arguments {
		if runner.store.String(argument, schema.ArgumentName) == label {
			return argument
		}
	}
	position := runner.store.Int(parameter, schema.Index)
	if firstUnpacked >= 0 && position >= firstUnpacked {
		return 0
	}
	for _, argument := range arguments {
		if runner.store.Int(argument, schema.ArgumentIndex) == position {
			if name := runner.name(argument); name == "<operator>.list_splat" || name == "<operator>.dictionary_splat" {
				return 0
			}
			return argument
		}
	}
	return 0
}

package passes

import (
	"sort"
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/semantics"
)

// languageJava is the metadata language of the Java frontend.
const languageJava = "JAVASRC"

// javaLinker holds what linking Java needs beyond the graph: the classes with their
// fields and bases (the table the C++ passes use, so fields are shared by the methods
// of a class in the same way), the methods of each class by name, and the creation
// site of each anonymous class.
type javaLinker struct {
	runner  *runner
	classes *cppLinker
	// declared maps a class to its methods by name; constructors are named <init>.
	declared map[string]map[string][]schema.NodeID
	byFull   map[string][]schema.NodeID
	byName   map[string][]schema.NodeID
	// owner is the class a method is declared in.
	owner map[schema.NodeID]string
	// creation maps an anonymous class to the alloc call that creates it.
	creation map[string]schema.NodeID
	// known is every class full name; declarations maps it to its TYPE_DECL.
	known        map[string]bool
	declarations map[string]schema.NodeID
	// spelled maps each way a class may be written in the source (its full name, and every
	// suffix of it that starts after a "." or a "$") to the classes written so, in class order.
	spelled map[string][]string
	// external indexes the full names of Joern's Java summaries by class, method and arity.
	external map[string][]externalSignature
	// named maps an unresolved call to the full name of the library method it stands for.
	named map[schema.NodeID]string
}

type externalSignature struct {
	fullName   string
	parameters []string
}

func newJavaLinker(runner *runner) *javaLinker {
	store, index := runner.store, runner.index
	classes := &cppLinker{
		runner: runner, members: make(map[string]map[string]schema.NodeID), bases: make(map[string][]string),
		derived: make(map[string][]string), classOf: make(map[schema.NodeID]string),
		lambdaRefs: make(map[schema.NodeID]schema.NodeID), arity: make(map[schema.NodeID]arity),
	}
	linker := &javaLinker{
		runner: runner, classes: classes, declared: make(map[string]map[string][]schema.NodeID),
		byFull: make(map[string][]schema.NodeID), byName: make(map[string][]schema.NodeID),
		owner: make(map[schema.NodeID]string), creation: make(map[string]schema.NodeID), known: make(map[string]bool),
		declarations: make(map[string]schema.NodeID),
	}
	raw := make(map[string][]string)
	first, end := store.NodeRange(schema.TypeDecl)
	for declaration := first; declaration < end; declaration++ {
		if store.Byte(declaration, schema.IsExternal) != 0 {
			continue
		}
		full := store.String(declaration, schema.FullName)
		if full == "" || linker.known[full] {
			continue
		}
		linker.known[full] = true
		linker.declarations[full] = declaration
		for _, child := range index.AST(declaration) {
			switch runner.kind(child) {
			case schema.Member:
				if classes.members[full] == nil {
					classes.members[full] = make(map[string]schema.NodeID)
				}
				classes.members[full][runner.name(child)] = child
			case schema.TypeRef:
				if store.String(child, schema.ParserTypeName) == "inherits_from" {
					raw[full] = append(raw[full], store.String(child, schema.TypeFullName))
				}
			}
		}
		classes.classes = append(classes.classes, full)
	}
	linker.spelled = spellings(classes.classes)
	for _, class := range classes.classes {
		for _, name := range raw[class] {
			if base := linker.resolveClass(name); base != "" && base != class {
				classes.bases[class] = append(classes.bases[class], base)
				classes.derived[base] = append(classes.derived[base], class)
			}
		}
	}
	for _, method := range index.Methods {
		parent := index.Parent[method]
		if parent == 0 || runner.kind(parent) != schema.TypeDecl {
			continue
		}
		class := store.String(parent, schema.FullName)
		linker.owner[method] = class
		classes.classOf[method] = class
		name := runner.name(method)
		if linker.declared[class] == nil {
			linker.declared[class] = make(map[string][]schema.NodeID)
		}
		linker.declared[class][name] = append(linker.declared[class][name], method)
		linker.byFull[store.String(method, schema.FullName)] = append(linker.byFull[store.String(method, schema.FullName)], method)
		if !strings.HasPrefix(name, "<lambda>") {
			linker.byName[name] = append(linker.byName[name], method)
		}
	}
	// A lambda is the method its METHOD_REF names; the class of a method it is written in
	// is its own when it has no this.
	first, end = store.NodeRange(schema.MethodRef)
	for ref := first; ref < end; ref++ {
		cursor := store.Out(ref, schema.Ref)
		for cursor.Next() {
			classes.lambdaRefs[cursor.Node()] = ref
			// A lambda that does not use this has the class of the method it is written in.
			delete(classes.classOf, cursor.Node())
			for _, parameter := range index.AST(cursor.Node()) {
				if runner.kind(parameter) == schema.MethodParameterIn && store.Int(parameter, schema.Index) == 0 && runner.name(parameter) == "this" {
					classes.classOf[cursor.Node()] = store.String(parameter, schema.TypeFullName)
				}
			}
		}
	}
	// An anonymous class is created by the alloc call whose type is the class.
	first, end = store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if runner.name(call) == "<operator>.alloc" {
			if class := store.String(call, schema.TypeFullName); linker.known[class] && linker.creation[class] == 0 {
				declaration := linker.declarations[class]
				if declaration != 0 && store.String(declaration, schema.ParserTypeName) == "object_creation_expression" {
					linker.creation[class] = call
				}
			}
		}
	}
	return linker
}

// spellings indexes classes by every name the source may write for them: the full name with
// "$" read as ".", its suffixes after a ".", and the suffixes of the full name after a "$".
func spellings(classes []string) map[string][]string {
	spelled := make(map[string][]string, len(classes)*3)
	add := func(name, class string) {
		if name == "" {
			return
		}
		if list := spelled[name]; len(list) > 0 && list[len(list)-1] == class {
			return
		}
		spelled[name] = append(spelled[name], class)
	}
	for _, class := range classes {
		dotted := strings.ReplaceAll(class, "$", ".")
		add(dotted, class)
		for i := 0; i < len(dotted); i++ {
			if dotted[i] == '.' {
				add(dotted[i+1:], class)
			}
		}
		for i := 0; i < len(class); i++ {
			if class[i] == '$' {
				add(class[i+1:], class)
			}
		}
	}
	return spelled
}

// resolveClass finds the analyzed class a name written in the source denotes: the class
// of exactly that full name, else the only class whose full name ends in it, where a
// nested class is written Outer.Inner and named pkg.Outer$Inner.
func (linker *javaLinker) resolveClass(name string) string {
	if name == "" {
		return ""
	}
	if linker.known[name] {
		return name
	}
	if found := linker.spelled[name]; len(found) == 1 {
		return found[0]
	}
	return ""
}

// resolveAll is every analyzed class a name written in the source may denote: a name shared
// by classes of several packages denotes all of them.
func (linker *javaLinker) resolveAll(name string) []string {
	if name == "" {
		return nil
	}
	if linker.known[name] {
		return []string{name}
	}
	return append([]string(nil), linker.spelled[name]...)
}

// classesOfType are the analyzed classes a declared type text names.
func (linker *javaLinker) classesOfType(text string) []string {
	if text == "" || text == "ANY" {
		return nil
	}
	text = strings.TrimSuffix(stripTags(text), "[]")
	if strings.HasSuffix(text, "]") {
		return nil
	}
	return linker.resolveAll(text)
}

// classOfType is the analyzed class a declared type text names, or "".
func (linker *javaLinker) classOfType(text string) string {
	if text == "" || text == "ANY" {
		return ""
	}
	text = strings.TrimSuffix(stripTags(text), "[]")
	if strings.HasSuffix(text, "]") {
		return ""
	}
	return linker.resolveClass(text)
}

// receiverClasses are the analyzed classes the receiver of a call (or the qualifier of a static
// field) names: its declared type, or, for a class name the frontend could not type (a class of
// another file of the package), the name as written.
func (linker *javaLinker) receiverClasses(receiver schema.NodeID) []string {
	runner := linker.runner
	if receiver == 0 {
		return nil
	}
	if classes := linker.classesOfType(runner.store.String(receiver, schema.TypeFullName)); len(classes) > 0 {
		return classes
	}
	switch runner.kind(receiver) {
	case schema.TypeRef:
		return linker.resolveAll(runner.store.String(receiver, schema.Code))
	case schema.Identifier:
		if runner.refs[receiver] == 0 && runner.name(receiver) != "this" {
			return linker.resolveAll(runner.name(receiver))
		}
	}
	return nil
}

// hierarchy is the class and its ancestors, nearest first.
func (linker *javaLinker) hierarchy(class string) []string {
	order := []string{class}
	seen := map[string]bool{class: true}
	for head := 0; head < len(order) && len(order) < 64; head++ {
		for _, base := range linker.classes.bases[order[head]] {
			if !seen[base] {
				seen[base] = true
				order = append(order, base)
			}
		}
	}
	return order
}

// descendants are the classes derived from the class, directly or not.
func (linker *javaLinker) descendants(class string) []string {
	var order []string
	seen := map[string]bool{class: true}
	queue := []string{class}
	for head := 0; head < len(queue) && len(order) < 4096; head++ {
		for _, child := range linker.classes.derived[queue[head]] {
			if !seen[child] {
				seen[child] = true
				order = append(order, child)
				queue = append(queue, child)
			}
		}
	}
	return order
}

// bodyless reports whether a method has no body to analyze: it is abstract or native.
func (linker *javaLinker) bodyless(method schema.NodeID) bool {
	store := linker.runner.store
	for _, child := range linker.runner.index.AST(method) {
		if linker.runner.kind(child) == schema.Modifier {
			switch store.String(child, schema.ModifierType) {
			case "ABSTRACT", "NATIVE":
				return true
			}
		}
	}
	return false
}

// declaredBefore reports whether a declaration is written before a use.
func (linker *javaLinker) declaredBefore(declaration, use schema.NodeID) bool {
	store := linker.runner.store
	dl, ul := store.Uint(declaration, schema.LineNumber), store.Uint(use, schema.LineNumber)
	if dl == 0 || ul == 0 {
		return true
	}
	if dl != ul {
		return dl < ul
	}
	return store.Uint(declaration, schema.ColumnNumber) <= store.Uint(use, schema.ColumnNumber)
}

// linkJava resolves identifiers and calls of a Java graph. An identifier refers to the
// nearest enclosing declaration: a local declared earlier in an enclosing block (or in
// the header of a for loop), a parameter, what a lambda or an anonymous class sees
// where it is written, then, in a method of a class, a field of the class or of one of
// its bases. A call refers to the method of the full name the frontend gave it and, for
// a call on an object, to the methods that override it; a call whose method the frontend
// could not name is resolved by its name, argument count and the declared class of its
// receiver; a call through a lambda variable refers to the lambda.
func (runner *runner) linkJava() {
	linker := newJavaLinker(runner)
	runner.cpp = linker.classes
	runner.java = linker
	linker.linkReferences()
	linker.linkCalls()
}

func (linker *javaLinker) linkReferences() {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	declared := make(map[schema.NodeID]map[string]schema.NodeID)
	declarations := func(scope schema.NodeID) map[string]schema.NodeID {
		if names, done := declared[scope]; done {
			return names
		}
		var names map[string]schema.NodeID
		for _, child := range index.AST(scope) {
			if runner.kind(child) == schema.Local {
				if names == nil {
					names = make(map[string]schema.NodeID)
				}
				if _, duplicate := names[runner.name(child)]; !duplicate {
					names[runner.name(child)] = child
				}
			}
		}
		declared[scope] = names
		return names
	}
	var lookupFrom func(start schema.NodeID, name string, depth int) schema.NodeID
	lookupFrom = func(start schema.NodeID, name string, depth int) schema.NodeID {
		if depth > 16 {
			return 0
		}
		for parent := index.Parent[start]; parent != 0; parent = index.Parent[parent] {
			switch runner.kind(parent) {
			case schema.Block, schema.ControlStructure:
				if local := declarations(parent)[name]; local != 0 && linker.declaredBefore(local, start) {
					return local
				}
			case schema.Method:
				for _, member := range index.AST(parent) {
					if runner.kind(member) == schema.MethodParameterIn && runner.name(member) == name {
						return member
					}
				}
				// A lambda sees what is declared before it in the method it is written in.
				if ref := linker.classes.lambdaRefs[parent]; ref != 0 {
					return lookupFrom(ref, name, depth+1)
				}
			case schema.TypeDecl:
				// An anonymous class sees what is declared before its creation.
				if creation := linker.creation[store.String(parent, schema.FullName)]; creation != 0 {
					return lookupFrom(creation, name, depth+1)
				}
				return 0
			}
		}
		return 0
	}
	first, end := store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if uint32(node)&4095 == 0 && runner.ctx.Err() != nil {
			runner.err = runner.ctx.Err()
			return
		}
		name := runner.name(node)
		declaration := lookupFrom(node, name, 0)
		if declaration == 0 && name != "this" {
			// A name that is no local or parameter may be a field of the class or of a base,
			// or of the class that the class is nested in.
			for class, depth := linker.classes.enclosingClass(index.Owner[node]), 0; class != "" && declaration == 0 && depth < 8; class, depth = linker.outer(class), depth+1 {
				declaration = linker.classes.member(class, name, 0)
			}
		}
		if declaration != 0 {
			runner.refs[node] = declaration
			runner.edge(schema.Ref, node, declaration, 0)
		}
	}
}

// typeCompatible reports whether a value of the type have can be passed where want is
// declared, as far as the two texts show it: an unknown type on either side, boxing, widening
// of numbers and subclassing of analyzed classes are accepted, the rest is not.
func (linker *javaLinker) typeCompatible(have, want string) bool {
	if have == "" || want == "" || have == "ANY" || want == "ANY" || have == want {
		return true
	}
	primitives := map[string]int{"byte": 1, "short": 2, "char": 2, "int": 3, "long": 4, "float": 5, "double": 6, "boolean": 0}
	_, aPrimitive := primitives[have]
	_, bPrimitive := primitives[want]
	switch {
	case aPrimitive && bPrimitive:
		if have == "boolean" || want == "boolean" {
			return false
		}
		return true
	case aPrimitive || bPrimitive:
		other := want
		if bPrimitive {
			other = have
		}
		// A primitive meets a boxed type, a supertype of one or a type variable, never a string,
		// an array or an analyzed class.
		return other != "java.lang.String" && !strings.HasSuffix(other, "[]") && linker.classOfType(other) == ""
	}
	haveArray, wantArray := strings.HasSuffix(have, "[]"), strings.HasSuffix(want, "[]")
	if haveArray != wantArray {
		return want == "java.lang.Object" || have == "java.lang.Object"
	}
	haveClass, wantClass := linker.classOfType(have), linker.classOfType(want)
	if haveClass != "" && wantClass != "" {
		for _, class := range linker.hierarchy(haveClass) {
			if class == wantClass {
				return true
			}
		}
		for _, class := range linker.hierarchy(wantClass) {
			if class == haveClass {
				return true // a cast may have been written; the declared types are the best known
			}
		}
		return false
	}
	if haveClass != "" || wantClass != "" {
		// An analyzed class against a library type: a library supertype such as Object or an
		// interface is possible, the string and the boxed numbers are not.
		other := have
		if haveClass != "" {
			other = want
		}
		switch other {
		case "java.lang.String", "java.lang.Integer", "java.lang.Long", "java.lang.Boolean", "java.lang.Double", "java.lang.Character":
			return false
		}
	}
	return true
}

// narrow keeps the methods whose parameters can take the arguments of the call; a filter that
// leaves nothing is not applied.
func (linker *javaLinker) narrow(call schema.NodeID, methods []schema.NodeID) []schema.NodeID {
	if len(methods) <= 1 {
		return methods
	}
	runner := linker.runner
	var kept []schema.NodeID
	for _, method := range methods {
		parameters := map[int32]string{}
		variadic := int32(0)
		for _, parameter := range runner.index.AST(method) {
			if runner.kind(parameter) == schema.MethodParameterIn {
				parameters[runner.store.Int(parameter, schema.Index)] = runner.store.String(parameter, schema.TypeFullName)
				if runner.store.Byte(parameter, schema.IsVariadic) != 0 {
					variadic = runner.store.Int(parameter, schema.Index)
				}
			}
		}
		ok := true
		for position := int32(1); ; position++ {
			argument := runner.index.Argument(call, position)
			if argument == 0 {
				break
			}
			want := parameters[position]
			if variadic != 0 && position >= variadic {
				continue
			}
			if !linker.typeCompatible(runner.store.String(argument, schema.TypeFullName), want) {
				ok = false
				break
			}
		}
		if ok {
			kept = append(kept, method)
		}
	}
	if len(kept) == 0 {
		return methods
	}
	return kept
}

// accepts reports whether a method can be called with the given number of arguments.
func (linker *javaLinker) accepts(method schema.NodeID, arguments int) bool {
	shape := linker.classes.arityOf(method)
	return arguments >= shape.required && (shape.variadic || arguments <= shape.total)
}

// inherited finds the method a call on an object of the class reaches: the first class of the
// class and its ancestors, nearest first, that declares a method of the name which takes the
// arguments.
func (linker *javaLinker) inherited(class, name string, arguments int) []schema.NodeID {
	for _, candidate := range linker.hierarchy(class) {
		var found []schema.NodeID
		for _, method := range linker.declared[candidate][name] {
			if linker.accepts(method, arguments) {
				found = append(found, method)
			}
		}
		if len(found) > 0 {
			return found
		}
	}
	return nil
}

// overriders are the methods of the classes derived from the scope that have the name of one of
// the methods and take as many arguments, the methods a call on an object of the scope may
// reach. The scope is the classes of the call's receiver, or, without them, the classes the
// methods are declared in.
func (linker *javaLinker) overriders(methods []schema.NodeID, scope []string) []schema.NodeID {
	var result []schema.NodeID
	seen := make(map[schema.NodeID]bool)
	for _, method := range methods {
		seen[method] = true
	}
	for _, method := range methods {
		name := linker.runner.name(method)
		shape := linker.classes.arityOf(method)
		signature := javaParameters(linker.runner.store.String(method, schema.FullName))
		roots := scope
		if len(roots) == 0 {
			roots = []string{linker.owner[method]}
		}
		var classes []string
		for _, root := range roots {
			if root != linker.owner[method] {
				classes = append(classes, root)
			}
			classes = append(classes, linker.descendants(root)...)
		}
		for _, class := range classes {
			var same, loose []schema.NodeID
			for _, other := range linker.declared[class][name] {
				if seen[other] || linker.bodyless(other) || linker.classes.arityOf(other).total != shape.total {
					continue
				}
				loose = append(loose, other)
				if javaParameters(linker.runner.store.String(other, schema.FullName)) == signature {
					same = append(same, other)
				}
			}
			if len(same) == 0 && len(loose) == 1 {
				same = loose
			}
			for _, other := range same {
				seen[other] = true
				result = append(result, other)
			}
		}
	}
	return result
}

// javaParameters is the parameter list of a full name: "p.A.m:int(int,java.lang.String)" is
// "(int,java.lang.String)".
func javaParameters(fullName string) string {
	if at := strings.LastIndex(fullName, "("); at >= 0 {
		return fullName[at:]
	}
	return ""
}

// callees finds the methods a call reaches: the method of the full name the frontend gave the
// call, else the methods that the declared class of the receiver, with its ancestors, has of
// the name and argument count, else, when the receiver's type is not known at all, every
// method of the name and argument count; and with those the methods that override them. More
// methods than the candidate cap leave the call unresolved.
// repair gives a call that the frontend could not resolve the signature and return type of the one
// method it is linked to, as Joern's type inference pass does. Only the method the receiver's own
// class declares repairs it: the call of an inherited method, or of one found by name alone, keeps
// the placeholder, because nothing proves the method is the one that runs.
func (linker *javaLinker) repair(call, callee schema.NodeID) {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	if runner.err != nil || !strings.HasPrefix(store.String(call, schema.Signature), "<unresolvedSignature>") || runner.name(call) == "<init>" {
		return
	}
	// The receiver must have a type of its own: a class found only by the spelling of a name (an
	// identifier with no type, which a static import may make a constant of a library) proves nothing.
	receiver := index.Argument(call, 0)
	if receiver == 0 {
		return
	}
	if typed := store.String(receiver, schema.TypeFullName); typed == "" || typed == "ANY" {
		return
	}
	classes := linker.receiverClasses(receiver)
	if len(classes) != 1 || linker.owner[callee] != classes[0] {
		return
	}
	// With several overloads that could take the arguments, repair only when the argument types match
	// one of them exactly: the linker's own narrowing is lenient (an array fits an unrelated array).
	arguments := 0
	for index.Argument(call, int32(arguments+1)) != 0 {
		arguments++
	}
	var candidates []schema.NodeID
	for _, method := range linker.declared[classes[0]][runner.name(call)] {
		if linker.accepts(method, arguments) {
			candidates = append(candidates, method)
		}
	}
	if len(candidates) != 1 {
		var chosen schema.NodeID
		exact := 0
		for _, method := range candidates {
			if linker.exactArguments(call, method, arguments) {
				chosen = method
				exact++
			}
		}
		if exact != 1 || chosen != callee {
			return
		}
	}
	signature := store.StringID(callee, schema.Signature)
	if store.String(callee, schema.Signature) == "" {
		return
	}
	runner.err = runner.overlay.SetStringID(call, schema.Signature, signature)
	if current := store.String(call, schema.TypeFullName); runner.err != nil || (current != "" && current != "ANY") {
		return
	}
	for _, child := range index.AST(callee) {
		if runner.kind(child) != schema.MethodReturn {
			continue
		}
		// java.lang.Object is mostly an erased type variable, which says nothing of the caller's type.
		if returned := store.String(child, schema.TypeFullName); returned != "" && returned != "ANY" && returned != "java.lang.Object" {
			runner.err = runner.overlay.SetStringID(call, schema.TypeFullName, store.StringID(child, schema.TypeFullName))
			if runner.callTypes == nil {
				runner.callTypes = make(map[schema.NodeID]string)
			}
			runner.callTypes[call] = returned
		}
		return
	}
}

// exactArguments reports whether every argument of the call has a known type equal to the type of the
// method's parameter at its position. A variadic method never matches.
func (linker *javaLinker) exactArguments(call, method schema.NodeID, arguments int) bool {
	runner := linker.runner
	parameters := map[int32]string{}
	for _, parameter := range runner.index.AST(method) {
		if runner.kind(parameter) != schema.MethodParameterIn {
			continue
		}
		if runner.store.Byte(parameter, schema.IsVariadic) != 0 {
			return false
		}
		parameters[runner.store.Int(parameter, schema.Index)] = runner.store.String(parameter, schema.TypeFullName)
	}
	for position := 1; position <= arguments; position++ {
		have := runner.store.String(runner.index.Argument(call, int32(position)), schema.TypeFullName)
		if have == "" || have == "ANY" || have != parameters[int32(position)] {
			return false
		}
	}
	return true
}

func (linker *javaLinker) callees(call schema.NodeID) []schema.NodeID {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	name := runner.name(call)
	arguments := 0
	for index.Argument(call, int32(arguments+1)) != 0 {
		arguments++
	}
	receiver := index.Argument(call, 0)
	receiverType := ""
	if receiver != 0 {
		receiverType = store.String(receiver, schema.TypeFullName)
	}
	classes := linker.receiverClasses(receiver)
	constructor := name == "<init>"
	var found []schema.NodeID
	switch exact := linker.byFull[store.String(call, schema.MethodFullName)]; {
	case len(exact) > 0:
		found = append(found, exact...)
	case len(classes) > 0:
		for _, class := range classes {
			if constructor {
				for _, method := range linker.declared[class]["<init>"] {
					if linker.accepts(method, arguments) {
						found = append(found, method)
					}
				}
			} else {
				found = append(found, linker.inherited(class, name, arguments)...)
			}
		}
	case receiver != 0 && receiverType != "" && receiverType != "ANY":
		// A receiver of a type that is not analyzed (the library, or source that is not there).
		return nil
	case receiver != 0 && runner.kind(receiver) == schema.TypeRef:
		// A class name that names no analyzed class.
		return nil
	case receiver != 0 && linker.libraryRooted(receiver):
		// The value comes out of a chain of calls on a type that is not analyzed.
		return nil
	default:
		// The receiver's type is not known: a call without one is a method of the enclosing
		// class or of its bases, then any method of the name and argument count.
		owner := linker.classes.enclosingClass(index.Owner[call])
		if receiver == 0 && owner != "" && !constructor {
			found = linker.inherited(owner, name, arguments)
		}
		if len(found) == 0 {
			for _, method := range linker.byName[name] {
				if linker.accepts(method, arguments) {
					found = append(found, method)
				}
			}
		}
	}
	found = linker.narrow(call, found)
	if !constructor && len(found) > 0 && !linker.isStatic(found[0]) {
		found = append(found, linker.overriders(found, classes)...)
	}
	// A method without a body has nothing to analyze.
	kept := found[:0]
	for _, method := range found {
		if !linker.bodyless(method) {
			kept = append(kept, method)
		}
	}
	found = kept
	// A name shared by more methods than the cap leaves the call unresolved, as in the Python
	// dispatch, rather than link it to every class that has the name.
	if len(found) > runner.options.MaxCandidates {
		runner.report.CandidateCapHits++
		return nil
	}
	sort.Slice(found, func(i, j int) bool { return found[i] < found[j] })
	return found
}

// libraryRooted reports whether a receiver is the result of a chain of calls that starts outside
// the analyzed source: a static call of a library class (CacheBuilder.newBuilder()), a static call
// of an analyzed class that declares no such method (a builder() that Lombok generates), or a call
// on a value declared with a library type. What a library method returns is not known, but it is not a
// class of the analyzed source that happens to share the method's name, so a call on it is not
// linked by name. A chain of calls that starts in an untyped value, or in an analyzed class, is
// not rooted in the library: the type is merely not known.
func (linker *javaLinker) libraryRooted(receiver schema.NodeID) bool {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	for depth := 0; depth < 64 && runner.kind(receiver) == schema.Call; depth++ {
		inner := index.Argument(receiver, 0)
		var statics []string
		switch {
		case inner == 0:
			// A statically imported call: the class is the namespace of its full name.
			fullName := store.String(receiver, schema.MethodFullName)
			if colon := strings.Index(fullName, ":"); colon >= 0 {
				fullName = fullName[:colon]
			}
			dot := strings.LastIndex(fullName, ".")
			if dot <= 0 || fullName[:dot] == "<unresolvedNamespace>" {
				return false
			}
			statics = linker.resolveAll(fullName[:dot])
		case runner.kind(inner) == schema.TypeRef:
			statics = linker.receiverClasses(inner)
		default:
			if len(linker.receiverClasses(inner)) > 0 {
				return false
			}
			if innerType := store.String(inner, schema.TypeFullName); innerType != "" && innerType != "ANY" {
				return true
			}
			receiver = inner
			continue
		}
		arguments := 0
		for index.Argument(receiver, int32(arguments+1)) != 0 {
			arguments++
		}
		for _, class := range statics {
			if len(linker.inherited(class, store.String(receiver, schema.Name), arguments)) > 0 {
				return false
			}
		}
		return true
	}
	return false
}

// isStatic reports whether a method has no this parameter.
func (linker *javaLinker) isStatic(method schema.NodeID) bool {
	return !linker.classes.arityOf(method).this
}

// lambdaWork bounds the expressions one call's search for the lambda it goes through may visit.
const lambdaWork = 2000

func (linker *javaLinker) linkCalls() {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	var pairs []uint64
	var unresolved []schema.NodeID
	callers := make(map[schema.NodeID][]schema.NodeID)
	first, end := store.NodeRange(schema.Call)
	resolve := func(call schema.NodeID, callees []schema.NodeID) {
		for _, callee := range callees {
			runner.edge(schema.CallEdge, call, callee, 0)
			pairs = append(pairs, analysis.Pair(call, callee))
			callers[callee] = append(callers[callee], call)
		}
		runner.report.ResolvedCalls++
		if len(callees) == 1 && runner.err == nil {
			runner.err = runner.overlay.SetStringID(call, schema.MethodFullName, store.StringID(callees[0], schema.FullName))
			linker.repair(call, callees[0])
		}
	}
	for call := first; call < end; call++ {
		if uint32(call)&4095 == 0 && runner.ctx.Err() != nil {
			runner.err = runner.ctx.Err()
			return
		}
		name := runner.name(call)
		if strings.HasPrefix(name, "<operator>.") || name == "assert" {
			continue
		}
		if runner.err == nil {
			runner.err = runner.overlay.SetByte(call, schema.Flags, store.Byte(call, schema.Flags)&^(UnknownCall|ModeledCall|NameModeledCall))
		}
		if callees := linker.callees(call); len(callees) > 0 {
			resolve(call, callees)
		} else {
			unresolved = append(unresolved, call)
		}
	}
	// A call through a variable that holds a lambda reaches the lambda.
	var lambdaCalls map[schema.NodeID][]schema.NodeID
	if len(unresolved) > 0 {
		pointers := runner.newPointerAnalysis(nil)
		pointers.callers = callers
		pointers.taken = nil
		lambdaCalls = make(map[schema.NodeID][]schema.NodeID)
		for _, call := range unresolved {
			receiver := index.Argument(call, 0)
			if receiver == 0 || runner.kind(receiver) == schema.TypeRef || (runner.kind(receiver) == schema.Identifier && runner.name(receiver) == "this") {
				continue
			}
			switch store.String(receiver, schema.TypeFullName) {
			case "int", "long", "short", "byte", "char", "boolean", "float", "double", "java.lang.String":
				continue
			}
			pointers.work, pointers.exhausted = lambdaWork, false
			set, exact := pointers.values(receiver, 0, make(map[schema.NodeID]bool))
			if !exact || len(set) == 0 || len(set) > runner.options.MaxCandidates {
				continue
			}
			lambdas := true
			for _, method := range set {
				if !strings.HasPrefix(runner.name(method), "<lambda>") {
					lambdas = false
				}
			}
			if lambdas {
				lambdaCalls[call] = set
			}
		}
	}
	remaining := unresolved[:0]
	for _, call := range unresolved {
		if set := lambdaCalls[call]; len(set) > 0 {
			sort.Slice(set, func(i, j int) bool { return set[i] < set[j] })
			resolve(call, set)
			runner.report.IndirectCallsResolved++
			continue
		}
		remaining = append(remaining, call)
	}
	for _, call := range remaining {
		runner.report.UnresolvedCalls++
		if runner.err == nil {
			flags := store.Byte(call, schema.Flags) | UnknownCall
			runner.err = runner.overlay.SetByte(call, schema.Flags, flags)
		}
		linker.nameExternal(call)
	}
	runner.callees = analysis.BuildRelation(store.NodeCount(), pairs)
}

// nameExternal gives an unresolved call the full name of the library method of Joern's Java
// summaries it stands for, when the frontend could not solve the signature (it writes
// <unresolvedSignature>) but the class, the name, the argument count and the argument types
// that are known single one summary out: java.lang.String.split:<unresolvedSignature>(1) is
// java.lang.String.split:java.lang.String[](java.lang.String).
func (linker *javaLinker) nameExternal(call schema.NodeID) {
	runner, store, index := linker.runner, linker.runner.store, linker.runner.index
	full := store.String(call, schema.MethodFullName)
	colon := strings.Index(full, ":<unresolvedSignature>")
	if colon < 0 {
		return
	}
	if linker.external == nil {
		linker.external = make(map[string][]externalSignature)
		for _, name := range semantics.JavaSummaryNames() {
			at := strings.Index(name, ":")
			open := strings.Index(name[at+1:], "(")
			if at < 0 || open < 0 {
				continue
			}
			list := name[at+1+open+1 : len(name)-1]
			var parameters []string
			if list != "" {
				parameters = strings.Split(list, ",")
			}
			key := name[:at]
			linker.external[key] = append(linker.external[key], externalSignature{name, parameters})
		}
	}
	var matches []externalSignature
	for _, candidate := range linker.external[full[:colon]] {
		ok := true
		for position, want := range candidate.parameters {
			argument := index.Argument(call, int32(position+1))
			if argument == 0 {
				ok = false
				break
			}
			have := store.String(argument, schema.TypeFullName)
			if have != "" && have != "ANY" && have != want {
				ok = false
				break
			}
		}
		if ok && index.Argument(call, int32(len(candidate.parameters)+1)) == 0 {
			matches = append(matches, candidate)
		}
	}
	if len(matches) != 1 || runner.err != nil {
		return
	}
	id, err := runner.overlay.Intern(matches[0].fullName)
	if err != nil {
		runner.err = err
		return
	}
	runner.err = runner.overlay.SetStringID(call, schema.MethodFullName, id)
	if linker.named == nil {
		linker.named = make(map[schema.NodeID]string)
	}
	linker.named[call] = matches[0].fullName
}

var javaLimitations = []string{
	"Java analysis follows the base graph of the frontend: there is no symbol solver, so a call is resolved by the full name the frontend gave it, else by name, argument count, the declared class of its receiver and the class hierarchy (inherits_from), and a call on an object also reaches the methods that override it in analyzed subclasses. A call whose receiver has a library type, an abstract method nothing analyzed implements, and a name shared by more than --max-candidates methods stay unresolved. An unresolved call is not a safe verdict: every argument is assumed to flow to its identifier arguments, the receiver included, and to its result, and a path through such an assumption reports it. Calls through a variable that holds a lambda reach the lambda.",
	"Following Joern, a variable is defined by assignment and by being an argument of a call, and an access path (this.f, a.f, a[i]) is defined by a store into it: a use sees the definitions of the variable, of the same path, of a path that contains it and of a path inside it, unless it is only the base of a longer path. Operators follow Joern's default semantics, and the external calls of Joern's default Java summaries (String.split, PrintStream.println, ...) use them, matched by full name; --no-default-semantics removes them. Where the frontend cannot solve a library signature (<unresolvedSignature>), the call takes the full name of the one summary of its class, method name, argument count and known argument types.",
	"Fields are shared: a store into a field of a class reaches the reads of the field in the other methods of the class and its subclasses (and of a static field in every method) through context-free heap edges, whichever instance holds it; a local captured by a lambda or an anonymous class is shared with it. Exceptions: a catch handler is reached from every call and throw of its try body, finally runs after the handlers, and an exception that leaves a callee is not followed. Not modeled: reflection, generics (types are erased), overload resolution by argument types beyond the declared types the frontend records, inner-class access to the fields of the enclosing object, interface default and static initialization order, streams and library callbacks.",
}

// libraryName is the full name nameExternal gave a call, or "". It is safe to call on a nil linker.
func (linker *javaLinker) libraryName(call schema.NodeID) string {
	if linker == nil {
		return ""
	}
	return linker.named[call]
}

// outer is the class a nested, local or anonymous class is declared in, or "": pkg.Outer$Inner is
// declared in pkg.Outer, and pkg.Outer.method.Local$0 in pkg.Outer.
func (linker *javaLinker) outer(class string) string {
	for {
		cut := strings.LastIndexAny(class, "$.")
		if cut < 0 {
			return ""
		}
		class = class[:cut]
		if linker.known[class] {
			return class
		}
	}
}

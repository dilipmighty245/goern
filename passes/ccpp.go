package passes

import (
	"strings"

	"goern/cpg/schema"
)

// cppLinker holds what the C++ linking needs beyond names: the classes with their
// data members and bases, the class of each member function, and which method a
// lambda expression's method reference stands in.
type cppLinker struct {
	runner *runner
	// members maps a class's full name to its data members by name.
	members map[string]map[string]schema.NodeID
	// bases maps a class's full name to the names of its base classes as written.
	bases map[string][]string
	// derived is the inverse of bases, over resolved full names.
	derived map[string][]string
	classes []string
	// classOf maps a method with an implicit this to its class.
	classOf map[schema.NodeID]string
	// lambdaRefs maps a lambda's method to the METHOD_REF that creates it.
	lambdaRefs map[schema.NodeID]schema.NodeID
	// arity caches the parameter counts of methods.
	arity map[schema.NodeID]arity
}

type arity struct {
	required, total int
	variadic, this  bool
}

func newCppLinker(runner *runner) *cppLinker {
	store, index := runner.store, runner.index
	linker := &cppLinker{
		runner: runner, members: make(map[string]map[string]schema.NodeID), bases: make(map[string][]string),
		derived: make(map[string][]string), classOf: make(map[schema.NodeID]string),
		lambdaRefs: make(map[schema.NodeID]schema.NodeID), arity: make(map[schema.NodeID]arity),
	}
	first, end := store.NodeRange(schema.TypeDecl)
	for declaration := first; declaration < end; declaration++ {
		if store.Byte(declaration, schema.IsExternal) != 0 {
			continue
		}
		full := store.String(declaration, schema.FullName)
		for _, child := range index.AST(declaration) {
			switch runner.kind(child) {
			case schema.Member:
				if linker.members[full] == nil {
					linker.members[full] = make(map[string]schema.NodeID)
				}
				linker.members[full][runner.name(child)] = child
			case schema.TypeRef:
				if store.String(child, schema.ParserTypeName) == "base_class" {
					linker.bases[full] = append(linker.bases[full], store.String(child, schema.TypeFullName))
				}
			}
		}
		linker.classes = append(linker.classes, full)
	}
	for class, names := range linker.bases {
		for _, name := range names {
			if base := linker.resolveClass(name); base != "" {
				linker.derived[base] = append(linker.derived[base], class)
			}
		}
	}
	first, end = store.NodeRange(schema.MethodRef)
	for ref := first; ref < end; ref++ {
		cursor := store.Out(ref, schema.Ref)
		for cursor.Next() {
			linker.lambdaRefs[cursor.Node()] = ref
		}
	}
	for _, method := range index.Methods {
		for _, parameter := range index.AST(method) {
			if runner.kind(parameter) == schema.MethodParameterIn && store.Int(parameter, schema.Index) == 0 && runner.name(parameter) == "this" {
				linker.classOf[method] = strings.TrimSuffix(store.String(parameter, schema.TypeFullName), "*")
			}
		}
	}
	return linker
}

// resolveClass finds the class that a name written in the source denotes: the
// class of exactly that full name, else the only class whose full name ends in it.
func (linker *cppLinker) resolveClass(name string) string {
	if name == "" {
		return ""
	}
	if _, ok := linker.members[name]; ok {
		return name
	}
	found := ""
	for _, class := range linker.classes {
		if class == name || strings.HasSuffix(class, "."+name) {
			if found != "" && found != class {
				return ""
			}
			found = class
		}
	}
	return found
}

// enclosingClass is the class whose member function the node is in; a lambda has
// the class of the function it was written in.
func (linker *cppLinker) enclosingClass(method schema.NodeID) string {
	for depth := 0; method != 0 && depth < 16; depth++ {
		if class := linker.classOf[method]; class != "" {
			return class
		}
		ref := linker.lambdaRefs[method]
		if ref == 0 {
			return ""
		}
		method = linker.runner.index.Owner[ref]
	}
	return ""
}

// member finds the data member of a class or of its bases.
func (linker *cppLinker) member(class, name string, depth int) schema.NodeID {
	if class == "" || depth > 8 {
		return 0
	}
	if member := linker.members[class][name]; member != 0 {
		return member
	}
	for _, base := range linker.bases[class] {
		if member := linker.member(linker.resolveClass(base), name, depth+1); member != 0 {
			return member
		}
	}
	return 0
}

// related is the class, its ancestors and its descendants: the classes whose
// member function a call on an object of the class can reach.
func (linker *cppLinker) related(class string) map[string]bool {
	set := map[string]bool{class: true}
	var up func(string, int)
	up = func(name string, depth int) {
		if depth > 8 {
			return
		}
		for _, base := range linker.bases[name] {
			if resolved := linker.resolveClass(base); resolved != "" && !set[resolved] {
				set[resolved] = true
				up(resolved, depth+1)
			}
		}
	}
	var down func(string, int)
	down = func(name string, depth int) {
		if depth > 8 {
			return
		}
		for _, child := range linker.derived[name] {
			if !set[child] {
				set[child] = true
				down(child, depth+1)
			}
		}
	}
	up(class, 0)
	down(class, 0)
	return set
}

// classOfType reduces a declared type such as "const ns::A<int>*&" to the full name
// of the class it names, or "".
func (linker *cppLinker) classOfType(text string) string {
	text = stripTags(text)
	for _, noise := range []string{"const ", "volatile ", "struct ", "class ", "typename "} {
		text = strings.ReplaceAll(text, noise, "")
	}
	text = strings.NewReplacer("*", "", "&", "", "[]", "", " ", "", "::", ".").Replace(text)
	return linker.resolveClass(text)
}

func stripTags(text string) string {
	var out strings.Builder
	depth := 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '<':
			depth++
		case c == '>' && depth > 0:
			depth--
		case depth == 0:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func (linker *cppLinker) arityOf(method schema.NodeID) arity {
	if known, ok := linker.arity[method]; ok {
		return known
	}
	var result arity
	for _, parameter := range linker.runner.index.AST(method) {
		if linker.runner.kind(parameter) != schema.MethodParameterIn {
			continue
		}
		switch {
		case linker.runner.store.Int(parameter, schema.Index) == 0 && linker.runner.name(parameter) == "this":
			result.this = true
		case linker.runner.store.Byte(parameter, schema.IsVariadic) != 0:
			result.variadic = true
		default:
			result.total++
			if linker.runner.store.String(parameter, schema.ParserTypeName) != "optional_parameter_declaration" {
				result.required = result.total
			}
		}
	}
	linker.arity[method] = result
	return result
}

// refine narrows the functions of a call's name to those the call can reach, as
// far as the syntax shows: the argument count (default arguments and variadics
// allowed), whether the call has a receiver, and the receiver's declared class
// with its bases and derived classes. A filter that leaves nothing is not applied.
func (linker *cppLinker) refine(call schema.NodeID, candidates []schema.NodeID) []schema.NodeID {
	if len(candidates) <= 1 {
		return candidates
	}
	runner, index := linker.runner, linker.runner.index
	arguments := 0
	for index.Argument(call, int32(arguments+1)) != 0 {
		arguments++
	}
	receiver := index.Argument(call, 0)
	keep := func(candidates []schema.NodeID, accept func(schema.NodeID) bool) []schema.NodeID {
		var kept []schema.NodeID
		for _, candidate := range candidates {
			if accept(candidate) {
				kept = append(kept, candidate)
			}
		}
		if len(kept) == 0 {
			return candidates
		}
		return kept
	}
	candidates = keep(candidates, func(method schema.NodeID) bool {
		shape := linker.arityOf(method)
		return arguments >= shape.required && (shape.variadic || arguments <= shape.total)
	})
	if len(candidates) > 1 {
		// Overloads of one arity: keep those whose parameter types can take the arguments
		// whose types the syntax shows (a literal, a variable with a declared type).
		candidates = keep(candidates, func(method schema.NodeID) bool { return linker.typesAccept(call, method) })
	}
	if receiver != 0 {
		candidates = keep(candidates, func(method schema.NodeID) bool { return linker.arityOf(method).this })
		if declaration := runner.refs[receiver]; declaration != 0 {
			if class := linker.classOfType(runner.store.String(declaration, schema.TypeFullName)); class != "" {
				related := linker.related(class)
				candidates = keep(candidates, func(method schema.NodeID) bool { return related[linker.classOf[method]] })
			}
		}
	}
	// Without types, a method name such as size or get belongs to many classes. As
	// for function pointers and Python dispatch, more candidates than the cap leave
	// the call unresolved rather than link it to every class that has the name.
	if len(candidates) > runner.options.MaxCandidates {
		for _, candidate := range candidates {
			if !linker.arityOf(candidate).this {
				return candidates
			}
		}
		runner.report.CandidateCapHits++
		return nil
	}
	return candidates
}

var numericTypes = map[string]bool{"int": true, "long": true, "short": true, "char": true, "float": true, "double": true, "bool": true,
	"unsigned": true, "size_t": true, "int8_t": true, "int16_t": true, "int32_t": true, "int64_t": true, "uint8_t": true,
	"uint16_t": true, "uint32_t": true, "uint64_t": true, "unsignedint": true, "unsignedlong": true, "longlong": true, "unsignedchar": true}

// plainType reduces a declared type to its name: no qualifiers, references, pointers or arguments.
func plainType(text string) string {
	text = stripTags(text)
	for _, noise := range []string{"const ", "volatile ", "struct ", "class ", "unsigned ", "signed "} {
		text = strings.ReplaceAll(text, noise, "")
	}
	return strings.NewReplacer("*", "", "&", "", "[]", "", " ", "", "::", ".").Replace(text)
}

// typesAccept reports whether every argument whose type is known can bind to the
// parameter at its position: the same plain type, two numeric types, a pointer or
// array to a pointer, or an unknown on either side.
func (linker *cppLinker) typesAccept(call, method schema.NodeID) bool {
	runner := linker.runner
	parameters := map[int32]string{}
	for _, parameter := range runner.index.AST(method) {
		if runner.kind(parameter) == schema.MethodParameterIn {
			parameters[runner.store.Int(parameter, schema.Index)] = runner.store.String(parameter, schema.TypeFullName)
		}
	}
	for position := int32(1); ; position++ {
		argument := runner.index.Argument(call, position)
		if argument == 0 {
			return true
		}
		want, ok := parameters[position]
		if !ok || want == "" {
			continue
		}
		have := ""
		switch runner.kind(argument) {
		case schema.Literal:
			have = runner.store.String(argument, schema.TypeFullName)
		case schema.Identifier:
			if declaration := runner.refs[argument]; declaration != 0 {
				have = runner.store.String(declaration, schema.TypeFullName)
			}
		}
		if have == "" || have == "ANY" || want == "ANY" {
			continue
		}
		a, b := plainType(have), plainType(want)
		pointerA, pointerB := strings.ContainsAny(have, "*["), strings.ContainsAny(want, "*[")
		switch {
		case a == b && pointerA == pointerB:
		case numericTypes[a] && numericTypes[b] && !pointerA && !pointerB:
		case pointerA && pointerB && (a == "void" || b == "void" || a == b):
		case a == "" || b == "" || a == "auto" || b == "auto":
		case linker.classOfType(have) != "" && linker.classOfType(want) != "" && linker.related(linker.classOfType(have))[linker.classOfType(want)]:
		default:
			return false
		}
	}
}

package passes

import "goern/cpg/schema"

// inheritance emits one INHERITS_FROM edge from a class to each base class it
// declares, for the languages whose frontends record a base class as a TypeRef
// AST child of the TYPE_DECL: C++ (ParserTypeName "base_class"), Java
// (ParserTypeName "inherits_from") and Python (every TypeRef child). Go and
// JavaScript frontends do not represent embedding or extends/implements as a
// TypeRef, so neither is covered here.
func (runner *runner) inheritance() {
	switch runner.language {
	case languageC, languageJava:
		runner.inheritanceFromParserType(gateFor(runner.language))
	case languagePython:
		runner.inheritanceFromParserType(func(string) bool { return true })
	}
}

func gateFor(language string) func(string) bool {
	if language == languageJava {
		return func(parser string) bool { return parser == "inherits_from" }
	}
	return func(parser string) bool { return parser == "base_class" }
}

// inheritanceFromParserType resolves each class's base names independently of
// any linker, so it does not depend on the per-language, sometimes
// as-written-sometimes-resolved shape of cppLinker.bases. A base name resolves
// to the class of exactly that full name, else the only analyzed class whose
// full name ends in it; failing both, the external stub of exactly that full
// name, so a library base such as java.lang.Object gets an edge too. A stub is
// never matched by suffix. An ambiguous or unmatched name emits no edge.
func (runner *runner) inheritanceFromParserType(keep func(parser string) bool) {
	store, index := runner.store, runner.index
	first, end := store.NodeRange(schema.TypeDecl)
	var classes []string
	byFull := make(map[string]schema.NodeID, end-first)
	external := make(map[string]schema.NodeID)
	for class := first; class < end; class++ {
		full := store.String(class, schema.FullName)
		if store.Byte(class, schema.IsExternal) != 0 {
			if full != "" {
				external[full] = class
			}
			continue
		}
		if full == "" {
			continue
		}
		classes = append(classes, full)
		byFull[full] = class
	}
	resolve := func(name string) schema.NodeID {
		if name == "" {
			return 0
		}
		if node, ok := byFull[name]; ok {
			return node
		}
		var found schema.NodeID
		for _, full := range classes {
			if hasDottedSuffix(full, name) {
				if found != 0 && found != byFull[full] {
					return 0
				}
				found = byFull[full]
			}
		}
		if found != 0 {
			return found
		}
		return external[name]
	}
	for class := first; class < end; class++ {
		if runner.err != nil {
			return
		}
		for _, child := range index.AST(class) {
			if runner.kind(child) != schema.TypeRef || !keep(store.String(child, schema.ParserTypeName)) {
				continue
			}
			base := resolve(store.String(child, schema.TypeFullName))
			if base != 0 && base != class {
				runner.edge(schema.InheritsFrom, class, base, 0)
			}
		}
	}
}

// hasDottedSuffix reports whether full is name, or ends in name preceded by a dot.
func hasDottedSuffix(full, name string) bool {
	if full == name {
		return true
	}
	if len(full) <= len(name) {
		return false
	}
	suffix := full[len(full)-len(name):]
	return suffix == name && full[len(full)-len(name)-1] == '.'
}

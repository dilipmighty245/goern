package passes

import "goern/cpg/schema"

// aliasOf emits one ALIAS_OF edge from each alias TypeDecl to the TypeDecl it
// names. JavaScript/TypeScript and Go frontends record an alias target as a
// TypeRef AST child of the TypeDecl with ParserTypeName "alias_of"; the C and
// C++ frontend, like c2cpg, writes it as the TypeDecl's AliasTypeFullName.
//
// Supported languages: JavaScript/TypeScript (languageJS), Go (languageGo) and
// C/C++ (languageC). Other languages return early without emitting any edges.
//
// Several TypeDecls can share one full name in C (`typedef struct foo foo;`).
// The resolution map then keeps the one that is not itself an alias, so that
// the typedef is linked to the struct and not to itself.
//
// The resolution byFull map includes external TypeDecls (IsExternal=1), which is
// the key difference from inheritanceFromParserType: alias targets are frequently
// external (stdlib types, language primitives) so stubs created by addExternalStubs
// must be resolvable here.
//
// Only direct alias edges are emitted; alias chains (A→B→C) are not transitively
// closed. For TypeScript, complex types (unions, intersections) emit no edge
// because declaredType returns "ANY", which isStubSentinel treats as a sentinel
// and no stub TypeDecl is created.
func (runner *runner) aliasOf() {
	switch runner.language {
	case languageJS, languageGo, languageC:
	default:
		return
	}
	store, index := runner.store, runner.index
	first, end := store.NodeRange(schema.TypeDecl)
	allFulls := make([]string, 0, int(end-first))
	byFull := make(map[string]schema.NodeID, int(end-first))
	for td := first; td < end; td++ {
		full := store.String(td, schema.FullName)
		if full == "" {
			continue
		}
		prior, seen := byFull[full]
		if !seen {
			allFulls = append(allFulls, full)
		} else if store.String(prior, schema.AliasTypeFullName) == "" && store.String(td, schema.AliasTypeFullName) != "" {
			continue
		}
		byFull[full] = td
	}
	for td := first; td < end; td++ {
		if runner.err != nil {
			return
		}
		if store.Byte(td, schema.IsExternal) != 0 {
			continue
		}
		if alias := store.String(td, schema.AliasTypeFullName); alias != "" {
			if target := resolveAliasTarget(byFull, allFulls, alias); target != 0 && target != td {
				runner.edge(schema.AliasOf, td, target, 0)
			}
		}
		for _, child := range index.AST(td) {
			if runner.kind(child) != schema.TypeRef {
				continue
			}
			if store.String(child, schema.ParserTypeName) != "alias_of" {
				continue
			}
			targetFull := store.String(child, schema.TypeFullName)
			target := resolveAliasTarget(byFull, allFulls, targetFull)
			if target != 0 && target != td {
				runner.edge(schema.AliasOf, td, target, 0)
			}
		}
	}
}

// resolveAliasTarget looks up name in byFull (exact match first, then suffix
// fallback using hasPathSuffix). Returns 0 if not found or ambiguous.
func resolveAliasTarget(byFull map[string]schema.NodeID, allFulls []string, name string) schema.NodeID {
	if name == "" {
		return 0
	}
	if node, ok := byFull[name]; ok {
		return node
	}
	var found schema.NodeID
	for _, full := range allFulls {
		if hasPathSuffix(full, name) {
			if found != 0 && found != byFull[full] {
				return 0
			}
			found = byFull[full]
		}
	}
	return found
}

// hasPathSuffix reports whether full is name, or ends in name preceded by '.' or '/'.
// The '/' separator handles Go import-path prefixes (e.g. "github.com/foo/pkg.T"
// matches suffix "pkg.T").
func hasPathSuffix(full, name string) bool {
	if full == name {
		return true
	}
	if len(full) <= len(name) {
		return false
	}
	sep := full[len(full)-len(name)-1]
	suffix := full[len(full)-len(name):]
	return suffix == name && (sep == '.' || sep == '/')
}

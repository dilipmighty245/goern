package passes

import (
	"path"
	"strings"

	"goern/cpg/schema"
)

// jsBinding says that a variable holds a module or a name exported by one: the module
// specifier and the exported name ("*" for the module itself or a namespace, "default" for
// the default export).
type jsBinding struct {
	module, imported string
}

// jsExtensions are the suffixes tried, in order, when a specifier names no file as written.
var jsExtensions = []string{".js", ".mjs", ".cjs", ".jsx"}

// jsModules resolves the modules that import and require name to the files of the graph.
type jsModules struct {
	runner   *runner
	files    map[string]bool
	bindings map[schema.NodeID]jsBinding
}

// newJSModules collects the files of the graph (every file has a program method) and the
// variables that hold a module: import bindings, and variables assigned from require("m")
// or from a member of one (const { a } = require("m") is lowered to a = _tmp.a).
func newJSModules(runner *runner) *jsModules {
	store := runner.store
	modules := &jsModules{runner: runner, files: make(map[string]bool), bindings: make(map[schema.NodeID]jsBinding)}
	for _, method := range runner.index.Methods {
		if strings.HasSuffix(runner.name(method), ":program") {
			modules.files[path.Clean(strings.ReplaceAll(store.String(method, schema.Filename), "\\", "/"))] = true
		}
	}
	type importKey struct {
		file, name string
	}
	imports := make(map[importKey]jsBinding)
	first, end := store.NodeRange(schema.Unknown)
	for node := first; node < end; node++ {
		if store.String(node, schema.ParserTypeName) != "import_statement" || runner.name(node) == "" {
			continue
		}
		key := importKey{store.String(node, schema.Filename), runner.name(node)}
		if _, seen := imports[key]; !seen {
			imports[key] = jsBinding{store.String(node, schema.FullName), store.String(node, schema.Value)}
		}
	}
	first, end = store.NodeRange(schema.Local)
	for node := first; node < end; node++ {
		if store.String(node, schema.ParserTypeName) != "import_binding" {
			continue
		}
		if binding, ok := imports[importKey{store.String(node, schema.Filename), runner.name(node)}]; ok {
			modules.bindings[node] = binding
		}
	}
	first, end = store.NodeRange(schema.Call)
	for pass := 0; pass < 2; pass++ {
		for call := first; call < end; call++ {
			if runner.name(call) != "<operator>.assignment" {
				continue
			}
			target, value := runner.index.Argument(call, 1), runner.index.Argument(call, 2)
			if target == 0 || value == 0 || runner.kind(target) != schema.Identifier || runner.refs[target] == 0 {
				continue
			}
			if binding, ok := modules.moduleOf(value); ok {
				modules.bindings[runner.refs[target]] = binding
			}
		}
	}
	return modules
}

// moduleOf recognizes an expression that evaluates to a module or to a name exported by one:
// require("m"), a variable that holds one, a member of either, and an assignment of one
// (a chained call require("m").f() is lowered to (_tmp = require("m")).f()).
func (modules *jsModules) moduleOf(node schema.NodeID) (jsBinding, bool) {
	runner := modules.runner
	switch runner.kind(node) {
	case schema.Identifier:
		binding, ok := modules.bindings[runner.refs[node]]
		return binding, ok
	case schema.Call:
		if (runner.name(node) == "require" || runner.name(node) == "import") && runner.index.Argument(node, 2) == 0 {
			if argument := runner.index.Argument(node, 1); argument != 0 && runner.kind(argument) == schema.Literal {
				specifier := strings.Trim(runner.store.String(argument, schema.Code), "'\"`")
				if specifier != "" {
					return jsBinding{specifier, "*"}, true
				}
			}
			return jsBinding{}, false
		}
		if runner.name(node) == "<operator>.assignment" {
			if value := runner.index.Argument(node, 2); value != 0 {
				return modules.moduleOf(value)
			}
			return jsBinding{}, false
		}
		if runner.name(node) == "<operator>.fieldAccess" {
			if object, field := runner.index.Argument(node, 1), runner.index.Argument(node, 2); object != 0 && field != 0 {
				if inner, ok := modules.moduleOf(object); ok && inner.imported == "*" {
					return jsBinding{inner.module, runner.name(field)}, true
				}
			}
		}
	}
	return jsBinding{}, false
}

// resolve returns the file that a specifier written in a file names: only relative
// specifiers can name a file of the analyzed sources, a package name never does.
func (modules *jsModules) resolve(importer, specifier string) (string, bool) {
	if !strings.HasPrefix(specifier, "./") && !strings.HasPrefix(specifier, "../") && specifier != "." && specifier != ".." {
		return "", false
	}
	base := path.Join(path.Dir(strings.ReplaceAll(importer, "\\", "/")), specifier)
	candidates := []string{base}
	for _, extension := range jsExtensions {
		candidates = append(candidates, base+extension)
	}
	for _, extension := range jsExtensions {
		candidates = append(candidates, path.Join(base, "index"+extension))
	}
	for _, candidate := range candidates {
		if modules.files[candidate] {
			return candidate, true
		}
	}
	return "", false
}

// restrict keeps the callees that the module of a binding defines. A module that is not one of
// the analyzed files (a package, a missing file) has none of them, so the call stays unresolved;
// a module that exports no function of that name (a re-export) leaves the callees as they are.
func (modules *jsModules) restrict(callees []schema.NodeID, binding jsBinding, importer schema.NodeID) []schema.NodeID {
	file, ok := modules.resolve(modules.runner.store.String(importer, schema.Filename), binding.module)
	if !ok {
		return nil
	}
	var kept []schema.NodeID
	for _, callee := range callees {
		if path.Clean(strings.ReplaceAll(modules.runner.store.String(callee, schema.Filename), "\\", "/")) == file {
			kept = append(kept, callee)
		}
	}
	if len(kept) == 0 {
		return callees
	}
	return kept
}

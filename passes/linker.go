package passes

import (
	"path"
	"strings"

	"goern/cpg/schema"
	"goern/internal/analysis"
)

type symbolKey struct {
	scope schema.NodeID
	name  string
}
type imported struct{ module, name string }

func moduleName(filename string) string {
	filename = strings.TrimSuffix(filename, path.Ext(filename))
	filename = strings.TrimSuffix(filename, "/__init__")
	return strings.ReplaceAll(filename, "/", ".")
}

func (runner *runner) link() {
	declarations := make(map[symbolKey]schema.NodeID)
	methods := make(map[symbolKey]schema.NodeID)
	modules := make(map[string]schema.NodeID)
	imports := make(map[symbolKey]imported)
	classes := make(map[symbolKey]schema.NodeID)
	classMethods := make(map[symbolKey]schema.NodeID)
	store, index := runner.store, runner.index
	for _, method := range index.Methods {
		if runner.name(method) == "<module>" {
			modules[moduleName(store.String(method, schema.Filename))] = method
		}
		methods[symbolKey{index.Lexical[method], runner.name(method)}] = method
		if runner.kind(index.Parent[method]) == schema.TypeDecl {
			classMethods[symbolKey{index.Parent[method], runner.name(method)}] = method
		}
	}
	first, end := store.NodeRange(schema.TypeDecl)
	for node := first; node < end; node++ {
		if store.Byte(node, schema.IsExternal) != 0 {
			continue
		}
		classes[symbolKey{index.Owner[node], runner.name(node)}] = node
	}
	for _, method := range index.Methods {
		for _, node := range index.Members(method) {
			switch runner.kind(node) {
			case schema.Local, schema.MethodParameterIn:
				declarations[symbolKey{method, runner.name(node)}] = node
			case schema.Unknown:
				parser := store.String(node, schema.ParserTypeName)
				if parser == "import_statement" || parser == "import_from_statement" {
					module := store.String(node, schema.FullName)
					if strings.HasPrefix(module, ".") {
						filename := store.String(node, schema.Filename)
						pack := moduleName(filename)
						if !strings.HasSuffix(filename, "/__init__.py") {
							if dot := strings.LastIndex(pack, "."); dot >= 0 {
								pack = pack[:dot]
							} else {
								pack = ""
							}
						}
						depth := len(module) - len(strings.TrimLeft(module, "."))
						for depth > 1 {
							if dot := strings.LastIndex(pack, "."); dot >= 0 {
								pack = pack[:dot]
							} else {
								pack = ""
							}
							depth--
						}
						suffix := strings.TrimLeft(module, ".")
						module = strings.Trim(pack+"."+suffix, ".")
					}
					name := store.String(node, schema.Value)
					if parser == "import_statement" && runner.name(node) == strings.Split(module, ".")[0] {
						module = runner.name(node)
					}
					imports[symbolKey{method, runner.name(node)}] = imported{module, name}
				}
			}
		}
	}
	lookupDecl := func(method schema.NodeID, name string) schema.NodeID {
		for scope, depth := method, 0; scope != 0 && depth < 512; scope, depth = index.Lexical[scope], depth+1 {
			if node := declarations[symbolKey{scope, name}]; node != 0 {
				return node
			}
		}
		return 0
	}
	first, end = store.NodeRange(schema.Identifier)
	for node := first; node < end; node++ {
		if declaration := lookupDecl(index.Owner[node], runner.name(node)); declaration != 0 {
			runner.refs[node] = declaration
			runner.edge(schema.Ref, node, declaration, 0)
		}
	}
	// Preserve lambda references authored by the frontend when replacing REF.
	first, end = store.NodeRange(schema.MethodRef)
	for node := first; node < end; node++ {
		cursor := store.Out(node, schema.Ref)
		for cursor.Next() {
			runner.edge(schema.Ref, node, cursor.Node(), cursor.Property())
		}
	}
	res := newResolver(runner)
	runner.resolve = res
	res.declarations, res.methods, res.classMethods = declarations, methods, classMethods
	res.classes, res.modules, res.imports = classes, modules, imports
	res.collectDefinitions()
	first, end = store.NodeRange(schema.Call)
	var callPairs []uint64
	for node := first; node < end; node++ {
		name := runner.name(node)
		if strings.HasPrefix(name, "<operator>.") {
			continue
		}
		if runner.err == nil {
			runner.err = runner.overlay.SetByte(node, schema.Flags, store.Byte(node, schema.Flags)&^(UnknownCall|ModeledCall|NameModeledCall))
		}
		if callees := res.target(node).callees; len(callees) > 0 {
			for _, callee := range callees {
				runner.edge(schema.CallEdge, node, callee, 0)
				callPairs = append(callPairs, analysis.Pair(node, callee))
			}
			runner.report.ResolvedCalls++
			if len(callees) == 1 && runner.err == nil {
				runner.err = runner.overlay.SetStringID(node, schema.MethodFullName, store.StringID(callees[0], schema.FullName))
			}
		} else {
			runner.report.UnresolvedCalls++
			if runner.err == nil {
				runner.err = runner.overlay.SetByte(node, schema.Flags, (store.Byte(node, schema.Flags)&^ModeledCall)|UnknownCall)
			}
		}
	}
	runner.callees = analysis.BuildRelation(store.NodeCount(), callPairs)
}

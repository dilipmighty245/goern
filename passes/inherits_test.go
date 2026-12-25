package passes

import (
	"context"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// buildInheritanceGraph creates one TYPE_DECL per name in classes, each with one
// TypeRef AST child per entry in bases naming that class, carrying the given
// parser type and referring to the given full name.
func buildInheritanceGraph(tester *testing.T, classes []string, bases map[string][]struct{ parser, full string }) (*graph.Graph, map[string]schema.NodeID) {
	builder := graph.NewBuilder(graph.Options{})
	nodes := make(map[string]graph.Handle, len(classes))
	for _, name := range classes {
		handle, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(handle, schema.FullName, name); err != nil {
			tester.Fatal(err)
		}
		nodes[name] = handle
	}
	for name, refs := range bases {
		for _, ref := range refs {
			child, err := builder.AddNode(schema.TypeRef)
			if err != nil {
				tester.Fatal(err)
			}
			if err := builder.SetString(child, schema.ParserTypeName, ref.parser); err != nil {
				tester.Fatal(err)
			}
			if err := builder.SetString(child, schema.TypeFullName, ref.full); err != nil {
				tester.Fatal(err)
			}
			if err := builder.AddEdge(schema.AST, nodes[name], child); err != nil {
				tester.Fatal(err)
			}
		}
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	resolved := make(map[string]schema.NodeID, len(nodes))
	for name, handle := range nodes {
		resolved[name] = ids.Resolve(handle)
	}
	return base, resolved
}

func runInheritance(tester *testing.T, base *graph.Graph, language string) *graph.Graph {
	index, err := analysis.NewIndex(context.Background(), base)
	if err != nil {
		tester.Fatal(err)
	}
	overlay, err := graph.NewOverlay(base, schema.InheritsFrom)
	if err != nil {
		tester.Fatal(err)
	}
	runner := &runner{ctx: context.Background(), store: base, index: index, overlay: overlay, language: language, options: Options{MaxEdges: 10000}}
	runner.inheritance()
	if runner.err != nil {
		tester.Fatal(runner.err)
	}
	store, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}

func inheritsFrom(store *graph.Graph, class schema.NodeID) []schema.NodeID {
	cursor := store.Out(class, schema.InheritsFrom)
	var got []schema.NodeID
	for cursor.Next() {
		got = append(got, cursor.Node())
	}
	return got
}

func TestInheritsFromCpp(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"Base", "Child", "Other"},
		map[string][]struct{ parser, full string }{
			"Child": {{"base_class", "Base"}, {"other_tag", "Other"}},
		})
	store := runInheritance(tester, base, languageC)
	got := inheritsFrom(store, nodes["Child"])
	if len(got) != 1 || got[0] != nodes["Base"] {
		tester.Fatalf("Child INHERITS_FROM: got %v want [Base]", got)
	}
	if got := inheritsFrom(store, nodes["Base"]); len(got) != 0 {
		tester.Fatalf("Base INHERITS_FROM: got %v want none", got)
	}
}

func TestInheritsFromJavaRequiresParserTag(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"Base", "Child"},
		map[string][]struct{ parser, full string }{
			"Child": {{"base_class", "Base"}},
		})
	store := runInheritance(tester, base, languageJava)
	if got := inheritsFrom(store, nodes["Child"]); len(got) != 0 {
		tester.Fatalf("Child INHERITS_FROM with C++ parser tag under Java: got %v want none", got)
	}
}

func TestInheritsFromJava(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"Base", "Child"},
		map[string][]struct{ parser, full string }{
			"Child": {{"inherits_from", "Base"}},
		})
	store := runInheritance(tester, base, languageJava)
	got := inheritsFrom(store, nodes["Child"])
	if len(got) != 1 || got[0] != nodes["Base"] {
		tester.Fatalf("Child INHERITS_FROM: got %v want [Base]", got)
	}
}

func TestInheritsFromPythonUngated(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"Base", "Child"},
		map[string][]struct{ parser, full string }{
			"Child": {{"", "Base"}},
		})
	store := runInheritance(tester, base, languagePython)
	got := inheritsFrom(store, nodes["Child"])
	if len(got) != 1 || got[0] != nodes["Base"] {
		tester.Fatalf("Child INHERITS_FROM: got %v want [Base]", got)
	}
}

func TestInheritsFromResolvesUnambiguousSuffix(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"pkg.Base", "Child"},
		map[string][]struct{ parser, full string }{
			"Child": {{"base_class", "Base"}},
		})
	store := runInheritance(tester, base, languageC)
	got := inheritsFrom(store, nodes["Child"])
	if len(got) != 1 || got[0] != nodes["pkg.Base"] {
		tester.Fatalf("Child INHERITS_FROM: got %v want [pkg.Base]", got)
	}
}

func TestInheritsFromAmbiguousSuffixEmitsNoEdge(tester *testing.T) {
	base, nodes := buildInheritanceGraph(tester,
		[]string{"pkg1.Base", "pkg2.Base", "Child"},
		map[string][]struct{ parser, full string }{
			"Child": {{"base_class", "Base"}},
		})
	store := runInheritance(tester, base, languageC)
	if got := inheritsFrom(store, nodes["Child"]); len(got) != 0 {
		tester.Fatalf("Child INHERITS_FROM: got %v want none (ambiguous)", got)
	}
}

// buildExternalBaseGraph is Child declaring one inherits_from TypeRef to base,
// plus one TYPE_DECL stub per name in externals, marked IsExternal like the
// stubs addExternalStubs creates.
func buildExternalBaseGraph(tester *testing.T, base string, externals []string) (*graph.Graph, schema.NodeID, map[string]schema.NodeID) {
	builder := graph.NewBuilder(graph.Options{})
	child, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(child, schema.FullName, "app.Child"); err != nil {
		tester.Fatal(err)
	}
	stubs := make(map[string]graph.Handle, len(externals))
	for _, full := range externals {
		stub, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(stub, schema.FullName, full); err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetByte(stub, schema.IsExternal, 1); err != nil {
			tester.Fatal(err)
		}
		stubs[full] = stub
	}
	ref, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.ParserTypeName, "inherits_from"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.TypeFullName, base); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, child, ref); err != nil {
		tester.Fatal(err)
	}
	graphValue, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	resolved := make(map[string]schema.NodeID, len(stubs))
	for full, handle := range stubs {
		resolved[full] = ids.Resolve(handle)
	}
	return graphValue, ids.Resolve(child), resolved
}

func TestInheritsFromJavaLibraryBase(tester *testing.T) {
	base, child, stubs := buildExternalBaseGraph(tester, "java.lang.Object", []string{"java.lang.Object"})
	store := runInheritance(tester, base, languageJava)
	got := inheritsFrom(store, child)
	if len(got) != 1 || got[0] != stubs["java.lang.Object"] {
		tester.Fatalf("Child INHERITS_FROM: got %v want [java.lang.Object stub]", got)
	}
}

func TestInheritsFromExternalNeedsExactName(tester *testing.T) {
	base, child, _ := buildExternalBaseGraph(tester, "Object", []string{"java.lang.Object"})
	store := runInheritance(tester, base, languageJava)
	if got := inheritsFrom(store, child); len(got) != 0 {
		tester.Fatalf("short name must not match a library stub by suffix: got %v want none", got)
	}
}

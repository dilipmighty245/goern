package passes

import (
	"context"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
)

// buildAliasGraph creates a base graph with TypeDecl nodes for each aliaser,
// each with one TypeRef AST child (ParserTypeName="alias_of",
// TypeFullName = aliaser.typeFullName). existingTargets is a list of TypeDecl
// FullNames that exist in the graph without being aliasers.
// Returns the frozen graph and a map from FullName to NodeID for all TypeDecls.
func buildAliasGraph(
	tester testing.TB,
	aliasers []struct{ name, typeFullName string },
	existingTargets []string,
) (*graph.Graph, map[string]schema.NodeID) {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})
	nodes := make(map[string]graph.Handle, len(aliasers)+len(existingTargets))

	for _, a := range aliasers {
		td, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(td, schema.FullName, a.name); err != nil {
			tester.Fatal(err)
		}
		nodes[a.name] = td

		ref, err := builder.AddNode(schema.TypeRef)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(ref, schema.TypeFullName, a.typeFullName); err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(ref, schema.ParserTypeName, "alias_of"); err != nil {
			tester.Fatal(err)
		}
		if err := builder.AddEdge(schema.AST, td, ref); err != nil {
			tester.Fatal(err)
		}
	}
	for _, full := range existingTargets {
		td, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(td, schema.FullName, full); err != nil {
			tester.Fatal(err)
		}
		nodes[full] = td
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	resolved := make(map[string]schema.NodeID, len(nodes))
	for name, handle := range nodes {
		resolved[name] = ids.Resolve(handle)
	}
	return base, resolved
}

// runAliasOf creates an overlay over base, runs runner.aliasOf(), and commits.
// language must be a value for which aliasOf() is active (languageJS or languageGo).
func runAliasOf(tester testing.TB, base *graph.Graph, language string) *graph.Graph {
	tester.Helper()
	index, err := analysis.NewIndex(context.Background(), base)
	if err != nil {
		tester.Fatal(err)
	}
	overlay, err := graph.NewOverlay(base, schema.AliasOf)
	if err != nil {
		tester.Fatal(err)
	}
	r := &runner{ctx: context.Background(), store: base, index: index, overlay: overlay, language: language, options: Options{MaxEdges: 10000}}
	r.aliasOf()
	if r.err != nil {
		overlay.Abort()
		tester.Fatal(r.err)
	}
	store, err := overlay.Commit(context.Background())
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}

// aliasOfTargets returns all TypeDecl NodeIDs reachable via ALIAS_OF out-edges
// from td in store.
func aliasOfTargets(store *graph.Graph, td schema.NodeID) []schema.NodeID {
	cursor := store.Out(td, schema.AliasOf)
	var got []schema.NodeID
	for cursor.Next() {
		got = append(got, cursor.Node())
	}
	return got
}

func TestAliasOfSimple(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Alias", "pkg.Target"},
		},
		[]string{"pkg.Target"},
	)
	store := runAliasOf(tester, base, languageJS)
	got := aliasOfTargets(store, nodes["pkg.Alias"])
	if len(got) != 1 || got[0] != nodes["pkg.Target"] {
		tester.Fatalf("ALIAS_OF: got %v want [pkg.Target=%v]", got, nodes["pkg.Target"])
	}
	if got := aliasOfTargets(store, nodes["pkg.Target"]); len(got) != 0 {
		tester.Fatalf("target has unexpected ALIAS_OF out-edges: %v", got)
	}
}

func TestAliasOfExactMatchBeforeSuffix(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"aliaser", "pkg.T"},
		},
		[]string{"pkg.T", "other.pkg.T"},
	)
	store := runAliasOf(tester, base, languageJS)
	got := aliasOfTargets(store, nodes["aliaser"])
	if len(got) != 1 || got[0] != nodes["pkg.T"] {
		tester.Fatalf("ALIAS_OF: got %v want [pkg.T=%v]", got, nodes["pkg.T"])
	}
}

func TestAliasOfSuffixMatch(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"aliaser", "T"},
		},
		[]string{"github.com/foo.T"},
	)
	store := runAliasOf(tester, base, languageJS)
	got := aliasOfTargets(store, nodes["aliaser"])
	if len(got) != 1 || got[0] != nodes["github.com/foo.T"] {
		tester.Fatalf("ALIAS_OF suffix: got %v want [github.com/foo.T=%v]", got, nodes["github.com/foo.T"])
	}
}

func TestAliasOfSlashSuffixMatch(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"go.Alias", "pkg.T"},
		},
		[]string{"github.com/foo/pkg.T"},
	)
	store := runAliasOf(tester, base, languageGo)
	got := aliasOfTargets(store, nodes["go.Alias"])
	if len(got) != 1 || got[0] != nodes["github.com/foo/pkg.T"] {
		tester.Fatalf("ALIAS_OF slash-suffix: got %v want [github.com/foo/pkg.T=%v]", got, nodes["github.com/foo/pkg.T"])
	}
}

func TestAliasOfAmbiguousSuffixEmitsNoEdge(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"aliaser", "T"},
		},
		[]string{"pkg1.T", "pkg2.T"},
	)
	store := runAliasOf(tester, base, languageJS)
	if got := aliasOfTargets(store, nodes["aliaser"]); len(got) != 0 {
		tester.Fatalf("ALIAS_OF ambiguous suffix: got %v want none", got)
	}
}

func TestAliasOfExternalStubTarget(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	aliaserH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(aliaserH, schema.FullName, "pkg.MyString"); err != nil {
		tester.Fatal(err)
	}

	refH, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(refH, schema.TypeFullName, "string"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(refH, schema.ParserTypeName, "alias_of"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, aliaserH, refH); err != nil {
		tester.Fatal(err)
	}

	// External stub TypeDecl for "string" (as addExternalStubs would create)
	stubH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(stubH, schema.FullName, "string"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetByte(stubH, schema.IsExternal, 1); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	aliaserID := ids.Resolve(aliaserH)
	stubID := ids.Resolve(stubH)

	store := runAliasOf(tester, base, languageJS)
	got := aliasOfTargets(store, aliaserID)
	if len(got) != 1 || got[0] != stubID {
		tester.Fatalf("ALIAS_OF external stub: got %v want [string stub=%v]", got, stubID)
	}
}

func TestAliasOfNoSelfEdge(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Self", "pkg.Self"},
		},
		nil,
	)
	store := runAliasOf(tester, base, languageJS)
	if got := aliasOfTargets(store, nodes["pkg.Self"]); len(got) != 0 {
		tester.Fatalf("ALIAS_OF self-edge: got %v want none", got)
	}
}

func TestAliasOfEmptyTypeFullName(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Alias", ""},
		},
		nil,
	)
	store := runAliasOf(tester, base, languageJS)
	if got := aliasOfTargets(store, nodes["pkg.Alias"]); len(got) != 0 {
		tester.Fatalf("ALIAS_OF empty TypeFullName: got %v want none", got)
	}
}

func TestAliasOfExternalAliasersSkipped(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	// External TypeDecl with an alias_of TypeRef child
	extH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(extH, schema.FullName, "ext.Alias"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetByte(extH, schema.IsExternal, 1); err != nil {
		tester.Fatal(err)
	}

	refH, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(refH, schema.TypeFullName, "ext.Target"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(refH, schema.ParserTypeName, "alias_of"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, extH, refH); err != nil {
		tester.Fatal(err)
	}

	targetH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(targetH, schema.FullName, "ext.Target"); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	extID := ids.Resolve(extH)
	store := runAliasOf(tester, base, languageJS)
	if got := aliasOfTargets(store, extID); len(got) != 0 {
		tester.Fatalf("ALIAS_OF external aliaser: got %v want none (external skipped)", got)
	}
}

func TestAliasOfWrongParserTypeName(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	tdH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdH, schema.FullName, "pkg.Child"); err != nil {
		tester.Fatal(err)
	}

	refH, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(refH, schema.TypeFullName, "pkg.Target"); err != nil {
		tester.Fatal(err)
	}
	// Wrong ParserTypeName: "base_class" instead of "alias_of"
	if err := builder.SetString(refH, schema.ParserTypeName, "base_class"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, tdH, refH); err != nil {
		tester.Fatal(err)
	}

	targetH, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(targetH, schema.FullName, "pkg.Target"); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	tdID := ids.Resolve(tdH)
	store := runAliasOf(tester, base, languageJS)
	if got := aliasOfTargets(store, tdID); len(got) != 0 {
		tester.Fatalf("ALIAS_OF wrong ParserTypeName: got %v want none", got)
	}
}

func TestAliasOfMultipleAliases(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.A", "pkg.TA"},
			{"pkg.B", "pkg.TB"},
			{"pkg.C", "pkg.TC"},
		},
		[]string{"pkg.TA", "pkg.TB", "pkg.TC"},
	)
	store := runAliasOf(tester, base, languageJS)
	for _, pair := range []struct{ aliaser, target string }{
		{"pkg.A", "pkg.TA"},
		{"pkg.B", "pkg.TB"},
		{"pkg.C", "pkg.TC"},
	} {
		got := aliasOfTargets(store, nodes[pair.aliaser])
		if len(got) != 1 || got[0] != nodes[pair.target] {
			tester.Fatalf("%s ALIAS_OF: got %v want [%s=%v]", pair.aliaser, got, pair.target, nodes[pair.target])
		}
	}
}

func TestAliasOfDeterminism(tester *testing.T) {
	type aliaser struct{ name, typeFullName string }
	aliasers := []aliaser{
		{"pkg.A", "pkg.TA"},
		{"pkg.B", "pkg.TB"},
		{"pkg.C", "pkg.TC"},
	}
	targets := []string{"pkg.TA", "pkg.TB", "pkg.TC"}

	build := func() (*graph.Graph, map[string]schema.NodeID) {
		return buildAliasGraph(tester,
			[]struct{ name, typeFullName string }{
				{aliasers[0].name, aliasers[0].typeFullName},
				{aliasers[1].name, aliasers[1].typeFullName},
				{aliasers[2].name, aliasers[2].typeFullName},
			},
			targets,
		)
	}

	base1, nodes1 := build()
	store1 := runAliasOf(tester, base1, languageJS)

	base2, nodes2 := build()
	store2 := runAliasOf(tester, base2, languageJS)

	for _, a := range aliasers {
		got1 := aliasOfTargets(store1, nodes1[a.name])
		got2 := aliasOfTargets(store2, nodes2[a.name])
		if len(got1) != len(got2) {
			tester.Fatalf("non-deterministic edge count for %s: run1=%d run2=%d", a.name, len(got1), len(got2))
		}
		for i := range got1 {
			if got1[i] != got2[i] {
				tester.Fatalf("non-deterministic edge target for %s[%d]: run1=%v run2=%v", a.name, i, got1[i], got2[i])
			}
		}
	}
}

func TestAliasOfReportCount(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	meta, err := builder.AddNode(schema.MetaData)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(meta, schema.Language, languageJS); err != nil {
		tester.Fatal(err)
	}

	method, err := builder.AddNode(schema.Method)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.FullName, "main"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.Name, "main"); err != nil {
		tester.Fatal(err)
	}
	ret, err := builder.AddNode(schema.MethodReturn)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, ret); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, ret); err != nil {
		tester.Fatal(err)
	}

	// Two aliasers → two targets
	for _, pair := range []struct{ aliaser, target string }{
		{"file.ts::A", "file.ts::TA"},
		{"file.ts::B", "file.ts::TB"},
	} {
		tdAliaser, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(tdAliaser, schema.FullName, pair.aliaser); err != nil {
			tester.Fatal(err)
		}

		ref, err := builder.AddNode(schema.TypeRef)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(ref, schema.TypeFullName, pair.target); err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(ref, schema.ParserTypeName, "alias_of"); err != nil {
			tester.Fatal(err)
		}
		if err := builder.AddEdge(schema.AST, tdAliaser, ref); err != nil {
			tester.Fatal(err)
		}

		tdTarget, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(tdTarget, schema.FullName, pair.target); err != nil {
			tester.Fatal(err)
		}
		_ = tdTarget
	}

	base, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	result, report, err := Run(context.Background(), base, Options{MaxEdges: 100_000})
	if err != nil {
		tester.Fatalf("passes.Run: %v", err)
	}
	tester.Cleanup(func() { result.Close() })

	if report.AliasOfEdges != 2 {
		tester.Fatalf("AliasOfEdges: got %d want 2", report.AliasOfEdges)
	}
}

func TestAliasOfLanguageGateJS(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Alias", "pkg.Target"},
		},
		[]string{"pkg.Target"},
	)
	store := runAliasOf(tester, base, languageJS)
	got := aliasOfTargets(store, nodes["pkg.Alias"])
	if len(got) != 1 || got[0] != nodes["pkg.Target"] {
		tester.Fatalf("languageJS ALIAS_OF: got %v want [pkg.Target]", got)
	}
}

func TestAliasOfLanguageGateGo(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Alias", "pkg.Target"},
		},
		[]string{"pkg.Target"},
	)
	store := runAliasOf(tester, base, languageGo)
	got := aliasOfTargets(store, nodes["pkg.Alias"])
	if len(got) != 1 || got[0] != nodes["pkg.Target"] {
		tester.Fatalf("languageGo ALIAS_OF: got %v want [pkg.Target]", got)
	}
}

func TestAliasOfLanguageGatePython(tester *testing.T) {
	base, nodes := buildAliasGraph(tester,
		[]struct{ name, typeFullName string }{
			{"pkg.Alias", "pkg.Target"},
		},
		[]string{"pkg.Target"},
	)
	store := runAliasOf(tester, base, languagePython)
	if got := aliasOfTargets(store, nodes["pkg.Alias"]); len(got) != 0 {
		tester.Fatalf("languagePython ALIAS_OF: got %v want none (language gate)", got)
	}
}

// buildPropertyGraph creates one TypeDecl per entry, in order, with its full name and, when not empty, its
// AliasTypeFullName: the shape the C frontend writes. A name may repeat. The returned slice holds the NodeIDs
// in the order of declarations.
func buildPropertyGraph(tester testing.TB, declarations []struct{ name, alias string }) (*graph.Graph, []schema.NodeID) {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})
	handles := make([]graph.Handle, 0, len(declarations))
	for _, declaration := range declarations {
		td, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(td, schema.FullName, declaration.name); err != nil {
			tester.Fatal(err)
		}
		if declaration.alias != "" {
			if err := builder.SetString(td, schema.AliasTypeFullName, declaration.alias); err != nil {
				tester.Fatal(err)
			}
		}
		handles = append(handles, td)
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	resolved := make([]schema.NodeID, len(handles))
	for i, handle := range handles {
		resolved[i] = ids.Resolve(handle)
	}
	return base, resolved
}

func TestAliasOfCAliasPropertyBothWays(tester *testing.T) {
	base, ids := buildPropertyGraph(tester, []struct{ name, alias string }{
		{"foo", "abc"}, {"abc", "foo"}, {"mytype", "int"}, {"int", ""},
	})
	store := runAliasOf(tester, base, languageC)
	for source, want := range map[int]schema.NodeID{0: ids[1], 1: ids[0], 2: ids[3]} {
		if got := aliasOfTargets(store, ids[source]); len(got) != 1 || got[0] != want {
			tester.Errorf("declaration %d: ALIAS_OF %v, want [%v]", source, got, want)
		}
	}
	if got := aliasOfTargets(store, ids[3]); len(got) != 0 {
		tester.Errorf("int has ALIAS_OF %v", got)
	}
}

func TestAliasOfCPrefersTheDeclarationThatIsNotAnAlias(tester *testing.T) {
	// typedef struct foo foo; then struct foo { .. }: the typedef must link to the struct, whichever is first.
	for name, order := range map[string][]struct{ name, alias string }{
		"typedef first": {{"foo", "foo"}, {"foo", ""}},
		"struct first":  {{"foo", ""}, {"foo", "foo"}},
	} {
		tester.Run(name, func(tester *testing.T) {
			base, ids := buildPropertyGraph(tester, order)
			store := runAliasOf(tester, base, languageC)
			typedef, composite := ids[0], ids[1]
			if order[0].alias == "" {
				typedef, composite = ids[1], ids[0]
			}
			if got := aliasOfTargets(store, typedef); len(got) != 1 || got[0] != composite {
				tester.Errorf("typedef: ALIAS_OF %v, want [%v]", got, composite)
			}
			if got := aliasOfTargets(store, composite); len(got) != 0 {
				tester.Errorf("composite: ALIAS_OF %v, want none", got)
			}
		})
	}
}

func TestAliasOfCNoEdgeWhenTheTargetIsUnknownOrItself(tester *testing.T) {
	base, ids := buildPropertyGraph(tester, []struct{ name, alias string }{
		{"missing_t", "never_declared"}, {"self", "self"},
	})
	store := runAliasOf(tester, base, languageC)
	for i, id := range ids {
		if got := aliasOfTargets(store, id); len(got) != 0 {
			tester.Errorf("declaration %d: ALIAS_OF %v, want none", i, got)
		}
	}
}

func TestAliasOfCExternalAliasersAreSkipped(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	var handles []graph.Handle
	for _, declaration := range []struct{ name, alias string }{{"ext", "target"}, {"target", ""}} {
		td, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		_ = builder.SetString(td, schema.FullName, declaration.name)
		if declaration.alias != "" {
			_ = builder.SetString(td, schema.AliasTypeFullName, declaration.alias)
			_ = builder.SetByte(td, schema.IsExternal, 1)
		}
		handles = append(handles, td)
	}
	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	store := runAliasOf(tester, base, languageC)
	if got := aliasOfTargets(store, ids.Resolve(handles[0])); len(got) != 0 {
		tester.Errorf("external declaration has ALIAS_OF %v", got)
	}
}

func TestAliasOfRunIntegration_JS(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	meta, err := builder.AddNode(schema.MetaData)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(meta, schema.Language, languageJS); err != nil {
		tester.Fatal(err)
	}

	method, err := builder.AddNode(schema.Method)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.FullName, "main"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.Name, "main"); err != nil {
		tester.Fatal(err)
	}
	ret, err := builder.AddNode(schema.MethodReturn)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, ret); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, ret); err != nil {
		tester.Fatal(err)
	}

	tdTarget, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdTarget, schema.FullName, "myfile.ts::Target"); err != nil {
		tester.Fatal(err)
	}

	tdAlias, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdAlias, schema.FullName, "myfile.ts::Alias"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdAlias, schema.ParserTypeName, "type_alias_declaration"); err != nil {
		tester.Fatal(err)
	}

	ref, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.TypeFullName, "myfile.ts::Target"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.ParserTypeName, "alias_of"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, tdAlias, ref); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	targetID := ids.Resolve(tdTarget)
	aliasID := ids.Resolve(tdAlias)

	result, report, err := Run(context.Background(), base, Options{MaxEdges: 100_000})
	if err != nil {
		tester.Fatalf("passes.Run: %v", err)
	}
	tester.Cleanup(func() { result.Close() })

	if report.AliasOfEdges != 1 {
		tester.Fatalf("AliasOfEdges: got %d want 1", report.AliasOfEdges)
	}
	got := aliasOfTargets(result, aliasID)
	if len(got) != 1 || got[0] != targetID {
		tester.Fatalf("ALIAS_OF edge: got %v want [Target=%v]", got, targetID)
	}
}

func TestAliasOfRunIntegration_Go(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	meta, err := builder.AddNode(schema.MetaData)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(meta, schema.Language, languageGo); err != nil {
		tester.Fatal(err)
	}

	method, err := builder.AddNode(schema.Method)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.FullName, "main"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(method, schema.Name, "main"); err != nil {
		tester.Fatal(err)
	}
	ret, err := builder.AddNode(schema.MethodReturn)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, ret); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, ret); err != nil {
		tester.Fatal(err)
	}

	tdTarget, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdTarget, schema.FullName, "mypkg.TargetType"); err != nil {
		tester.Fatal(err)
	}

	tdAlias, err := builder.AddNode(schema.TypeDecl)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdAlias, schema.FullName, "mypkg.AliasType"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(tdAlias, schema.ParserTypeName, "alias"); err != nil {
		tester.Fatal(err)
	}

	ref, err := builder.AddNode(schema.TypeRef)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.TypeFullName, "mypkg.TargetType"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(ref, schema.ParserTypeName, "alias_of"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, tdAlias, ref); err != nil {
		tester.Fatal(err)
	}

	base, ids, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })

	targetID := ids.Resolve(tdTarget)
	aliasID := ids.Resolve(tdAlias)

	result, report, err := Run(context.Background(), base, Options{MaxEdges: 100_000})
	if err != nil {
		tester.Fatalf("passes.Run: %v", err)
	}
	tester.Cleanup(func() { result.Close() })

	if report.AliasOfEdges != 1 {
		tester.Fatalf("AliasOfEdges: got %d want 1", report.AliasOfEdges)
	}
	got := aliasOfTargets(result, aliasID)
	if len(got) != 1 || got[0] != targetID {
		tester.Fatalf("ALIAS_OF edge: got %v want [Target=%v]", got, targetID)
	}
}

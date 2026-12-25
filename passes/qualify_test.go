package passes

import (
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type qualifyFixture struct {
	builder *graph.Builder
	nodes   map[string]graph.Handle
}

func (fixture *qualifyFixture) add(tester *testing.T, key string, kind schema.NodeKind, filename string, props map[schema.StringProperty]string) {
	tester.Helper()
	handle, err := fixture.builder.AddNode(kind)
	if err != nil {
		tester.Fatal(err)
	}
	if err := fixture.builder.SetString(handle, schema.Filename, filename); err != nil {
		tester.Fatal(err)
	}
	for property, value := range props {
		if err := fixture.builder.SetString(handle, property, value); err != nil {
			tester.Fatal(err)
		}
	}
	fixture.nodes[key] = handle
}

func TestQualifyTypeNames(tester *testing.T) {
	fixture := &qualifyFixture{builder: graph.NewBuilder(graph.Options{}), nodes: map[string]graph.Handle{}}
	declare := func(full, filename string) {
		fixture.add(tester, "decl "+full, schema.TypeDecl, filename, map[schema.StringProperty]string{schema.FullName: full, schema.Name: full})
	}
	declare("p.Widget", "p/Widget.java")
	declare("q.Widget", "q/Widget.java")
	declare("p.Helper", "p/Helper.java")
	declare("p.Outer$Inner", "p/Outer.java")
	declare("p.Outer", "p/Outer.java")
	typed := func(key string, kind schema.NodeKind, filename, typeName string) {
		fixture.add(tester, key, kind, filename, map[schema.StringProperty]string{schema.TypeFullName: typeName})
	}
	typed("same package", schema.Local, "p/Use.java", "Widget")
	typed("other package, no sibling", schema.Local, "r/Other.java", "Widget")
	typed("array", schema.Local, "p/Use.java", "Helper[]")
	typed("type ref", schema.TypeRef, "p/Use.java", "Helper")
	typed("parameter", schema.MethodParameterIn, "q/Use.java", "Widget")
	typed("unknown", schema.Identifier, "p/Use.java", "Missing")
	typed("primitive", schema.Identifier, "p/Use.java", "int")
	typed("qualified", schema.Identifier, "p/Use.java", "java.lang.String")
	typed("nested is not top level", schema.Identifier, "p/Use.java", "Inner")
	typed("any", schema.Identifier, "p/Use.java", "ANY")

	base, ids, err := fixture.builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	original := map[string]schema.NodeID{}
	for key, handle := range fixture.nodes {
		original[key] = ids.Resolve(handle)
	}

	got, renamed, err := qualifyTypeNames(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })

	byFile := func(kind schema.NodeKind, filename, typeName string) bool {
		first, end := got.NodeRange(kind)
		for id := first; id < end; id++ {
			if got.String(id, schema.Filename) == filename && got.String(id, schema.TypeFullName) == typeName {
				return true
			}
		}
		return false
	}
	for _, want := range []struct {
		name     string
		kind     schema.NodeKind
		filename string
		typeName string
	}{
		{"same package", schema.Local, "p/Use.java", "p.Widget"},
		{"other package, no sibling", schema.Local, "r/Other.java", "Widget"},
		{"array", schema.Local, "p/Use.java", "p.Helper[]"},
		{"type ref", schema.TypeRef, "p/Use.java", "p.Helper"},
		{"parameter", schema.MethodParameterIn, "q/Use.java", "q.Widget"},
		{"unknown", schema.Identifier, "p/Use.java", "Missing"},
		{"primitive", schema.Identifier, "p/Use.java", "int"},
		{"qualified", schema.Identifier, "p/Use.java", "java.lang.String"},
		{"nested is not top level", schema.Identifier, "p/Use.java", "Inner"},
		{"any", schema.Identifier, "p/Use.java", "ANY"},
	} {
		if !byFile(want.kind, want.filename, want.typeName) {
			tester.Errorf("%s: no %v in %s typed %q after qualifying", want.name, want.kind, want.filename, want.typeName)
		}
	}
	if renamed != 4 {
		tester.Errorf("renamed %d type names, want 4", renamed)
	}
	if got == base {
		tester.Fatal("a graph with names to qualify must come back rebuilt")
	}
}

func TestQualifyTypeNamesLeavesACompleteGraphAlone(tester *testing.T) {
	fixture := &qualifyFixture{builder: graph.NewBuilder(graph.Options{}), nodes: map[string]graph.Handle{}}
	fixture.add(tester, "decl", schema.TypeDecl, "p/A.java", map[schema.StringProperty]string{schema.FullName: "p.A"})
	fixture.add(tester, "use", schema.Local, "p/B.java", map[schema.StringProperty]string{schema.TypeFullName: "p.A"})
	base, _, err := fixture.builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	got, renamed, err := qualifyTypeNames(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base || renamed != 0 {
		tester.Fatalf("nothing to qualify: want the same graph and 0, got renamed %d", renamed)
	}
}

func TestQualifyTypeNamesLeavesShadowedNamesAlone(tester *testing.T) {
	fixture := &qualifyFixture{builder: graph.NewBuilder(graph.Options{}), nodes: map[string]graph.Handle{}}
	declare := func(full, filename string) {
		fixture.add(tester, "decl "+full, schema.TypeDecl, filename, map[schema.StringProperty]string{schema.FullName: full})
	}
	declare("p.Widget", "p/Widget.java")
	declare("p.Base", "p/Base.java")
	declare("p.Base$Widget", "p/Base.java")
	declare("p.Sub", "p/Sub.java")
	declare("p.Helper", "p/Helper.java")
	declare("p.Outer", "p/Outer.java")
	declare("p.Outer.m$Helper", "p/Outer.java")
	fixture.add(tester, "extends", schema.TypeRef, "p/Sub.java", map[schema.StringProperty]string{schema.ParserTypeName: "inherits_from", schema.TypeFullName: "p.Base"})
	fixture.add(tester, "implicit base", schema.TypeRef, "p/Plain.java", map[schema.StringProperty]string{schema.ParserTypeName: "inherits_from", schema.TypeFullName: "java.lang.Object"})
	for key, file := range map[string]string{"inherited": "p/Sub.java", "plain": "p/Plain.java", "local": "p/Outer.java", "other": "p/Other.java"} {
		name := "Widget"
		if key == "local" || key == "other" {
			name = "Helper"
		}
		fixture.add(tester, key, schema.Local, file, map[schema.StringProperty]string{schema.TypeFullName: name})
	}
	base, _, err := fixture.builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	got, _, err := qualifyTypeNames(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	typeIn := func(filename string) string {
		first, end := got.NodeRange(schema.Local)
		for id := first; id < end; id++ {
			if got.String(id, schema.Filename) == filename {
				return got.String(id, schema.TypeFullName)
			}
		}
		return "<none>"
	}
	for filename, want := range map[string]string{
		"p/Sub.java":   "Widget",
		"p/Plain.java": "p.Widget",
		"p/Outer.java": "Helper",
		"p/Other.java": "p.Helper",
	} {
		if have := typeIn(filename); have != want {
			tester.Errorf("%s: a bare name typed %q, want %q", filename, have, want)
		}
	}
}

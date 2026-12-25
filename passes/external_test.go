package passes

import (
	"context"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// buildExternalStubsFixture creates a graph with the given existing method full
// names, existing type-decl full names, unresolved call method full names, and
// unresolved TypeRef type full names.
func buildExternalStubsFixture(
	tester *testing.T,
	existingMethods []string,
	existingTypeDecls []string,
	callFullNames []string,
	typeRefFullNames []string,
) *graph.Graph {
	tester.Helper()
	builder := graph.NewBuilder(graph.Options{})

	for _, full := range existingMethods {
		h, err := builder.AddNode(schema.Method)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(h, schema.FullName, full); err != nil {
			tester.Fatal(err)
		}
	}
	for _, full := range existingTypeDecls {
		h, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(h, schema.FullName, full); err != nil {
			tester.Fatal(err)
		}
	}
	for _, full := range callFullNames {
		h, err := builder.AddNode(schema.Call)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(h, schema.MethodFullName, full); err != nil {
			tester.Fatal(err)
		}
	}
	for _, full := range typeRefFullNames {
		h, err := builder.AddNode(schema.TypeRef)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(h, schema.TypeFullName, full); err != nil {
			tester.Fatal(err)
		}
	}

	base, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	return base
}

// collectStubFullNames returns all FullName values for nodes of kind with
// IsExternal==1 in store.
func collectStubFullNames(store *graph.Graph, kind schema.NodeKind) map[string]struct{} {
	result := make(map[string]struct{})
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.Byte(id, schema.IsExternal) == 1 {
			result[store.String(id, schema.FullName)] = struct{}{}
		}
	}
	return result
}

func TestAddExternalStubsNoneNeeded(tester *testing.T) {
	base := buildExternalStubsFixture(tester,
		[]string{"pkg.Foo"},
		[]string{"pkg.Bar"},
		[]string{"pkg.Foo"},
		[]string{"pkg.Bar"},
	)
	got, methods, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer when no stubs needed")
	}
	if methods != 0 || typeDecls != 0 {
		tester.Fatalf("stub counts: got (%d, %d) want (0, 0)", methods, typeDecls)
	}
}

func TestAddExternalStubsMethodStub(tester *testing.T) {
	base := buildExternalStubsFixture(tester,
		nil, nil,
		[]string{"pkg.ExternalFunc"},
		nil,
	)
	got, methods, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	if methods != 1 || typeDecls != 0 {
		tester.Fatalf("stub counts: got (%d, %d) want (1, 0)", methods, typeDecls)
	}
	stubs := collectStubFullNames(got, schema.Method)
	if _, ok := stubs["pkg.ExternalFunc"]; !ok {
		tester.Fatalf("stub method not found; got %v", stubs)
	}
	// Name should be the short identifier after the last dot.
	first, end := got.NodeRange(schema.Method)
	for id := first; id < end; id++ {
		if got.String(id, schema.FullName) == "pkg.ExternalFunc" {
			if name := got.String(id, schema.Name); name != "ExternalFunc" {
				tester.Fatalf("stub Name: got %q want %q", name, "ExternalFunc")
			}
		}
	}
}

func TestAddExternalStubsTypeDeclStub(tester *testing.T) {
	base := buildExternalStubsFixture(tester,
		nil, nil,
		nil,
		[]string{"com.example.SomeClass"},
	)
	got, methods, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	if methods != 0 || typeDecls != 1 {
		tester.Fatalf("stub counts: got (%d, %d) want (0, 1)", methods, typeDecls)
	}
	stubs := collectStubFullNames(got, schema.TypeDecl)
	if _, ok := stubs["com.example.SomeClass"]; !ok {
		tester.Fatalf("stub TypeDecl not found; got %v", stubs)
	}
}

func TestAddExternalStubsSentinelsSkipped(tester *testing.T) {
	sentinels := []string{
		"<operator>.plus",
		"<operator>.assignment",
		"ANY",
		"<unresolvedNamespace>",
		"<unresolvedNamespace>.pkg",
	}
	base := buildExternalStubsFixture(tester,
		nil, nil,
		sentinels,
		sentinels,
	)
	got, methods, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer when only sentinels present")
	}
	if methods != 0 || typeDecls != 0 {
		tester.Fatalf("sentinel stub counts: got (%d, %d) want (0, 0)", methods, typeDecls)
	}
}

func TestAddExternalStubsAlreadyDefinedNotDuplicated(tester *testing.T) {
	base := buildExternalStubsFixture(tester,
		[]string{"pkg.Existing"},
		[]string{"pkg.ExistingType"},
		[]string{"pkg.Existing"},
		[]string{"pkg.ExistingType"},
	)
	got, methods, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	if got != base {
		got.Close()
		tester.Fatal("expected same graph pointer when all full names already defined")
	}
	if methods != 0 || typeDecls != 0 {
		tester.Fatalf("stub counts: got (%d, %d) want (0, 0)", methods, typeDecls)
	}
}

func TestAddExternalStubsDeterminism(tester *testing.T) {
	callNames := []string{"z.Z", "a.A", "m.M"}
	typeNames := []string{"z.ZT", "a.AT", "m.MT"}

	build := func() *graph.Graph {
		return buildExternalStubsFixture(tester, nil, nil, callNames, typeNames)
	}

	base1 := build()
	got1, methods1, typeDecls1, err := addExternalStubs(base1)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got1.Close() })

	base2 := build()
	got2, methods2, typeDecls2, err := addExternalStubs(base2)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got2.Close() })

	if methods1 != methods2 || typeDecls1 != typeDecls2 {
		tester.Fatalf("non-deterministic counts: (%d,%d) vs (%d,%d)", methods1, typeDecls1, methods2, typeDecls2)
	}

	// Both runs must produce stubs with identical full names.
	stubs1 := collectStubFullNames(got1, schema.Method)
	stubs2 := collectStubFullNames(got2, schema.Method)
	for full := range stubs1 {
		if _, ok := stubs2[full]; !ok {
			tester.Fatalf("run2 missing method stub %q", full)
		}
	}
	for full := range stubs2 {
		if _, ok := stubs1[full]; !ok {
			tester.Fatalf("run1 missing method stub %q", full)
		}
	}
}

// TestAddExternalStubsRunIntegration exercises addExternalStubs end-to-end
// through passes.Run with a minimal C graph containing one unresolved call.
func TestAddExternalStubsRunIntegration(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})

	meta, err := builder.AddNode(schema.MetaData)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(meta, schema.Language, languageC); err != nil {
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

	call, err := builder.AddNode(schema.Call)
	if err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(call, schema.Name, "ext_func"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.SetString(call, schema.MethodFullName, "libpkg.ext_func"); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.AST, method, call); err != nil {
		tester.Fatal(err)
	}
	if err := builder.AddEdge(schema.Contains, method, call); err != nil {
		tester.Fatal(err)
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

	if report.ExternalMethodStubs != 1 {
		tester.Fatalf("ExternalMethodStubs: got %d want 1", report.ExternalMethodStubs)
	}
	if report.ExternalTypeDeclStubs != 0 {
		tester.Fatalf("ExternalTypeDeclStubs: got %d want 0", report.ExternalTypeDeclStubs)
	}

	// The stub must appear in the result graph.
	first, end := result.NodeRange(schema.Method)
	var foundStub bool
	for id := first; id < end; id++ {
		if result.String(id, schema.FullName) == "libpkg.ext_func" && result.Byte(id, schema.IsExternal) == 1 {
			foundStub = true
			break
		}
	}
	if !foundStub {
		tester.Fatal("stub method libpkg.ext_func not found in result graph")
	}
}

func TestAddExternalStubsForAliasTargets(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	for _, declaration := range []struct{ name, alias string }{
		{"mytype", "int"}, {"str", "char*"}, {"declared", "mytype"}, {"opaque", "ANY"},
	} {
		handle, err := builder.AddNode(schema.TypeDecl)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(handle, schema.FullName, declaration.name); err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetString(handle, schema.AliasTypeFullName, declaration.alias); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	got, _, typeDecls, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { got.Close() })
	stubs := collectStubFullNames(got, schema.TypeDecl)
	// "mytype" is declared, "ANY" is a sentinel: only the two builtin targets need a stub.
	if typeDecls != 2 || len(stubs) != 2 {
		tester.Fatalf("stub counts: got %d, stubs %v, want int and char*", typeDecls, stubs)
	}
	for _, want := range []string{"int", "char*"} {
		if _, ok := stubs[want]; !ok {
			tester.Errorf("no stub for %q in %v", want, stubs)
		}
	}
}

// buildStubCall adds a CALL to builder with the given name, full name, signature, dispatch type and
// argument indexes (0 is the receiver).
func buildStubCall(tester *testing.T, builder *graph.Builder, name, full, signature string, dispatch uint8, indexes ...int32) {
	tester.Helper()
	call, err := builder.AddNode(schema.Call)
	if err != nil {
		tester.Fatal(err)
	}
	for property, value := range map[schema.StringProperty]string{schema.Name: name, schema.MethodFullName: full, schema.Signature: signature} {
		if err := builder.SetString(call, property, value); err != nil {
			tester.Fatal(err)
		}
	}
	if err := builder.SetByte(call, schema.DispatchType, dispatch); err != nil {
		tester.Fatal(err)
	}
	for _, index := range indexes {
		argument, err := builder.AddNode(schema.Identifier)
		if err != nil {
			tester.Fatal(err)
		}
		if err := builder.SetInt(argument, schema.ArgumentIndex, index); err != nil {
			tester.Fatal(err)
		}
		if err := builder.AddEdge(schema.Argument, call, argument); err != nil {
			tester.Fatal(err)
		}
	}
}

func stubMethod(tester *testing.T, store *graph.Graph, full string) schema.NodeID {
	tester.Helper()
	first, end := store.NodeRange(schema.Method)
	for id := first; id < end; id++ {
		if store.String(id, schema.FullName) == full {
			return id
		}
	}
	tester.Fatalf("no method %s", full)
	return 0
}

func astChildren(store *graph.Graph, parent schema.NodeID, kind schema.NodeKind) []schema.NodeID {
	var found []schema.NodeID
	cursor := store.Out(parent, schema.AST)
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == kind {
			found = append(found, cursor.Node())
		}
	}
	return found
}

func TestAddExternalStubsCarryJoernShape(tester *testing.T) {
	builder := graph.NewBuilder(graph.Options{})
	buildStubCall(tester, builder, "max", "pkg.Math.max:int(int,int)", "int(int,int)", schema.StaticDispatch, 1, 2)
	buildStubCall(tester, builder, "append", "pkg.Buf.append:pkg.Buf(java.lang.String)", "pkg.Buf(java.lang.String)", schema.DynamicDispatch, 0, 1)
	base, _, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { base.Close() })
	store, methods, _, err := addExternalStubs(base)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	if methods != 2 {
		tester.Fatalf("method stubs: got %d want 2", methods)
	}

	static := stubMethod(tester, store, "pkg.Math.max:int(int,int)")
	if got := store.String(static, schema.Signature); got != "int(int,int)" {
		tester.Errorf("stub Signature: got %q", got)
	}
	if store.String(static, schema.ASTParentType) != "NAMESPACE_BLOCK" || store.String(static, schema.ASTParentFullName) != "<global>" {
		tester.Errorf("stub AST parent: %q %q", store.String(static, schema.ASTParentType), store.String(static, schema.ASTParentFullName))
	}
	params := astChildren(store, static, schema.MethodParameterIn)
	if len(params) != 2 {
		tester.Fatalf("static stub parameters: got %d want 2", len(params))
	}
	for position, param := range params {
		want := position + 1
		if store.Int(param, schema.Index) != int32(want) || store.String(param, schema.Name) != "p"+string(rune('0'+want)) {
			tester.Errorf("parameter %d: index %d name %q", want, store.Int(param, schema.Index), store.String(param, schema.Name))
		}
		if store.String(param, schema.TypeFullName) != "ANY" || store.Byte(param, schema.EvaluationStrategy) != schema.ByValue {
			tester.Errorf("parameter %d: type %q strategy %d", want, store.String(param, schema.TypeFullName), store.Byte(param, schema.EvaluationStrategy))
		}
	}
	if len(astChildren(store, static, schema.Block)) != 1 {
		tester.Error("stub needs one empty BLOCK")
	}
	returns := astChildren(store, static, schema.MethodReturn)
	if len(returns) != 1 || store.String(returns[0], schema.Code) != "RET" || store.String(returns[0], schema.TypeFullName) != "ANY" {
		tester.Errorf("stub METHOD_RETURN: %v", returns)
	}

	dynamic := stubMethod(tester, store, "pkg.Buf.append:pkg.Buf(java.lang.String)")
	if params := astChildren(store, dynamic, schema.MethodParameterIn); len(params) != 2 || store.Int(params[0], schema.Index) != 0 || store.String(params[0], schema.Name) != "p0" {
		tester.Errorf("a receiver call must give the stub parameters p0 and p1, got %d", len(params))
	}
}

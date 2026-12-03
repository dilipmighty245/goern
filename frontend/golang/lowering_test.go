package golang

import (
	"context"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func lowered(tester testing.TB, code string) *graph.Graph {
	tester.Helper()
	root := tester.TempDir()
	sourceFile(tester, root, "a.go", code)
	store, _, err := Parse(context.Background(), root, Options{Workers: 1})
	require(tester, err)
	tester.Cleanup(func() { store.Close() })
	return store
}

func count(store *graph.Graph, node schema.NodeID, kind schema.EdgeKind) int {
	cursor := store.Out(node, kind)
	return cursor.Count()
}

func argumentOf(store *graph.Graph, call schema.NodeID, index int32) schema.NodeID {
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		if store.Int(cursor.Node(), schema.ArgumentIndex) == index {
			return cursor.Node()
		}
	}
	return 0
}

func TestCallsHaveReceiversAndPackageQualifiers(tester *testing.T) {
	store := lowered(tester, `package p
import (
	"fmt"
	str "strings"
	"gopkg.in/yaml.v3"
)
type T struct{}
func (t T) M(a int) {}
func f(t T, fmt2 int) {
	t.M(1)
	fmt.Println(1)
	str.ToUpper("a")
	yaml.Marshal(t)
	t.field.M(2)
	func() {}()
	g := fmt.Sprint
	_ = g
}
`)
	m := named(store, schema.Call, "M")
	if len(m) != 2 {
		tester.Fatalf("%d calls of M", len(m))
	}
	for _, call := range m {
		if receiver := argumentOf(store, call, 0); receiver == 0 || argumentOf(store, call, 1) == 0 {
			tester.Fatal("a method call has its receiver as argument 0 and its arguments from 1")
		}
		if cursor := store.Out(call, schema.Receiver); !cursor.Next() {
			tester.Fatal("missing RECEIVER edge")
		}
	}
	for name, full := range map[string]string{"Println": "fmt.Println", "ToUpper": "strings.ToUpper", "Marshal": "gopkg.in/yaml.v3.Marshal"} {
		calls := named(store, schema.Call, name)
		if len(calls) != 1 || store.String(calls[0], schema.MethodFullName) != full || argumentOf(store, calls[0], 0) != 0 {
			tester.Fatalf("%s: a package-qualified call has the import path and no receiver", name)
		}
	}
	indirect := named(store, schema.Call, "<operator>.pointerCall")
	if len(indirect) != 1 || argumentOf(store, indirect[0], 0) == 0 {
		tester.Fatal("a call of a function literal has the function as argument 0")
	}
}

func TestShadowedImportIsAReceiver(tester *testing.T) {
	store := lowered(tester, "package p\nimport \"fmt\"\nfunc f(fmt T) {\n\tfmt.Println(1)\n}\ntype T struct{}\n")
	calls := named(store, schema.Call, "Println")
	if len(calls) != 1 || argumentOf(store, calls[0], 0) == 0 {
		tester.Fatal("a parameter that hides the package is the receiver")
	}
}

func TestAssignmentsAreLowered(tester *testing.T) {
	store := lowered(tester, `package p
var g, h = 1, f()
func f() (int, int) { return 1, 2 }
func k() {
	a, b := f()
	c, d := 1, 2
	c, d = d, c
	var e, f2 = f()
	_ = a
	_ = b
	_ = e
	_ = f2
}
`)
	patterns := named(store, schema.Call, "<operator>.tuple_pattern")
	if len(patterns) != 2 {
		tester.Fatalf("%d tuple patterns, want 2 (a, b := and var e, f2 =)", len(patterns))
	}
	for _, pattern := range patterns {
		parent := schema.NodeID(0)
		first, end := store.NodeRange(schema.Call)
		for call := first; call < end; call++ {
			if argumentOf(store, call, 1) == pattern {
				parent = call
			}
		}
		if parent == 0 || store.String(parent, schema.Name) != "<operator>.assignment" || argumentOf(store, parent, 2) == 0 {
			tester.Fatal("a tuple pattern is the target of an assignment with one value")
		}
		if count(store, pattern, schema.Argument) != 2 {
			tester.Fatal("the tuple pattern holds both targets")
		}
	}
	first, end := store.NodeRange(schema.Block)
	parallel := 0
	for block := first; block < end; block++ {
		if store.String(block, schema.CanonicalName) == "multi_assign" {
			parallel++
			if count(store, block, schema.AST) != 2 {
				tester.Fatal("a parallel assignment is a block of one assignment per target")
			}
		}
	}
	if parallel != 3 {
		tester.Fatalf("%d parallel assignments, want 3 (global h and g, c, d := and c, d =)", parallel)
	}
}

func TestPackageVariablesBelongToTheGlobalMethod(tester *testing.T) {
	store := lowered(tester, "package p\nvar x = 1\nconst y = 2\nfunc f() { _ = x }\n")
	globals := named(store, schema.Method, "<global>")
	if len(globals) != 1 || store.String(globals[0], schema.FullName) != "a.go:<global>" {
		tester.Fatal("each file has a <global> method")
	}
	cursor := store.Out(globals[0], schema.Contains)
	locals := 0
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == schema.Local {
			locals++
		}
	}
	if locals != 2 || len(named(store, schema.Member, "x")) != 0 {
		tester.Fatalf("package-level variables and constants are locals of <global> (%d)", locals)
	}
}

func TestOutputParametersAndClosureReferences(tester *testing.T) {
	store := lowered(tester, "package p\ntype T struct{}\nfunc (t *T) m(a int, b ...int) {\n\tf := func(c int) {}\n\t_ = f\n}\n")
	first, end := store.NodeRange(schema.MethodParameterOut)
	// three parameters of m (receiver, a, b) and one of the closure
	if end-first != 4 {
		tester.Fatalf("%d output parameters", end-first)
	}
	linked := 0
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		linked += count(store, node, schema.ParameterLink)
	}
	if linked != 4 {
		tester.Fatalf("%d parameter links, want one per parameter", linked)
	}
	reference, _ := store.NodeRange(schema.MethodRef)
	cursor := store.Out(reference, schema.Ref)
	if !cursor.Next() || store.NodeKind(cursor.Node()) != schema.Method {
		tester.Fatal("a closure's METHOD_REF refers to its method")
	}
}

func TestClausesRangeAndLabels(tester *testing.T) {
	store := lowered(tester, `package p
func f(n int, c chan int) (r int) {
	for i, v := range []int{1} {
		_ = i + v
	}
	for range 3 {
	}
outer:
	for {
		switch n {
		case 1, 2:
			break outer
		default:
		}
	}
	select {
	case v := <-c:
		r = v
	default:
	}
	return
}
`)
	first, end := store.NodeRange(schema.JumpTarget)
	names := map[string]int{}
	for target := first; target < end; target++ {
		names[store.String(target, schema.ParserTypeName)]++
	}
	if names["case"] != 2 || names["default"] != 2 || names["label"] != 1 {
		tester.Fatalf("jump targets %v", names)
	}
	if ranges := named(store, schema.Call, "<operator>.range"); len(ranges) != 2 {
		tester.Fatalf("%d range operators", len(ranges))
	}
	breaks := 0
	first, end = store.NodeRange(schema.ControlStructure)
	for control := first; control < end; control++ {
		if store.String(control, schema.ControlStructureType) == "BREAK" && store.String(control, schema.Name) == "outer" {
			breaks++
		}
	}
	if breaks != 1 {
		tester.Fatal("a labeled break names its label")
	}
	// A bare return returns the named results.
	first, end = store.NodeRange(schema.Return)
	if end-first != 1 || count(store, first, schema.AST) != 1 {
		tester.Fatal("a bare return has the named result as its value")
	}
}

func TestStructLiteralKeysAreFields(tester *testing.T) {
	store := lowered(tester, "package p\ntype T struct{ a int }\nfunc f(k string) {\n\t_ = T{a: 1}\n\t_ = map[string]int{k: 1}\n\t_ = []T{{a: 2}}\n\t_ = map[string]T{k: {a: 3}}\n}\n")
	fields := 0
	first, end := store.NodeRange(schema.FieldIdentifier)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == "a" {
			fields++
		}
	}
	if fields != 3 {
		tester.Fatalf("%d field keys named a, want 3", fields)
	}
	for _, identifier := range named(store, schema.Identifier, "k") {
		if store.NodeKind(identifier) != schema.Identifier {
			tester.Fatal("a map literal's key is a variable")
		}
	}
	if len(named(store, schema.Identifier, "k")) != 2 {
		tester.Fatal("the map keys are variables")
	}
}

func TestTypesAreTypeReferencesNotUnknowns(tester *testing.T) {
	store := lowered(tester, "package p\nfunc f(n int) {\n\t_ = make([]int, n)\n\t_ = make(map[string]int)\n\t_ = int64(n)\n\t_ = []byte(\"a\")\n}\n")
	if first, end := store.NodeRange(schema.Unknown); first != end {
		tester.Fatalf("%d unknown nodes", end-first)
	}
	if len(named(store, schema.Call, "<operator>.cast")) != 2 {
		tester.Fatal("conversions are casts")
	}
}

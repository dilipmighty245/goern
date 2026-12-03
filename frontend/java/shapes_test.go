//go:build cgo

package java

import (
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// A lambda's METHOD_REF has a REF edge to the lambda's method, as Joern's method-ref linker adds.
func TestLambdaMethodRefReferencesItsMethod(tester *testing.T) {
	store := parse(tester, "class A { void f() { Runnable r = () -> g(); } void g() {} }\n")
	first, end := store.NodeRange(schema.MethodRef)
	if first == end {
		tester.Fatal("no METHOD_REF")
	}
	cursor := store.Out(first, schema.Ref)
	if !cursor.Next() || store.String(cursor.Node(), schema.Name) != "<lambda>0" || store.NodeKind(cursor.Node()) != schema.Method {
		tester.Fatal("the METHOD_REF does not reference the lambda method")
	}
}

// A for statement without a condition leaves the condition's slot of the child orders empty, so
// the initializers can be told from the updates.
func TestForWithoutConditionLeavesTheConditionSlot(tester *testing.T) {
	store := parse(tester, "class A { void f(int i) { for (i = 0; ; i++) { g(); } } void g() {} }\n")
	var loop schema.NodeID
	first, end := store.NodeRange(schema.ControlStructure)
	for node := first; node < end; node++ {
		if store.String(node, schema.ControlStructureType) == "FOR" {
			loop = node
		}
	}
	orders := map[uint32]string{}
	cursor := store.Out(loop, schema.AST)
	for cursor.Next() {
		orders[store.Uint(cursor.Node(), schema.Order)] = store.String(cursor.Node(), schema.Code)
	}
	if orders[1] != "i = 0" || orders[2] != "" || orders[3] != "i++" {
		tester.Fatalf("orders: %v", orders)
	}
}

// The last label of an arrow rule is tagged, so that the rule does not fall through.
func TestArrowSwitchRulesAreTagged(tester *testing.T) {
	store := parse(tester, "class A { void f(int n) { switch (n) { case 1, 2 -> g(); default -> g(); } switch (n) { case 3: g(); default: g(); } } void g() {} }\n")
	var tags []string
	first, end := store.NodeRange(schema.JumpTarget)
	for node := first; node < end; node++ {
		tags = append(tags, store.String(node, schema.ParserTypeName))
	}
	want := []string{"switch_label", "switch_rule", "switch_rule", "switch_label", "switch_label"}
	if len(tags) != len(want) {
		tester.Fatalf("tags: %v", tags)
	}
	for i := range want {
		if tags[i] != want[i] {
			tester.Fatalf("tags: %v want %v", tags, want)
		}
	}
}

// callArguments returns the argument indexes of the call to the named method, one entry per call.
func callArguments(store *graph.Graph, name string) []map[int32]schema.NodeID {
	var calls []map[int32]schema.NodeID
	for _, call := range named(store, schema.Call, name) {
		calls = append(calls, arguments(store, call))
	}
	return calls
}

// A call to a statically imported method is a static call of the imported class and has no
// receiver: a Mockito when(...) is not a method of the test class, so it must not read or define "this".
func TestStaticallyImportedCallHasNoImplicitThis(tester *testing.T) {
	store := parse(tester, `package p;
import static org.mockito.Mockito.when;
class A { Object f(Object o) { return when(o); } }
`)
	call := one(tester, store, schema.Call, "when")
	if got := store.String(call, schema.MethodFullName); got != "org.mockito.Mockito.when:<unresolvedSignature>(1)" {
		tester.Fatalf("full name %q", got)
	}
	if store.Byte(call, schema.DispatchType) != schema.StaticDispatch {
		tester.Fatal("a statically imported call is not static")
	}
	if cursor := store.Out(call, schema.Receiver); cursor.Next() {
		tester.Fatal("a statically imported call has a receiver")
	}
	args := arguments(store, call)
	if len(args) != 1 || store.String(args[1], schema.Name) != "o" {
		tester.Fatalf("arguments %v", args)
	}
}

// A method declared by an enclosing type shadows a static import of the same name, so it stays an
// instance call on this.
func TestDeclaredMethodShadowsStaticImport(tester *testing.T) {
	store := parse(tester, `package p;
import static x.Y.helper;
class A { void helper(int a, int b) {} void f() { helper(1, 2); helper(1); } }
`)
	calls := callArguments(store, "helper")
	if len(calls) != 2 {
		tester.Fatalf("%d helper calls", len(calls))
	}
	for _, args := range calls {
		if len(args) == 0 || store.String(args[0], schema.Name) != "this" {
			tester.Fatalf("a call of the declared method name has no this: %v", args)
		}
	}
}

// Without an explicit import of the name, a wildcard static import supplies an undeclared name
// only when no supertype can: a class that extends another keeps the implicit this.
func TestWildcardStaticImportKeepsThisOnlyWhereInheritanceIsPossible(tester *testing.T) {
	store := parse(tester, `package p;
import static x.Y.*;
class Plain { void f() { helper(1); toString(); } }
class Derived extends Base { void f() { inherited(1); } }
class Impl implements Face { void f() { defaulted(1); } }
enum E { ONE; void f() { name(); } }
`)
	if got := callArguments(store, "helper"); len(got) != 1 || len(got[0]) != 1 {
		tester.Fatalf("helper(1) of a plain class: %v", got)
	}
	for _, name := range []string{"toString", "inherited", "defaulted", "name"} {
		got := callArguments(store, name)
		if len(got) != 1 || len(got[0]) == 0 || store.String(got[0][0], schema.Name) != "this" {
			tester.Fatalf("%s() lost its implicit this: %v", name, got)
		}
	}
}

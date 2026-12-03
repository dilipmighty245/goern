//go:build cgo

package c

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/frontend"
)

func parse(tester testing.TB, code string) *graph.Graph {
	tester.Helper()
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.c"), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	store, _, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	return store
}

func named(store *graph.Graph, kind schema.NodeKind, name string) []schema.NodeID {
	var found []schema.NodeID
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		if store.String(id, schema.Name) == name {
			found = append(found, id)
		}
	}
	return found
}

func arguments(store *graph.Graph, call schema.NodeID) map[int32]schema.NodeID {
	result := map[int32]schema.NodeID{}
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		result[store.Int(cursor.Node(), schema.ArgumentIndex)] = cursor.Node()
	}
	return result
}

func TestFunctionsParametersLocalsAndCalls(tester *testing.T) {
	store := parse(tester, `#include <stdio.h>
int copy(char *dst, const char *src, ...) {
    int n = 0;
    char *p = dst;
    n = strlen(src);
    memcpy(p, src, n + 1);
    return n;
}
void none(void) {}
`)
	methods := named(store, schema.Method, "copy")
	if len(methods) != 1 || store.String(methods[0], schema.FullName) != "copy" {
		tester.Fatalf("methods %v", methods)
	}
	var names []string
	var indexes []int32
	first, end := store.NodeRange(schema.MethodParameterIn)
	for id := first; id < end; id++ {
		names = append(names, store.String(id, schema.Name))
		indexes = append(indexes, store.Int(id, schema.Index))
		if cursor := store.Out(id, schema.ParameterLink); !cursor.Next() {
			tester.Fatalf("parameter %q has no out-parameter", store.String(id, schema.Name))
		}
	}
	if len(names) != 3 || names[0] != "dst" || names[1] != "src" || names[2] != "..." || indexes[2] != 3 {
		tester.Fatalf("parameters %v %v", names, indexes)
	}
	if got := named(store, schema.Local, "n"); len(got) != 1 || store.String(got[0], schema.TypeFullName) != "int" {
		tester.Fatalf("local n %v", got)
	}
	if got := named(store, schema.Local, "p"); len(got) != 1 || store.String(got[0], schema.TypeFullName) != "char*" {
		tester.Fatalf("local p %v", got)
	}
	// "int n = 0;" and "char *p = dst;" are assignments, plus "n = strlen(src)".
	if got := named(store, schema.Call, "<operator>.assignment"); len(got) != 3 {
		tester.Fatalf("assignments %d", len(got))
	}
	call := named(store, schema.Call, "memcpy")
	if len(call) != 1 {
		tester.Fatalf("memcpy calls %v", call)
	}
	args := arguments(store, call[0])
	if len(args) != 3 || store.String(args[1], schema.Code) != "p" || store.String(args[3], schema.Name) != "<operator>.addition" {
		tester.Fatalf("memcpy arguments %v", args)
	}
	if len(named(store, schema.Method, "none")) != 1 {
		tester.Fatal("void function missing")
	}
	// f(void) declares no parameter.
	if int(end-first) != 3 {
		tester.Fatalf("parameter count %d", end-first)
	}
}

func TestOperatorsFollowJoernsC2cpgNames(tester *testing.T) {
	store := parse(tester, `struct node { int value; struct node *next; };
int f(struct node *n, int *a, int i) {
    int x = n->value + a[i];
    x += (*a);
    n->next = &n[0];
    x = (long)x ? i++ : sizeof(int);
    return -x;
}
`)
	for _, name := range []string{"<operator>.indirectFieldAccess", "<operator>.indirectIndexAccess", "<operator>.addition",
		"<operator>.assignmentPlus", "<operator>.indirection", "<operator>.addressOf", "<operator>.cast",
		"<operator>.conditional", "<operator>.postIncrement", "<operator>.sizeOf", "<operator>.minus"} {
		if len(named(store, schema.Call, name)) == 0 {
			tester.Errorf("no call %s", name)
		}
	}
	if len(named(store, schema.TypeDecl, "node")) != 1 || len(named(store, schema.Member, "next")) != 1 {
		tester.Error("struct node not lowered to a type with members")
	}
}

func TestControlStructures(tester *testing.T) {
	store := parse(tester, `int f(int n) {
    int s = 0;
    for (int i = 0; i < n; i++) { if (i == 3) continue; s += i; else_label: ; }
    while (s > 10) s--;
    do { s++; } while (s < 5);
    switch (n) { case 1: s = 1; break; default: s = 2; }
    if (s) { s = 1; } else if (n) { s = 2; } else { s = 3; }
    goto end;
end:
    return s;
}
`)
	counts := map[string]int{}
	first, end := store.NodeRange(schema.ControlStructure)
	for id := first; id < end; id++ {
		counts[store.String(id, schema.ControlStructureType)]++
	}
	want := map[string]int{"FOR": 1, "WHILE": 1, "DO": 1, "SWITCH": 1, "CASE": 1, "DEFAULT": 1, "IF": 3, "ELSE": 2,
		"CONTINUE": 1, "BREAK": 1, "GOTO": 1}
	for kind, count := range want {
		if counts[kind] != count {
			tester.Errorf("%s: %d want %d (all %v)", kind, counts[kind], count, counts)
		}
	}
	// Each loop and branch has a condition edge.
	conditions := 0
	for id := first; id < end; id++ {
		if cursor := store.Out(id, schema.Condition); cursor.Next() {
			conditions++
		}
	}
	if conditions != 7 { // for, while, do, switch, three ifs
		tester.Errorf("condition edges %d", conditions)
	}
}

func TestGlobalsAndDeterminism(tester *testing.T) {
	code := "int limit = 10;\nchar *names[2] = {\"a\", \"b\"};\nint get(void) { return limit; }\n"
	first, second := parse(tester, code), parse(tester, code)
	if first.NodeCount() != second.NodeCount() {
		tester.Fatal("node counts differ between runs")
	}
	if len(named(first, schema.Method, "<global>")) != 1 || len(named(first, schema.Local, "limit")) != 1 {
		tester.Fatal("globals are not kept in <global>")
	}
	if len(named(first, schema.Call, "<operator>.arrayInitializer")) != 1 {
		tester.Fatal("initializer list not lowered")
	}
}

func TestSyntaxErrorsKeepTheRestOfTheFile(tester *testing.T) {
	store := parse(tester, "int ok(void) { return 1; }\nint bad( { return ; \nint after(void) { return 2; }\n")
	if len(named(store, schema.Method, "ok")) != 1 {
		tester.Fatal("function before the error was lost")
	}
	errors := 0
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if store.String(id, schema.ParserTypeName) == "ERROR" {
			errors++
		}
	}
	if errors == 0 {
		tester.Fatal("the region that did not parse is not kept as an unknown construct")
	}
}

func TestMacroInsideAnInitializerParses(tester *testing.T) {
	store := parse(tester, "char *names[] = {\n\"a\",\n#ifndef X\n\"b\",\n#endif\n};\nint f(void) { return 0; }\n")
	if len(named(store, schema.Method, "f")) != 1 {
		tester.Fatal("function after the initializer was lost")
	}
}

func optionsOf(workers int) frontend.Options { return frontend.Options{Workers: workers} }

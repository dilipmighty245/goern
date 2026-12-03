//go:build cgo

package c

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func parseFile(tester testing.TB, name, code string) *graph.Graph {
	tester.Helper()
	dir := tester.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(code), 0600); err != nil {
		tester.Fatal(err)
	}
	store, _, err := Parse(context.Background(), dir, Options{})
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store
}

func parseCpp(tester testing.TB, code string) *graph.Graph {
	return parseFile(tester, "sample.cpp", code)
}

func fullNames(store *graph.Graph, kind schema.NodeKind) []string {
	var names []string
	first, end := store.NodeRange(kind)
	for id := first; id < end; id++ {
		names = append(names, store.String(id, schema.FullName))
	}
	return names
}

func contains(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

func TestCppMethodsFollowC2cpgNames(tester *testing.T) {
	store := parseCpp(tester, `
namespace ns {
class A : public B {
public:
  A(int x) : v(x) {}
  ~A();
  int get() const { return v; }
  static int make(int a) { return a; }
  A& operator=(const A& o) { return *this; }
private:
  int v;
};
int A::twice(int y) { return y * 2; }
template <typename T> T id(T t) { return t; }
}
int main() { return 0; }
`)
	methods := fullNames(store, schema.Method)
	for _, want := range []string{
		"ns.A.A:void(int)", "ns.A.get:int()", "ns.A.make:int(int)", "ns.A.operator=:A&(A&)",
		"ns.A.twice:int(int)", "ns.id:T(T)", "main:int()",
	} {
		if !contains(methods, want) {
			tester.Errorf("missing method %q in %v", want, methods)
		}
	}
	types := fullNames(store, schema.TypeDecl)
	if !contains(types, "ns.A") {
		tester.Errorf("type decls %v", types)
	}
	spaces := fullNames(store, schema.NamespaceBlock)
	if !contains(spaces, "ns") {
		tester.Errorf("namespaces %v", spaces)
	}
}

func TestCppMemberFunctionsHaveAnImplicitThis(tester *testing.T) {
	store := parseCpp(tester, "class A {\npublic:\n  int get(int a) { return a; }\n  static int make(int a) { return a; }\n};\nint A::other(int b) { return b; }\nint free(int c) { return c; }\n")
	type shape struct {
		this    bool
		indexes []int32
	}
	got := map[string]shape{}
	first, end := store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		var current shape
		cursor := store.Out(method, schema.AST)
		for cursor.Next() {
			if store.NodeKind(cursor.Node()) != schema.MethodParameterIn {
				continue
			}
			parameter := cursor.Node()
			current.indexes = append(current.indexes, store.Int(parameter, schema.Index))
			if store.String(parameter, schema.Name) == "this" {
				current.this = true
				if store.String(parameter, schema.TypeFullName) != "A*" {
					tester.Errorf("this has type %q", store.String(parameter, schema.TypeFullName))
				}
			}
		}
		got[store.String(method, schema.Name)] = current
	}
	for name, want := range map[string]bool{"get": true, "make": false, "other": true, "free": false} {
		if got[name].this != want {
			tester.Errorf("%s: this=%v want %v (%v)", name, got[name].this, want, got)
		}
	}
	if indexes := got["get"].indexes; len(indexes) != 2 || indexes[0] != 0 || indexes[1] != 1 {
		tester.Errorf("get parameter indexes %v", indexes)
	}
	if indexes := got["free"].indexes; len(indexes) != 1 || indexes[0] != 1 {
		tester.Errorf("free parameter indexes %v", indexes)
	}
}

func TestCppExpressionsAndStatements(tester *testing.T) {
	store := parseCpp(tester, `
void f(int* v, S& s) {
  A a(1);
  A* p = new A(2);
  int* q = new int[5];
  p->run(3);
  s.go();
  delete p;
  delete[] q;
  int y = static_cast<int>(2.5);
  auto l = [&](int z) { return z + 1; };
  for (auto x : v) { use(x); }
  try { throw 1; } catch (const E& e) { h(e); }
  if (int w = g(); w > 0) { }
  auto [m, n] = pair;
}
`)
	calls := map[string]int{}
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		calls[store.String(call, schema.Name)]++
	}
	for _, want := range []string{
		"A", "run", "go", "<operator>.new", "<operator>.alloc", "<operator>.delete", "<operator>.deleteArray",
		"<operator>.cast", "iterator", "hasNext", "next", "<operator>.assignment", "h", "g", "use",
	} {
		if calls[want] == 0 {
			tester.Errorf("no call named %q in %v", want, calls)
		}
	}
	control := map[string]int{}
	first, end = store.NodeRange(schema.ControlStructure)
	for node := first; node < end; node++ {
		control[store.String(node, schema.ControlStructureType)]++
	}
	for _, want := range []string{"TRY", "CATCH", "THROW", "WHILE", "IF"} {
		if control[want] == 0 {
			tester.Errorf("no %s in %v", want, control)
		}
	}
	if methods := fullNames(store, schema.Method); !contains(methods, "f:void(int*,S&)") ||
		!contains(methods, "f:void(int*,S&).<lambda>0:ANY(int z)") && !strings.Contains(strings.Join(methods, " "), "<lambda>0") {
		tester.Errorf("methods %v", methods)
	}
	if first, end := store.NodeRange(schema.MethodRef); end-first != 1 {
		tester.Errorf("method refs %d", end-first)
	}
}

func TestCppMethodCallsHaveTheObjectAsArgumentZero(tester *testing.T) {
	store := parseCpp(tester, "void f(A& a, A* p) {\n  a.get(1);\n  p->get(2);\n  ns::free(3);\n}\n")
	for _, name := range []string{"get"} {
		for _, call := range named(store, schema.Call, name) {
			args := arguments(store, call)
			if args[0] == 0 || args[1] == 0 || store.NodeKind(args[0]) != schema.Identifier {
				tester.Errorf("call %q has arguments %v", name, args)
			}
			if cursor := store.Out(call, schema.Receiver); !cursor.Next() || cursor.Node() != args[0] {
				tester.Errorf("call %q has no receiver edge to argument 0", name)
			}
		}
	}
	free := named(store, schema.Call, "free")
	if len(free) != 1 || arguments(store, free[0])[0] != 0 {
		tester.Errorf("qualified call %v", free)
	}
}

func TestCppMostVexingParseIsAConstructorCall(tester *testing.T) {
	store := parseCpp(tester, "void f() {\n  P p(s);\n  P q(source());\n  int n(m);\n  int g(int);\n}\n")
	ctors := named(store, schema.Call, "P")
	if len(ctors) != 2 {
		tester.Fatalf("constructor calls %d", len(ctors))
	}
	if len(named(store, schema.Call, "source")) != 1 {
		tester.Error("the call inside the vexing declaration is lost")
	}
	if len(named(store, schema.Local, "p")) != 1 || len(named(store, schema.Local, "q")) != 1 || len(named(store, schema.Local, "n")) != 1 {
		tester.Error("locals of the vexing declarations are missing")
	}
	if len(named(store, schema.Local, "g")) != 0 {
		tester.Error("a local prototype declares no variable")
	}
}

func TestCppBaseClassesAreRecorded(tester *testing.T) {
	store := parseCpp(tester, "struct B {};\nstruct D : public B, virtual ns::C<int> { };\n")
	var bases []string
	first, end := store.NodeRange(schema.TypeRef)
	for node := first; node < end; node++ {
		if store.String(node, schema.ParserTypeName) == "base_class" {
			bases = append(bases, store.String(node, schema.TypeFullName))
		}
	}
	if len(bases) != 2 || bases[0] != "B" || bases[1] != "ns.C" {
		tester.Errorf("bases %v", bases)
	}
}

func TestHeaderLanguageIsChosenByTheSyntaxErrors(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		method     string
	}{
		{"h_with_c_only", "int f(int a) { return a; }\n", "f"},
		{"h_with_cpp", "class A {\npublic:\n  int get() { return 1; }\n};\n", "A.get:int()"},
		{"hpp", "namespace n { int f() { return 1; } }\n", "n.f:int()"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			name := "sample.h"
			if test.name == "hpp" {
				name = "sample.hpp"
			}
			store := parseFile(tester, name, test.code)
			if !contains(fullNames(store, schema.Method), test.method) {
				tester.Errorf("methods %v", fullNames(store, schema.Method))
			}
		})
	}
}

func TestCppDoesNotChangeC(tester *testing.T) {
	store := parseFile(tester, "sample.c", "int f(int a) { int b = a; return b; }\n")
	if names := fullNames(store, schema.Method); !contains(names, "f") {
		tester.Errorf("a C function keeps its plain full name, got %v", names)
	}
}

func TestCppIsDeterministic(tester *testing.T) {
	code := "namespace n { class A { int v; public: A(int x) : v(x) {} int get() { return v; } }; }\nvoid f() { n::A a(1); auto g = [=]() { return a.get(); }; for (auto i : a) { g(); } }\n"
	var first []string
	for round := 0; round < 3; round++ {
		store := parseCpp(tester, code)
		var rows []string
		for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
			a, b := store.NodeRange(kind)
			for id := a; id < b; id++ {
				rows = append(rows, store.String(id, schema.FullName)+"|"+store.String(id, schema.Name)+"|"+store.String(id, schema.Code))
			}
		}
		if round == 0 {
			first = rows
		} else if strings.Join(rows, "\n") != strings.Join(first, "\n") {
			tester.Fatal("graph differs between runs")
		}
	}
}

func FuzzParseCpp(f *testing.F) {
	for _, seed := range []string{
		"class A { public: int get() { return v; } int v; };\n",
		"template <typename T> struct S { T t; S(T x) : t(x) {} };\nvoid f() { S<int> s(1); auto l = [&]{ return s.t; }; }\n",
		"namespace a::b { void f() { try { throw 1; } catch (...) {} } }\n",
		"void f() { P p(q(r(s))); for (auto [a, b] : m) {} if (auto x = g()) {} }\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(tester *testing.T, code string) {
		if len(code) > 4096 {
			return
		}
		dir := tester.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "fuzz.cpp"), []byte(code), 0600); err != nil {
			tester.Fatal(err)
		}
		store, _, err := Parse(context.Background(), dir, Options{})
		if err != nil {
			return
		}
		store.Close()
	})
}

func TestCppLocalClassesAreLowered(tester *testing.T) {
	store := parseCpp(tester, "void f() {\n  struct Local { int v; int get() { return v; } };\n  Local l;\n}\n")
	if !contains(fullNames(store, schema.TypeDecl), "Local") || !contains(fullNames(store, schema.Method), "Local.get:int()") {
		tester.Errorf("types %v methods %v", fullNames(store, schema.TypeDecl), fullNames(store, schema.Method))
	}
}

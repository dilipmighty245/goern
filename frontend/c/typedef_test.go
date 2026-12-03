//go:build cgo

package c

import (
	"reflect"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// typeDeclPairs lists every TYPE_DECL as "name=alias", in node order. An empty alias leaves "name=".
func typeDeclPairs(store *graph.Graph) []string {
	var pairs []string
	first, end := store.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		pairs = append(pairs, store.String(id, schema.Name)+"="+store.String(id, schema.AliasTypeFullName))
	}
	return pairs
}

func memberNames(store *graph.Graph, typeDecl schema.NodeID) []string {
	var names []string
	cursor := store.Out(typeDecl, schema.AST)
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == schema.Member {
			names = append(names, store.String(cursor.Node(), schema.Name))
		}
	}
	return names
}

func TestTypedefNamesAreTypeDecls(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		file       string
		want       []string
	}{
		{"plain", "typedef int mytype;", "sample.c", []string{"mytype=int"}},
		{"qualifiers dropped", "typedef const char * foo;", "sample.c", []string{"foo=char*"}},
		{"chain resolved", "typedef const char * foo;\ntypedef foo * bar;", "sample.c", []string{"foo=char*", "bar=char**"}},
		{"several declarators", "typedef int a, *b, c;", "sample.c", []string{"a=int", "b=int*", "c=int"}},
		{"struct keyword dropped", "typedef struct foo foo_t;", "sample.c", []string{"foo_t=foo"}},
		{"union and enum keyword dropped", "typedef union u u_t;\ntypedef enum e e_t;", "sample.c", []string{"u_t=u", "e_t=e"}},
		{"unsigned type", "typedef unsigned   long ulong_t;", "sample.c", []string{"ulong_t=unsigned long"}},
		{"array", "typedef int row[4];", "sample.c", []string{"row=int[4]"}},
		{"array without a size", "typedef int row[];", "sample.c", []string{"row=int[]"}},
		{"two dimensions in source order", "typedef int grid[2][3];", "sample.c", []string{"grid=int[2][3]"}},
		{"array of pointers has no alias", "typedef int *table[3];", "sample.c", []string{"table="}},
		{"function pointer adds no type declaration", "typedef int (*callback)(int);", "sample.c", nil},
		{"function type adds no type declaration", "typedef int handler(int);", "sample.c", nil},
		{"unsigned alone is unsigned int", "typedef unsigned plain_unsigned;", "sample.c", []string{"plain_unsigned=unsigned int"}},
		{"long int is long", "typedef long int l;\ntypedef short int s;\ntypedef long long ll;", "sample.c", []string{"l=long", "s=short", "ll=long long"}},
		{"signed is int except for char", "typedef signed sg;\ntypedef signed char sc;\ntypedef unsigned char uc;", "sample.c",
			[]string{"sg=int", "sc=signed char", "uc=unsigned char"}},
		{"long double", "typedef long double ld;", "sample.c", []string{"ld=long double"}},
		{"volatile is kept, const is not", "typedef volatile int vi;\ntypedef const volatile char cvc;\ntypedef const int ci;", "sample.c",
			[]string{"vi=volatile int", "cvc=volatile char", "ci=int"}},
		{"named struct aliases both ways", "typedef struct foo {\n} abc;", "sample.c", []string{"foo=abc", "abc=foo"}},
		{"named enum aliases both ways", "typedef enum color {\n  red,\n} C;", "sample.c", []string{"color=C", "C=color"}},
		{"same name struct", "typedef struct foo {\n  int x;\n} foo;", "sample.c", []string{"foo=", "foo=foo"}},
		{"anonymous struct is one type", "typedef struct {\n  int m;\n} t;", "sample.c", []string{"t="}},
		{"anonymous struct adds no typedef type declaration", "typedef struct {\n  int m;\n} T, *PT;", "sample.c", []string{"T="}},
		{"anonymous struct behind a pointer is named after it", "typedef struct {\n  int m;\n} *PT;", "sample.c", []string{"PT="}},
		{"named struct, pointer first, is aliased to it", "typedef struct foo {\n} *foo_p;", "sample.c", []string{"foo=foo_p", "foo_p=foo*"}},
		{"forward declaration", "struct fwd;", "sample.c", []string{"fwd="}},
		{"forward declaration of a union and an enum", "union u;\nenum e;", "sample.c", []string{"u=", "e="}},
		{"struct with a variable is aliased to it", "struct point {\n  int x;\n} origin;", "sample.c", []string{"point=origin"}},
		{"variable of a declared struct type", "struct node {\n  int v;\n};\nstruct node *head;\nstruct node other;", "sample.c", []string{"node="}},
		{"typedef of the same name as an undeclared struct", "typedef struct foo foo;", "sample.c", []string{"foo=", "foo=foo"}},
		{"typedef of the same name, declared later", "typedef struct foo foo;\nstruct foo {\n  int x;\n};", "sample.c", []string{"foo=", "foo=foo", "foo="}},
		{"typedef inside a function", "void f(void) {\n  typedef int local_t;\n  local_t x = 0;\n}", "sample.c", []string{"local_t=int"}},
		{"cpp forward declaration", "class Fwd;", "sample.cpp", []string{"Fwd="}},
		{"cpp using alias", "struct B {};\nusing A = B;", "sample.cpp", []string{"B=", "A=B"}},
		{"cpp using alias of a builtin with pointer", "using P = const unsigned *;", "sample.cpp", []string{"P=unsigned int*"}},
		{"cpp using alias resolves an earlier alias", "using I = int;\nusing J = I*;", "sample.cpp", []string{"I=int", "J=int*"}},
		{"cpp using alias of a reference has no alias", "using R = int&;", "sample.cpp", []string{"R="}},
		{"cpp using alias in a namespace", "namespace n {\n  using Q = long;\n}", "sample.cpp", []string{"Q=long"}},
		{"cpp using alias in a function", "void f() {\n  using L = char;\n}", "sample.cpp", []string{"L=char"}},
		{"cpp friend of a plain name", "class Bar {};\nclass Foo {\n  friend Bar;\n};", "sample.cpp", []string{"Bar=", "Foo=", "Bar=Bar"}},
		{"cpp friend class is not lowered", "class Foo {\n  friend class Baz;\n};", "sample.cpp", []string{"Foo="}},
		{"cpp using alias as a class member", "class Foo {\n  using In = int;\n};", "sample.cpp", []string{"Foo=", "In=int"}},
		{"cpp plain", "typedef int plain_t;", "sample.cpp", []string{"plain_t=int"}},
		{"cpp scoped base", "namespace n { struct S {}; }\ntypedef n::S alias_t;", "sample.cpp", []string{"S=", "alias_t=n.S"}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store := parseFile(tester, test.file, test.code)
			if got := typeDeclPairs(store); !reflect.DeepEqual(got, test.want) {
				tester.Errorf("type declarations %q, want %q", got, test.want)
			}
		})
	}
}

func TestTypedefTypeDeclShape(tester *testing.T) {
	store := parseFile(tester, "sample.c", "typedef int mytype;\n")
	first, end := store.NodeRange(schema.TypeDecl)
	if end-first != 1 {
		tester.Fatalf("%d type declarations", end-first)
	}
	id := first
	for property, want := range map[schema.StringProperty]string{
		schema.Name: "mytype", schema.FullName: "mytype", schema.Code: "typedef int mytype;",
		schema.ParserTypeName: "type_definition", schema.AliasTypeFullName: "int",
	} {
		if got := store.String(id, property); got != want {
			tester.Errorf("property %d = %q, want %q", property, got, want)
		}
	}
	if store.Byte(id, schema.IsExternal) != 0 {
		tester.Error("a typedef is not external")
	}
}

func TestTypedefAnonymousCompositeKeepsItsMembers(tester *testing.T) {
	store := parseFile(tester, "sample.c", "typedef struct {\n  int a;\n  char *b;\n} Foo;\ntypedef enum {\n  X,\n  Y\n} Kind;\n")
	foo := named(store, schema.TypeDecl, "Foo")
	if len(foo) != 1 {
		tester.Fatalf("Foo %v", foo)
	}
	if got := memberNames(store, foo[0]); !reflect.DeepEqual(got, []string{"a", "b"}) {
		tester.Errorf("Foo members %q", got)
	}
	if got := store.String(foo[0], schema.FullName); got != "Foo" {
		tester.Errorf("Foo full name %q", got)
	}
	kind := named(store, schema.TypeDecl, "Kind")
	if len(kind) != 1 {
		tester.Fatalf("Kind %v", kind)
	}
	if got := memberNames(store, kind[0]); !reflect.DeepEqual(got, []string{"X", "Y"}) {
		tester.Errorf("Kind members %q", got)
	}
}

func TestTypedefInsideCppClassAndNamespace(tester *testing.T) {
	store := parseCpp(tester, "struct S {\n  typedef int plain_t;\n};\nnamespace n {\n  typedef long wide_t;\n}\n")
	got := map[string]string{}
	first, end := store.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		got[store.String(id, schema.FullName)] = store.String(id, schema.AliasTypeFullName)
	}
	want := map[string]string{"S": "", "S.plain_t": "int", "n.wide_t": "long"}
	if !reflect.DeepEqual(got, want) {
		tester.Errorf("type declarations %v, want %v", got, want)
	}
	class := named(store, schema.TypeDecl, "S")
	if len(class) != 1 {
		tester.Fatalf("S %v", class)
	}
	found := false
	cursor := store.Out(class[0], schema.AST)
	for cursor.Next() {
		if store.NodeKind(cursor.Node()) == schema.TypeDecl && store.String(cursor.Node(), schema.Name) == "plain_t" {
			found = true
		}
	}
	if !found {
		tester.Error("a member typedef hangs below its class")
	}
}

func TestStructWithoutTypedefIsUnchanged(tester *testing.T) {
	store := parseFile(tester, "sample.c", "struct node {\n  int v;\n};\nstruct node *head;\n")
	if got := typeDeclPairs(store); !reflect.DeepEqual(got, []string{"node="}) {
		tester.Errorf("type declarations %q", got)
	}
}

func TestCppFriendAndUsingFullNames(tester *testing.T) {
	store := parseCpp(tester, "class Bar {};\nclass Foo {\n  friend Bar;\n  using In = int;\n};\nnamespace n {\n  using Q = long;\n}\n")
	got := map[string]string{}
	first, end := store.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		got[store.String(id, schema.FullName)] = store.String(id, schema.AliasTypeFullName)
	}
	want := map[string]string{"Bar": "", "Foo": "", "Foo.Bar": "Bar", "Foo.In": "int", "n.Q": "long"}
	if !reflect.DeepEqual(got, want) {
		tester.Errorf("type declarations %v, want %v", got, want)
	}
}

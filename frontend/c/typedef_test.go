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
		{"array has no alias", "typedef int row[4];", "sample.c", []string{"row="}},
		{"function pointer has no alias", "typedef int (*callback)(int);", "sample.c", []string{"callback="}},
		{"named struct aliases both ways", "typedef struct foo {\n} abc;", "sample.c", []string{"foo=abc", "abc=foo"}},
		{"named enum aliases both ways", "typedef enum color {\n  red,\n} C;", "sample.c", []string{"color=C", "C=color"}},
		{"same name struct", "typedef struct foo {\n  int x;\n} foo;", "sample.c", []string{"foo=", "foo=foo"}},
		{"anonymous struct is one type", "typedef struct {\n  int m;\n} t;", "sample.c", []string{"t="}},
		{"anonymous struct then pointer", "typedef struct {\n  int m;\n} T, *PT;", "sample.c", []string{"T=", "PT=T*"}},
		{"anonymous struct behind a pointer is dropped", "typedef struct {\n  int m;\n} *PT;", "sample.c", []string{"PT="}},
		{"named struct, pointer first", "typedef struct foo {\n} *foo_p;", "sample.c", []string{"foo=", "foo_p=foo*"}},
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

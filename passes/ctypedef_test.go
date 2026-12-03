//go:build cgo

package passes_test

import (
	"reflect"
	"sort"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// aliasEdges lists every ALIAS_OF edge as "source>target" using full names, with an "(external)" mark on a
// stub target, sorted.
func aliasEdges(store *graph.Graph) []string {
	var edges []string
	first, end := store.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		cursor := store.Out(id, schema.AliasOf)
		for cursor.Next() {
			target := store.String(cursor.Node(), schema.FullName)
			if store.Byte(cursor.Node(), schema.IsExternal) != 0 {
				target += "(external)"
			}
			edges = append(edges, store.String(id, schema.FullName)+">"+target)
		}
	}
	sort.Strings(edges)
	return edges
}

func TestCTypedefAliasOfEdges(tester *testing.T) {
	for _, test := range []struct {
		name, file, code string
		want             []string
	}{
		{"builtin target is an external stub", "a.c", "typedef int mytype;\n", []string{"mytype>int(external)"}},
		{"chain resolves to the builtin", "a.c", "typedef const char * foo;\ntypedef foo * bar;\n",
			[]string{"bar>char**(external)", "foo>char*(external)"}},
		{"typedef of a declared struct", "a.c", "struct node {\n  int v;\n};\ntypedef struct node node_t;\n",
			[]string{"node_t>node"}},
		{"typedef of a struct that is never declared", "a.c", "typedef struct _IO_FILE FILE;\n",
			[]string{"FILE>_IO_FILE(external)"}},
		{"named struct and its typedef alias each other", "a.c", "typedef struct foo {\n  int x;\n} abc;\n",
			[]string{"abc>foo", "foo>abc"}},
		{"same name keeps the struct as the target", "a.c", "typedef struct foo {\n  int x;\n} foo;\n",
			[]string{"foo>foo"}},
		{"anonymous struct has no alias of its own", "a.c", "typedef struct {\n  int m;\n} t;\n", nil},
		{"typedef declared in another file of the project", "b.c", "typedef int shared_t;\n", []string{"shared_t>int(external)"}},
		{"c++ class member", "a.cpp", "struct S {\n  typedef int plain_t;\n};\n", []string{"S.plain_t>int(external)"}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, report := analyzeC(tester, []sourceFile{{test.file, test.code}})
			got := aliasEdges(store)
			if !reflect.DeepEqual(got, test.want) {
				tester.Errorf("ALIAS_OF edges %q, want %q", got, test.want)
			}
			if int(report.AliasOfEdges) != len(test.want) {
				tester.Errorf("AliasOfEdges %d, want %d", report.AliasOfEdges, len(test.want))
			}
		})
	}
}

func TestCTypedefAcrossFilesResolvesToTheDeclaredType(tester *testing.T) {
	store, _ := analyzeC(tester, []sourceFile{
		{"types.h", "struct point {\n  int x;\n};\n"},
		{"use.c", "typedef struct point point_t;\n"},
	})
	if got, want := aliasEdges(store), []string{"point_t>point"}; !reflect.DeepEqual(got, want) {
		tester.Errorf("ALIAS_OF edges %q, want %q", got, want)
	}
}

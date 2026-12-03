//go:build cgo

package passes_test

import "testing"

// A file-scope variable carries a value from a function that writes it to the
// functions that read it. Joern does not link them; Goern does, with
// context-free edges like the heap edges of Python fields.
func TestCGlobalsLinkWritersToReaders(tester *testing.T) {
	for _, test := range []struct {
		name  string
		files []sourceFile
		sink  uint32 // line of sink() in the last file's last function
		want  bool
	}{
		{"assignment", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    g = source();\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 6, true},
		{"initializer", []sourceFile{{"a.c", "int g = source();\nvoid use(void) {\n    sink(g);\n}\n"}}, 3, true},
		{"constant_written", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    source();\n    g = 0;\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 7, false},
		{"other_global", []sourceFile{{"a.c", "int g, h;\nvoid set(void) {\n    g = source();\n}\nvoid use(void) {\n    sink(h);\n}\n"}}, 6, false},
		{"compound_assignment", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    g += source();\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 6, true},
		{"struct_field", []sourceFile{{"a.c", "struct s { int a; int b; } g;\nvoid set(void) {\n    g.a = source();\n}\nvoid use(void) {\n    sink(g.a);\n}\n"}}, 6, true},
		{"other_struct_field", []sourceFile{{"a.c", "struct s { int a; int b; } g;\nvoid set(void) {\n    g.a = source();\n}\nvoid use(void) {\n    sink(g.b);\n}\n"}}, 6, false},
		{"whole_struct_read", []sourceFile{{"a.c", "struct s { int a; } g;\nvoid set(void) {\n    g.a = source();\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 6, true},
		{"array_element", []sourceFile{{"a.c", "int g[4];\nvoid set(void) {\n    g[1] = source();\n}\nvoid use(void) {\n    sink(g[1]);\n}\n"}}, 6, true},
		{"pointer_global", []sourceFile{{"a.c", "struct s { int a; } *g;\nvoid set(void) {\n    g->a = source();\n}\nvoid use(void) {\n    sink(g->a);\n}\n"}}, 6, true},
		{"written_through_address", []sourceFile{{"a.c", "int g;\nvoid fill(int *p) {\n    *p = source();\n}\nvoid set(void) {\n    fill(&g);\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 9, true},
		{"increment_of_a_tainted_global", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    g = source();\n}\nvoid bump(void) {\n    g++;\n}\nvoid use(void) {\n    sink(g);\n}\n"}}, 9, true},
		{"extern_across_files", []sourceFile{
			{"a.c", "int counter;\nvoid set(void) {\n    counter = source();\n}\n"},
			{"b.c", "extern int counter;\nvoid use(void) {\n    sink(counter);\n}\n"},
		}, 3, true},
		{"local_shadows_the_global", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    g = source();\n}\nvoid use(void) {\n    int g = 0;\n    sink(g);\n}\n"}}, 7, false},
		{"parameter_shadows_the_global", []sourceFile{{"a.c", "int g;\nvoid set(void) {\n    g = source();\n}\nvoid use(int g) {\n    sink(g);\n}\n"}}, 6, false},
		{"call_with_global_argument", []sourceFile{{"a.c", "char buf[8];\nvoid set(void) {\n    strcpy(buf, source());\n}\nvoid use(void) {\n    sink(buf);\n}\n"}}, 6, true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, test.files)
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sink))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

func TestCGlobalEdgesAreContextFreeAndCounted(tester *testing.T) {
	store, report := analyzeC(tester, []sourceFile{{"a.c", "int g;\nvoid set(int x) {\n    g = x;\n}\nvoid run(void) {\n    set(source());\n}\nvoid use(void) {\n    sink(g);\n}\n"}})
	if report.HeapFieldsLinked != 1 {
		tester.Fatalf("linked globals: %d", report.HeapFieldsLinked)
	}
	// The value reaches g through the parameter of set, then crosses to use().
	result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 9))
	if len(result.Paths) != 1 {
		tester.Fatalf("paths=%d", len(result.Paths))
	}
	if len(result.Paths[0].CallSites) == 0 {
		tester.Fatalf("expected the call of set on the path: %+v", result.Paths[0])
	}
}

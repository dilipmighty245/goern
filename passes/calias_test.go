//go:build cgo

package passes_test

import "testing"

// Access paths follow Joern's access-path algebra (semanticcpg AccessPath): p->f,
// (*p).f and p[0].f are one path, & and * cancel, a constant index matches only
// itself, and a variable index may be any index. A pointer that is only ever
// assigned the address of one variable (Joern's PointerAliasMap) shares its paths
// with that variable.
func TestCAccessPathsAndPointerAliases(tester *testing.T) {
	const decl = "struct s { int a; int b; };\n"
	for _, test := range []struct {
		name, code string
		sink       uint32
		want       bool
	}{
		// Equivalent spellings of one path.
		{"arrow_equals_dereference_then_dot", decl + "void f(struct s *p) {\n    p->a = source();\n    sink((*p).a);\n}\n", 4, true},
		{"dereference_equals_index_zero", "void f(int *p) {\n    *p = source();\n    sink(p[0]);\n}\n", 3, true},
		{"index_zero_field_equals_arrow", decl + "void f(struct s *p) {\n    p[0].a = source();\n    sink(p->a);\n}\n", 4, true},
		{"address_of_cancels_dereference", decl + "void f(void) {\n    struct s v;\n    v.a = source();\n    sink((&v)->a);\n}\n", 5, true},
		{"different_field", decl + "void f(struct s *p) {\n    p->a = source();\n    sink((*p).b);\n}\n", 4, false},
		// Indexes.
		{"same_constant_index", "void f(void) {\n    int a[4];\n    a[1] = source();\n    sink(a[1]);\n}\n", 4, true},
		{"other_constant_index", "void f(void) {\n    int a[4];\n    a[1] = source();\n    sink(a[2]);\n}\n", 4, false},
		{"variable_index_store_may_be_any", "void f(int i) {\n    int a[4];\n    a[i] = source();\n    sink(a[2]);\n}\n", 4, true},
		{"variable_index_read_may_be_any", "void f(int i) {\n    int a[4];\n    a[2] = source();\n    sink(a[i]);\n}\n", 4, true},
		{"index_one_is_not_dereference", "void f(int *p) {\n    *p = source();\n    sink(p[1]);\n}\n", 3, false},
		{"constant_store_replaces_the_same_path", "void f(void) {\n    int a[4];\n    a[1] = source();\n    a[1] = 0;\n    sink(a[1]);\n}\n", 5, false},
		// Pointer aliases.
		{"pointer_to_variable_whole", "void f(void) {\n    int x = 0;\n    int *p = &x;\n    *p = source();\n    sink(x);\n}\n", 5, true},
		{"pointer_field_to_struct_field", decl + "void f(void) {\n    struct s v;\n    struct s *p = &v;\n    p->a = source();\n    sink(v.a);\n}\n", 6, true},
		{"struct_field_to_pointer_field", decl + "void f(void) {\n    struct s v;\n    struct s *p = &v;\n    v.a = source();\n    sink(p->a);\n}\n", 6, true},
		{"alias_keeps_fields_apart", decl + "void f(void) {\n    struct s v;\n    struct s *p = &v;\n    p->a = source();\n    sink(v.b);\n}\n", 6, false},
		{"alias_through_a_cast", "void f(void) {\n    int x = 0;\n    long *p = (long *)&x;\n    *p = source();\n    sink(x);\n}\n", 5, true},
		{"assignment_after_declaration", "void f(void) {\n    int x = 0;\n    int *p;\n    p = &x;\n    *p = source();\n    sink(x);\n}\n", 6, true},
		{"pointer_with_two_targets_has_no_alias", "void f(int c) {\n    int x = 0, y = 0;\n    int *p = &x;\n    if (c) p = &y;\n    *p = source();\n    sink(x);\n}\n", 6, false},
		{"pointer_assigned_a_non_address_has_no_alias", "void f(int *q) {\n    int x = 0;\n    int *p = &x;\n    p = q;\n    *p = source();\n    sink(x);\n}\n", 6, false},
		{"unrelated_variable", "void f(void) {\n    int x = 0, y = 0;\n    int *p = &x;\n    *p = source();\n    sink(y);\n}\n", 5, false},
		{"aliases_do_not_cross_functions", "int x;\nvoid g(int *p) {\n    *p = source();\n}\nvoid f(void) {\n    int y = 0;\n    int *q = &y;\n    sink(y);\n}\n", 8, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, []sourceFile{{"sample.c", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sink))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

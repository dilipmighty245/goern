//go:build cgo

package passes_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// flowCase is one source-to-sink question about a small program: does the value
// of source() reach the first argument of the sink call on sinkLine? The tables are
// run against Goern by the tests that use them and against Joern by
// evaluation/compare (cases.json is generated from them).
type flowCase struct {
	name, code string
	sinkLine   uint32
	want       bool
}

const pyFill = "def fill(buffer):\n    buffer.append(source())\n"

const fill = "void fill(char *b) {\n    b[0] = source();\n}\n"
const box = "class Box {\npublic:\n  int v;\n  void set(int x) { v = x; }\n  int get() { return v; }\n};\n"

var cControlCases = []flowCase{
	{"assignment", "void f(void) {\n    int x = source();\n    sink(x);\n}\n", 3, true},
	{"constant_is_not_tainted", "void f(void) {\n    int x = 0;\n    source();\n    sink(x);\n}\n", 4, false},
	{"overwritten", "void f(void) {\n    int x = source();\n    x = 0;\n    sink(x);\n}\n", 4, false},
	{"if_branch", "void f(int c) {\n    int x = 0;\n    if (c) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"both_branches_overwrite", "void f(int c) {\n    int x = source();\n    if (c) { x = 0; } else { x = 1; }\n    sink(x);\n}\n", 4, false},
	{"else_if_chain", "void f(int c, int d) {\n    int x = 0;\n    if (c) { x = 1; } else if (d) { x = source(); } else { x = 2; }\n    sink(x);\n}\n", 4, true},
	{"while_may_not_run", "void f(int c) {\n    int x = source();\n    while (c) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"while_sets_the_value", "void f(int c) {\n    int x = 0;\n    while (c) { x = source(); }\n    sink(x);\n}\n", 4, true},
	{"for_loop_body", "void f(int n) {\n    int x = 0;\n    for (int i = 0; i < n; i++) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"for_may_not_run", "void f(int n) {\n    int x = source();\n    for (int i = 0; i < n; i++) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"for_update_reads_the_value", "void f(int n) {\n    int x = 0;\n    for (x = source(); n; n--) { }\n    sink(x);\n}\n", 4, true},
	{"for_initializer_runs_first", "void f(int n) {\n    int x = source();\n    for (x = 0; n; n--) { }\n    sink(x);\n}\n", 4, false},
	{"do_runs_at_least_once", "void f(int c) {\n    int x = source();\n    do { x = 0; } while (c);\n    sink(x);\n}\n", 4, false},
	{"do_value_in_condition", "void f(int c) {\n    int x = 0;\n    do { x = source(); } while (c);\n    sink(x);\n}\n", 4, true},
	{"break_leaves_the_loop", "void f(int c) {\n    int x = 0;\n    while (c) {\n        x = source();\n        break;\n        x = 0;\n    }\n    sink(x);\n}\n", 8, true},
	{"continue_goes_on", "void f(int n) {\n    int x = 0;\n    for (int i = 0; i < n; i++) {\n        if (i) continue;\n        x = source();\n    }\n    sink(x);\n}\n", 7, true},
	{"switch_case", "void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    default:\n        x = 0;\n    }\n    sink(x);\n}\n", 10, true},
	{"switch_all_cases_overwrite", "void f(int n) {\n    int x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    default:\n        x = 1;\n    }\n    sink(x);\n}\n", 10, false},
	{"switch_without_default_may_skip", "void f(int n) {\n    int x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    }\n    sink(x);\n}\n", 8, true},
	{"switch_fallthrough", "void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n    case 2:\n        sink(x);\n    }\n}\n", 7, true},
	{"switch_break_stops_fallthrough", "void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    case 2:\n        sink(x);\n    }\n}\n", 8, false},
	{"goto_skips_the_overwrite", "void f(void) {\n    int x = source();\n    goto done;\n    x = 0;\ndone:\n    sink(x);\n}\n", 6, true},
	{"goto_after_overwrite", "void f(void) {\n    int x = source();\n    x = 0;\n    goto done;\ndone:\n    sink(x);\n}\n", 6, false},
	{"early_return_leaves", "int f(int c) {\n    int x = source();\n    if (c) return 0;\n    sink(x);\n    return 1;\n}\n", 4, true},
	{"increment_reads_and_defines", "void f(void) {\n    int x = source();\n    x++;\n    sink(x);\n}\n", 4, true},
	{"compound_assignment", "void f(void) {\n    int x = 0;\n    x += source();\n    sink(x);\n}\n", 4, true},
	{"shadowed_variable", "void f(void) {\n    int x = source();\n    {\n        int x = 0;\n        sink(x);\n    }\n}\n", 5, false},
	{"outer_variable_after_the_block", "void f(void) {\n    int x = source();\n    {\n        int x = 0;\n    }\n    sink(x);\n}\n", 6, true},
	{"ternary_takes_the_branches", "void f(int c) {\n    int x = c ? source() : 0;\n    sink(x);\n}\n", 3, true},
	{"cast_keeps_the_value", "void f(void) {\n    long x = (long)source();\n    sink(x);\n}\n", 3, true},
}

var cCallCases = []flowCase{
	{"return_value", "int id(int a) {\n    return a;\n}\nvoid f(void) {\n    sink(id(source()));\n}\n", 5, true},
	{"return_value_ignored", "int id(int a) {\n    return 0;\n}\nvoid f(void) {\n    sink(id(source()));\n}\n", 5, false},
	{"buffer_filled_by_the_callee", fill + "void f(void) {\n    char buf[8];\n    fill(buf);\n    sink(buf);\n}\n", 7, true},
	{"callee_leaves_the_buffer", "void fill(char *b) {\n}\nvoid f(void) {\n    char buf[8];\n    source();\n    fill(buf);\n    sink(buf);\n}\n", 7, false},
	{"address_of_variable", "void set(int *p) {\n    *p = source();\n}\nvoid f(void) {\n    int x = 0;\n    set(&x);\n    sink(x);\n}\n", 7, true},
	{"address_of_with_constant", "void set(int *p) {\n    *p = 0;\n}\nvoid f(void) {\n    int x = 0;\n    source();\n    set(&x);\n    sink(x);\n}\n", 8, false},
	{"struct_field", "struct s { int a; int b; };\nvoid f(struct s *p) {\n    p->a = source();\n    sink(p->a);\n}\n", 4, true},
	{"other_struct_field", "struct s { int a; int b; };\nvoid f(struct s *p) {\n    p->a = source();\n    sink(p->b);\n}\n", 4, false},
	{"struct_value_field", "struct s { int a; int b; };\nvoid f(void) {\n    struct s v;\n    v.a = source();\n    sink(v.a);\n}\n", 5, true},
	{"whole_struct_sees_its_fields", "struct s { int a; };\nvoid f(void) {\n    struct s v;\n    v.a = source();\n    sink(v);\n}\n", 5, true},
	{"array_element", "void f(void) {\n    int a[4];\n    a[0] = source();\n    sink(a[0]);\n}\n", 4, true},
	{"other_array_element", "void f(void) {\n    int a[4];\n    a[0] = source();\n    sink(a[1]);\n}\n", 4, false},
	{"dereference", "void f(int *p) {\n    *p = source();\n    sink(*p);\n}\n", 3, true},
	{"struct_passed_to_callee", "struct s { int a; };\nvoid put(struct s *p) {\n    p->a = source();\n}\nvoid f(void) {\n    struct s v;\n    put(&v);\n    sink(v.a);\n}\n", 8, true},
	{"unresolved_call_is_assumed_to_store", "void f(char *src) {\n    char buf[8];\n    char *p = source();\n    strcpy(buf, p);\n    sink(buf);\n}\n", 5, true},
	{"unresolved_call_result", "void f(void) {\n    sink(strlen(source()));\n}\n", 2, true},
	{"call_across_files", "", 0, false},
	{"library_atoi", "void f(char *s) {\n    char *t = source();\n    int n = atoi(t);\n    sink(n);\n}\n", 4, true},
	{"library_strlen", "void f(void) {\n    char *t = source();\n    int n = strlen(t);\n    sink(n);\n}\n", 4, true},
	{"library_strncpy_source_stays", "void f(void) {\n    char buf[8];\n    char *t = source();\n    strncpy(buf, t, 8);\n    sink(buf);\n}\n", 5, false},
	{"library_free_keeps_the_pointer", "void f(void) {\n    char *t = source();\n    free(t);\n    sink(t);\n}\n", 4, true},
	{"library_memcpy_is_assumed", "void f(void) {\n    char buf[8];\n    char *t = source();\n    memcpy(buf, t, 8);\n    sink(buf);\n}\n", 5, true},
}

var cppCases = []flowCase{
	{"local", "void f() {\n  int x = source();\n  sink(x);\n}\n", 3, true},
	{"method_call_argument", "struct A { int id(int a) { return a; } };\nvoid f() {\n  A a;\n  int x = source();\n  sink(a.id(x));\n}\n", 5, true},
	{"free_function_return", "int id(int a) { return a; }\nvoid f() {\n  int x = source();\n  sink(id(x));\n}\n", 4, true},
	{"overload_by_arity", "int pick(int a) { return a; }\nint pick(int a, int b) { return 0; }\nvoid f() {\n  int x = source();\n  sink(pick(1, x));\n}\n", 5, false},
	{"overload_by_arity_flows", "int pick(int a) { return 0; }\nint pick(int a, int b) { return b; }\nvoid f() {\n  int x = source();\n  sink(pick(1, x));\n}\n", 5, true},
	{"default_argument", "int pick(int a, int b = 0) { return a; }\nvoid f() {\n  int x = source();\n  sink(pick(x));\n}\n", 4, true},
	{"field_through_methods", box + "void f() {\n  Box b;\n  b.set(source());\n  sink(b.get());\n}\n", 10, true},
	{"field_constant", box + "void f() {\n  Box b;\n  source();\n  b.set(0);\n  sink(b.get());\n}\n", 11, false},
	{"constructor_initializer", "class P {\n  int v;\npublic:\n  P(int x) : v(x) {}\n  int get() { return v; }\n};\nvoid f() {\n  P p(source());\n  sink(p.get());\n}\n", 9, true},
	{"new_expression", box + "void f() {\n  Box* b = new Box();\n  b->set(source());\n  sink(b->get());\n}\n", 10, true},
	{"lambda_capture", "void f() {\n  int x = source();\n  auto g = [&]() { sink(x); };\n  g();\n}\n", 3, true},
	{"lambda_parameter", "void f() {\n  auto g = [](int a) { sink(a); };\n  g(source());\n}\n", 2, true},
	{"range_for", "void f(int* items) {\n  int x = source();\n  for (auto item : items) { sink(x); }\n}\n", 3, true},
	{"try_catch", "void f() {\n  int x = 0;\n  try { x = source(); throw 1; } catch (int e) { sink(x); }\n}\n", 3, true},
	{"if_initializer", "void f() {\n  if (int v = source(); v > 0) { sink(v); }\n}\n", 2, true},
	{"if_declaration", "void f() {\n  if (int v = source()) { sink(v); }\n}\n", 2, true},
	{"structured_binding", "void f() {\n  auto [a, b] = source();\n  sink(a);\n}\n", 3, true},
	{"cast", "void f() {\n  int x = static_cast<int>(source());\n  sink(x);\n}\n", 3, true},
	{"qualified_call", "namespace n { int id(int a) { return a; } }\nvoid f() {\n  sink(n::id(source()));\n}\n", 3, true},
	{"static_member", "struct S { static int id(int a) { return a; } };\nvoid f() {\n  sink(S::id(source()));\n}\n", 3, true},
	{"this_member", "struct T {\n  int v;\n  void run() { this->v = source(); sink(this->v); }\n};\n", 3, true},
	{"virtual_dispatch", "struct B { virtual int get() { return 0; } };\nstruct D : B { int get() { return source(); } };\nvoid f(B* b) {\n  sink(b->get());\n}\n", 4, true},
}

type exportedCase struct {
	ID       string `json:"id"`
	Language string `json:"language"`
	Code     string `json:"code"`
	SinkLine uint32 `json:"sinkLine"`
	Want     bool   `json:"want"`
}

func exportedCases() []exportedCase {
	var cases []exportedCase
	add := func(group, language string, table []flowCase) {
		for _, test := range table {
			if test.code != "" {
				cases = append(cases, exportedCase{group + "/" + test.name, language, test.code, test.sinkLine, test.want})
			}
		}
	}
	add("c-control", "c", cControlCases)
	add("c-calls", "c", cCallCases)
	add("joern-own-tests", "c", joernTestCases())
	add("cpp", "cpp", cppCases)
	add("python-comprehensions", "python", pyComprehensionCases)
	add("python-output-arguments", "python", pyOutputCases)
	add("go", "go", goCases)
	add("java", "java", javaCases)
	add("javascript-control", "javascript", jsControlCases)
	add("javascript-calls", "javascript", jsCallCases)
	return cases
}

var pyComprehensionCases = []flowCase{
	{"list_element", "def f():\n    items = [source()]\n    out = [x for x in items]\n    sink(out)\n", 4, true},
	{"list_element_transformed", "def f():\n    items = [source()]\n    out = [g(x) for x in items]\n    sink(out)\n", 4, true},
	{"element_is_a_constant", "def f():\n    items = [source()]\n    out = [0 for x in items]\n    sink(out)\n", 4, false},
	{"guard_does_not_block", "def f():\n    items = [source()]\n    out = [x for x in items if x]\n    sink(out)\n", 4, true},
	{"nested_generators", "def f():\n    rows = [[source()]]\n    out = [x for r in rows for x in r]\n    sink(out)\n", 4, true},
	{"set", "def f():\n    items = [source()]\n    out = {x for x in items}\n    sink(out)\n", 4, true},
	{"dictionary_value", "def f():\n    items = [source()]\n    out = {k: v for k, v in items}\n    sink(out)\n", 4, true},
	{"dictionary_from_pairs_of_constants", "def f():\n    items = [source()]\n    out = {1: 2 for x in items}\n    sink(out)\n", 4, false},
	{"generator_in_a_call", "def f():\n    items = [source()]\n    sink(list(x for x in items))\n", 3, true},
	{"the_comprehension_variable_does_not_leak", "def f():\n    x = source()\n    out = [x for x in [1, 2]]\n    sink(x)\n", 4, true},
	{"the_comprehension_variable_is_not_the_outer_one", "def f():\n    x = source()\n    out = [x for x in [1, 2]]\n    sink(out)\n", 4, false},
	{"the_iterable_sees_the_outer_variable", "def f():\n    x = [source()]\n    out = [x for x in x]\n    sink(out)\n", 4, true},
	{"outer_variable_in_the_element", "def f():\n    y = source()\n    out = [y for x in [1]]\n    sink(out)\n", 4, true},
	{"except_alias_is_a_local", "def f():\n    try:\n        source()\n    except ValueError as e:\n        sink(e)\n", 5, false},
}

var pyOutputCases = []flowCase{
	{"stored_by_the_callee", pyFill + "def run():\n    data = []\n    fill(data)\n    sink(data)\n", 6, true},
	// Joern expands an output argument only while no call context is open
	// (TaskCreator.tasksForUnresolvedOutArgs), so a store made by a callee of
	// the callee is not followed.
	{"nested_output_arguments_are_not_expanded_as_in_joern", pyFill + "def outer(box):\n    fill(box)\ndef run():\n    data = []\n    outer(data)\n    sink(data)\n", 8, false},
	{"callee_that_stores_a_constant", "def fill(buffer):\n    buffer.append('constant')\ndef run():\n    data = []\n    source()\n    fill(data)\n    sink(data)\n", 7, false},
	{"callee_that_reassigns_the_parameter", "def fill(buffer):\n    buffer.append(source())\n    buffer = []\ndef run():\n    data = []\n    fill(data)\n    sink(data)\n", 7, false},
	{"callee_that_leaves_it_alone", "def keep(buffer):\n    pass\ndef run():\n    data = source()\n    keep(data)\n    sink(data)\n", 6, true},
	{"only_the_call_that_stored_it", "def put(target, value):\n    target.append(value)\n" +
		"def run():\n    first = []\n    second = []\n    put(first, source())\n    put(second, 'constant')\n    sink(second)\n", 8, false},
	{"the_call_that_stored_it", "def put(target, value):\n    target.append(value)\n" +
		"def run():\n    first = []\n    second = []\n    put(first, source())\n    put(second, 'constant')\n    sink(first)\n", 8, true},
	{"stored_into_a_field_of_the_parameter", "class Box:\n    pass\ndef fill(box):\n    box.item = source()\ndef run():\n    box = Box()\n    fill(box)\n    sink(box)\n", 8, true},
	{"stored_into_a_subscript_of_the_parameter", "def fill(table):\n    table['key'] = source()\ndef run():\n    table = {}\n    fill(table)\n    sink(table)\n", 6, true},
	{"constant_stored_into_a_field", "class Box:\n    pass\ndef fill(box):\n    box.item = 'constant'\ndef run():\n    source()\n    box = Box()\n    fill(box)\n    sink(box)\n", 9, false},
	{"returned_parameter_still_flows", "def keep(buffer):\n    return buffer\ndef run():\n    data = source()\n    sink(keep(data))\n", 5, true},
}

// joernTestCases are programs and verdicts taken from Joern's own c2cpg data-flow
// tests (joern-cli/frontends/c2cpg/src/test/.../dataflow), those whose source is
// cpg.call("source") and sink is cpg.call("sink").argument(1). Joern's test asserts
// the verdict, so these are Joern's expectations, not Goern's.
func joernTestCases() []flowCase {
	data, err := os.ReadFile(filepath.Join("testdata", "joern-tests.json"))
	if err != nil {
		panic(err)
	}
	var raw []struct {
		ID       string `json:"id"`
		Code     string `json:"code"`
		SinkLine uint32 `json:"sinkLine"`
		Want     bool   `json:"want"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		panic(err)
	}
	var cases []flowCase
	for _, item := range raw {
		cases = append(cases, flowCase{item.ID, item.Code, item.SinkLine, item.Want})
	}
	return cases
}

func TestGoernAgainstJoernsOwnDataFlowTests(tester *testing.T) {
	for _, test := range joernTestCases() {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, []sourceFile{{"sample.c", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d, Joern's test expects flow=%v", len(result.Paths), test.want)
			}
		})
	}
}

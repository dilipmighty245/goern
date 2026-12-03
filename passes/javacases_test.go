//go:build cgo

package passes_test

import "strings"

// javaControlCases and javaCallCases are small Java programs: each code is the body of a class (the members), wrapped
// by javaClass as "class Case { <code>\n}" so that every line number is the line of the code. The
// text $C stands for the name of the class. The question is the one of the other tables: does
// the value of source() reach the first argument of the sink call on sinkLine? source and sink
// are not defined, so they are unresolved calls. evaluation/compare runs the same programs
// through Joern (language JAVASRC).
var javaControlCases = []flowCase{
	// control flow
	{"assignment", "static void f() {\n    int x = source();\n    sink(x);\n}\n", 3, true},
	{"constant_is_not_tainted", "static void f() {\n    int x = 0;\n    source();\n    sink(x);\n}\n", 4, false},
	{"overwritten", "static void f() {\n    int x = source();\n    x = 0;\n    sink(x);\n}\n", 4, false},
	{"if_branch", "static void f(boolean c) {\n    int x = 0;\n    if (c) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"both_branches_overwrite", "static void f(boolean c) {\n    int x = source();\n    if (c) { x = 0; } else { x = 1; }\n    sink(x);\n}\n", 4, false},
	{"else_if_chain", "static void f(boolean c, boolean d) {\n    int x = 0;\n    if (c) { x = 1; } else if (d) { x = source(); } else { x = 2; }\n    sink(x);\n}\n", 4, true},
	{"while_may_not_run", "static void f(boolean c) {\n    int x = source();\n    while (c) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"while_sets_the_value", "static void f(boolean c) {\n    int x = 0;\n    while (c) { x = source(); }\n    sink(x);\n}\n", 4, true},
	{"for_loop_body", "static void f(int n) {\n    int x = 0;\n    for (int i = 0; i < n; i++) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"for_may_not_run", "static void f(int n) {\n    int x = source();\n    for (int i = 0; i < n; i++) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"for_initializer_reads_the_value", "static void f(int n) {\n    int x = 0;\n    for (x = source(); n > 0; n--) { }\n    sink(x);\n}\n", 4, true},
	{"for_initializer_runs_first", "static void f(int n) {\n    int x = source();\n    for (x = 0; n > 0; n--) { }\n    sink(x);\n}\n", 4, false},
	{"for_without_condition", "static void f() {\n    int x = 0;\n    for (;;) {\n        x = source();\n        break;\n    }\n    sink(x);\n}\n", 7, true},
	{"for_update_runs_after_the_body", "static void f(int n) {\n    int x = 0;\n    for (int i = 0; i < n; x = source()) {\n        sink(x);\n        i++;\n    }\n}\n", 4, true},
	{"for_update_does_not_run_before_the_body", "static void f(int n) {\n    int x = 0;\n    for (int i = 0; i < 1; x = source()) {\n        sink(x);\n        break;\n    }\n}\n", 4, false},
	{"do_runs_at_least_once", "static void f(boolean c) {\n    int x = source();\n    do { x = 0; } while (c);\n    sink(x);\n}\n", 4, false},
	{"do_value_in_condition", "static void f(boolean c) {\n    int x = 0;\n    do { x = source(); } while (c);\n    sink(x);\n}\n", 4, true},
	{"break_leaves_the_loop", "static void f(boolean c) {\n    int x = 0;\n    while (c) {\n        x = source();\n        break;\n    }\n    sink(x);\n}\n", 7, true},
	{"code_after_break_is_dead", "static void f(boolean c) {\n    int x = 0;\n    while (c) {\n        x = source();\n        break;\n        x = 0;\n    }\n    sink(x);\n}\n", 8, true},
	{"continue_goes_on", "static void f(int n) {\n    int x = 0;\n    for (int i = 0; i < n; i++) {\n        if (i > 1) continue;\n        x = source();\n    }\n    sink(x);\n}\n", 7, true},
	{"labeled_break_leaves_both_loops", "static void f(boolean c) {\n    int x = source();\n    outer: do {\n        for (;;) { break outer; }\n        x = 0;\n    } while (c);\n    sink(x);\n}\n", 7, true},
	{"unlabeled_break_leaves_one_loop", "static void f(boolean c) {\n    int x = source();\n    do {\n        for (;;) { break; }\n        x = 0;\n    } while (c);\n    sink(x);\n}\n", 7, false},
	{"labeled_continue_skips_the_rest", "static void f(int n) {\n    int x = 0;\n    outer: for (int i = 0; i < n; i++) {\n        for (;;) { continue outer; }\n        x = source();\n    }\n    sink(x);\n}\n", 7, false},
	{"switch_case", "static void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    default:\n        x = 0;\n    }\n    sink(x);\n}\n", 10, true},
	{"switch_all_cases_overwrite", "static void f(int n) {\n    int x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    default:\n        x = 1;\n    }\n    sink(x);\n}\n", 10, false},
	{"switch_without_default_may_skip", "static void f(int n) {\n    int x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    }\n    sink(x);\n}\n", 8, true},
	{"switch_fallthrough", "static void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n    case 2:\n        sink(x);\n    }\n}\n", 7, true},
	{"switch_break_stops_fallthrough", "static void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    case 2:\n        sink(x);\n    }\n}\n", 8, false},
	{"switch_rule_does_not_fall_through", "static void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1 -> x = source();\n    case 2 -> sink(x);\n    default -> x = 1;\n    }\n}\n", 5, false},
	{"switch_rule_value", "static void f(int n) {\n    int x = 0;\n    switch (n) {\n    case 1 -> x = source();\n    default -> x = 1;\n    }\n    sink(x);\n}\n", 7, true},
	{"early_return_leaves", "static int f(boolean c) {\n    int x = source();\n    if (c) return 0;\n    sink(x);\n    return 1;\n}\n", 4, true},
	{"increment_reads_and_defines", "static void f() {\n    int x = source();\n    x++;\n    sink(x);\n}\n", 4, true},
	{"compound_assignment", "static void f() {\n    int x = 0;\n    x += source();\n    sink(x);\n}\n", 4, true},
	{"sibling_blocks_reuse_a_name", "static void f() {\n    {\n        int y = source();\n    }\n    {\n        int y = 0;\n        sink(y);\n    }\n}\n", 7, false},
	{"outer_variable_after_the_block", "static void f() {\n    int x = source();\n    {\n        int y = 0;\n    }\n    sink(x);\n}\n", 6, true},
	{"ternary_takes_the_branches", "static void f(boolean c) {\n    int x = c ? source() : 0;\n    sink(x);\n}\n", 3, true},
	{"cast_keeps_the_value", "static void f() {\n    long x = (long) source();\n    sink(x);\n}\n", 3, true},
	{"string_concatenation", "static void f() {\n    String s = \"a\" + source();\n    sink(s);\n}\n", 3, true},
	{"array_element", "static void f() {\n    int[] a = new int[4];\n    a[0] = source();\n    sink(a[0]);\n}\n", 4, true},
	{"other_array_element", "static void f() {\n    int[] a = new int[4];\n    a[0] = source();\n    sink(a[1]);\n}\n", 4, false},
	{"whole_array_sees_its_elements", "static void f() {\n    int[] a = new int[4];\n    a[0] = source();\n    sink(a);\n}\n", 4, true},
	// exceptions
	{"try_catch", "static void f() {\n    int x = 0;\n    try { x = source(); throw new RuntimeException(); } catch (RuntimeException e) { sink(x); }\n}\n", 3, true},
	{"try_normal_path", "static void f() {\n    int x = 0;\n    try { x = source(); } catch (RuntimeException e) { x = 1; }\n    sink(x);\n}\n", 4, true},
	{"try_finally", "static void f() {\n    int x = 0;\n    try { x = source(); } finally { sink(x); }\n}\n", 3, true},
	{"catch_parameter_is_not_the_value", "static void f() {\n    int x = source();\n    try { x = 0; } catch (RuntimeException e) { sink(e); }\n}\n", 3, false},
	// loops over collections
	{"enhanced_for_value_before_the_loop", "static void f(java.util.List<String> items) {\n    String x = source();\n    for (String item : items) { sink(x); }\n}\n", 3, true},
	{"enhanced_for_element", "static void f() {\n    java.util.List<String> items = source();\n    for (String item : items) { sink(item); }\n}\n", 3, true},
	{"enhanced_for_array_element", "static void f() {\n    String[] items = source();\n    for (String item : items) { sink(item); }\n}\n", 3, true},
	{"enhanced_for_unrelated_collection", "static void f() {\n    java.util.List<String> items = new java.util.ArrayList<>();\n    source();\n    for (String item : items) { sink(item); }\n}\n", 4, false},
}

var javaCallCases = []flowCase{
	{"static_return_value", "static int id(int a) {\n    return a;\n}\nstatic void f() {\n    sink(id(source()));\n}\n", 5, true},
	{"static_return_ignores_the_argument", "static int id(int a) {\n    return 0;\n}\nstatic void f() {\n    sink(id(source()));\n}\n", 5, false},
	{"instance_method", "int id(int a) {\n    return a;\n}\nvoid f() {\n    sink(id(source()));\n}\n", 5, true},
	{"qualified_static_call", "static int id(int a) {\n    return a;\n}\nstatic void f() {\n    sink($C.id(source()));\n}\n", 5, true},
	{"overload_by_arity", "static int pick(int a) {\n    return a;\n}\nstatic int pick(int a, int b) {\n    return 0;\n}\nstatic void f() {\n    sink(pick(1, source()));\n}\n", 8, false},
	{"overload_by_arity_flows", "static int pick(int a) {\n    return 0;\n}\nstatic int pick(int a, int b) {\n    return b;\n}\nstatic void f() {\n    sink(pick(1, source()));\n}\n", 8, true},
	{"overload_by_declared_type", "static int pick(String a) {\n    return 0;\n}\nstatic int pick(int a) {\n    return a;\n}\nstatic void f() {\n    int x = source();\n    sink(pick(x));\n}\n", 9, true},
	{"overload_by_declared_type_other", "static int pick(String a) {\n    return a.length();\n}\nstatic int pick(int a) {\n    return 0;\n}\nstatic void f() {\n    int x = source();\n    sink(pick(x));\n}\n", 9, false},
	{"varargs", "static String first(String... xs) {\n    return xs[0];\n}\nstatic void f() {\n    sink(first(source(), \"a\"));\n}\n", 5, true},
	{"recursion", "static int rec(int a, int n) {\n    if (n == 0) return a;\n    return rec(a, n - 1);\n}\nstatic void f() {\n    sink(rec(source(), 3));\n}\n", 6, true},
	{"argument_reaches_the_sink_in_the_callee", "static void show(int a) {\n    sink(a);\n}\nstatic void f() {\n    show(source());\n}\n", 2, true},
	{"constant_argument_does_not", "static void show(int a) {\n    sink(a);\n}\nstatic void f() {\n    source();\n    show(0);\n}\n", 2, false},
	{"callee_stores_into_the_parameter_field", "static class Box { int v; }\nstatic void fill(Box b) {\n    b.v = source();\n}\nstatic void f() {\n    Box b = new Box();\n    fill(b);\n    sink(b.v);\n}\n", 8, true},
	{"callee_stores_a_constant", "static class Box { int v; }\nstatic void fill(Box b) {\n    b.v = 0;\n}\nstatic void f() {\n    Box b = new Box();\n    source();\n    fill(b);\n    sink(b.v);\n}\n", 9, false},
	{"callee_fills_the_array", "static void fill(int[] a) {\n    a[0] = source();\n}\nstatic void f() {\n    int[] a = new int[2];\n    fill(a);\n    sink(a[0]);\n}\n", 7, true},
	// fields
	{"field_through_methods", "int v;\nvoid set(int x) {\n    v = x;\n}\nint get() {\n    return v;\n}\nvoid f() {\n    set(source());\n    sink(get());\n}\n", 10, true},
	{"field_constant", "int v;\nvoid set(int x) {\n    v = x;\n}\nint get() {\n    return v;\n}\nvoid f() {\n    source();\n    set(0);\n    sink(get());\n}\n", 11, false},
	{"this_field_same_method", "int v;\nint w;\nvoid f() {\n    this.v = source();\n    sink(this.v);\n}\n", 5, true},
	// Joern reports this flow too: every call defines its receiver, so the store into this.v reaches the
	// receiver this of the sink call, and an unresolved call is assumed to store its arguments there.
	{"other_field_flows_through_the_call_receiver", "int v;\nint w;\nvoid f() {\n    this.v = source();\n    sink(this.w);\n}\n", 5, true},
	{"field_by_simple_name", "int v;\nvoid f() {\n    v = source();\n    sink(v);\n}\n", 4, true},
	{"field_overwritten", "int v;\nvoid f() {\n    v = source();\n    v = 0;\n    sink(v);\n}\n", 5, false},
	{"field_of_an_object", "static class Box { int v; }\nstatic void f() {\n    Box b = new Box();\n    b.v = source();\n    sink(b.v);\n}\n", 5, true},
	{"field_of_another_object", "static class Box { int v; }\nstatic void f() {\n    Box a = new Box();\n    Box b = new Box();\n    a.v = source();\n    sink(b.v);\n}\n", 6, false},
	{"field_of_the_object_written_by_a_method", "static class Box {\n    int v;\n    void set(int x) { v = x; }\n}\nstatic void f() {\n    Box b = new Box();\n    b.set(source());\n    sink(b.v);\n}\n", 8, true},
	{"static_field_same_method", "static int g;\nstatic void f() {\n    g = source();\n    sink(g);\n}\n", 4, true},
	{"static_field_overwritten", "static int g;\nstatic void f() {\n    g = source();\n    g = 0;\n    sink(g);\n}\n", 5, false},
	{"static_field_through_methods", "static int g;\nstatic void put(int x) {\n    g = x;\n}\nstatic int take() {\n    return g;\n}\nstatic void f() {\n    put(source());\n    sink(take());\n}\n", 10, true},
	{"static_field_qualified", "static int g;\nstatic void f() {\n    $C.g = source();\n    sink($C.g);\n}\n", 4, true},
	{"static_field_constant", "static int g;\nstatic void put(int x) {\n    g = x;\n}\nstatic int take() {\n    return g;\n}\nstatic void f() {\n    source();\n    put(0);\n    sink(take());\n}\n", 11, false},
	{"initializer_of_a_field", "int v = source();\nvoid f() {\n    sink(v);\n}\n", 3, true},
	// objects
	{"constructor", "static class P {\n    int v;\n    P(int x) { v = x; }\n    int get() { return v; }\n}\nstatic void f() {\n    P p = new P(source());\n    sink(p.get());\n}\n", 8, true},
	{"constructor_constant", "static class P {\n    int v;\n    P(int x) { v = x; }\n    int get() { return v; }\n}\nstatic void f() {\n    source();\n    P p = new P(0);\n    sink(p.get());\n}\n", 9, false},
	{"constructor_chain_through_this", "static class P {\n    int v;\n    P(int x) { v = x; }\n    P() { this(source()); }\n    int get() { return v; }\n}\nstatic void f() {\n    sink(new P().get());\n}\n", 8, true},
	{"fluent_setter", "static class Box {\n    int v;\n    Box set(int x) { v = x; return this; }\n    int get() { return v; }\n}\nstatic void f() {\n    Box b = new Box().set(source());\n    sink(b.get());\n}\n", 8, true},
	{"inherited_method", "static class B {\n    int v;\n    void set(int x) { v = x; }\n    int get() { return v; }\n}\nstatic class D extends B { }\nstatic void f() {\n    D d = new D();\n    d.set(source());\n    sink(d.get());\n}\n", 10, true},
	{"override_is_reached", "static class B {\n    int get() { return 0; }\n}\nstatic class D extends B {\n    int get() { return source(); }\n}\nstatic void f(B b) {\n    sink(b.get());\n}\n", 8, true},
	{"override_in_an_unrelated_class_is_not", "static class B {\n    int get() { return 0; }\n}\nstatic class D {\n    int get() { return source(); }\n}\nstatic void f(B b) {\n    sink(b.get());\n}\n", 8, false},
	{"interface_dispatch", "interface I {\n    int get();\n}\nstatic class Impl implements I {\n    public int get() { return source(); }\n}\nstatic void f(I i) {\n    sink(i.get());\n}\n", 8, true},
	{"super_call", "static class B {\n    int get(int x) { return x; }\n}\nstatic class D extends B {\n    int get(int x) { return super.get(x); }\n}\nstatic void f(D d) {\n    sink(d.get(source()));\n}\n", 8, true},
	{"anonymous_class_captures", "static void f() {\n    final int x = source();\n    Runnable r = new Runnable() {\n        public void run() { sink(x); }\n    };\n}\n", 4, true},
	// lambdas
	{"lambda_captures", "static void f() {\n    int x = source();\n    Runnable r = () -> sink(x);\n    r.run();\n}\n", 3, true},
	{"lambda_parameter", "static void f() {\n    java.util.function.Function<Integer, Integer> g = a -> { sink(a); return a; };\n    g.apply(source());\n}\n", 2, true},
	{"lambda_result", "static void f() {\n    java.util.function.Function<Integer, Integer> g = a -> a;\n    sink(g.apply(source()));\n}\n", 3, true},
	{"lambda_ignores_its_argument", "static void f() {\n    java.util.function.Function<Integer, Integer> g = a -> 0;\n    sink(g.apply(source()));\n}\n", 3, false},
	{"lambda_passed_to_a_method", "static int twice(java.util.function.Function<Integer, Integer> g, int v) {\n    return g.apply(v);\n}\nstatic void f() {\n    sink(twice(a -> a, source()));\n}\n", 5, true},
	// library calls
	{"unresolved_call_is_assumed_to_store", "static void f() {\n    StringBuilder sb = new StringBuilder();\n    sb.append(source());\n    sink(sb.toString());\n}\n", 4, true},
	{"unresolved_call_result", "static void f() {\n    String s = source();\n    sink(s.trim());\n}\n", 3, true},
	{"library_split_receiver", "static void f() {\n    String s = source();\n    String[] parts = s.split(\",\");\n    sink(parts[0]);\n}\n", 4, true},
	{"library_compare_to_receiver", "static void f() {\n    String s = source();\n    int c = s.compareTo(\"x\");\n    sink(c);\n}\n", 4, true},
	{"library_println_does_not_store", "static void f(java.io.PrintStream out) {\n    String s = source();\n    out.println(s);\n    sink(out);\n}\n", 4, false},
	{"library_print_does_not_store", "static void f(java.io.PrintStream out) {\n    String s = source();\n    out.print(s);\n    sink(out);\n}\n", 4, false},
	{"list_add_and_get", "static void f() {\n    java.util.List<String> l = new java.util.ArrayList<>();\n    l.add(source());\n    sink(l.get(0));\n}\n", 4, true},
	{"list_without_the_value", "static void f() {\n    java.util.List<String> l = new java.util.ArrayList<>();\n    source();\n    l.add(\"x\");\n    sink(l.get(0));\n}\n", 5, false},
	{"map_put_and_get", "static void f() {\n    java.util.Map<String, String> m = new java.util.HashMap<>();\n    m.put(\"k\", source());\n    sink(m.get(\"k\"));\n}\n", 4, true},
	{"static_method_of_the_library", "static void f() {\n    String s = source();\n    int n = Integer.parseInt(s);\n    sink(n);\n}\n", 4, true},
	{"string_format", "static void f() {\n    String s = source();\n    sink(String.format(\"%s\", s));\n}\n", 3, true},
	{"string_builder_chain", "static void f() {\n    String s = source();\n    sink(new StringBuilder().append(s).append(1).toString());\n}\n", 3, true},
	{"getter_of_another_class", "static class Box {\n    private String v;\n    Box(String v) { this.v = v; }\n    String get() { return v; }\n}\nstatic void f() {\n    Box b = new Box(source());\n    sink(b.get());\n}\n", 8, true},
	{"two_objects_through_the_same_methods", "static class Box {\n    private String v;\n    void set(String v) { this.v = v; }\n    String get() { return v; }\n}\nstatic void f() {\n    Box a = new Box();\n    Box b = new Box();\n    a.set(source());\n    b.set(\"x\");\n    sink(b.get());\n}\n", 11, true},
	{"super_constructor_stores_the_field", "static class B {\n    protected int v;\n    B(int x) { v = x; }\n}\nstatic class D extends B {\n    D(int x) { super(x); }\n    int get() { return v; }\n}\nstatic void f() {\n    sink(new D(source()).get());\n}\n", 10, true},
	{"nested_class_reads_the_outer_field", "int v;\nclass In {\n    int get() { return v; }\n}\nvoid f() {\n    v = source();\n    sink(new In().get());\n}\n", 7, true},
	{"enum_value_of_the_field", "enum E {\n    X(1), Y(2);\n    final int n;\n    E(int n) { this.n = n; }\n    int get() { return n; }\n}\nstatic void f() {\n    source();\n    sink(E.X.get());\n}\n", 9, false},
	{"interface_default_method", "interface I {\n    default int twice(int x) { return x + x; }\n}\nstatic class C implements I { }\nstatic void f() {\n    sink(new C().twice(source()));\n}\n", 6, true},
	{"static_nested_constant", "static final String K = \"k\";\nstatic void f() {\n    source();\n    sink(K);\n}\n", 4, false},
	{"array_of_objects", "static void f() {\n    String[] a = new String[2];\n    a[0] = source();\n    a[1] = \"x\";\n    sink(a[0]);\n}\n", 5, true},
	{"array_element_overwritten_by_another_index", "static void f() {\n    String[] a = new String[2];\n    a[0] = source();\n    a[1] = \"x\";\n    sink(a[1]);\n}\n", 5, false},
	{"try_with_resources_value", "static void f() throws Exception {\n    try (java.io.StringReader r = new java.io.StringReader(source())) {\n        sink(r);\n    }\n}\n", 3, true},
	{"ternary_in_an_argument", "static void f(boolean c) {\n    sink(c ? source() : \"x\");\n}\n", 2, true},
	{"compound_string_append", "static void f() {\n    String s = \"a\";\n    s += source();\n    sink(s);\n}\n", 4, true},
	{"synchronized_block", "static void f(Object lock) {\n    int x = source();\n    synchronized (lock) { sink(x); }\n}\n", 3, true},
	{"return_in_a_loop", "static int f(int n) {\n    for (int i = 0; i < n; i++) {\n        if (i > 3) return source();\n    }\n    return 0;\n}\nstatic void g() {\n    sink(f(5));\n}\n", 8, true},
	{"cast_of_an_object", "static void f() {\n    Object o = source();\n    String s = (String) o;\n    sink(s);\n}\n", 4, true},
	{"instance_initializer_through_the_constructor", "int v = 1;\nint w;\n$C() { w = source(); }\nint get() { return w; }\nstatic void f() {\n    sink(new $C().get());\n}\n", 6, true},
	{"library_split_delimiter", "static void f() {\n    String d = source();\n    String[] parts = \"a,b\".split(d);\n    sink(parts[0]);\n}\n", 4, true},
}

// javaCases are all the programs of the two tables.
var javaCases = append(append([]flowCase(nil), javaControlCases...), javaCallCases...)

// javaClass wraps the members of a case as a class on the first line, so that line numbers are the
// code's own.
func javaClass(name, code string) string {
	return "class " + name + " { " + strings.ReplaceAll(code, "$C", name) + "\n}\n"
}

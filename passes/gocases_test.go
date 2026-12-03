//go:build cgo

package passes_test

import (
	"fmt"
	"strings"
	"testing"
)

// goCase builds a flowCase from a Go program with exactly one sink call; the line
// of the sink is found, not written down.
func goCase(name string, want bool, code string) flowCase {
	lines := strings.Split(code, "\n")
	found := 0
	line := 0
	for i, text := range lines {
		if strings.Contains(text, "sink(") && !strings.Contains(text, "func sink(") {
			found++
			line = i + 1
		}
	}
	if found != 1 {
		panic(fmt.Sprintf("go case %s needs exactly one sink call, has %d", name, found))
	}
	return flowCase{name, "package main\n" + code, uint32(line + 1), want}
}

// goControlCases are Go control-flow programs: does source() reach sink()?
var goControlCases = []flowCase{
	goCase("assignment", true, "func f() {\n    x := source()\n    sink(x)\n}\n"),
	goCase("constant_is_not_tainted", false, "func f() {\n    x := 0\n    source()\n    sink(x)\n}\n"),
	goCase("overwritten", false, "func f() {\n    x := source()\n    x = 0\n    sink(x)\n}\n"),
	goCase("var_declaration", true, "func f() {\n    var x = source()\n    sink(x)\n}\n"),
	goCase("if_branch", true, "func f(c bool) {\n    x := 0\n    if c {\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("both_branches_overwrite", false, "func f(c bool) {\n    x := source()\n    if c {\n        x = 0\n    } else {\n        x = 1\n    }\n    sink(x)\n}\n"),
	goCase("else_branch", true, "func f(c bool) {\n    x := 0\n    if c {\n        x = 1\n    } else {\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("else_if_chain", true, "func f(c, d bool) {\n    x := 0\n    if c {\n        x = 1\n    } else if d {\n        x = source()\n    } else {\n        x = 2\n    }\n    sink(x)\n}\n"),
	goCase("if_initializer", true, "func f() {\n    if x := source(); x > 0 {\n        sink(x)\n    }\n}\n"),
	goCase("if_initializer_scope", false, "func f() {\n    x := 0\n    if x := source(); x > 0 {\n    }\n    sink(x)\n}\n"),
	goCase("for_loop_body", true, "func f(n int) {\n    x := 0\n    for i := 0; i < n; i++ {\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("for_may_not_run", true, "func f(n int) {\n    x := source()\n    for i := 0; i < n; i++ {\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("for_update_reads_the_value", true, "func f(n int) {\n    x := 0\n    for x = source(); n > 0; n-- {\n    }\n    sink(x)\n}\n"),
	goCase("for_initializer_runs_first", false, "func f(n int) {\n    x := source()\n    for x = 0; n > 0; n-- {\n    }\n    sink(x)\n}\n"),
	goCase("for_update_statement", true, "func f(n int) {\n    x := 0\n    for i := 0; i < n; x = source() {\n        i++\n    }\n    sink(x)\n}\n"),
	goCase("endless_loop_leaves_by_break", true, "func f() {\n    x := 0\n    for {\n        x = source()\n        break\n    }\n    sink(x)\n}\n"),
	goCase("endless_loop_never_leaves_without_break", false, "func f() {\n    x := source()\n    for {\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("while_style_loop", true, "func f(c bool) {\n    x := 0\n    for c {\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("break_leaves_the_loop", true, "func f(c bool) {\n    x := 0\n    for c {\n        x = source()\n        break\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("continue_goes_on", true, "func f(n int) {\n    x := 0\n    for i := 0; i < n; i++ {\n        if i > 1 {\n            continue\n        }\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("labeled_break_leaves_both_loops", true, "func f() {\n    x := 0\n    outer:\n    for {\n        for {\n            x = source()\n            break outer\n        }\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("labeled_continue_goes_to_the_outer_loop", true, "func f(n int) {\n    x := 0\n    outer:\n    for i := 0; i < n; i++ {\n        for {\n            x = source()\n            continue outer\n        }\n    }\n    sink(x)\n}\n"),
	goCase("unlabeled_break_only_leaves_the_inner_loop", false, "func f() {\n    x := 0\n    for {\n        for {\n            x = source()\n            break\n        }\n        x = 0\n        break\n    }\n    sink(x)\n}\n"),
	goCase("range_value", true, "func f() {\n    items := []int{source()}\n    for _, v := range items {\n        sink(v)\n    }\n}\n"),
	goCase("range_of_a_constant", false, "func f() {\n    source()\n    for _, v := range []int{1, 2} {\n        sink(v)\n    }\n}\n"),
	goCase("range_without_variables", false, "func f() {\n    x := 0\n    for range []int{source()} {\n        sink(x)\n    }\n}\n"),
	goCase("range_may_not_run", true, "func f(items []int) {\n    x := source()\n    for _, v := range items {\n        x = v\n    }\n    sink(x)\n}\n"),
	goCase("range_assigns_existing_variables", true, "func f(items []int) {\n    var v int\n    items[0] = source()\n    for _, v = range items {\n    }\n    sink(v)\n}\n"),
	goCase("switch_case", true, "func f(n int) {\n    x := 0\n    switch n {\n    case 1:\n        x = source()\n    default:\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("switch_all_cases_overwrite", false, "func f(n int) {\n    x := source()\n    switch n {\n    case 1:\n        x = 0\n    default:\n        x = 1\n    }\n    sink(x)\n}\n"),
	goCase("switch_without_default_may_skip", true, "func f(n int) {\n    x := source()\n    switch n {\n    case 1:\n        x = 0\n    }\n    sink(x)\n}\n"),
	goCase("switch_has_no_fallthrough", false, "func f(n int) {\n    x := 0\n    switch n {\n    case 1:\n        x = source()\n    case 2:\n        sink(x)\n    }\n}\n"),
	goCase("switch_fallthrough", true, "func f(n int) {\n    x := 0\n    switch n {\n    case 1:\n        x = source()\n        fallthrough\n    case 2:\n        sink(x)\n    }\n}\n"),
	goCase("switch_break_leaves", true, "func f(n int) {\n    x := 0\n    switch n {\n    case 1:\n        x = source()\n        break\n    }\n    sink(x)\n}\n"),
	goCase("switch_without_tag", true, "func f(n int) {\n    x := 0\n    switch {\n    case n > 1:\n        x = source()\n    }\n    sink(x)\n}\n"),
	goCase("switch_initializer", true, "func f() {\n    switch x := source(); x {\n    case 1:\n        sink(x)\n    }\n}\n"),
	goCase("case_expression_is_evaluated", true, "func f(n int) {\n    x := source()\n    switch n {\n    case x:\n        sink(x)\n    }\n}\n"),
	goCase("type_switch_binding", true, "func f() {\n    var v interface{} = source()\n    switch t := v.(type) {\n    case int:\n        sink(t)\n    }\n}\n"),
	goCase("select_receive", true, "func f(ch chan int) {\n    ch <- source()\n    x := 0\n    select {\n    case v := <-ch:\n        x = v\n    default:\n    }\n    sink(x)\n}\n"),
	goCase("goto_skips_the_overwrite", true, "func f() {\n    x := source()\n    goto done\n    x = 0\ndone:\n    sink(x)\n}\n"),
	goCase("goto_after_overwrite", false, "func f() {\n    x := source()\n    x = 0\n    goto done\ndone:\n    sink(x)\n}\n"),
	goCase("early_return_leaves", true, "func f(c bool) int {\n    x := source()\n    if c {\n        return 0\n    }\n    sink(x)\n    return 1\n}\n"),
	goCase("increment_reads_and_defines", true, "func f() {\n    x := source()\n    x++\n    sink(x)\n}\n"),
	goCase("compound_assignment", true, "func f() {\n    x := 0\n    x += source()\n    sink(x)\n}\n"),
	goCase("shadowed_variable", false, "func f() {\n    x := source()\n    {\n        x := 0\n        sink(x)\n    }\n}\n"),
	goCase("outer_variable_after_the_block", true, "func f() {\n    x := source()\n    {\n        x := 0\n        _ = x\n    }\n    sink(x)\n}\n"),
	goCase("redeclaration_refers_to_the_outer_variable", true, "func f() {\n    x := source()\n    {\n        x := x\n        sink(x)\n    }\n}\n"),
	goCase("conversion_keeps_the_value", true, "func f() {\n    x := int64(source())\n    sink(x)\n}\n"),
	goCase("expression_keeps_the_value", true, "func f() {\n    x := source() + 1\n    sink(x)\n}\n"),
	goCase("index_reads_the_container", true, "func f() {\n    a := []int{source()}\n    sink(a[0])\n}\n"),
	goCase("index_does_not_take_the_subscript", false, "func f() {\n    i := source()\n    a := []int{1, 2}\n    sink(a[i])\n}\n"),
}

// goMultiCases are multiple assignment and multiple results.
var goMultiCases = []flowCase{
	goCase("tuple_assignment_from_a_call", true, "func two() (int, int) {\n    return source(), 0\n}\nfunc f() {\n    a, b := two()\n    sink(a)\n}\n"),
	goCase("results_are_one_value", true, "func two() (int, int) {\n    return source(), 0\n}\nfunc f() {\n    a, b := two()\n    sink(b)\n}\n"),
	goCase("tuple_assignment_ignores_a_constant_callee", false, "func two() (int, int) {\n    return 1, 2\n}\nfunc f() {\n    a, b := two()\n    source()\n    sink(b)\n}\n"),
	goCase("parallel_assignment", true, "func f() {\n    a, b := source(), 0\n    sink(a)\n}\n"),
	goCase("parallel_assignment_keeps_them_apart", false, "func f() {\n    a, b := source(), 0\n    sink(b)\n}\n"),
	goCase("swap", true, "func f() {\n    a, b := source(), 0\n    a, b = b, a\n    sink(b)\n}\n"),
	goCase("swap_moves_the_value", false, "func f() {\n    a, b := source(), 0\n    a, b = b, a\n    sink(a)\n}\n"),
	goCase("declaration_with_several_names", true, "func f() {\n    var a, b = 0, source()\n    sink(b)\n}\n"),
	goCase("comma_ok_index", true, "func f() {\n    m := map[string]int{\"k\": source()}\n    v, ok := m[\"k\"]\n    sink(v)\n}\n"),
	goCase("comma_ok_receive", true, "func f(ch chan int) {\n    ch <- source()\n    v, ok := <-ch\n    sink(v)\n}\n"),
	goCase("named_result_bare_return", true, "func get() (x int) {\n    x = source()\n    return\n}\nfunc f() {\n    sink(get())\n}\n"),
	goCase("named_result_explicit_return", true, "func get() (x int) {\n    return source()\n}\nfunc f() {\n    sink(get())\n}\n"),
	goCase("named_result_overwritten", false, "func get() (x int) {\n    x = source()\n    x = 0\n    return\n}\nfunc f() {\n    sink(get())\n}\n"),
	goCase("tuple_pass_through", true, "func pair(a, b int) (int, int) {\n    return b, a\n}\nfunc f() {\n    x, y := pair(0, source())\n    sink(x)\n}\n"),
	goCase("error_result_of_an_unknown_call", true, "func f() {\n    v, err := read(source())\n    sink(v)\n}\n"),
}

// goCallCases are calls: functions, methods, receivers, closures, interfaces,
// package-level variables, struct fields and the built-in channel and defer forms.
var goCallCases = []flowCase{
	goCase("return_value", true, "func id(a int) int {\n    return a\n}\nfunc f() {\n    sink(id(source()))\n}\n"),
	goCase("return_value_ignored", false, "func id(a int) int {\n    return 0\n}\nfunc f() {\n    sink(id(source()))\n}\n"),
	goCase("argument_binds_the_parameter", false, "func second(a, b int) int {\n    return b\n}\nfunc f() {\n    sink(second(source(), 0))\n}\n"),
	goCase("second_argument", true, "func second(a, b int) int {\n    return b\n}\nfunc f() {\n    sink(second(0, source()))\n}\n"),
	goCase("variadic_argument", true, "func first(xs ...int) int {\n    return xs[0]\n}\nfunc f() {\n    sink(first(source(), 2))\n}\n"),
	goCase("slice_filled_by_the_callee", true, "func fill(b []int) {\n    b[0] = source()\n}\nfunc f() {\n    buf := make([]int, 4)\n    fill(buf)\n    sink(buf)\n}\n"),
	goCase("callee_leaves_the_slice", false, "func fill(b []int) {\n}\nfunc f() {\n    buf := make([]int, 4)\n    source()\n    fill(buf)\n    sink(buf)\n}\n"),
	goCase("map_filled_by_the_callee", true, "func fill(m map[string]int) {\n    m[\"k\"] = source()\n}\nfunc f() {\n    m := map[string]int{}\n    fill(m)\n    sink(m[\"k\"])\n}\n"),
	goCase("pointer_to_variable", true, "func set(p *int) {\n    *p = source()\n}\nfunc f() {\n    x := 0\n    set(&x)\n    sink(x)\n}\n"),
	goCase("pointer_set_to_a_constant", false, "func set(p *int) {\n    *p = 0\n}\nfunc f() {\n    x := 0\n    source()\n    set(&x)\n    sink(x)\n}\n"),
	goCase("struct_field", true, "type T struct{ a, b int }\nfunc f(p *T) {\n    p.a = source()\n    sink(p.a)\n}\n"),
	goCase("other_struct_field", false, "type T struct{ a, b int }\nfunc f(p *T) {\n    p.a = source()\n    sink(p.b)\n}\n"),
	goCase("struct_value_field", true, "type T struct{ a, b int }\nfunc f() {\n    var v T\n    v.a = source()\n    sink(v.a)\n}\n"),
	goCase("whole_struct_sees_its_fields", true, "type T struct{ a int }\nfunc f() {\n    var v T\n    v.a = source()\n    sink(v)\n}\n"),
	goCase("nested_field_path", true, "type In struct{ x int }\ntype T struct{ in In }\nfunc f() {\n    var v T\n    v.in.x = source()\n    sink(v.in.x)\n}\n"),
	goCase("sibling_of_a_nested_field", false, "type In struct{ x, y int }\ntype T struct{ in In }\nfunc f() {\n    var v T\n    v.in.x = source()\n    sink(v.in.y)\n}\n"),
	goCase("struct_literal_field", true, "type T struct{ a, b int }\nfunc f() {\n    v := T{a: source()}\n    sink(v.a)\n}\n"),
	goCase("pointer_to_struct_literal", true, "type T struct{ a int }\nfunc f() {\n    v := &T{a: source()}\n    sink(v.a)\n}\n"),
	goCase("array_element", true, "func f() {\n    var a [4]int\n    a[0] = source()\n    sink(a[0])\n}\n"),
	goCase("other_array_element", false, "func f() {\n    var a [4]int\n    a[0] = source()\n    sink(a[1])\n}\n"),
	goCase("struct_passed_to_callee", true, "type T struct{ a int }\nfunc put(p *T) {\n    p.a = source()\n}\nfunc f() {\n    var v T\n    put(&v)\n    sink(v.a)\n}\n"),
	goCase("method_stores_into_its_receiver", true, "type Box struct{ v int }\nfunc (b *Box) Set(x int) {\n    b.v = x\n}\nfunc f() {\n    box := &Box{}\n    box.Set(source())\n    sink(box.v)\n}\n"),
	goCase("method_stores_a_constant", false, "type Box struct{ v int }\nfunc (b *Box) Set(x int) {\n    b.v = 0\n}\nfunc f() {\n    box := &Box{}\n    source()\n    box.Set(1)\n    sink(box.v)\n}\n"),
	goCase("method_returns_its_receiver_field", true, "type Box struct{ v int }\nfunc (b *Box) Get() int {\n    return b.v\n}\nfunc f() {\n    box := &Box{v: source()}\n    sink(box.Get())\n}\n"),
	goCase("receiver_is_argument_zero", true, "type Box struct{ v int }\nfunc (b Box) Get() int {\n    return b.v\n}\nfunc f() {\n    var box Box\n    box.v = source()\n    sink(box.Get())\n}\n"),
	goCase("method_chain", true, "type Box struct{ v int }\nfunc (b *Box) With(x int) *Box {\n    b.v = x\n    return b\n}\nfunc (b *Box) Get() int {\n    return b.v\n}\nfunc f() {\n    box := &Box{}\n    sink(box.With(source()).Get())\n}\n"),
	goCase("method_of_the_declared_type_only", false, "type A struct{}\ntype B struct{}\nfunc (a *A) Get(x int) int {\n    return x\n}\nfunc (b *B) Get(x int) int {\n    return 0\n}\nfunc f() {\n    b := &B{}\n    sink(b.Get(source()))\n}\n"),
	goCase("method_of_the_declared_type_other", true, "type A struct{}\ntype B struct{}\nfunc (a *A) Get(x int) int {\n    return x\n}\nfunc (b *B) Get(x int) int {\n    return 0\n}\nfunc f() {\n    a := &A{}\n    sink(a.Get(source()))\n}\n"),
	// Joern expands an output argument only while no call context is open, so a store
	// made by a callee of the callee is not followed (as in the C and Python tables).
	goCase("nested_store_through_a_callee_is_not_followed_as_in_joern", false, "type Box struct{ v int }\nfunc (b *Box) Set(x int) {\n    b.v = x\n}\nfunc (b *Box) Fill() {\n    b.Set(source())\n}\nfunc f() {\n    box := &Box{}\n    box.Fill()\n    sink(box.v)\n}\n"),
	goCase("interface_call", true, "type Doer interface {\n    Do(x int) int\n}\ntype Id struct{}\nfunc (i Id) Do(x int) int {\n    return x\n}\nfunc f(d Doer) {\n    sink(d.Do(source()))\n}\n"),
	goCase("interface_call_every_implementation", true, "type Doer interface {\n    Do(x int) int\n}\ntype Zero struct{}\nfunc (z Zero) Do(x int) int {\n    return 0\n}\ntype Id struct{}\nfunc (i Id) Do(x int) int {\n    return x\n}\nfunc f(d Doer) {\n    sink(d.Do(source()))\n}\n"),
	goCase("closure_reads_a_captured_variable", true, "func f() {\n    x := source()\n    g := func() {\n        sink(x)\n    }\n    g()\n}\n"),
	goCase("closure_writes_a_captured_variable", true, "func f() {\n    x := 0\n    g := func() {\n        x = source()\n    }\n    g()\n    sink(x)\n}\n"),
	goCase("closure_parameter", true, "func f() {\n    g := func(a int) int {\n        return a\n    }\n    sink(g(source()))\n}\n"),
	goCase("closure_result_ignores_a_constant", false, "func f() {\n    g := func(a int) int {\n        return 0\n    }\n    sink(g(source()))\n}\n"),
	goCase("immediately_called_function_literal", true, "func f() {\n    sink(func(a int) int {\n        return a\n    }(source()))\n}\n"),
	goCase("function_passed_as_a_value", true, "func apply(fn func(int) int, v int) int {\n    return fn(v)\n}\nfunc id(a int) int {\n    return a\n}\nfunc f() {\n    sink(apply(id, source()))\n}\n"),
	goCase("literal_passed_as_a_value", true, "func apply(fn func(int) int, v int) int {\n    return fn(v)\n}\nfunc f() {\n    sink(apply(func(a int) int {\n        return a\n    }, source()))\n}\n"),
	goCase("function_stored_in_a_field", true, "type H struct{ run func(int) int }\nfunc id(a int) int {\n    return a\n}\nfunc f() {\n    h := H{run: id}\n    sink(h.run(source()))\n}\n"),
	goCase("global_variable_written_in_another_function", true, "var g int\nfunc set() {\n    g = source()\n}\nfunc f() {\n    set()\n    sink(g)\n}\n"),
	goCase("global_variable_not_written", false, "var g int\nfunc set() {\n    g = 0\n}\nfunc f() {\n    source()\n    set()\n    sink(g)\n}\n"),
	goCase("global_initializer", true, "var g = source()\nfunc f() {\n    sink(g)\n}\n"),
	goCase("global_field", true, "type T struct{ a int }\nvar g T\nfunc set() {\n    g.a = source()\n}\nfunc f() {\n    set()\n    sink(g.a)\n}\n"),
	goCase("local_hides_the_global", false, "var g int\nfunc set() {\n    g = source()\n}\nfunc f() {\n    g := 0\n    set()\n    sink(g)\n}\n"),
	goCase("unresolved_call_is_assumed_to_store", true, "func f() {\n    var buf []byte\n    p := source()\n    copy(buf, p)\n    sink(buf)\n}\n"),
	goCase("unresolved_call_result", true, "func f() {\n    sink(len(source()))\n}\n"),
	goCase("package_qualified_call_result", true, "import \"strings\"\nfunc f() {\n    sink(strings.ToUpper(source()))\n}\n"),
	goCase("append_defines_the_slice", true, "func f() {\n    var s []int\n    s = append(s, source())\n    sink(s)\n}\n"),
	goCase("channel_send_and_receive", true, "func f() {\n    ch := make(chan int, 1)\n    ch <- source()\n    sink(<-ch)\n}\n"),
	goCase("channel_receive_of_a_constant", false, "func f() {\n    ch := make(chan int, 1)\n    source()\n    ch <- 1\n    sink(<-ch)\n}\n"),
	goCase("deferred_call", true, "func f() {\n    x := source()\n    defer sink(x)\n}\n"),
	goCase("deferred_call_evaluates_arguments_at_the_defer", false, "func f() {\n    x := 0\n    defer sink(x)\n    x = source()\n}\n"),
	goCase("deferred_closure", true, "func f() {\n    x := source()\n    defer func() {\n        sink(x)\n    }()\n}\n"),
	goCase("go_statement", true, "func work(a int) {\n    sink(a)\n}\nfunc f() {\n    go work(source())\n}\n"),
	goCase("go_closure", true, "func f() {\n    x := source()\n    go func() {\n        sink(x)\n    }()\n}\n"),
	goCase("type_assertion_keeps_the_value", true, "func f() {\n    var v interface{} = source()\n    n := v.(int)\n    sink(n)\n}\n"),
}

// goCases is every Go program of the tables above; exportedCases adds them to the
// programs that evaluation/compare runs through Joern's gosrc2cpg as well.
var goCases = func() []flowCase {
	var all []flowCase
	for _, group := range [][]flowCase{goControlCases, goMultiCases, goCallCases} {
		all = append(all, group...)
	}
	return all
}()

func TestGoFlowCases(tester *testing.T) {
	for _, test := range goCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeGo(tester, []goSource{{"sample.go", test.code}}, goOptions{})
			paths := goFlowPaths(tester, store, "source", test.sinkLine)
			if (paths > 0) != test.want {
				tester.Fatalf("paths=%d want %v", paths, test.want)
			}
		})
	}
}

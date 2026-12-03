//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/javascript"
	"goern/passes"
)

// jsControlCases and jsCallCases are small JavaScript programs, each the text of one file. The
// question is the one of the other tables: does the value of source() reach the first argument of
// the sink call on sinkLine? source and sink are not defined, so they are unresolved calls.
// evaluation/compare runs the same programs through Joern (language JSSRC).
var jsControlCases = []flowCase{
	{"assignment", "function f() {\n    var x = source();\n    sink(x);\n}\n", 3, true},
	{"constant_is_not_tainted", "function f() {\n    var x = 0;\n    source();\n    sink(x);\n}\n", 4, false},
	{"overwritten", "function f() {\n    var x = source();\n    x = 0;\n    sink(x);\n}\n", 4, false},
	{"let_and_const", "function f() {\n    const x = source();\n    let y = x;\n    sink(y);\n}\n", 4, true},
	{"if_branch", "function f(c) {\n    var x = 0;\n    if (c) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"both_branches_overwrite", "function f(c) {\n    var x = source();\n    if (c) { x = 0; } else { x = 1; }\n    sink(x);\n}\n", 4, false},
	{"else_if_chain", "function f(c, d) {\n    var x = 0;\n    if (c) { x = 1; } else if (d) { x = source(); } else { x = 2; }\n    sink(x);\n}\n", 4, true},
	{"if_without_braces", "function f(c) {\n    var x = 0;\n    if (c) x = source();\n    sink(x);\n}\n", 4, true},
	{"while_may_not_run", "function f(c) {\n    var x = source();\n    while (c) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"while_sets_the_value", "function f(c) {\n    var x = 0;\n    while (c) { x = source(); }\n    sink(x);\n}\n", 4, true},
	{"for_loop_body", "function f(n) {\n    var x = 0;\n    for (var i = 0; i < n; i++) {\n        x = source();\n    }\n    sink(x);\n}\n", 6, true},
	{"for_may_not_run", "function f(n) {\n    var x = source();\n    for (var i = 0; i < n; i++) { x = 0; }\n    sink(x);\n}\n", 4, true},
	{"for_initializer_runs_first", "function f(n) {\n    var x = source();\n    for (x = 0; n > 0; n--) { }\n    sink(x);\n}\n", 4, false},
	{"for_without_condition", "function f() {\n    var x = 0;\n    for (;;) {\n        x = source();\n        break;\n    }\n    sink(x);\n}\n", 7, true},
	{"for_update_runs_after_the_body", "function f(n) {\n    var x = 0;\n    for (var i = 0; i < n; x = source()) {\n        sink(x);\n        i++;\n    }\n}\n", 4, true},
	{"for_update_does_not_run_before_the_body", "function f(n) {\n    var x = 0;\n    for (var i = 0; i < 1; x = source()) {\n        sink(x);\n        break;\n    }\n}\n", 4, false},
	{"do_runs_at_least_once", "function f(c) {\n    var x = source();\n    do { x = 0; } while (c);\n    sink(x);\n}\n", 4, false},
	{"do_value_in_condition", "function f(c) {\n    var x = 0;\n    do { x = source(); } while (c);\n    sink(x);\n}\n", 4, true},
	{"break_leaves_the_loop", "function f(c) {\n    var x = 0;\n    while (c) {\n        x = source();\n        break;\n    }\n    sink(x);\n}\n", 7, true},
	{"code_after_break_is_dead", "function f(c) {\n    var x = 0;\n    while (c) {\n        x = source();\n        break;\n        x = 0;\n    }\n    sink(x);\n}\n", 8, true},
	{"continue_goes_on", "function f(n) {\n    var x = 0;\n    for (var i = 0; i < n; i++) {\n        if (i > 1) continue;\n        x = source();\n    }\n    sink(x);\n}\n", 7, true},
	// Joern's CFG does not leave the outer loop at a labeled break, so it reports no flow here.
	{"labeled_break_leaves_both_loops", "function f(c) {\n    var x = source();\n    outer: do {\n        for (;;) { break outer; }\n        x = 0;\n    } while (c);\n    sink(x);\n}\n", 7, true},
	{"unlabeled_break_leaves_one_loop", "function f(c) {\n    var x = source();\n    do {\n        for (;;) { break; }\n        x = 0;\n    } while (c);\n    sink(x);\n}\n", 7, false},
	{"labeled_continue_skips_the_rest", "function f(n) {\n    var x = 0;\n    outer: for (var i = 0; i < n; i++) {\n        for (;;) { continue outer; }\n        x = source();\n    }\n    sink(x);\n}\n", 7, true},
	{"switch_case", "function f(n) {\n    var x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    default:\n        x = 0;\n    }\n    sink(x);\n}\n", 10, true},
	{"switch_all_cases_overwrite", "function f(n) {\n    var x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    default:\n        x = 1;\n    }\n    sink(x);\n}\n", 10, false},
	{"switch_without_default_may_skip", "function f(n) {\n    var x = source();\n    switch (n) {\n    case 1:\n        x = 0;\n        break;\n    }\n    sink(x);\n}\n", 8, true},
	{"switch_fallthrough", "function f(n) {\n    var x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n    case 2:\n        sink(x);\n    }\n}\n", 7, true},
	{"switch_break_stops_fallthrough", "function f(n) {\n    var x = 0;\n    switch (n) {\n    case 1:\n        x = source();\n        break;\n    case 2:\n        sink(x);\n    }\n}\n", 8, false},
	{"early_return_leaves", "function f(c) {\n    var x = source();\n    if (c) return 0;\n    sink(x);\n    return 1;\n}\n", 4, true},
	{"increment_reads_and_defines", "function f() {\n    var x = source();\n    x++;\n    sink(x);\n}\n", 4, true},
	{"compound_assignment", "function f() {\n    var x = 0;\n    x += source();\n    sink(x);\n}\n", 4, true},
	{"ternary_takes_the_branches", "function f(c) {\n    var x = c ? source() : 0;\n    sink(x);\n}\n", 3, true},
	{"template_string", "function f() {\n    var s = `a${source()}`;\n    sink(s);\n}\n", 3, true},
	{"string_concatenation", "function f() {\n    var s = \"a\" + source();\n    sink(s);\n}\n", 3, true},
	{"array_element", "function f() {\n    var a = [];\n    a[0] = source();\n    sink(a[0]);\n}\n", 4, true},
	{"array_literal_element", "function f() {\n    var a = [source(), 1];\n    sink(a);\n}\n", 3, true},
	{"object_property", "function f() {\n    var o = {};\n    o.x = source();\n    sink(o.x);\n}\n", 4, true},
	{"other_object_property", "function f() {\n    var o = {};\n    o.x = source();\n    sink(o.y);\n}\n", 4, false},
	{"object_literal_property", "function f() {\n    var o = {x: source(), y: 1};\n    sink(o.x);\n}\n", 3, true},
	{"destructured_property", "function f() {\n    var o = {x: source()};\n    var {x} = o;\n    sink(x);\n}\n", 4, true},
	{"spread_element", "function f() {\n    var a = [source()];\n    var b = [...a];\n    sink(b);\n}\n", 4, true},
	// exceptions
	// Joern has no edge from a statement of the try body to the catch, so it reports no flow here.
	{"try_catch", "function f() {\n    var x = 0;\n    try { x = source(); throw new Error(); } catch (e) { sink(x); }\n}\n", 3, true},
	{"try_normal_path", "function f() {\n    var x = 0;\n    try { x = source(); } catch (e) { x = 1; }\n    sink(x);\n}\n", 4, true},
	{"try_finally", "function f() {\n    var x = 0;\n    try { x = source(); } finally { sink(x); }\n}\n", 3, true},
	// loops over collections
	{"for_of_value_before_the_loop", "function f(items) {\n    var x = source();\n    for (var item of items) { sink(x); }\n}\n", 3, true},
	{"for_of_element", "function f() {\n    var items = source();\n    for (var item of items) { sink(item); }\n}\n", 3, true},
	{"for_of_unrelated_collection", "function f() {\n    var items = [];\n    source();\n    for (var item of items) { sink(item); }\n}\n", 4, false},
	{"for_in_key", "function f() {\n    var o = source();\n    for (var key in o) { sink(key); }\n}\n", 3, true},
}

var jsCallCases = []flowCase{
	{"function_return_value", "function id(a) {\n    return a;\n}\nfunction f() {\n    sink(id(source()));\n}\n", 5, true},
	{"function_return_ignores_the_argument", "function id(a) {\n    return 0;\n}\nfunction f() {\n    sink(id(source()));\n}\n", 5, false},
	{"function_declared_after_the_call", "function f() {\n    sink(id(source()));\n}\nfunction id(a) {\n    return a;\n}\n", 2, true},
	{"function_expression", "var id = function (a) {\n    return a;\n};\nfunction f() {\n    sink(id(source()));\n}\n", 5, true},
	{"arrow_function", "const id = (a) => {\n    return a;\n};\nfunction f() {\n    sink(id(source()));\n}\n", 5, true},
	{"arrow_function_expression_body", "const id = (a) => a;\nfunction f() {\n    sink(id(source()));\n}\n", 3, true},
	{"argument_reaches_the_sink_in_the_callee", "function show(a) {\n    sink(a);\n}\nfunction f() {\n    show(source());\n}\n", 2, true},
	{"constant_argument_does_not", "function show(a) {\n    sink(a);\n}\nfunction f() {\n    source();\n    show(0);\n}\n", 2, false},
	{"second_parameter", "function pick(a, b) {\n    return b;\n}\nfunction f() {\n    sink(pick(1, source()));\n}\n", 5, true},
	{"first_parameter_is_not_the_second", "function pick(a, b) {\n    return a;\n}\nfunction f() {\n    sink(pick(1, source()));\n}\n", 5, false},
	{"recursion", "function rec(a, n) {\n    if (n == 0) return a;\n    return rec(a, n - 1);\n}\nfunction f() {\n    sink(rec(source(), 3));\n}\n", 6, true},
	{"nested_calls", "function id(a) {\n    return a;\n}\nfunction twice(a) {\n    return id(id(a));\n}\nfunction f() {\n    sink(twice(source()));\n}\n", 8, true},
	{"method_call", "class Box {\n    get(a) {\n        return a;\n    }\n}\nfunction f(b) {\n    sink(b.get(source()));\n}\n", 7, true},
	{"method_ignores_the_argument", "class Box {\n    get(a) {\n        return 0;\n    }\n}\nfunction f(b) {\n    sink(b.get(source()));\n}\n", 7, false},
	{"object_literal_method", "var util = {\n    id: function (a) {\n        return a;\n    }\n};\nfunction f() {\n    sink(util.id(source()));\n}\n", 7, true},
	{"constructor_stores_a_field", "class Box {\n    constructor(v) {\n        this.v = v;\n    }\n    get() {\n        return this.v;\n    }\n}\nfunction f() {\n    var b = new Box(source());\n    sink(b.get());\n}\n", 11, true},
	{"setter_and_getter", "class Box {\n    set(v) {\n        this.v = v;\n    }\n    get() {\n        return this.v;\n    }\n}\nfunction f() {\n    var b = new Box();\n    b.set(source());\n    sink(b.get());\n}\n", 12, true},
	{"function_constructor", "function Box(v) {\n    this.v = v;\n}\nfunction f() {\n    var b = new Box(source());\n    sink(b.v);\n}\n", 6, true},
	{"closure_reads_a_captured_variable", "function f() {\n    var x = source();\n    var show = function () {\n        sink(x);\n    };\n    show();\n}\n", 4, true},
	// Neither tool follows a function value through a return or an argument (Joern reports no flow either).
	{"closure_returns_a_captured_variable", "function make(x) {\n    return function () {\n        return x;\n    };\n}\nfunction f() {\n    var get = make(source());\n    sink(get());\n}\n", 8, false},
	{"callback_argument", "function each(fn, v) {\n    fn(v);\n}\nfunction f() {\n    each(function (a) {\n        sink(a);\n    }, source());\n}\n", 6, false},
	// Joern does not share a module variable between the functions that use it; Goern does, as for C and Python.
	{"module_variable", "var shared = 0;\nfunction put() {\n    shared = source();\n}\nfunction get() {\n    sink(shared);\n}\n", 6, true},
	{"parameter_is_a_fresh_variable", "function g(x) {\n    x = 0;\n    sink(x);\n}\nfunction f() {\n    g(source());\n}\n", 3, false},
	{"unresolved_call_passes_its_arguments", "function f() {\n    var x = lib.run(source());\n    sink(x);\n}\n", 3, true},
	{"require_is_unresolved", "function f() {\n    var m = require('m');\n    sink(m.run(source()));\n}\n", 3, true},
}

var jsCases = append(append([]flowCase(nil), jsControlCases...), jsCallCases...)

func analyzeJS(tester testing.TB, files []sourceFile) (*graph.Graph, passes.Report) {
	tester.Helper()
	return analyzeJSWith(tester, files, passes.Options{})
}

func analyzeJSWith(tester testing.TB, files []sourceFile, options passes.Options) (*graph.Graph, passes.Report) {
	tester.Helper()
	root := tester.TempDir()
	for _, file := range files {
		target := filepath.Join(root, file.name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(file.code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := javascript.Parse(context.Background(), root, frontend.Options{Workers: 2})
	if err != nil {
		tester.Fatal(err)
	}
	store, report, err := passes.Run(context.Background(), base, options)
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store, report
}

func TestJavaScriptDataFlow(tester *testing.T) {
	for _, test := range jsCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeJS(tester, []sourceFile{{"case.js", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want flow=%v", len(result.Paths), test.want)
			}
		})
	}
}

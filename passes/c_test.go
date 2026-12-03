//go:build cgo

package passes_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/c"
	"goern/passes"
	"goern/semantics"
)

func analyzeC(tester testing.TB, files []sourceFile) (*graph.Graph, passes.Report) {
	tester.Helper()
	return analyzeCWith(tester, files, passes.Options{})
}

func analyzeCWith(tester testing.TB, files []sourceFile, options passes.Options) (*graph.Graph, passes.Report) {
	tester.Helper()
	root := tester.TempDir()
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(root, file.name), []byte(file.code), 0600); err != nil {
			tester.Fatal(err)
		}
	}
	base, _, err := c.Parse(context.Background(), root, c.Options{Options: frontend.Options{Workers: 2}})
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

func TestCDataFlowThroughControlStructures(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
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
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, []sourceFile{{"sample.c", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

func TestCCallsPointersAndMembers(tester *testing.T) {
	for _, test := range cCallCases {
		if test.name == "call_across_files" {
			continue
		}
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, []sourceFile{{"sample.c", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
	tester.Run("call_across_files", func(tester *testing.T) {
		store, report := analyzeC(tester, []sourceFile{
			{"a.c", "int id(int a) {\n    return a;\n}\n"},
			{"b.c", "void f(void) {\n    sink(id(source()));\n}\n"},
		})
		result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 2))
		if len(result.Paths) == 0 || report.ResolvedCalls != 1 {
			tester.Fatalf("paths=%d resolved=%d", len(result.Paths), report.ResolvedCalls)
		}
	})
}

func TestCDoesNotUsePythonDefaults(tester *testing.T) {
	// "append" is a list mutator in Python; in C it is an ordinary unresolved name.
	store, report := analyzeC(tester, []sourceFile{{"sample.c", "void f(void) {\n    int x = 0;\n    append(&x, source());\n    sink(x);\n}\n"}})
	if report.Language != "NEWC" || report.DefaultSemanticsDigest != semantics.JoernC().Digest() {
		tester.Fatalf("%q %q", report.Language, report.DefaultSemanticsDigest)
	}
	// Not a built-in mutator summary: the call is an unresolved call whose
	// arguments are assumed to flow into &x, and says so.
	result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 4))
	if len(result.Paths) != 1 || len(result.Paths[0].ArgumentFlows) == 0 {
		tester.Fatalf("paths=%d", len(result.Paths))
	}
}

// FuzzAnalyzeC runs the C frontend and every semantic pass on arbitrary text:
// unparsable regions, odd declarators and unusual control flow must neither panic
// nor hang the passes.
func FuzzAnalyzeC(f *testing.F) {
	for _, seed := range []string{
		"int f(int x) { int *p = &x; *p = x; return p[0]; }\n",
		"struct s { int a; } g; void h(void) { g.a = 1; }\nint k(void) { return g.a; }\n",
		"void (*fp)(int); void t(int a) { fp = t; fp(a); (*fp)(a); }\n",
		"void f(int n) { for (int i = 0; i < n; i++) { if (i) continue; else break; } do { n--; } while (n); }\n",
		"int f(int c) { switch (c) { case 1: case 2: return 1; default: goto end; } end: return 0; }\n",
		"#define M(x) x ## x\nint M(a) = 1; int f(void) { return M(a); }\n", "x y ( { [ ;\n", "int f(void) { return f(f(f(1))); }\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 8192 {
			t.Skip()
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.c"), []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		base, _, err := c.Parse(context.Background(), root, c.Options{Options: frontend.Options{Workers: 1}})
		if err != nil {
			return
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			base.Close()
			return
		}
		store.Close()
	})
}

// Joern's default semantics include summaries of common C library calls
// (DefaultSemantics.cFlows). Only the listed flows are propagated, so Joern's
// strncpy carries neither the source into the destination nor anything else.
func TestCLibraryFlowsFollowJoernsDefaultSemantics(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		options    passes.Options
		want       bool
	}{
		{"atoi_returns_its_argument", "void f(char *s) {\n    char *t = source();\n    int n = atoi(t);\n    sink(n);\n}\n", 4, passes.Options{}, true},
		{"strlen_returns_its_argument", "void f(void) {\n    char *t = source();\n    int n = strlen(t);\n    sink(n);\n}\n", 4, passes.Options{}, true},
		{"strncpy_has_no_source_to_destination_flow", "void f(void) {\n    char buf[8];\n    char *t = source();\n    strncpy(buf, t, 8);\n    sink(buf);\n}\n", 5, passes.Options{}, false},
		{"without_defaults_the_call_is_assumed_to_flow", "void f(void) {\n    char buf[8];\n    char *t = source();\n    strncpy(buf, t, 8);\n    sink(buf);\n}\n", 5, passes.Options{NoDefaultSemantics: true}, true},
		{"free_keeps_its_argument", "void f(void) {\n    char *t = source();\n    free(t);\n    sink(t);\n}\n", 4, passes.Options{}, true},
		{"an_unlisted_call_is_still_assumed", "void f(void) {\n    char buf[8];\n    char *t = source();\n    memcpy(buf, t, 8);\n    sink(buf);\n}\n", 5, passes.Options{}, true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, report := analyzeCWith(tester, []sourceFile{{"sample.c", test.code}}, test.options)
			if test.options.NoDefaultSemantics && report.DefaultSemanticsDigest != "none" {
				tester.Fatalf("digest %q", report.DefaultSemanticsDigest)
			}
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

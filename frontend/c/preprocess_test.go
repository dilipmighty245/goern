//go:build cgo

package c

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func writeTree(tester testing.TB, files map[string]string) string {
	tester.Helper()
	root := tester.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			tester.Fatal(err)
		}
	}
	return root
}

func parseTree(tester testing.TB, root string, options Options) (*graph.Graph, Report) {
	tester.Helper()
	store, report, err := Parse(context.Background(), root, options)
	if err != nil {
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	return store, report
}

func TestMacrosAreExpandedBeforeLowering(tester *testing.T) {
	root := writeTree(tester, map[string]string{"a.c": "#define RUN(cmd) system(cmd)\n#define NAME getenv(\"X\")\n\nvoid f(void) {\n    char *v = NAME;\n    RUN(v);\n}\n"})
	store, report := parseTree(tester, root, Options{})
	if len(named(store, schema.Call, "system")) != 1 || len(named(store, schema.Call, "getenv")) != 1 || len(named(store, schema.Call, "RUN")) != 0 {
		tester.Fatal("macros were not expanded into calls")
	}
	// The expansion is on the line of the invocation.
	if got := store.Uint(named(store, schema.Call, "system")[0], schema.LineNumber); got != 6 {
		tester.Fatalf("system call on line %d, want 6", got)
	}
	if report.Preprocess == nil || report.Preprocess.MacroExpansions != 2 || report.Conditionals != "keep-inactive" {
		tester.Fatalf("report: %+v", report)
	}
	raw, _ := parseTree(tester, root, Options{NoPreprocessor: true})
	if len(named(raw, schema.Call, "RUN")) != 1 || len(named(raw, schema.Call, "system")) != 0 {
		tester.Fatal("--no-preprocessor must parse the text as written")
	}
}

func TestConditionalsKeepOrEvaluateByPolicy(tester *testing.T) {
	root := writeTree(tester, map[string]string{"a.c": "#ifdef FAST\nint speed(void) { return 2; }\n#else\nint speed(void) { return 1; }\nint slow(void) { return 0; }\n#endif\n"})
	store, report := parseTree(tester, root, Options{})
	if len(named(store, schema.Method, "speed")) != 2 || len(named(store, schema.Method, "slow")) != 1 || report.Conditionals != "keep-inactive" {
		tester.Fatalf("without defines both branches are parsed, like c2cpg: %d speed, report %q", len(named(store, schema.Method, "speed")), report.Conditionals)
	}
	store, report = parseTree(tester, root, Options{Defines: []string{"FAST"}})
	if len(named(store, schema.Method, "speed")) != 1 || len(named(store, schema.Method, "slow")) != 0 || report.Conditionals != "evaluate" {
		tester.Fatalf("with -DFAST only that branch: %d speed %d slow", len(named(store, schema.Method, "speed")), len(named(store, schema.Method, "slow")))
	}
	if store.Uint(named(store, schema.Method, "speed")[0], schema.LineNumber) != 2 {
		tester.Fatal("line numbers must be those of the original file")
	}
}

func TestHeadersSupplyMacros(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"src/a.c":         "#include <api.h>\n#include \"missing.h\"\nvoid f(void) { API_RUN(1); }\n",
		"include/api.h":   "#define API_RUN(x) real_run(x)\n",
		"include/other.h": "int unused;\n",
	})
	store, report := parseTree(tester, root, Options{IncludeDirs: []string{"include"}, Options: optionsOf(1)})
	if len(named(store, schema.Call, "real_run")) != 1 {
		tester.Fatal("a macro of an included header was not applied")
	}
	if len(report.UnresolvedIncludes) != 1 || report.UnresolvedIncludes[0] != "missing.h" {
		tester.Fatalf("unresolved includes: %v", report.UnresolvedIncludes)
	}
	// Without -I the header is still found by name inside the project.
	store, _ = parseTree(tester, root, Options{})
	if len(named(store, schema.Call, "real_run")) != 1 {
		tester.Fatal("a project header was not found by name")
	}
}

func TestCompilationDatabaseFlagsApplyPerFile(tester *testing.T) {
	root := writeTree(tester, map[string]string{
		"a.c": "#ifdef MODE_A\nint chosen_a(void) { return 1; }\n#else\nint not_a(void) { return 0; }\n#endif\n",
		"b.c": "#ifdef MODE_A\nint chosen_b(void) { return 1; }\n#else\nint not_b(void) { return 0; }\n#endif\n",
	})
	database := filepath.Join(root, "compile_commands.json")
	content := `[{"directory": "` + root + `", "file": "a.c", "command": "cc -DMODE_A -c a.c"}, {"directory": "` + root + `", "file": "b.c", "command": "cc -c b.c"}]`
	if err := os.WriteFile(database, []byte(content), 0o600); err != nil {
		tester.Fatal(err)
	}
	store, report := parseTree(tester, root, Options{CompilationDatabase: database})
	if len(named(store, schema.Method, "chosen_a")) != 1 || len(named(store, schema.Method, "not_a")) != 0 ||
		len(named(store, schema.Method, "not_b")) != 1 || len(named(store, schema.Method, "chosen_b")) != 0 {
		tester.Fatal("per-file flags were not applied")
	}
	if report.Conditionals != "evaluate" || report.CompilationDatabaseFiles != 2 {
		tester.Fatalf("report: %+v", report)
	}
	if _, _, err := Parse(context.Background(), root, Options{CompilationDatabase: filepath.Join(root, "none.json")}); err == nil {
		tester.Fatal("a missing compilation database was accepted")
	}
}

func TestMacroBombFallsBackToTheRawText(tester *testing.T) {
	bomb := "#define A0 x\n"
	for i := 1; i < 30; i++ {
		bomb += "#define A" + itoa(i) + " A" + itoa(i-1) + " A" + itoa(i-1) + "\n"
	}
	root := writeTree(tester, map[string]string{"a.c": bomb + "int y = A29;\nint kept(void) { return 0; }\n"})
	store, report := parseTree(tester, root, Options{})
	if len(named(store, schema.Method, "kept")) != 1 || len(report.PreprocessFailures) != 1 || report.Preprocess.LimitFailures != 1 {
		tester.Fatalf("a limit failure must keep the file: %+v", report)
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + string(rune('0'+i%10))
}

func TestPreprocessedParseIsDeterministic(tester *testing.T) {
	files := map[string]string{}
	for i := 0; i < 20; i++ {
		files["f"+itoa(i)+".c"] = "#include \"shared.h\"\nint f" + itoa(i) + "(int a) { return SQUARE(a) + " + itoa(i) + "; }\n"
	}
	files["shared.h"] = "#define SQUARE(x) ((x) * (x))\n"
	root := writeTree(tester, files)
	first, _ := parseTree(tester, root, Options{Options: optionsOf(1)})
	second, _ := parseTree(tester, root, Options{Options: optionsOf(8)})
	if first.NodeCount() != second.NodeCount() || first.Stats().Edges != second.Stats().Edges {
		tester.Fatalf("worker count changed the graph: %d/%d nodes", first.NodeCount(), second.NodeCount())
	}
}

// FuzzParse feeds arbitrary text through the preprocessor, the C grammar and the
// lowering. Any input may fail to parse, but none may panic or hang.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"int f(void) { return 0; }\n", "#define A(x) x\nint g(int a) { return A(a); }\n", "struct s { int a; } v = { .a = 1 };\n",
		"void f(void) { for (;;) { switch (1) { case 1: goto out; } } out: ; }\n", "int (*fp)(int) = 0; int h(void) { return fp(1); }\n",
		"#if 0\nint x(\n#endif\n", "int a[] = { 1, 2, 3 };\nint f(void) { return a[1]; }\n", "x y z;;; {{{ ((\n", "\"unterminated\n",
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
		store, _, err := Parse(context.Background(), root, Options{})
		if err == nil {
			store.Close()
		}
	})
}

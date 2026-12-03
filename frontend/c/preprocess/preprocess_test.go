package preprocess

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func process(tester testing.TB, config Config, source string) Result {
	tester.Helper()
	result, err := New(config).Process(context.Background(), filepath.Join(config.Root, "main.c"), "main.c", []byte(source), nil)
	if err != nil {
		tester.Fatal(err)
	}
	return result
}

func text(tester testing.TB, source string) string {
	tester.Helper()
	return string(process(tester, Config{}, source).Text)
}

// words compares output ignoring runs of blanks, which expansion may change.
func words(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestMacroExpansion(tester *testing.T) {
	for _, test := range []struct{ name, source, want string }{
		{"object_like", "#define N 4\nint a[N];\n", "int a[4];"},
		{"function_like", "#define MAX(a, b) ((a) > (b) ? (a) : (b))\nint x = MAX(1, 2);\n", "int x = ((1) > (2) ? (1) : (2));"},
		{"nested_arguments", "#define ADD(a, b) a + b\nint x = ADD(ADD(1, 2), 3);\n", "int x = 1 + 2 + 3;"},
		{"commas_inside_parentheses", "#define F(x) x\nint y = F(g(1, 2));\n", "int y = g(1, 2);"},
		{"empty_argument", "#define F(x) [x]\nint y = F();\n", "int y = [];"},
		{"zero_parameters", "#define F() 7\nint y = F();\n", "int y = 7;"},
		{"name_without_call_is_not_expanded", "#define F(x) x\nint (*p)() = F;\n", "int (*p)() = F;"},
		{"self_reference_stops", "#define foo foo + 1\nint x = foo;\n", "int x = foo + 1;"},
		{"mutual_recursion_stops", "#define a b\n#define b a\nint x = a;\n", "int x = a;"},
		{"argument_is_expanded_first", "#define N 3\n#define F(x) x*x\nint y = F(N);\n", "int y = 3*3;"},
		{"function_macro_producing_a_call", "#define CALL f\n#define f(x) x\nint y = CALL(5);\n", "int y = 5;"},
		{"stringify", "#define S(x) #x\nchar *s = S(a  +   b);\n", `char *s = "a + b";`},
		{"stringify_escapes_quotes", "#define S(x) #x\nchar *s = S(\"q\\n\");\n", `char *s = "\"q\\n\"";`},
		{"paste", "#define CAT(a, b) a##b\nint CAT(foo, bar) = 1;\n", "int foobar = 1;"},
		{"paste_makes_a_macro_name", "#define AB 9\n#define CAT(a, b) a##b\nint x = CAT(A, B);\n", "int x = 9;"},
		{"variadic", "#define LOG(fmt, ...) printf(fmt, __VA_ARGS__)\nLOG(\"%d %d\", 1, 2);\n", `printf("%d %d", 1, 2);`},
		{"variadic_gnu_comma_elision", "#define LOG(fmt, ...) printf(fmt, ## __VA_ARGS__)\nLOG(\"x\");\n", `printf("x");`},
		{"named_variadic", "#define LOG(fmt, args...) printf(fmt, args)\nLOG(\"%d\", 5);\n", `printf("%d", 5);`},
		{"undef", "#define N 1\n#undef N\nint x = N;\n", "int x = N;"},
		{"redefinition", "#define N 1\n#define N 2\nint x = N;\n", "int x = 2;"},
		{"macro_in_string_is_not_expanded", "#define N 4\nchar *s = \"N\";\n", `char *s = "N";`},
		{"wrong_argument_count_is_left_alone", "#define F(a, b) a\nint x = F(1);\n", "int x = F(1);"},
		{"unterminated_call_is_left_alone", "#define F(a) a\nint x = F(1;\n", "int x = F(1;"},
		{"alignas_and_thread_local_defaults", "_Alignas(8) _Thread_local int x;\n", "__thread int x;"},
		{"msvc_types", "__int64 x;\n", "long long x;"},
		{"standard_type_macros", "__SIZE_TYPE__ n;\n", "long unsigned int n;"},
		{"builtin_line_and_file", "\n\nint l = __LINE__; char *f = __FILE__;\n", `int l = 3; char *f = "main.c";`},
		{"counter", "int a = __COUNTER__, b = __COUNTER__;\n", "int a = 0, b = 1;"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			if got := words(text(tester, test.source)); got != test.want {
				tester.Fatalf("got %q want %q", got, test.want)
			}
		})
	}
}

func TestLinesAndColumnsAreKept(tester *testing.T) {
	source := "#include <x.h>\n#define N 4 /* note */\n  int a;   // trailing\n/* multi\n   line */ int b = N;\n#ifdef Q\nint c;\n#endif\nint d;\n"
	got := text(tester, source)
	if strings.Count(got, "\n") != strings.Count(source, "\n") {
		tester.Fatalf("line count changed: %q", got)
	}
	lines, original := strings.Split(got, "\n"), strings.Split(source, "\n")
	if lines[2][:7] != "  int a" || !strings.HasPrefix(strings.TrimSpace(lines[2]), "int a;") {
		tester.Fatalf("a line without a macro moved: %q", lines[2])
	}
	if strings.Index(lines[8], "int d;") != strings.Index(original[8], "int d;") {
		tester.Fatalf("column of a later line moved: %q", lines[8])
	}
	if !strings.Contains(lines[4], "int b = 4;") {
		tester.Fatalf("expansion on its original line: %q", lines[4])
	}
	if strings.TrimSpace(lines[3]) != "" {
		tester.Fatalf("comment not blanked: %q", lines[3])
	}
}

func TestMultiLineInvocationKeepsLaterLines(tester *testing.T) {
	source := "#define F(a, b) a + b\nint x = F(1,\n         2); int y;\nint z;\n"
	got := text(tester, source)
	lines := strings.Split(got, "\n")
	original := strings.Split(source, "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[1], "int x = 1 + 2") || !strings.Contains(lines[2], "; int y;") || !strings.Contains(lines[3], "int z;") {
		tester.Fatalf("lines moved: %q", got)
	}
	// The text after the invocation keeps its column on the line where it ended.
	if strings.Index(lines[2], "int y;") != strings.Index(original[2], "int y;") {
		tester.Fatalf("column moved: %q", lines[2])
	}
}

func TestSplicesAndCommentsInDirectives(tester *testing.T) {
	source := "#define LONG(a) \\\n   (a) + \\\n   1\nint x = LONG(2);\n#define C 5 // comment with \"quote\nint y = C;\n/* #define HIDDEN 1 */\nint z = HIDDEN;\nchar *s = \"// not a comment\";\n"
	got := text(tester, source)
	if strings.Count(got, "\n") != strings.Count(source, "\n") {
		tester.Fatalf("line count: %q", got)
	}
	for _, want := range []string{"int x = (2) + 1;", "int y = 5;", "int z = HIDDEN;", `char *s = "// not a comment";`} {
		if !strings.Contains(words(got), want) {
			tester.Fatalf("missing %q in %q", want, words(got))
		}
	}
}

func TestConditionals(tester *testing.T) {
	for _, test := range []struct {
		name, source string
		defines      []Define
		want         []string
		absent       []string
	}{
		{"ifdef", "#define A\n#ifdef A\nint a;\n#else\nint b;\n#endif\n", nil, []string{"int a;"}, []string{"int b;"}},
		{"ifndef", "#ifndef A\nint a;\n#endif\n", nil, []string{"int a;"}, nil},
		{"if_defined_forms", "#define A\n#if defined(A) && defined B || !defined(C)\nint a;\n#endif\n", nil, []string{"int a;"}, nil},
		{"elif_chain", "#define V 2\n#if V == 1\nint one;\n#elif V == 2\nint two;\n#elif V == 2\nint again;\n#else\nint other;\n#endif\n", nil, []string{"int two;"}, []string{"int one;", "int again;", "int other;"}},
		{"arithmetic", "#if (3 + 4) * 2 == 14 && 7 % 4 == 3 && (1 << 4) == 16 && -1 < 0 && ~0 == -1\nint ok;\n#endif\n", nil, []string{"int ok;"}, nil},
		{"unknown_identifier_is_zero", "#if UNKNOWN\nint no;\n#else\nint yes;\n#endif\n", nil, []string{"int yes;"}, []string{"int no;"}},
		{"ternary_and_hex", "#if (0xFF == 255 ? 1 : 0) && 'a' == 97 && '\\n' == 10\nint ok;\n#endif\n", nil, []string{"int ok;"}, nil},
		{"short_circuit_division", "#if 0 && (1 / 0)\nint no;\n#else\nint yes;\n#endif\n", nil, []string{"int yes;"}, []string{"int no;"}},
		{"nested_inactive_not_evaluated", "#if 0\n#if 1\nint no;\n#else\nint no2;\n#endif\n#endif\n", nil, nil, []string{"int no;", "int no2;"}},
		{"inactive_define_has_no_effect", "#if 0\n#define X 1\n#endif\n#ifdef X\nint no;\n#endif\n", nil, nil, []string{"int no;"}},
		{"command_line_define", "#if LEVEL >= 2\nint high;\n#else\nint low;\n#endif\n", []Define{{"LEVEL", "3"}}, []string{"int high;"}, []string{"int low;"}},
		{"macro_in_condition", "#define ENABLED (1 + 1)\n#if ENABLED == 2\nint yes;\n#endif\n", nil, []string{"int yes;"}, nil},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			got := words(string(process(tester, Config{Defines: test.defines}, test.source).Text))
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					tester.Fatalf("missing %q in %q", want, got)
				}
			}
			for _, absent := range test.absent {
				if strings.Contains(got, absent) {
					tester.Fatalf("%q must be removed: %q", absent, got)
				}
			}
		})
	}
}

func TestInactiveCodeIsKeptOnRequest(tester *testing.T) {
	source := "#define A\n#ifdef A\nint a;\n#else\nint b = A;\n#endif\n#if 0\n#define HIDDEN 1\n#endif\nint c = HIDDEN;\n"
	kept := process(tester, Config{KeepInactive: true}, source)
	got := words(string(kept.Text))
	for _, want := range []string{"int a;", "int b = ;", "int c = HIDDEN;"} {
		if !strings.Contains(got, want) {
			tester.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(string(kept.Text), "#") || strings.Count(string(kept.Text), "\n") != strings.Count(source, "\n") {
		tester.Fatalf("directives or lines: %q", kept.Text)
	}
	removed := words(string(process(tester, Config{}, source).Text))
	if strings.Contains(removed, "int b") {
		tester.Fatalf("inactive branch kept without KeepInactive: %q", removed)
	}
}

func TestCompilerProbesAnswerNo(tester *testing.T) {
	source := "#if __has_attribute(noreturn) || __has_builtin(__builtin_expect) || __has_feature(x) || __has_extension(y) || __has_warning(\"-Wfoo\")\nint no;\n#elif __is_identifier(foo) && !defined(__has_attribute_x)\nint yes;\n#endif\n"
	result := process(tester, Config{}, source)
	if got := words(string(result.Text)); got != "int yes;" || len(result.Diagnostics) != 0 {
		tester.Fatalf("got %q, diagnostics %v", got, result.Diagnostics)
	}
}

func TestDiagnosticsForMalformedInput(tester *testing.T) {
	result := process(tester, Config{}, "#endif\n#if 1\nint a;\n#define\n#bogus\n#if (\nint no;\n#endif\n#else\n#else\n#endif\n#if 1\n")
	if len(result.Diagnostics) < 6 {
		tester.Fatalf("diagnostics: %+v", result.Diagnostics)
	}
	if !strings.Contains(string(result.Text), "int a;") {
		tester.Fatalf("text lost: %q", result.Text)
	}
}

func write(tester testing.TB, root, name, content string) string {
	tester.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tester.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tester.Fatal(err)
	}
	return path
}

func TestIncludes(tester *testing.T) {
	root := tester.TempDir()
	write(tester, root, "local.h", "#define FROM_LOCAL 11\n")
	write(tester, root, "inc/lib.h", "#ifndef LIB_H\n#define LIB_H\n#define FROM_LIB 22\n#include \"nested.h\"\n#endif\n")
	write(tester, root, "inc/nested.h", "#define FROM_NESTED 33\n")
	write(tester, root, "deep/dir/found_by_name.h", "#define FOUND 44\n")
	write(tester, root, "once.h", "#pragma once\n#define ONCE_COUNT __COUNTER__\nint declared_in_header;\n")
	write(tester, root, "cycle_a.h", "#include \"cycle_b.h\"\n#define A 1\n")
	write(tester, root, "cycle_b.h", "#include \"cycle_a.h\"\n#define B 1\n")
	source := "#include \"local.h\"\n#include <lib.h>\n#include \"found_by_name.h\"\n#include \"once.h\"\n#include \"once.h\"\n#include \"missing.h\"\n#include <sys/none.h>\n#include \"cycle_a.h\"\n" +
		"int a = FROM_LOCAL, b = FROM_LIB, c = FROM_NESTED, d = FOUND, e = ONCE_COUNT, f = A + B;\n"
	result := process(tester, Config{Root: root, IncludeDirs: []string{"inc"}}, source)
	got := words(string(result.Text))
	if !strings.Contains(got, "int a = 11, b = 22, c = 33, d = 44, e = 0, f = 1 + 1;") {
		tester.Fatalf("expansion: %q", got)
	}
	if strings.Contains(got, "declared_in_header") {
		tester.Fatalf("the text of a header must not be emitted: %q", got)
	}
	if len(result.Unresolved) != 2 || result.Unresolved[0] != "missing.h" || result.Unresolved[1] != "sys/none.h" {
		tester.Fatalf("unresolved: %v", result.Unresolved)
	}
	if len(result.Includes) != 7 {
		tester.Fatalf("includes: %v", result.Includes)
	}
}

func TestIncludeNextContinuesAfterTheDirectoryOfTheCurrentHeader(tester *testing.T) {
	root := tester.TempDir()
	write(tester, root, "first/stdint.h", "#define WHICH 1\n#include_next <stdint.h>\n")
	write(tester, root, "second/stdint.h", "#define SECOND 2\n#include_next <stdint.h>\n")
	write(tester, root, "third/stdint.h", "#define THIRD 3\n")
	config := Config{Root: root, IncludeDirs: []string{"first", "second", "third"}}
	result := process(tester, config, "#include <stdint.h>\nint a = WHICH, b = SECOND, c = THIRD;\n")
	if got := words(string(result.Text)); got != "int a = 1, b = 2, c = 3;" || len(result.Diagnostics) != 0 {
		tester.Fatalf("got %q, diagnostics %v", got, result.Diagnostics)
	}
}

func TestDefinedInsideAMacroAndFallbackDefinitions(tester *testing.T) {
	source := "#define HAS_X() (defined(X) || defined(Y))\n#define Y\n#if HAS_X()\nint yes;\n#endif\n" +
		"#ifndef __has_include\n#define __has_include(x) 0\n#endif\n#if __has_include(<nothing.h>)\nint no;\n#endif\n#if defined(__has_builtin) && !__building_module(m)\nint probe;\n#endif\n"
	result := process(tester, Config{}, source)
	if got := words(string(result.Text)); got != "int yes; int probe;" || len(result.Diagnostics) != 0 {
		tester.Fatalf("got %q, diagnostics %v", got, result.Diagnostics)
	}
}

func TestIncludeMacroOperandAndHasInclude(tester *testing.T) {
	root := tester.TempDir()
	write(tester, root, "chosen.h", "#define CHOSEN 5\n")
	source := "#define HEADER \"chosen.h\"\n#include HEADER\n#if __has_include(\"chosen.h\") && !__has_include(<nothing.h>)\nint ok = CHOSEN;\n#endif\n"
	got := words(string(process(tester, Config{Root: root}, source).Text))
	if got != "int ok = 5;" {
		tester.Fatalf("got %q", got)
	}
}

func TestCompilationFlagsApplyPerFile(tester *testing.T) {
	root := tester.TempDir()
	write(tester, root, "flags/h.h", "#define FROM_FLAG_DIR 8\n")
	pp := New(Config{Root: root})
	flags := &FileFlags{IncludeDirs: []string{"flags"}, Defines: []Define{{"MODE", "2"}}, Undefs: []string{"__GNUC__"}}
	source := "#include <h.h>\n#if MODE == 2 && !defined(__GNUC__)\nint ok = FROM_FLAG_DIR;\n#endif\n"
	result, err := pp.Process(context.Background(), filepath.Join(root, "main.c"), "main.c", []byte(source), flags)
	if err != nil || words(string(result.Text)) != "int ok = 8;" {
		tester.Fatalf("%v %q", err, result.Text)
	}
	other, err := pp.Process(context.Background(), filepath.Join(root, "main.c"), "main.c", []byte(source), nil)
	if err != nil || strings.Contains(string(other.Text), "int ok") {
		tester.Fatalf("flags leaked into another file: %v %q", err, other.Text)
	}
}

func TestLimits(tester *testing.T) {
	bomb := "#define A0 x\n"
	for i := 1; i < 28; i++ {
		bomb += "#define A" + strconv.Itoa(i) + " A" + strconv.Itoa(i-1) + " A" + strconv.Itoa(i-1) + "\n"
	}
	bomb += "int y = A27;\n"
	if _, err := New(Config{MaxExpansions: 100_000}).Process(context.Background(), "main.c", "main.c", []byte(bomb), nil); !errors.Is(err, ErrLimit) {
		tester.Fatalf("a macro bomb was not stopped: %v", err)
	}
	root := tester.TempDir()
	for i := 0; i < 20; i++ {
		write(tester, root, "h"+strconv.Itoa(i)+".h", "#include \"h"+strconv.Itoa(i+1)+".h\"\n")
	}
	if _, err := New(Config{Root: root, MaxIncludeDepth: 5}).Process(context.Background(), filepath.Join(root, "main.c"), "main.c", []byte("#include \"h0.h\"\n"), nil); !errors.Is(err, ErrLimit) {
		tester.Fatalf("deep includes were not stopped: %v", err)
	}
	if _, err := New(Config{MaxOutputBytes: 100}).Process(context.Background(), "main.c", "main.c", []byte("#define A 1111111111\nint x = A A A A A A A A A A A A A A A A;\n"), nil); !errors.Is(err, ErrLimit) {
		tester.Fatalf("output limit: %v", err)
	}
}

func TestIncludeNeverReadsNonRegularFiles(tester *testing.T) {
	root := tester.TempDir()
	if err := os.Symlink("/dev/zero", filepath.Join(root, "zero.h")); err != nil {
		tester.Skip("symlinks unavailable")
	}
	result := process(tester, Config{Root: root}, "#include \"zero.h\"\nint x;\n")
	if !strings.Contains(string(result.Text), "int x;") {
		tester.Fatalf("lost text: %q", result.Text)
	}
}

func TestCancellation(tester *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(Config{}).Process(ctx, "main.c", "main.c", []byte(strings.Repeat("int x;\n", 5000)), nil); !errors.Is(err, context.Canceled) {
		tester.Fatalf("got %v", err)
	}
}

func TestConcurrentUse(tester *testing.T) {
	root := tester.TempDir()
	write(tester, root, "h.h", "#define H 1\n")
	pp := New(Config{Root: root})
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			result, err := pp.Process(context.Background(), filepath.Join(root, "m.c"), "m.c", []byte("#include \"h.h\"\nint x = H;\n"), nil)
			if err == nil && words(string(result.Text)) != "int x = 1;" {
				err = errors.New(string(result.Text))
			}
			done <- err
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			tester.Fatal(err)
		}
	}
}

func FuzzProcess(f *testing.F) {
	for _, seed := range []string{
		"#define F(a,b) a##b\nF(x,y)\n", "#if 1\n#else\n#endif\n", "#define S(x) #x\nS(\"\\\")\n",
		"#include \"nothing.h\"\n", "/* unterminated", "\"unterminated\n", "#define A A\nA\n", "#if (1\n#endif\n",
		"#define V(...) __VA_ARGS__\nV(1,2,\n3)\n", "#\n#define\n#undef\n", "'\\x", "#if 'a\n#endif\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 4096 {
			t.Skip()
		}
		for _, keep := range []bool{false, true} {
			pp := New(Config{KeepInactive: keep, MaxExpansions: 20_000, MaxTokens: 200_000, MaxOutputBytes: 1 << 20})
			result, err := pp.Process(context.Background(), "main.c", "main.c", []byte(source), nil)
			if err != nil {
				if !errors.Is(err, ErrLimit) {
					t.Fatalf("unexpected error: %v", err)
				}
				continue
			}
			if strings.Count(string(result.Text), "\n") < strings.Count(source, "\n") {
				t.Fatalf("lines lost: %q -> %q", source, result.Text)
			}
		}
	})
}

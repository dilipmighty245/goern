//go:build cgo

package passes_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goern/frontend"
	"goern/frontend/c"
	"goern/passes"
)

// writeCProject writes a project of files functions of about forty lines each:
// macros, a shared header, loops, a switch, struct fields, a function pointer, a
// file-scope variable and a call chain inside each file.
func writeCProject(tb testing.TB, files, functions int) string {
	tb.Helper()
	root := tb.TempDir()
	header := "#ifndef COMMON_H\n#define COMMON_H\n#define CHECK(x) do { if (!(x)) { handle_error(#x); } } while (0)\n#define MIN(a,b) ((a) < (b) ? (a) : (b))\n#define SQR(x) ((x) * (x))\nstruct item { int id; char name[32]; struct item *next; void (*callback)(int); };\nvoid handle_error(const char *);\nvoid log_item(int);\n#endif\n"
	if err := os.MkdirAll(filepath.Join(root, "include"), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "include", "common.h"), []byte(header), 0o600); err != nil {
		tb.Fatal(err)
	}
	for f := 0; f < files; f++ {
		var b strings.Builder
		fmt.Fprintf(&b, "#include \"common.h\"\n#include <string.h>\nstatic int counter_%d;\n", f)
		for k := 0; k < functions; k++ {
			call := "strcpy(buf, it->name);"
			if k > 0 {
				call = fmt.Sprintf("fn_%d_%d(it->next, buf, total);", f, k-1)
			}
			fmt.Fprintf(&b, "int fn_%d_%d(struct item *it, char *buf, int n) {\n    int total = 0;\n    for (int i = 0; i < MIN(n, 16); i++) {\n        total += SQR(i) + it->id;\n        buf[i] = (char)(total %% 128);\n        CHECK(total >= 0);\n    }\n    if (it->next) { it->callback = log_item; it->callback(total); }\n    counter_%d += total;\n    switch (n) { case 1: total++; break; case 2: total--; break; default: break; }\n    %s\n    return total + counter_%d;\n}\n", f, k, f, call, f)
		}
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%d.c", f)), []byte(b.String()), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	return root
}

// BenchmarkCProject measures the parse and the semantic passes on a generated C
// project (200 files, 2,400 functions).
func BenchmarkCProject(b *testing.B) {
	root := writeCProject(b, 200, 12)
	options := c.Options{Options: frontend.Options{Workers: 4}, IncludeDirs: []string{"include"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		base, _, err := c.Parse(context.Background(), root, options)
		if err != nil {
			b.Fatal(err)
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			base.Close()
			b.Fatal(err)
		}
		store.Close()
	}
}

// writeCppProject writes files classes of methods member functions each: a
// class with data members, a constructor with an initializer list, methods that
// call one another and a base class, a lambda, a range-based loop, a try block and
// a free function that uses an object.
func writeCppProject(tb testing.TB, files, methods int) string {
	tb.Helper()
	root := tb.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "include"), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "include", "base.hpp"), []byte("#pragma once\nnamespace app {\nclass Base {\npublic:\n  virtual int weight() { return 1; }\n  int id;\n};\n}\n"), 0o600); err != nil {
		tb.Fatal(err)
	}
	for f := 0; f < files; f++ {
		var b strings.Builder
		fmt.Fprintf(&b, "#include \"base.hpp\"\nnamespace app {\nclass Widget%d : public Base {\npublic:\n  Widget%d(int s) : size_(s), total_(0) {}\n", f, f)
		for k := 0; k < methods; k++ {
			call := "total_ += size_;"
			if k > 0 {
				call = fmt.Sprintf("total_ += step%d(n);", k-1)
			}
			fmt.Fprintf(&b, "  int step%d(int n) {\n    int local = n + size_;\n    auto add = [&](int x) { return x + local; };\n    for (auto item : items_) { local += add(item); }\n    try { if (local < 0) { throw local; } } catch (int e) { local = e; }\n    %s\n    return total_ + local + weight();\n  }\n", k, call)
		}
		fmt.Fprintf(&b, "private:\n  int size_;\n  int total_;\n  int items_[8];\n};\nint run%d(int seed) {\n  Widget%d w(seed);\n  return w.step%d(seed);\n}\n}\n", f, f, methods-1)
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("w%d.cpp", f)), []byte(b.String()), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	return root
}

// BenchmarkCppProject measures the parse and the semantic passes on a generated
// C++ project (200 files, 2,400 member functions).
func BenchmarkCppProject(b *testing.B) {
	root := writeCppProject(b, 200, 12)
	options := c.Options{Options: frontend.Options{Workers: 4}, IncludeDirs: []string{"include"}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		base, _, err := c.Parse(context.Background(), root, options)
		if err != nil {
			b.Fatal(err)
		}
		store, _, err := passes.Run(context.Background(), base, passes.Options{})
		if err != nil {
			base.Close()
			b.Fatal(err)
		}
		store.Close()
	}
}

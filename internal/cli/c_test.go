//go:build cgo

package cli

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCParseBuildsGraphsAndDataFlow(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "sample.c"), "int f(char *s) { char *p = s; return strlen(p); }\n")
	graphPath := filepath.Join(root, "c.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "c", "-o", graphPath))[0]
	if parsed["layer"] != "base_ast" || parsed["source"].(map[string]any)["language"] != "NEWC" {
		tester.Fatalf("parse: %v", parsed)
	}
	flowsPath := filepath.Join(root, "flows.cpg")
	writeFile(tester, filepath.Join(root, "sample.c"), "void f(void) {\n    char *s = source();\n    sink(s);\n}\n")
	parsed = decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "c", "--with-dataflow", "-o", flowsPath))[0]
	if parsed["layer"] != "c_dataflow" {
		tester.Fatalf("parse: %v", parsed)
	}
	output := decodeLines(tester, requireSuccess(tester, "query", "flows", flowsPath, "--source-name", "source", "--sink-name", "sink"))[0]
	if len(output["paths"].([]any)) != 1 {
		tester.Fatalf("flow: %v", output)
	}
}

func TestCScan(tester *testing.T) {
	root := tester.TempDir()
	filename := filepath.Join(root, "sample.c")
	writeFile(tester, filename, "int main(int argc, char *argv[]) {\n    char buf[8];\n    gets(buf);\n    return system(argv[1]);\n}\n")
	report := decodeLines(tester, requireSuccess(tester, "scan", root, "--language", "c", "--workers", "1"))[0]
	if report["language"] != "c" || len(report["candidates"].([]any)) != 2 {
		tester.Fatalf("scan: %v", report)
	}
	sarif := decodeLines(tester, requireSuccess(tester, "scan", root, "--language", "c", "--format", "sarif", "--workers", "1"))[0]
	if sarif["version"] != "2.1.0" {
		tester.Fatalf("SARIF: %v", sarif)
	}
	if code, _, _ := invoke(context.Background(), "scan", root, "--language", "rust"); code != 3 {
		tester.Fatalf("an unsupported language exited %d, want 3", code)
	}
}

func TestCppParseAndFlowsWithTheCppLanguageNames(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "sample.cpp"), "struct Box {\n  int v;\n  void set(int x) { v = x; }\n  int get() { return v; }\n};\nvoid f() {\n  Box b;\n  b.set(source());\n  sink(b.get());\n}\n")
	for _, language := range []string{"cpp", "c++", "c"} {
		flowsPath := filepath.Join(root, language+".cpg")
		parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", language, "--with-dataflow", "-o", flowsPath))[0]
		if parsed["layer"] != "c_dataflow" || parsed["source"].(map[string]any)["language"] != "NEWC" {
			tester.Fatalf("%s: %v", language, parsed)
		}
		output := decodeLines(tester, requireSuccess(tester, "query", "flows", flowsPath, "--source-name", "source", "--sink-name", "sink"))[0]
		if len(output["paths"].([]any)) == 0 {
			tester.Fatalf("%s: no flow through the member function: %v", language, output)
		}
	}
	capabilities := decodeLines(tester, requireSuccess(tester, "capabilities"))[0]
	found := false
	for _, language := range capabilities["analysis_languages"].([]any) {
		found = found || language == "cpp"
	}
	if !found {
		tester.Fatalf("capabilities: %v", capabilities)
	}
}

func TestJavaParseBuildsABaseGraph(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "A.java"), "package p;\nclass A { int f(int x) { return x; } }\n")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "java", "-o", filepath.Join(root, "j.cpg")))[0]
	if parsed["layer"] != "base_ast" || parsed["source"].(map[string]any)["language"] != "JAVASRC" {
		tester.Fatalf("parse: %v", parsed)
	}
	enriched := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", filepath.Join(root, "k.cpg")))[0]
	if enriched["layer"] != "java_dataflow" || enriched["overlay"].(map[string]any)["language"] != "JAVASRC" {
		tester.Fatalf("parse --with-dataflow: %v", enriched)
	}
}

func TestJavaScriptParseBuildsABaseGraph(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "a.js"), "function f(x) { return x + 1; }\nf(2);\n")
	for _, name := range []string{"javascript", "js"} {
		parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", name, "-o", filepath.Join(root, "j.cpg")))[0]
		if parsed["layer"] != "base_ast" || parsed["source"].(map[string]any)["language"] != "JSSRC" {
			tester.Fatalf("parse %s: %v", name, parsed)
		}
	}
	enriched := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "javascript", "--with-dataflow", "-o", filepath.Join(root, "k.cpg")))[0]
	if enriched["layer"] != "javascript_dataflow" || enriched["overlay"].(map[string]any)["language"] != "JSSRC" {
		tester.Fatalf("parse --with-dataflow: %v", enriched)
	}
}

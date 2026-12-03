//go:build cgo

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJavaParseWithDataFlowAndQuery(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "Box.java"), "class Box {\n    int v;\n    void set(int x) { v = x; }\n    int get() { return v; }\n    static void f() {\n        Box b = new Box();\n        b.set(source());\n        sink(b.get());\n    }\n}\n")
	flowsPath := filepath.Join(root, "flows.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--workers", "1", "-o", flowsPath))[0]
	overlay := parsed["overlay"].(map[string]any)
	if parsed["layer"] != "java_dataflow" || overlay["language"] != "JAVASRC" || overlay["ResolvedCalls"].(float64) < 3 {
		tester.Fatalf("parse: %v", parsed)
	}
	output := decodeLines(tester, requireSuccess(tester, "query", "flows", flowsPath, "--source-name", "source", "--sink-name", "sink"))[0]
	if len(output["paths"].([]any)) == 0 {
		tester.Fatalf("no flow through the setter and the getter: %v", output)
	}
	capabilities := decodeLines(tester, requireSuccess(tester, "capabilities"))[0]
	found := false
	for _, language := range capabilities["analysis_languages"].([]any) {
		found = found || language == "java"
	}
	if !found {
		tester.Fatalf("capabilities: %v", capabilities)
	}
	// The data-flow options apply to Java as to the other languages.
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--no-default-semantics", "--max-candidates", "4", "-o", filepath.Join(root, "options.cpg"))
}

func TestJavaScan(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "T.java"), "import java.security.MessageDigest;\nclass T {\n    void f() throws Exception {\n        MessageDigest.getInstance(\"MD5\");\n    }\n}\n")
	report := decodeLines(tester, requireSuccess(tester, "scan", root, "--language", "java", "--workers", "1"))[0]
	if report["language"] != "java" || len(report["candidates"].([]any)) != 1 {
		tester.Fatalf("scan: %v", report)
	}
	sarif := decodeLines(tester, requireSuccess(tester, "scan", root, "--language", "java", "--format", "sarif", "--workers", "1"))[0]
	if sarif["version"] != "2.1.0" {
		tester.Fatalf("SARIF: %v", sarif)
	}
	if code, _, _ := invoke(context.Background(), "scan", root, "--language", "rust"); code != 3 {
		tester.Fatalf("an unsupported language exited %d, want 3", code)
	}
}

func TestJavaExcludeTestsAndSinkFullNameRegex(tester *testing.T) {
	root := tester.TempDir()
	for name, code := range map[string]string{
		"src/main/java/app/Log.java":     "package app;\nclass Log { static void warn(String m, Object a) {} static void other(String m, Object a) {} }\n",
		"src/main/java/app/Web.java":     "package app;\nclass Web { void handle(@RequestParam String name) { Log.warn(\"x {}\", name); Log.other(\"y {}\", name); } }\n",
		"src/test/java/app/WebTest.java": "package app;\nclass WebTest { void t(@RequestParam String name) { Log.warn(\"x {}\", name); } }\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700); err != nil {
			tester.Fatal(err)
		}
		writeFile(tester, filepath.Join(root, name), code)
	}
	all, kept := filepath.Join(root, "all.cpg"), filepath.Join(root, "kept.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", all)
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "--exclude-tests", "-o", kept))[0]
	files := parsed["source"].(map[string]any)["files"].([]any)
	if len(files) != 2 {
		tester.Fatalf("--exclude-tests must skip src/test, got %v", files)
	}
	flows := func(graphPath string, arguments ...string) map[string]any {
		tester.Helper()
		base := []string{"query", "flows", graphPath, "--source-kind", "METHOD_PARAMETER_IN", "--source-code", "@RequestParam", "--sink-argument", "2"}
		return decodeLines(tester, requireSuccess(tester, append(base, arguments...)...))[0]
	}
	if got := flows(all, "--sink-name", "warn")["source_count"]; got != float64(2) {
		tester.Fatalf("the unfiltered graph holds the test source, got %v", got)
	}
	qualified := flows(kept, "--sink-full-name-regex", "app[.]Log[.]warn:.*")
	if qualified["sink_argument_count"] != float64(1) || len(qualified["paths"].([]any)) != 1 {
		tester.Fatalf("the qualified regex must select Log.warn only: %v", qualified)
	}
	if partial := flows(kept, "--sink-full-name-regex", "app[.]Log[.]war")["sink_argument_count"]; partial != float64(0) {
		tester.Fatalf("the regex must match the whole full name, got %v sink arguments", partial)
	}
	calls := decodeLines(tester, requireSuccess(tester, "query", kept, "--kind", "CALL", "--full-name-regex", "app[.]Log[.]warn:.*"))
	if len(calls) != 2 || calls[0]["name"] != "warn" {
		tester.Fatalf("query --full-name-regex must return the warn call and the summary, got %v", calls)
	}
	code, _, diagnostic := invoke(context.Background(), "query", "flows", kept, "--source-name", "x")
	if code == 0 || !strings.Contains(diagnostic, "--sink-name or --sink-full-name-regex") {
		tester.Fatalf("a sink selector is required: code=%d %q", code, diagnostic)
	}
}

func TestJavaCallGraph(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "App.java"), "package app;\nclass Log { static void warn(String m) {} }\nclass Svc {\n    void a() { b(); Log.warn(\"x\"); }\n    void b() { c(); }\n    void c() { a(); }\n}\n")
	cpgPath := filepath.Join(root, "app.cpg")
	requireSuccess(tester, "parse", root, "--language", "java", "--with-dataflow", "-o", cpgPath)
	graphOf := func(arguments ...string) ([]map[string]any, map[string]any) {
		tester.Helper()
		lines := decodeLines(tester, requireSuccess(tester, append([]string{"query", "callgraph", cpgPath}, arguments...)...))
		return lines[:len(lines)-1], lines[len(lines)-1]
	}
	pairs := func(edges []map[string]any) map[string]float64 {
		found := map[string]float64{}
		for _, edge := range edges {
			found[edge["caller"].(string)+" -> "+edge["callee"].(string)] = edge["depth"].(float64)
		}
		return found
	}
	edges, summary := graphOf("--full-name-regex", "app[.]Svc[.]a:.*")
	got := pairs(edges)
	if len(got) != 4 || summary["truncated"] != false || summary["type"] != "summary" {
		tester.Fatalf("callees must follow a, b, c once each and stop at the cycle: %v %v", got, summary)
	}
	for pair, depth := range got {
		if strings.HasSuffix(pair, "app.Svc.c:void() -> app.Svc.a:void()") && depth != 3 {
			tester.Fatalf("the call back to a is the third hop, got depth %v", depth)
		}
	}
	if edges[0]["line"] != float64(4) || edges[0]["file"] != "App.java" || edges[0]["resolved"] != true {
		tester.Fatalf("the first call site is b() on line 4: %v", edges[0])
	}
	edges, summary = graphOf("--full-name-regex", "app[.]Svc[.]a:.*", "--max-depth", "1")
	if len(edges) != 2 || summary["truncated"] != true || summary["reasons"].([]any)[0] != "depth" {
		tester.Fatalf("one hop is truncated by depth: %v %v", edges, summary)
	}
	edges, summary = graphOf("--full-name-regex", "app[.]Svc[.]a:.*", "--limit", "1")
	if len(edges) != 1 || summary["reasons"].([]any)[0] != "edges" {
		tester.Fatalf("the edge limit truncates: %v %v", edges, summary)
	}
	edges, _ = graphOf("--full-name-regex", "app[.]Log[.]warn:.*", "--direction", "callers", "--max-depth", "3")
	got = pairs(edges)
	if got["app.Svc.a:void() -> app.Log.warn:void(java.lang.String)"] != 1 || got["app.Svc.c:void() -> app.Svc.a:void()"] != 2 ||
		got["app.Svc.b:void() -> app.Svc.c:void()"] != 3 {
		tester.Fatalf("callers of warn climb a, c, b: %v", got)
	}
	if code, _, diagnostic := invoke(context.Background(), "query", "callgraph", cpgPath, "--full-name-regex", "no[.]Such:.*"); code != 2 ||
		!strings.Contains(diagnostic, "no method matches") {
		tester.Fatalf("an unmatched root is a usage error: code=%d %q", code, diagnostic)
	}
	if code, _, _ := invoke(context.Background(), "query", "callgraph", cpgPath, "--full-name-regex", "x", "--direction", "up"); code != 2 {
		tester.Fatalf("a bad direction is a usage error, exit %d", code)
	}
}

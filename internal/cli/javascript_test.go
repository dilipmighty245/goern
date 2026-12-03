//go:build cgo

package cli

import (
	"path/filepath"
	"testing"
)

func TestJavaScriptParseWithDataFlowAndQuery(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "app.js"), "function id(x) { return x; }\nfunction run() {\n    const v = source();\n    sink(id(v));\n}\n")
	flowsPath := filepath.Join(root, "flows.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "javascript", "--with-dataflow", "--workers", "1", "-o", flowsPath))[0]
	overlay := parsed["overlay"].(map[string]any)
	if parsed["layer"] != "javascript_dataflow" || overlay["language"] != "JSSRC" || overlay["ResolvedCalls"].(float64) < 1 {
		tester.Fatalf("parse: %v", parsed)
	}
	output := decodeLines(tester, requireSuccess(tester, "query", "flows", flowsPath, "--source-name", "source", "--sink-name", "sink"))[0]
	if len(output["paths"].([]any)) == 0 {
		tester.Fatalf("no flow through the function: %v", output)
	}
	capabilities := decodeLines(tester, requireSuccess(tester, "capabilities"))[0]
	found := false
	for _, language := range capabilities["analysis_languages"].([]any) {
		found = found || language == "javascript"
	}
	if !found {
		tester.Fatalf("capabilities: %v", capabilities)
	}
}

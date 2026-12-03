package cli

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestGoParseBuildsGraphsAndDataFlow(tester *testing.T) {
	root := tester.TempDir()
	writeFile(tester, filepath.Join(root, "sample.go"), "package main\nfunc f() {\n    x := source()\n    sink(x)\n}\n")
	flowsPath := filepath.Join(root, "flows.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", root, "--language", "go", "--with-dataflow", "-o", flowsPath))[0]
	if parsed["layer"] != "go_dataflow" || parsed["source"].(map[string]any)["language"] != "GOLANG" {
		tester.Fatalf("parse: %v", parsed)
	}
	overlay := parsed["overlay"].(map[string]any)
	if overlay["language"] != "GOLANG" || overlay["default_semantics_sha256"] != "none" {
		tester.Fatalf("overlay: %v", overlay)
	}
	output := decodeLines(tester, requireSuccess(tester, "query", "flows", flowsPath, "--source-name", "source", "--sink-name", "sink"))[0]
	if len(output["paths"].([]any)) != 1 {
		tester.Fatalf("flow: %v", output)
	}
	capabilities := decodeLines(tester, requireSuccess(tester, "capabilities"))[0]
	var languages []string
	for _, language := range capabilities["analysis_languages"].([]any) {
		languages = append(languages, language.(string))
	}
	if !slices.Contains(languages, "go") {
		tester.Fatalf("analysis languages: %v", languages)
	}
}

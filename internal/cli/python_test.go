//go:build cgo

package cli

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPythonParseFlowsAndScan(tester *testing.T) {
	root := tester.TempDir()
	filename := filepath.Join(root, "sample.py")
	writeFile(tester, filename, "def handler(request):\n    value = request.form.get('q')\n    eval(value)\n")
	graphPath := filepath.Join(root, "python.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", filename, "--language", "python", "--with-dataflow", "--workers", "2", "-o", graphPath))[0]
	if parsed["layer"] != "python_dataflow" {
		tester.Fatalf("parse: %v", parsed)
	}
	output := decodeLines(tester, requireSuccess(tester, "query", "flows", graphPath, "--source-name", "get", "--sink-name", "eval"))[0]
	if len(output["paths"].([]any)) != 1 {
		tester.Fatalf("flow: %v", output)
	}
	for _, mode := range []string{"groups", "self", "none"} {
		output = decodeLines(tester, requireSuccess(tester, "query", "flows", graphPath, "--source-name", "get", "--sink-name", "eval", "--recursion", mode))[0]
		if len(output["paths"].([]any)) != 1 {
			tester.Fatalf("flow with --recursion %s: %v", mode, output)
		}
	}
	if code, _, _ := invoke(context.Background(), "query", "flows", graphPath, "--source-name", "get", "--sink-name", "eval", "--recursion", "deep"); code != 2 {
		tester.Fatalf("an unknown recursion mode exited %d, want 2", code)
	}
	report := decodeLines(tester, requireSuccess(tester, "scan", filename, "--workers", "1"))[0]
	if len(report["candidates"].([]any)) != 1 {
		tester.Fatalf("scan: %v", report)
	}
	sarif := decodeLines(tester, requireSuccess(tester, "scan", filename, "--format", "sarif", "--workers", "1"))[0]
	if sarif["version"] != "2.1.0" {
		tester.Fatalf("SARIF: %v", sarif)
	}
}

func TestStrictCallFlagsNeedDataflowAndAreReported(tester *testing.T) {
	root := tester.TempDir()
	filename := filepath.Join(root, "sample.py")
	writeFile(tester, filename, "def run(items):\n    items.frob(source())\n")
	for _, flag := range []string{"--no-argument-assumption", "--no-default-semantics"} {
		if code, _, _ := invoke(context.Background(), "parse", filename, "--language", "python", flag, "-o", filepath.Join(root, "x.cpg")); code != 2 {
			tester.Fatalf("%s without --with-dataflow exited %d, want 2", flag, code)
		}
	}
	graphPath := filepath.Join(root, "strict.cpg")
	parsed := decodeLines(tester, requireSuccess(tester, "parse", filename, "--language", "python", "--with-dataflow",
		"--no-argument-assumption", "--no-default-semantics", "-o", graphPath))[0]
	overlay := parsed["overlay"].(map[string]any)
	if overlay["argument_assumption"] != false || overlay["default_semantics_sha256"] != "none" {
		tester.Fatalf("overlay: %v", overlay)
	}
}

func TestMaxCandidatesFlagIsValidatedAndReported(tester *testing.T) {
	root := tester.TempDir()
	filename := filepath.Join(root, "sample.py")
	writeFile(tester, filename, "def run():\n    pass\n")
	if code, _, _ := invoke(context.Background(), "parse", filename, "--language", "python", "--max-candidates", "16", "-o", filepath.Join(root, "x.cpg")); code != 2 {
		tester.Fatalf("--max-candidates without --with-dataflow exited %d, want 2", code)
	}
	if code, _, _ := invoke(context.Background(), "parse", filename, "--language", "python", "--with-dataflow", "--max-candidates", "65", "-o", filepath.Join(root, "y.cpg")); code == 0 {
		tester.Fatal("a cap of 65 was accepted")
	}
	parsed := decodeLines(tester, requireSuccess(tester, "parse", filename, "--language", "python", "--with-dataflow", "--max-candidates", "16", "-o", filepath.Join(root, "z.cpg")))[0]
	overlay := parsed["overlay"].(map[string]any)
	if overlay["MaxCandidates"] != float64(16) || overlay["CandidateCapHits"] != float64(0) {
		tester.Fatalf("overlay: %v", overlay)
	}
}

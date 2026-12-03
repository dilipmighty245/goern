package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"goern/frontend/python"
)

func invoke(ctx context.Context, arguments ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Execute(ctx, arguments, &stdout, &stderr, "test-version")
	return code, stdout.String(), stderr.String()
}

func requireSuccess(tester testing.TB, arguments ...string) string {
	tester.Helper()
	code, output, diagnostic := invoke(context.Background(), arguments...)
	if code != 0 || diagnostic != "" {
		tester.Fatalf("%v: code=%d diagnostic=%s", arguments, code, diagnostic)
	}
	return output
}

func writeFile(tester testing.TB, path, content string) {
	tester.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		tester.Fatal(err)
	}
}

func parsedGraph(tester testing.TB) string {
	tester.Helper()
	root := tester.TempDir()
	path := filepath.Join(root, "source with spaces.go")
	writeFile(tester, path, `package example
func Handler(input string) string {
    value := input + "!"
    return value
}
func Ωmega() {}
`)
	output := filepath.Join(root, "output with spaces.cpg")
	requireSuccess(tester, "parse", path, "--output", output)
	return output
}

func decodeLines(tester testing.TB, output string) []map[string]any {
	tester.Helper()
	var records []map[string]any
	decoder := json.NewDecoder(strings.NewReader(output))
	for {
		var record map[string]any
		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			tester.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func TestHelpVersionAndCapabilities(tester *testing.T) {
	for _, arguments := range [][]string{nil, {"--help"}, {"parse", "--help"}, {"query", "--help"}} {
		output := requireSuccess(tester, arguments...)
		if !strings.Contains(output, "Usage:") {
			tester.Fatalf("missing help: %s", output)
		}
	}
	if output := requireSuccess(tester, "--version"); !strings.Contains(output, "test-version") {
		tester.Fatal(output)
	}
	capabilities := decodeLines(tester, requireSuccess(tester, "capabilities"))[0]
	if capabilities["base_ast"] != true || capabilities["node_queries"] != true ||
		capabilities["taint_analysis"] != true || capabilities["cfg"] != true ||
		capabilities["sarif_scanning"] != python.Available() {
		tester.Fatalf("incorrect capability report: %v", capabilities)
	}
}

func TestParseInfoAndQuery(tester *testing.T) {
	path := parsedGraph(tester)
	info := decodeLines(tester, requireSuccess(tester, "info", path))[0]
	if info["mapped"] != true || info["graph"].(map[string]any)["Nodes"].(float64) == 0 {
		tester.Fatalf("invalid graph info: %v", info)
	}
	result := decodeLines(tester, requireSuccess(tester, "query", path, "--kind", "method", "--name", "Handler"))
	if len(result) != 2 || result[0]["name"] != "Handler" || result[1]["returned"] != float64(1) {
		tester.Fatalf("exact query: %v", result)
	}
	identifier := result[0]["id"].(float64)
	var idBuffer bytes.Buffer
	if err := json.NewEncoder(&idBuffer).Encode(identifier); err != nil {
		tester.Fatal(err)
	}
	id := strings.TrimSpace(idBuffer.String())
	result = decodeLines(tester, requireSuccess(tester, "query", path, "--from", id,
		"--edge", "CONTAINS", "--kind", "CALL", "--name", "<operator>.addition"))
	if len(result) != 2 || result[0]["code"] != `input + "!"` {
		tester.Fatalf("neighbor query: %v", result)
	}
	result = decodeLines(tester, requireSuccess(tester, "query", path, "--kind", "METHOD", "--name-regex", "^Hand"))
	if len(result) != 2 || result[0]["name"] != "Handler" {
		tester.Fatalf("regex query: %v", result)
	}
	result = decodeLines(tester, requireSuccess(tester, "query", path, "--kind", "METHOD", "--name", ""))
	if len(result) != 1 || result[0]["returned"] != float64(0) {
		tester.Fatalf("empty exact-name filter ignored: %v", result)
	}
}

func TestOutputBudgetsAndUTF8(tester *testing.T) {
	path := parsedGraph(tester)
	result := decodeLines(tester, requireSuccess(tester, "query", path, "--limit", "1"))
	if len(result) != 2 || result[1]["returned"] != float64(1) || result[1]["truncated"] != true {
		tester.Fatalf("result limit: %v", result)
	}
	output := requireSuccess(tester, "query", path, "--kind", "METHOD", "--name", "Ωmega", "--max-string-bytes", "1")
	result = decodeLines(tester, output)
	if !utf8.ValidString(output) || len(result) != 2 || result[0]["name"] != nil ||
		len(result[0]["truncated_fields"].([]any)) == 0 || result[1]["truncated"] != false {
		tester.Fatalf("invalid clipped Unicode: %v", result)
	}
}

func TestFailuresDoNotPublishPartialGraphs(tester *testing.T) {
	root := tester.TempDir()
	source := filepath.Join(root, "invalid.go")
	writeFile(tester, source, "package example\nfunc broken(\n")
	output := filepath.Join(root, "existing.cpg")
	writeFile(tester, output, "preserve existing output")
	code, stdout, diagnostic := invoke(context.Background(), "parse", source, "-o", output)
	if code != 1 || stdout != "" || !strings.Contains(diagnostic, "parse") {
		tester.Fatalf("syntax failure: %d %s %s", code, stdout, diagnostic)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "preserve existing output" {
		tester.Fatal("failed parse replaced output")
	}
	code, _, _ = invoke(context.Background(), "parse", source, "-o", source)
	if code != 2 {
		tester.Fatal("source overwrite was not rejected")
	}
	data, err = os.ReadFile(source)
	if err != nil || string(data) != "package example\nfunc broken(\n" {
		tester.Fatal("source was overwritten")
	}
	for _, arguments := range [][]string{{"parse", source, "--language", "rust", "-o", output}, {"scan", root, "--language", "rust"}} {
		code, stdout, diagnostic = invoke(context.Background(), arguments...)
		if code != 3 || stdout != "" || !strings.Contains(diagnostic, "unsupported") {
			tester.Fatalf("missing capability reported success: %d %s %s", code, stdout, diagnostic)
		}
	}
}

func TestUsageAndOperationalErrors(tester *testing.T) {
	path := parsedGraph(tester)
	for _, arguments := range [][]string{
		{"missing-command"}, {"parse"}, {"query"}, {"info"}, {"query", path, "--unknown"},
		{"query", path, "--kind", "NOT_A_KIND"}, {"query", path, "--name-regex", "["},
		{"query", path, "--edge", "CFG"}, {"query", path, "--from", "0"},
		{"query", path, "--limit", "0"}, {"query", path, "--max-string-bytes", "0"},
		{"query", path, "--timeout", "0s"}, {"query", path, "--from", "4294967296"},
		{"query", path, "--name", "Handler", "--name-regex", ".*"},
	} {
		code, stdout, diagnostic := invoke(context.Background(), arguments...)
		if code != 2 || stdout != "" || diagnostic == "" {
			tester.Fatalf("usage %v: %d %s %s", arguments, code, stdout, diagnostic)
		}
	}
	for _, arguments := range [][]string{{"info", path + ".missing"}, {"query", path + ".missing"}} {
		code, stdout, diagnostic := invoke(context.Background(), arguments...)
		if code != 1 || stdout != "" || diagnostic == "" {
			tester.Fatalf("operation %v: %d %s %s", arguments, code, stdout, diagnostic)
		}
	}
}

func TestContextCancellationAndDeadline(tester *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, stdout, _ := invoke(ctx, "query", "not-opened.cpg")
	if code != 130 || stdout != "" {
		tester.Fatal("cancellation not propagated")
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	code, stdout, _ = invoke(ctx, "query", "not-opened.cpg")
	if code != 124 || stdout != "" {
		tester.Fatal("deadline not propagated")
	}
}

type failedWriter struct{}

func (failedWriter) Write(_ []byte) (int, error) { return 0, io.ErrClosedPipe }

func TestOutputErrorsPropagate(tester *testing.T) {
	path := parsedGraph(tester)
	var diagnostic bytes.Buffer
	code := Execute(context.Background(), []string{"query", path}, failedWriter{}, &diagnostic, "test")
	if code != 1 || !strings.Contains(diagnostic.String(), io.ErrClosedPipe.Error()) {
		tester.Fatalf("write failure lost: %d %s", code, diagnostic.String())
	}
	requireSuccess(tester, "info", path)
}

func BenchmarkQueryExistingGraph(basis *testing.B) {
	path := parsedGraph(basis)
	arguments := []string{"query", path, "--kind", "METHOD", "--name", "Handler"}
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		if code := Execute(context.Background(), arguments, io.Discard, io.Discard, "benchmark"); code != 0 {
			basis.Fatalf("query exit code: %d", code)
		}
	}
}

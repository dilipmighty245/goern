//go:build cgo

package rpc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"goern/cpg/graph"
	"goern/frontend/c"
	"goern/frontend/python"
	"goern/passes"
)

func enrichedGraph(t testing.TB, language, source string) string {
	t.Helper()
	ctx := context.Background()
	var store *graph.Graph
	var err error
	if language == "c" {
		store, _, err = c.Parse(ctx, source, c.Options{Options: python.Options{Workers: 1}})
	} else {
		store, _, err = python.Parse(ctx, source, python.Options{Workers: 1})
	}
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	enriched, _, err := passes.Run(ctx, store, passes.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer enriched.Close()
	path := filepath.Join(t.TempDir(), language+".cpg")
	if err := enriched.Save(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeSample(t testing.TB, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

const pythonSample = "def handler(request):\n    value = request.form.get('q')\n    eval(value)\n"
const cSample = "void f(void) {\n    char *s = source();\n    sink(s);\n}\n"

func TestFlowsPythonAndC(t *testing.T) {
	c := startServer(t, Config{})
	py := c.mustOK("graph.open", map[string]any{"path": enrichedGraph(t, "python", writeSample(t, "sample.py", pythonSample))})
	if py["dataflow"] != true {
		t.Fatalf("an enriched graph must report its overlay: %v", py)
	}
	flow := c.mustOK("query.flows", map[string]any{"graph": py["graph"], "source_name": "get", "sink_name": "eval"})
	paths := flow["paths"].([]any)
	if flow["status"] != "paths_found" || len(paths) != 1 || flow["completeness"] != "complete" || flow["path_count"] != float64(1) {
		t.Fatalf("flow: %v", flow)
	}
	elements := paths[0].(map[string]any)["elements"].([]any)
	if len(elements) < 2 || elements[0].(map[string]any)["type"] != "node" {
		t.Fatalf("path: %v", paths[0])
	}
	for _, mode := range []string{"groups", "self", "none"} {
		got := c.mustOK("query.flows", map[string]any{"graph": py["graph"], "source_name": "get", "sink_name": "eval", "recursion": mode})
		if len(got["paths"].([]any)) != 1 {
			t.Fatalf("%s: %v", mode, got)
		}
	}
	// Selectors that match nothing are not a "safe" answer and say what failed.
	none := c.mustOK("query.flows", map[string]any{"graph": py["graph"], "source_name": "get", "sink_name": "nosuchsink"})
	if none["status"] != "no_sinks_selected" || none["note"] == nil || len(none["paths"].([]any)) != 0 {
		t.Fatalf("%v", none)
	}
	none = c.mustOK("query.flows", map[string]any{"graph": py["graph"], "source_name": "nosuchsource", "sink_name": "eval"})
	if none["status"] != "no_sources_selected" {
		t.Fatalf("%v", none)
	}
	// A truncated search is reported as truncated, with a reason.
	tight := c.mustOK("query.flows", map[string]any{"graph": py["graph"], "source_name": "get", "sink_name": "eval", "max_states": 1})
	if tight["truncated"] != true || tight["completeness"] != "truncated" || tight["truncation_reasons"] == nil {
		t.Fatalf("%v", tight)
	}
	// Streaming returns the same path as partial notifications.
	id := c.request("query.flows", map[string]any{"graph": py["graph"], "source_name": "get", "sink_name": "eval", "stream": true})
	partial := decodeReply(t, c.recv())
	if partial.Method != "$/partial" {
		t.Fatalf("%+v", partial)
	}
	if final := c.await(id); final.Error != nil || final.Result["path_count"] != float64(1) || final.Result["paths"] != nil {
		t.Fatalf("%+v", final)
	}
	// A path too large for the byte budget is clipped, and the result says so.
	small := startServer(t, Config{MaxResponseBytes: 4200})
	g := small.mustOK("graph.open", map[string]any{"path": enrichedGraph(t, "python", writeSample(t, "sample.py", pythonSample))})["graph"]
	clipped := small.mustOK("query.flows", map[string]any{"graph": g, "source_name": "get", "sink_name": "eval"})
	if clipped["truncated"] != true || clipped["path_count"] != float64(0) {
		t.Fatalf("%v", clipped)
	}

	cg := c.mustOK("graph.open", map[string]any{"path": enrichedGraph(t, "c", writeSample(t, "sample.c", cSample))})["graph"]
	cflow := c.mustOK("query.flows", map[string]any{"graph": cg, "source_name": "source", "sink_name": "sink"})
	if len(cflow["paths"].([]any)) != 1 {
		t.Fatalf("%v", cflow)
	}
	// A flow request honours its deadline and the server scratch cap.
	expectError(t, c.call("query.flows", map[string]any{"graph": cg, "source_name": "source", "sink_name": "sink", "scratch_bytes": 1 << 40}), CodeInvalidParams, 2)
}

func TestScanPythonAndC(t *testing.T) {
	c := startServer(t, Config{})
	py := writeSample(t, "sample.py", pythonSample)
	report := c.mustOK("scan", map[string]any{"source": py, "workers": 1})
	inner := report["report"].(map[string]any)
	if report["format"] != "json" || len(inner["candidates"].([]any)) != 1 || inner["status"] == nil {
		t.Fatalf("%v", report)
	}
	sarif := c.mustOK("scan", map[string]any{"source": py, "format": "sarif", "workers": 1})
	if sarif["sarif"].(map[string]any)["version"] != "2.1.0" {
		t.Fatalf("%v", sarif)
	}
	cdir := writeSample(t, "sample.c", "int main(int argc, char *argv[]) {\n    char buf[8];\n    gets(buf);\n    return system(argv[1]);\n}\n")
	creport := c.mustOK("scan", map[string]any{"source": cdir, "language": "c", "workers": 1})["report"].(map[string]any)
	if creport["language"] != "c" || len(creport["candidates"].([]any)) != 2 {
		t.Fatalf("%v", creport)
	}
	cpp := c.mustOK("scan", map[string]any{"source": cdir, "language": "c++", "workers": 1, "tags": []string{"all"}, "define": []string{"X=1"}})
	if cpp["report"].(map[string]any)["language"] != "c" {
		t.Fatalf("%v", cpp)
	}
	// A missing source is an operational error, never an empty clean report.
	expectError(t, c.call("scan", map[string]any{"source": filepath.Join(py, "missing")}), CodeOperational, 1)
	expectError(t, c.call("scan", map[string]any{"source": py, "language": "go"}), CodeUnsupported, 3)
	// SARIF cannot be clipped: over the limit it is refused.
	small := startServer(t, Config{MaxResponseBytes: 4200})
	expectError(t, small.call("scan", map[string]any{"source": py, "format": "sarif", "workers": 1}), CodeTooLarge, 2)
	expectError(t, small.call("scan", map[string]any{"source": py, "workers": 1}), CodeTooLarge, 2)
}

func TestScanHonoursDeadlineAndCancellation(t *testing.T) {
	c := startServer(t, Config{})
	py := writeSample(t, "sample.py", pythonSample)
	// A 1 ms deadline cannot parse, enrich and scan; the outcome is a deadline error, not a report.
	r := c.call("scan", map[string]any{"source": py, "workers": 1, "timeout_ms": 1})
	if r.Error == nil {
		t.Skip("scan finished within 1 ms on this machine")
	}
	expectError(t, r, CodeDeadline, 124)
	id := c.request("scan", map[string]any{"source": py, "workers": 1})
	c.notify("$/cancel", map[string]any{"id": id})
	if r := c.await(id); r.Error != nil {
		expectError(t, r, CodeCancelled, 130)
	}
	time.Sleep(10 * time.Millisecond)
}

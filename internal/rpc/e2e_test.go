//go:build cgo

package rpc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestEndToEndSubprocess builds the real goern binary, parses a Python and a C
// sample with it, and drives `goern rpc` over pipes: capabilities, graph.open,
// flows, scan (JSON and SARIF), cancellation, shutdown and exit.
func TestEndToEndSubprocess(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	binary := filepath.Join(t.TempDir(), "goern")
	build := exec.Command("go", "build", "-o", binary, "goern/cmd/goern")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	pyDir := writeSample(t, "sample.py", pythonSample)
	cDir := writeSample(t, "sample.c", cSample)
	pyGraph, cGraph := filepath.Join(t.TempDir(), "py.cpg"), filepath.Join(t.TempDir(), "c.cpg")
	for _, args := range [][]string{
		{"parse", pyDir, "--language", "python", "--with-dataflow", "--workers", "1", "-o", pyGraph},
		{"parse", cDir, "--language", "c", "--with-dataflow", "-o", cGraph},
	} {
		if output, err := exec.Command(binary, args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, output)
		}
	}

	command := exec.Command(binary, "rpc", "--max-concurrent", "2", "--idle-timeout", "1m")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	t.Cleanup(func() { _ = command.Process.Kill() })

	reader := newFrameReader(stdout, 64<<20)
	next := 0
	call := func(method string, params any) reply {
		t.Helper()
		next++
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": next, "method": method, "params": params})
		if _, err := stdin.Write(appendFrame(nil, encoded)); err != nil {
			t.Fatal(err)
		}
		for {
			body, err := reader.next()
			if err != nil {
				t.Fatalf("%s: reading the response: %v (stderr: %s)", method, err, stderr.String())
			}
			r := decodeReply(t, body)
			if r.Method == "" && string(r.ID) == fmt.Sprint(next) {
				return r
			}
		}
	}
	ok := func(method string, params any) map[string]any {
		t.Helper()
		r := call(method, params)
		if r.Error != nil {
			t.Fatalf("%s: %+v", method, r.Error)
		}
		return r.Result
	}

	caps := ok("capabilities", nil)
	core := caps["core"].(map[string]any)
	if caps["limits"].(map[string]any)["max_concurrent"] != float64(2) || core["graph_format"] != "goern-v1" {
		t.Fatalf("capabilities: %v", caps)
	}
	py := ok("graph.open", map[string]any{"path": pyGraph})["graph"]
	flow := ok("query.flows", map[string]any{"graph": py, "source_name": "get", "sink_name": "eval"})
	if len(flow["paths"].([]any)) != 1 {
		t.Fatalf("python flow: %v", flow)
	}
	cg := ok("graph.open", map[string]any{"path": cGraph})["graph"]
	cflow := ok("query.flows", map[string]any{"graph": cg, "source_name": "source", "sink_name": "sink"})
	if len(cflow["paths"].([]any)) != 1 {
		t.Fatalf("C flow: %v", cflow)
	}
	nodes := ok("query.nodes", map[string]any{"graph": cg, "kind": "CALL", "name": "sink"})
	if nodes["returned"] != float64(1) {
		t.Fatalf("nodes: %v", nodes)
	}
	callID := nodes["nodes"].([]any)[0].(map[string]any)["id"]
	if ok("query.neighbors", map[string]any{"graph": cg, "node": callID, "edge": "ARGUMENT"})["returned"] != float64(1) {
		t.Fatal("the sink call has one argument")
	}
	if report := ok("scan", map[string]any{"source": pyDir, "workers": 1})["report"].(map[string]any); len(report["candidates"].([]any)) != 1 {
		t.Fatalf("python scan: %v", report)
	}
	if sarif := ok("scan", map[string]any{"source": cDir, "language": "c", "format": "sarif"})["sarif"].(map[string]any); sarif["version"] != "2.1.0" {
		t.Fatalf("C sarif: %v", sarif)
	}
	ok("graph.close", map[string]any{"graph": py})
	if r := call("query.nodes", map[string]any{"graph": py}); r.Error == nil || r.Error.Data.ExitCode != 2 {
		t.Fatalf("closed graph: %+v", r)
	}
	ok("graph.close", map[string]any{"graph": cg})
	if r := call("shutdown", nil); r.Error != nil {
		t.Fatal(r.Error)
	}
	exit, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "exit"})
	if _, err := stdin.Write(appendFrame(nil, exit)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("goern rpc exited with %v; stderr: %s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("goern rpc did not exit")
	}
	if stderr.Len() != 0 {
		t.Fatalf("diagnostics on stderr: %s", stderr.String())
	}
}

// TestSubprocessExitCodes checks the process exit statuses documented for goern rpc.
func TestSubprocessExitCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	binary := filepath.Join(t.TempDir(), "goern")
	if output, err := exec.Command("go", "build", "-o", binary, "goern/cmd/goern").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	run := func(input string, args ...string) (int, string) {
		command := exec.Command(binary, append([]string{"rpc"}, args...)...)
		command.Stdin = bytes.NewReader([]byte(input))
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		code := 0
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, stdout.String()
	}
	frame := func(s string) string { return string(appendFrame(nil, []byte(s))) }
	if code, _ := run("", "--max-graphs", "0x"); code != 2 {
		t.Errorf("a bad flag exited %d, want 2", code)
	}
	if code, _ := run(frame(`{"jsonrpc":"2.0","id":1,"method":"shutdown"}`) + frame(`{"jsonrpc":"2.0","method":"exit"}`)); code != 0 {
		t.Errorf("shutdown+exit exited %d, want 0", code)
	}
	if code, _ := run(frame(`{"jsonrpc":"2.0","method":"exit"}`)); code != 1 {
		t.Errorf("exit without shutdown exited %d, want 1", code)
	}
	if code, out := run(""); code != 0 || out != "" {
		t.Errorf("end of input exited %d with output %q, want 0 and none", code, out)
	}
	if code, out := run("garbage\r\n\r\n"); code != 1 || !bytes.Contains([]byte(out), []byte("-32700")) {
		t.Errorf("a framing error exited %d with %q, want 1 and a parse error", code, out)
	}
}

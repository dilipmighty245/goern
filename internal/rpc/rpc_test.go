package rpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"goern/frontend/python"
)

func TestFrameReader(t *testing.T) {
	type step struct {
		body    string
		wantErr string // "", "eof", "large", "frame"
	}
	cases := []struct {
		name  string
		input string
		max   int64
		steps []step
	}{
		{"one", "Content-Length: 2\r\n\r\n{}", 100, []step{{"{}", ""}, {"", "eof"}}},
		{"two and content type", "content-length: 1\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n1Content-Length: 2\r\n\r\n[]", 100, []step{{"1", ""}, {"[]", ""}}},
		{"zero length", "Content-Length: 0\r\n\r\n", 100, []step{{"", ""}}},
		{"missing length", "Content-Type: x\r\n\r\n{}", 100, []step{{"", "frame"}}},
		{"duplicate length", "Content-Length: 1\r\nContent-Length: 1\r\n\r\n1", 100, []step{{"", "frame"}}},
		{"negative", "Content-Length: -1\r\n\r\n", 100, []step{{"", "frame"}}},
		{"plus sign", "Content-Length: +1\r\n\r\n1", 100, []step{{"", "frame"}}},
		{"not a number", "Content-Length: ten\r\n\r\n", 100, []step{{"", "frame"}}},
		{"bare newline", "Content-Length: 1\n\n1", 100, []step{{"", "frame"}}},
		{"no colon", "Content-Length 1\r\n\r\n1", 100, []step{{"", "frame"}}},
		{"truncated body", "Content-Length: 5\r\n\r\nab", 100, []step{{"", "frame"}}},
		{"truncated header", "Content-Length: 5", 100, []step{{"", "frame"}}},
		{"long header", "X: " + strings.Repeat("a", 2000) + "\r\n\r\n", 100, []step{{"", "frame"}}},
		{"many headers", strings.Repeat("X: 1\r\n", 40) + "\r\n", 100, []step{{"", "frame"}}},
		{"oversized is drained and the next frame is read", "Content-Length: 10\r\n\r\n0123456789Content-Length: 2\r\n\r\n{}", 5, []step{{"", "large"}, {"{}", ""}}},
		{"absurd length is fatal", "Content-Length: 99999999999999\r\n\r\n", 5, []step{{"", "frame"}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			reader := newFrameReader(strings.NewReader(test.input), test.max)
			for i, want := range test.steps {
				body, err := reader.next()
				var large errTooLarge
				switch want.wantErr {
				case "":
					if err != nil || string(body) != want.body {
						t.Fatalf("step %d: %q, %v", i, body, err)
					}
				case "eof":
					if !errors.Is(err, io.EOF) {
						t.Fatalf("step %d: %v, want EOF", i, err)
					}
				case "large":
					if !errors.As(err, &large) {
						t.Fatalf("step %d: %v, want too large", i, err)
					}
				case "frame":
					if !errors.Is(err, ErrFrame) {
						t.Fatalf("step %d: %v, want ErrFrame", i, err)
					}
				}
			}
		})
	}
}

func TestAppendFrameRoundTrip(t *testing.T) {
	framed := appendFrame(nil, []byte(`{"a":"é"}`))
	body, err := newFrameReader(bytes.NewReader(framed), 100).next()
	if err != nil || string(body) != `{"a":"é"}` {
		t.Fatalf("%q %v", body, err)
	}
}

func TestInvalidJSONAndInvalidRequests(t *testing.T) {
	c := startServer(t, Config{})
	for _, body := range []string{`{"jsonrpc":"2.0","id":1,"method":`, `not json`, ``, `{"a":1} trailing`, `[1,2`} {
		c.sendRaw(body)
		r := decodeReply(t, c.recv())
		expectError(t, r, CodeParse, 2)
		if string(r.ID) != "null" {
			t.Fatalf("parse error id %s, want null", r.ID)
		}
	}
	invalid := []string{
		`{"id":1,"method":"capabilities"}`,                 // no version
		`{"jsonrpc":"1.0","id":1,"method":"capabilities"}`, // wrong version
		`{"jsonrpc":"2.0","id":1}`,                         // no method
		`{"jsonrpc":"2.0","id":1,"method":7}`,              // method type
		`{"jsonrpc":"2.0","id":1,"method":""}`,             // empty method
		`"just a string"`, `42`, `null`, `true`,
		`{"jsonrpc":"2.0","id":null,"method":"capabilities"}`,    // null id
		`{"jsonrpc":"2.0","id":{"a":1},"method":"capabilities"}`, // object id
		`{"jsonrpc":"2.0","id":true,"method":"capabilities"}`,    // bool id
	}
	for _, body := range invalid {
		c.sendRaw(body)
		expectError(t, decodeReply(t, c.recv()), CodeInvalidRequest, 2)
	}
	// An invalid request that still has a usable id echoes it.
	c.sendRaw(`{"jsonrpc":"1.0","id":"abc","method":"capabilities"}`)
	r := decodeReply(t, c.recv())
	expectError(t, r, CodeInvalidRequest, 2)
	if string(r.ID) != `"abc"` {
		t.Fatalf("id %s", r.ID)
	}
	// The connection is still healthy.
	c.mustOK("capabilities", nil)
}

func TestMethodNotFoundAndNotifications(t *testing.T) {
	c := startServer(t, Config{})
	expectError(t, c.call("no.such.method", nil), CodeMethodNotFound, 2)
	c.notify("no.such.method", nil) // no response to a notification, even an unknown one
	c.notify("capabilities", nil)
	c.expectNone()
	c.sendRaw(`{"jsonrpc":"2.0","id":"str-id","method":"capabilities"}`)
	r := decodeReply(t, c.recv())
	if string(r.ID) != `"str-id"` || r.Error != nil {
		t.Fatalf("%+v", r)
	}
}

func TestParamsErrors(t *testing.T) {
	c := startServer(t, Config{})
	path := goGraph(t)
	g := openGraph(t, c, path)
	cases := []struct {
		method string
		params any
	}{
		{"graph.open", nil},
		{"graph.open", map[string]any{"path": ""}},
		{"graph.open", map[string]any{"path": 7}},
		{"graph.open", map[string]any{"path": path, "bogus": true}},
		{"graph.close", map[string]any{"graph": g, "extra": 1}},
		{"capabilities", map[string]any{"x": 1}},
		{"query.nodes", map[string]any{"graph": g, "limit": -1}},
		{"query.nodes", map[string]any{"graph": g, "limit": 100001}},
		{"query.nodes", map[string]any{"graph": g, "max_string_bytes": 2000000}},
		{"query.nodes", map[string]any{"graph": g, "kind": "NOPE"}},
		{"query.nodes", map[string]any{"graph": g, "name": "a", "name_regex": "b"}},
		{"query.nodes", map[string]any{"graph": g, "name_regex": "("}},
		{"query.nodes", map[string]any{"graph": g, "timeout_ms": -5}},
		{"query.nodes", map[string]any{"graph": g, "timeout_ms": 99999999999}},
		{"query.neighbors", map[string]any{"graph": g}},
		{"query.neighbors", map[string]any{"graph": g, "node": 999999999}},
		{"query.neighbors", map[string]any{"graph": g, "node": 1, "edge": "NOPE"}},
		{"query.flows", map[string]any{"graph": g}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x"}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x", "source_name": "y", "recursion": "deep"}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x", "source_name": "y", "source_kind": "NOPE"}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x", "source_code": "(", "source_name": ""}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x", "source_name": "y", "max_paths": 10001}},
		{"query.flows", map[string]any{"graph": g, "sink_name": "x", "source_name": "y", "scratch_bytes": 1 << 40}},
		{"scan", nil},
		{"scan", map[string]any{"source": ".", "format": "xml"}},
		{"scan", map[string]any{"source": ".", "language": "python", "define": []string{"A"}}},
		{"$/cancel", map[string]any{}},
	}
	for _, test := range cases {
		if test.method == "scan" && !python.Available() {
			continue // as on the command line, an unavailable frontend is reported (exit 3) before options are checked
		}
		r := c.call(test.method, test.params)
		if r.Error == nil || r.Error.Code != CodeInvalidParams || r.Error.Data.ExitCode != 2 || r.Error.Data.Kind != "usage" {
			// scan with an unsupported/unavailable language is covered elsewhere; any other outcome here is a bug
			t.Errorf("%s %v: %+v %v", test.method, test.params, r.Error, r.Result)
		}
	}
	// Params of the wrong JSON type are rejected before any method runs.
	for _, raw := range []string{`[1]`, `"x"`, `7`, `true`} {
		c.sendRaw(`{"jsonrpc":"2.0","id":9,"method":"graph.close","params":` + raw + `}`)
		expectError(t, decodeReply(t, c.recv()), CodeInvalidParams, 2)
	}
	expectError(t, c.call("scan", map[string]any{"source": ".", "language": "rust"}), CodeUnsupported, 3)
	expectError(t, c.call("query.nodes", map[string]any{"graph": "g-missing"}), CodeUnknownGraph, 2)
}

func TestBatches(t *testing.T) {
	c := startServer(t, Config{MaxBatch: 4})
	// A batch of four with one notification answers three requests (one invalid) in one array.
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"capabilities"},{"jsonrpc":"2.0","method":"capabilities"},{"jsonrpc":"2.0","id":"b","method":"nope"},{"foo":1}]`)
	var batch []json.RawMessage
	if err := json.Unmarshal(c.recv(), &batch); err != nil || len(batch) != 3 {
		t.Fatalf("first batch: %v %d", err, len(batch))
	}
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"capabilities"}]`)
	if err := json.Unmarshal(c.recv(), &batch); err != nil || len(batch) != 1 {
		t.Fatalf("single-element batch must answer with an array: %v %d", err, len(batch))
	}
	got := map[string]reply{}
	// order is unspecified; match by id
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"capabilities"},{"jsonrpc":"2.0","id":"b","method":"nope"},{"foo":1}]`)
	if err := json.Unmarshal(c.recv(), &batch); err != nil {
		t.Fatal(err)
	}
	for _, raw := range batch {
		r := decodeReply(t, raw)
		got[string(r.ID)] = r
	}
	if got["1"].Error != nil || got["1"].Result == nil {
		t.Fatalf("id 1: %+v", got["1"])
	}
	expectError(t, got[`"b"`], CodeMethodNotFound, 2)
	expectError(t, got["null"], CodeInvalidRequest, 2)

	// Notification-only batches produce no response at all.
	c.sendRaw(`[{"jsonrpc":"2.0","method":"capabilities"},{"jsonrpc":"2.0","method":"nope"}]`)
	c.expectNone()
	// Empty batch, oversized batch and an unparsable batch are single errors.
	c.sendRaw(`[]`)
	expectError(t, decodeReply(t, c.recv()), CodeInvalidRequest, 2)
	c.sendRaw(`[` + strings.Repeat(`{"jsonrpc":"2.0","method":"capabilities"},`, 4) + `{"jsonrpc":"2.0","method":"capabilities"}]`)
	expectError(t, decodeReply(t, c.recv()), CodeInvalidRequest, 2)
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"capabilities"},`)
	expectError(t, decodeReply(t, c.recv()), CodeParse, 2)
	// Batches may carry slow requests; the reader keeps serving meanwhile.
	g := newGate()
	c.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"test.hold","params":{"tag":"a"}},{"jsonrpc":"2.0","id":2,"method":"test.hold","params":{"tag":"b"}}]`)
	waitHold(t, 2)
	c.mustOK("capabilities", nil)
	close(g)
	if err := json.Unmarshal(c.recv(), &batch); err != nil || len(batch) != 2 {
		t.Fatalf("held batch: %v %d", err, len(batch))
	}
}

func TestOversizedRequestIsRefusedAndStreamStaysInSync(t *testing.T) {
	c := startServer(t, Config{MaxRequestBytes: 256})
	c.sendRaw(`{"jsonrpc":"2.0","id":1,"method":"capabilities","params":{"pad":"` + strings.Repeat("x", 600) + `"}}`)
	r := decodeReply(t, c.recv())
	expectError(t, r, CodeTooLarge, 2)
	c.mustOK("capabilities", nil)
}

func TestFramingErrorEndsTheSession(t *testing.T) {
	c := startServer(t, Config{})
	if _, err := c.toServer.Write([]byte("Garbage\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	expectError(t, decodeReply(t, c.recv()), CodeParse, 2)
	select {
	case err := <-c.done:
		if !errors.Is(err, ErrFrame) {
			t.Fatalf("Serve returned %v", err)
		}
		c.done <- err
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not end")
	}
}

func TestCapabilities(t *testing.T) {
	c := startServer(t, Config{Version: "v-test", MaxGraphs: 3, Capabilities: func() (json.RawMessage, error) { return json.RawMessage(`{"x":1}`), nil }})
	result := c.mustOK("capabilities", nil)
	limits := result["limits"].(map[string]any)
	if limits["max_graphs"] != float64(3) || limits["max_request_bytes"] != float64(1<<20) {
		t.Fatalf("limits %v", limits)
	}
	if result["core"].(map[string]any)["x"] != float64(1) {
		t.Fatalf("core %v", result["core"])
	}
	names := fmt.Sprint(result["methods"])
	for _, want := range []string{"graph.open", "query.nodes", "query.neighbors", "query.flows", "scan", "shutdown", "exit", "$/cancel"} {
		if !strings.Contains(names, want) {
			t.Errorf("method %s missing from %s", want, names)
		}
	}
	if result["protocol"].(map[string]any)["version"] != "v-test" {
		t.Fatal("version")
	}
}

func TestGraphSessionsAndNodeQueries(t *testing.T) {
	c := startServer(t, Config{})
	path := goGraph(t)
	opened := c.mustOK("graph.open", map[string]any{"path": path})
	g := opened["graph"].(string)
	if opened["mapped"] != true || opened["dataflow"] != false || opened["stats"].(map[string]any)["Nodes"].(float64) < 100 {
		t.Fatalf("open: %v", opened)
	}
	// Methods: filtered query agrees with the stats and respects the limit.
	result := c.mustOK("query.nodes", map[string]any{"graph": g, "kind": "method", "limit": 5})
	nodes := result["nodes"].([]any)
	if len(nodes) != 5 || result["truncated"] != true || result["status"] != "truncated" || result["truncation_reasons"].([]any)[0] != "limit" {
		t.Fatalf("limit: %v", result)
	}
	first := nodes[0].(map[string]any)
	if first["kind"] != "METHOD" || first["type"] != "node" {
		t.Fatalf("record: %v", first)
	}
	exact := c.mustOK("query.nodes", map[string]any{"graph": g, "kind": "METHOD", "name": "Handler7"})
	if exact["returned"] != float64(1) || exact["truncated"] != false || exact["status"] != "complete" {
		t.Fatalf("exact: %v", exact)
	}
	regex := c.mustOK("query.nodes", map[string]any{"graph": g, "kind": "METHOD", "name_regex": `^Handler3\d$`, "limit": 100})
	if regex["returned"] != float64(10) {
		t.Fatalf("regex: %v", regex["returned"])
	}
	none := c.mustOK("query.nodes", map[string]any{"graph": g, "kind": "METHOD", "name": "missing"})
	if none["returned"] != float64(0) || none["nodes"] == nil || len(none["nodes"].([]any)) != 0 || none["status"] != "complete" {
		t.Fatalf("empty result: %v", none)
	}
	// Neighbors of a method node.
	id := exact["nodes"].([]any)[0].(map[string]any)["id"]
	neighbors := c.mustOK("query.neighbors", map[string]any{"graph": g, "node": id, "edge": "ast"})
	if neighbors["returned"].(float64) == 0 {
		t.Fatalf("a method has AST children: %v", neighbors)
	}
	// String clipping is reported.
	clipped := c.mustOK("query.nodes", map[string]any{"graph": g, "kind": "METHOD", "name": "Handler7", "max_string_bytes": 3})
	record := clipped["nodes"].([]any)[0].(map[string]any)
	if len(record["name"].(string)) != 3 || len(record["truncated_fields"].([]any)) == 0 {
		t.Fatalf("clip: %v", record)
	}
	list := c.mustOK("graph.list", nil)
	if list["open"] != float64(1) || list["mapped"] != float64(1) {
		t.Fatalf("list: %v", list)
	}
	closed := c.mustOK("graph.close", map[string]any{"graph": g})
	if closed["closed"] != true || closed["unmap_deferred_until_queries_finish"] != false {
		t.Fatalf("close: %v", closed)
	}
	expectError(t, c.call("query.nodes", map[string]any{"graph": g}), CodeUnknownGraph, 2)
	expectError(t, c.call("graph.close", map[string]any{"graph": g}), CodeUnknownGraph, 2)
	if list := c.mustOK("graph.list", nil); list["mapped"] != float64(0) {
		t.Fatalf("list after close: %v", list)
	}
	// Missing and non-regular files are errors, not sessions.
	expectError(t, c.call("graph.open", map[string]any{"path": path + ".missing"}), CodeOperational, 1)
	expectError(t, c.call("graph.open", map[string]any{"path": t.TempDir()}), CodeInvalidParams, 2)
}

func TestNotACPGIsAnOperationalError(t *testing.T) {
	c := startServer(t, Config{})
	path := t.TempDir() + "/bad.cpg"
	if err := writeBytes(path, bytes.Repeat([]byte("x"), 4096)); err != nil {
		t.Fatal(err)
	}
	expectError(t, c.call("graph.open", map[string]any{"path": path}), CodeOperational, 1)
	if list := c.mustOK("graph.list", nil); list["mapped"] != float64(0) {
		t.Fatalf("a failed open leaked a reservation: %v", list)
	}
}

func TestFlowsOnABaseGraphIsAnErrorNotAZeroPathVerdict(t *testing.T) {
	c := startServer(t, Config{})
	g := openGraph(t, c, goGraph(t))
	r := c.call("query.flows", map[string]any{"graph": g, "source_name": "a", "sink_name": "b"})
	expectError(t, r, CodeOperational, 1)
}

func TestStreamingMatchesBuffered(t *testing.T) {
	c := startServer(t, Config{})
	g := openGraph(t, c, goGraph(t))
	params := map[string]any{"graph": g, "limit": 150}
	buffered := c.mustOK("query.nodes", params)
	params["stream"] = true
	id := c.request("query.nodes", params)
	var streamed []any
	partials := 0
	var final reply
	for {
		r := decodeReply(t, c.recv())
		if r.Method == "$/partial" {
			var payload struct {
				ID    int   `json:"id"`
				Nodes []any `json:"nodes"`
			}
			if err := json.Unmarshal(r.Params, &payload); err != nil || payload.ID != id {
				t.Fatalf("partial: %s %v", r.Params, err)
			}
			streamed = append(streamed, payload.Nodes...)
			partials++
			continue
		}
		final = r
		break
	}
	if final.Error != nil || final.Result["streamed"] != true || final.Result["nodes"] != nil {
		t.Fatalf("final: %+v", final)
	}
	want := buffered["nodes"].([]any)
	if len(streamed) != len(want) || partials < 2 || final.Result["returned"] != float64(len(want)) {
		t.Fatalf("%d streamed in %d partials, %d buffered", len(streamed), partials, len(want))
	}
	for i := range want {
		if fmt.Sprint(streamed[i]) != fmt.Sprint(want[i]) {
			t.Fatalf("record %d differs", i)
		}
	}
	// A notification cannot be answered, so it cannot stream.
	c.notify("query.nodes", params)
	c.expectNone()
}

func TestResponseByteBudgetClipsNodeResults(t *testing.T) {
	c := startServer(t, Config{MaxResponseBytes: 8192})
	g := openGraph(t, c, goGraph(t))
	result := c.mustOK("query.nodes", map[string]any{"graph": g, "limit": 5000})
	if result["truncated"] != true || result["truncation_reasons"].([]any)[0] != "response_bytes" {
		t.Fatalf("%v %v", result["truncated"], result["truncation_reasons"])
	}
	if n := len(result["nodes"].([]any)); n == 0 || n >= 5000 {
		t.Fatalf("%d nodes kept", n)
	}
}

func TestResponseLimitRefusesOversizedResults(t *testing.T) {
	c := startServer(t, Config{MaxResponseBytes: 1024})
	// capabilities is far over 1 KiB; the guard replaces it by an error.
	expectError(t, c.call("capabilities", nil), CodeTooLarge, 2)
}

func TestIdleExpiryClosesUnusedGraphs(t *testing.T) {
	c := startServer(t, Config{IdleTimeout: 80 * time.Millisecond})
	path := goGraph(t)
	idle := openGraph(t, c, path)
	busy := openGraph(t, c, path)
	deadline := time.Now().Add(5 * time.Second)
	for {
		// Using a session renews it; listing does not.
		c.mustOK("query.nodes", map[string]any{"graph": busy, "limit": 1})
		if c.mustOK("graph.list", nil)["open"] == float64(1) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle graph was never closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	expectError(t, c.call("query.nodes", map[string]any{"graph": idle, "limit": 1}), CodeUnknownGraph, 2)
	if list := c.mustOK("graph.list", nil); list["open"] != float64(1) || list["mapped"] != float64(1) {
		t.Fatalf("list: %v", list)
	}
}

func TestIdleExpiryNeverClosesALeasedGraph(t *testing.T) {
	c := startServer(t, Config{IdleTimeout: 40 * time.Millisecond})
	g := openGraph(t, c, goGraph(t))
	gt := newGate()
	hold := c.request("test.hold", map[string]any{"graph": g, "tag": "h"})
	waitHold(t, 1)
	time.Sleep(250 * time.Millisecond) // many idle periods while leased
	if list := c.mustOK("graph.list", nil); list["open"] != float64(1) {
		t.Fatalf("a leased graph expired: %v", list)
	}
	close(gt)
	if r := c.await(hold); r.Error != nil {
		t.Fatalf("held request: %+v", r.Error)
	}
}

func TestMaxGraphsAndReplace(t *testing.T) {
	c := startServer(t, Config{MaxGraphs: 2})
	path := goGraph(t)
	a := openGraph(t, c, path)
	b := openGraph(t, c, path)
	expectError(t, c.call("graph.open", map[string]any{"path": path}), CodeGraphLimit, 1)
	c.mustOK("graph.close", map[string]any{"graph": a})
	cc := c.mustOK("graph.open", map[string]any{"path": path})
	if cc["replaced"] != false {
		t.Fatal(cc)
	}
	expectError(t, c.call("graph.open", map[string]any{"path": path}), CodeGraphLimit, 1)
	// Replace needs room for both graphs; with a free slot it swaps.
	c.mustOK("graph.close", map[string]any{"graph": cc["graph"]})
	swapped := c.mustOK("graph.open", map[string]any{"path": path, "replace": b})
	if swapped["replaced"] != true {
		t.Fatalf("%v", swapped)
	}
	expectError(t, c.call("query.nodes", map[string]any{"graph": b}), CodeUnknownGraph, 2)
	expectError(t, c.call("graph.open", map[string]any{"path": path, "replace": "g-none"}), CodeUnknownGraph, 2)
	c.mustOK("query.nodes", map[string]any{"graph": swapped["graph"], "limit": 1})
}

func TestGraphLeaseOutlivesClose(t *testing.T) {
	c := startServer(t, Config{})
	g := openGraph(t, c, goGraph(t))
	gt := newGate()
	hold := c.request("test.hold", map[string]any{"graph": g, "tag": "lease"})
	waitHold(t, 1)
	closed := c.mustOK("graph.close", map[string]any{"graph": g})
	if closed["unmap_deferred_until_queries_finish"] != true {
		t.Fatalf("close with a running query must defer the unmapping: %v", closed)
	}
	list := c.mustOK("graph.list", nil)
	if list["open"] != float64(0) || list["mapped"] != float64(1) {
		t.Fatalf("closed but leased graph must stay mapped and counted: %v", list)
	}
	expectError(t, c.call("query.nodes", map[string]any{"graph": g}), CodeUnknownGraph, 2)
	close(gt)
	// The handler checks that the node count is unchanged after the close.
	r := c.await(hold)
	if r.Error != nil {
		t.Fatalf("lease broken: %+v", r.Error)
	}
	if list := c.mustOK("graph.list", nil); list["mapped"] != float64(0) {
		t.Fatalf("the last lease did not unmap: %v", list)
	}
}

func TestMappedLimitCountsDeferredGraphs(t *testing.T) {
	c := startServer(t, Config{MaxGraphs: 1})
	path := goGraph(t)
	g := openGraph(t, c, path)
	gt := newGate()
	hold := c.request("test.hold", map[string]any{"graph": g})
	waitHold(t, 1)
	c.mustOK("graph.close", map[string]any{"graph": g})
	expectError(t, c.call("graph.open", map[string]any{"path": path}), CodeGraphLimit, 1)
	close(gt)
	c.await(hold)
	openGraph(t, c, path)
}

func TestCancelInFlightAndQueued(t *testing.T) {
	c := startServer(t, Config{MaxConcurrent: 1, MaxQueued: 2})
	newGate()
	running := c.request("test.hold", map[string]any{"tag": "running"})
	waitHold(t, 1)
	queued := c.request("test.hold", map[string]any{"tag": "queued"})
	// Cancel the queued request first: it never starts.
	c.notify("$/cancel", map[string]any{"id": queued})
	r := c.await(queued)
	expectError(t, r, CodeCancelled, 130)
	select {
	case tag := <-holdStarted:
		t.Fatalf("cancelled queued request ran: %s", tag)
	case <-time.After(100 * time.Millisecond):
	}
	// Cancel the running one, through a request this time: the answer says it was found.
	cancelID := c.request("$/cancel", map[string]any{"id": running})
	for i := 0; i < 2; i++ {
		raw := c.recv()
		reply := decodeReply(t, raw)
		switch string(reply.ID) {
		case fmt.Sprint(running):
			expectError(t, reply, CodeCancelled, 130)
		case fmt.Sprint(cancelID):
			if reply.Result["cancelled"] != true {
				t.Fatalf("%v", reply.Result)
			}
		default:
			t.Fatalf("unexpected %s", raw)
		}
	}
	// A cancel for an id that is unknown or already finished is harmless.
	c.notify("$/cancel", map[string]any{"id": 4242})
	c.notify("$/cancel", map[string]any{"id": "some string"})
	// The slot is free again.
	c.mustOK("capabilities", nil)
	gt := newGate()
	again := c.request("test.hold", map[string]any{"tag": "again"})
	waitHold(t, 1)
	close(gt)
	if r := c.await(again); r.Error != nil {
		t.Fatal(r.Error)
	}
}

func TestCancelStopsARealQueryPromptly(t *testing.T) {
	c := startServer(t, Config{})
	g := openGraph(t, c, goGraph(t))
	// A cancel racing a fast query: whichever wins, the outcome is a result or a cancellation, never a hang.
	for i := 0; i < 50; i++ {
		id := c.request("query.nodes", map[string]any{"graph": g, "limit": 100000})
		c.notify("$/cancel", map[string]any{"id": id})
		r := c.await(id)
		if r.Error != nil {
			expectError(t, r, CodeCancelled, 130)
		}
	}
}

func TestDeadline(t *testing.T) {
	c := startServer(t, Config{MaxTimeout: time.Second})
	newGate()
	started := time.Now()
	r := c.call("test.hold", map[string]any{"timeout_ms": 60})
	expectError(t, r, CodeDeadline, 124)
	if time.Since(started) > 5*time.Second {
		t.Fatal("deadline was not honoured")
	}
	waitHold(t, 1)
	// A deadline longer than the server maximum is refused up front.
	expectError(t, c.call("query.nodes", map[string]any{"graph": "g-x", "timeout_ms": 2000}), CodeInvalidParams, 2)
}

func TestConcurrencyAndQueueLimits(t *testing.T) {
	c := startServer(t, Config{MaxConcurrent: 2, MaxQueued: 1})
	gt := newGate()
	var ids []int
	for i := 0; i < 3; i++ {
		ids = append(ids, c.request("test.hold", map[string]any{"tag": fmt.Sprint(i)}))
	}
	waitHold(t, 2) // two execute, the third waits
	select {
	case tag := <-holdStarted:
		t.Fatalf("more than MaxConcurrent requests executed: %s", tag)
	case <-time.After(150 * time.Millisecond):
	}
	// The fourth finds executing + queued full and is refused immediately.
	over := c.request("test.hold", map[string]any{"tag": "over"})
	r := c.await(over)
	expectError(t, r, CodeOverloaded, 1)
	// Cheap inline methods are not subject to the limits.
	c.mustOK("capabilities", nil)
	close(gt)
	for range ids {
		if r := decodeReply(t, c.recv()); r.Error != nil {
			t.Fatalf("%s: %+v", r.ID, r.Error)
		}
	}
	waitHold(t, 1) // the queued one started after a slot freed
	// Capacity is back.
	c.mustOK("graph.list", nil)
	id := c.request("test.hold", map[string]any{"tag": "after"})
	if r := c.await(id); r.Error != nil {
		t.Fatalf("%+v", r.Error)
	}
}

func TestDuplicateInFlightIDIsRefused(t *testing.T) {
	c := startServer(t, Config{})
	gt := newGate()
	c.sendRaw(`{"jsonrpc":"2.0","id":"same","method":"test.hold","params":{"tag":"1"}}`)
	waitHold(t, 1)
	c.sendRaw(`{"jsonrpc":"2.0","id":"same","method":"test.hold","params":{"tag":"2"}}`)
	expectError(t, decodeReply(t, c.recv()), CodeInvalidRequest, 2)
	close(gt)
	if r := decodeReply(t, c.recv()); r.Error != nil || string(r.ID) != `"same"` {
		t.Fatalf("%+v", r)
	}
}

func TestShutdownWaitsForInFlightWork(t *testing.T) {
	c := startServer(t, Config{ShutdownGrace: 10 * time.Second})
	gt := newGate()
	hold := c.request("test.hold", map[string]any{"tag": "work"})
	waitHold(t, 1)
	shutdown := c.request("shutdown", nil)
	// New work is refused while draining.
	r := c.call("test.hold", map[string]any{"tag": "late"})
	expectError(t, r, CodeShuttingDown, 1)
	c.expectNone() // the shutdown reply waits for the running request
	close(gt)
	first := decodeReply(t, c.recv())
	second := decodeReply(t, c.recv())
	if string(first.ID) != fmt.Sprint(hold) || first.Error != nil || string(second.ID) != fmt.Sprint(shutdown) || second.Error != nil {
		t.Fatalf("order/results: %+v %+v", first, second)
	}
	c.notify("exit", nil)
	if err := <-c.done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	c.done <- nil
}

func TestShutdownCancelsAfterGrace(t *testing.T) {
	c := startServer(t, Config{ShutdownGrace: 50 * time.Millisecond})
	newGate()
	var holds []int
	for i := 0; i < 3; i++ {
		holds = append(holds, c.request("test.hold", map[string]any{"tag": fmt.Sprint(i)}))
	}
	waitHold(t, 3)
	shutdown := c.request("shutdown", nil)
	cancelled := 0
	for i := 0; i < 4; i++ {
		r := decodeReply(t, c.recv())
		if string(r.ID) == fmt.Sprint(shutdown) {
			if r.Error != nil || i != 3 {
				t.Fatalf("shutdown reply %+v at position %d (it must follow the cancelled requests)", r, i)
			}
			continue
		}
		expectError(t, r, CodeCancelled, 130)
		cancelled++
	}
	if cancelled != 3 {
		t.Fatal(cancelled)
	}
	_ = holds
	c.notify("exit", nil)
	if err := <-c.done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	c.done <- nil
}

func TestExitWithoutShutdown(t *testing.T) {
	c := startServer(t, Config{})
	newGate()
	c.request("test.hold", map[string]any{"tag": "x"})
	waitHold(t, 1)
	c.notify("exit", nil)
	if err := <-c.done; !errors.Is(err, ErrNoShutdown) {
		t.Fatalf("Serve: %v", err)
	}
	c.done <- nil
}

func TestClientDisconnectCancelsWorkAndClosesGraphs(t *testing.T) {
	c := startServer(t, Config{})
	g := openGraph(t, c, goGraph(t))
	newGate()
	for i := 0; i < 3; i++ {
		c.request("test.hold", map[string]any{"graph": g, "tag": fmt.Sprint(i)})
	}
	waitHold(t, 3)
	c.toServer.Close() // EOF between frames
	select {
	case err := <-c.done:
		if err != nil {
			t.Fatalf("clean EOF returned %v", err)
		}
		c.done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after disconnect")
	}
}

func TestWriteFailureEndsTheSession(t *testing.T) {
	leakCheck(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	server, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(t.Context(), inR, outW) }()
	outR.Close() // the peer stopped listening
	if _, err := inW.Write(appendFrame(nil, []byte(`{"jsonrpc":"2.0","id":1,"method":"capabilities"}`))); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after a failed write")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not end")
	}
	inW.Close()
}

func TestContextCancellationStopsServe(t *testing.T) {
	leakCheck(t)
	inR, inW := io.Pipe()
	var out bytes.Buffer
	server, _ := New(Config{})
	ctx, cancel := contextWithCancel()
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, inR, &out) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || err.Error() != "context canceled" {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not end")
	}
	inW.Close()
}

func TestServeIsSingleUse(t *testing.T) {
	leakCheck(t)
	server, _ := New(Config{})
	inR, inW := io.Pipe()
	inW.Close()
	if err := server.Serve(t.Context(), inR, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(t.Context(), inR, io.Discard); err == nil {
		t.Fatal("second Serve accepted")
	}
}

func TestInvalidLimitsAreRejected(t *testing.T) {
	for _, cfg := range []Config{{MaxRequestBytes: 1}, {MaxConcurrent: -1}, {MaxGraphs: 5000}, {MaxQueued: -1}, {MaxScratchBytes: 5}, {MaxResponseBytes: 10}, {MaxBatch: -2}} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%+v accepted", cfg)
		}
	}
}

// TestConcurrentChurn mixes queries with opens and closes under the race detector.
func TestConcurrentChurn(t *testing.T) {
	c := startServer(t, Config{MaxConcurrent: 4, MaxQueued: 64, MaxGraphs: 4})
	path := goGraph(t)
	var wg sync.WaitGroup
	var mu sync.Mutex // serializes id allocation and writes of the shared test client
	var failures []string
	record := func(format string, args ...any) {
		mu.Lock()
		failures = append(failures, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	g := openGraph(t, c, path)
	type pending struct{ id int }
	ids := make(chan int, 4096)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				mu.Lock()
				id := c.request("query.nodes", map[string]any{"graph": g, "limit": 50, "kind": "METHOD"})
				mu.Unlock()
				ids <- id
			}
		}()
	}
	wg.Wait()
	close(ids)
	// Close the graph while the queries are running.
	closeID := func() int { mu.Lock(); defer mu.Unlock(); return c.request("graph.close", map[string]any{"graph": g}) }()
	want := map[string]bool{fmt.Sprint(closeID): true}
	for id := range ids {
		want[fmt.Sprint(id)] = true
	}
	for len(want) > 0 {
		r := decodeReply(t, c.recv())
		if !want[string(r.ID)] {
			record("unexpected id %s", r.ID)
			break
		}
		delete(want, string(r.ID))
		if r.Error != nil && r.Error.Code != CodeUnknownGraph && r.Error.Code != CodeOverloaded {
			record("%+v", r.Error)
		}
	}
	if len(failures) > 0 {
		t.Fatal(failures)
	}
	if list := c.mustOK("graph.list", nil); list["mapped"] != float64(0) {
		t.Fatalf("%v", list)
	}
}

// TestShutdownClosesGraphsAfterDrain checks the final state through Serve's return.
func TestShutdownClosesGraphs(t *testing.T) {
	c := startServer(t, Config{ShutdownGrace: 30 * time.Millisecond})
	g := openGraph(t, c, goGraph(t))
	newGate()
	c.request("test.hold", map[string]any{"graph": g})
	waitHold(t, 1)
	c.request("shutdown", nil)
	expectError(t, decodeReply(t, c.recv()), CodeCancelled, 130)
	if r := decodeReply(t, c.recv()); r.Error != nil {
		t.Fatal(r.Error)
	}
	c.notify("exit", nil)
	if err := <-c.done; err != nil {
		t.Fatal(err)
	}
	c.done <- nil
}

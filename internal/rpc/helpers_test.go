package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"goern/frontend/golang"
)

// ---- test-only method used to hold a request in flight ----

// test.hold acquires a lease on params.graph (if given), announces itself on
// holdStarted and waits for the gate, the request context or its own deadline.
// It is registered here only; the production server has no such method.
var (
	holdStarted = make(chan string, 256)
	gateMu      sync.Mutex
	gate        = make(chan struct{})
)

func newGate() chan struct{} {
	gateMu.Lock()
	defer gateMu.Unlock()
	gate = make(chan struct{})
	return gate
}

func currentGate() chan struct{} {
	gateMu.Lock()
	defer gateMu.Unlock()
	return gate
}

func init() {
	methods["test.hold"] = methodSpec{admitted, func(k *call) (json.RawMessage, error) {
		var params struct {
			Graph     string `json:"graph"`
			Tag       string `json:"tag"`
			TimeoutMS int64  `json:"timeout_ms"`
		}
		if err := decodeParams(k.params, &params); err != nil {
			return nil, err
		}
		ctx, cancel, failure := k.timeoutContext(params.TimeoutMS, time.Minute)
		if failure != nil {
			return nil, failure
		}
		defer cancel()
		count := uint32(0)
		var held *lease
		if params.Graph != "" {
			var failure *Error
			if held, failure = k.conn.reg.acquire(params.Graph); failure != nil {
				return nil, failure
			}
			defer held.Release()
			count = held.Store().NodeCount()
		}
		holdStarted <- params.Tag
		select {
		case <-currentGate():
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if held != nil && held.Store().NodeCount() != count {
			return nil, fmt.Errorf("graph was unmapped under a lease: %d != %d", held.Store().NodeCount(), count)
		}
		return marshalResult(map[string]any{"tag": params.Tag, "nodes": count})
	}}
}

// ---- goroutine leak check ----

// leakCheck fails the test when goroutines started during it are still running
// after its cleanups. Register it before anything else so it runs last.
func leakCheck(t testing.TB) {
	before := runtime.NumGoroutine()
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for {
			if runtime.NumGoroutine() <= before {
				return
			}
			if time.Now().After(deadline) {
				buffer := make([]byte, 1<<20)
				buffer = buffer[:runtime.Stack(buffer, true)]
				t.Errorf("goroutine leak: %d before, %d after\n%s", before, runtime.NumGoroutine(), buffer)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}

// ---- client ----

type testClient struct {
	t        testing.TB
	toServer *io.PipeWriter
	messages chan json.RawMessage
	done     chan error
	nextID   int
}

func startServer(t testing.TB, cfg Config) *testClient {
	t.Helper()
	leakCheck(t)
	drainHold()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	server, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, toServer: inW, messages: make(chan json.RawMessage, 1024), done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		err := server.Serve(ctx, inR, outW)
		outW.Close()
		client.done <- err
	}()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		reader := newFrameReader(outR, 64<<20)
		for {
			body, err := reader.next()
			if err != nil {
				return
			}
			client.messages <- body
		}
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		select {
		case <-client.done:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return")
		}
		outR.Close()
		<-readerDone
	})
	return client
}

func (c *testClient) sendRaw(body string) {
	c.t.Helper()
	if _, err := c.toServer.Write(appendFrame(nil, []byte(body))); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

func (c *testClient) sendJSON(value any) {
	c.t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		c.t.Fatal(err)
	}
	c.sendRaw(string(encoded))
}

// request sends a request with a fresh numeric id and returns that id.
func (c *testClient) request(method string, params any) int {
	c.t.Helper()
	c.nextID++
	message := map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method}
	if params != nil {
		message["params"] = params
	}
	c.sendJSON(message)
	return c.nextID
}

func (c *testClient) notify(method string, params any) {
	c.t.Helper()
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		message["params"] = params
	}
	c.sendJSON(message)
}

func (c *testClient) recv() json.RawMessage {
	c.t.Helper()
	select {
	case message := <-c.messages:
		return message
	case <-time.After(15 * time.Second):
		c.t.Fatal("timed out waiting for a message")
		return nil
	}
}

func (c *testClient) expectNone() {
	c.t.Helper()
	select {
	case message := <-c.messages:
		c.t.Fatalf("unexpected message %s", message)
	case <-time.After(150 * time.Millisecond):
	}
}

type reply struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result map[string]any  `json:"result"`
	Error  *Error          `json:"error"`
}

func decodeReply(t testing.TB, raw json.RawMessage) reply {
	t.Helper()
	var r reply
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("invalid response %s: %v", raw, err)
	}
	return r
}

// call sends a request and returns its response, skipping partial notifications.
func (c *testClient) call(method string, params any) reply {
	c.t.Helper()
	id := c.request(method, params)
	return c.await(id)
}

func (c *testClient) await(id int) reply {
	c.t.Helper()
	for {
		r := decodeReply(c.t, c.recv())
		if r.Method != "" {
			continue
		}
		if string(r.ID) != fmt.Sprint(id) {
			c.t.Fatalf("response for id %s, want %d", r.ID, id)
		}
		return r
	}
}

func (c *testClient) mustOK(method string, params any) map[string]any {
	c.t.Helper()
	r := c.call(method, params)
	if r.Error != nil {
		c.t.Fatalf("%s: %v", method, r.Error)
	}
	return r.Result
}

func expectError(t testing.TB, r reply, code, exit int) {
	t.Helper()
	if r.Error == nil {
		t.Fatalf("want error %d, got result %v", code, r.Result)
	}
	if r.Error.Code != code || r.Error.Data.ExitCode != exit {
		t.Fatalf("error %+v, want code %d exit %d", r.Error, code, exit)
	}
}

func waitHold(t testing.TB, n int) []string {
	t.Helper()
	var tags []string
	for len(tags) < n {
		select {
		case tag := <-holdStarted:
			tags = append(tags, tag)
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d held requests started", len(tags), n)
		}
	}
	return tags
}

func drainHold() {
	for {
		select {
		case <-holdStarted:
		default:
			return
		}
	}
}

// ---- fixtures ----

// goGraph writes a base Go graph (no data-flow overlay) and returns its path.
func goGraph(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "sample.go")
	var body strings.Builder
	body.WriteString("package sample\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&body, "func Handler%d(input string) string {\n\tvalue := input + \"!\"\n\treturn value\n}\n", i)
	}
	if err := os.WriteFile(source, []byte(body.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _, err := golang.Parse(context.Background(), source, golang.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(root, "sample.cpg")
	if err := store.Save(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func openGraph(t testing.TB, c *testClient, path string) string {
	t.Helper()
	return c.mustOK("graph.open", map[string]any{"path": path})["graph"].(string)
}

func writeBytes(path string, data []byte) error { return os.WriteFile(path, data, 0o600) }

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

// Package rpc implements the Goern JSON-RPC 2.0 server (plan section 11.3).
//
// Transport: a byte stream (stdin/stdout for "goern rpc") carrying LSP-style
// Content-Length framed messages; see frame.go. Methods are listed in
// methods.go and specified in docs/rpc.md.
//
// Resource model, all bounded by Config:
//   - request and response bytes per message, JSON batch size;
//   - at most MaxConcurrent requests execute and at most MaxQueued wait; a
//     request beyond that is answered at once with CodeOverloaded, so the
//     number of goroutines is bounded by MaxConcurrent+MaxQueued+O(1);
//   - at most MaxGraphs snapshots are mapped; each is reference counted, so a
//     graph.close, idle expiry or shutdown never unmaps memory a running query
//     reads (the unmapping waits for the last lease);
//   - per-request scratch (taint search reservation) and wall-clock deadlines.
package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Config holds the server limits. Zero values select the defaults shown.
type Config struct {
	Version          string
	MaxRequestBytes  int64         // 1 MiB: largest frame body accepted
	MaxResponseBytes int64         // 16 MiB: largest response body, and total bytes of one streamed result
	MaxConcurrent    int           // min(GOMAXPROCS, 4): requests executing at once
	MaxQueued        int           // 16: requests admitted but waiting for a slot
	MaxBatch         int           // 32: requests in one batch
	MaxGraphs        int           // 8: mapped snapshots, counting closed ones that a query still holds
	IdleTimeout      time.Duration // 10m: an unleased graph unused for this long is closed; negative disables
	MaxScratchBytes  int64         // 128 MiB: per-request taint scratch cap
	MaxTimeout       time.Duration // 10m: largest per-request deadline a client may ask for
	ShutdownGrace    time.Duration // 5s: how long shutdown lets in-flight requests finish before cancelling them
	// Capabilities returns the command-line capabilities document, embedded
	// under "core" in the capabilities result. Optional.
	Capabilities func() (json.RawMessage, error)
}

func (c Config) withDefaults() (Config, error) {
	def := func(value *int64, fallback int64) {
		if *value == 0 {
			*value = fallback
		}
	}
	def(&c.MaxRequestBytes, 1<<20)
	def(&c.MaxResponseBytes, 16<<20)
	def(&c.MaxScratchBytes, 128<<20)
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = min(runtime.GOMAXPROCS(0), 4)
	}
	if c.MaxQueued == 0 {
		c.MaxQueued = 16
	}
	if c.MaxBatch == 0 {
		c.MaxBatch = 32
	}
	if c.MaxGraphs == 0 {
		c.MaxGraphs = 8
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 10 * time.Minute
	}
	if c.MaxTimeout == 0 {
		c.MaxTimeout = 10 * time.Minute
	}
	if c.ShutdownGrace == 0 {
		c.ShutdownGrace = 5 * time.Second
	}
	switch {
	case c.MaxRequestBytes < 64 || c.MaxRequestBytes > 1<<30,
		c.MaxResponseBytes < 1024 || c.MaxResponseBytes > 1<<30,
		c.MaxConcurrent < 1 || c.MaxConcurrent > 1024,
		c.MaxQueued < 0 || c.MaxQueued > 1<<16,
		c.MaxBatch < 1 || c.MaxBatch > 1024,
		c.MaxGraphs < 1 || c.MaxGraphs > 1024,
		c.MaxScratchBytes < 1024,
		c.MaxTimeout <= 0, c.ShutdownGrace < 0:
		return c, errors.New("rpc: invalid limit")
	}
	return c, nil
}

// ErrNoShutdown is returned by Serve when the client sent exit without shutdown.
var ErrNoShutdown = errors.New("rpc: exit without shutdown")

// Server is one JSON-RPC server. Serve may be called once.
type Server struct {
	cfg    Config
	served atomic.Bool
}

// New validates the configuration.
func New(cfg Config) (*Server, error) {
	resolved, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	return &Server{cfg: resolved}, nil
}

// Limits returns the effective limits.
func (s *Server) Limits() Config { return s.cfg }

type frameItem struct {
	body []byte
	err  error
}

// conn is the state of one Serve call.
type conn struct {
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc
	reg    *registry

	writeMu  sync.Mutex
	out      io.Writer
	writeErr error

	slots      chan struct{}
	pending    atomic.Int64 // admitted, unfinished (executing + queued); freed before the reply is sent
	unanswered atomic.Int64 // admitted and not yet replied to; shutdown drains this
	wg         sync.WaitGroup

	mu            sync.Mutex
	inflight      map[string]context.CancelFunc
	shuttingDown  bool
	shutdownDone  chan struct{} // closed when drained; nil until shutdown starts
	exitCh        chan struct{}
	exitOnce      sync.Once
	sawShutdown   bool
	notifications int
}

// Serve reads framed requests from in and writes framed responses to out until
// the client sends exit, closes the input, the context ends or the transport
// fails. It returns nil after shutdown+exit or after a clean end of input, and
// ErrNoShutdown after exit without shutdown. On return no goroutine started
// by Serve is running (the reader goroutine is released by closing in when it
// implements io.Closer, which Serve does; a blocking file descriptor can keep it in Read for up to one more input byte or EOF), every request has been cancelled
// and drained, and every graph is closed.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if !s.served.CompareAndSwap(false, true) {
		return errors.New("rpc: Serve was already called")
	}
	base, cancel := context.WithCancel(ctx)
	c := &conn{cfg: s.cfg, ctx: base, cancel: cancel, out: out,
		reg:      newRegistry(s.cfg.MaxGraphs, s.cfg.IdleTimeout),
		slots:    make(chan struct{}, s.cfg.MaxConcurrent),
		inflight: map[string]context.CancelFunc{}, exitCh: make(chan struct{})}
	if s.cfg.IdleTimeout > 0 {
		c.wg.Add(1)
		go c.janitor()
	}
	frames := make(chan frameItem)
	readerDone := make(chan struct{})
	reader := newFrameReader(in, s.cfg.MaxRequestBytes)
	go func() {
		defer close(readerDone)
		for {
			body, err := reader.next()
			select {
			case frames <- frameItem{body, err}:
			case <-base.Done():
				return
			}
			var tooLarge errTooLarge
			if err != nil && !errors.As(err, &tooLarge) {
				return
			}
		}
	}()
	result := c.loop(frames)
	// Teardown: cancel everything, wait for handlers, then unmap graphs.
	cancel()
	c.waitForHandlers(out)
	c.reg.closeAll()
	if closer, ok := in.(io.Closer); ok {
		_ = closer.Close()
		// Closing unblocks a pipe or socket read at once. A blocking file
		// descriptor (a child's inherited stdin) may keep the reader inside Read
		// until the next byte or EOF; that single goroutine holds no resources,
		// so Serve does not wait for it beyond a short grace.
		select {
		case <-readerDone:
		case <-time.After(time.Second):
		}
	}
	c.writeMu.Lock()
	writeErr := c.writeErr
	c.writeMu.Unlock()
	if result == nil && writeErr != nil {
		result = writeErr
	}
	return result
}

func (c *conn) loop(frames <-chan frameItem) error {
	for {
		// exit has priority over input that is already queued behind it.
		select {
		case <-c.exitCh:
			c.mu.Lock()
			shutdown := c.sawShutdown
			c.mu.Unlock()
			if shutdown {
				return nil
			}
			return ErrNoShutdown
		default:
		}
		select {
		case <-c.ctx.Done():
			c.mu.Lock()
			shutdown := c.sawShutdown
			c.mu.Unlock()
			if err := c.writeFailure(); err != nil {
				return err
			}
			if shutdown {
				return nil
			}
			return c.ctx.Err()
		case <-c.exitCh:
			c.mu.Lock()
			shutdown := c.sawShutdown
			c.mu.Unlock()
			if shutdown {
				return nil
			}
			return ErrNoShutdown
		case item := <-frames:
			if item.err != nil {
				var tooLarge errTooLarge
				switch {
				case errors.Is(item.err, io.EOF):
					return nil
				case errors.As(item.err, &tooLarge):
					c.send(response{Err: newError(CodeTooLarge, 2, "too_large", "request of %d bytes exceeds the %d byte limit", tooLarge.declared, c.cfg.MaxRequestBytes)}.marshal())
					continue
				case errors.Is(item.err, ErrFrame):
					c.send(response{Err: newError(CodeParse, 2, "usage", "%v", item.err)}.marshal())
					return item.err
				default:
					return item.err
				}
			}
			c.dispatchFrame(item.body)
		}
	}
}

func (c *conn) writeFailure() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeErr
}

// janitor closes graphs that have idled past their lifetime.
func (c *conn) janitor() {
	defer c.wg.Done()
	interval := min(max(c.cfg.IdleTimeout/4, 5*time.Millisecond), 30*time.Second)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.reg.expire()
		}
	}
}

// send frames and writes one message. A failed write ends the session: the
// peer is gone, so every request is cancelled.
func (c *conn) send(body []byte) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writeErr != nil {
		return
	}
	if _, err := c.out.Write(appendFrame(make([]byte, 0, len(body)+32), body)); err != nil {
		c.writeErr = fmt.Errorf("rpc: write: %w", err)
		c.cancel()
	}
}

// emit sends a $/partial notification for a streaming request.
func (c *conn) emit(id json.RawMessage, field string, items [][]byte) {
	var body []byte
	body = append(body, `{"jsonrpc":"2.0","method":"$/partial","params":{"id":`...)
	body = append(body, id...)
	body = append(body, `,"`...)
	body = append(body, field...)
	body = append(body, `":[`...)
	for i, item := range items {
		if i > 0 {
			body = append(body, ',')
		}
		body = append(body, item...)
	}
	body = append(body, "]}}"...)
	c.send(body)
}

// finish sends one response, replacing it with an error if it exceeds the response limit.
func (c *conn) finish(r response) []byte {
	body := r.marshal()
	if int64(len(body)) > c.cfg.MaxResponseBytes {
		body = response{ID: r.ID, Err: newError(CodeTooLarge, 2, "too_large",
			"the response is %d bytes, over the %d byte limit; narrow the request", len(body), c.cfg.MaxResponseBytes)}.marshal()
	}
	return body
}

func (c *conn) dispatchFrame(body []byte) {
	parsed := decode(body, c.cfg.MaxBatch)
	if parsed.fatal != nil {
		c.send(parsed.fatal.marshal())
		return
	}
	if !parsed.batch {
		c.handle(parsed.requests[0], func(r response) { c.send(c.finish(r)) })
		return
	}
	collector := &batchCollector{conn: c}
	expected := 0
	for _, r := range parsed.requests {
		if !r.notification() || r.invalid != nil {
			expected++
		}
	}
	if expected == 0 {
		for _, r := range parsed.requests {
			c.handle(r, func(response) {})
		}
		return
	}
	collector.remaining.Store(int64(expected))
	collector.responses = make([][]byte, 0, expected)
	for _, r := range parsed.requests {
		c.handle(r, collector.reply)
	}
}

type batchCollector struct {
	conn      *conn
	mu        sync.Mutex
	responses [][]byte
	remaining atomic.Int64
}

func (b *batchCollector) reply(r response) {
	body := b.conn.finish(r)
	b.mu.Lock()
	b.responses = append(b.responses, body)
	b.mu.Unlock()
	if b.remaining.Add(-1) != 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []byte{'['}
	for i, item := range b.responses {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, item...)
	}
	out = append(out, ']')
	if int64(len(out)) > b.conn.cfg.MaxResponseBytes {
		out = response{Err: newError(CodeTooLarge, 2, "too_large", "the batch response is over the %d byte limit", b.conn.cfg.MaxResponseBytes)}.marshal()
	}
	b.conn.send(out)
}

// idKey is the in-flight table key for a request id.
func idKey(id json.RawMessage) string { return string(id) }

func (c *conn) handle(r request, reply func(response)) {
	if r.invalid != nil {
		reply(response{ID: r.ID, Err: r.invalid})
		return
	}
	spec, found := methods[r.Method]
	respond := func(result json.RawMessage, err *Error) {
		if r.notification() {
			return
		}
		reply(response{ID: r.ID, Result: result, Err: err})
	}
	if !found {
		respond(nil, newError(CodeMethodNotFound, 2, "usage", "method %q not found", r.Method))
		return
	}
	switch spec.mode {
	case inline:
		result, err := c.run(c.ctx, spec, r, nil)
		respond(result, err)
	case lifecycle:
		if r.Method == "shutdown" {
			c.beginShutdown()
			if r.notification() {
				return
			}
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				select {
				case <-c.shutdownDone:
					reply(response{ID: r.ID, Result: json.RawMessage("null")})
				case <-c.ctx.Done():
					reply(response{ID: r.ID, Err: classify(c.ctx, c.ctx.Err())})
				}
			}()
			return
		}
		c.exitOnce.Do(func() { close(c.exitCh) })
		respond(json.RawMessage("null"), nil)
	case admitted:
		c.mu.Lock()
		shutting := c.shuttingDown
		c.mu.Unlock()
		if shutting {
			respond(nil, newError(CodeShuttingDown, 1, "shutting_down", "the server is shutting down"))
			return
		}
		if c.pending.Add(1) > int64(c.cfg.MaxConcurrent+c.cfg.MaxQueued) {
			c.pending.Add(-1)
			respond(nil, newError(CodeOverloaded, 1, "overloaded", "%d requests are executing or queued; retry later", c.cfg.MaxConcurrent+c.cfg.MaxQueued))
			return
		}
		ctx, cancel := context.WithCancel(c.ctx)
		key := idKey(r.ID)
		c.mu.Lock()
		if r.notification() {
			// A notification has no id to cancel by, but shutdown must still reach it.
			c.notifications++
			key = fmt.Sprintf("notification-%d", c.notifications)
		}
		_, dup := c.inflight[key]
		if !dup {
			c.inflight[key] = cancel
		}
		c.mu.Unlock()
		if dup {
			cancel()
			c.pending.Add(-1)
			respond(nil, newError(CodeInvalidRequest, 2, "usage", "request id %s is already in flight", r.ID))
			return
		}
		c.unanswered.Add(1)
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			var result json.RawMessage
			var failure *Error
			select {
			case c.slots <- struct{}{}:
				result, failure = c.run(ctx, spec, r, c.stream(r))
				<-c.slots
			case <-ctx.Done():
				failure = classify(ctx, ctx.Err())
			}
			c.mu.Lock()
			delete(c.inflight, key)
			c.mu.Unlock()
			cancel()
			c.pending.Add(-1)
			respond(result, failure)
			c.unanswered.Add(-1)
		}()
	}
}

// stream returns the emitter of a request.
func (c *conn) stream(r request) func(field string, items [][]byte) {
	if r.notification() {
		return nil
	}
	return func(field string, items [][]byte) { c.emit(r.ID, field, items) }
}

// run executes a handler, converting panics and errors to protocol errors.
func (c *conn) run(ctx context.Context, spec methodSpec, r request, emit func(string, [][]byte)) (result json.RawMessage, failure *Error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result, failure = nil, newError(CodeInternal, 1, "internal", "internal error in %s: %v", r.Method, recovered)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, classify(ctx, err)
	}
	value, err := spec.handler(&call{ctx: ctx, conn: c, params: r.Params, id: r.ID, emit: emit})
	if err != nil {
		return nil, classify(ctx, err)
	}
	return value, nil
}

// cancelRequest cancels the in-flight request with this id. An unknown id is
// ignored: the request may have finished already.
func (c *conn) cancelRequest(id json.RawMessage) bool {
	c.mu.Lock()
	cancel, found := c.inflight[idKey(id)]
	c.mu.Unlock()
	if found {
		cancel()
	}
	return found
}

// beginShutdown stops admission and starts draining once.
func (c *conn) beginShutdown() {
	c.mu.Lock()
	c.sawShutdown = true
	if c.shuttingDown {
		c.mu.Unlock()
		return
	}
	c.shuttingDown = true
	c.shutdownDone = make(chan struct{})
	done := c.shutdownDone
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer close(done)
		grace := time.NewTimer(c.cfg.ShutdownGrace)
		defer grace.Stop()
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		cancelled := false
		for c.unanswered.Load() > 0 {
			select {
			case <-c.ctx.Done():
				return
			case <-grace.C:
				if !cancelled {
					cancelled = true
					c.mu.Lock()
					for _, cancel := range c.inflight {
						cancel()
					}
					c.mu.Unlock()
				}
			case <-tick.C:
			}
		}
	}()
}

// waitForHandlers waits for every handler to return. A handler can only be
// stuck writing to a client that stopped reading; after the grace period the
// output is closed (when it can be) so that the write fails.
func (c *conn) waitForHandlers(out io.Writer) {
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	grace := time.NewTimer(max(c.cfg.ShutdownGrace, time.Second))
	defer grace.Stop()
	select {
	case <-done:
		return
	case <-grace.C:
	}
	if closer, ok := out.(io.Closer); ok {
		_ = closer.Close()
	}
	<-done
}

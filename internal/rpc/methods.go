package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/passes"
	"goern/query"
	"goern/query/taint"
)

type mode int

const (
	inline    mode = iota // cheap, runs on the reader goroutine
	admitted              // subject to the concurrency and queue limits
	lifecycle             // shutdown and exit
)

type methodSpec struct {
	mode    mode
	handler func(*call) (json.RawMessage, error)
}

// call is what a handler receives.
type call struct {
	ctx    context.Context
	conn   *conn
	params json.RawMessage
	id     json.RawMessage
	// emit sends a $/partial notification; nil for a notification request.
	emit func(field string, items [][]byte)
}

var methods map[string]methodSpec

func init() {
	methods = map[string]methodSpec{
		"capabilities":    {inline, handleCapabilities},
		"$/cancel":        {inline, handleCancel},
		"graph.close":     {inline, handleGraphClose},
		"graph.list":      {inline, handleGraphList},
		"graph.open":      {admitted, handleGraphOpen},
		"query.nodes":     {admitted, handleNodes},
		"query.neighbors": {admitted, handleNeighbors},
		"query.flows":     {admitted, handleFlows},
		"scan":            {admitted, handleScan},
		"shutdown":        {lifecycle, nil},
		"exit":            {lifecycle, nil},
	}
}

func methodNames() []string {
	names := make([]string, 0, len(methods))
	for name := range methods {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func marshalResult(value any) (json.RawMessage, error) {
	encoded, err := json.Marshal(value)
	return encoded, err
}

// timeoutContext applies a client deadline in milliseconds, validated against the server cap.
func (k *call) timeoutContext(milliseconds int64, fallback time.Duration) (context.Context, context.CancelFunc, *Error) {
	timeout := fallback
	if milliseconds != 0 {
		if milliseconds < 0 || time.Duration(milliseconds)*time.Millisecond > k.conn.cfg.MaxTimeout {
			return nil, nil, usageError("timeout_ms must be between 1 and %d", k.conn.cfg.MaxTimeout.Milliseconds())
		}
		timeout = time.Duration(milliseconds) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(k.ctx, min(timeout, k.conn.cfg.MaxTimeout))
	return ctx, cancel, nil
}

// ---- capabilities, cancellation, graph sessions ----

func handleCapabilities(k *call) (json.RawMessage, error) {
	var params struct{}
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	cfg := k.conn.cfg
	document := map[string]any{
		"protocol": map[string]any{
			"jsonrpc": "2.0", "framing": "Content-Length", "transport": "stdio",
			"version": cfg.Version, "go_version": runtime.Version(),
			"batch": true, "cancel": "$/cancel", "partial_results": "$/partial",
		},
		"methods": methodNames(),
		"limits": map[string]any{
			"max_request_bytes": cfg.MaxRequestBytes, "max_response_bytes": cfg.MaxResponseBytes,
			"max_concurrent": cfg.MaxConcurrent, "max_queued": cfg.MaxQueued, "max_batch": cfg.MaxBatch,
			"max_graphs": cfg.MaxGraphs, "idle_timeout_ms": cfg.IdleTimeout.Milliseconds(),
			"max_scratch_bytes": cfg.MaxScratchBytes, "max_timeout_ms": cfg.MaxTimeout.Milliseconds(),
			"shutdown_grace_ms": cfg.ShutdownGrace.Milliseconds(),
		},
		"errors": map[string]any{
			"parse_error": CodeParse, "invalid_request": CodeInvalidRequest, "method_not_found": CodeMethodNotFound,
			"invalid_params": CodeInvalidParams, "internal": CodeInternal, "operational": CodeOperational,
			"unsupported": CodeUnsupported, "deadline": CodeDeadline, "cancelled": CodeCancelled,
			"overloaded": CodeOverloaded, "too_large": CodeTooLarge, "unknown_graph": CodeUnknownGraph,
			"graph_limit": CodeGraphLimit, "shutting_down": CodeShuttingDown,
			"data": "every error has data.exit_code (2 usage, 3 unsupported, 124 deadline, 130 cancelled, otherwise 1) and data.kind",
		},
	}
	if cfg.Capabilities != nil {
		core, err := cfg.Capabilities()
		if err != nil {
			return nil, err
		}
		document["core"] = core
	}
	return marshalResult(document)
}

func handleCancel(k *call) (json.RawMessage, error) {
	var params struct {
		ID json.RawMessage `json:"id"`
	}
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	id := bytes.TrimSpace(params.ID)
	if len(id) == 0 || (id[0] != '"' && id[0] != '-' && (id[0] < '0' || id[0] > '9')) {
		return nil, usageError("id must be the string or number id of the request to cancel")
	}
	found := k.conn.cancelRequest(id)
	return marshalResult(map[string]bool{"cancelled": found})
}

func handleGraphOpen(k *call) (json.RawMessage, error) {
	var params struct {
		Path    string `json:"path"`
		Replace string `json:"replace"`
	}
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	if params.Path == "" {
		return nil, usageError("path is required")
	}
	path, err := filepath.Abs(params.Path)
	if err != nil {
		return nil, usageError("invalid path: %v", err)
	}
	// graph.Open validates regular files, but opening a FIFO would block first.
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, usageError("%s is not a regular file", path)
	}
	if params.Replace != "" {
		probe, failure := k.conn.reg.acquire(params.Replace)
		if failure != nil {
			return nil, failure
		}
		probe.Release()
	}
	if failure := k.conn.reg.reserve(); failure != nil {
		return nil, failure
	}
	store, err := graph.Open(path)
	if err == nil {
		err = k.ctx.Err()
		if err != nil {
			_ = store.Close()
		}
	}
	if err != nil {
		k.conn.reg.unreserve()
		return nil, err
	}
	opened, err := k.conn.reg.add(path, store)
	if err != nil {
		_ = store.Close()
		k.conn.reg.unreserve()
		return nil, err
	}
	replaced := false
	if params.Replace != "" {
		replaced, _ = k.conn.reg.close(params.Replace)
	}
	result := map[string]any{"graph": opened.id, "path": path, "mapped": opened.isMapped, "stats": opened.stats, "replaced": replaced}
	if provenance, err := passes.ReadProvenance(store); err == nil {
		result["dataflow"] = true
		result["passes"] = provenance.Passes
	} else {
		result["dataflow"] = false
	}
	return marshalResult(result)
}

func handleGraphClose(k *call) (json.RawMessage, error) {
	var params struct {
		Graph string `json:"graph"`
	}
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	found, deferred := k.conn.reg.close(params.Graph)
	if !found {
		return nil, newError(CodeUnknownGraph, 2, "unknown_graph", "graph %q is unknown, closed or expired after idling", params.Graph)
	}
	return marshalResult(map[string]bool{"closed": true, "unmap_deferred_until_queries_finish": deferred})
}

func handleGraphList(k *call) (json.RawMessage, error) {
	var params struct{}
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	open, mapped := k.conn.reg.counts()
	return marshalResult(map[string]any{"graphs": k.conn.reg.list(), "open": open, "mapped": mapped, "max": k.conn.cfg.MaxGraphs})
}

// ---- result collection ----

// collector gathers the records of one result under the response byte budget.
// Without streaming it builds the JSON array in a buffer, record by record (no
// intermediate slice of structures); with streaming it flushes batches of
// records as $/partial notifications and keeps only the batch.
type collector struct {
	k       *call
	field   string
	stream  bool
	buffer  bytes.Buffer
	batch   [][]byte
	budget  int64
	count   int
	clipped bool // a record did not fit the byte budget
}

const partialBatch = 64

// newCollector reserves slack for the envelope of the final result.
func newCollector(k *call, field string, stream bool) (*collector, *Error) {
	if stream && k.emit == nil {
		return nil, usageError("stream requires a request with an id")
	}
	c := &collector{k: k, field: field, stream: stream, budget: k.conn.cfg.MaxResponseBytes - 4096}
	if !stream {
		c.buffer.WriteByte('[')
	}
	return c, nil
}

// add reports whether the record was kept.
func (c *collector) add(record any) bool {
	encoded, err := json.Marshal(record)
	if err != nil || int64(len(encoded))+1 > c.budget {
		c.clipped = true
		return false
	}
	c.budget -= int64(len(encoded)) + 1
	c.count++
	if c.stream {
		c.batch = append(c.batch, encoded)
		if len(c.batch) == partialBatch {
			c.flush()
		}
		return true
	}
	if c.count > 1 {
		c.buffer.WriteByte(',')
	}
	c.buffer.Write(encoded)
	return true
}

func (c *collector) flush() {
	if len(c.batch) > 0 {
		c.k.emit(c.field, c.batch)
		c.batch = c.batch[:0]
	}
}

// finish returns the JSON array (nil when streamed).
func (c *collector) finish() json.RawMessage {
	if c.stream {
		c.flush()
		return nil
	}
	c.buffer.WriteByte(']')
	return json.RawMessage(c.buffer.Bytes())
}

// ---- node queries ----

type nodeRecord struct {
	Type            string        `json:"type"`
	ID              schema.NodeID `json:"id"`
	Kind            string        `json:"kind"`
	Name            string        `json:"name,omitempty"`
	FullName        string        `json:"full_name,omitempty"`
	Code            string        `json:"code,omitempty"`
	Filename        string        `json:"filename,omitempty"`
	Line            uint32        `json:"line,omitempty"`
	Column          uint32        `json:"column,omitempty"`
	Order           uint32        `json:"order,omitempty"`
	ArgumentIndex   int32         `json:"argument_index,omitempty"`
	Index           int32         `json:"index,omitempty"`
	TypeFullName    string        `json:"type_full_name,omitempty"`
	MethodFullName  string        `json:"method_full_name,omitempty"`
	EdgeProperty    string        `json:"edge_property,omitempty"`
	TruncatedFields []string      `json:"truncated_fields,omitempty"`
}

// describeNode renders a node like `goern query` does; string fields are
// clipped at maximum bytes on a rune boundary and the clipped fields are listed.
func describeNode(store *graph.Graph, id schema.NodeID, property schema.StringID, maximum int) nodeRecord {
	record := nodeRecord{Type: "node", ID: id, Kind: store.NodeKind(id).String(),
		Line: store.Uint(id, schema.LineNumber), Column: store.Uint(id, schema.ColumnNumber),
		Order: store.Uint(id, schema.Order), ArgumentIndex: store.Int(id, schema.ArgumentIndex),
		Index: store.Int(id, schema.Index)}
	clip := func(field, value string) string {
		if len(value) <= maximum {
			return value
		}
		end := maximum
		for end > 0 && !utf8.RuneStart(value[end]) {
			end--
		}
		record.TruncatedFields = append(record.TruncatedFields, field)
		return value[:end]
	}
	record.Name = clip("name", store.String(id, schema.Name))
	record.FullName = clip("full_name", store.String(id, schema.FullName))
	record.Code = clip("code", store.String(id, schema.Code))
	record.Filename = clip("filename", store.String(id, schema.Filename))
	record.TypeFullName = clip("type_full_name", store.String(id, schema.TypeFullName))
	record.MethodFullName = clip("method_full_name", store.String(id, schema.MethodFullName))
	record.EdgeProperty = clip("edge_property", store.InternedString(property))
	return record
}

type nodeParams struct {
	Graph          string  `json:"graph"`
	Kind           string  `json:"kind"`
	Name           *string `json:"name"`
	NameRegex      *string `json:"name_regex"`
	Limit          int     `json:"limit"`
	MaxStringBytes int     `json:"max_string_bytes"`
	TimeoutMS      int64   `json:"timeout_ms"`
	Stream         bool    `json:"stream"`
}

type neighborParams struct {
	nodeParams
	Node uint32 `json:"node"`
	Edge string `json:"edge"`
}

func handleNodes(k *call) (json.RawMessage, error) {
	var params nodeParams
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	return runNodeQuery(k, params, 0, 0)
}

func handleNeighbors(k *call) (json.RawMessage, error) {
	var params neighborParams
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	if params.Node == 0 {
		return nil, usageError("node is required and must be a node id of the graph")
	}
	edgeName := params.Edge
	if edgeName == "" {
		edgeName = "AST"
	}
	edge, valid := schema.ParseEdgeKind(strings.ToUpper(edgeName))
	if !valid {
		return nil, usageError("unknown edge kind %q", edgeName)
	}
	return runNodeQuery(k, params.nodeParams, params.Node, edge)
}

func runNodeQuery(k *call, params nodeParams, from uint32, edge schema.EdgeKind) (json.RawMessage, error) {
	if params.Limit == 0 {
		params.Limit = 100
	}
	if params.MaxStringBytes == 0 {
		params.MaxStringBytes = 1024
	}
	if params.Limit < 1 || params.Limit > 100000 || params.MaxStringBytes < 1 || params.MaxStringBytes > 1<<20 {
		return nil, usageError("limit must be 1..100000 and max_string_bytes 1..1048576")
	}
	kind := schema.InvalidNode
	if params.Kind != "" {
		var valid bool
		kind, valid = schema.ParseNodeKind(strings.ToUpper(params.Kind))
		if !valid {
			return nil, usageError("unknown node kind %q", params.Kind)
		}
	}
	if params.Name != nil && params.NameRegex != nil {
		return nil, usageError("name and name_regex are exclusive")
	}
	var pattern *regexp.Regexp
	if params.NameRegex != nil {
		var err error
		if pattern, err = regexp.Compile(*params.NameRegex); err != nil {
			return nil, usageError("invalid name_regex: %v", err)
		}
	}
	ctx, cancel, failure := k.timeoutContext(params.TimeoutMS, 5*time.Second)
	if failure != nil {
		return nil, failure
	}
	defer cancel()
	out, failure := newCollector(k, "nodes", params.Stream)
	if failure != nil {
		return nil, failure
	}
	held, failure := k.conn.reg.acquire(params.Graph)
	if failure != nil {
		return nil, failure
	}
	defer held.Release()
	store := held.Store()
	if from != 0 && from > store.NodeCount() {
		return nil, usageError("node must identify an existing node (1..%d)", store.NodeCount())
	}
	visited, truncated := uint64(0), false
	reasons := []string{}
	visit := func(id schema.NodeID, property schema.StringID) (bool, error) {
		if visited&255 == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		visited++
		if kind.Valid() && store.NodeKind(id) != kind {
			return true, nil
		}
		actual := store.String(id, schema.Name)
		if (params.Name != nil && actual != *params.Name) || (pattern != nil && !pattern.MatchString(actual)) {
			return true, nil
		}
		if out.count == params.Limit {
			truncated = true
			reasons = append(reasons, "limit")
			return false, nil
		}
		if !out.add(describeNode(store, id, property, params.MaxStringBytes)) {
			truncated = true
			reasons = append(reasons, "response_bytes")
			return false, nil
		}
		return true, nil
	}
	if from != 0 {
		cursor := store.Out(schema.NodeID(from), edge)
		for cursor.Next() {
			more, err := visit(cursor.Node(), cursor.Property())
			if err != nil {
				return nil, err
			}
			if !more {
				break
			}
		}
	} else {
		first, end := schema.NodeID(1), schema.NodeID(store.NodeCount()+1)
		if kind.Valid() {
			first, end = store.NodeRange(kind)
		}
		for id := first; id < end; id++ {
			more, err := visit(id, 0)
			if err != nil {
				return nil, err
			}
			if !more {
				break
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	status := "complete"
	if truncated {
		status = "truncated"
	}
	result := map[string]any{"status": status, "returned": out.count, "visited": visited, "truncated": truncated, "streamed": params.Stream}
	if truncated {
		result["truncation_reasons"] = reasons
	}
	if nodes := out.finish(); nodes != nil {
		result["nodes"] = nodes
	}
	return marshalResult(result)
}

// ---- flows ----

type flowParams struct {
	Graph              string   `json:"graph"`
	DependencyPrefixes []string `json:"dependency_prefix"`
	SourceKind         string   `json:"source_kind"`
	SourceName         string   `json:"source_name"`
	SourceMethod       string   `json:"source_method"`
	SourceCode         string   `json:"source_code"`
	SourceFile         string   `json:"source_file"`
	SourceLine         uint32   `json:"source_line"`
	SinkName           string   `json:"sink_name"`
	SinkFile           string   `json:"sink_file"`
	SinkLine           uint32   `json:"sink_line"`
	SinkArgument       *int32   `json:"sink_argument"`
	SinkArgumentName   string   `json:"sink_argument_name"`
	MaxStates          int      `json:"max_states"`
	MaxDepth           int      `json:"max_depth"`
	MaxCallDepth       int      `json:"max_call_depth"`
	MaxPaths           int      `json:"max_paths"`
	Recursion          string   `json:"recursion"`
	ScratchBytes       int64    `json:"scratch_bytes"`
	TimeoutMS          int64    `json:"timeout_ms"`
	Stream             bool     `json:"stream"`
}

type renderedPath struct {
	Elements  []nodeRecord    `json:"elements"`
	CallSites []schema.NodeID `json:"call_sites,omitempty"`
	Uncertain []schema.NodeID `json:"uncertain_calls,omitempty"`
}

func handleFlows(k *call) (json.RawMessage, error) {
	var params flowParams
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	defaults := func(value *int, fallback int) {
		if *value == 0 {
			*value = fallback
		}
	}
	defaults(&params.MaxStates, 100000)
	defaults(&params.MaxDepth, 256)
	defaults(&params.MaxCallDepth, 8)
	defaults(&params.MaxPaths, 200)
	if params.ScratchBytes == 0 {
		params.ScratchBytes = min(128<<20, k.conn.cfg.MaxScratchBytes)
	}
	if params.ScratchBytes > k.conn.cfg.MaxScratchBytes {
		return nil, usageError("scratch_bytes is at most %d on this server", k.conn.cfg.MaxScratchBytes)
	}
	options := taint.Options{DependencyPrefixes: params.DependencyPrefixes, MaxStates: params.MaxStates, MaxDepth: params.MaxDepth,
		MaxCallDepth: params.MaxCallDepth, MaxPaths: params.MaxPaths, MaxScratchBytes: params.ScratchBytes}
	switch params.Recursion {
	case "", "groups":
		options.Recursion = taint.RecursionGroups
	case "self":
		options.Recursion = taint.RecursionSelf
	case "none":
		options.Recursion = taint.RecursionNone
	default:
		return nil, usageError(`recursion must be "groups", "self" or "none"`)
	}
	if err := taint.ValidateOptions(options); err != nil {
		return nil, usageError("%v", err)
	}
	if params.SourceKind == "" {
		params.SourceKind = "CALL"
	}
	sourceKind, ok := schema.ParseNodeKind(strings.ToUpper(params.SourceKind))
	if !ok {
		return nil, usageError("invalid source_kind")
	}
	source := query.Selector{Kind: sourceKind, File: params.SourceFile, Name: params.SourceName, Method: params.SourceMethod, CodeRegex: params.SourceCode, Line: params.SourceLine}
	sink := query.Selector{Kind: schema.Call, File: params.SinkFile, Name: params.SinkName, Line: params.SinkLine}
	if sink.Name == "" {
		return nil, usageError("sink_name is required")
	}
	if source.CodeRegex == "" && source.Name == "" {
		return nil, usageError("source_code or source_name is required")
	}
	if source.CodeRegex != "" {
		if _, err := regexp.Compile(source.CodeRegex); err != nil {
			return nil, usageError("invalid source_code: %v", err)
		}
	}
	argument := int32(1)
	if params.SinkArgument != nil {
		argument = *params.SinkArgument
	}
	ctx, cancel, failure := k.timeoutContext(params.TimeoutMS, 30*time.Second)
	if failure != nil {
		return nil, failure
	}
	defer cancel()
	out, failure := newCollector(k, "paths", params.Stream)
	if failure != nil {
		return nil, failure
	}
	held, failure := k.conn.reg.acquire(params.Graph)
	if failure != nil {
		return nil, failure
	}
	defer held.Release()
	store := held.Store()
	sources, err := query.Select(ctx, store, source, 10000)
	if err != nil {
		return nil, err
	}
	calls, err := query.Select(ctx, store, sink, 10000)
	if err != nil {
		return nil, err
	}
	var sinks []schema.NodeID
	for _, call := range calls {
		cursor := store.Out(call, schema.Argument)
		for cursor.Next() {
			node := cursor.Node()
			if (params.SinkArgumentName != "" && store.String(node, schema.ArgumentName) == params.SinkArgumentName) ||
				(params.SinkArgumentName == "" && store.Int(node, schema.ArgumentIndex) == argument) {
				sinks = append(sinks, node)
			}
		}
	}
	// ReachableByFlows returns at most MaxPaths representative paths at once (a
	// bounded slice of node IDs); rendering below is incremental under the byte
	// budget, and with stream the rendered paths are sent as they are produced.
	result, err := taint.ReachableByFlows(ctx, store, sinks, sources, options)
	if err != nil {
		return nil, err
	}
	reasons := append([]string{}, result.Reasons...)
	truncated := result.Truncated
	for _, path := range result.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item := renderedPath{CallSites: path.CallSites, Uncertain: path.UncertainCalls, Elements: make([]nodeRecord, 0, len(path.Nodes))}
		for _, node := range path.Nodes {
			item.Elements = append(item.Elements, describeNode(store, node, 0, 4096))
		}
		if !out.add(item) {
			truncated = true
			reasons = append(reasons, "response_bytes")
			break
		}
	}
	// Outcomes stay distinguishable: zero paths is never a safe verdict.
	status, note := "paths_found", ""
	switch {
	case len(sources) == 0:
		status, note = "no_sources_selected", "the source selector matched no node; check the selector"
	case len(sinks) == 0:
		status, note = "no_sinks_selected", "the sink selector matched no call argument; check the selector"
	case out.count == 0:
		status, note = "no_paths_found", "no path was found within the budgets; this is not a proof that the flow is impossible"
	}
	completeness := "complete"
	if truncated {
		completeness = "truncated"
	}
	document := map[string]any{
		"status": status, "completeness": completeness, "source_count": len(sources), "sink_argument_count": len(sinks),
		"visited_states": result.Visited, "truncated": truncated, "enumeration": result.Enumeration,
		"path_count": out.count, "streamed": params.Stream,
	}
	if len(reasons) > 0 {
		document["truncation_reasons"] = reasons
	}
	if note != "" {
		document["note"] = note
	}
	if paths := out.finish(); paths != nil {
		document["paths"] = paths
	}
	return marshalResult(document)
}

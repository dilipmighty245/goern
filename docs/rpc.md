# Goern JSON-RPC server

`goern rpc` serves bounded graph queries, value-flow queries and scans to a local client over
stdin/stdout. It implements JSON-RPC 2.0 (plan section 11.3) on top of the same query, taint and
scan packages as the command line, so a result is the same as the matching `goern query ...` or
`goern scan` result, plus status fields that keep outcomes distinguishable. The package is
`internal/rpc`; there is no network listener (HTTP would need an explicit binding and access policy).

The server trusts its client: `graph.open` and `scan` read any path the process can read.

## Transport

Language Server Protocol base framing in both directions:

```
Content-Length: <bytes>\r\n
\r\n
<UTF-8 JSON, exactly that many bytes>
```

`Content-Type` and other header lines are accepted and ignored (at most 16 header lines of 1 KiB).
One frame holds one request, one notification or one batch (a JSON array). A bad header, missing or
duplicate `Content-Length`, truncated body or a length claim above 1 GiB is a framing error: the server
sends one `-32700` response with `id: null` and exits with status 1. A body over `--max-request-bytes`
is discarded without being buffered and answered with `-32005`; the session continues.

Protocol rules: `jsonrpc` must be `"2.0"`; `id` must be a string or number (a `null` id is rejected as an
invalid request); `params` must be an object (or absent) and unknown fields are `-32602` errors. A request
without `id` is a notification and is never answered, whatever it does. Batches are answered with one array
(order unspecified) that omits notifications; an all-notification batch gets no answer; an empty batch, a batch
above `--max-batch` and an unparsable batch get one error object. Batch members run concurrently under the
normal limits. An `id` that is still in flight cannot be reused (`-32600`).

## Errors

Every error has `data = {"exit_code": n, "kind": "..."}`, where `exit_code` is the meaning the same condition
has for the command line (plan 11.1): 2 usage, 3 unsupported, 124 deadline, 130 cancelled, 1 otherwise.

| Code | kind | exit_code | Meaning |
| --- | --- | --- | --- |
| -32700 | usage | 2 | invalid JSON or framing |
| -32600 | usage | 2 | invalid request (version, method, id, batch, duplicate id) |
| -32601 | usage | 2 | method not found |
| -32602 | usage | 2 | invalid params, unknown field, option outside its range |
| -32603 | internal | 1 | a handler panicked (a bug) |
| -32000 | operational | 1 | parse, open, persistence or query failure (for example a flow query on a graph without the data-flow overlay) |
| -32001 | unsupported | 3 | unsupported language, or a frontend not built (CGo) |
| -32002 | deadline | 124 | the request deadline expired |
| -32003 | cancelled | 130 | `$/cancel`, shutdown after the grace period, or disconnect |
| -32004 | overloaded | 1 | executing + queued requests are at their limit; retry later |
| -32005 | too_large | 2 | request or response over its byte limit |
| -32006 | unknown_graph | 2 | graph id unknown, closed or expired after idling |
| -32007 | graph_limit | 1 | too many open graphs |
| -32008 | shutting_down | 1 | the server no longer accepts work |

A deadline or cancellation never yields a partial success. Truncation by a budget, a `limit` or the response
byte limit is a successful result with `truncated: true` and `truncation_reasons`.

## Methods

Graph node ids are valid only for the snapshot of the session that returned them.

### `capabilities`
No params. Returns `protocol` (framing, version, features), `methods`, `limits` (the effective limits below),
`errors` (code table) and `core`, the output of `goern capabilities` (languages, analysis languages, features).

### `graph.open`
`{"path": "x.cpg", "replace": "<graph id>"}` (`replace` optional). Maps and validates the file read-only and
returns `{"graph": "g-...", "path", "mapped", "stats", "dataflow": bool, "passes": [...], "replaced": bool}`.
`dataflow` tells whether the graph carries the overlay that `query.flows` needs. `replace` closes the named
session after the new one opened (both need a free slot while the swap happens). Only regular files are accepted.
Opening validates the whole file and is not interruptible; cancellation takes effect when it returns.

### `graph.close`
`{"graph": id}`. Returns `{"closed": true, "unmap_deferred_until_queries_finish": bool}`. The id stops working at
once. If a query holds the snapshot, the unmapping happens when the last query finishes.

### `graph.list`
Open sessions with path, statistics, running queries and idle seconds, plus `open`, `mapped` (including closed
snapshots still held by queries) and `max`.

### `query.nodes`
`{"graph", "kind", "name", "name_regex", "limit" (100, max 100000), "max_string_bytes" (1024, max 1048576),
"timeout_ms" (5000), "stream" (false)}`; `name` and `name_regex` are exclusive. Same filters and clipping as
`goern query`. Result: `{"status": "complete"|"truncated", "returned", "visited", "truncated",
"truncation_reasons": ["limit"|"response_bytes"], "streamed", "nodes": [...]}`. Clipped string fields are listed in
each record's `truncated_fields`. Output clipping does not change matching.

### `query.neighbors`
Same params as `query.nodes` plus `"node"` (required) and `"edge"` (default `AST`): outgoing neighbors of the node.

### `query.flows`
Flat params named after the `goern query flows` flags: `graph`, `source_kind` (CALL), `source_name`, `source_method`,
`source_code` (regex), `source_file`, `source_line`, `sink_name` (required), `sink_file`, `sink_line`, `sink_argument`
(1), `sink_argument_name`, `dependency_prefix` (array), `max_states` (100000), `max_depth` (256), `max_call_depth` (8),
`max_paths` (200), `recursion` (`groups`|`self`|`none`), `scratch_bytes` (128 MiB, at most the server cap),
`timeout_ms` (30000), `stream`. `source_name` or `source_code` is required. Result: `status`, `completeness`
(`complete`|`truncated`), `source_count`, `sink_argument_count`, `visited_states`, `truncated`, `truncation_reasons`,
`enumeration`, `path_count`, `streamed`, `note` and `paths`: each `{"elements": [node records], "call_sites",
"uncertain_calls"}`.

`status` is `paths_found`, `no_paths_found`, `no_sources_selected` or `no_sinks_selected`. Zero paths is never a
safe verdict: it only says no representative path was found within the budgets (and `completeness` says whether
a budget was hit); `no_*_selected` says a selector matched nothing.

### `scan`
`{"source": dir-or-file, "language": "python"|"c"|"cpp", "tags": [...], "format": "json"|"sarif",
"max_findings" (200), "max_states", "max_depth", "max_call_depth", "scratch_bytes", "workers", "semantics": path,
"timeout_ms" (120000)}` and the C options of `goern scan` (`include`, `isystem`, `define`, `undefine`,
`compilation_database`, `with_include_auto_discovery`, `compiler`, `no_preprocessor`). Parses, enriches and scans
the source (it does not use a session graph). Result `{"format": "json", "report": {...}}` (the `goern scan`
document) or `{"format": "sarif", "sarif": {...}}`. A report or SARIF log over the response limit is refused with
`-32005` rather than clipped (a clipped SARIF log would be invalid); lower `max_findings`.

### `$/cancel`
`{"id": <id of an in-flight request>}`, as a notification or a request (the answer is `{"cancelled": bool}`).
A queued request is cancelled before it starts; a running one stops at its next context check and is answered
with `-32003`. An unknown or finished id is ignored.

### `$/partial` (server notification)
With `"stream": true`, `query.nodes`, `query.neighbors` and `query.flows` send their records as
`{"method": "$/partial", "params": {"id": <request id>, "nodes"|"paths": [...]}}` in batches of up to 64, and the
final response omits the array (`streamed: true`, counts only). The total bytes still count against the response limit.

### `shutdown` and `exit`
`shutdown` stops admitting work (new requests get `-32008`), lets running requests finish for `--shutdown-grace`,
cancels what remains, and answers once every running request has been answered. `exit` ends the session: in-flight
work is cancelled and every graph closed. The process exits 0 after `shutdown` then `exit`, and 1 for `exit` alone.
End of input (the client disconnecting) cancels everything and exits 0; a failed write to the client also cancels
everything. Interrupt (Ctrl+C) exits 130.

## Limits

| Flag | Default | Why |
| --- | --- | --- |
| `--max-request-bytes` | 1 MiB | requests are small selectors; larger bodies are drained, not buffered |
| `--max-response-bytes` | 16 MiB | bounds server memory per response and client parser memory; node/flow results are clipped under it (4 KiB envelope reserved), scan results are refused |
| `--max-concurrent` | min(GOMAXPROCS, 4) | queries are CPU- and memory-bound; each may reserve `--max-scratch-bytes` |
| `--max-queued` | 16 | waiting requests hold a goroutine but no scratch; beyond it the server answers `-32004` at once, so goroutines stay at most `max-concurrent + max-queued` plus a constant |
| `--max-batch` | 32 | |
| `--max-graphs` | 8 | each is a read-only mapping; closed snapshots still held by a query count until unmapped |
| `--idle-timeout` | 10m (0 disables) | an unleased graph unused this long is closed; using a graph, even a failing query, renews it; a leased graph never expires |
| `--max-scratch-bytes` | 128 MiB | per-request taint scratch cap; worst case total is `max-concurrent` times this |
| `--max-timeout` | 10m | largest `timeout_ms` a client may ask for (larger is `-32602`); the deadline starts when the request begins executing, not while it is queued |
| `--shutdown-grace` | 5s | |

## Lifetime guarantees

Each running query holds a lease on its graph. `graph.close`, idle expiry, `replace`, `exit`, disconnect and
cancellation only remove the session from the table; the snapshot is unmapped when its last lease is released
(tests close a graph under a running query and shut down with queries in flight). On return, `Serve` has cancelled
and waited for every handler goroutine and the idle timer, and closed every graph. The input reader goroutine is
released by closing the input; a child's inherited blocking stdin can keep it in `Read` until the next byte or end
of input, which is harmless at process exit but means an embedding program must close its pipe.

## Example

```
-> {"jsonrpc":"2.0","id":1,"method":"graph.open","params":{"path":"app.cpg"}}
<- {"jsonrpc":"2.0","id":1,"result":{"graph":"g-1f0c...","mapped":true,"dataflow":true,"passes":[...],"stats":{...},"replaced":false}}
-> {"jsonrpc":"2.0","id":2,"method":"query.flows","params":{"graph":"g-1f0c...","source_name":"get","sink_name":"eval"}}
<- {"jsonrpc":"2.0","id":2,"result":{"status":"paths_found","completeness":"complete","path_count":1,"paths":[{"elements":[...]}],...}}
-> {"jsonrpc":"2.0","id":3,"method":"scan","params":{"source":"src","language":"c","format":"sarif"}}
-> {"jsonrpc":"2.0","method":"$/cancel","params":{"id":3}}
<- {"jsonrpc":"2.0","id":3,"error":{"code":-32003,"message":"the request was cancelled","data":{"exit_code":130,"kind":"cancelled"}}}
-> {"jsonrpc":"2.0","id":4,"method":"shutdown"}
<- {"jsonrpc":"2.0","id":4,"result":null}
-> {"jsonrpc":"2.0","method":"exit"}
```
(each message is preceded by its `Content-Length` header.)

## Known limits

- `taint.ReachableByFlows` returns its paths as one bounded slice of node ids (at most `max_paths`, 10000); the
  server renders and sends them incrementally but cannot start before the search finishes. `scan.Run` and the
  SARIF writer build their documents whole, so a scan response is bounded by refusal, not streaming.
- `graph.Open`, parsing and passes do not poll the context; cancellation and deadlines of `graph.open` and `scan`
  take effect at the next check inside them, which can be late on large inputs.
- A client that stops reading blocks the goroutines writing to it; limits bound how many, and a closed pipe
  fails the writes. Per-write deadlines need a transport with deadlines.
- Scan parse memory is not bounded per request (it is bounded by `max-concurrent`).
- Only stdio; no HTTP or socket transport, authentication or per-client quota.

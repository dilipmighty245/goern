# Architecture

## Scope and dependency direction

Milestone 1's scalar store is implemented. Shared bounded Go/Python/C/C++/Java/JavaScript
ingestion, semantic passes for those languages, fluent cursors, bounded value-flow queries,
JSON/SARIF candidate scanning and a JSON-RPC server now work. M2–M5 remain partial: full type
recovery, parallel semantic scheduling, broader precision and the release/scale gates
are unfinished (`plan.md` section 15). The sections
below retain the complete target design; [python-analysis.md](python-analysis.md) records
the implemented contracts and limitations.

```text
schema ← intern ← graph
                   ↑
          frontend / passes
                   ↑
           semantics / query
                   ↑
             CLI / RPC / SARIF
```

`intern` depends on schema identifiers and a small internal package for checked flat views;
`graph` depends on both. Test workloads, the native Go frontend and the CLI depend on
`graph`, never the other way around. The core packages use only the standard library;
the CLI links Cobra, pflag and mousetrap. No Scala module or external parser is needed
for the implemented native executable.

The label vocabulary follows the [CPG specification 1.1](https://cpg.joern.io/).
Goern defines its own numeric tags and persistence format. In particular, parameters
use `METHOD_PARAMETER_IN`/`METHOD_PARAMETER_OUT`, and call edges use the distinct Go
identifier `schema.CallEdge` because `schema.Call` names the node kind.

## Milestone 1: implemented storage

### IDs and column ownership

Persistent `NodeID` and `StringID` values are uint32. Node zero is invalid; string zero
is the empty string. The builder returns temporary, one-based `Handle` values in insertion
order. `Freeze` consumes the builder and returns an immutable graph plus an `IDMap`.
The mapping translates external roots and can then be discarded.

Freeze groups nodes by numeric kind, preserving insertion order within each kind. All
nodes occupy the dense interval `[1, NodeCount()+1)`, with a half-open range per kind.
Kind boundaries occupy a small fixed table, so no per-node kind tag survives ingestion.
Adding nodes after freezing requires another build and remapping references; callers
must never equate handles with persistent IDs or carry IDs between unrelated snapshots.

Each kind has independent, lazily allocated columns for string IDs, uint32 values, int32
values and uint8 values. Columns are indexed by `NodeID - kindStart`. No node objects,
property maps or per-node pointers exist in a frozen graph. Zero-valued properties do
not allocate a previously absent column. Allocated columns have exactly the kind's node
count at freeze; their capacity can retain allocator slack.

Absent scalar properties read as zero, which is also the representation of an explicit
zero. There is no optional-value presence bitmap in format v1. Argument indexes and
parameter indexes use signed columns, preserving negative positions. Flags are a Goern
byte extension. Evaluation strategies, dispatch types and booleans have compact byte
encodings defined in `schema`; they are validated on input and loading.

This layer validates storage structure and references. It does not enforce every CPG
node/edge endpoint restriction, required property, unique metadata node, or unknown file
node. Complete language frontends and overlay validation must supply those invariants.
List-valued properties require a future versioned extension; they are not silently
flattened to scalar strings.

### Strings

The interner stores bytes in one growing arena, string boundaries in a uint32 offset
column, and its ingestion hash table in an open-addressed array of uint32 string IDs.
FNV-1a selects buckets; a complete byte comparison resolves collisions. No Go string
keys or separate retained copies of string values are used. Embedded NUL bytes and
arbitrary byte strings are supported. String IDs follow first occurrence, so callers
must merge concurrent ingestion results in a deterministic order.

Freezing discards the hash index and transfers the arena and offsets without copying.
String reads borrow the arena or mapped bytes through a zero-copy view. Arena growth
can temporarily retain old allocations until collection, as with any growing Go slice;
capacity hints reduce this overhead. Total string bytes and indexes are checked against
their uint32 representation limits.

### Edges

Every populated label has its own forward CSR: `NodeCount()+1` uint32 row offsets,
uint32 targets, and an optional aligned string-ID property column. An unlabeled edge
uses four target bytes, plus its share of row offsets; a labeled edge uses eight.
Each populated edge label also costs roughly four bytes per node for row offsets.
Incoming indexes are not duplicated in M1.

Edges are staged as two uint32 endpoints, with a property column allocated only if
needed. Freeze translates endpoints in place, sorts by `(source, target, property ID)`,
and builds row offsets and targets. The sorted property column transfers directly to
the final graph. Duplicate edges and self-edges remain intact: a CPG is a multigraph.
`NeighborCursor` borrows one row and allocates nothing during construction or iteration.

The builder is single-writer. A frozen graph supports concurrent reads. Close requires
exclusive ownership and invalidates all borrowed cursors and strings on a mapped graph.
Public APIs do not expose writable column slices. `intern.View` is a lower-level borrowing
API whose caller must guarantee immutability and lifetime of supplied buffers.

### Persistence and resource limits

`Save` streams flat arrays to a temporary file in the destination directory, syncs and
closes it, and renames it over the requested destination. Platforms with atomic rename
replacement provide atomic publication. The parent directory is not synced, so directory
entry durability across power loss is not promised. On a rename error, the temporary file
is removed and the existing destination is preserved.

`Open` uses read-only OS mappings on Linux, macOS and Windows. It validates a versioned
header, whole-file SHA-256, aligned canonical section directory, partitions, typed column
lengths, string offsets/references, CSR offsets, targets and edge properties. Bounds and
counts are checked before conversion to typed views. Only small metadata is allocated
in Go; property and edge arrays continue to reference the file mapping.

Opening performs a full integrity and structural scan. It has O(file bytes + nodes +
edges) validation cost and touches mapped pages; it is not an O(1) lazy open. Files must
be immutable for a mapping's entire lifetime. There is no copying fallback on unsupported
OSes or big-endian hosts; opening returns an error. The portable format is little-endian,
and direct mapped access currently requires a little-endian host.

At most `2^32-2` nodes and `2^32-1` total edges fit this format. Every distinct string's
bytes contribute to memory; a node/edge count alone cannot imply an RSS bound. Capacity
hints and the isolated acceptance workload make the structural budget reproducible.

## Milestone 2: bounded parsing and lowering

`frontend.Parse` supplies deterministic discovery, typed per-file staging, bounded workers,
byte/window admission and ordered merge for Go and Python. Each file's native objects close
before its diff waits to merge. Go uses `go/ast` and syntax type formatting, without package
checking. Python uses embedded Tree-sitter. C/C++ and broader coverage remain unfinished.

Define `Frontend` discovery/parsing and `AstCreator` lowering interfaces. File-local
builders emit canonical node kinds, operators, receiver conventions and source locations.
Go uses `go/ast` and `go/types`; Python and C/C++ use embedded Tree-sitter grammars.
Java, JS/TS, Rust and PHP follow as additional frontends, not M2 acceptance requirements.

Workers default to `runtime.GOMAXPROCS(0)`, with a configurable maximum and byte-budget
backpressure so a few large files cannot exhaust RAM. Files receive stable sorted ordinals.
An ordered, bounded merge commits per-file diffs and strings in ordinal order, making
IDs and serialized output independent of worker completion order. One worker must not
retain CSTs while waiting to commit its lowered diff.

Each worker owns parser/tree/query-cursor lifetimes for one file at a time. Explicit
`Close` calls release every C allocation on both success and failure paths immediately
after lowering; no deferred cleanup may accumulate across a file loop. Worker-owned
`sync.Pool` scratch buffers reset after commit, and oversized buffers are discarded.
Static parser libraries and grammars are build inputs, with no parser subprocesses or
runtime package installation. Per-platform linking must be verified before claiming
a static, zero-install frontend binary.

Acceptance: canonical AST fixtures for Go/Python/C/C++, error recovery, byte-for-byte
determinism across worker counts, canceled ingestion cleanup, bounded queues, and
repeated-file C/Go heap measurements. Test large files as well as many small ones.

## Milestone 3: deterministic semantic overlays

The implemented Python pipeline runs linker, CFG, CDG and reaching definitions serially,
then atomically commits one overlay. A general parallel scheduler remains future work.
Explicit flat owner/parent/membership indexes preserve kind-partitioned IDs. The target
pass scheduler declares dependencies, reads an immutable snapshot and commits sorted
diffs at dependency barriers. File/kind partitioning does not make methods contiguous;
per-method worklists must explicitly gather method members or maintain a separate compact
method-membership index. A single method-local NodeID interval must not be assumed.

CFG construction and lexical REF resolution run over explicit per-method worklists.
Global symbols use full names with deterministic tie-breaking for overloads and unresolved
dynamic calls. Type recovery records uncertainty and uses bounded fixed-point iteration.
CDG construction uses Cooper-Harvey-Kennedy post-dominators with a synthetic exit and
explicit handling of non-terminating regions and exceptional exits.

Edge-only overlays can share immutable property columns while publishing new CSR arrays
with unchanged IDs. Passes introducing nodes must do so before final freezing or rebuild
and remap the complete snapshot. No pass may mutate a mapping shared with query readers.

Acceptance: branches, loops, short-circuiting, early returns, multiple/non-reachable
exits, recursion, shadowing, overloads, unresolved calls and deterministic parallel runs.

## Milestone 4: reaching definitions and taint queries

The Python slice implements dense GEN/KILL bitsets and context-keyed backward BFS, with
return summaries from bounded JSON/YAML documents. Oversized dense methods fail atomically;
sparse fallback, heap-sensitive effects and broader language coverage remain future work.
Build per-method GEN/KILL bitsets and a bounded fixed-point reaching-definitions solver,
with sparse representations where dense bitsets would exceed a method's budget. Parse
validated JSON/YAML flow rules into explicit argument/receiver/return relations, including
negative return positions. Unknown callees need documented conservative behavior.

The fluent query layer builds lazy cursors over IDs. Every execution owns a context,
deadline, depth/state/output limits and scratch buffers. Taint work items include a
bounded call-site stack. Cycle detection must key by node and calling context, rather
than using a single global node bitset that would merge distinct callers. Returned paths
must report truncation when budgets are reached and must pin their snapshot until done.

Acceptance: kill/redefinition semantics, loops, recursion, sanitizer rules, caller
separation, canceled queries, bounded adversarial graphs and path precision fixtures.

## Milestone 5: user interfaces and repository profiling

`cmd/goern` and `internal/cli` implement Go/Python/C/C++/Java/JavaScript parse, optional data flow, info,
node/neighbor and flow queries, capabilities, and a small Python scan catalog with JSON or
SARIF output; `goern rpc` serves bounded queries, flows and scans over stdio ([rpc.md](rpc.md)). The CLI
guide defines current limits. Comprehensive rules, the multi-platform native-parser release
matrix and repository-scale gates remain unfinished.

Add Cobra commands for `goern parse`, `goern query` and `goern scan`, a bounded JSON-RPC
runner, and SARIF 2.1.0 output with reproducible source locations and rule identities.
Keep grammar/linker dependencies in build inputs and ship a platform-specific executable.

Repository benchmarks must pin source revisions and toolchains, report CPU time, peak
RSS, graph size and cold/warm query distributions, and compare equivalent analysis scopes.
Include high-cardinality source strings, large methods and multi-million-line repositories.
The <500 MB medium-repository and sub-second query goals remain unverified until these
end-to-end workloads exist. M1's synthetic storage numbers do not establish those goals.

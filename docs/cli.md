# Goern CLI

The CLI supports Go/Python syntax parsing, Python semantic overlays, graph inspection,
node/neighbor and bounded flow queries, and a small Python scan catalog with JSON/SARIF.
`capabilities` reports languages and features. `rpc` serves the same bounded queries and scans as JSON-RPC 2.0 on stdin/stdout (see [the RPC guide](rpc.md)). Go semantic overlays
remain unfinished. See [analysis limits](python-analysis.md) before interpreting results.

## Build and run

From the `goern` module directory on Linux/macOS:

```sh
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
./bin/goern --help
./bin/goern --version
./bin/goern capabilities
```

Python builds require a compatible C compiler. The parser and grammar are linked into
the executable; no Python/JVM/parser process is needed at runtime. A fully static CGo
release matrix remains unverified. `CGO_ENABLED=0` builds Go ingestion and saved-graph
queries, with explicit errors for new Python ingestion. A Go-only Windows build is:

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -o bin/goern.exe ./cmd/goern
.\bin\goern.exe --help
```

The executable includes its parser and CLI libraries. It does not invoke Go tooling,
resolve source-project modules, execute the target, or launch a JVM. Go and network
access for module downloads are build requirements, not runtime requirements. Cobra
v1.10.2, pflag v1.0.9 and mousetrap v1.1.0 are pinned in `go.mod`/`go.sum`.
Build artifacts under `bin/` are ignored by git.

Release builds can supply a version:

```sh
CGO_ENABLED=1 go build -trimpath -ldflags '-s -w -X main.version=0.1.0' -o bin/goern ./cmd/goern
```

## Parse Go source

```sh
./bin/goern parse ./cpg --output /tmp/core.cpg
./bin/goern parse ./frontend/golang --include-tests --output /tmp/frontend.cpg
./bin/goern parse path/to/main.go --language go --output /tmp/single.cpg
```

`parse` accepts one file or directory. A bounded worker pool lowers one file at a time
per worker and merges diffs in sorted filename order. It freezes and publishes through the graph store's
temporary-file/rename writer. Syntax errors, unreadable/oversized files and canceled
lowering produce no CPG. An existing output is preserved on those failures. Output names
ending in `.go` are rejected to protect source files.

Defaults and scope:

- Go/golang is the default; Python/py is supported in CGo-enabled builds.
- `--workers` defaults to GOMAXPROCS; `--staging-bytes` defaults to 128 MiB. Byte and ordinal
  backpressure bound temporary work. This reservation is separate from total process RSS.
- Directory discovery excludes `_test.go`, hidden directories, `vendor` and `node_modules`.
  Use `--include-tests` for test files. An explicitly supplied Go file is always selected.
- `--exclude-tests` skips test sources: Java files in a Maven or Gradle test source set (below
  `src/test`, `src/testFixtures`, `src/testIntegration`, `src/integrationTest` and the like, at any
  depth). Go already skips tests by default. Other languages reject the flag instead of ignoring it.
- Symlink inputs and discovered Go source symlinks are rejected. Symlink directories
  are not followed.
- All build-tag and GOOS/GOARCH variants are included. This is syntax ingestion rather
  than a build-selected, type-checked package loader.
- `--max-file-bytes` defaults to 16 MiB and accepts 1 byte through 1 GiB. This limits
  input-file bytes, not total graph or AST memory.
- `--timeout` defaults to 30 seconds. Context checks cover discovery and lowering.
  An individual Go parser call, graph freezing and file synchronization are not preemptible.

The frontend emits metadata/version, an unknown file, per-file namespaces, type/member
declarations, methods, receivers/parameters, locals, blocks, expressions, returns and
control structures. It normalizes common operators and adds AST, ARGUMENT, CONDITION,
CONTAINS and SOURCE_FILE edges. Closure expressions have METHOD_REF nodes. Signatures
and literal type names use `go/types` formatting and basic-type definitions; packages
are not checked with a `go/types.Checker` and imported declarations are not loaded.
Full names are syntax-derived and do not resolve module import paths. Unhandled
expression forms are retained as UNKNOWN nodes. Interface entries are represented as
members. Go CFG, REF/CALL resolution and data-flow enrichment are still unsupported.

Parse output is one JSON object with the output path, `layer: "base_ast"`, the processed
file list, input byte count and graph storage statistics. It is not a security report.
File names use forward slashes relative to the input directory; source positions follow
Go's byte-based columns. BLOCK code is omitted to avoid duplicating entire method bodies;
method code contains its declaration header, and child nodes retain their source expressions.

## Parse and analyze Python

```sh
./bin/goern parse path/to/python --language python --workers 4 --with-dataflow -o /tmp/python.cpg
./bin/goern parse path/to/python --language python --with-dataflow --semantics rules.yaml -o /tmp/modeled.cpg
```

Python discovery selects `.py` and `.pyi`. Syntax errors fail atomically. `--with-dataflow`
adds CFG, REF, CALL, CDG and reaching definitions before publishing, reporting
`layer: python_dataflow` and overlay counts/limitations. Without it, parsing publishes
`base_ast`, and a flow query rejects the missing overlays. Rules must be supplied at parse
time; their SHA-256 becomes part of provenance. No target Python code is executed.

`--with-dataflow` also works for `--language go` (layer `go_dataflow`; see [Go analysis](go-analysis.md) for what it models and does not).

## Inspect a graph

```sh
./bin/goern info /tmp/core.cpg
```

`info` validates and memory-maps a Goern file, then emits storage statistics and node counts
by kind as one JSON object. Joern's archive/database format cannot be opened by this command.
The store verifies checksums and structural bounds before returning a graph.

## Query nodes and outgoing neighbors

```sh
./bin/goern query /tmp/core.cpg --kind METHOD --name Parse
./bin/goern query /tmp/core.cpg --kind CALL --name-regex '^<operator>\.' --limit 20
./bin/goern query /tmp/core.cpg --from 100 --edge AST
./bin/goern query /tmp/core.cpg --from 100 --edge CONTAINS --kind CALL --name Intern
```

Use an actual node ID returned by a prior query in place of `100`. The first two examples
scan nodes, using the kind's dense ID range when a kind is specified. `--from` selects
outgoing neighbors of one existing node; `--edge` defaults to AST and requires `--from`
when explicitly supplied. Filters apply to the neighbor nodes. Parallel edges can produce
repeated node records. Edge labels do not imply overlays have been computed: a base AST
graph has no generated CFG or reaching-definition edges.

`--name` is exact and case-sensitive, including an explicitly empty name. `--name-regex`
uses Go regular expressions; the flags are mutually exclusive. Node and edge kind flags
accept case-insensitive schema labels such as METHOD, CALL, AST and ARGUMENT.
`--full-name-regex` must match the whole full name of a node that has one, such as a call
(`org[.]slf4j[.]Logger[.]warn:.*`), so a package qualifier keeps unrelated `warn` calls out.

Query output is newline-delimited JSON, streamed without collecting result slices:

```json
{"type":"node","id":42,"kind":"METHOD","name":"Parse","filename":"frontend.go","line":39}
{"type":"summary","returned":1,"visited":10,"truncated":false}
```

The example IDs/counts are illustrative. A successful query always ends with a summary,
including zero-result queries. `visited` counts examined candidates. `truncated` is true
when another matching candidate exists beyond `--limit`; detecting that can require
scanning additional candidates after the last returned record. These are graph traversal
results, not taint paths or findings.

Output and execution limits:

- `--limit` defaults to 100 node records and accepts 1 through 100,000.
- `--max-string-bytes` defaults to 1,024 bytes per returned string field and accepts up to
  1 MiB. Truncation respects UTF-8 boundaries and is reported in `truncated_fields`.
  Matching uses the complete stored name, independently of output clipping.
- `--timeout` defaults to five seconds. Context is checked before/after graph opening
  and at each candidate. A single regexp match and the store's integrity scan are not
  preemptible. Opening touches mapped pages and can finish after a short requested deadline.
- Cancellation/output errors return a failure exit code. They can leave previously
  streamed records on stdout; callers must check the exit code and final summary.

The mapping remains open until all records have been encoded, including borrowed strings,
and closes on success or failure. Query JSON encoding allocates; the underlying graph
neighbor cursor remains allocation-free. Use the separate `query flows` command for taint.

## Query the call graph

`query callgraph` lists the call sites below (`--direction callees`, the default) or above
(`--direction callers`) every method whose whole full name matches `--full-name-regex`. It
follows the CALL edges, so the graph needs `--with-dataflow` to have
resolved targets; calls into libraries have no CALL edge and are listed with `"resolved":false`
under the full name the frontend inferred. Operator calls are not part of the call graph.

```bash
# Who logs through SLF4J, and who calls those methods, up to four hops
./bin/goern query callgraph app.cpg --direction callers --max-depth 4 \
  --full-name-regex 'org[.]slf4j[.]Logger[.](info|warn|error):.*'
# What a method reaches
./bin/goern query callgraph app.cpg --full-name-regex 'app[.]Svc[.]a:.*' --max-depth 3
```

Output is newline-delimited JSON: one `edge` record per call site (`depth`, `caller`, `callee`,
`resolved`, `call` node ID, `file`, `line`, clipped `code`) and a final `summary` with the
matched `roots`, the edge count, `truncated` and the `reasons` (`depth`, `edges`). Edges are
ordered by depth, then caller, then source position. A method is expanded once, so recursion
and shared callees terminate and each call site appears at its shallowest depth. For `callers`
the roots may be library targets that have no method node, such as `org.slf4j.Logger.info`.
`--max-depth` defaults to 3 (1 through 256), `--limit` to 1,000 call sites (1 through
1,000,000) and `--timeout` to 30 seconds. No matching root is a usage error (exit 2).
Calls through interfaces or dynamic dispatch that the frontend cannot resolve are not edges
between project methods, so a caller chain can stop at such a call.

## Entry-point-to-sink call paths

`query callpaths` presents one shortest representative per entry method, sink call site and target, using a graph
parsed with `--with-dataflow`. It reports modeled call reachability, independently of `query flows`.

```sh
./bin/goern query callpaths app.cpg --format text \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*'
./bin/goern query callpaths app.cpg --entry-full-name-regex 'app[.]Web[.]handle:.*' \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.]warn:.*' --max-depth 8 --max-paths 2000
```

Defaults select methods with Spring `RequestMapping`, `GetMapping`, `PostMapping`, `PutMapping`, `PatchMapping`,
`DeleteMapping` or DGS `DgsQuery`, `DgsMutation`, `DgsData` annotations. Fully qualified framework names are labeled
`framework-annotation`; matching unresolved simple names are labeled `annotation-name-only`. Other qualified
annotations with those simple names are excluded. An explicit `--entry-full-name-regex` replaces annotation
selection and has `selector` evidence. All regexes must match the whole method full name, including its signature.
Inherited and composed annotations, runtime bean selection, reflection and callback scheduling are not modeled
by this report. The annotation model is Java-specific; explicit entry selectors can query other enriched graphs.

Output defaults to JSONL: `path` records with `status: CANDIDATE`, `entry_point` and ordered `steps`; then a `summary`
with `entry_points`, `sink_sites`, `paths`, `edges`, `states`, `truncated`, `reasons`, `enumeration`, `limitations`
and `analysis` diagnostics (language, syntax errors, unknown constructs, resolved/unresolved calls, candidate-cap hits).
Steps include caller/callee full names, call ID, file, line, clipped code, `resolved` and `evidence`. `call-edge`
means an existing CALL edge (possibly heuristic or one of several dispatch targets); `inferred-target` means a
terminal sink name without a CALL edge. Inferred internal names and function references do not bridge methods.
`sink_sites` counts matched call-site/target pairs, so one call can count more than once.

Budgets: `--max-depth` defaults to 6 (1..256), `--max-edges` to 100000 (1..1000000), `--max-states` to 100000
(1..5000000, shared across sink sites), `--max-paths` to 1000 (1..10000), `--timeout` to 30s. Reasons are `depth`,
`edges`, `states`, `paths`. Depth/edge limits apply to the reverse call graph; states/paths bound reconstruction.
Indexing the call graph still examines the graph's methods and calls, as `query callgraph` does. A timeout fails
the command; budget exhaustion produces a truncated summary. Counts can be partial when truncated. A graph with
no matching entry points or sinks returns an empty report. An empty report does not establish safety or absence
of runtime reachability; a reported path does not establish input flow or exploitability. This command is CLI-only.

### Correlate call paths with input flows

`--with-flows` adds bounded source-to-sink-argument correlation and stable ranking to `callpaths`. Sink symbols
remain selected by `--sink-full-name-regex`; any matched function or method can be checked. There are no special
logging sink names, argument positions or flow rules in this feature.

```sh
./bin/goern query callpaths app.cpg --with-flows --format text \
  --sink-full-name-regex 'com[.]vendor[.]Parser[.]decode:.*|com[.]vendor[.]Runner[.]execute:.*'
# Explicit entry/source symbols, including on other supported analysis languages:
./bin/goern query callpaths app.cpg --with-flows --entry-full-name-regex '.*[.]Entry.*' \
  --sink-full-name-regex '.*[.]Dangerous.*' --flow-source-name input --flow-sink-argument 1
# A call-result source within the selected entry methods:
./bin/goern query callpaths app.cpg --with-flows --entry-full-name-regex '.*[.]handle:.*' \
  --sink-full-name-regex '.*[.]execute:.*' --flow-source-kind CALL --flow-source-name readExternal
```

Sources are selected only inside entry methods represented by the already returned candidates. Defaults:
`--flow-source-kind METHOD_PARAMETER_IN` and `--flow-source-code '@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b'`.
`--flow-source-name` replaces that code selector; explicitly setting both flags is an error. Kind may be
`METHOD_PARAMETER_IN` or `CALL`. Names match exactly, code regexes match substrings. Selecting an expression as a
source is a modeling assumption. Sources in helper methods are not selected automatically. Call-result matching
uses the call name, not receiver type; select carefully where names are shared by unrelated APIs.

`--flow-sink-argument` defaults to 0 (all positive positional argument indexes, excluding the receiver); a positive
value selects one index. This also handles a constant first argument and an input-bearing later argument without
knowing the API's purpose. Witnesses state the actual argument index.

Every candidate keeps `status: CANDIDATE` and gains a `flow` object:

| Flow status | Meaning within the selected sources, arguments and flow model |
| --- | --- |
| `flow_found` | At least one modeled witness connects a source in this entry method to this terminal call's argument. Witnesses can include assumptions. |
| `no_flow_found` | The bounded search completed without a witness for this entry/sink pair. This does not establish safety. |
| `not_established` | A limit, deadline or scratch refusal left the answer incomplete. A truncated zero is never reported as `no_flow_found`. |
| `no_selected_sources` | Source selection completed but matched no source in this entry method. |
| `no_selected_arguments` | There are sources, but this sink call has no argument matching the chosen index. |

The flow object includes source/argument counts, truncation/reasons, `route_verified: false`, and any `witnesses`.
Each witness has source and sink-argument code/locations, `argument_index`, actual value-flow `nodes`, `call_sites`,
`uncertain_calls`, `argument_flows` and `unknown_constructs`. A witness from one handler is not credited to a
different handler that happens to call the same sink. The displayed shortest call route may differ from the flow
route: correlation verifies the entry/sink endpoints, not that particular call-site sequence. Field sharing and
the existing taint model can still over-approximate; an empty assumption list is not a proof of exact execution.

Ranking is stable: flows without reported uncertain calls, argument assumptions or unknown constructs first,
then flows with such assumptions, then incomplete checks, completed checks without witnesses, and missing
source/argument selections. No candidates are automatically dropped. Structural `--max-paths`, depth and edge
limits apply before correlation; this does not prioritize candidates omitted by those limits.

The summary gains `flow`, including scope/selectors, `selection_complete`, source/argument/witness counts, counts
per path status, visited states and flow truncation/reasons. Flow truncation is separate from structural call-path
truncation. Counts from truncated flow searches are partial; if selection itself timed out, zero selection counts
are not complete counts. One shared taint query indexes the graph once for all selected sources and sink arguments.

Independent budgets: `--flow-max-states` 100000, `--flow-max-paths` 1000 witnesses, `--flow-max-depth` 256,
`--flow-max-call-depth` 8, `--flow-scratch-bytes` 536870912 (512 MiB reservation estimate, not process RSS),
`--flow-timeout` 10s. Zero numeric traversal budgets use the taint engine's defaults; depth is capped at 65536,
call depth at 256, states at 5000000 and witnesses at 10000. Reasons include `states`, `paths`, `path_depth`,
`call_depth`, `scratch_bytes` and `deadline`. A flow subquery deadline preserves candidates as incomplete; the outer
`--timeout` still bounds the entire command and can fail it. Flow flags require `--with-flows`. Without that flag,
the report omits flow fields and keeps its original ordering.

## Query value flows

```sh
./bin/goern query flows /tmp/python.cpg \
  --source-code '^request\.form\.get\(.*' --sink-name eval --sink-argument 1
./bin/goern query flows /tmp/python.cpg \
  --source-file app.py --source-line 10 --source-name get \
  --sink-file dependency/api.py --sink-line 20 --sink-name send \
  --sink-argument-name url --dependency-prefix dependency
```

Source selectors support kind/name/containing method/file/line/CODE regex; sink selectors
support call name/file/line and positional or keyword arguments. Line zero means any line.
CODE regexes use Go substring matching; anchor them for full-expression matching. Parameter
sources use `--source-kind METHOD_PARAMETER_IN --source-name value --source-method helper`.
`--sink-full-name-regex` selects sink calls by the whole full name instead of `--sink-name`:
`--sink-full-name-regex 'org[.]slf4j[.]Logger[.](warn|error):.*' --sink-argument 2`.

Defaults: 30-second context, 100,000 states, 256 steps, call depth 8, 200 paths, 128 MiB
scratch reservation. Set `--max-states`, `--max-depth`, `--max-call-depth`, `--max-paths`,
`--scratch-bytes` and `--timeout` explicitly for other workloads. Selected sources/sinks
are capped at 10,000 each. Queries return shortest representatives, with `truncated` and
reasons when traversal limits are reached. Partial language coverage is separately
recorded in overlay metadata. Unknown external propagation is marked on paths.

`result.paths` contains detached IDs, context call sites, intermediate-value and method
classification; `paths` additionally renders source locations/code. Dependency prefixes
identify actual dependency nodes traversed; an external-call summary is not a body trace.

## List dependencies

`goern deps [repo] [--deps FILE]... [--format text|json | --json] [--relationship all|direct|transitive|unknown]` lists a repository's direct and
transitive dependencies. It never runs a build tool: it reads lock files, manifests and saved dependency trees as text. With a directory,
every dependency file below it is read (build output, `node_modules`, virtualenvs, `vendor` and test data are skipped). In each directory
the best Python source wins: a lock file, else `pyproject.toml`/`setup.cfg`/`Pipfile`, else a requirements file; a source that yields no
dependencies (or cannot be read) falls through to the next. Declared-only results warn that there is no lock file, and a repository with no
dependency file at all warns that it may be a library or a sample program. `--deps` reads extra files, or is used alone without a directory.

| Ecosystem | Read | Evidence |
|---|---|---|
| Python | `uv.lock`, `poetry.lock`, `pdm.lock`, `pylock.toml`, `Pipfile.lock` | `locked`: full graph, with DIRECT/TRANSITIVE and the path |
| Python | `requirements*.txt/.in`, `pyproject.toml`, `setup.cfg`, `Pipfile` | `declared`: direct only. pip-compile `# via` comments and `--hash` pins give a `locked` graph |
| Gradle | `gradle.lockfile`, `build.gradle(.kts)`, `gradle dependencies` / `dependencyInsight` output | `locked`, `declared`, `resolved` |
| Maven | `pom.xml`, `mvn dependency:tree` output | `declared`, `resolved` |

A lock file takes its direct set from the `pyproject.toml` or `Pipfile` beside it; without one, packages that have a parent are
`UNKNOWN`, not guessed. A manifest-only repository lists direct dependencies only, and a missing transitive package is not proof that it is
unused. `setup.py` is not read, and a `pyproject.toml` with `dynamic` dependencies produces a warning. Python packages carry the
PEP 503 normalised name and `"ecosystem":"pypi"`. `report --deps` accepts the same files. Advisory matching (`report`, `advisory`) is
Maven-only, so Python packages are listed but not matched against advisories.

### Estimate transitive dependencies without a lock file (`--resolve`)

`goern deps [repo] --resolve [--resolve-bom G:A:V]... [--resolve-exclude NAME]... [--resolve-timeout 2m] [--resolve-cache DIR]` estimates the transitive Python,
Maven and Gradle dependencies of packages that are only declared. It needs network access to `pypi.org` and `api.deps.dev`, downloads no package, runs no
build tool and runs no package code. Without `--resolve` nothing touches the network.

For each declared direct dependency it picks a release (an exact `==` pin as is, else the newest non-yanked release that satisfies the
requirement, final releases first), then reads the resolved graph from deps.dev. When deps.dev has no graph for that release, it walks the
`requires_dist` metadata on PyPI instead (at most 500 packages). The added entries have evidence `inferred`, and DIRECT/TRANSITIVE with the
path from the direct dependency. A lock file always wins: locked and resolved entries are never touched, and a source whose packages
were all resolved no longer warns "no lock file".

| Flag | Meaning |
|---|---|
| `--resolve` | enable the lookups |
| `--resolve-exclude NAME` | never look up this package, for example a private one (repeatable); it stays `declared`. Maven and Gradle: `group:artifact`, a group, or a dotted group prefix |
| `--resolve-bom G:A:V` | a bill of materials that supplies the versions a Gradle or Maven declaration leaves out (repeatable, needs `--resolve`) |
| `--resolve-timeout` | time limit for the whole step (default `2m`, must be positive) |
| `--resolve-cache DIR` | cache of registry answers for 24 hours (default `<user cache dir>/goern/deps`; empty disables) |

`GOERN_PYPI_URL` and `GOERN_DEPSDEV_URL` point the lookups at a mirror.

Privacy: only package names and versions (Maven and Gradle: group, artifact and version, including BOMs) are sent, to those two hosts (Maven and Gradle: only `api.deps.dev`). Direct references (`name @ url`) are never looked up. A private
package name that also exists on the public index would be resolved to the public package, so exclude private names.

Limits to keep in mind: the result is an estimate, not what an install would produce.
- Each direct dependency is resolved on its own, so versions can differ from a joint resolution.
- Environment markers are not evaluated, so the list can include packages another platform or Python version installs (the reason column
  says "only when ..."); the project's own Python version is not checked.
- Extras on a direct requirement are not followed.
- Packages that cannot be resolved stay `declared` with a warning.
- Python packages are still not matched against advisories.

#### Gradle and Maven without building

The same `--resolve` works for `build.gradle(.kts)` and `pom.xml`, with no Gradle or Maven run:

1. Version variables (`${x}`, `$x`) are substituted from `gradle.properties` and plain `ext { }`, `ext.x =`, `def`/`val` string
   assignments, from the file's directory up to the root project. A nearer definition wins, and a build script beats
   `gradle.properties` in the same directory. Names that stay undefined are listed in one warning per file.
2. A dependency with no version takes the version managed by a BOM: the Spring Boot plugin version, `platform()`,
   `enforcedPlatform()`, `mavenBom`, a pom `spring-boot-starter-parent` or `dependencyManagement` import, or `--resolve-bom`. A BOM applies to
   the directory tree of the build file that names it (a deeper one first; `--resolve-bom` first of all). An explicit version beats the BOM.
   The BOM's managed versions come from deps.dev (`:requirements`).
3. The transitive graph of each exact release comes from deps.dev (`:dependencies`); entries have evidence `inferred`.

When a private Gradle plugin applies the BOM (a build with many version-less dependencies and no visible Boot version), pass it yourself:
`goern deps "$REPO" --resolve --resolve-bom org.springframework.boot:spring-boot-dependencies:<version>`.

Limits: artifacts that are not on deps.dev (private ones) stay `declared` with a warning; Gradle conflict resolution, `resolutionStrategy`,
`force` and constraints are not applied; the project's own BOM overrides are not applied to transitive packages; version catalogs
(`libs.versions.toml`) are not read; the `<parent>` chain of a BOM is not followed; dynamic versions (`1.+`, ranges) are not resolved.

## Report a CVE

`goern report --spec <spec.json|yaml|dir>... [--cpg g.cpg] [--deps FILE]... [--advisories OSV] [--jar-root DIR]... [--format text|json]`
prints the dependency evidence and the source-to-sink reachability for one CVE. `--spec` may be repeated or name a directory of specs: the
CPG and the dependency inputs are then read once and one block is printed per spec in the order given (blank line between text blocks, one
JSON object per line); with one spec the output is unchanged. A count from a search that hit a bound is printed as `(LOWER BOUND: ...)`, a
truncated 0 as `(NOT ESTABLISHED: ...)`, and a `TRUNCATION:` line names the bounds to raise. The verdict is always `REVIEW`. Without
`--cpg` only the dependency half is reported. A sink with `requires_binding` (the shipped SLF4J facade sink) is counted per label, never in the
un-suffixed totals, and adds `BINDING_EVIDENCE_<LABEL>` and `SLF4J_FLOWS_REACH_LOG4J` lines; the JSON output has the same data in
`flow.sinks`, `dependencies.binding_evidence` and `binding_dependent_flows`. See docs/cve.md.

## Scan Python candidates

```sh
./bin/goern scan path/to/python --workers 4 > /tmp/candidates.json
./bin/goern scan path/to/python --format sarif > /tmp/candidates.sarif
```

Scanning parses, enriches and queries source without saving an intermediate CPG. The
small catalog emits value-flow candidates requiring review; it is not an exhaustive
scanner or exploitability verdict. Reports expose partial coverage, rule provenance and
truncation. `--max-findings` defaults to 200, `--timeout` to two minutes. The flow state,
depth, call and scratch limits are configurable. `--semantics` accepts JSON/YAML return
rules. Output goes to stdout only after successful analysis; context/parser/overlay errors
return failure. Resource truncation is a successful partial result with explicit status.

## Serve JSON-RPC

```sh
./bin/goern rpc [--max-concurrent N] [--max-queued N] [--max-graphs N] [--idle-timeout 10m] ...
```

Reads Content-Length framed JSON-RPC 2.0 from stdin and writes responses to stdout (stdout carries
protocol messages only). Exit codes: 0 after `shutdown` + `exit` or at end of input, 1 for `exit` without
`shutdown` or a framing/transport failure, 2 for an invalid limit flag, 130 when interrupted. Methods,
limits and examples are in [rpc.md](rpc.md).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success, including help and version |
| 1 | Operational, parsing, persistence or output failure |
| 2 | Invalid arguments, flags or query options |
| 3 | Unsupported language or analysis capability |
| 124 | Context deadline exceeded |
| 130 | Canceled context, including Ctrl+C |

Diagnostics go to stderr; results go to stdout. Unsupported languages/capabilities and
failed analysis produce no successful result JSON. Always check exit codes and truncation.

## Validation

```sh
go test ./...
go test -race ./...
go vet ./...
go test ./frontend/golang ./internal/cli -run '^$' -bench=. -benchmem
```

Tests exercise canonical operators, receiver/variadic parameters, closures, local
declarations, parenthesized conditions, contiguous AST orders, deterministic persistence,
discovery exclusions, file limits, cancellation, source/output preservation, CLI exit
codes, queries over reopened files, regex/exact filters, output clipping and failed writers.
The executable has also parsed its own module and inspected/queried the existing synthetic
one-million-node/five-million-edge CPG. Linux and Windows executables are cross-compiled;
runtime tests currently run on macOS.

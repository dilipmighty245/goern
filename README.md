# Goern

Goern is an incremental Go implementation of a Code Property Graph analysis platform.
Milestone 1 provides typed schema identifiers, string interning, kind-partitioned columns,
CSR edges and validated, memory-mapped persistence. Bounded Go/Python/C/C++/Java/JavaScript/TypeScript ingestion,
Python, C, C++, Go and Java CFG/REF/CALL/CDG/reaching definitions (Go: see [Go analysis](docs/go-analysis.md); Java: see [Java analysis](docs/java-analysis.md); JavaScript: see [JavaScript analysis](docs/javascript-analysis.md); all without a type checker), context-sensitive value-flow queries,
and a small JSON/SARIF scan catalog are implemented. This is an incremental platform,
not a complete Joern replacement. See [Python analysis boundaries](docs/python-analysis.md), [C and C++ analysis](docs/c-analysis.md), [the measured comparison with Joern](docs/comparison.md) and [the gap register](docs/gaps.md).

## End goal

Goern should work like Joern, using far fewer resources, and find sinks: build a code property graph from source,
trace values from sources to dangerous sinks, and report candidates for review.

- **Like Joern:** the same graph shape (methods, calls, type declarations, `INHERITS_FROM`, `EVAL_TYPE`, CFG, reaching
  definitions) so Joern-style queries and rules carry over. Progress is measured against Joern in
  [the comparison](docs/comparison.md) and tracked per item in [the backlog](docs/backlog.md).
- **Fewer resources:** memory-mapped, kind-partitioned storage and bounded ingestion, with memory and time measured in
  [the benchmarks](docs/benchmarks.md). Memory at 500k lines is still 1.2 GB and is a standing target.
- **Sink finding:** `goern scan` and `goern query flows` report source-to-sink candidates; the verdict is always for a
  human to review. Rule coverage per language is in [the gap register](docs/gaps.md).

Current priorities, in order: Java, Python, Node/npm, then C/C++. The [backlog](docs/backlog.md) starts with a status snapshot
of what is done (Java items J1-J18, 2026-12-25) and the order to resume in, and a regular review of Joern's upstream changes
feeds it. Contributions must not add binaries or files over 500 KB, and must not mention internal project names.

Go 1.24 or later is required. Run commands from this directory; the Scala build is independent.

```sh
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
./bin/goern --help
./bin/goern capabilities
./bin/goern parse ./cpg --output /tmp/goern-core.cpg
./bin/goern info /tmp/goern-core.cpg
./bin/goern query /tmp/goern-core.cpg --kind METHOD --name-regex '^Parse' --limit 20
./bin/goern parse path/to/python --language python --with-dataflow -o /tmp/python.cpg
./bin/goern query flows /tmp/python.cpg --source-code '^request\.form\.get\(.*' --sink-name eval
./bin/goern scan path/to/python --format sarif > /tmp/goern.sarif
./bin/goern parse path/to/c --language c --with-dataflow -I include -D CONFIG_X=1 -o /tmp/c.cpg
./bin/goern scan path/to/c --language c --tags all --format sarif > /tmp/goern-c.sarif
./bin/goern parse path/to/java --language java --with-dataflow -o /tmp/java.cpg
./bin/goern scan path/to/java --language java --format sarif > /tmp/goern-java.sarif

go test ./...
go test -race ./...
go vet ./...
go test ./... -bench=. -benchmem
```

## Call graphs, symbols and input-to-sink analysis

Build the binary above after updating the checkout. Generate a CPG before querying it; the commands below use the
same output path so they can be run from the module directory even when the source is elsewhere.
Sink selectors accept arbitrary function or method full names; logging APIs below are one example. The parsing
example uses Java. Other supported analysis languages can use explicit entry-method and source selectors.

```sh
./bin/goern parse /path/to/application --language java --with-dataflow --exclude-tests \
  --workers 1 --timeout 60m -o /tmp/application.cpg

# Find calls into logging APIs and follow their callers toward application entry points.
./bin/goern query callgraph /tmp/application.cpg --direction callers --max-depth 6 --limit 100000 \
  --full-name-regex 'org[.]apache[.]logging[.]log4j.*[.](trace|debug|info|warn|error|fatal):.*|org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*'

# Follow the methods called by a selected application method instead.
./bin/goern query callgraph /tmp/application.cpg --direction callees --max-depth 3 \
  --full-name-regex 'com[.]example[.]Service[.]handle:.*'

# Present representative Spring/DGS handler-to-sink paths with evidence for each hop.
./bin/goern query callpaths /tmp/application.cpg --format text --max-depth 6 \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*'

# Correlate input flow for any selected symbols, such as decoder or execution APIs.
./bin/goern query callpaths /tmp/application.cpg --with-flows --format text \
  --sink-full-name-regex 'com[.]vendor[.]Parser[.]decode:.*|com[.]vendor[.]Runner[.]execute:.*'

# Separately check whether annotated request parameters reach a logging argument.
./bin/goern query flows /tmp/application.cpg --source-kind METHOD_PARAMETER_IN \
  --source-code '@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b' \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*' --sink-argument 2
```

The method selector is a regular expression over the whole method full name. Replace `com.example.Service.handle`
with a method in the analyzed project. The flow example selects argument 2, the first substitution value in a call
such as `log.warn("User: {}", user)`; use argument 1 to check the message expression itself. Its sources cover the
listed annotations, not every way external input enters an application.

`callgraph` emits JSONL: one record per call site with caller, callee, depth, resolution status and source location,
then a summary with matched roots, edge count and truncation reasons. These are call sites, not a count of complete
execution paths. Recursion terminates because each method is expanded once. `resolved: false` means no CALL edge
links the call to a method node; an external logging target can still be listed under its inferred name. A resolved
edge records a linker result and does not establish which target is selected at runtime.

Always check the summary. `truncated: true` with `depth` or `edges` means a requested bound stopped traversal.
Unresolved dispatch, missing types and parse diagnostics can leave gaps even when traversal is not truncated.
The query walks modeled calls; it does not classify framework entry points or prove that an input value reaches an
argument. `query flows` performs that separate data-flow search, with its own bounds and assumptions.

`query callpaths` adds a readable entry-point-to-sink report (JSONL by default, or `--format text`). It selects
method-level Spring request mappings and DGS query, mutation and data annotations; `--entry-full-name-regex`
replaces these defaults with explicitly selected methods. Each result is a `CANDIDATE`, with one shortest
representative per entry method, sink call site and target. Internal hops require CALL edges (`call-edge` evidence);
an external sink without one is labeled `inferred-target`. A CALL edge can itself come from heuristic linking.
Qualified framework annotations have `framework-annotation` evidence; unresolved simple annotation names have
`annotation-name-only` evidence. The report does not add invocation edges for function references or bare name
matches. Inherited/composed route annotations and framework callback wiring remain gaps.

The report requires `--with-dataflow`. Its summary states `entry_points`, `sink_sites`, `paths`, `edges`, `states`,
`truncated`, stored analysis diagnostics and any reasons (`depth`, `edges`, `states`, `paths`). A sink site is counted
once per target; a call with several targets can count more than once. Bounds can make counts partial. An empty report is not a safety
verdict. The report is available through the CLI; RPC integration is not implemented.

`--with-flows` checks selected input sources against the positional arguments of the returned candidates' terminal
symbols. It keeps every candidate and ranks paths with modeled flows first. Defaults select annotated request or
DGS input parameters in the returned entry methods; `--flow-source-name input` selects a named parameter instead,
or `--flow-source-kind CALL --flow-source-name readExternal` selects a call result. `--flow-sink-argument N` limits
the check to one argument; the default checks every positive argument index, excluding receivers. There is no
logging-specific sink or argument logic.

Each path gains a separate `flow` result: `flow_found`, `no_flow_found`, `not_established`, `no_selected_sources` or
`no_selected_arguments`. Witnesses retain source/argument locations, node IDs, call sites and reported assumptions.
Correlation matches the same entry method and sink argument; the displayed representative call route is not
verified by that match (`route_verified: false`). A truncated zero stays `not_established`. Structural path limits
apply before correlation, so ranking covers only the returned candidates. See [flow correlation options](docs/cli.md#correlate-call-paths-with-input-flows)
for independent budgets and interpretation.

The regression tests use original synthetic programs to cover helper calls, constants, overwritten inputs, shared
sinks across entry methods, arbitrary function/method/constructor symbols, assumptions and traversal bounds.
Run the compiled-binary end-to-end checks with `python3 evaluation/callpaths_e2e.py --goern bin/goern`.

For Log4Shell, a chain ending at `Logger.warn` or another logging API does not establish a path through the library
implementation to `JndiLookup.lookup`. The [CVE report](docs/cve.md) combines application flow with supplied
Gradle/Maven dependency evidence, advisory inputs, local JAR method presence and SLF4J binding evidence. JAR method
presence does not supply implementation call edges. Configuration and exploitability still require review.

See the [complete workflow](docs/workflow.md), [call graph CLI reference](docs/cli.md#query-the-call-graph) and
[Java analysis boundaries](docs/java-analysis.md).

## How close is Goern to Joern?

Goern has a working foundation for application call graphs and bounded input-to-sink investigation. Full Joern
parity remains unverified and incomplete. Traversing a graph is implemented; finding the correct callees and
recovering types across files and dependencies remain the larger accuracy challenges.

| Area | Current evidence and remaining limits |
| --- | --- |
| Call graphs | Caller/callee traversal, source locations, recursion handling and bounds are implemented. Target accuracy depends on each language's linker. |
| Java analysis | CFG, REF, CALL, CDG, reaching definitions, annotations, Lombok logger fields and selected type/signature repairs are implemented. Full symbol/classpath solving, generic substitution, method references and library callback modeling remain incomplete. |
| Input-to-sink flows | Interprocedural queries and reports are implemented. Shared fields and unresolved-call assumptions can add candidate paths; budgets and missing links can hide paths. |
| Dependencies | Reports read supplied dependency evidence and index local JAR method presence. They do not build a call graph through dependency bytecode. |
| Language and query coverage | Goern implements a subset of Joern's frontends and query catalog. Python and JavaScript/TypeScript still have import and type recovery gaps. |
| Resource use | Saved comparisons show lower time and memory on the measured workloads. Different analysis coverage and older measurements prevent a general performance or parity claim. |

The saved [Java differential run](evaluation/compare/results/differential-java-2026-11-25.md) agreed with Joern on
111 of 123 small programs on 2026-11-25. Those programs come from Goern's own test tables, which favors Goern; the
counts are historical evidence, not a current accuracy score. The broader [measured comparison](docs/comparison.md)
also records query-level differences on Joern's own C/Python tests. The December Java fixes have not been followed
by a fresh full comparison in these saved results.

When comparing tools, keep matched sink calls, modeled call paths and input-to-argument flows separate. Agreement
with grep checks sink discovery, not path correctness. Name-only matches and function references without proven
invocation should remain candidates; an uncalled reference alone does not establish a call. Compare performance
only with the analyzed files, tool versions, rules, analysis modes and resource accounting recorded together.

Next validation: compare both tools on the same Java application revision and entry-point/sink selectors, inspect
the differing links, and test constant and overwritten inputs as well as expected flows. The first `callpaths`
report provides representative paths and graph evidence per edge; richer resolution provenance, inherited route
annotations and framework callbacks remain follow-ups. Track implementation work in the [backlog](docs/backlog.md)
and [gap register](docs/gaps.md).

The [tested API example](cpg/graph/example_test.go) shows ingestion handles, freezing,
ID translation and a cursor traversal. Use `store.Save(path)` to persist a frozen graph
and `graph.Open(path)` to map it read-only. Always close an opened graph after its readers finish.

Python builds require a C compiler and embed the pinned Tree-sitter runtime/grammar;
no Python interpreter, JVM or parser subprocess is used at runtime. `CGO_ENABLED=0`
still builds Go parsing and queries over saved graphs; new Python ingestion requires CGo.
Fully static native-parser linking has not been verified across the release matrix.

The core uses CPG 1.1 labels and scalar properties. Complete schema validation, list
properties, Rust and PHP frontends, full type recovery and parallel semantic
scheduling remain pending. Go, Java and JavaScript/TypeScript analysis run without a type
checker (see their analysis guides). Scans report candidates with explicit partial coverage.
The `.cpg` format is Goern-specific; Joern archives are not interchangeable with it.
See the [CLI guide](docs/cli.md), the [JSON-RPC server](docs/rpc.md) (`goern rpc`, stdio, bounded queries, flows and scans) and [executed PyGoat comparison](evaluation/pygoat/README.md).

## Repository layout

The complete target layout follows. Implemented slices include `frontend/{frontend,pipeline,diffgraph}.go`,
`frontend/{golang,python,c,c/preprocess,treesitter}`, `passes`, `semantics`, `query`, `scan` and CLI wiring.
Some file names below describe remaining target decomposition rather than existing files;
use `rg --files` or the plan's current entry points for the actual inventory.

```text
goern/
├── go.mod
├── README.md
├── docs/
│   ├── architecture.md
│   ├── cli.md
│   ├── format.md
│   └── benchmarks.md
├── cpg/
│   ├── schema/
│   │   ├── schema.go
│   │   └── schema_test.go
│   ├── intern/
│   │   ├── intern.go
│   │   ├── intern_test.go
│   │   └── benchmark_test.go
│   ├── internal/flat/
│   │   ├── flat.go
│   │   └── flat_test.go
│   └── graph/
│       ├── builder.go
│       ├── graph.go
│       ├── format.go
│       ├── mmap_{unix,windows,other}.go
│       ├── graph_test.go
│       ├── csr_test.go
│       ├── format_test.go
│       ├── example_test.go
│       └── benchmark_test.go
├── internal/
│   ├── cli/                           Cobra commands, JSON queries and command tests
│   ├── workload/
│   │   ├── workload.go
│   │   └── workload_test.go
│   └── memprobe/
│       ├── main.go
│       └── rss_{darwin,linux,windows,other}.go
├── evaluation/pygoat/                 Executed Joern baseline, queries and evidence
├── frontend/
│   ├── frontend.go                    [M2] Shared Frontend/AstCreator contracts
│   ├── pipeline.go                    [M2] Bounded workers, ordered merges
│   ├── diffgraph.go                   [M2] Per-worker staging lifetimes
│   ├── treesitter/lifecycle.go         [M2] Parser/tree/cursor ownership
│   ├── golang/                        Native base AST lowering and tests
│   ├── python/                        [M2] Tree-sitter lowering
│   └── cfamily/                       [M2] C/C++ lowering
├── passes/                            [M3–M4]
│   ├── scheduler.go                   Dependencies, deterministic commits
│   ├── cfg/                           Per-method control flow
│   ├── linker/                        Symbols, REF and CALL
│   ├── types/                         Type recovery
│   ├── cdg/                           Post-dominators, control dependence
│   └── reachingdef/                    Bitset data-flow solver
├── semantics/                         [M4]
│   ├── rules.go                       FlowSemantic definitions
│   └── load.go                        JSON/YAML loading and validation
├── query/                             [M4]
│   ├── cursor.go                      Fluent traversal cursors
│   ├── budget.go                      Context, depth and memory budgets
│   └── taint/                         Call-sensitive backward slicing
├── cmd/goern/main.go                  Standalone executable entry point
├── bin/goern                          Local build output; ignored by git
├── internal/rpc/                      [M5] JSON-RPC 2.0 server (`goern rpc`, docs/rpc.md)
├── report/sarif/                      [M5] SARIF reporting
└── benchmarks/                        [M5] Pinned repository workloads
```

## Memory acceptance check

Build the probe first so compiler memory is excluded from the measurement:

```sh
CGO_ENABLED=0 go build -o /tmp/goern-memprobe ./internal/memprobe
/tmp/goern-memprobe -mode build -nodes 1000000 -max-rss 150000000
/tmp/goern-memprobe -mode write -file /tmp/goern-million.cpg
/tmp/goern-memprobe -mode mmap -file /tmp/goern-million.cpg
```

On Windows, use paths in `$env:TEMP` and a `.exe` suffix. The probe reports OS peak RSS
(peak working set on Windows), live Go heap, logical storage size and a traversal checksum.
It exits unsuccessfully if the RSS limit is exceeded. Measurements include construction
and a complete traversal, rather than just an unpopulated graph or an untouched mapping.

The workload has one million nodes, five million edges across five labels, five string
columns, three uint32 columns, one byte column and one million edge string properties.
Its shared vocabulary measures structural overhead; arbitrary source text and additional
property columns can increase memory beyond any bound based solely on node/edge counts.
See [benchmark measurements and reproduction](docs/benchmarks.md).

See [architecture and milestone acceptance criteria](docs/architecture.md) and the
[binary format and lifetime contract](docs/format.md) before extending the store.

## PyGoat evaluation

The [PyGoat baseline](evaluation/pygoat/README.md) records executed Joern application
taint queries, helper-function paths and dependency-linking probes. Goern analysis is
marked unsupported because the Python frontend and semantic/query milestones are pending.
This harness supplies repeatable acceptance cases for those milestones.

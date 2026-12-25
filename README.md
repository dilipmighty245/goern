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

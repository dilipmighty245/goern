# Milestone 1 measurements

Measured on 2026-11-24 (the isolated memory table re-measured on 2026-11-25) with Go 1.27.0, darwin/arm64, Apple M4 Pro. Values below are
local observations, not cross-machine performance guarantees. MB means 1,000,000 bytes.
Linux and Windows builds were cross-compiled; runtime measurements were made on macOS.

## Isolated memory acceptance

The synthetic fixture populates one million CALL nodes and five million directed edges:
one million each of AST, CFG, REACHING_DEF, CDG and CALL. Each node has five string
columns, three uint32 columns and a byte column. REACHING_DEF edges have string properties.
There are six distinct nonempty strings, totaling 53 bytes, plus the empty string.

The fixture deliberately has a shared vocabulary, allowing structural overhead to be
measured separately from source-text cardinality. It is a storage workload, not a
semantically valid parsed program. All populated columns and edges are read after
construction or opening. The probe records the process's OS high-water resident memory
after this traversal and a garbage collection; the high-water measurement still includes
the full construction phase before that collection.

| Execution in a fresh process | Peak RSS | Live Go heap | Logical graph storage |
| --- | ---: | ---: | ---: |
| Build and fully traverse | 129,941,504 B | 77,527,176 B | 77,000,273 B |
| Build, save, fully traverse | 129,777,664 B | 77,522,256 B | 77,000,273 B |
| Open saved graph and fully traverse | 83,640,320 B | 402,480 B | 77,000,273 B |

All three executions passed the strict 150,000,000-byte peak RSS gate. Their traversal
checksums matched: `3000061500000`. Mapped pages contribute to RSS but not Go heap;
the small heap in the last row does not imply the process consumes only that heap size.

Logical storage consists of 33,000,000 property bytes, 44,000,020 CSR bytes and 253 bytes
of string data/offsets and kind boundaries. It excludes capacity slack, Go metadata,
allocator/runtime overhead, temporary ingestion arrays and file alignment/directory bytes.

Reproduce from the Go module directory, using separate process invocations:

```sh
CGO_ENABLED=0 go build -o /tmp/goern-memprobe ./internal/memprobe
/tmp/goern-memprobe -mode build -nodes 1000000 -max-rss 150000000
/tmp/goern-memprobe -mode write -file /tmp/goern-million.cpg -max-rss 150000000
/tmp/goern-memprobe -mode mmap -file /tmp/goern-million.cpg -max-rss 150000000
```

The executable reads `getrusage` on macOS/Linux and peak working set on Windows.
Windows paths and executable names must use the local platform's conventions. Unsupported
RSS measurement returns zero and fails an enabled RSS gate rather than reporting a pass.
Do not wrap `go run` or the benchmark test runner to measure this acceptance workload:
compiler memory or earlier benchmark allocations would contaminate peak RSS.

## CPU and allocation benchmarks

Command used for this sample:

```sh
go test ./... -run '^$' -bench=. -benchmem -benchtime=200ms -count=1
```

| Benchmark | Time/op | Allocated bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Build 100K nodes, 500K edges | 13.10 ms | 12,338,338 | 34 |
| Build 1M nodes, 5M edges | 120.32 ms | 122,233,312 | 33 |
| Neighbor row traversal | 7.21 ns | 0 | 0 |
| String property lookup | 4.64 ns | 0 | 0 |
| Save 100K nodes | 11.09 ms | 4,988 | 23 |
| Open/validate/close 100K nodes | 3.36 ms | 41,400 | 6 |
| Intern a repeated string | 10.32 ns | 0 | 0 |
| Intern 100K distinct strings | 3.64 ms | 3,702,720 | 17 |

`B/op` counts cumulative Go allocations during an operation, not live heap or RSS.
Neighbor traversal reads one populated row with one edge; string lookup reads one scalar
property. These are primitive operation timings, not complete query or taint-slice latency.
Save includes file synchronization; opening includes checksum and structural validation.
Repeated open benchmarks use warm filesystem caches. CPU and wall timings vary with
system load, allocator state and filesystem behavior; use repeated samples for comparisons.

The fixture's edge streams are initially ordered by source. The randomized reference
test separately verifies sorting/remapping and optional properties on shuffled edges.
Its CPU timings should not be substituted for benchmarks of unordered frontend diffs.

## Verification performed

```sh
go test ./...
go test -race ./...
go vet ./...
go test -cover ./...
go test ./cpg/graph -run '^$' -fuzz=FuzzDecode -fuzztime=10s -parallel=2
go test ./cpg/intern -run '^$' -fuzz=FuzzIntern -fuzztime=10s -parallel=2
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -o /tmp/goern-graph.test.exe ./cpg/graph
```

The tests cover typed-column round trips across all node/edge kinds, dense kind ranges,
string collisions/growth, byte ownership, zero-allocation reads, shuffled multigraphs,
parallel edges, self-edges, concurrent mapped readers, direct mapped pointer ownership,
repeat open/close, empty graphs, deterministic persistence, failed publication cleanup,
and malformed/truncated file rejection. Fuzzing recomputes checksums to exercise structural
validation and bounds rather than stopping at checksum mismatches. The two 10-second
fuzz runs completed approximately 1.33 million decoder and 1.86 million interner cases.

Measured statement coverage was 91.8% for graph, 93.9% for intern, 92.9% for flat views,
and 90.0% for schema. Low-level OS errors and impossible-in-small-tests uint32-sized
allocation boundaries are not fully covered. The probe was exercised directly in all
three modes rather than being included in unit-test statement coverage.

The M1 measurements above do not cover repository parsing or complete queries. The
medium-codebase <500 MB and sub-second analysis-query targets remain future acceptance
criteria, as described in the architecture plan.

## Initial native Go frontend and CLI

The first CLI slice adds a native Go AST parser and node/neighbor queries. On the same
Apple M4 Pro / Go 1.27.0 environment, the new benchmark sample was:

| Benchmark | Time/op | Allocated bytes/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Parse a small Go function into a frozen CPG | 115.79 µs | 94,208 | 281 |
| Execute a CLI query on a small saved graph | 70.84 µs | 67,970 | 218 |

The parse benchmark includes source discovery/read, AST construction, lowering and
freezing. It parses a small synthetic function, not a representative large repository.
The query benchmark constructs Cobra commands, opens/validates/maps a saved two-function
graph, filters a named method, encodes JSON to a discarded writer and closes the mapping.
CLI JSON encoding and command setup allocate; the underlying graph cursor still does not.

```sh
go test ./frontend/golang ./internal/cli -run '^$' -bench=. -benchmem -benchtime=200ms -count=1
```

The native executable also parsed Goern's own non-test sources, then reopened and queried
that CPG. It inspected and queried the existing one-million-node/five-million-edge fixture
with result truncation reported correctly. A Linux executable was confirmed statically
linked; a Windows executable was cross-compiled. No new repository-scale RSS claim or
taint-analysis capability follows from these checks. See the CLI guide for current limits.

## Python value-flow slice

The following later sample includes bounded ingestion, Python linking/CFG/CDG/RD,
context-sensitive queries and candidate scanning. Host: the same Apple M4 Pro, Go 1.27.0,
darwin/arm64, CGo enabled. Dependency source is included without execution or installation.
Raw memory samples are retained in `evaluation/pygoat/results/goern-measurements.json`.

| Fresh process workload, 4 parsing workers | Input | Peak RSS | Elapsed sample |
| --- | --- | ---: | ---: |
| PyGoat parse/enrich and full store touch | 116 files, 271,601 bytes | 22,544,384 B | 83.15 ms |
| PyGoat + HTTP sources parse/enrich/touch | 172 files, 837,533 bytes | 36,995,072 B | 151.74 ms |
| Same HTTP corpus, 10 parse/enrich cycles then touch | same | 47,726,592 B | 1.460 s total |
| PyGoat parse/enrich + candidate scan + touch | 116 files; 11 candidates | 24,035,328 B | 118.23 ms |
| M1 1M-node/5M-edge build/touch, CGo-linked probe | shared-string fixture | 129,859,584 B | 208.19 ms |

The application graph has 25,307 nodes, 152,038 edges and 3,496,870 logical storage bytes;
the combined graph has 65,403 nodes, 390,326 edges and 8,810,068 logical bytes (the application
graph is 3,497,365 logical bytes). The sizes were re-measured after multi-candidate dispatch, user
containers, the if-arm filter and splat-aware binding; the RSS and timing table rows above are
from an earlier run. Re-measured peak RSS: M1 gate 129,433,600 B (< 150 MB), PyGoat
24,117,248 B and the combined corpus 39,763,968 B in the memory probe (26.0 MB and 43.4 MB for the
`parse --with-dataflow` CLI). Logical
storage is not heap or RSS. These are small corpora; neither the medium-repository nor
multi-million-line gate is closed. Ten cycles are limited lifecycle/RSS evidence, not a
proof of an indefinite native allocator plateau. No equivalent Joern RSS run was measured by the memory probe.

Re-measured on 2026-11-25 with `evaluation/compare/compare.py run` (`goern parse --with-dataflow`, three runs,
median; Apple M4 Pro): the application graph has 25,791 nodes and 157,699 edges (0.1 s, 25 MiB peak over the
process tree, 4 MiB file); the combined corpus has 67,785 nodes and 416,731 edges, of which 56,346 are
reaching-definition edges (0.2 s, 41 MiB, 9 MiB file). The logical-storage and memory-probe figures in the previous
paragraph were not re-measured and predate those node and edge counts; the Joern side of the same runs
(480 MiB and 836 MiB peak, 3.0 s and 4.3 s) is in `docs/comparison.md`.

Reproduce in fresh processes, after preparing the pinned evaluation snapshots:

```sh
CGO_ENABLED=1 go build -trimpath -o /tmp/goern-python-memprobe ./internal/memprobe
/tmp/goern-python-memprobe -mode python -source /private/tmp/goern-pygoat-app -max-rss 500000000
/tmp/goern-python-memprobe -mode python -source /private/tmp/goern-pygoat-with-http -max-rss 500000000
/tmp/goern-python-memprobe -mode python -source /private/tmp/goern-pygoat-with-http -iterations 10 -max-rss 500000000
/tmp/goern-python-memprobe -mode python -source /private/tmp/goern-pygoat-app -scan -max-rss 500000000
/tmp/goern-python-memprobe -mode build -nodes 1000000 -max-rss 150000000
```

A full `go test ./... -run '^$' -bench=. -benchmem -benchtime=200ms -count=1` sample:

| New/current benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| Small Go parse through shared workers | 192.28 µs | 106,098 | 346 |
| Small Python parse | 137.17 µs | 105,878 | 402 |
| Small Python parse + all data-flow passes | 163.86 µs | 204,917 | 625 |
| Fluent exact-filter nested traversal | 307.5 ns | 0 | 0 |
| Small backward taint query, including index setup | 5.01 µs | 5,176 | 75 |
| CLI query existing small graph | 87.71 µs | 83,149 | 317 |

These fixtures differ in size, so their timings are not additive. Worker/Cobra setup
increases the small-Go-input cost relative to the earlier serial sample. Native C heap
allocations are not represented in Go B/op. Only the cursor hot loop is allocation free;
complete taint/CLI operations allocate bounded scratch and output data.

The saved regression run took 54.36 ms across 16 application case queries and 176.39 ms
across 25 combined-input queries, with maxima of 6.14 and 7.67 ms respectively. These
numbers exclude source parsing and file opening in the harness and reflect warm local
reads with fresh per-query indexes. They establish named small-corpus observations, not
universal sub-second latency or a speedup over Joern.

Verification includes native and CGo-disabled tests, race checks, vet, module checks,
`GOEXPERIMENT=cgocheck2` native frontend checks, 50 CHK/reference-graph comparisons,
semantic-rule replacement, budget/cancellation/ownership tests and retained PyGoat evidence
tests. CGo-disabled Linux/Windows binaries were cross-compiled; Linux is statically linked.
Python-native runtime/linking was verified on macOS only; its cross-platform release
matrix remains unfinished. SARIF output is validated against the official SARIF 2.1.0 JSON
schema (`scan/testdata/sarif-schema-2.1.0.json`) by `scan/sarif_schema_test.go`, with a
validator for exactly the keywords that schema uses; no external SARIF consumer (a viewer
or GitHub code scanning) has been run against it.

## C frontend and passes

Generated C project (`writeCProject` in `passes/cbench_test.go`): per file a shared
header with macros, one static global and twelve functions of about 15 lines (macros,
a loop, a switch, struct fields, a function-pointer call, a call chain), on an Apple M1 Pro,
Go 1.27, 8 workers, `-I include`:

| Project | Parse only | Parse + passes | Peak RSS (passes) | CPG file |
| --- | --- | --- | --- | --- |
| 200 files, 2,400 functions | n/a | 0.65 s (`go test -bench BenchmarkCProject`) | n/a | n/a |
| 3,000 files, 39,000 functions, 516,000 lines, 3.7 M nodes, 24 M edges | 3.6 s, 714 MB RSS | 7.2 s | 1.23 GB | 415 MB |

The 150 MB budget of the PyGoat gate does not scale to a project this size: the graph alone
is 415 MB. The first measurement of the 3,000-file project took 35 s; the function-pointer
analysis re-evaluated every value stored into a field for every call through it (quadratic
in calls times stores), and now memoizes per field and variable. Preprocessing is not a
measurable share of the profile; the largest cost is the Tree-sitter cgo boundary.

Public C corpus (48 files: Joern's own C fixtures, libtool `ltdl.c`, Go's C test files):
about 0.1 s and 23 MB without system headers; with the compiler's include directories
(`--with-include-auto-discovery`) 0.4 s and 72 MB, 2,200 headers read, 5,600 macro expansions,
no preprocessor diagnostics. Reproduce with `goern parse <dir> --language c --with-dataflow`.

Verification: `go test`, `-race`, `go vet`, `CGO_ENABLED=0` build and tests, and three fuzz targets
(`FuzzProcess` in `frontend/c/preprocess`, `FuzzParse` in `frontend/c`, `FuzzAnalyzeC` in `passes`),
each run for 30-45 s without a finding.

## C++ and the comparison with Joern

Generated C++ project (`writeCppProject` in `passes/cbench_test.go`): per file a class derived from a header's
base class, a constructor with an initializer list, twelve member functions each with a lambda, a range-based `for`, a
`try`/`catch` and a call to the previous member, plus a free function; `go test -bench BenchmarkCppProject` takes 0.44 s
and 325 MB of allocations for 200 files and 2,400 member functions (the C project of the same size takes 0.61 s and 582
MB).

Public C++ corpus (Google flatbuffers v23.5.26 `src`, `include`, `tests`, `grpc`: 187 files, 102,000 lines, 4.0 MB):
3.1 s and 161 MiB for parse plus passes, 325,000 nodes, 2.1 M edges. The first measurement did not finish in six minutes:
the function-pointer analysis followed every caller of every method name for every call through a variable (lambdas,
functors), so a query is now bounded to 20,000 expressions and a method name shared by more than eight classes is left
unresolved. Joern v4.0.690 on the same input takes 11.9 s and 1,415 MiB.

Memory against Joern, medians of three runs, peak resident size of the whole process tree (`docs/comparison.md` has the
method and every row):

| Input | Goern | Joern v4.0.690 |
| --- | ---: | ---: |
| tree-sitter C runtime, 19,000 lines | 0.4 s, 46 MiB | 5.2 s, 527 MiB |
| flatbuffers C++, 102,000 lines | 3.1 s, 161 MiB | 11.9 s, 1,415 MiB |
| PyGoat application, 8,000 lines | 0.1 s, 24 MiB | 4.7 s, 500 MiB |
| PyGoat with requests and urllib3, 25,000 lines | 0.3 s, 44 MiB | 6.6 s, 791 MiB |
| four-line C file | 0.02 s | 2.3 s, 290 MiB |

Goern's figure is the whole `goern parse --with-dataflow`; Joern's is `joern-parse` (frontend and default overlays),
whose JVM start-up is the fixed cost in the last row. Reproduce with `evaluation/compare/compare.py`.

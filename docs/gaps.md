# Gaps and limitations register

What Goern does not do, or does differently from Joern, with where it is recorded and what is planned. Status is `open`,
`partial`, `by design` or `done`. A `done` entry stays for a release so that a reader of an old report can find it.
`plan.md` 17.9 holds the Python data-flow issue register (K1 to K19); this file covers the whole project.

## Joern parity

| Gap | Status | Notes |
| --- | --- | --- |
| Joern's C library summaries (`DefaultSemantics.cFlows`) were absent | done (17.24) | `semantics/c.go`; found by `evaluation/compare`, checked against Joern v4.0.690 on five programs |
| Joern's own data-flow tests run against Goern | partial | query-level port done (232 tests, 230 checks in `passes/joerntests_test.go`, `evaluation/compare/port_joern_tests.py`): 157 exact, 73 listed in `passes/testdata/joern-tests-deviations.json` with class and reason; the real binary satisfies 219 of 230 (the rest need the pysrc2cpg fixture pipeline); not transcribed: tests that inspect ReachingDefFlowGraph, `ddgIn`, path element types or `maxCallDepth` (36 of 232). Open causes: METHOD stubs, Python module globals in functions, class members, closures, type recovery, undeclared Python names, operator names `<operator>.tuple`/`.list`/`.set`/`.dictionary` (pysrc2cpg: `...Literal`) |
| Frontends other than Go, Python, C, C++, Java (JavaScript and TypeScript have linker, CFG and data flow, no scan rules or type recovery; see docs/javascript-analysis.md) | open | Joern has Java, JavaScript/TypeScript, PHP, Ruby, Kotlin, Swift, C#, Ghidra, Jimple, ABAP, Rust; none is in Goern |
| Go passes follow gosrc2cpg and the C passes, not full Joern parity | partial (17.32) | CFG, REF, CALL, CDG, reaching definitions and taint for Go (docs/go-analysis.md); 122 programs compared with Joern v4.0.690: 93 agree; no type checker, no pointer alias map, promoted methods, method values, generics by type, fields not told apart across calls |
| Joern's query database beyond the C queries | partial | the Python catalog is small; no querydb equivalent for other languages |
| Overlays Goern does not compute: type recovery for C, type relations, `joern-slice`, `joern-export` | open | not part of M1 to M5 |
| Joern's longest-path choice per source and sink | by design | Goern reports the shortest representative; same reachability (17.18) |
| Type declarations and external method stubs | partial (2026-12-01) | Joern creates a TYPE_DECL per type met and a stub method per external callee. Goern now does the same for declarations with a body, plus external stub nodes (`passes/external.go`), TYPE/EVAL_TYPE edges from 8 source node kinds to a type node (`passes/evaltype.go`), INHERITS_FROM for C++/Java/Python (`passes/inherits.go`), ALIAS_OF for TypeScript `type` aliases, Go `type X = Y` aliases and C/C++ typedefs (`passes/aliasof.go`, 2026-12-03); all independently verified (`go build`, `go vet`, `gofmt -l`, full `go test ./...` clean; see docs/type-edges-plan.md). Measured against Joern v4.0.690 on 2026-12-03 (`evaluation/compare/results/types-2026-12-03.md`): see the rows below for what still differs. ALIAS_OF ends at the TYPE_DECL where Joern's ends at the TYPE node, and Goern links Go aliases that Joern's gosrc2cpg does not |
| Lombok logger fields (`@Slf4j` and kin, G1): `log.info(..)` was `<unresolvedNamespace>.info` | done (17.35 WP-A) | `frontend/java/types.go`, `lombok_test.go`; on medium Java project the CALLs named trace/debug/info/warn/error with an `org.slf4j.Logger.<name>:` full name went from 43 to 4,243 and `<unresolvedNamespace>` from 4,082 to 146. Not modeled: `@Getter`/`@Setter`/`@Data`/`@Builder` and other generated members, `lombok.config` field name |
| SLF4J facade sinks in `goern report` (`org.slf4j.Logger.*`, reported apart from log4j counts) | done (17.35 WP-D) | `report/binding.go`, `specs/log4shell.json`, docs/cve.md. Reaching Log4j needs a Log4j binding in a complete runtime tree; `possible` only then. Not modeled: Log4j/Logback configuration, binding precedence, other facades (JCL, JUL bridges), Kotlin/Scala loggers |
| CVE-equivalent layer (Joern guide's dependencyFlowReport; G8 servlet call-result sources) | partial (17.35 WP-B) | `goern report`, docs/cve.md. Dependency facts come from build-tool text (never run by Goern), advisories from an OSV snapshot, jar methods from a read-only jar index; the flow half uses `query flows`. A servlet `request.getParameter(..)` CALL source reaches a log4j sink in `internal/cli/report_java_test.go`. Not claimed: Joern parity beyond the tested log4shell shapes; no network lookups; the verdict is always REVIEW |

## Python

| Gap | Status | Notes |
| --- | --- | --- |
| Comprehensions and generator expressions, `as` patterns | done (17.25) | lowered as pysrc2cpg does; generators are eager as in Joern |
| K1 caller assumption for unresolved same-named callers | by design | user decision, strict mode kept |
| K5 heap model: sets, tuples, class attributes, reflection, async | partial | lists done |
| K14 property descriptors, `getattr`/`setattr` | partial | |
| Import statements as `UNKNOWN` | by design | the linker reads them |

## C and C++

| Gap | Status | Notes |
| --- | --- | --- |
| Aliases across calls | open | Joern's pointer-alias map is ported within a function |
| Types of field-access and call results | open | queries that need them do not match |
| `setjmp`/`longjmp`, computed goto, inline assembly | open | |
| C++ templates are not instantiated; overloads resolve by argument count and the declared types of variable and literal arguments (local classes are done); operator overloads, implicit constructors and destructors | open | `docs/c-analysis.md` |
| A header's language is decided by its text, not by who includes it | open | c2cpg decides by inclusion |
| Struct and enum declarations without a body, typedef names as type declarations | mostly done (2026-12-03) | Typedefs, forward declarations, anonymous typedef'd composites, local typedefs, C++ `using X = T;` and `friend Bar;` follow Joern v4.0.690 (`frontend/c/typedefs.go`, docs/c-typedef-typedecl-spec.md). Measured on 50 small cases: C 23/25 TYPE_DECLs and 24/25 ALIAS_OF agree, C++ 10/10 (`evaluation/compare/results/types-2026-12-03.md`). Still open: `typedef` after an attribute/`const`/`[[..]]` (Tree-sitter parse error), nested composites in C (36 Joern-only on the tree-sitter runtime), `ANY` for typedef targets that do not resolve (14), typedef chains across files |
| TYPE_DECL per function definition | open | Joern makes one (603 of the 657 TYPE_DECLs Goern lacks on the tree-sitter C runtime, 765 against 124 in all); Goern makes none. Goern's `typeDecls` count is therefore far below Joern's on C |
| TYPE nodes, TYPE -> TYPE_DECL REF edges and EVAL_TYPE coverage | open | Tree-sitter runtime: 308 TYPE nodes against 936, 0 REF edges against 936, 9,075 EVAL_TYPE edges against 49,037. Goern types Locals, Members and a few more node kinds; Joern types identifiers, calls, literals and returns too (same gap as "expression types") |
| INHERITS_FROM breadth | open | Joern links every Java class and interface to `java.lang.Object` and links library bases (`ArrayList`); Goern links explicit in-project bases only (Java 0/5 cases agree). JavaScript and Python inheritance: Goern none/partial (JS 0/2, Python 0/3; Joern's Python also builds `<module>`, `<body>`, `<fakeNew>` and `<meta>` TYPE_DECLs) |
| Inactive code and `#include` in inactive branches | by design | kept as c2cpg does; the include is not read |
| Memory at 500,000 lines: 1.2 GB | open | the graph is 415 MB; the 150 MB gate of the Python slice does not scale |

## Platform

| Gap | Status | Notes |
| --- | --- | --- |
| JSON-RPC | stdio done; HTTP open | `goern rpc`, `docs/rpc.md`. No HTTP/socket transport, no authentication, no resumable or paged results, no per-client quotas; graph.open reads any file the process can read; a client that stops reading can stall the workers writing to it (bounded by the queue limits); scan parsing memory is not bounded per request |
| SARIF validation against the official schema | done (17.28) | `scan/sarif_schema_test.go` validates Python and C output (findings, none, truncated, Unicode, space, percent and backslash in paths) against the official 2.1.0 schema (`scan/testdata/sarif-schema-2.1.0.json`, draft-04) with a small validator for the keywords the schema uses; no defect found. The validator is not a full JSON Schema implementation (a test fails if the schema starts to use another keyword); real Windows drive paths were not scanned |
| Native release matrix | open | built and tested on macOS arm64 only; Linux and Windows linkage unverified |
| Repository-scale gates in CI | open | benchmarks are recorded, not enforced |

## JavaScript
Base graph and passes (docs/javascript-analysis.md). TypeScript is supported (declared types only). Open: type recovery, TypeScript decorators, `implements`, enum initialisation, scan rules, package and tsconfig-path resolution (relative `require`/`import` is followed), function values passed as arguments or returned, prototype assignment, decorators, dependency nodes.

## Go

| Gap | Status | Notes |
| --- | --- | --- |
| No type checker: receivers and variables are typed only where the syntax states it | open | `x.m` resolves by name, arity and declared type, up to the candidate cap |
| Promoted methods of embedded fields, method values, interface embedding, generic instantiation by type, `init` order, build tags, cgo | open | |
| Pointer alias map for Go, value-receiver copies | open | `p := &s; p.f = v` does not reach `s.f`; a value receiver is treated like a pointer receiver |
| Fields are not separated across a call; a callee of a callee's store is not expanded | by design | Joern's rules (the argument is the whole object; output arguments expand once) |
| Multiple results are one value; `range` taints key and value alike | by design | as gosrc2cpg's range lowering; Joern drops all but the first variable of a tuple assignment |
| `x.f, err = g()` is not a definition of `x.f`; tuple assignment to a global is not shared across functions | open | |
| `defer`/`go` placed at the statement; `panic`/`recover`, goroutine concurrency, `select` order | open | |

## Java (stage 2: passes)

| Gap | Status | Notes |
| --- | --- | --- |
| No symbol solver: a call is resolved by the full name the frontend gave it, else by name, argument count, declared receiver class and `inherits_from`; library signatures are `<unresolvedSignature>` | open | `docs/java-analysis.md`; the types of call results and of other files' classes in the same package are not known (`System.out.println` is `<unresolvedNamespace>.println`) |
| External METHOD stubs are untyped | partial (2026-12-25) | Stubs now carry a signature, parameters `p0`..`pn` of type `ANY`, an empty block and a `METHOD_RETURN`, as Joern's method stub creator makes them (`passes/external.go`); they do not have the real parameter or return types. Joern's Java queries flow into stub parameters: the scan ports match by class, method and arity and end at the call argument; `SpringExpressionLanguageInjection` and the Android bundles are not ported. ANNOTATION nodes (and their parameter, literal and array children) are lowered since gap G2 (`docs/java-analysis.md`, Annotations); `goern opengrep scan` reads them for annotation-based sources (`docs/opengrep.md`); no built-in scan or report rule does |
| Generics are erased; overloads are narrowed by the declared types the frontend records only | open | |
| Library summaries: only Joern's `javaFlows`, and only for the signatures the frontend can name | by design | the four that Joern's own solver resolves without dependencies are `String.split`, `String.compareTo`, `PrintStream.print`, `PrintStream.println` (and the `PrintWriter` ones); the rest name classes whose types need the jar |
| Joern models `break label` as a jump to the label, which precedes the loop; an arrow `switch` rule falls through; a `catch` is not reached from a `throw` or a call of its `try` | Goern differs | Goern follows Java: checked against Joern v4.0.690 (`docs/java-analysis.md`) |
| Fields shared by the methods of a class and its subclasses (and static fields by every method), lambda and anonymous-class captures | not in Joern | context-free heap edges as for C++ data members; instance-insensitive |
| Inner-class access to the enclosing object is found by name only; interface static and default initialization order, `finally` after an abrupt exit, exceptions that leave a callee, reflection, streams | open | |
| The `this` parameter has AST order 1 (Joern: 0) | open | queries here use the parameter index |

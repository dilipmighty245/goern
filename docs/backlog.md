# Goern backlog

Prioritised work remaining for the Go rewrite of Joern. Written 2026-12-18 from a Joern-first comparison: file and line
counts and the project's own gap notes. Sizes are rough. Effort is in person-weeks of focused work.

End goal: work like Joern with less resource use, and find sinks. Focus order: **Java, Python and Node (npm) projects
first**, then C/C++, then the rest.

## Resume checkpoint (2026-12-29)

The call-path reporting slice is implemented. `561e570` added `query callpaths`; the follow-up adds optional
`--with-flows` correlation for arbitrary function, method and constructor symbols, not one particular API family.
The parser and taint semantics are unchanged. No complete Joern parity or runtime-execution claim follows.

- Implementation: `query/callpaths.go`, `query/callpathflows.go`, `internal/cli/callpaths.go`,
  `internal/cli/callpathflows.go`. Unit/CLI tests are alongside them; the standalone compiled-binary E2E driver is
  `evaluation/callpaths_e2e.py`. Usage, budgets and result meanings are in `docs/cli.md` and `docs/workflow.md`.
- Sources are selected in the returned entry methods; sinks are selected by full-name regex, with all positive
  argument indexes checked unless one is chosen. Sources can be parameters or call results. The annotation
  defaults are Java-specific; explicit entry/source selectors work on other supported analysis languages.
- Correlation is by source-owning entry method and exact sink argument. It does **not** verify the displayed
  representative call route (`route_verified: false`). Actual flow nodes/call sites and reported assumptions stay
  in the witnesses. All candidates remain visible and are ranked by the modeled flow evidence.
- Structural limits precede correlation. Flow limits are separate and shared across the selected arguments;
  unmatched candidates remain `not_established` if the search is incomplete. Neither an empty source selection
  nor a completed zero establishes safety. RPC integration, inherited/composed annotations and callback wiring
  are still outside this slice.

Resume from the repository root:

```sh
git checkout dev
git pull --ff-only origin dev
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
python3 evaluation/callpaths_e2e.py --goern bin/goern --output /tmp/goern-callpaths-e2e.json
go test ./...
go test -race ./...
go vet ./...
# Optional Go-only build and E2E check without CGo:
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build -o /tmp/goern-no-cgo ./cmd/goern
python3 evaluation/callpaths_e2e.py --goern /tmp/goern-no-cgo --languages go
```

Validation on macOS arm64: full tests, full race-detector tests and vet passed. The compiled-binary E2E driver
passed all seven language modes (Go, Python, C, C++, Java, JavaScript, TypeScript), with one helper-mediated input
flow, two constant/overwritten-input negatives, text/JSONL output, deterministic ordering, missing arguments,
state limits and deadlines checked per language. The full non-CGo suite and the Go-only compiled-binary E2E
check also passed. All fixtures are original synthetic code. Generated binaries,
graphs, raw reports and private review inputs are not part of the change.

Next work for this slice, before claiming broader coverage:

1. **Budget fairness and completion accounting.** A heavy sink can consume the shared flow budget and leave later
   checks incomplete. Reuse the existing taint batching/indexing design, but retain explicit total bounds and
   per-sink completion evidence. Add a synthetic high-fanout regression before changing scheduling; do not just
   increase defaults or turn a truncated zero into a negative result.
2. **Displayed route alignment.** Compare actual value-flow call-site witnesses with the representative structural
   route, or render the flow-derived route separately. Keep `route_verified: false` until this is tested across
   shared helpers, recursion, multiple targets and context-free heap edges.
3. **Source coverage and resolution provenance.** Broaden configurable source models and preserve how callees were
   resolved. Sources inside helpers, name-only call-result matches, callback wiring and Java classpath/type
   resolution remain accuracy gaps. Avoid adding API-specific names to the generic query engine.
4. **Fresh Joern comparison.** Use the same public source revision, entry/source/sink selectors and explicit bounds
   in both tools, and inspect differing links and assumptions. Older differential counts are historical evidence.

The broader language/dependency roadmap below is unchanged. Continue from the relevant checkpoint and focused
tests rather than repeating a whole-repository analysis.

## Status snapshot (2026-12-25) and where to resume

Work since 2026-12-18 went into Java, in the order J1 to J18 below. Each item was written test first, checked with the
full suite (`go vet ./...`, `go test ./...`, and `CGO_ENABLED=0 go build ./...`), and most were reviewed by an independent
reviewer that tried to break them; every reviewer found something real, and the fixes are in the same commits.

Done on Java: library `INHERITS_FROM` edges (J2), static-import fields (J3), overloaded-call return types (J4),
certificate-check scan fixes (J5), record patterns (J10), external method stub shape (J11), type patterns and switch
pattern cases (J16), JDK wildcard-import resolution (part of J13), call signature and return-type repair (J17), bare class
name qualification (J18). J1, J6 and J7 were checked and need no change; J8 is mostly done.

Measured on a large local Java project (2.5M lines; numbers only, the project is not in the repository): peak memory
1.77 GB to 1.31 GB, run time 7.7 s to 8.9 s, 3,502 calls gained a type, TYPE nodes 5,941 to 5,807, external type stubs
1,306 to 1,168.

Not yet started, in the order to resume (user's focus order):

1. **npm dependency support** in `deps/` (`package.json`, `package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`, version
   resolution, advisory matching in `goern report`). About 1-2 weeks. Smallest item with a clear finish line.
2. **Python**: type recovery engine, import resolution (`IMPORT`-like data, module cache), type annotations resolved
   against imports, heap model gaps, property descriptors.
3. **Node/JS/TS**: call linker, CFG for `switch`, `require`/`import` resolution including `tsconfig` paths and
   `node_modules`, type recovery, scan rules.
4. **Java, larger items**: J12 closure capture, J13 symbol solver across files (project wildcard imports, inherited member
   classes, library types from dependency jars via `jarindex`), J14 JDK and JAR types for stubs, J15 method references,
   J19-J24.
5. **C/C++**: a `TYPE_DECL` per function definition, `TYPE` nodes, `REF` edges, `EVAL_TYPE` coverage.
6. Tooling and platform, then Go, then new frontends (Kotlin first).

Working rules that apply to every item (also in the repository README and the contributor notes):
tests first; no company or internal project names, and no personal paths, in tracked files; no binaries or files over
500 KB (a local pre-commit hook enforces it; `.gitignore` covers binaries and archives); every Java file of the frontend
needs the `//go:build cgo` tag; commits use the author tadepalli.dilip@gmail.com; push only when asked. Review the Joern
checkout for new gaps on a regular basis and append to the Review log below.

## Where goern stands

- Joern: 14 frontends (about 90k lines of Scala, plus about 17k in `x2cpg`), `semanticcpg` 8k, `dataflowengineoss` 6k,
  `console` 3.5k, `querydb` 5k.
- Goern: 5 languages (C/C++, Go, Java, JavaScript/TypeScript, Python), about 15.6k lines of frontend code and 64k lines of
  Go in total.
- Not started: Kotlin, PHP, Ruby, Swift, C#, Rust, ABAP, Jimple, Ghidra (about 52k lines of Scala).
- Call graph: Joern's is four small linker passes plus traversal steps. Goern's `query callgraph` already matches that
  traversal, so Joern's call graph is good enough as the target.
- 2026-12-29: `query callpaths` adds representative entry-point-to-sink reports in JSONL/text, with method-level Spring
  and DGS annotation candidates or explicit method selectors, source locations, graph evidence per hop and bounded
  traversal. It does not establish value flow. Inherited/composed annotations, callback wiring, richer linker
  provenance and RPC integration remain follow-ups; see `docs/cli.md`.
- 2026-12-29 follow-up: `callpaths --with-flows` correlates arbitrary sink symbols/arguments with selected input
  parameters or call results in returned entry methods. It reuses one bounded taint query, preserves per-witness
  assumptions and incomplete checks, and ranks modeled-flow candidates first. Correlation is by entry and sink
  argument; the displayed call route is not verified. Candidate limits still precede ranking. Tests cover generic
  decoder/execution APIs, constants, overwrites, shared sinks across handlers, call-result sources, Go symbols and
  limits. This does not add a new frontend, flow semantics, framework callback model or Joern parity evidence.

## Tier 1: Java, Python, Node/npm (about 12-16 weeks)

| # | Item | Notes |
|---|---|---|
| 1 | npm dependency support | `deps/` reads Maven, Gradle and Python only. Add `package.json`, `package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`, version resolution and advisory matching in `goern report`. 1-2 weeks. |
| 2 | Java symbol solver and external method stubs | The largest accuracy gap for Java: erased generics, unresolved library signatures. |
| 3 | Java type edges | `TYPE` nodes, `TYPE`-to-`TYPE_DECL` `REF` edges, `EVAL_TYPE` coverage. Finish the Java passes (data flow flag, docs, differential cases). |
| 4 | Node, JavaScript and TypeScript | Raise the per-language staging reservation in `frontend/pipeline.go`; call linker, CFG for `switch`, `REF`, reaching definitions; `require`/`import` resolution including tsconfig paths and `node_modules`; type recovery; scan rules. |
| 5 | Python | Heap model gaps (sets, tuples, class attributes), property descriptors, `getattr`/`setattr`, inheritance edges and MRO resolution. |
| 6 | Query catalog for Java, Python and JavaScript | Joern's `querydb` has Java queries; goern's Python catalog is small and JavaScript has none. |

## Java work items (scan of 2026-12-25)

Found by comparing Joern's `javasrc2cpg` with `frontend/java` and `passes/`. Items marked "check" come from greps and still
need a test before they count as gaps. Each item gets a failing test first.

| # | Item | Status |
|---|---|---|
| J1 | `FILENAME` on `<clinit>` (static initialiser method) | **no gap**: every goern node already carries `FILENAME`; regression test `TestStaticInitializerHasFilename` added 2026-12-25 |
| J2 | `INHERITS_FROM` to library bases (`java.lang.Object`, `Enum`, `Exception`, `Runnable`) | **done 2026-12-25**: `passes/inherits.go` resolves a base to the external stub of exactly that full name when no analysed class matches; tests in `passes/inherits_test.go` |
| J3 | `Type.member` after a static wildcard import must not become a field of an unresolved wildcard | **done 2026-12-25**: the qualifier case already held; an unknown name after a single static import or one static wildcard is now a static field access on the imported class (`name()` in `frontend/java/expressions.go`); a type-like qualifier is left alone |
| J4 | Deterministic return type for unresolved overloaded calls | **done 2026-12-25**: an unqualified call that matches several same-arity overloads (varargs included) takes the declared return type when every candidate in the innermost declaring type and its analysed supertypes agrees and the type is concrete, else `ANY` (`agreedReturnType` in `frontend/java/expressions.go`); the signature stays unresolved |
| J5 | Java scan rules: `Runtime.exec` call match, certificate-check false results | **done 2026-12-25**: `Runtime.exec` already matched calls (rule text updated); the certificate check now also flags a verifier that always returns `true` (it only accepted the literal `1`) and flags a bare `return` only in a void method. Tests in `scan/java_test.go`. **Open follow-up:** `SSLEngine` and `SSLSession` imported through `javax.net.ssl.*` do not resolve, so the validator signature does not match; this needs wildcard-import type resolution (J13) |
| J6 | `yield` is still `UNKNOWN`; verify Joern's behaviour before lowering it | **no gap, kept as is**: checked 2026-12-25, `javasrc2cpg` has no yield handling and also leaves it `UNKNOWN`, so goern matches. Lowering it (a return-like node) would help data flow through switch expressions but would diverge from Joern; optional later |
| J7 | Implicit `Object` base for anonymous classes, lambdas and enum-constant bodies | **no gap**: anonymous classes inherit their declared base (`Object` for `new Object(){}`), lambdas inherit `Object`, enum-constant bodies inherit their enum; regression test `TestAnonymousAndConstantBodyBases` added 2026-12-25 |
| J8 | Pattern-binding `LOCAL` hoisted to method scope; same-named patterns collide | **mostly done 2026-12-25** with J16: a `case` binding is a LOCAL of its own entry block and a record pattern reuses a LOCAL of the same name and type in the same block. **Open:** an `instanceof` binding is still declared for the rest of the enclosing scope, where Java scopes it to the true branch (or to the code after `if (!(o instanceof T v)) return;`); after `if (o instanceof Integer s) {..}` a field `s` is shadowed. Joern hoists pattern LOCALs too, so this is not a parity gap |
| J9 | Java frontend is unavailable without cgo; make a `CGO_ENABLED=0` CI run fail loudly | open. Note: `recordpatterns.go` (J10) lacked the `//go:build cgo` tag, so `CGO_ENABLED=0 go build ./...` failed on `dev` from the J10 commit until the wildcard-import commit; a CI step that builds and vets with `CGO_ENABLED=0` would have caught it |
| J10 | Record patterns in `instanceof` and `switch` | **done 2026-12-25** (`frontend/java/recordpatterns.go`): `instanceof R(..)` and `case R(..)` lower to `logicalAnd(instanceOf checks, { binding = ((R) v).component(); ...; true })`, with a `$objN` temporary per nested record, `var` typed from the declaration and `_` binding nothing; a switch over a non-name selector evaluates it into a temporary. Checked by two independent reviewers. **Open limits:** a record declared in another file gets the check and the LOCALs but no accessor assignments (needs the cross-file index, J13); a qualified record name `Outer.Rec(..)` does not parse as a record pattern in the grammar goern uses; a nested record is always checked with its own `instanceOf`, where Joern omits it when the declared type already matches; a static block's binding can resolve to a field initializer's LOCAL of the same name |
| J11 | External method stubs: signature, parameters, return type, modifiers | **done 2026-12-25** for the Joern shape (`passes/external.go`): signature, AST parent `NAMESPACE_BLOCK` `<global>`, parameters `p0`..`pn` of type `ANY` derived from the arguments of the calls (reconciled to the widest range when calls disagree), an empty block and a `METHOD_RETURN` `RET`; TYPE_DECL stubs get the same AST parent and the file name `<unknown>`. A call with no arguments gets no parameters (Joern adds a stray `p0`). **Cost:** +112 nodes on an 11-file project (998 to 1,110), about 3% more memory on a large one. **Open:** real parameter and return types from the library (needs JDK or JAR type information, J14); TYPE_DECLs referenced only through EVAL_TYPE, inheritance or locals are still not stubbed |
| J12 | Lambda, anonymous and local class capture modelling | open (L) |
| J13 | Symbol solver (cross-file, wildcard and inherited-member resolution) | partly done 2026-12-25: **wildcard imports of JDK packages resolve** through an embedded table of the JDK's exported public classes (`frontend/java/jdkclasses.txt`, generated by `frontend/java/tools/GenJdkIndex.java` from JDK 17.0.18; names only). Precedence follows Java: a type declared in the file, a single-type import, a class of the same directory (sibling file), a static-imported member class, then the on-demand imports; a name two wildcards provide stays unresolved; `java.lang` is covered by the curated list only, because the same-package check cannot be complete. **Open:** non-JDK packages (project dependencies; `jarindex` could supply them), member classes inherited from a supertype in another file, a class of the same package in a file outside the directory, JDK 21 additions, member-class wildcards (`import java.util.Map.*;`), cross-file calls and fields (L) |
| J14 | JDK, JAR and classpath type solving | open (L) |
| J16 | Switch pattern cases and guards | **done 2026-12-25**: a pattern case is `IF(match) { IF(guard) { statements } }` with the bindings as LOCALs at the start of the entry, as in Joern; a type pattern (`case T v`, and `x instanceof T v`) is `logicalAnd(instanceOf, { v = (T) x; true })`, so a value now flows into the binding; a non-name selector is evaluated once, as the condition of the switch, into a temporary; the variables of a colon-form case stay visible to the later cases. Two reviewers; tests in `frontend/java/frontend_test.go` |
| J17 | Repair unresolved-signature calls by argument type | **done 2026-12-25** (`javaLinker.repair` in `passes/java.go`): goern's linker already linked such calls across files; a call linked to exactly one method now also takes that method's signature and return type (and an EVAL_TYPE edge). It is repaired only when the receiver has a type of its own and the receiver's class declares the method (not an inherited one, not a constructor), when no other overload could take the arguments or exactly one matches their types exactly, and a return of `java.lang.Object` (usually an erased type variable) is left `ANY`. On the first 100,000 calls of a large project 3,502 `ANY`-typed calls became typed. One reviewer found two wrong repairs in the first version (a lenient array overload, a name-only receiver); the first is fixed. **Open:** a type-like name that could be a statically imported library constant is taken for a class (needs a symbol solver); erased generic returns stay `ANY` instead of being substituted from the receiver's type arguments (J21) |
| J18 | `EVAL_TYPE` normalisation: bare class names | **done 2026-12-25** (`passes/qualify.go`, run before the stubs for Java): a bare name in a node's `TYPE_FULL_NAME` (a same-package class declared in another file, which the per-file frontend cannot qualify) takes the full name of the one top-level class of that name declared in the same directory; a name left alone when a member or local class of the file has that name, or when the file extends something and a project class declares a member class of that name. On a large project 6,249 names were qualified, TYPE nodes fell from 5,941 to 5,807, bare class names from 815 to about 680 and the external type stubs from 1,306 to 1,168. The same change closes each intermediate rebuilt graph as soon as the next stage has copied it: peak memory on that project fell from 1.77 GB to 1.31 GB, at about 19% more time (the extra rebuild). One reviewer found the two shadowing cases above. **Open:** the remaining bare names are classes of other packages reached through a project wildcard import, and library types (J13); a package that differs from its directory; calls' `METHOD_FULL_NAME` qualifiers are not rewritten |
| J15, J19-J24 | Method references,  binding table for library supertypes, JVM-style signatures, generics, per-construct test corpus, Lombok accessors and builders, library member tables | open |

## Review log

The Joern checkout is compared with goern on a regular basis (new upstream commits in frontends, semantics and
data-flow). Each review appends a line here.

- 2026-12-25: first full review (8 scans); see the status snapshot at the top for what was done after it. Java, Python, Node/npm and the C/C++ type work are ranked above. Upstream
  commits to check against goern: static wildcard imports, overloaded-call return types, `<clinit>` file name,
  `Runtime.exec` and certificate-check query fixes.

## Tier 2: C/C++

- A `TYPE_DECL` per function definition (603 of the 657 `TYPE_DECL`s missing on the tree-sitter C runtime).
- `TYPE` nodes, `REF` edges and `EVAL_TYPE` coverage (936 / 936 / 49,037 in Joern against 308 / 0 / 9,075 in goern).
- Aliases across calls, types of call and field-access results, templates, nested composites, `ANY` for unresolved typedef
  targets.

## Tier 3: tooling and platform

- `joern-slice` equivalents (data-flow and usage slicing), `joern-export` (DOT, GraphML), call-graph DOT export,
  `joern-vectors`.
- HTTP transport with authentication for the JSON-RPC server.
- Linux and Windows builds (macOS arm64 only so far), CI-enforced performance gates, memory at 500k lines (1.2 GB).

## Tier 4: Go, then new frontends

- Go: a type-resolution layer, embedded-method promotion, interface embedding, pointer aliasing.
- New frontends, about 6-10 weeks each: Kotlin (reuses Java machinery), PHP, Ruby, C#, then Rust and Swift (Joern's largest
  at 16.5k lines), then Jimple, Ghidra and ABAP.

## Ideas from the OpenGrep call graph

Joern's call graph is the target. The OpenGrep project index is OCaml, so it can be studied for ideas but not ported
directly; check its licence before adapting anything. Worth borrowing:

- Structural dispatch for Go interfaces and interface embedding.
- Per-language import and module resolution (tsconfig paths, Go modules, Python `__init__` re-exports).
- C3 method-resolution order for inherited methods (Python, Java).
- Reachability over a call-graph subgraph with a depth budget and an SCC fixpoint, if interprocedural taint needs to be
  faster.

## Totals

Tier 1 to Tier 3 is about 4-5 months of focused work for parity on the five existing languages. Tier 4's new frontends are a
further 6-12 months or more.

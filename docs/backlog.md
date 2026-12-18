# Goern backlog

Prioritised work remaining for the Go rewrite of Joern. Written 2026-12-18 from a Joern-first comparison: file and line
counts and the project's own gap notes. Nothing was built or run for it, so the sizes are rough. Effort is in
person-weeks of focused work.

Focus order: **Java, Python and Node (npm) projects first**, then C/C++, then the rest.

## Where goern stands

- Joern: 14 frontends (about 90k lines of Scala, plus about 17k in `x2cpg`), `semanticcpg` 8k, `dataflowengineoss` 6k,
  `console` 3.5k, `querydb` 5k.
- Goern: 5 languages (C/C++, Go, Java, JavaScript/TypeScript, Python), about 15.6k lines of frontend code and 64k lines of
  Go in total.
- Not started: Kotlin, PHP, Ruby, Swift, C#, Rust, ABAP, Jimple, Ghidra (about 52k lines of Scala).
- Call graph: Joern's is four small linker passes plus traversal steps. Goern's `query callgraph` already matches that
  traversal, so Joern's call graph is good enough as the target.

## Tier 1: Java, Python, Node/npm (about 12-16 weeks)

| # | Item | Notes |
|---|---|---|
| 1 | npm dependency support | `deps/` reads Maven, Gradle and Python only. Add `package.json`, `package-lock.json`, `yarn.lock`, `pnpm-lock.yaml`, version resolution and advisory matching in `goern report`. 1-2 weeks. |
| 2 | Java symbol solver and external method stubs | The largest accuracy gap for Java: no `Object` or library-base `INHERITS_FROM`, erased generics, unresolved library signatures. |
| 3 | Java type edges | `TYPE` nodes, `TYPE`-to-`TYPE_DECL` `REF` edges, `EVAL_TYPE` coverage. Finish the Java passes (data flow flag, docs, differential cases). |
| 4 | Node, JavaScript and TypeScript | Raise the per-language staging reservation in `frontend/pipeline.go`; call linker, CFG for `switch`, `REF`, reaching definitions; `require`/`import` resolution including tsconfig paths and `node_modules`; type recovery; scan rules. |
| 5 | Python | Heap model gaps (sets, tuples, class attributes), property descriptors, `getattr`/`setattr`, inheritance edges and MRO resolution. |
| 6 | Query catalog for Java, Python and JavaScript | Joern's `querydb` has Java queries; goern's Python catalog is small and JavaScript has none. |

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

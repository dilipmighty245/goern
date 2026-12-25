# Go analysis

Goern lowers Go with the standard library's `go/parser` (no compiler, no build, no network, no cgo; language `GOLANG`) and runs the
same semantic passes as for C on the result: CFG, REF, CALL, CDG, reaching definitions, and the taint search over them. The reference
is Joern's `gosrc2cpg` (lowering) and `dataflowengineoss` (passes); every difference is listed below. Goern does **not** have full Joern
parity for Go: see *Limits*. A query that finds 0 paths is never a safe verdict.

```sh
goern parse src --language go --with-dataflow -o go.cpg
goern query flows go.cpg --source-name source --sink-name sink
```

Layer `go_dataflow`, linker pass `go-linker`, `capabilities` lists `go` under `analysis_languages`. File discovery, `--include-tests` and the
rule that a file which does not parse fails the run are the Go frontend's, unchanged.

## Lowering (`frontend/golang`)

What Joern's gosrc2cpg does is kept; what it does not do (and what the passes need) is added and marked here.

| Go | Graph |
| --- | --- |
| `f(x)` | `CALL f`, arguments from 1 |
| `x.m(y)` | `CALL m`, receiver `x` is argument 0 (with a `RECEIVER` edge, as `callAst` in gosrc2cpg), arguments from 1 |
| `pkg.f(y)` | `CALL f` without receiver, `METHOD_FULL_NAME` = `<import path>.f`; `pkg` is found from the file's imports (alias, else the last path element without a `vN` suffix) unless a local name hides it |
| `func(){...}()`, `fs[0](x)`, `f()(x)` | `CALL <operator>.pointerCall`, the called expression is argument 0 (as for C) |
| `int64(x)`, `[]byte(s)`, `(*T)(p)` | `<operator>.cast`: argument 1 a `TYPE_REF`, argument 2 the value |
| `func` declarations | `METHOD`; a method's receiver is `METHOD_PARAMETER_IN` index 0, parameters from 1; every parameter has a linked `METHOD_PARAMETER_OUT` (Joern's MethodDecoratorPass) created after the body |
| function literal | a `METHOD` named `<lambda>@file:line:col` and a `METHOD_REF` with a `REF` edge to it |
| package-level `var`/`const` | `LOCAL` of the file's `<global>` method (as c2cpg), their initializers are its statements (Joern uses `MEMBER`s and a package constructor) |
| `a, b := f()`, `var a, b = f()` | one assignment whose target is `<operator>.tuple_pattern(a, b)` (Joern keeps the first variable only) |
| `a, b = b, a`, `a, b := 1, 2` | a `BLOCK` (`CANONICAL_NAME` `multi_assign`) of one assignment per target; the control flow evaluates every right side first (Joern pairs them sequentially, which breaks a swap) |
| `for k, v := range x` | a `FOR` whose header is `(k, v) = <operator>.range(x)` as in gosrc2cpg; `for range x` is the range call alone |
| `switch`, type switch, `select` | `SWITCH`; every clause is a `JUMP_TARGET` (`case`/`default`) holding the selector expressions or the communication, then a `BLOCK` with the statements |
| `L: stmt`, `break L`, `continue L`, `goto L`, `fallthrough` | a `JUMP_TARGET` named `L`; the branch is a control structure carrying the label as its name (gosrc2cpg drops labels, `select`, `defer` and `go`) |
| `defer f(x)`, `go f(x)` | `CALL <operator>.defer` / `<operator>.go` with the call as argument 1 |
| bare `return` in a function with named results | a `RETURN` whose children are identifiers of the named results |
| `make([]int, n)`, `new(T)` | the type is a `TYPE_REF` argument, not an unknown expression |
| `T{a: 1}`, `[]T{{a: 2}}` | the keys of a struct literal are `FIELD_IDENTIFIER`s (decided by the syntax of the literal's type; a map literal's keys are variables) |

Declared types are recorded where the syntax states them (`var x T`, `x := T{}`, `&T{}`, `new(T)`, parameters, receivers); nothing is
inferred beyond that.

## Passes (`passes/go*.go`)

`passes.Run` switches on the metadata language: `GOLANG` runs `buildCFG`, `linkGo`, `controlDependence`, `reachingDefinitions` and
`globalEdges`. Shared code changed only where Go needed it (all marked in the source): `cfg.go` (dispatch to `gocfg.go`, the label table,
`fall` in `loopTargets`), `reaching.go` (Go shares C's access-path algebra through `cLikeAccess`; channel sends), `passes.go` (language,
provenance, limitations, the `ImportSpec` unknown is not counted).

- **CFG (`gocfg.go`)**: `if` with initializer and plain `else`; `for` with initializer and update, `for cond`, `for {}` (no edge to the follow
  node), `range`; `switch` without default may match nothing, with `fallthrough` to the next clause body, `break`; type switch; `select`
  (no edge past it without a default); labeled `break`/`continue`; `goto`; parallel assignment. Calls inside `defer`/`go` sit where the
  statement is.
- **REF (`golink.go`)**: the nearest enclosing declaration: a local declared earlier in an enclosing block, `if`/`for`/`switch` header or case
  clause; a named result; a parameter; for a closure the function it is written in; then a package-level variable of the same directory.
  `x := x + 1` and `x, y := y, x` read the outer variable on the right.
- **CALL (`golink.go`)**: a plain name goes to the functions of that name in the same directory (the package), or, when a variable of the name
  is in scope, through the function values that reach it (the C function-pointer analysis, reused: assignments, parameters bound by every
  caller, struct fields assigned or set in a literal, closures); `pkg.f` to the analyzed package whose directory is a suffix of the import
  path; `x.m` to the methods named `m` with the call's argument count, narrowed to the receiver's declared type when it names an analyzed
  non-interface type with that method; for an interface or an unknown type every method of the name, and a call that would have more than
  `--max-candidates` (default 8) callees stays unresolved and is counted in `CandidateCapHits`. A call with one call as argument may spread
  its results, so arity is not checked there. A struct field holding a function (`h.run(x)`) is resolved by the values stored into fields
  of that name.
- **Unresolved calls** (the standard library, dependencies that are not analyzed, builtins such as `append`, `copy`, `len`): the same
  assumed-flow treatment as C and Python, and as in Joern, which has no default semantics for Go. Every argument flows to the result and to
  the identifier and address-of arguments (including the receiver); a path through that assumption is reported (`argument_flows`);
  `--no-argument-assumption` and `--semantics` work as for the other languages. The built-in Python mutator summaries are off.
- **Reaching definitions**: Joern's definitions (assignment, argument of a call, `++`/`--`, `&x`), access paths `.f`, `[i]`, `*`, the receiver
  and parameters defined by the call so a method that stores into a pointer, slice, map or struct receiver or parameter is seen in the caller
  (output parameters), the return value, `<global>`/closure variables shared by context-free heap edges (`heap:` property, as for C globals
  and C++ lambdas). A send `ch <- v` defines `ch`.
- **Multiple results** are one value (the union of what every `return` returns): `a, b := f()` defines both from all of it.

## Limits

- No type checker. Types come from the syntax only; a method call on a variable whose type is not stated, on a field, or on an interface is
  resolved by name and arity, up to the cap.
- Method values (`x.m` passed unbound), promoted methods of embedded fields, interface embedding, generic instantiation by type, `init`
  order, build tags, cgo, packages whose name differs from the last element of the import path and dot imports are not modeled.
- No pointer alias map for Go: `p := &s; p.f = v` does not reach `s.f` (C's map relies on `->`); a value receiver is treated like a pointer
  receiver, so a method that changes its own copy is seen as changing the caller's.
- Fields are not told apart across a call (the argument is the whole object, as in Joern): a tainted field of the receiver reaches every field the
  callee reads. A store made by a callee of the callee is not expanded (Joern's rule, tested). Struct fields are not shared between functions;
  package-level variables and closure captures are.
- A store to a member path inside a tuple assignment (`x.f, err = g()`) is not a definition; a tuple assignment to a package-level variable is not
  linked across functions.
- `range` gives both variables the taint of the ranged value, as gosrc2cpg's lowering does (the key of a slice is an index that is not tainted).
- `defer`/`go` are placed at the statement: the body of a deferred call is not delayed to the exit, a goroutine is not concurrent, `panic` and
  `recover` do not end or catch flow, `select` order is not modeled.
- 0 paths is not a safe verdict (missing edges, unresolved calls and the limits above all make a search find nothing).

## Differences from Joern (gosrc2cpg), measured

`evaluation/compare/compare.py differential --languages go` runs the 122 Go programs of `passes/gocases_test.go` (exported to
`evaluation/compare/cases.json` by `passes/differential_test.go`) through Goern and through Joern v4.0.690's `gosrc2cpg` (`--language GOLANG`;
needs the Go toolchain on `PATH` for goastgen; run 2026-11-25, results in `evaluation/compare/results/differential-go-2026-11-25.json`).
Each program has one `source()` and one `sink(x)` call; the verdict is whether a flow exists.

| | Programs |
| --- | ---: |
| Goern verdict equals the expectation of the Goern test | 122 of 122 |
| Joern verdict equals the same expectation | 93 of 122 |
| Goern and Joern agree | 93 of 122 |

The expectation is Goern's own (what the program means, plus Joern's documented rules such as no expansion of a callee's callee), so the
agreement says where the two tools differ, not that either is complete. The 29 programs on which they differ:

- Joern finds no flow where Goern does (27 programs): through `defer`, `go`, `select` and labeled `break`/`continue` (gosrc2cpg's statement
  creator has no case for them and creates nothing, which was read in its source); across package-level variables (initializer, written in
  another function, a field of one) and closure captures and writes; through `range`, `switch` (plain, with an initializer, without a tag, on
  a type), `goto`, tuple results (`a, b := f()` read through the second variable, comma-ok forms, bare return of a named result), the swap,
  a send and receive on a channel, a callee that stores through `&v`, and a variable used after a shadowing block. Joern's reasons for these
  other than the missing statements were not analyzed one by one.
- Goern finds none where Joern does (2 programs), both diagnosed against the real binary (2026-11-25, `joern-parse --language GOLANG`, then
  a script over the CPG's CFG, calls and `reachableByFlows`):
  - `switch_has_no_fallthrough`: a Joern artefact. gosrc2cpg lowers a `switch` with C's fallthrough: in its CFG the statement `x = source()` of
    `case 1` has an edge to the `case 2` jump target, and Joern reports `source()` -> `x` -> `x` in `sink(x)`. Go has no implicit fallthrough
    (`switch_fallthrough` with the keyword is the case that does flow), so Goern's no-flow is the meaning of the program and stays the expectation.
  - `closure_result_ignores_a_constant`: a batching artefact, not a Joern verdict on the program. Parsed alone, Joern finds no flow (the call
    `g(source())` resolves to `main.f.<lambda>0`, whose result is the literal `0`). The differential parses programs that share no function
    names in one directory and leaves `f` and `main` out of that test (no program calls them), but a closure of `f` is named `main.f.<lambda>0`
    in each file; the batch holds
    `closure_parameter` (`return a`) as well, gosrc2cpg creates two methods of that full name, and the call resolves to the one that returns
    its parameter. Parsing those two programs alone together reproduces the flow; Goern analyses each file's closure on its own and finds none.
    The harness's batching test (`defined` against `mentioned` names) does not see the names gosrc2cpg derives for closures, so the 122-program
    table can carry the same artefact for other closure programs; the 27 programs in the first bullet are not checked for it.

## Tests

- `passes/gocases_test.go`: the table `goCases` (122 programs: control flow, multiple assignment and results, calls, receivers, interfaces,
  closures, function values, globals, channels, `defer`/`go`); `exportedCases` in `cases_test.go` appends it for the Joern comparison; the sink
  line is found in the program, not written down.
- `passes/go_test.go`: report and provenance, resolution by receiver type and arity, the candidate cap, packages and imports, scopes, function
  values and deferred calls, documented over-approximations, determinism, a no-cgo smoke table, `FuzzAnalyzeGo`.
- `frontend/golang/lowering_test.go`: receivers, import qualifiers (including a shadowed import), assignments, `<global>`, output parameters,
  clauses/ranges/labels, struct literal keys, types.

## Measurements (macOS arm64, Go 1.26.5, medians of three, `--workers 4`)

Public corpus: the Go toolchain's own standard library sources, `_test.go` files, `testdata` and the generated `opGen.go` left out
(`net`, `crypto`, `encoding`, `text`, `html`, `database`, `go`, `archive`, `compress`, `image`, `regexp`, `strings`, `bytes`, `bufio`, `os`,
`io`, `path`, `sort`, `strconv`, `sync`, `time`; copied from `$GOROOT/src` to a scratch directory, never user code).

| Corpus | Goern parse + passes | Peak RSS | Graph |
| --- | ---: | ---: | --- |
| `net/http` (54 files, 36,650 lines) | 0.28 s | 54 MiB | 93,318 nodes, 572,469 edges; 1,597 methods, 3,439 resolved calls, 3,333 unresolved |
| 1,114 files, 323,662 lines (the list above) | 2.7 s | 424 MiB | 1,044,532 nodes, 6,585,888 edges; 14,802 methods, 36,824 resolved calls (679 indirect), 38,116 unresolved, 5,685 candidate-cap hits, 0 unknown constructs |
| `net/http`, Joern v4.0.690 `joern-parse --language GOLANG` (one run, with its default overlays, `-Xmx8g`) | 7.0 s | 1.8 GiB | |
| the 1,114 files, Joern (one run, same options) | 377.7 s | 4.4 GiB | |

Joern's figures are one run of `/usr/bin/time -l` (the largest resident set it reports, not the sampled process tree of
`evaluation/compare`) and are not the data-flow overlays alone; the Goern figures are the whole `parse --with-dataflow` process.

Identifier resolution on the larger corpus: 234,200 REF edges for 252,124 identifiers; the unresolved ones are `_`, imported package names used
as values (`syscall.EINVAL`), `iota` and assembler register constants.

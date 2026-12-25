# Remaining phases after Phase 1 (overlay edge kinds)

Status snapshot: **2026-12-03: Phases 1, 2 and 3 are done; Phase 3b (ranked follow-ups) is next.** (Originally written 2026-12-01 at a pause checkpoint.) Companion to
`docs/type-edges-plan.md` (Phase 1 detail) and `plan.md` section 17.38 (pause handoff) / `prompt.md`
(session restart entry point). This doc exists so the next session can see the whole remaining
roadmap in one place, not just the next step.

## Phase 1 status at this checkpoint (concurrent, in progress)

- External stubs, INHERITS_FROM, DOMINATE/POST_DOMINATE, TYPE/EVAL_TYPE: done, independently verified
  (build/vet/fmt/test all clean, read from the live files, not a dispatch summary).
- ALIAS_OF: **DONE, independently verified 2026-12-01 ~05:30 IST.** The build-break seen moments earlier
  (`frontend/golang/creator.go:338:51`, `current.owner` vs `graph.Handle` mismatch) was transient — the
  background dispatch fixed it itself before finishing. Re-checked directly (not from the dispatch's
  self-report, which had not even been written yet when this was confirmed — the dispatch process was
  still alive with no completion message): `go build ./...` clean, `go vet ./...` clean, `gofmt -l .`
  empty, all 17 `TestAliasOf*` tests pass (including `TestAliasOfRunIntegration_JS` and
  `TestAliasOfRunIntegration_Go`), and the full `go test ./...` suite passes with no regressions. All five
  `passes/passes.go` integration points confirmed present and correct: `AliasOfEdges` in the Report struct
  (line 86), `schema.AliasOf` in the overlay edge-kind list (line 217), the `runner.aliasOf()` call site
  (line 275), the `"alias-of"` provenance string (line 308), and the `case schema.AliasOf:` edge-counting
  switch arm (lines 389-390).
- **Phase 1 is now complete**: external stubs, INHERITS_FROM, DOMINATE/POST_DOMINATE, TYPE/EVAL_TYPE, and
  ALIAS_OF are all done and independently verified.
- Remaining housekeeping before calling Phase 1 fully closed: update `docs/gaps.md`'s "Type declarations
  and external method stubs" row to `done`/`partial` with this evidence, and update `docs/type-edges-plan.md`
  and `plan.md` section 17.38 to match (done in this same pass — see those files).

## Phase 2: C/C++ typedef-as-TypeDecl: DONE (2026-12-03)

Spec, decisions and outcome: [c-typedef-typedecl-spec.md](c-typedef-typedecl-spec.md). Typedef names are TYPE_DECLs
with `AliasTypeFullName` (`frontend/c/typedefs.go`); anonymous typedef'd structs and enums keep their members; the
ALIAS_OF pass reads `AliasTypeFullName` for C/C++ and `passes/external.go` stubs undeclared alias targets. Verified
by `gofmt`, `go build`, `go vet`, `go test ./...`, `-race` on the two touched packages and `CGO_ENABLED=0`. Still
open from the spec's out-of-scope list (also in `docs/gaps.md`): forward declarations `struct foo;`, typedefs in
function bodies, `typedef` after an attribute/`const`/`[[..]]` (Tree-sitter parse error), array/function-pointer/
reference alias text, `using X = Y;`, friend declarations, typedef chains across files, TYPE_DECL -> TYPE as the
ALIAS_OF target, and the C++ method linker not following a typedef name.

## Phase 3: Joern-parity differential re-run: DONE for the type structure (2026-12-03)

Tooling: `evaluation/compare/compare_types.py` (driver), `evaluation/compare/types` (Goern dump, Go),
`evaluation/compare/joern_types.sc` (Joern dump), `evaluation/compare/types_cases.json` (50 cases in six languages).
Run it with the Joern distribution at `/private/tmp/goern-joern-v4.0.690/joern-cli` and Java 17
(`/opt/homebrew/Cellar/openjdk@17/17.0.18/libexec/openjdk.jdk/Contents/Home`; the default `java` is 25). The distribution
was downloaded again from the public v4.0.690 release (`joern-cli-macos-arm64.zip`, sha512 verified, 1.76 GB, extracted
to `/private/tmp/goern-joern-v4.0.690`); `/private/tmp` is cleared by a reboot. Results and analysis:
`evaluation/compare/results/types-2026-12-03.md` and `.json`.

Outcome: the comparison overturned several Phase 2 decisions that had been read from c2cpg's sources, and the C frontend
was fixed to follow the binary (C TYPE_DECLs agree on 23 of 25 cases, up from 15; ALIAS_OF 24, up from 18; C++ 10 of 10, up
from 8). It also quantified what is still missing. Not done in Phase 3: a per-node EVAL_TYPE comparison, a comparison on
real Go/Java/JavaScript/Python code, a check that a typedef's `code`/line/column equal Joern's.

### Phase 3b: follow-ups ranked by measured effect (tree-sitter C runtime unless noted)

Not started: development was paused after Phase 3 at the user's request (2026-12-03).

1. **TYPE_DECL per function definition (C/C++).** 603 of the 657 TYPE_DECLs Joern has and Goern lacks. Joern's
   `AstForFunctionsCreator` makes a `methodTypeDeclNode` for each function. Read c2cpg first: it also binds the method.
2. **TYPE nodes, TYPE -> TYPE_DECL `REF` edges and EVAL_TYPE coverage.** 308 TYPE nodes against 936, 0 REF edges against 936,
   9,075 EVAL_TYPE edges against 49,037. Needs types on identifiers, calls, literals and returns ("expression types").
3. **INHERITS_FROM breadth.** Java: implicit `java.lang.Object`, library bases (stub TYPE_DECL targets; today the pass
   skips external targets). JavaScript: `extends`. Python: Joern's `<module>`/`<body>`/`<fakeNew>`/`<meta>` TYPE_DECLs.
4. **Nested composites in C** (`struct { .. } steps;` inside a struct is `Outer.steps` aliased to `steps`; 36) and the
   anonymous `<enum>N`/`Outer.<type>N` names (4).
5. **Unresolved typedef targets** as `ANY` (14 on the runtime), which needs the project's include graph or a resolved-name
   set; Goern keeps the written name.
6. **ALIAS_OF target.** Joern's edge ends at the TYPE node and exists only where a TYPE node was registered (its Go frontend
   registered none, so Joern has no Go ALIAS_OF where Goern has 2). Decide whether to move to TYPE targets.
7. **`typedef` after an attribute, `const` or `[[..]]`** (Tree-sitter parse error).
8. Real-code comparisons for Go, Java, JavaScript and Python, and a per-node EVAL_TYPE comparison.

## Phase 4 and beyond (already-queued backlog, unchanged by this work)

Everything in `plan.md`'s 2026-11-25 pause point and `prompt.md`'s task order is still open behind these
phases and is not restated here in full — see those files directly:
- Java passes completion (symbol resolution, javaFlows, differential cases, `--with-dataflow` for Java).
- JavaScript staging/CFG/REF/reaching-defs completion, then TypeScript follow-ups.
- `go mod tidy`.
- Remaining `docs/gaps.md` items not covered by Phases 1-3 above (interprocedural aliases, C++ templates,
  setjmp/computed goto, Python module globals/class members/closures, release matrix beyond macOS,
  additional frontends).
- RPC follow-ups (`plan.md` 17.31a).

## Standing rules for running these phases concurrently

- Disjoint file ownership per concurrent agent — e.g. one agent finishing/verifying ALIAS_OF
  (`passes/aliasof.go`, `passes/aliasof_test.go`, `passes/passes.go`'s alias-related edits) while another
  starts Phase 2's C-frontend spec, rather than two agents touching `passes/passes.go` at the same time.
- Every agent re-reads live files for line numbers/current state before editing — never trust a line
  number cited in this doc, `plan.md`, or any spec file from an earlier session.
- Verify independently after every hand-back (build/vet/fmt/test, read the actual diff) before trusting a
  dispatch's self-report, exactly as done for EVAL_TYPE and as must be done for ALIAS_OF once it lands.
- No git commands of any kind in this directory — it is intentionally left uninitialized as a git
  repository.
- Do not commit unless the user asks.

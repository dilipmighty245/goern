# TYPE / EVAL_TYPE / ALIAS_OF / DOMINATE edges: status and next phases

Status snapshot: **2026-12-03 — Phase 1, Phase 2 (C/C++ typedefs) and Phase 3 (differential run against Joern v4.0.690) complete.** (Phase 1 closed 2026-12-01 ~05:30 IST.) All six overlay-edge items (external
stubs, TYPE, EVAL_TYPE, INHERITS_FROM, ALIAS_OF, DOMINATE/POST_DOMINATE) are done and independently
verified. See `plan.md` section 17.38 for the session handoff and `docs/remaining-phases-plan.md`
for Phase 2 onward. See `docs/gaps.md` ("Type declarations and external method stubs", row under
Joern parity) for the user-facing gap this closes, and `plan.md` for the project's overall status
convention this file follows.

## Done

| Item | Where | Notes |
| --- | --- | --- |
| External METHOD/TYPE_DECL stubs | `passes/external.go`, `passes/external_test.go` | Phase-1 node synthesis; `addExternalStubs` scans unresolved Call/TypeRef full names, adds stub nodes via `graph.Rebuild`, deterministic (sorted). `TestAddExternalStubsRunIntegration` exercises it end-to-end. |
| INHERITS_FROM edges | `passes/inherits.go` | Phase-2 overlay pass; `inheritanceFromParserType` builds a `byFull` map over **non-external** TypeDecls, resolves by exact name then `hasDottedSuffix` fallback (ambiguous match emits nothing). Covers C++ (`base_class`), Java (`inherits_from`), Python (all TypeRef children). Go/JS not covered — neither frontend represents embedding/extends as a TypeRef. |
| DOMINATE / POST_DOMINATE edges | (landed earlier this phase) | Done. |
| TYPE / EVAL_TYPE edges | `passes/evaltype.go`, `passes/evaltype_test.go`, `passes/passes.go` | **Verified 2026-12-01** by independently re-reading the landed files (not just trusting the implementation dispatch's self-report) and re-running the full suite. `addTypeStubs` is a Phase-1 pass mirroring `addExternalStubs`: scans 8 source node kinds (Identifier, Local, Member, MethodReturn, Call, Literal, MethodParameterIn, MethodParameterOut) for TypeFullName values not yet backed by a `schema.Type` node, adds one stub per missing name, deterministic. `evalType()` is a Phase-2 overlay pass mirroring `inheritance()`: builds a `byFull` map of `schema.Type` nodes, emits one EVAL_TYPE edge per typed source node. All 6 `passes.go` integration points confirmed correct: Report struct fields (`TypeNodes`, `EvalTypeEdges`), the `addTypeStubs` call before `analysis.NewIndex`, `schema.EvalType` in the overlay edge-kind list, the `runner.evalType()` call site right after `runner.inheritance()`, the edge-counting switch case, and the `"eval-type"` provenance string. `go build ./...`, `go vet ./...`, `gofmt -l .` clean; all 15 EVAL_TYPE tests plus the full `go test ./...` suite pass. |

Also now done:

| Item | Where | Notes |
| --- | --- | --- |
| ALIAS_OF edges | `passes/aliasof.go`, `passes/aliasof_test.go`, `passes/passes.go` | **Verified 2026-12-01 ~05:30 IST** by independently re-reading the landed files and re-running the full suite (not trusting the implementation dispatch's self-report — the dispatch process had not even written one when this was confirmed). A transient build break was seen mid-dispatch (`frontend/golang/creator.go:338:51`, `current.owner` vs `graph.Handle` type mismatch) but the dispatch fixed it itself before finishing. `go build ./...`, `go vet ./...`, `gofmt -l .` all clean; all 17 `TestAliasOf*` tests pass (`TestAliasOfSimple`, `TestAliasOfExactMatchBeforeSuffix`, `TestAliasOfSuffixMatch`, `TestAliasOfSlashSuffixMatch`, `TestAliasOfAmbiguousSuffixEmitsNoEdge`, `TestAliasOfExternalStubTarget`, `TestAliasOfNoSelfEdge`, `TestAliasOfEmptyTypeFullName`, `TestAliasOfExternalAliasersSkipped`, `TestAliasOfWrongParserTypeName`, `TestAliasOfMultipleAliases`, `TestAliasOfDeterminism`, `TestAliasOfReportCount`, `TestAliasOfLanguageGateJS`, `TestAliasOfLanguageGateGo`, `TestAliasOfLanguageGateC`, `TestAliasOfRunIntegration_JS`, `TestAliasOfRunIntegration_Go`); full `go test ./...` passes with no regressions. All five `passes.go` integration points confirmed present and correct: `AliasOfEdges` in the Report struct, `schema.AliasOf` in the overlay edge-kind list, the `runner.aliasOf()` call site, the `"alias-of"` provenance string, and the `case schema.AliasOf:` edge-counting switch arm. |

### ALIAS_OF implementation (how it was built)

The spec (`spec-aliasof.md`, in the session scratchpad, not checked into this repo) was written against
a pre-EVAL_TYPE version of `passes/passes.go` and cites five integration-point line numbers that are now
**stale** — EVAL_TYPE's own landing touched all five same regions (Report struct, overlay edge-kind list,
pass call site, edge-counting switch, provenance string). The spec's *description* of what each
integration point must do is still correct; only the line numbers moved.

To avoid re-litigating already-decided design, the implementation dispatch was given:
- The spec in full, plus `passes/inherits.go` and `passes/external_test.go` as architecture/test-pattern
  templates (already confirmed accurate by direct reading in this session).
- `passes/evaltype.go` as the most up-to-date template for how a *new* pass wires into `passes.go`,
  since it's the most recently landed pass and shows the current line-number reality.
- An explicit instruction to re-read live files for exact line numbers/context rather than trust the
  spec's cited ones — the same instruction pattern that worked cleanly for the EVAL_TYPE dispatch.
- An explicit stop condition: if `schema.AliasOf` does not already exist in `cpg/schema/schema.go`, stop
  and report rather than inventing a schema change (the CPG schema is owned by the external
  `codepropertygraph` library, never defined in this repo).
- All 8 open design questions (DQ-1 through DQ-8) to resolve per the spec's own stated recommendation,
  with §6.1 (Go cross-package suffix resolution, `hasPathSuffix`, "Option A") called out as
  must-resolve-before-implementing.
- The standing constraint: no git commands of any kind in this directory (it is intentionally not a git
  repository right now).

Key design point carried from the spec: ALIAS_OF's resolution map must **include external TypeDecls**,
which is a deliberate divergence from `inheritanceFromParserType`'s `byFull` map (which explicitly skips
externals via `if store.Byte(class, schema.IsExternal) != 0 { continue }`). An alias can legitimately point
at a type the codebase never defines a body for (e.g. a stdlib or third-party type), so excluding externals
would silently drop real aliases.

Frontend changes in scope: TypeScript (`type_alias_declaration` → TypeRef with ParserTypeName
`"alias_of"`) and Go (`typed.Assign.IsValid()` → ParserTypeName `"alias"` + TypeRef). C/C++ is explicitly
**out of scope** for this pass — no TypeDecl is currently created for typedef names at all, which is the
same underlying gap already tracked in `docs/gaps.md` ("Struct and enum declarations without a body,
typedef names as type declarations", row 42, status `open`).

This independent verification is now done — see the "Also now done" table above.

## Future phases

### Phase: C/C++ typedef-as-TypeDecl (follow-up to ALIAS_OF): DONE 2026-12-03

See [c-typedef-typedecl-spec.md](c-typedef-typedecl-spec.md). C/C++ now emits typedef TYPE_DECLs with
`AliasTypeFullName`, and `passes/aliasof.go` covers `languageC` by reading that property (JS/TS and Go still use the
`alias_of` TypeRef child). Two decisions worth knowing: no TypeRef children are added to C TYPE_DECLs (Joern has
none), and when several TYPE_DECLs share a full name the resolution map prefers the one that is not an alias.

### Phase: Joern-parity differential re-run: DONE 2026-12-03

Run against Joern v4.0.690 with `evaluation/compare/compare_types.py`; results `evaluation/compare/results/types-2026-12-03.md`
and the ranked follow-ups in `docs/remaining-phases-plan.md` (Phase 3b). Headlines: C++ inheritance and typedef/using/
friend cases agree 10 of 10; C 23 of 25 (TYPE_DECLs) and 24 of 25 (ALIAS_OF) after fixes the comparison drove; Java
INHERITS_FROM, JavaScript inheritance and Python type declarations differ in structure; on real C code Joern has far more
TYPE_DECLs (a per-function one), TYPE nodes and EVAL_TYPE edges.

### Housekeeping

- Keep enforcing "no git commands" on every dispatch prompt targeting this directory — it is intentionally
  left uninitialized as a git repository.
- `docs/gaps.md`'s "Type declarations and external method stubs" row should be updated to reflect Phase 1
  completion, in the same style as the row's siblings (test counts; differential-comparison numbers once
  Phase 3 runs).

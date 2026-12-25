# CVE report (`goern report`)

`goern report` reproduces the shape of the Joern guide's `dependencyFlowReport` for one CVE, with evidence stated on each
line instead of `UNKNOWN`. It reads files; it never runs Gradle or Maven and never touches the network.

```
goern parse src --language java --with-dataflow -o app.cpg
goern report --cpg app.cpg --spec specs/log4shell.json \
  --deps runtime.txt --deps insight.txt --deps gradle.lockfile \
  --advisories advisory/testdata --jar-root ~/.gradle --format json
```

## Inputs

- `--spec`: JSON or YAML (unknown fields are rejected): `cve`, `component{group,artifact}`, `vulnerable_methods[{class,method}]`,
  `sources[{kind,name,code_regex}]`, `sinks[{full_name_regex,label}]`, `flow{max_states,max_depth,max_call_depth,max_paths,scratch_bytes}`
  (zero means the `query flows` default). `specs/log4shell.json` ships with parameter sources and servlet call-result sources
  (see "Call-result sources" below).
- `--spec` is repeatable and may name a directory (see "Several CVEs, one CPG").
- `--deps` (repeatable): output of `gradle dependencies --configuration runtimeClasspath`, `gradle dependencyInsight`,
  `gradle.lockfile`, `mvn dependency:tree`, or a static `pom.xml`, `build.gradle`, `build.gradle.kts`. The kind is detected.
- `--advisories`: an OSV JSON file or directory (not recursive). `advisory/testdata/GHSA-jfh8-c2jp-5v3q.json` and
  `advisory/testdata/spring4shell/CVE-2022-22965.json` are hand-written fixtures (marked FIXTURE in their `_comment`), not downloads.
- `--jar-root`: Gradle (`caches/modules-2/files-2.1`) or Maven (`repository`) cache roots, read read-only to check that the
  vulnerable methods exist in the jar. A missing jar says `jar not found`; it is never reported as absent.

## Evidence kinds

| Kind | Meaning |
| --- | --- |
| `resolved` | build-tool resolution output (tree, insight): the version the classpath uses, including forced versions (`2.25.4 -> 2.14.1`) |
| `locked` | `gradle.lockfile`: pinned, but relationship is unknown |
| `declared` | read from a build file; the resolved version is reported `UNKNOWN` with a warning |
| `cpg-resolved` / `cpg-name-only` / `cpg-syntactic` | per source or sink line: full name resolved, name matched on an unresolved call, or selected by code regex or name |
| `jar-index` | a method found in the jar's class files |

`AFFECTED` is `yes`, `no`, `unknown` or `yes-declared`. Versions use Maven ordering.

## SLF4J facade sinks (`requires_binding`)

A call through `org.slf4j.Logger` reaches Log4j Core only when a Log4j binding is on the runtime classpath:
`org.apache.logging.log4j:log4j-slf4j-impl` or `log4j-slf4j2-impl`. Spring Boot's default is Logback, and `log4j-to-slf4j` routes the
other way (log4j-api to SLF4J), so it is not evidence. A sink in the spec may therefore carry `requires_binding`: a list of at most 16
`group:artifact` coordinates (no empty entries, each at most 256 bytes). `specs/log4shell.json` has two sinks, `log4j-logger` and
`slf4j-facade` (`org.slf4j.Logger.(trace|debug|info|warn|error)`, requires the two bindings above). Specs without the field behave as before.

- Counts are given per label: `APPLICATION_SINK_CALLS_<LABEL>`, `APPLICATION_SINK_ARGUMENTS_<LABEL>`,
  `SOURCE_TO_APPLICATION_SINK_REACHABLE_<LABEL>` (label upper-cased, other characters `_`). The un-suffixed
  `APPLICATION_SINK_CALLS`, `APPLICATION_SINK_ARGUMENTS`, `SOURCE_TO_APPLICATION_SINK_REACHABLE` and `SOURCE_SINK_PAIRS` cover only sinks
  without `requires_binding`, so they stay comparable with older output. `APPLICATION_SINK` and `SINK_ARGUMENT` lines end in `label=<label>`.
- `BINDING_EVIDENCE_<LABEL>`: `present` (a binding found with a resolved or locked version in a runtime scope; the line names the
  coordinate, version, evidence kind and scope), `absent-in-input` (a complete runtime tree was given and lists no binding) or `unknown`
  (no `--deps`, a static build-file read, insight output, a lockfile, a tree of a compile or test configuration, or a binding seen only
  in a test or compile-only scope). A complete tree is `gradle dependencies --configuration runtimeClasspath` or `mvn dependency:tree`.
  A binding that is only declared in a build file is `unknown`, because forced or excluded versions are invisible to a static read.
- `SLF4J_FLOWS_REACH_LOG4J` (key: the label without `-facade`): with a reachable facade flow, `possible (binding <coord>:<version>
  present; log4j configuration not checked)` only for `present`; otherwise `not established` with the binding status and reason. With no
  reachable facade flow it says `not applicable`; without `--cpg`, `not evaluated`.
- Not checked: the Log4j configuration, whether the binding is the only one in use (Logback may win), and the message-lookup setting of the
  Log4j version. `possible` is not a finding and `not established` is not a safe verdict; the verdict stays `REVIEW`.
- JSON: `flow.sinks[]` (label, counts), `dependencies.binding_evidence[]` (status, found, reason) and `binding_dependent_flows[]`.

## Call-result sources (G8)

A source of kind `CALL` selects a call by its exact `name` (`query/select.go:41`), so `request.getParameter("p")` is a source whatever the receiver type. The shipped
specs list `getParameter`, `getHeader`, `getQueryString`, `getParameterValues`, `getParameterMap`, `getCookies`, `getReader` and
`getInputStream`. Fixture tests in `internal/cli/report_java_test.go` (a Java servlet class parsed with `--with-dataflow`, then
`goern report`) check that the result reaches a log4j sink directly, through concatenation, through a helper method hop, and through a
local variable; that `String.replace` is not treated as a sanitiser (the flow is still reported); and that a constant argument, or a
variable overwritten by a constant before the sink, does not reach the sink (the 0 then carries the not-a-safe-verdict note). Evidence:
SYNTHETIC fixtures, one flow each; no real servlet application was checked.

- A `CALL` source is matched by name only (`cpg-name-only` when the call is unresolved). `getReader` and `getInputStream` also exist on
  classes that are not servlet requests (files, sockets, processes), so they over-match: a hit is a lead for a human, not a finding.
- For `getParameterMap`, `getCookies`, `getReader` and `getInputStream` the fixtures read the value through one follow-up call
  (`Map.toString`, `Cookie.getValue`, `BufferedReader.readLine`, `InputStream.readAllBytes`); other follow-up reads are not tested.

## Truncation (G3)

`flow.batch_size` (default 0, one shared budget) searches a label's sink arguments in batches of that size, each with its own
`max_states` and `max_paths`; use it on large repositories where a few heavy sinks use up the shared budget.

A flow search is bounded by `flow.max_states`, `max_depth`, `max_call_depth`, `max_paths`, `scratch_bytes` and the `--timeout`
deadline. A count taken from a search that stopped at a bound is a **lower bound**, and the report says so; it never prints a plain number:

- `SOURCE_TO_APPLICATION_SINK_REACHABLE[_<LABEL>]: 3 (LOWER BOUND: flow search truncated by max_states)` when paths were found, and
  `... : 0 (NOT ESTABLISHED: flow search truncated by max_states; no path reported before the bound)` when none were. A truncated 0 is
  not "no flow" (K11). The same markers apply to `SOURCE_SINK_PAIRS`.
- One `TRUNCATION: <n> of <m> flow queries truncated; bounds hit: <names>; raise <flow.field ...>` line per report names the bounds
  to raise. Bound names: `max_states`, `max_depth` (path depth), `max_call_depth`, `max_paths`, `scratch_bytes`, `deadline`. A scratch
  reservation that the budget refuses and a `--timeout` deadline are treated as truncations, not as failures of the report.
- A reachable-and-truncated `binding_dependent_flows` entry is `not established`, with the truncation as the detail.
- JSON: `flow.reachable_status` (`lower_bound` or `not_established`), `flow.truncation{truncated_queries,queries,reasons}`, and per
  sink `reachable_status` and `truncation_reasons`. All are omitted when nothing was truncated, so an untruncated report is byte-identical
  to the output before this change.
- Defaults are unchanged. Raising a bound is done in the spec's `flow` block. Not done: an `--escalate` mode that re-runs a truncated
  query with larger bounds, and per-run CLI overrides of the budgets.

## Several CVEs, one CPG (G9)

`--spec` may be given more than once, and a directory stands for its `.json`, `.yaml` and `.yml` files in name order (not recursive;
an empty directory is an error). The CPG is opened once and the `--deps` and `--advisories` inputs are read once; one report block is
printed per spec, in the order given (text blocks are separated by one blank line; JSON is one object per line). All specs are loaded
and validated before anything is printed, so a bad spec prints nothing. `--timeout` applies to each spec's flow queries separately.
With one `--spec` the output is the same as before.

```
goern report --cpg app.cpg --spec specs/log4shell.json --spec specs/spring4shell.json --deps runtime.txt \
  --advisories advisory/testdata/spring4shell
goern report --cpg app.cpg --spec specs/ --deps runtime.txt
```

Sharing does not extend to the flow indexes: `query/taint` rebuilds its call-graph and reaching-definition indexes on every query, so the
saving is the process start, the CPG mapping and the dependency read, not the flow work (measurements in
`evaluation/log4shell-goern.md`).

## Spring4Shell example spec

`specs/spring4shell.json` (CVE-2022-22965, `org.springframework:spring-beans`) uses the same sources as the log4shell spec and two sinks:
`bean-wrapper-set` (`BeanWrapperImpl`/`BeanWrapper`/`AbstractPropertyAccessor.setPropertyValue(s)`) and `data-binder-bind`
(`DataBinder`/`WebDataBinder`/`ServletRequestDataBinder.bind`). Its advisory is the hand-written FIXTURE
`advisory/testdata/spring4shell/CVE-2022-22965.json` (fixed 5.3.18 and 5.2.20; lower bounds are simplified, no GHSA id is given because
the author is not sure of it). Verdict: `REVIEW`.

- The sink regexes name the library calls an application would make by hand. The Spring4Shell flaw is exploited through the framework's
  automatic binding of request parameters to a model attribute, which has no call in the application's code, so a reachable count of 0
  is expected for most Spring applications and means nothing. The spec has no `vulnerable_methods`: the exact vulnerable methods were not
  verified, so none are asserted. The exploit also depends on the JDK (9+), Tomcat/WAR packaging and the controller's parameter types; none is checked.
- A fixture test (`TestReportSpring4ShellSinksReachedFromRequestSources`) shows a `@RequestParam` and a `getParameter` value reaching those calls.

## Limits

- Declared versions cannot see forced, managed or conflict-resolved versions. A build file with `resolutionStrategy`, `force` or
  constraints is reported `unknown` with a warning, even when its declared version is in the affected range.
- A name match is not identity: a call matched by name on an unresolved receiver (`cpg-name-only`) may not be the library's method.
- Advisories are only as good as the snapshot supplied; with none, or without the CVE, `AFFECTED` is `unknown`.
- `flow_truncated` is reported per line; a truncated search is incomplete, and its counts carry `LOWER BOUND` or `NOT ESTABLISHED` (see "Truncation").
- `SOURCE_TO_APPLICATION_SINK_REACHABLE: 0` means no modeled path within the budgets and models. It is never a safe verdict.
- The verdict is always `REVIEW`. Parity with Joern is not claimed beyond the cases in `report/`, `deps/`, `advisory/` and
  `internal/cli/report_*test.go`.

# Goern vs Joern and Opengrep: what is resolved, what is missing, what can be closed

[Short answer](#short-answer)

[What the two guides do](#what-the-two-guides-do)

[Coverage: Joern guide](#coverage-joern-guide)

[Coverage: Opengrep guide](#coverage-opengrep-guide)

[Gaps and whether they can be closed](#gaps-and-whether-they-can-be-closed)

[CVE-equivalent support](#cve-equivalent-support)

[Recommended order of work](#recommended-order-of-work)

[How this was established](#how-this-was-established)

## Short answer {#short-answer}

| Question | Answer |
| :---- | :---- |
| Does Goern resolve what the Joern guide resolves? | **Yes for the code-reachability part.** Sources, application sinks, sink arguments and source-to-sink reachability are produced by `goern parse` and `goern query flows`, and the Small repository gives the same counts as the guide (5 / 1 / 2 / 1). The dependency and CVE lines of the report are **not** produced, but the Joern guide does not produce them either (`MATCHING_CPG_DEPENDENCY_RECORDS: 0`, `CVE_SINK_IN_CPG: 0`, relationship and version `UNKNOWN`). |
| Does Goern resolve what the Opengrep guide resolves? | **Mostly.** The finding (an HTTP input reaching `LOGGER.warn` at `UserController.java:50`) is reproduced. Goern has no user-written rule file, and the Opengrep report's `cve` and `vulnerableComponent` metadata and its `build.gradle` presence check have no Goern counterpart. Opengrep is far lighter on memory and time. |
| Are there gaps? | Yes, 10 are listed below. Three affect the quality of the Log4Shell result today: Lombok loggers (`@Slf4j`) are not resolved, `ANNOTATION` nodes do not exist, and a search that stops at its budget (`flow_truncated`) gives only a lower bound. |
| Can they be addressed? | Eight of the ten can, with work that stays inside Goern. Two cannot be removed (the memory and time cost of a whole-program graph, and coverage of every language the other tools support); both can only be reduced. |
| There is no CVE-equivalent support. Can it be added? | **Yes, as a new layer around the code analysis, not inside it.** Neither guide's tool does it today: in both guides Gradle and an SCA scanner resolve the dependency and match the CVE, and the analyzer only receives the result. Goern can add (1) dependency nodes read from the build tool's own output, (2) an offline match against an advisory database such as OSV, and (3) a table that maps a CVE to its sink patterns. Steps 1 and 2 are well-defined; step 3 needs curated data per CVE and is the part that cannot be automated. See [CVE-equivalent support](#cve-equivalent-support). |

## What the two guides do {#what-the-two-guides-do}

| | Joern guide (`dependencyFlowReport.sc`) | Opengrep guide (taint rule in Podman) |
| :---- | :---- | :---- |
| Input | A Java source directory plus six parameters: `cve`, `vulnerableComponent`, `componentPresent`, `cveSinkPattern`, `applicationSinkPattern` | A Java source directory plus a YAML rule and a wrapper shell script |
| Dependency evidence | Caller supplied (`componentPresent=true`); the script reads `cpg.dependency`, which is empty (0 records) | The wrapper greps `build.gradle*` for `log4j-core ... 2.14.1`; if absent, it skips the scan |
| CVE matching | None. The CVE id is a label. Gradle plus an SCA scanner do the matching | None. `cve` and `vulnerableComponent` are metadata strings in the rule |
| Code analysis | Builds a CPG and runs `ossdataflow`. Sources are parameters annotated `RequestParam`, `RequestBody`, `PathVariable`, `RequestHeader`, `CookieValue`, `InputArgument`. Sinks are the arguments of calls whose full name matches the log4j or slf4j pattern | Taint mode. Sources are annotated parameters, `getParameter(...)` and `getHeader(...)`. Sinks are `Logger.trace/debug/info/warn/error/fatal(...)` with a type constraint |
| Output | `SOURCES`, `APPLICATION_SINK_CALLS`, `APPLICATION_SINK_ARGUMENTS`, `SOURCE_TO_APPLICATION_SINK_REACHABLE`, a `REVIEW` verdict | JSON findings (rule id, file, line, code, metadata, taint path) |
| Repositories | Small (crud example), and a transitive case (`a transitive module`) | Small, Medium (`medium Java project`), Large (the Large cell is a dependency check only: 2.7 MB) |
| Resource figures in the guide | Table is empty | Small 103 MB, 0.23 s; Medium 131 MB, 4.17 s; Large 2.7 MB, 21.83 s (2 cores) |

The Joern guide states the division of labour itself: "The dependency resolver is always responsible for direct/transitive
dependency evidence. Joern is always responsible for local application reachability evidence."

## Coverage: Joern guide {#coverage-joern-guide}

Status: **Resolved** (Goern produces it), **Partly** (produced with a known difference), **Gap** (not produced).
"Same as Joern" means the Joern guide also does not produce it.

| Report line or step in the guide | Goern | Status | Evidence and notes |
| :---- | :---- | :---- | :---- |
| Build a CPG from Java source (`importCode`, language `JAVASRC`) | `goern parse --language java --with-dataflow` | Resolved | Small, Medium (2,754 files, 475,705 code lines) and Large (3,996 files, 662,183 code lines) all build. Large built in 41 s after the linker fix |
| Data-flow overlay (`run.ossdataflow`) | CFG, REF, CALL, CDG and reaching-definition passes, run by `--with-dataflow` | Resolved | Both runs of each repository gave identical graphs |
| `SOURCES` (annotated parameters) | `query flows --source-kind METHOD_PARAMETER_IN --source-code '@(RequestParam\|...)\b'` | Partly | Same count as the guide on Small (5). Goern reads the annotation from the parameter's text; there is no `ANNOTATION` node, so `.annotation.name(...)` cannot be written (gap G2) |
| `APPLICATION_SINK_CALLS` | `CALL` nodes filtered on `method_full_name` | Partly | Same count as the guide on Small (1). On repositories that use Lombok `@Slf4j`, 4,082 of 4,975 logger calls stay `<unresolvedNamespace>.<level>` and fall outside the pattern (gap G1) |
| `APPLICATION_SINK_ARGUMENTS` | `ARGUMENT` edges with `argument_index > 0` | Resolved | 2 on Small, as in the guide |
| `SOURCE_TO_APPLICATION_SINK_REACHABLE` | `query flows ... --sink-name N --sink-argument K` | Resolved on Small; Partly on Medium and Large | Small: 1, as in the guide (Goern also lists 2 source-sink pairs for that one argument). Medium and Large: `flow_truncated: true`, so the counts are lower bounds (gap G3) |
| `VERDICT` text | Printed by the driver script | Resolved | Same wording; no safety verdict, as in the guide |
| `CVE`, `COMPONENT`, `COMPONENT_PRESENT_ASSERTION` | Labels in the driver | Resolved | Caller supplied, as in the guide |
| `DEPENDENCY_RELATIONSHIP: UNKNOWN` | Not produced | Same as Joern | See [CVE-equivalent support](#cve-equivalent-support) |
| `RESOLVED_RUNTIME_VERSION: UNKNOWN` | Not produced | Same as Joern | See [CVE-equivalent support](#cve-equivalent-support) |
| `MATCHING_CPG_DEPENDENCY_RECORDS: 0` | Not applicable (no dependency nodes) | Same as Joern (0) | The Goern document prints "not applicable" instead of `0`, which is more accurate |
| `CVE_SINK_IN_CPG: 0` (`JndiLookup.lookup`) | Not applicable (dependency source is not analyzed) | Same as Joern (0) | Goern has no jar or class-file reader (gap G4). `query flows --dependency-prefix <dir>` exists, but it only marks directories of **source code** as dependency code for a flow query; it works if the library's `.java` sources are parsed together with the application, which is not the case for a jar. Its behaviour was read in the CLI guide and the option validation, not exercised in this study |
| Case 2 transitive dependency | Resolved at the code level; the dependency fact is parameter-supplied | Same as Joern | The guide itself says "Joern does not discover the transitive dependency itself. Gradle discovers it" |
| Run from a script with parameters | Python driver `evaluation/log4shell_bench.py` | Partly | Works, but Goern has no script language and no single report command (gap G6) |

## Coverage: Opengrep guide {#coverage-opengrep-guide}

| Item in the guide | Goern | Status | Notes |
| :---- | :---- | :---- | :---- |
| Finding at `UserController.java:50` (`LOGGER.warn("Creating user ...", newUser.getFirstname())`) | The sink call is found (line 47 in the revision that was analyzed, same code); the argument is reached from the `@RequestBody` parameter | Resolved | The line number differs because the repository revision differs |
| Annotation sources (`@RequestBody`, `@PathVariable`, `@RequestParam(...)`) | `--source-code` regex over the parameter text | Resolved | Also `@RequestHeader`, `@CookieValue`, `@InputArgument`, as the Joern script does |
| `$REQ.getParameter(...)` and `$REQ.getHeader(...)` call-result sources | `query flows --source-name` names a call as a source | Not tested | Expressible with the existing flags; no run in this study |
| Sink with a type constraint (`metavariable-type: org.apache.logging.log4j.Logger`) | Receiver type in `method_full_name` (resolved by the frontend) | Partly | Works when the frontend resolves the type. Unresolved receivers (Lombok `log`) cannot be constrained (gap G1) |
| User-written rule in YAML | None. `goern scan` reports built-in candidates; `--semantics` loads only input-to-return summaries | Gap | Gap G5 |
| Rule metadata (`cve`, `vulnerableComponent`) in the report | Not produced | Gap | Gap G5 and [CVE-equivalent support](#cve-equivalent-support) |
| `build.gradle` presence check before scanning | Not produced | Gap | Trivial in the pipeline; becomes real dependency support in [CVE-equivalent support](#cve-equivalent-support) |
| Taint trace in the report (source, hops, sink) | `query flows` returns `paths[].elements[]` with file, line and node | Resolved | The shortest representative path is reported, not Joern's longest (by design, same reachability) |
| JSON report | `query flows` and `scan --format json` | Resolved | |
| SARIF | `scan --format sarif` | Resolved | Validated against the 2.1.0 schema for Python and C; Java scan output is not listed in that validation |
| Isolated Podman container | Not needed to run; can be used | Resolved | One Go binary, no JVM. The container is a pipeline choice, not a tool feature |
| Resource use: Small 103 MB / 0.23 s | 11 MB / 0.10 to 0.37 s | Better | Different repository revision (266 vs 1,078 lines); not like for like |
| Resource use: Medium 131 MB / 4.17 s | 1,317 MB / 60 s | **Worse (about 10x memory, 14x time)** | Whole-program graph against pattern matching (gap G9) |
| Resource use: Large | 2,718 MB / 345 s | Not comparable | The guide's Large figure is a dependency check only, not a taint scan |
| More than 30 languages | Java, Python, C, C++, Go, JavaScript, TypeScript | Gap | Gap G10 |

## Gaps and whether they can be closed {#gaps-and-whether-they-can-be-closed}

Effort: **S** about a day or two, **M** about one to two weeks, **L** several weeks. These are estimates, not measurements.

| # | Gap | Effect today | Can it be addressed? | How | Effort |
| :---- | :---- | :---- | :---- | :---- | :---- |
| G1 | **Lombok `@Slf4j` / `@Log4j2` / `@CommonsLog` loggers are not resolved.** The frontend does not see the generated `log` field | Medium: 4,082 of 4,975 logger-named calls fall outside the sink pattern. A real sink can be missed, so the "0 reachable" result can be wrong. 13 sink arguments and 565 source-sink pairs sit on these calls | **Yes** | In the Java frontend, read the class annotations `@Slf4j`, `@Log4j2`, `@Log4j`, `@CommonsLog`, `@Log`, `@XSlf4j`, and add a static field `log` of the matching logger type (the field name can be overridden with `@Slf4j(topic=...)` only for the topic, not the name; a Lombok config can rename it). Then `method_full_name` resolves to `org.slf4j.Logger.info:...` and the existing patterns match | M |
| G2 | **No `ANNOTATION` nodes.** Sources are found by regex over the parameter text | Works for the six annotations used. Cannot filter on annotation arguments, cannot tell `@RequestParam` from a same-named custom annotation, and ports of Joern queries that use `.annotation` do not run | **Yes** | Record annotations (name, full name, arguments) in the Java frontend as `ANNOTATION` nodes with `AST` edges; keep the text regex as a fallback. Resolving the full name needs imports, which the frontend already reads | M |
| G3 | **A search that reaches its budget returns a lower bound** (`flow_truncated: true` on Medium and Large) | A "0 reachable" line is not proof of "no flow" for the patterns | **Partly** (reporting done in Work Package F: every count from a bounded search is marked `LOWER BOUND` or `NOT ESTABLISHED` per sink label, with a `TRUNCATION:` line; escalation not done) | (a) Run one query per source group so each fits in the budget; (b) report which sink arguments were fully searched and which were cut, instead of one flag; (c) raise `--max-states` where memory allows. The verdict text already says it does not establish safety | M |
| G4 | **No jar or class-file reader**, so `CVE_SINK_IN_CPG` (method presence of `JndiLookup.lookup`) cannot be answered | Same as Joern: 0 or not applicable | **Yes, for method presence** | Read the resolved jars (paths from the build tool) and list class and method names from the class-file constant pool, without building a CPG. That answers "is the vulnerable method in the shipped dependency", which is all that `CVE_SINK_IN_CPG` claims. Full bytecode analysis is a different, much larger piece of work | M |
| G5 | **No user-written source and sink specification.** The sink and source patterns live in a Python driver, not in a file the user edits | Each scenario needs code, not a file | **Yes** | A small YAML or JSON spec (sources: kind, name or regex; sinks: name, full-name regex, argument index; metadata: `cve`, `component`) read by a `goern report` or `goern scan --spec` command. It would call the existing flow search, not add a new rule engine | M |
| G6 | **DONE (`goern report`, see `log4shell-goern.md`). No single report command.** The Joern-shaped report is produced by the Python driver | Users must run the driver or script four steps | **Yes** | Move the driver's logic into Goern (`goern report`), reading the spec of G5. The output shape is already fixed by `log4shell-goern.md` | S to M |
| G7 | **Context-free heap sharing over-approximates pairs** (2 pairs for 1 reachable argument on Small) | The pair count is higher than Joern's; the reachable-argument count is not affected in the cases compared | **Partly** | Instance-sensitive fields would reduce it, at a cost in memory and time. Report the reachable-argument count (as the guide does) and keep pairs as detail | L, and not needed for the report |
| G8 | **Call-result sources (`getParameter`, `getHeader`) and sources outside annotated parameters** were not exercised | The Opengrep guide's servlet sources are untested | **Done for SYNTHETIC fixtures** (Work Package F: `getParameter`, `getHeader`, `getQueryString`, `getParameterValues`, `getParameterMap`, `getCookies`, `getReader`, `getInputStream` reach a log4j sink; constant and overwritten values do not; `getReader`/`getInputStream` match by name only; no real servlet application checked) | Run `query flows --source-kind CALL --source-name getParameter` on a servlet example, add the case to the tests, and list it in the spec of G5 | S |
| G9 | **Memory and time on large repositories** (Medium 1.3 GB and 60 s; Large 2.7 GB and 345 s on one core, against Opengrep's 131 MB and 4 s on Medium) | A scan of a very large repository needs a large worker | **Reduce, not remove** (Work Package F: `goern report` takes several `--spec` and opens the CPG and dependency inputs once; the flow indexes are still rebuilt per query, so the measured saving on Medium is about 0.2 s of 1.4 s) | A whole-program graph costs more than pattern matching. The linker fix already took Medium from 626 s to 14 s for the build. Remaining options: scope to the module (as the Joern guide does for `a transitive module`), build the graph once and run many CVEs against it, and cache the CPG per commit. 30 CVEs against one graph cost one build, not 30 | M |
| G10 | **Fewer languages** (Goern: Java, Python, C, C++, Go, JavaScript, TypeScript; Joern also PHP, Ruby, Kotlin, Swift, C#, Rust and more; Opengrep more than 30) | A Kotlin or C# service is out of scope | **Not in scope of this scenario** | Each frontend is a project of its own. Kotlin matters most for Gradle shops, because Gradle builds are often written in Kotlin and Kotlin services use the same Spring annotations | L per language |

Nothing in this list stops the Log4Shell scenario from running. G1 changes what the result means on repositories that use
Lombok, so it is the first one to close.

## CVE-equivalent support {#cve-equivalent-support}

### What exists today

| | Joern guide | Opengrep guide | Goern |
| :---- | :---- | :---- | :---- |
| Reads the build file to find dependencies | No (`cpg.dependency` empty) | `grep` of `build.gradle*` for one fixed string | No |
| Knows direct vs transitive | No | No (direct only, by the grep) | No |
| Knows the resolved version | No (`UNKNOWN`) | No (a string match on `2.14.1`) | No |
| Matches a CVE database | No (Gradle plus an SCA scanner) | No | No |
| Knows which library method is vulnerable | Pattern supplied by the caller (`.*JndiLookup.*lookup.*`) | Not used | Not used |
| Knows which application call reaches the library | Yes (source to `Logger.info` argument) | Yes | Yes |

So no tool in the two guides has CVE support of its own. The pipeline gets it from Gradle (`dependencyInsight`,
`dependencies`) and an SCA scanner, and gives the analyzer three facts: the component, whether it is present, and the sink
pattern. The answer to "can this be addressed" is therefore about moving some of that into Goern, not about catching up with
Joern or Opengrep.

### What can be added, in four layers

| Layer | What it produces | Data source | Can Goern do it? | Effort |
| :---- | :---- | :---- | :---- | :---- |
| **1. Dependency inventory** | `DEPENDENCY` records: group, artifact, resolved version, scope, **direct or transitive**, and the path (`a transitive module → spring-boot-starter-log4j2 → log4j-core`) | The build tool's output: `gradle dependencies --configuration runtimeClasspath` text, `gradle.lockfile`, Maven `dependency:tree`, `package-lock.json`, `go.mod` | **Yes.** Parse these files. Do **not** reimplement resolution: the Joern guide's Case 2 forces a version in `resolutionStrategy.eachDependency` (2.25.4 → 2.14.1), which only the build tool can evaluate. Reading `build.gradle` statically would report 2.25.4 and be wrong | M |
| **2. CVE match** | "`log4j-core 2.14.1` is affected by CVE-2021-44228; fixed in 2.15.0" | An advisory database with version ranges, preferably OSV (open data; Maven ecosystem with `introduced` and `fixed` events), stored as an offline snapshot | **Yes.** Needs a Maven version comparator (qualifiers such as `-rc1`, `.Final`), range evaluation, and a snapshot update job. Offline use matters because the guide runs in an isolated worker with restricted network | M |
| **3. Sink table per CVE** | CVE id → the application calls that reach the vulnerable code, and the library method that is vulnerable (`log4j-core` → `Logger.*` and `JndiLookup.lookup`) | Hand-written and reviewed, one entry per CVE | **Partly.** Advisory databases do not give this in general; OSV lists affected functions for some ecosystems only. So this is a curated table. It starts with a few well-known CVEs (Log4Shell, Spring4Shell, Text4Shell) and grows | L, and ongoing |
| **4. Report fields** | `MATCHING_CPG_DEPENDENCY_RECORDS`, `DEPENDENCY_RELATIONSHIP`, `RESOLVED_RUNTIME_VERSION`, `CVE_SINK_IN_CPG` filled from layers 1, 2 and the jar reader of G4 | Layers 1 to 3 | **Yes**, once those exist | S |

A report would then look like this for Case 2 (illustrative, not produced today):

```
CVE: CVE-2021-44228
COMPONENT: org.apache.logging.log4j:log4j-core
MATCHING_DEPENDENCY_RECORDS: 1   (gradle dependencies, runtimeClasspath)
DEPENDENCY_RELATIONSHIP: TRANSITIVE   a transitive module -> spring-boot-starter-log4j2 -> log4j-core
RESOLVED_RUNTIME_VERSION: 2.14.1   (forced; declared 2.25.4)
CVE_MATCH: affected, fixed in 2.15.0   (OSV snapshot <date>)
CVE_SINK_IN_CLASSPATH: 1   (JndiLookup.lookup found in log4j-core-2.14.1.jar)
SOURCES: 23
APPLICATION_SINK_CALLS: 332
SOURCE_TO_APPLICATION_SINK_REACHABLE: ...
VERDICT: REVIEW
```

### What it will not do

* It will not prove exploitability. The Joern guide's wording stays: "REVIEW ... does not establish safety".
* It will not replace an SCA scanner for breadth. A scanner covers many ecosystems and keeps its database current. The
  value of adding layers 1 and 2 is that the dependency fact and the code-reachability fact come from one tool and one
  report, with no hand-passed `componentPresent=true`.
* It will not run Gradle by itself unless asked. Gradle build scripts and plugins execute code during resolution, which is
  why the Joern guide puts them in an isolated worker. Goern would read the output of a Gradle step that the pipeline runs
  in that worker.
* Name matching is not identity. The guide's own note applies: "name matches do not prove component identity". Matching on
  group and artifact, not artifact alone, narrows this.

### Choices that need the owner's decision

1. **Advisory source.** OSV (recommended: open, structured ranges, Maven supported, offline snapshot) against NVD (CPE-based
   and noisy for Maven coordinates) or an internal SCA scanner's export (best fit if the pipeline already runs one).
2. **Where dependency data enters.** A file produced by the pipeline's Gradle step (recommended, safe), or Goern invoking
   Gradle (convenient, but runs build code).
3. **Where the CVE-to-sink table lives.** In Goern's repository (versioned with the tool) or in the pipeline's configuration.
4. **First ecosystems.** Gradle and Maven (this scenario), then npm, because JavaScript and TypeScript are already analyzed.

## Recommended order of work {#recommended-order-of-work}

| Step | Closes | Why first |
| :---- | :---- | :---- |
| 1 | G1 Lombok loggers | Changes whether "0 reachable" can be trusted on Spring services |
| 2 | G5 and G6 spec file and `goern report` | Turns the Python driver into a command; every later step reports through it |
| 3 | G2 `ANNOTATION` nodes, G8 call-result sources | Brings the source side to the level of both guides |
| 4 | CVE layer 1 (dependency inventory from Gradle output) | Fills `DEPENDENCY_RELATIONSHIP` and `RESOLVED_RUNTIME_VERSION`, which are `UNKNOWN` in the Joern guide |
| 5 | CVE layer 2 (OSV match) and the Log4Shell entry of layer 3 | Gives the first end-to-end CVE report |
| 6 | G4 jar reader for `CVE_SINK_IN_CPG` | Method presence in the shipped jar |
| 7 | G3 truncation reporting, G9 CPG reuse | Makes large-repository results more trustworthy and cheaper per CVE |

Steps 1 to 3 are code-analysis work and each is testable with a unit test. Steps 4 to 6 are new and need the decisions above.

## How this was established {#how-this-was-established}

* The Joern and Opengrep columns come from the two guides as written (`POC - Log4Shell (CVE-2021-44228) (1).md` and
  `OpenGrep.md`). Neither tool was run for this document.
* The Goern figures are from `evaluation/log4shell-goern.md`: each repository was run twice on the same binary on one core,
  with identical graphs and counts in both runs.
* The Small repository there is a different revision from the guides' (266 code lines against 1,078 in the Opengrep
  table), so line numbers and resource figures are not like for like; the counts (5 / 1 / 2 / 1) match.
* The Medium repository there has 475,705 code lines against 527,206 in the Opengrep table, also a different revision.
* The effort estimates are judgments, not measurements. Layer 3 of the CVE support and G10 have no bounded estimate.
* The Goern limits cited are recorded in `docs/gaps.md`, `docs/java-analysis.md` and `docs/javascript-analysis.md`.
* Not verified here: that the servlet call-result sources of G8 work as expected; that Joern's own Lombok handling differs
  from Goern's (the Joern guide did not test a Lombok repository); the Java scan output against the SARIF schema.

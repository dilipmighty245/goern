# Can Goern run the Log4Shell and OpenGrep guides? Commands and resource use

This note answers three questions about the two guides in the `joern` checkout
(`POC - Log4Shell (CVE-2021-44228) (1).md` and `OpenGrep (1).md`):

1. Can Goern do what the guides do?
2. How do you generate a CPG and run each step?
3. How much memory and CPU does each step use?

Measured on 2026-11-26, Apple M4 Pro, macOS 26.6, Go 1.27.0, binary built from the current
checkout. Every step ran on **one core** (`GOMAXPROCS=1`, `--workers 1`) so the numbers are
comparable with `log4shell-goern.md`. Peak RSS comes from `/usr/bin/time -l`. CPU is user + sys.

## 1. Verdict

| Guide item | Goern | Notes |
|---|---|---|
| Build a CPG from Java source (`importCode` + `run.ossdataflow`) | Yes | `goern parse --with-dataflow` |
| Source to sink flow (`reachableBy`) | Yes | `goern query flows` |
| `dependencyFlowReport.sc` report | Yes | `goern report` |
| Guide Case 1 (crud repo, `LOGGER.warn`) | Reproduced exactly | SOURCES 5, SINK_CALLS 1, SINK_ARGS 2, REACHABLE 1 |
| Guide Case 2 (module-capacity transitive) | Not re-run | Existing coverage in `log4shell-goern.md` |
| OpenGrep taint-mode rules | Partly | `goern opengrep scan`, a fixed subset of the pattern language |
| OpenGrep `search`-mode call-graph rules (5 of the 10 in the guide) | **No** | Rejected by `goern opengrep`; not needed for the Log4Shell workflow |
| C# repo | **No** | No C# frontend (go, python, c, cpp, java, javascript, typescript only) |
| LocalAI (Go) repo from the guide | Not tried | Repo not available locally |

The `.cpg` file is Goern's own format. Joern cannot open it, and Goern cannot open Joern's.
`goern opengrep scan` is optional: the Log4Shell workflow is `parse`, `query flows`, `report`.

## 2. Commands

### Build the tool (needs Go 1.24 or newer and a C compiler, because Tree-sitter uses CGO)

```bash
cd goern
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
bin/goern --help
```

### Generate a CPG (this is the step the guide hides behind `importCode`)

```bash
goern parse <source-dir> --language java --with-dataflow --exclude-tests --workers 1 --timeout 60m -o app.cpg
goern info app.cpg                       # node and edge counts per kind; check it is not empty
```

`--with-dataflow` adds the CFG, REF, CALL, CDG and reaching-definition layers. Without it you
get only the AST, which is enough for `query` but not for `query flows`.
`--language` accepts go, python, c, cpp, java, javascript, typescript.

### Look at the graph

```bash
goern query app.cpg --kind CALL --name warn
```

### Source to sink flows (Joern's `reachableBy`)

```bash
goern query flows app.cpg \
  --source-kind METHOD_PARAMETER_IN \
  --source-code '@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b' \
  --sink-full-name-regex 'org[.]apache[.]logging[.]log4j.*[.](trace|debug|info|warn|error|fatal):.*|org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*' \
  --sink-argument 2
# optional bounds: --max-paths N --max-states N --scratch-bytes N
```

### Log4Shell report (Joern's `dependencyFlowReport.sc`)

```bash
goern report --cpg app.cpg --spec specs/log4shell.json \
  --deps <gradle dependency tree | build.gradle | pom.xml | lockfile> \
  --advisories advisory/testdata --jar-root ~/.gradle --timeout 30m
```

The report always ends with `VERDICT: REVIEW`. A count of 0 is never a safe verdict. Dependency
evidence comes from the build files passed in `--deps`, not from the CPG.

### Optional: OpenGrep taint rules

```bash
goern opengrep scan --help
```

Not used here. See `docs/opengrep.md` for the supported pattern subset.

## 3. Resource use (one core)

| Step | Input | Nodes | Wall (s) | CPU (s) | Peak RSS (MB) |
|---|---|---:|---:|---:|---:|
| parse | crud (Java, 12 files, guide's fixture) | 962 | 0.01 | <0.01 | 11.5 |
| query flows | crud | | <0.01 | <0.01 | 8.8 |
| report | crud (with `--deps`) | | <0.01 | <0.01 | 9.0 |
| parse | tia-plus (Python, 121 files) | 101,358 | 0.35 | 0.32 | 66.7 |
| parse | ensemble-stitching (JavaScript, 107 files) | 140,511 | 0.34 | 0.31 | 77.0 |
| parse | ensemble-assessment-service (Java, 3,476 files) | 2,494,484 | 14.09 | 13.55 | 1,270.5 |
| report | same CPG (no `--deps`) | | 1.20 | 1.19 | 766.2 |
| parse | ensemble-rest-provider (Java, 6,988 files) | 6,041,238 | 48.08 | 47.26 | 3,493.0 |
| report | same CPG (no `--deps`) | | 2.38 | 2.37 | 1,554.3 |

Compared with the guides' own tables (different machines, tools and rules, so read as an order of
magnitude only): the OpenGrep guide reports 1,795 MB and 62 s CPU for its Java scan and 2,646 MB
and 105 s CPU for Go. The Goern parse of the 7k-file Java repo is 3.5 GB and 47 s, and the
report adds 1.5 GB and 2 s.

On the earlier numbers in `log4shell-goern.md`: the medium build is within 2% of the previous
measurement (13.77 s, 1,268 MB). The large build is slower and larger (42.9 s and 2,779 MB before,
48.1 s and 3,493 MB now). I did not investigate why; the input repo may have changed.

## 4. Results worth knowing

- **Guide Case 1 reproduces exactly** on `crud-log4j`, but only after adding the guide's
  `LOGGER.warn("Creating user with firstname: {}", newUser.getFirstname())` line, a log4j `Logger`
  field and its two imports to the upstream `UserController`. The upstream repo has no logger, so
  the unmodified checkout reports `APPLICATION_SINK_CALLS: 0` (SOURCES 5, no sink argument). The
  modified copy is a synthetic fixture I built to match the guide, not the guide author's own repo.
  With it: `SOURCES: 5`, `APPLICATION_SINK_CALLS_LOG4J_LOGGER: 1`,
  `APPLICATION_SINK_ARGUMENTS_LOG4J_LOGGER: 2`, `SOURCE_TO_APPLICATION_SINK_REACHABLE_LOG4J_LOGGER: 1`,
  two source-to-sink paths, and the sink is `UserController.java` line 47.
- **Medium and large Java repos** use the SLF4J facade, not Log4j directly. Both reports show
  `SOURCE_TO_APPLICATION_SINK_REACHABLE_SLF4J_FACADE: 1 (LOWER BOUND: flow search truncated by
  max_states)`, so the result is a lower bound, not a complete answer. Raise `flow.max_states`
  in the spec to search further. A facade sink only counts as Log4Shell evidence when a Log4j
  binding is present, which these two runs did not check because no `--deps` was passed.
- The Python and JavaScript parses are real, not empty: `goern info` shows 2,176 and 1,773
  methods and 33k and 40k calls respectively. The sub-second times are plausible for 100-file repos.

## 5. Limitations of this run

- I did not run Joern or OpenGrep, so there is no side-by-side of the same inputs. The comparison
  to the guides is against the numbers printed in them.
- The medium and large reports ran without `--deps`, so they carry no dependency evidence.
- Single runs, no repetitions. Treat the timings as indicative.
- The Python and JavaScript steps measure parsing only. Goern has no equivalent of the guide's
  Log4Shell flow for those languages.
- Case 2 of the Log4Shell guide, the OpenGrep search-mode rules, C# and LocalAI were not reproduced.

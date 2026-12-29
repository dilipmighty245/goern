# From source code to a query: the Goern workflow

This is the end-to-end command sequence, in the order you run it. Every command is
`goern <command>`; the examples use `REPO` for the source directory and `app.cpg` for the
graph. The `.cpg` file is Goern's own format: Joern cannot open it and Goern cannot open Joern's.

The whole sequence for a Java/Spring repo is wrapped in one script, `./run.sh <repo>` (see
step 8). Run the steps by hand to understand what each one does.

| Step | Command | Answers |
|---|---|---|
| 1 | build | Do I have the binary? |
| 2 | `parse` | Turn source into a CPG |
| 3 | `info` | Is the CPG non-empty and sane? |
| 4 | `query` | What nodes exist (methods, calls, ...)? |
| 5 | `query callgraph` | Who calls the sink, or what does a method call? |
| 6 | `query flows` | Does a source value reach the sink argument? |
| 7 | `report` | Log4Shell-style report (dependencies and reachability) |
| 8 | `run.sh` | All of the above in one script, with CPU and memory per step |

## 1. Build

Needs Go 1.24 or newer and a C compiler (Tree-sitter uses CGO).

```bash
cd goern
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
bin/goern --help
```

## 2. Generate the CPG

```bash
REPO=/path/to/repo
bin/goern parse "$REPO" --language java --with-dataflow --exclude-tests \
  --workers 1 --timeout 60m -o app.cpg
```

| Flag | Meaning |
|---|---|
| `--language` | go, python, c, cpp, java, javascript or typescript (default go) |
| `--with-dataflow` | Adds CFG, REF, CALL, CDG and reaching-definition edges. **Required** for `callgraph` (resolved calls) and `flows`. Without it you get only the AST. |
| `--exclude-tests` | Skip test sources. Java: `src/test`, `src/testIntegration`, `src/integrationTest`, and so on. Go: already the default (`--include-tests` turns it off). Not supported for other languages. |
| `--workers N` | Parsing workers (0 means all cores). Use 1 to measure single-core cost. |
| `--timeout` | Time budget for discovery and lowering (default 30s; raise it for big repos) |
| `--max-file-bytes`, `--staging-bytes` | Size limits; the defaults suit most repos |
| `-o` | Output file (default `cpg.cpg`) |

Language-specific options: C has `-I`, `-D`, `--compilation-database`; Java dataflow has
`--max-candidates`, `--no-default-semantics`, `--semantics FILE`. See `goern parse --help`.

Reference timings, one core, Apple M4 Pro: a 3,476-file Java repo takes 14 s and 1.3 GB peak;
a 6,988-file one takes 48 s and 3.5 GB.

## 3. Check the CPG

```bash
bin/goern info app.cpg
```

Prints JSON: node and edge totals, storage bytes, and a count per node kind. Check that `METHOD`
and `CALL` are not zero. If `CALL` edges are missing you parsed without `--with-dataflow`.

## 4. Explore nodes

`query` streams newline-delimited JSON and always ends with a `summary` record.

```bash
# every call named warn
bin/goern query app.cpg --kind CALL --name warn --limit 20
# only SLF4J's warn, by whole full name (anchored: the regex must match all of it)
bin/goern query app.cpg --kind CALL --full-name-regex 'org[.]slf4j[.]Logger[.]warn:.*'
# a method by name pattern
bin/goern query app.cpg --kind METHOD --name-regex 'handle.*' --limit 5
# neighbours of one node over an edge kind: the method a call resolves to, or the call's arguments
bin/goern query app.cpg --from 119519 --edge CALL        # 119519 is a CALL node ID from an earlier record
bin/goern query app.cpg --from 119519 --edge ARGUMENT
```

`--from` takes a node ID from an earlier record (`id`, or `call` in the call-graph output). CALL
edges start at call nodes, so `--from` a METHOD with `--edge CALL` returns nothing; use
`--edge CONTAINS` to list what a method owns.

Full names look like `org.slf4j.Logger.warn:<unresolvedSignature>(2)` for library calls and
`com.acme.Svc.a:void()` for project methods. Use `--full-name-regex` rather than `--name` when a
bare name such as `info` also appears in unrelated classes. `--limit` defaults to 100.

## 5. Call graph: find the sink and who reaches it

This is the Joern call-graph step. It needs the CALL edges from `--with-dataflow`.

```bash
# who calls the SLF4J sinks, up to 4 hops (toward the entry points)
bin/goern query callgraph app.cpg --direction callers --max-depth 4 --limit 100000 \
  --full-name-regex 'org[.]apache[.]logging[.]log4j.*[.](trace|debug|info|warn|error|fatal):.*|org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*'

# what a method reaches (default direction)
bin/goern query callgraph app.cpg --full-name-regex 'com[.]acme[.]Svc[.]a:.*' --max-depth 3
```

Each output line is a call site: `depth`, `caller`, `callee`, `resolved`, `file`, `line`, `code`.
The last line is the summary: matched `roots`, edge count, and `truncated` with the reason
(`depth` means raise `--max-depth`; `edges` means raise `--limit`). Library calls have no CALL
edge and show `"resolved":false`; calls through interfaces the frontend cannot resolve end a
chain, so a short chain does not prove that nothing further up calls the method.

Count call sites per hop:

```bash
bin/goern query callgraph app.cpg --direction callers --max-depth 4 --limit 100000 \
  --full-name-regex 'org[.]slf4j[.]Logger[.]info:.*' |
  python3 -c 'import sys,json,collections; c=collections.Counter(json.loads(l).get("depth") for l in sys.stdin); print(sorted(c.items(), key=str))'
```

### Readable entry-point-to-sink paths

```bash
bin/goern query callpaths app.cpg --format text --max-depth 6 --max-paths 1000 \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*'
```

This selects method-level Spring mapping and DGS annotations and prints representative call paths. To choose
methods yourself, add `--entry-full-name-regex 'com[.]acme[.]Web[.]handle:.*'`. Omit `--format text` for JSONL.
Each path is a candidate; each hop states `call-edge` or `inferred-target`. Inferred names can terminate a path at
the library sink but do not bridge internal methods. Uncalled function references do not create paths. Read the
summary's truncation reasons and limitations before interpreting empty or partial results. These paths do not
establish input-to-argument flow; run the flow query below for that question. See [budgets and output](cli.md#entry-point-to-sink-call-paths).

For any sink symbols, add `--with-flows` to correlate and rank the returned candidates by modeled input-to-argument
flows. For example, `--sink-full-name-regex '.*[.]Parser[.]decode:.*|.*[.]Runner[.]execute:.*'` selects decoder and
execution methods. Defaults use annotated request/DGS parameters; `--flow-source-name input` selects a named entry
parameter, or `--flow-source-kind CALL --flow-source-name readExternal` selects a call result. All positive sink
argument indexes are checked unless `--flow-sink-argument N` selects one. A separate `flow` result states found,
absent within the completed model, incomplete, or missing selections. A flow matches the entry/sink endpoints;
it does not verify the displayed call route or runtime execution. Structural limits apply before flow ranking.
See [flow correlation](cli.md#correlate-call-paths-with-input-flows) for witnesses, assumptions and budgets.

## 6. Flows: does tainted input reach the sink argument?

This is Joern's `reachableBy`. It searches backward from the sink arguments to the sources.

```bash
bin/goern query flows app.cpg \
  --source-kind METHOD_PARAMETER_IN \
  --source-code '@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b' \
  --sink-full-name-regex 'org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*' \
  --sink-argument 2 \
  --max-states 5000000 --max-paths 10000 --timeout 30m > flows.json
```

- Sources: `--source-kind` with `--source-code REGEX` or `--source-name NAME` (also
  `--source-method`, `--source-file`, `--source-line`).
- Sinks: `--sink-name NAME` (bare name) or `--sink-full-name-regex RE` (whole full name,
  preferred). `--sink-argument N` is the position; for a log call, argument 1 is the message
  string and 2 is the first value.
- Result: `source_count`, `sink_argument_count`, `paths`, and a `result` block. If it says
  `truncated`, the path count is a lower bound. `states` means raise `--max-states` (hard cap
  5,000,000); `paths` means raise `--max-paths` (cap 10,000); `call_depth` and `path_depth`
  mean raise `--max-call-depth` or `--max-depth`.
- A zero is never a proof of safety. Check `truncated` first.
- `result.paths[i].argument_flows` lists the calls where path `i` assumes a value passed in was
  stored into the receiver or another argument (Joern's call-site assumption, used when no flow
  summary describes the call). Two such hops plus a field edge can link unrelated methods of one
  class, for example `findById(id)` in one handler to `save(user)` in another through the shared
  `repository` field. Review paths with an empty list first; `run.sh` prints the count per path.

## 7. CVE report (Log4Shell)

```bash
bin/goern report --cpg app.cpg --spec specs/log4shell.json \
  --deps build.gradle --deps gradle-dependencies.txt \
  --advisories advisory/testdata --jar-root ~/.gradle --timeout 30m
```

`--deps` takes a Gradle dependency tree, `build.gradle(.kts)`, `pom.xml`, a lockfile or a Maven
tree (repeatable). Dependency evidence comes from these files, not from the CPG. `--cpg` is
optional: omit it for dependency evidence only. `--format json` gives machine output. The
verdict is always `REVIEW`; a count of 0 is not a safe verdict.

`--deps` also takes the Python files `deps` reads (`uv.lock`, `poetry.lock`, `pylock.toml`, `requirements.txt`, `pyproject.toml`, ...).
To list a repository's direct and transitive dependencies without a CPG, run `bin/goern deps "$REPO"`
(add `--relationship transitive` or `--format json`). It reads lock files and manifests and never runs a build tool.
Without a lock file, add `--resolve` to estimate the transitive Python, Maven and Gradle dependencies from PyPI and deps.dev metadata (network, no
build, no download, evidence `inferred`; `--resolve-bom group:artifact:version` supplies a BOM a private Gradle plugin applies); see [cli.md](cli.md#estimate-transitive-dependencies-without-a-lock-file---resolve).

To produce a Gradle tree: `cd "$REPO" && ./gradlew dependencies > gradle-dependencies.txt`.

## 8. All in one: run.sh

```bash
./run.sh "$REPO" --gradle                 # parse, info, sinks, call graph, flows, reports
./run.sh "$REPO" --skip-build --skip-parse --graph-depth 6   # reuse bin/goern and app.cpg
./run.sh --help
```

Outputs land in `run-out/<repo-name>/`: `app.cpg`, `sink-calls.jsonl`, `callgraph.jsonl`,
`flows.json`, `resources.tsv` (wall, CPU and peak RSS per step). Options: `--sink-regex`,
`--sink`, `--sink-arg`, `--graph-depth` (0 skips the call graph), `--max-states`,
`--max-paths`, `--include-tests`, `--deps`, `--gradle`, `--skip-build`, `--skip-parse`.
`--skip-parse` reuses the old CPG, so re-parse after changing `--include-tests`.

## Exit codes

0 success, 1 operational failure, 2 usage error (bad flag, no matching root), 3 unsupported
language or feature, 124 timeout, 130 cancelled.

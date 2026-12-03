# PyGoat taint baseline and Goern capability comparison

Evaluated on 2026-11-24 against PyGoat commit
`2aa4cc14f251e4a780e94e200aed6b36a5b15c21` at
`/path/to/pygoat`.

**The original baseline was recorded with Goern's Milestone 1 implementation.** That
historical unsupported/null status remains intact in `results/comparison.json`. The new
Python implementation was executed against the same staged inputs and selectors;
`results/comparison-python.json`, `goern-application.json` and `goern-with-http.json`
contain the current comparison and actual path/call-binding evidence.

The Python utilities prepare/validate inputs and reports; they are evaluation tools, not
Goern's parser. Goern parses with its embedded Tree-sitter grammar. Scala queries execute
in Joern; `goern/main.go` runs equivalent case selectors through Goern's actual taint API.

## Results

| Test group | Joern result | Goern result |
| --- | --- | --- |
| Same-function application source/sink pairs | 11 of 11 selected pairs reached | 11 of 11 reached |
| Application pairs requiring a helper call | 2 of 2 selected pairs reached | 2 of 2 reached |
| Negative controls | 3 of 3 returned no paths | 3 of 3 returned no paths |
| PyGoat input into dependency bodies/boundaries | 0 of 5 probes reached; unresolved linkage | 5 of 5 reached, 0 assumed argument hops in both the default and the strict run (see below) |
| Dependency-local URL propagation controls | 4 of 4 reached | 4 of 4 reached |

These are selected source/sink regression queries. They are not an exhaustive repository
scan, a count of distinct vulnerabilities, or proof of exploitability. For example, two
SQL inputs reach one execute call, and two template inputs reach the same file write.
All 116 tracked Python files, totaling 8,119 lines, were parsed; the selected cases focus
on eight lab files. No PyGoat application or exploit payload was executed.

Goern returns bounded shortest representatives rather than enumerating all possible walks.
No exported case was truncated. This compares whether a selected pair is reached, not total
path counts, full frontend coverage or general precision/performance superiority. Both
engines use conservative propagation and have different semantic defaults. Returned Goern
paths separately record uncertain external calls and unsupported constructs.

“Same-function” classifies the source and sink endpoints. A conservative returned path
may visit additional helpers: the YAML path includes a filename-validator detour. The
two required helper cases have endpoints in different functions.

## Direct and application-transitive paths

| Case | Source location | Sink location | Observed propagation |
| --- | --- | --- | --- |
| SQL username | `sql_injection_lab/app.py:46` | `:57` | Form input → formatted SQL → `execute` |
| SQL password | `sql_injection_lab/app.py:47` | `:57` | Form input → formatted SQL → `execute` |
| Shell command | `command_injection_lab/app.py:19` | `:29` | Domain → formatted command → `Popen`, with `shell=True` |
| Dynamic evaluation | `command_injection_lab/app.py:48` | `:49` | Form value → alias → `eval` |
| SSRF | `ssrf_lab/app.py:35` | `:37` | Form URL → alias → `requests.get` |
| File read | `ssrf_lab/app.py:18` | `:22` | Form filename → path join → `open` |
| Pickle from form | `insec_des_lab/main.py:37` | `:40` | Form value → Base64 decoding → `pickle.loads` |
| Pickle from cookie | `software_integrity_lab/app.py:33` | `:44` | Cookie → Base64 decoding → `pickle.loads` |
| YAML upload | `a9_uckv_lab/app.py:54` | `:62` | Uploaded file → stream → `yaml.load` with `yaml.Loader` |
| Image expression | `a9_uckv_lab/app.py:80` | `:94` | Form expression → `ImageMath.eval` |
| XML body | `xxe_lab/app.py:61` | `:61` | Request body → decoding → `parseString` with external entities enabled |
| Template content | `template_injection_lab/app.py:96` | `:44` | Content → `create_blog_post` parameter → formatted template → file write |
| Template title | `template_injection_lab/app.py:95` | `:44` | Title → `create_blog_post` parameter → formatted template → file write |

Paths above are under `dockerized_labs/`. The JSON artifacts retain full paths, node
identifiers, methods, source/sink matches and exported paths. Multiline calls can have
argument line numbers different from their enclosing call's first line.

The template cases establish persistence of untrusted data to template files. Cross-request
loading and rendering of those files was not modeled. The commented `render_template_string`
call is absent from the graph; its absence does not establish that stored-template rendering
is safe. ImageMath exploitability depends on the deployed Pillow version: the lab pins
8.0.0 while the repository root pins 12.1.0. This baseline establishes the input flow only.

Negative controls tested branch-only influence from the command lab's OS selector,
an unrelated constant SQL setup statement, and the commented-out template rendering call.
The branch control tests explicit data taint, not implicit control-dependence taint.

## Third-party and transitive dependency paths

A second graph included 18 Requests 2.28.2 Python files and 38 urllib3 1.26.9 files,
extracted from SHA-256-verified wheels without installing or executing either package.
These versions match the root requirements; Requests also satisfies the SSRF lab's
`requests>=2.26.0` requirement. Flask and the rest of the dependency tree were not parsed.

| Graph input | Nodes | Edges |
| --- | ---: | ---: |
| PyGoat tracked Python | 61,496 | 432,655 |
| PyGoat + Requests + urllib3 | 163,057 | 1,114,367 |

The five HTTP-input probes targeted URL arguments at these checkpoints:

1. `requests/api.py:73`: forwarding inside `get`.
2. `requests/api.py:59`: forwarding to `Session.request`.
3. `requests/adapters.py:489`: forwarding to a connection pool's `urlopen`.
4. `urllib3/connectionpool.py:703`: forwarding inside `urlopen` to `_make_request`.
5. `urllib3/connectionpool.py:398`: forwarding to the HTTP connection's `request`.

In the recorded **Joern** run, every probe matched its HTTP source and sink argument, but none produced an end-to-end
path. The call at `dockerized_labs/ssrf_lab/app.py:37` resolved to an external placeholder
named `requests/__init__.py:<module>.get`, with no implementation filename. The real
implementation exists in `requests/api.py:62` and is re-exported at `requests/__init__.py:160`.
This is an observed import/re-export linkage gap in the tested configuration.

Four controls began at dependency function URL parameters and reached the next local
forwarding call. They confirm dependency source was parsed and local data-flow edges
exist. They do not prove that PyGoat's HTTP input reaches those parameters. Further
dynamic-dispatch gaps can remain after the first failed link.

The source-inspected route runs through Requests' API, Session and adapter layers into
urllib3's connection pool. **Joern did not verify that entire route from PyGoat input.**
The result is unresolved dependency taint, not evidence that the route is safe.

In **Goern**, ordinary relative import/re-export resolution links the application
`requests.get(url)` to `requests/api.py:<module>.get`. Actual/formal bindings trace the
input to `requests/api.py:73`, then through `request()` to its URL argument at line 59.
Both returned paths contain dependency-body nodes and application source nodes. This
establishes those two checkpoints. Receiver typing from source facts (constructor calls,
single provable return classes, `__enter__` results of `with ... as`, and aliases) and a
bounded closed-world heap model now resolve `session.request` to `Session.request`,
`self.send` to `Session.send`, `self.get_adapter` to `Session.get_adapter` and, through the
`Session.adapters` dict that `get_adapter` iterates, `adapter.send` (`requests/sessions.py:701`)
to `HTTPAdapter.send`. Multi-candidate dispatch (a receiver is a set of up to 8 classes), set-valued dict
elements, a minimal model of user-defined mapping containers (`RecentlyUsedContainer`), a
structural exclusion of definitions in mutually exclusive `if` arms and splat-aware argument
binding now also resolve `conn.urlopen` (`requests/adapters.py:489`) to
`HTTPConnectionPool.urlopen`, so that entry edge exists. The user-container model assumes
that the class is a faithful mapping; that assumption is not checked. Each of the three
deeper probes was at 0 paths at that stage (historical, superseded by the last two bullets below):

- `adapters.py:489`: not truncated. Bisection shows that taint from the application input
  flows through `Request(url=...)`, `prepare` and `prepare_url` into the `self.url` stores.
  It breaks at the reads of `request.url` / `request.path_url` on `request` *parameters* of
  `Session.send`, `HTTPAdapter.send` and `request_url`: the parameter class is unknown, so no
  heap edge links those reads to the stores (the `url` stores span unrelated class
  families). The parameter is unknown because an unresolved call named `send` on a receiver
  of unknown class (`low_conn.send(...)` inside `HTTPAdapter.send`) may be a caller of the
  same-named methods; its arity is compatible with them, so treating it as a non-caller
  would be unsound. This is an inherent limit of the closed-world parameter typing, not a
  case-specific gap, and no case-specific edge was added. The `Session.send` <->
  `resolve_redirects` parameter cycle is now solved as a least fixpoint over the calls outside
  it, so that cycle no longer blocks the typing by itself. Skipping the `low_conn.send` caller
  in an experiment that was not kept (it is unsound) gains one resolved call and leaves every
  case result unchanged, so this probe stays at 0 paths for further reasons as well.
- `connectionpool.py:703` and `:398`: the sink bodies are analyzed, the `_make_request` call
  at 703 resolves, and taint from `urlopen`'s `url` parameter reaches both sinks (one path
  each from that parameter, the dependency-local controls). From the application input
  both probes are 0 paths. They used to be truncated by the state budget; measurement showed
  100,000 states over only about 960 distinct nodes (12,392 call contexts, 94% at call depth
  5 or more, 25 states through heap edges): `urlopen` calls itself and its
  `NTLMConnectionPool.urlopen` override, and each recursive call site added a new call context
  per level. Calls inside one recursion group no longer push a context (a sound
  over-approximation, `query/taint/recursion.go`), and the searches now finish in 6,272 states
  with `truncated: false`. Their 0 paths is therefore a missing-edge outcome of the current
  model, expected to be the same `request.url` link as the first probe (not verified
  separately), and still not a safe verdict.
- Since this write-up: `goern explain-params` showed that `HTTPAdapter.request_url.request` was
  also blocked because an unrelated parameter named `request_url` in urllib3 made the method
  look like it escapes as a value (fixed generically), plain `@property` getters are now
  linked to their reads, and the strict rule for `low_conn.send(...)` was kept by decision.
- All three probes were then traced with `-frontier`: they are gated by the `adapters.py:489`
  `url` argument, whose backward closure ended at `p = PreparedRequest()` because
  `p.prepare(url=...)` did not flow back into `p`. Joern defines every identifier argument of
  every call, links arguments to each other and gives every parameter an out-parameter
  (`ReachingDefProblem.definitionsOf`, `DdgGenerator`, `MethodDecoratorPass`); Goern now does
  the same: calls define their identifier arguments, an unresolved call links its arguments
  to each other (Joern's call-site assumption), a resolved call is summarized by its callee's
  out-parameters, and common container mutators (`list.append`, `dict.update`, ...) have
  built-in summaries (K15, K16). The search orders states by assumed argument hops first and
  path length second, so a short route that rests on the assumption never hides a longer
  route made of modeled flows. All five probes are **reached** (1 path each)
  with **0 assumed hops** in the default run and in the strict run (`goern parse
  --no-argument-assumption`, `results/goern-with-http-strict.json`), which drops the
  assumption altogether and also returns the `control_urllib3_*` cases to 1 path each. The
  default run's `control_urllib3_*` cases have 29 and 30 paths: the open-context source is a
  parameter, so every distinct call context is a representative, and the paths come out
  ordered by assumed hops (the first has none); `argumentFlowCalls` lists the hops of the
  rest. The default run reports the five dependency cases as truncated by `call_depth`
  (the limit is 8, Joern's recorded setting): since member-path definitions (below) a tail of
  about 40 states lies one call level deeper; at depth 9 nothing is truncated and the search
  grows by those 40 states, and the strict run is not truncated. The 13 application pairs cross no assumed hop in either run. Joern reached 0 of 5
  because of unresolved linking; Goern resolves more calls, so 5 of 5 is not a like-for-like
  parity result.

- Review against Joern's data-flow code (K17): `d['k'] = source(); sink(d)` and
  `self.items.append(source()); sink(self.items)` found no path, because Goern defined only
  identifiers; Joern defines every call argument and every assigned target by its code and lets
  a use of the container see them. Goern now defines member paths the same way, and takes
  Joern's DefaultSemantics for `indexAccess` (the key does not flow) and `conditional` (the
  condition does not flow). The 13 pairs, the 3 negatives and all five probes are unchanged by
  this; its effect is shown by the synthetic tests in `passes/memberpath_test.go`.

That is not a safe verdict: a result of 0 paths is not evidence that the route is safe. The
heap model types a field, dict or container by the union of its stores, a parameter by the
union over analyzed call sites, and anything it cannot prove stays unknown. The
application scope is unchanged (13 positive pairs, 3 negative controls, 147 resolved
calls); the with-dependencies scope resolves 944 calls (925 before multi-candidate dispatch,
user containers and the if-arm filter). Analyzed dependency bodies cover the Requests
API and Session methods; no library summary stands in for any of them.
All four dependency-local controls pass independently. Their success is not an end-to-end
application result. The JSON exports include callee names, call-site bindings and scope
classification; no case-specific analysis edges or library summaries were injected.

Root `requirements.txt` lists both Requests and urllib3 explicitly. urllib3 is therefore
a direct requirement and is also reachable through a Requests dependency edge; it must
not be labeled transitive-only. Package dependency reachability and data-flow reachability
are distinct measurements.

## Reproduce

Build and run Goern from the module directory, after preparing the snapshots as below:

```sh
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
./bin/goern parse /private/tmp/goern-pygoat-app --language python --with-dataflow --workers 4 \
  -o /private/tmp/goern-pygoat-dataflow.cpg
go run ./evaluation/pygoat/goern -graph /private/tmp/goern-pygoat-dataflow.cpg \
  -output /private/tmp/goern-application.json
./bin/goern parse /private/tmp/goern-pygoat-with-http --language python --with-dataflow --workers 4 \
  -o /private/tmp/goern-pygoat-with-http-dataflow.cpg
go run ./evaluation/pygoat/goern -graph /private/tmp/goern-pygoat-with-http-dataflow.cpg \
  -scope with-dependencies -output /private/tmp/goern-with-http.json
./bin/goern scan /private/tmp/goern-pygoat-app --format sarif > /private/tmp/pygoat-candidates.sarif
```

The small scan catalog currently yields 11 candidates on this input; that is a separate
workload from the 13 positive regression pairs (which also cover XML and template-write
endpoints outside that catalog). See `docs/python-analysis.md` for language/precision limits
and `docs/benchmarks.md` for measured memory and allocation costs. The paths above assume
the staged snapshots from the recorded run; use `prepare.py` to recreate them if absent.

Use [Joern v4.0.690](https://github.com/joernio/joern/releases/tag/v4.0.690), the version executed here.
The macOS arm64 release asset SHA-256 was
`345342a64f95c975e19f91bbe49965e2b092f55e7024bbdeb419c72e61a2cf69`.
Only CLI libraries, launchers and the Python frontend were extracted into `/private/tmp`.
The temporary Python launcher called the bundled frontend directly because `greadlink`
was unavailable on this Mac. Analysis libraries were unmodified.

The commands below run from the Go module directory. Set `JOERN_DIST` to the extracted
`joern-cli` directory. Test execution used Java 25, `-Xmx2g` and four active processors;
the heap setting is a limit, not a measured RSS result. Parse/analysis RSS was not measured.

```sh
export JOERN_DIST=/private/tmp/goern-joern-v4.0.690/joern-cli
export JAVA_TOOL_OPTIONS='-Xmx2g -XX:ActiveProcessorCount=4'

python3 -m unittest discover -s evaluation/pygoat -v
python3 evaluation/pygoat/prepare.py \
  --source /path/to/pygoat \
  --output /private/tmp/pygoat-application
python3 evaluation/pygoat/validate.py --snapshot /private/tmp/pygoat-application

"$JOERN_DIST/bin/joern-parse" /private/tmp/pygoat-application \
  --language PYTHONSRC --output /private/tmp/pygoat-application.cpg
"$JOERN_DIST/bin/repl-bridge" --script evaluation/pygoat/taint.sc \
  --param cpgPath=/private/tmp/pygoat-application.cpg \
  --param casesPath=evaluation/pygoat/cases.json \
  --param outputPath=/private/tmp/pygoat-application-results.json \
  --param scope=application
```

For the dependency run, download source wheels and prepare a new, separate snapshot:

```sh
python3 -m pip download --no-deps --only-binary=:all: \
  --dest /private/tmp/pygoat-wheels requests==2.28.2 urllib3==1.26.9
python3 evaluation/pygoat/prepare.py \
  --source /path/to/pygoat \
  --output /private/tmp/pygoat-with-http \
  --requests-wheel /private/tmp/pygoat-wheels/requests-2.28.2-py3-none-any.whl \
  --urllib3-wheel /private/tmp/pygoat-wheels/urllib3-1.26.9-py2.py3-none-any.whl
python3 evaluation/pygoat/validate.py \
  --snapshot /private/tmp/pygoat-with-http --scope with-dependencies
```

Parse that snapshot and repeat the query command with the corresponding CPG/output paths
and `--param scope=with-dependencies`. `inspect.sc` accepts `cpgPath` and `outputPath` and
exports resolved call targets for diagnosing import/linking failures.

Snapshot preparation copies tracked Python files only and records their content hashes,
the commit, tracked worktree changes, requirement files and dependency wheel hashes.
It refuses an existing output directory or an output directory inside the target repo.
The original PyGoat repository was unchanged. Its untracked Pysa models, reports and
virtual environment were excluded. The existing zero-finding Pysa report was not used
as ground truth; its custom source file does not model Flask HTTP accessor sources.

The query uses Joern DefaultSemantics, call depth 8, argument expansion limits 128,
and an export limit of 200 paths per case. The export limit bounds serialized output,
not the query engine's internal computation. No export was truncated in this run.
Unmodeled calls/fields can conservatively overapproximate propagation. The returned
paths are candidate static paths, not an enumeration of concrete executions.

## Saved evidence and next comparison gate

- [Machine-readable comparison](results/comparison.json)
- [Application paths and controls](results/joern-application.json)
- [Dependency probes and local controls](results/joern-with-http.json)
- [Failed call-link evidence](results/linkage.json)
- [Pinned input inventory and hashes](results/input-manifest.json)
- [Executable case definitions](cases.json)

Dependency node source text is omitted from saved path exports; locations, methods and
path structure remain. The complete downloaded packages and Joern distribution stay
outside this repository. Generated CPG binaries are also outside the repository.

Before claiming Goern parity, implement Milestones 2–4, run these same selectors on the
same pinned inputs, preserve explicit unsupported/unresolved statuses, and compare
source/sink identities and path structure independently of engine-specific node IDs.
Add broader scanning and repository-scale CPU/RSS measurements after that correctness gate.

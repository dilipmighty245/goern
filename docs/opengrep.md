# OpenGrep taint rules

`goern opengrep scan` runs a subset of OpenGrep (Semgrep) taint-mode rules against Goern's code property graph and writes a
report shaped like `opengrep scan --json`. It is not OpenGrep: it does not parse the rule patterns as code, it translates a
fixed list of pattern forms into graph selectors and rejects every other form by name, so a rule that Goern cannot honour fails
loudly instead of silently matching nothing.

```
goern opengrep scan <source-dir> --config rules/ [--language java] [--format json|text] [--output file]
goern opengrep scan --cpg app.cpg --config rule.yaml        # a CPG from `goern parse --with-dataflow`
goern opengrep scan <dir> --config rule.yaml \
    --require-dependency org.apache.logging.log4j:log4j-core:2.14.1
```

`--config` is a rule file or a directory of `.yaml`/`.yml` files and may repeat. `--require-dependency group:artifact[:version]`
reproduces the wrapper script of the log4j recipe: the scan runs only if every requirement is declared in `--deps` files, or in
`build.gradle*` and `pom.xml` at the top of the source directory. Otherwise Goern writes an empty report with a note, prints
`required dependency not declared ... skipping sink reachability` to standard error, and exits 0.

## Supported rule shape

`mode: taint`, a `severity` of ERROR, WARNING or INFO, `languages` listing the scanned language, and non-empty `pattern-sources`
and `pattern-sinks`. Java is the language with the full pattern set; for Python, JavaScript and Go only call patterns translate.

| Pattern | Becomes |
|---|---|
| `$X.name(...)` | a call named `name` |
| `a.b.name(...)`, `name(...)` | a call named `name` whose code matches the written qualifier |
| `(pkg.Type $V).name(...)` (Java) | a call whose resolved full name is `pkg.Type.name:...` |
| `$V.name(...)` with `metavariable-type: {metavariable: $V, type: pkg.Type}` (Java) | the same typed call |
| `$RET $M(..., @Ann $T $P, ...) { ... }` and `@Ann(...)` forms (Java) | a method parameter carrying the ANNOTATION node; `@$ANN` matches any annotation |
| `pattern-either`, `patterns` with one base pattern, `focus-metavariable`, `metavariable-type` | as above |

Annotation parentheses are matched as written: `@$A $T $P` matches an annotation without arguments, `@$A(...) $T $P` one with.
Sinks must be calls. Method-declaration patterns select the parameter, which is the tainted value.

A sink typed with a full package name matches only where the CPG resolved the receiver's type (the `goern_evidence` field is
`cpg-resolved`; `cpg-name-only` marks a sink matched by name). A logger the frontend could not resolve is not matched and shows as
`sinks: 0` for the rule in the `goern.rules` summary.

## Output

`results[]` carries `check_id` (the plain rule id; real OpenGrep prefixes it with the rule directory name), `path`, `start`,
`end`, and `extra` with `message`, `severity`, `lines` (the sink call's code), `metadata` and `dataflow_trace`
(`taint_source`, `intermediate_vars`, `taint_sink`). Offsets are always 0. One finding is kept per sink call: the shortest path.
The `goern` section holds per-rule source/sink/finding counts, `flow_truncated`, and notes.

## Limits

- The flow search is the bounded interprocedural backward taint of `query/taint`; `--max-states`, `--max-depth`,
  `--max-call-depth`, `--max-paths`, `--scratch-bytes` and `--timeout` bound it. When a bound or the deadline is hit the report says
  so and a rule without findings is "not established clean".
- `--batch-size` (default 16) searches the sink arguments of a rule in ordered batches. Every batch has its own `--max-states` and
  `--max-paths`, so sinks that explode (Kafka or `ObjectMapper` paths) cannot use up the budget of the sinks behind them; the graph
  indexes are built once. `--max-paths` therefore bounds each batch, not the whole report. `--batch-size 0` restores one budget
  shared by all sinks. A batch that hits a bound still marks the rule truncated.
- Sanitizers, propagators, `pattern-not`, `pattern-inside`, regexes over code, `metavariable-regex` and search mode are rejected.
- No findings never proves the code safe.

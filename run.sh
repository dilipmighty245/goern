#!/usr/bin/env bash
# Parse a Java/Spring repo into a Goern CPG, trace source -> sink flows and run the CVE reports.
#
# Usage:
#   ./run.sh <repo-dir> [options]
#
# Options (or the environment variable in brackets):
#   -o, --out DIR        output directory                         [OUT]        default: ./run-out/<repo-name>
#   -l, --language LANG  java|python|c|cpp|javascript|typescript|go [LANGUAGE]  default: java
#       --sink-regex RE  sink method full-name regex (whole name) [SINK_REGEX] default: log4j and slf4j loggers
#       --sink NAME      sink by bare call name instead (e.g. warn); overrides --sink-regex  [SINK]
#       --sink-arg N     sink argument position                   [SINK_ARG]   default: 2
#       --deps FILE      dependency input for the reports (gradle tree, build.gradle, pom.xml, lockfile)
#                                                                 [DEPS]
#       --gradle         create DEPS with `gradle dependencies` inside the repo (needs gradlew or gradle)
#       --max-states N   flow search budget (hard cap 5000000)    [MAX_STATES] default: 5000000
#       --max-paths N    paths to return (hard cap 10000)         [MAX_PATHS]  default: 10000
#       --graph-depth N  call hops of the call-graph step (0 skips it)  [GRAPH_DEPTH] default: 4
#       --include-tests  also parse src/test sources (default: skipped) [INCLUDE_TESTS=1]
#       --skip-build     reuse bin/goern                          [SKIP_BUILD=1]
#       --skip-parse     reuse OUT/app.cpg                        [SKIP_PARSE=1]
#   -h, --help
#
# Every step runs on one core and prints wall time, CPU time and peak memory.
# The reports always end with VERDICT: REVIEW, and a count of 0 is never a safe verdict.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GOERN="$ROOT/bin/goern"

REPO=""
OUT="${OUT:-}"
LANGUAGE="${LANGUAGE:-java}"
SINK="${SINK:-}"
SINK_REGEX="${SINK_REGEX:-org[.]apache[.]logging[.]log4j.*[.](trace|debug|info|warn|error|fatal):.*|org[.]slf4j[.]Logger[.](trace|debug|info|warn|error):.*}"
INCLUDE_TESTS="${INCLUDE_TESTS:-0}"
SINK_ARG="${SINK_ARG:-2}"
DEPS="${DEPS:-}"
USE_GRADLE=0
MAX_STATES="${MAX_STATES:-5000000}"
MAX_PATHS="${MAX_PATHS:-10000}"
GRAPH_DEPTH="${GRAPH_DEPTH:-4}"
SKIP_BUILD="${SKIP_BUILD:-0}"
SKIP_PARSE="${SKIP_PARSE:-0}"
SOURCE_CODE='@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b'

usage() { sed -n '2,25p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    -o|--out) OUT="$2"; shift 2 ;;
    -l|--language) LANGUAGE="$2"; shift 2 ;;
    --sink) SINK="$2"; shift 2 ;;
    --sink-regex) SINK_REGEX="$2"; shift 2 ;;
    --include-tests) INCLUDE_TESTS=1; shift ;;
    --sink-arg) SINK_ARG="$2"; shift 2 ;;
    --deps) DEPS="$2"; shift 2 ;;
    --gradle) USE_GRADLE=1; shift ;;
    --max-states) MAX_STATES="$2"; shift 2 ;;
    --max-paths) MAX_PATHS="$2"; shift 2 ;;
    --graph-depth) GRAPH_DEPTH="$2"; shift 2 ;;
    --skip-build) SKIP_BUILD=1; shift ;;
    --skip-parse) SKIP_PARSE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
    *) if [ -z "$REPO" ]; then REPO="$1"; shift; else echo "unexpected argument: $1" >&2; exit 2; fi ;;
  esac
done

if [ -z "$REPO" ] || [ ! -d "$REPO" ]; then
  echo "error: pass the repo directory as the first argument" >&2
  usage >&2
  exit 2
fi
REPO="$(cd "$REPO" && pwd)"
OUT="${OUT:-$ROOT/run-out/$(basename "$REPO")}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
CPG="$OUT/app.cpg"

step() { printf '\n==> %s\n' "$*"; }

# timed LABEL CMD...: run on one core, print wall/CPU/peak memory, keep stdout for the caller.
# Resource lines go to stderr and to OUT/resources.tsv.
timed() {
  local label="$1"; shift
  local tfile; tfile="$(mktemp)"
  local rc=0
  if [ "$(uname)" = "Darwin" ]; then
    GOMAXPROCS=1 /usr/bin/time -l -o "$tfile" "$@" || rc=$?
    local wall user sys rss
    wall=$(awk '/ real /{print $1; exit}' "$tfile")
    user=$(awk '/ real /{print $3; exit}' "$tfile")
    sys=$(awk '/ real /{print $5; exit}' "$tfile")
    rss=$(awk '/maximum resident set size/{printf "%.1f", $1/1048576}' "$tfile")
  else
    GOMAXPROCS=1 /usr/bin/time -v -o "$tfile" "$@" || rc=$?
    local wall user sys rss
    wall=$(awk -F': ' '/Elapsed \(wall clock\)/{n=split($2,a,":"); s=0; for(i=1;i<=n;i++) s=s*60+a[i]; print s}' "$tfile")
    user=$(awk -F': ' '/User time/{print $2}' "$tfile")
    sys=$(awk -F': ' '/System time/{print $2}' "$tfile")
    rss=$(awk -F': ' '/Maximum resident set size/{printf "%.1f", $2/1024}' "$tfile")
  fi
  rm -f "$tfile"
  printf '%s\twall_s=%s\tuser_s=%s\tsys_s=%s\tpeak_rss_mb=%s\trc=%s\n' \
    "$label" "$wall" "$user" "$sys" "$rss" "$rc" | tee -a "$OUT/resources.tsv" >&2
  return "$rc"
}

# 1. Build ---------------------------------------------------------------------------------------
if [ "$SKIP_BUILD" != "1" ]; then
  step "Build goern (needs Go and a C compiler; Tree-sitter uses CGO)"
  (cd "$ROOT" && CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern)
fi
[ -x "$GOERN" ] || { echo "error: $GOERN not found; run without --skip-build" >&2; exit 1; }

: > "$OUT/resources.tsv"

# 2. Parse ---------------------------------------------------------------------------------------
if [ "$SKIP_PARSE" != "1" ]; then
  TEST_ARGS=()
  if [ "$INCLUDE_TESTS" != "1" ] && { [ "$LANGUAGE" = "java" ] || [ "$LANGUAGE" = "go" ]; }; then TEST_ARGS=(--exclude-tests); fi
  step "Generate the CPG: goern parse $REPO --language $LANGUAGE --with-dataflow ${TEST_ARGS[*]-}"
  timed parse "$GOERN" parse "$REPO" --language "$LANGUAGE" --with-dataflow ${TEST_ARGS[@]+"${TEST_ARGS[@]}"} \
    --workers 1 --timeout 60m -o "$CPG" > "$OUT/parse.json"
fi
[ -f "$CPG" ] || { echo "error: $CPG does not exist" >&2; exit 1; }

step "CPG summary: goern info"
"$GOERN" info "$CPG" > "$OUT/info.json"
python3 -I - "$OUT/info.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
g = d["graph"]
print("nodes: %d  edges: %d  storage: %.1f MB" % (g["Nodes"], g["Edges"], g["StorageBytes"] / 1048576))
top = sorted(d["node_kinds"], key=lambda k: -k["count"])[:8]
print("top node kinds: " + ", ".join("%s=%d" % (k["kind"], k["count"]) for k in top))
if g["Nodes"] < 100:
    print("WARNING: almost empty graph; check --language and that the path holds source files")
PY

# 3. Explore -------------------------------------------------------------------------------------
if [ -n "$SINK" ]; then
  SINK_SELECT=(--sink-name "$SINK"); EXPLORE=(--name "$SINK"); SINK_LABEL="name '$SINK'"
else
  SINK_SELECT=(--sink-full-name-regex "$SINK_REGEX"); EXPLORE=(--full-name-regex "$SINK_REGEX"); SINK_LABEL="full name /$SINK_REGEX/"
fi
step "Sink calls with $SINK_LABEL"
"$GOERN" query "$CPG" --kind CALL ${EXPLORE[@]+"${EXPLORE[@]}"} --limit 20 > "$OUT/sink-calls.jsonl"
python3 -I - "$OUT/sink-calls.jsonl" <<'PY'
import json, sys
records = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
rows = [r for r in records if r.get("type") != "summary"]
summary = [r for r in records if r.get("type") == "summary"]
print("%d call(s) shown (limit 20)%s" % (len(rows), "  [truncated]" if summary and summary[0].get("truncated") else ""))
for r in rows:
    print("  %s:%s  %s" % ((r.get("filename") or "").split("/")[-1], r.get("line"), r.get("code")))
PY

# 3b. Call graph ---------------------------------------------------------------------------------
if [ "$GRAPH_DEPTH" -gt 0 ]; then
  if [ -n "$SINK" ]; then GRAPH_ROOT=".*[.]$SINK:.*"; else GRAPH_ROOT="$SINK_REGEX"; fi
  step "Call graph: who reaches $SINK_LABEL (callers, $GRAPH_DEPTH hops)"
  timed callgraph "$GOERN" query callgraph "$CPG" --full-name-regex "$GRAPH_ROOT" --direction callers \
    --max-depth "$GRAPH_DEPTH" --limit 100000 > "$OUT/callgraph.jsonl" || echo "call graph: no matching sink target" >&2
  python3 -I - "$OUT/callgraph.jsonl" <<'PY'
import collections, json, sys
records = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
edges = [r for r in records if r.get("type") == "edge"]
summary = [r for r in records if r.get("type") == "summary"]
if not summary:
    print("no call graph (no call target matches)")
    sys.exit(0)
hops = collections.Counter(e["depth"] for e in edges)
print("%d call site(s): %s" % (len(edges), ", ".join("%d at hop %d" % (hops[d], d) for d in sorted(hops))))
if summary[0].get("truncated"):
    print("TRUNCATED by %s: raise --graph-depth for callers further up" % "/".join(summary[0].get("reasons", [])))
direct = collections.Counter(e["caller"].split(":")[0] for e in edges if e["depth"] == 1)
for name, count in direct.most_common(10):
    print("  %4d  %s" % (count, name))
print("full edge list: %s" % sys.argv[1])
PY
fi

# 4. Flows ---------------------------------------------------------------------------------------
step "Trace flows: sources = Spring request parameters, sink = $SINK_LABEL argument $SINK_ARG"
timed flows "$GOERN" query flows "$CPG" \
  --source-kind METHOD_PARAMETER_IN --source-code "$SOURCE_CODE" \
  "${SINK_SELECT[@]}" --sink-argument "$SINK_ARG" \
  --max-states "$MAX_STATES" --max-paths "$MAX_PATHS" --scratch-bytes 2147483648 --timeout 30m > "$OUT/flows.json"
python3 -I - "$OUT/flows.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1]))
r = d["result"]
paths = d.get("paths", [])
print("sources: %d  sink arguments: %d  paths: %d  visited states: %d  truncated: %s"
      % (d["source_count"], d["sink_argument_count"], len(paths), r["visited_states"], r["truncated"]))
if r["truncated"]:
    print("TRUNCATED (%s): the path count is a lower bound" % ", ".join(r.get("truncation_reasons", [])))
    hints = {"paths": "raise --max-paths", "states": "raise --max-states (hard cap 5000000); otherwise narrow the search with a sink or source filter",
             "call_depth": "raise --max-call-depth", "depth": "raise --max-depth",
             "path_depth": "paths longer than --max-depth were cut; raise --max-depth"}
    for reason in r.get("truncation_reasons", []):
        if reason in hints:
            print("  %s: %s" % (reason, hints[reason]))
assumed = [len(q.get("argument_flows") or []) for q in r.get("paths", [])]
if len(assumed) == len(paths) and paths:
    firm = sum(1 for n in assumed if n == 0)
    print("paths without assumed argument hops: %d of %d" % (firm, len(paths)))
    if firm < len(paths):
        print("  An assumed hop is Joern's call-site assumption: a value passed to a call without a flow summary may have been")
        print("  stored into its receiver or another argument. Such paths over-approximate; review the ones with 0 first.")
shown = 5
for i, p in enumerate(paths[:shown]):
    print("\n== path %d%s" % (i, ("  [assumed argument hops: %d]" % assumed[i]) if len(assumed) == len(paths) and assumed[i] else ""))
    for e in p["elements"]:
        print("  %-22s %-60s %s:%s" % (e.get("kind"), " ".join((e.get("code") or "").split())[:60],
              (e.get("filename") or "").split("/")[-1], e.get("line")))
if len(paths) > shown:
    print("\n... %d more paths in %s" % (len(paths) - shown, sys.argv[1]))
PY

# 5. Dependencies (optional) ---------------------------------------------------------------------
if [ "$USE_GRADLE" = "1" ] && [ -z "$DEPS" ]; then
  step "Resolve dependencies with Gradle"
  GRADLE_CMD=""
  if [ -x "$REPO/gradlew" ]; then GRADLE_CMD="$REPO/gradlew"; elif command -v gradle >/dev/null 2>&1; then GRADLE_CMD="gradle"; fi
  if [ -n "$GRADLE_CMD" ]; then
    DEPS="$OUT/deps.txt"
    (cd "$REPO" && "$GRADLE_CMD" dependencies --configuration runtimeClasspath > "$DEPS") \
      || { echo "warning: gradle failed; reports run without dependency evidence" >&2; DEPS=""; }
  else
    echo "warning: no gradlew or gradle found; reports run without dependency evidence" >&2
  fi
fi
DEPS_ARGS=()
if [ -n "$DEPS" ]; then DEPS_ARGS=(--deps "$DEPS"); else
  echo "note: no --deps given, so the reports carry no dependency evidence"
fi

# 6. Reports -------------------------------------------------------------------------------------
for spec in log4shell spring4shell; do
  step "Report: specs/$spec.json"
  ADV=()
  if [ -d "$ROOT/advisory/testdata" ]; then ADV=(--advisories "$ROOT/advisory/testdata"); fi
  (cd "$ROOT" && timed "report-$spec" "$GOERN" report --cpg "$CPG" --spec "specs/$spec.json" \
    ${DEPS_ARGS[@]+"${DEPS_ARGS[@]}"} ${ADV[@]+"${ADV[@]}"} --timeout 30m) > "$OUT/report-$spec.txt"
  grep -E '^(COMPONENT_PRESENT_ASSERTION|RESOLVED_RUNTIME_VERSION|AFFECTED|SOURCES|APPLICATION_SINK_CALLS|APPLICATION_SINK_ARGUMENTS|SOURCE_TO_APPLICATION_SINK_REACHABLE|SOURCE_SINK_PAIRS|TRUNCATION|VERDICT)' \
    "$OUT/report-$spec.txt" | cut -c1-220 || true
done

step "Resource use (one core)"
column -t -s "$(printf '\t')" "$OUT/resources.tsv"
printf '\nFiles in %s:\n' "$OUT"
ls -1 "$OUT" | sed 's/^/  /'

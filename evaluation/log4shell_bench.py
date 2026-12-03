#!/usr/bin/env python3
"""Goern Log4Shell scenario, report-style. Mirrors dependencyFlowReport.sc of the Joern guide:
SOURCES, APPLICATION_SINK_CALLS, APPLICATION_SINK_ARGUMENTS, SOURCE_TO_APPLICATION_SINK_REACHABLE.
Every step runs under /usr/bin/time -l with GOMAXPROCS=1 (one core).

usage: bench_goern.py <name> <src> <outprefix>"""
import json, os, re, subprocess, sys, tempfile, time

GOERN = os.environ.get("GOERN", os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "bin", "goern"))
SOURCE = r"@(RequestParam|RequestBody|PathVariable|RequestHeader|CookieValue|InputArgument)\b"
NAMES = ["trace", "debug", "info", "warn", "error", "fatal"]
PATTERNS = {
    "log4j": re.compile(r"org\.apache\.logging\.log4j.*[.](trace|debug|info|warn|error|fatal):.*"),
    "slf4j": re.compile(r".*org\.slf4j\.Logger\.(trace|debug|info|warn|error):.*"),
}
ENV = {"GOMAXPROCS": "1"}


def timed(cmd):
    with tempfile.NamedTemporaryFile("w+", suffix=".err") as err:
        start = time.time()
        proc = subprocess.run(["/usr/bin/time", "-l"] + cmd, env=dict(os.environ, **ENV), stdout=subprocess.PIPE, stderr=err, text=True)
        wall = time.time() - start
        err.seek(0)
        text = err.read()
    rss = int(re.search(r"(\d+)\s+maximum resident set size", text).group(1))
    user = float(re.search(r"([\d.]+)\s+user", text).group(1))
    sys_ = float(re.search(r"([\d.]+)\s+sys", text).group(1))
    return proc, {"wall_s": wall, "cpu_s": user + sys_, "rss_mb": rss / 1048576}, text


class Meter:
    """Sums wall and CPU of the steps run through it and keeps the largest peak RSS."""

    def __init__(self):
        self.wall = self.cpu = self.rss = 0.0

    def run(self, cmd):
        proc, m, text = timed(cmd)
        self.wall += m["wall_s"]
        self.cpu += m["cpu_s"]
        self.rss = max(self.rss, m["rss_mb"])
        return proc, text

    def summary(self):
        return {"wall_s": round(self.wall, 2), "cpu_s": round(self.cpu, 2), "cpu_pct": round(100 * self.cpu / max(self.wall, 1e-9)),
                "peak_rss_mb": round(self.rss, 1)}


def nodes(stdout):
    for line in stdout.splitlines():
        rec = json.loads(line)
        if rec.get("type") == "node":
            yield rec


def main(name, src, out):
    result = {"repo": name, "source": src, "cores": 1}
    scc = subprocess.run(["scc", "-i", "java", "--no-cocomo", "--format", "json", src], stdout=subprocess.PIPE, text=True)
    lang = json.loads(scc.stdout)[0]
    result.update(java_files=lang["Count"], java_lines=lang["Lines"], java_code_loc=lang["Code"])

    cpg = out + ".cpg"
    parse = Meter()
    proc, text = parse.run([GOERN, "parse", src, "--language", "java", "--with-dataflow", "--workers", "1", "--timeout", "60m",
                            "--staging-bytes", "1073741824", "-o", cpg])
    result["parse"] = parse.summary()
    if proc.returncode != 0:
        result["parse_error"] = text[-600:]
        print(json.dumps(result)); return
    info = json.loads(proc.stdout.strip().splitlines()[-1])
    result["graph"] = info["graph"]
    ov = info["overlay"]
    result["overlay"] = {k: ov[k] for k in ("methods", "ResolvedCalls", "UnresolvedCalls", "CFGEdges", "REFEdges", "ReachingDefEdges") if k in ov}
    result["cpg_mb"] = round(os.path.getsize(cpg) / 1048576, 1)

    analysis = Meter()
    calls = {}
    for name_ in NAMES:
        p, text = analysis.run([GOERN, "query", cpg, "--kind", "CALL", "--name", name_, "--limit", "100000", "--max-string-bytes", "512"])
        if p.returncode != 0:
            raise SystemExit(f"call query failed for {name_}: {text[-300:]}")
        for line in p.stdout.splitlines():
            rec = json.loads(line)
            if rec.get("type") == "summary" and rec.get("truncated"):
                result.setdefault("call_query_truncated", []).append(name_)
        for rec in nodes(p.stdout):
            calls[rec["id"]] = rec
    by_class = {k: [r for r in calls.values() if PATTERNS[k].fullmatch(r.get("method_full_name", ""))] for k in PATTERNS}
    result["application_sink_calls"] = {k: len(v) for k, v in by_class.items()}
    result["logger_named_calls_other"] = len(calls) - sum(len(v) for v in by_class.values())

    arguments = {k: 0 for k in PATTERNS}
    arity = 3
    for k, recs in by_class.items():
        for rec in recs:
            p, _ = analysis.run([GOERN, "query", cpg, "--from", str(rec["id"]), "--edge", "ARGUMENT", "--limit", "100"])
            indexes = [r.get("argument_index", 0) for r in nodes(p.stdout)]
            arguments[k] += sum(1 for i in indexes if i > 0)
            arity = max(arity, max(indexes, default=0))
    result["application_sink_arguments"] = arguments

    sources = 0
    reached = {}
    truncated = False
    runs = 0
    present = sorted({r["name"] for r in calls.values()})
    for name_ in present:
        for arg in range(1, arity + 1):
            p, _ = analysis.run([GOERN, "query", "flows", cpg, "--source-kind", "METHOD_PARAMETER_IN", "--source-code", SOURCE,
                                 "--sink-name", name_, "--sink-argument", str(arg), "--timeout", "10m", "--max-paths", "5000",
                                 "--max-states", "1000000", "--scratch-bytes", "2147483648"])
            runs += 1
            if p.returncode != 0:
                result.setdefault("flow_errors", []).append(f"{name_}/{arg}")
                continue
            doc = json.loads(p.stdout.strip().splitlines()[0])
            sources = max(sources, doc.get("source_count", 0))
            truncated = truncated or bool(doc.get("result", {}).get("truncated"))
            for path in doc.get("paths", []):
                last = path["elements"][-1]
                reached.setdefault((last.get("filename"), int(last.get("line", 0))), set()).add((path["elements"][0]["id"], last["id"]))
    result["flow_queries"] = runs
    result["flow_truncated"] = truncated
    result["sources"] = sources

    position = {}
    for k, recs in by_class.items():
        for rec in recs:
            position.setdefault((rec["filename"], rec["line"]), (k, rec))
    other = {}
    for rec in calls.values():
        other.setdefault((rec["filename"], rec["line"]), rec)
    sink_args = {k: set() for k in PATTERNS}
    pairs = {k: set() for k in PATTERNS}
    pairs["other"] = set()
    sink_args["other"] = set()
    for where, found in reached.items():
        k = position[where][0] if where in position else "other"
        if k == "other" and where not in other:
            continue
        for source, sink in found:
            pairs[k].add((source, sink))
            sink_args[k].add(sink)
    result["source_to_sink"] = {k: {"reachable_sink_arguments": len(sink_args[k]), "source_sink_pairs": len(pairs[k]),
                                    "distinct_sources": len({s for s, _ in pairs[k]})} for k in pairs}
    result["examples"] = [f"{w[0]}:{w[1]} {position[w][1]['code'][:100]}" for w in sorted(reached) if w in position][:10]
    result["analysis"] = analysis.summary()
    result["total"] = {"wall_s": round(parse.wall + analysis.wall, 2), "cpu_s": round(parse.cpu + analysis.cpu, 2),
                       "peak_rss_mb": round(max(parse.rss, analysis.rss), 1)}
    print(json.dumps(result))
    json.dump(result, open(out + ".json", "w"), indent=1)


if __name__ == "__main__":
    main(*sys.argv[1:])

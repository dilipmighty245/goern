#!/usr/bin/env python3
"""Run Goern and Joern on the same corpora and tabulate time, memory, counts and flows.

    python3 evaluation/compare/compare.py run --goern bin/goern \
        --joern-dist /private/tmp/goern-joern-v4.0.690/joern-cli --work /private/tmp/goern-compare \
        --output evaluation/compare/results/run.json [--only NAME ...] [--no-joern] [--repeat 3]
    python3 evaluation/compare/compare.py table evaluation/compare/results/run.json > docs/comparison.md

Peak memory is the largest sum of the resident set sizes of the tool's process tree, sampled every 50 ms
(Joern runs a JVM, and joern-parse starts the frontend in a child process).
"""
import argparse
import json
import os
import platform
import shutil
import subprocess
import sys
import threading
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
SOURCE_SUFFIXES = {
    "c": {".c", ".h"},
    "cpp": {".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".tcc", ".cp", ".h++"},
    "python": {".py", ".pyi"},
    "go": {".go"},
    "java": {".java"},
    "javascript": {".js", ".jsx", ".mjs", ".cjs"},
}
GOERN_LANGUAGE = {"c": "c", "cpp": "cpp", "python": "python", "go": "go", "java": "java", "javascript": "javascript"}
JOERN_LANGUAGE = {"c": "NEWC", "cpp": "NEWC", "python": "PYTHONSRC", "go": "GOLANG", "java": "JAVASRC", "javascript": "JSSRC"}


def process_tree_rss(root_pid):
    """Sum of the resident sets (KiB) of a process and all its descendants."""
    try:
        out = subprocess.run(["ps", "-axo", "pid=,ppid=,rss="], capture_output=True, text=True, check=False).stdout
    except OSError:
        return 0
    children, rss = {}, {}
    for line in out.splitlines():
        parts = line.split()
        if len(parts) == 3:
            pid, ppid, size = int(parts[0]), int(parts[1]), int(parts[2])
            children.setdefault(ppid, []).append(pid)
            rss[pid] = size
    total, stack = 0, [root_pid]
    while stack:
        pid = stack.pop()
        total += rss.get(pid, 0)
        stack.extend(children.get(pid, []))
    return total


def measured(command, env=None, cwd=None, stdout=None):
    """Run a command; return (seconds, peak_rss_bytes, returncode)."""
    started = time.monotonic()
    process = subprocess.Popen(command, env=env, cwd=cwd, stdout=stdout, stderr=subprocess.STDOUT)
    peak = [0]
    done = threading.Event()

    def sample():
        while not done.is_set():
            peak[0] = max(peak[0], process_tree_rss(process.pid))
            done.wait(0.05)

    thread = threading.Thread(target=sample, daemon=True)
    thread.start()
    code = process.wait()
    done.set()
    thread.join()
    return time.monotonic() - started, peak[0] * 1024, code


def expand(path):
    gomodcache = subprocess.run(["go", "env", "GOMODCACHE"], capture_output=True, text=True, check=True).stdout.strip()
    return Path(path.replace("{GOMODCACHE}", gomodcache))


def stage(corpus, work):
    """Copy the corpus' source files to work/<name>/src, keeping the relative layout under each source's basename."""
    target = work / corpus["name"] / "src"
    if target.exists():
        shutil.rmtree(target)
    suffixes = SOURCE_SUFFIXES[corpus["language"]]
    files = 0
    for source in corpus["sources"]:
        source = expand(source)
        base = target / (source.name if len(corpus["sources"]) > 1 else "")
        for path in sorted(source.rglob("*")):
            if path.is_file() and path.suffix.lower() in suffixes and ".git" not in path.parts and "__pycache__" not in path.parts:
                destination = base / path.relative_to(source)
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(path, destination)
                files += 1
    size = sum(p.stat().st_size for p in target.rglob("*") if p.is_file())
    return target, files, size


def lines_of(target, language):
    total = 0
    for path in target.rglob("*"):
        if path.is_file() and path.suffix.lower() in SOURCE_SUFFIXES[language]:
            with open(path, "rb") as handle:
                total += sum(1 for _ in handle)
    return total


def run_goern(args, corpus, target, work, spec_path):
    out = work / corpus["name"]
    graph = out / "goern.cpg"
    log = out / "goern-parse.json"
    flags = [] if corpus["language"] != "python" else ["--workers", "4"]
    if corpus["language"] in ("c", "cpp"):
        flags = ["--workers", "4"]
    command = [str(args.goern), "parse", str(target), "--language", GOERN_LANGUAGE[corpus["language"]], "--with-dataflow", *flags, "-o", str(graph)]
    with open(log, "w") as handle:
        seconds, peak, code = measured(command, stdout=handle)
    result = {"tool": "goern", "parse_seconds": seconds, "parse_peak_rss_bytes": peak, "returncode": code}
    if code != 0:
        result["error"] = Path(log).read_text()[-2000:]
        return result
    report = json.loads(Path(log).read_text())
    result["graph_bytes"] = graph.stat().st_size
    result["report"] = {k: v for k, v in report.get("overlay", {}).items() if k != "limitations"}
    result["graph_summary"] = report.get("graph", {})
    measure_out = out / "goern-measure.json"
    command = ["go", "run", "./evaluation/compare/goern", "-graph", str(graph), "-spec", str(spec_path), "-output", str(measure_out)]
    seconds, peak, code = measured(command, cwd=ROOT, stdout=subprocess.DEVNULL)
    result["measure_returncode"] = code
    if code == 0:
        result.update(json.loads(measure_out.read_text()))
    return result


def run_joern(args, corpus, target, work, spec_path):
    out = work / corpus["name"]
    cpg = out / "joern.cpg"
    env = dict(os.environ)
    env["JAVA_TOOL_OPTIONS"] = args.java_options
    dist = Path(args.joern_dist)
    if shutil.which("greadlink") is None:
        # Joern's launchers call GNU readlink; macOS has only readlink (which supports -f).
        shim = Path(args.work) / "shim"
        shim.mkdir(parents=True, exist_ok=True)
        (shim / "greadlink").write_text('#!/bin/sh\nexec readlink "$@"\n')
        (shim / "greadlink").chmod(0o755)
        env["PATH"] = f"{shim}{os.pathsep}{env['PATH']}"
    if cpg.exists():
        cpg.unlink()
    command = [str(dist / "bin" / "joern-parse"), str(target), "--language", JOERN_LANGUAGE[corpus["language"]], "--output", str(cpg)]
    log = out / "joern-parse.log"
    with open(log, "w") as handle:
        seconds, peak, code = measured(command, env=env, stdout=handle)
    result = {"tool": "joern", "parse_seconds": seconds, "parse_peak_rss_bytes": peak, "returncode": code}
    if code != 0 or not cpg.exists():
        result["error"] = log.read_text()[-2000:]
        return result
    result["graph_bytes"] = cpg.stat().st_size
    measure_out = out / "joern-measure.json"
    command = [str(dist / "bin" / "repl-bridge"), "--script", str(HERE / "joern_measure.sc"), "--param", f"cpgPath={cpg}",
               "--param", f"specPath={spec_path}", "--param", f"outputPath={measure_out}"]
    log = out / "joern-measure.log"
    with open(log, "w") as handle:
        seconds, peak, code = measured(command, env=env, stdout=handle)
    result["measure_seconds"], result["measure_peak_rss_bytes"], result["measure_returncode"] = seconds, peak, code
    if code == 0 and measure_out.exists():
        result.update(json.loads(measure_out.read_text()))
    else:
        result["measure_error"] = log.read_text()[-2000:]
    return result


def run(args):
    corpora = json.loads((HERE / "corpora.json").read_text())["corpora"]
    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    results = {
        "machine": {"platform": platform.platform(), "machine": platform.machine(), "cpus": os.cpu_count()},
        "goern": str(args.goern), "joern_dist": None if args.no_joern else str(args.joern_dist),
        "java_options": args.java_options, "corpora": [],
    }
    cpu = subprocess.run(["sysctl", "-n", "machdep.cpu.brand_string"], capture_output=True, text=True).stdout.strip()
    memory = subprocess.run(["sysctl", "-n", "hw.memsize"], capture_output=True, text=True).stdout.strip()
    results["machine"]["cpu"], results["machine"]["memory_bytes"] = cpu, int(memory) if memory.isdigit() else None
    for corpus in corpora:
        if args.only and corpus["name"] not in args.only:
            continue
        target, files, size = stage(corpus, work)
        spec_path = work / corpus["name"] / "spec.json"
        spec_path.write_text(json.dumps({"flows": corpus["flows"]}))
        entry = {"name": corpus["name"], "language": corpus["language"], "files": files, "bytes": size, "lines": lines_of(target, corpus["language"]), "runs": []}
        for round_number in range(args.repeat):
            sys.stderr.write(f"{corpus['name']}: goern run {round_number + 1}\n")
            goern = run_goern(args, corpus, target, work, spec_path)
            runs = {"goern": goern}
            if not args.no_joern:
                sys.stderr.write(f"{corpus['name']}: joern run {round_number + 1}\n")
                runs["joern"] = run_joern(args, corpus, target, work, spec_path)
            entry["runs"].append(runs)
        results["corpora"].append(entry)
        Path(args.output).parent.mkdir(parents=True, exist_ok=True)
        Path(args.output).write_text(json.dumps(results, indent=2))
    return 0


def median(values):
    values = sorted(values)
    return values[len(values) // 2] if values else None


def mib(value):
    return "n/a" if value is None else f"{value / (1 << 20):,.0f}"


def secs(value):
    return "n/a" if value is None else f"{value:,.1f}"


def pairs_of(flow):
    return set(flow.get("pairs") or [])


def table(args):
    data = json.loads(Path(args.results).read_text())
    machine = data["machine"]
    lines = [
        "# Joern and Goern, measured on the same inputs",
        "",
        f"Generated by `evaluation/compare/compare.py` on {machine.get('cpu', machine['machine'])}, {machine['cpus']} CPUs, "
        f"{(machine.get('memory_bytes') or 0) / (1 << 30):.0f} GiB, {machine['platform']}. Joern: `{data.get('joern_dist')}` "
        f"(JVM options `{data.get('java_options')}`). Goern: `{data['goern']}`. Times are wall clock and the median of the repeated runs; "
        "memory is the peak sum of resident set sizes over the tool's process tree (Joern includes the JVM and the frontend process).",
        "",
        "Each tool parses with its data-flow layer: `goern parse --with-dataflow` and `joern-parse` (frontend plus the default overlays).",
        "",
    ]
    for corpus in data["corpora"]:
        lines += [f"## {corpus['name']} ({corpus['language']}): {corpus['files']} files, {corpus['lines']:,} lines, {corpus['bytes'] / 1e6:.1f} MB", ""]
        first = corpus["runs"][0]
        goern_runs = [run["goern"] for run in corpus["runs"] if run["goern"].get("returncode") == 0]
        joern_runs = [run["joern"] for run in corpus["runs"] if "joern" in run and run["joern"].get("returncode") == 0]
        lines += ["| Metric | Goern | Joern |", "| --- | ---: | ---: |"]
        def row(label, goern_value, joern_value):
            lines.append(f"| {label} | {goern_value} | {joern_value} |")
        row("parse + passes, seconds", secs(median([r["parse_seconds"] for r in goern_runs])), secs(median([r["parse_seconds"] for r in joern_runs])))
        row("peak memory, MiB", mib(median([r["parse_peak_rss_bytes"] for r in goern_runs])), mib(median([r["parse_peak_rss_bytes"] for r in joern_runs])))
        row("graph file, MiB", mib(median([r.get("graph_bytes") for r in goern_runs if r.get("graph_bytes")])), mib(median([r.get("graph_bytes") for r in joern_runs if r.get("graph_bytes")])))
        goern_counts = goern_runs[0].get("counts", {}) if goern_runs else {}
        joern_counts = joern_runs[0].get("counts", {}) if joern_runs else {}
        for key, label in [("files", "files"), ("methods", "methods (internal)"), ("typeDecls", "type declarations"), ("calls", "calls"),
                           ("operatorCalls", "operator calls"), ("identifiers", "identifiers"), ("locals", "locals"),
                           ("parameters", "parameters"), ("controlStructures", "control structures"), ("literals", "literals"),
                           ("unknown", "unknown constructs"), ("resolvedCalls", "resolved calls"), ("unresolvedCalls", "unresolved calls"),
                           ("reachingDefEdges", "reaching-definition edges"), ("cfgEdges", "CFG edges"), ("callEdges", "call edges"),
                           ("refEdges", "REF edges"), ("cdgEdges", "CDG edges"), ("nodes", "nodes"), ("edges", "edges")]:
            goern_value = goern_counts.get(key)
            report = goern_runs[0].get("report", {}) if goern_runs else {}
            goern_value = {"resolvedCalls": report.get("ResolvedCalls"), "unresolvedCalls": report.get("UnresolvedCalls"),
                           "reachingDefEdges": report.get("ReachingDefEdges"), "cfgEdges": report.get("CFGEdges"),
                           "callEdges": report.get("CallEdges"), "refEdges": report.get("REFEdges"), "cdgEdges": report.get("CDGEdges")}.get(key, goern_value)
            joern_value = joern_counts.get(key)
            if goern_value is None and joern_value is None:
                continue
            row(label, "n/a" if goern_value is None else f"{goern_value:,}", "n/a" if joern_value is None else f"{joern_value:,}")
        lines.append("")
        goern_flows = goern_runs[0].get("flows", []) if goern_runs else []
        joern_flows = joern_runs[0].get("flows", []) if joern_runs else []
        if goern_flows:
            lines += ["Data flows (source call names, sink call names and argument position; a pair is a source line and a sink line):", "",
                      "| Source | Sink (arg) | Goern sources/sinks | Joern sources/sinks | Goern pairs | Joern pairs | Both | Only Goern | Only Joern |",
                      "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |"]
            for index, flow in enumerate(goern_flows):
                other = joern_flows[index] if index < len(joern_flows) else {}
                a, b = pairs_of(flow), pairs_of(other)
                lines.append(f"| `{flow['source']}` | `{flow['sink']}` ({flow['argument']}) | {flow['sources']}/{flow['sinkArguments']} | "
                             f"{other.get('sources', 'n/a')}/{other.get('sinkArguments', 'n/a')} | {len(a)} | {len(b) if other else 'n/a'} | "
                             f"{len(a & b) if other else 'n/a'} | {len(a - b) if other else 'n/a'} | {len(b - a) if other else 'n/a'} |")
            lines.append("")
        for label, runs in (("Goern", goern_runs), ("Joern", joern_runs)):
            if len(runs) > 1:
                times = ", ".join(secs(r["parse_seconds"]) for r in runs)
                lines.append(f"{label} individual parse times (s): {times}.")
        failures = [(k, run[k].get("error")) for run in corpus["runs"] for k in run if run[k].get("returncode") not in (0, None)]
        for tool, error in failures:
            lines.append(f"**{tool} failed**: `{(error or '')[-300:]}`")
        lines.append("")
    sys.stdout.write("\n".join(lines))
    return 0


def differential(args):
    """Run each case of cases.json through both tools and compare the verdicts (a flow from source() to the sink)."""
    cases = json.loads((HERE / "cases.json").read_text())
    work = Path(args.work)
    result = {"goern": str(args.goern), "joern_dist": None if args.no_joern else str(args.joern_dist), "cases": []}
    import re
    keywords = {"if", "while", "for", "switch", "catch", "return", "sizeof", "static_cast", "new", "delete", "throw", "else", "do", "case"}

    def defined(code):
        found = set(re.findall(r"^[ \t]*(?:[A-Za-z_][\w:<>*& \t]*?[ \t*&])?([A-Za-z_]\w*)[ \t]*\([^;{}]*\)[ \t]*(?:const[ \t]*)?\{", code, re.M))
        found |= set(re.findall(r"\b(?:class|struct)[ \t]+([A-Za-z_]\w*)", code))
        found |= set(re.findall(r"\bdef[ \t]+([A-Za-z_]\w*)", code))
        # Go: functions, methods, types and package-level variables.
        found |= set(re.findall(r"^func[ \t]+(?:\([^)]*\)[ \t]*)?([A-Za-z_]\w*)", code, re.M))
        found |= set(re.findall(r"^(?:type|var|const)[ \t]+([A-Za-z_]\w*)", code, re.M))
        # JavaScript: function declarations and variables that hold a function.
        found |= set(re.findall(r"\bfunction[ \t*]+([A-Za-z_$]\w*)", code))
        found |= set(re.findall(r"\b(?:let|var|const)[ \t]+([A-Za-z_$]\w*)[ \t]*=[ \t]*(?:function|async|\([^)]*\)[ \t]*=>|[A-Za-z_$]\w*[ \t]*=>)", code))
        return {name for name in found if name not in keywords and name not in ("f", "main")}

    def called(code):
        return {name for name in re.findall(r"\b([A-Za-z_]\w*)[ \t]*\(", code) if name not in keywords}

    def mentioned(code, language):
        # Go programs share a package, so a method or variable of one is visible to the others by name.
        return {name for name in re.findall(r"[A-Za-z_]\w*", code) if name not in keywords} if language == "go" else called(code)

    for language in args.languages or ("c", "cpp", "python", "go", "java", "javascript"):
        group = [c for c in cases if c["language"] == language]
        # A call resolves to every definition of its name in the parse, so two programs may share a parse
        # only if neither defines a name the other calls.
        batches = []
        for case in group:
            for batch in batches:
                if all(not (defined(case["code"]) & mentioned(other["code"], language)) and not (defined(other["code"]) & mentioned(case["code"], language)) for other in batch):
                    batch.append(case)
                    break
            else:
                batches.append([case])
        pairs = {}
        timing = {"goern": {"seconds": 0.0, "peak": 0}, "joern": {"seconds": 0.0, "peak": 0}}
        for number, batch in enumerate(batches):
            out = work / f"diff-{language}-{number}"
            target = out / "src"
            if target.exists():
                shutil.rmtree(target)
            target.mkdir(parents=True)
            suffix = {"c": ".c", "cpp": ".cpp", "python": ".py", "go": ".go", "java": ".java", "javascript": ".js"}[language]
            for position, case in enumerate(batch):
                case["file"] = f"case_{number}_{position:03d}{suffix}"
                text = case["code"]
                if language == "java":
                    # A Java program is the body of a class named like its file; the class opens on the
                    # first line of the code, so the line numbers are the code's own ($C is the class name).
                    name = f"Case_{number}_{position:03d}"
                    case["file"] = name + suffix
                    text = "class " + name + " { " + text.replace("$C", name) + "\n}\n"
                (target / case["file"]).write_text(text)
            spec_path = out / "spec.json"
            spec_path.write_text(json.dumps({"flows": [{"source": "source", "sink": "sink", "argument": 1}]}))
            corpus = {"name": f"diff-{language}-{number}", "language": language}
            tools = {"goern": run_goern(args, corpus, target, work, spec_path)}
            if not args.no_joern:
                tools["joern"] = run_joern(args, corpus, target, work, spec_path)
            for name, run in tools.items():
                pairs.setdefault(name, set()).update((run.get("flows") or [{}])[0].get("pairs") or [])
                timing[name]["seconds"] += run.get("parse_seconds", 0) + run.get("measure_seconds", 0)
                timing[name]["peak"] = max(timing[name]["peak"], run.get("parse_peak_rss_bytes", 0))
        for case in group:
            row = {"id": case["id"], "language": language, "code": case["code"], "expected": case["want"]}
            for name, found in pairs.items():
                row[name] = any(p.startswith(case["file"] + ":") and p.endswith(f"{case['file']}:{case['sinkLine']}") for p in found)
            result["cases"].append(row)
        result[f"{language}_batches"] = len(batches)
    Path(args.output).parent.mkdir(parents=True, exist_ok=True)
    Path(args.output).write_text(json.dumps(result, indent=2))
    return 0


def differential_table(args):
    data = json.loads(Path(args.results).read_text())
    cases = data["cases"]
    both = "joern" in cases[0]
    lines = ["# Joern and Goern on the same small programs", "",
             f"Generated by `evaluation/compare/compare.py differential`. Each of the {len(cases)} programs has one `source()` call and one `sink(x)` call; the verdict is whether the tool reports a data flow between them. "
             "The programs are the data-flow tables of Goern's own tests (`passes/cases_test.go`, exported to `evaluation/compare/cases.json`); the `Expected` column is what the Goern test asserts.", ""]
    def count(predicate):
        return sum(1 for case in cases if predicate(case))
    lines += ["| | Programs |", "| --- | ---: |",
              f"| Goern verdict equals the expectation | {count(lambda c: c['goern'] == c['expected'])} of {len(cases)} |"]
    if both:
        lines += [f"| Joern verdict equals the expectation | {count(lambda c: c['joern'] == c['expected'])} of {len(cases)} |",
                  f"| Goern and Joern agree | {count(lambda c: c['goern'] == c['joern'])} of {len(cases)} |"]
    lines += ["", "| Program | Expected | Goern | Joern | |", "| --- | :-: | :-: | :-: | --- |"]
    mark = lambda value: "flow" if value else "none"
    for case in cases:
        status = ""
        if both and case["goern"] != case["joern"]:
            status = "**differ**"
        lines.append(f"| `{case['id']}` | {mark(case['expected'])} | {mark(case['goern'])} | {mark(case.get('joern')) if both else 'n/a'} | {status} |")
    differing = [c for c in cases if both and c["goern"] != c["joern"]]
    if differing:
        lines += ["", "## Programs on which the tools differ", ""]
        for case in differing:
            lines += [f"### `{case['id']}` (Goern: {mark(case['goern'])}, Joern: {mark(case['joern'])})", "", "```" + {"c": "c", "cpp": "cpp", "python": "python", "go": "go", "java": "java", "javascript": "javascript"}[case["language"]], case["code"].rstrip(), "```", ""]
    sys.stdout.write("\n".join(lines) + "\n")
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    runner = commands.add_parser("run")
    runner.add_argument("--goern", default=str(ROOT / "bin" / "goern"))
    runner.add_argument("--joern-dist", default="/private/tmp/goern-joern-v4.0.690/joern-cli")
    runner.add_argument("--java-options", default="-Xmx8g -XX:ActiveProcessorCount=4")
    runner.add_argument("--work", default="/private/tmp/goern-compare")
    runner.add_argument("--output", required=True)
    runner.add_argument("--only", nargs="*")
    runner.add_argument("--no-joern", action="store_true")
    runner.add_argument("--repeat", type=int, default=1)
    tabler = commands.add_parser("table")
    tabler.add_argument("results")
    differ = commands.add_parser("differential")
    differ.add_argument("--goern", default=str(ROOT / "bin" / "goern"))
    differ.add_argument("--joern-dist", default="/private/tmp/goern-joern-v4.0.690/joern-cli")
    differ.add_argument("--java-options", default="-Xmx4g -XX:ActiveProcessorCount=4")
    differ.add_argument("--work", default="/private/tmp/goern-compare")
    differ.add_argument("--output", required=True)
    differ.add_argument("--no-joern", action="store_true")
    differ.add_argument("--languages", nargs="*", help="only these languages (c, cpp, python, go, java, javascript)")
    dtable = commands.add_parser("differential-table")
    dtable.add_argument("results")
    args = parser.parse_args()
    return {"run": run, "table": table, "differential": differential, "differential-table": differential_table}[args.command](args)


if __name__ == "__main__":
    sys.exit(main())

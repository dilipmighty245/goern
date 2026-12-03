#!/usr/bin/env python3
"""Run the transcribed Joern data-flow tests (passes/testdata/joern-tests-full.json) through the real Joern binary
and merge the verdicts with Goern's (the file written by `go test ./passes -run TestGoernAgainstJoernsOwnTestsFull`
when GOERN_JOERN_TESTS_OUT is set).

    GOERN_JOERN_TESTS_OUT=/tmp/goern-jt.json go test ./passes -run TestGoernAgainstJoernsOwnTestsFull
    python3 evaluation/compare/run_joern_tests.py --goern-results /tmp/goern-jt.json \
        --output evaluation/compare/results/joern-tests-2026-11-25.json

Each program is parsed with joern-parse (the same PATH shim and JVM options as compare.py) and every check's source and
sink expression is evaluated in a Joern script as Scala, verbatim, with the test's own flowToResultPairs; so the number of
flows and the (statement, line) lists are Joern's, not a reimplementation. The script is run by repl-bridge as in
joern_measure.sc. A test with custom semantics has its REACHING_DEF edges removed and recomputed by OssDataFlow with the test's own
`semantics` expression (the fixture's semantics: a class-level fixture argument or `.withSemantics`).
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
LANGUAGE = {"c": "NEWC", "python": "PYTHONSRC"}


def environment(args):
    env = dict(os.environ)
    env["JAVA_TOOL_OPTIONS"] = args.java_options
    shim = Path(args.work) / "shim"
    shim.mkdir(parents=True, exist_ok=True)
    (shim / "greadlink").write_text('#!/bin/sh\nexec readlink "$@"\n')
    (shim / "greadlink").chmod(0o755)
    env["PATH"] = f"{shim}{os.pathsep}{env['PATH']}"
    return env


def scala_string(value):
    return json.dumps(value)  # JSON string escapes are valid Scala escapes for the characters used here


def prepare(args, entry, number, env):
    out = Path(args.work) / f"t{number:03d}"
    src = out / "src"
    cpg = out / "joern.cpg"
    if not args.reuse:
        if out.exists():
            shutil.rmtree(out)
        src.mkdir(parents=True)
        for file in entry["files"]:
            path = src / file["name"]
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(file["code"])
        command = [str(Path(args.joern_dist) / "bin" / "joern-parse"), str(src), "--language", LANGUAGE[entry["language"]], "--output", str(cpg)]
        done = subprocess.run(command, env=env, capture_output=True, text=True)
        (out / "parse.log").write_text(done.stdout + done.stderr)
    return cpg


HEADER = '''import io.joern.dataflowengineoss.language.*
import io.joern.dataflowengineoss.queryengine.{EngineConfig, EngineContext}
import io.joern.dataflowengineoss.DefaultSemantics
import io.joern.dataflowengineoss.semanticsloader.*
import io.joern.dataflowengineoss.semanticsloader.FlowPath.*
import io.joern.dataflowengineoss.layers.dataflows.{OssDataFlow, OssDataFlowOptions}
import io.joern.joerncli.CpgBasedTool
import io.joern.x2cpg.X2Cpg
import io.shiftleft.codepropertygraph.generated.Operators
import io.shiftleft.codepropertygraph.generated.nodes.*
import io.shiftleft.semanticcpg.language.*
import io.shiftleft.semanticcpg.layers.LayerCreatorContext
import java.nio.file.{Files, Paths}

@main def run(outputPath: String) = {
  implicit val resolver: ICallResolver = NoResolve
  def pairsOf(path: Path): ujson.Value =
    ujson.Arr.from(path.resultPairs().collect { case (first: String, second) => ujson.Arr(first, second.getOrElse(-1)) })
  def flowsOf(flows: List[Path]): ujson.Value =
    ujson.Obj("n" -> flows.size, "pairs" -> ujson.Arr.from(flows.map(pairsOf)))
  def guard(body: => ujson.Value): ujson.Value =
    try body catch { case e: Throwable => ujson.Obj("error" -> (e.getClass.getSimpleName + ": " + String.valueOf(e.getMessage).take(300))) }
  val results = ujson.Arr()
'''


def check_code(check):
    kind = check["kind"]
    if kind == "size":
        return f'ujson.Obj("size" -> ({check["query"]}).size)'
    sink, source = check["sink"], check["source"]
    if kind == "reachableBy":
        return f'ujson.Obj("n" -> ({sink}).reachableBy({source}).size)'
    return f'flowsOf(({sink}).reachableByFlows({source}).l)'


def script(args, entries, cpgs):
    lines = [HEADER]
    for number, entry in cpgs:
        lines.append("  {")
        lines.append(f"    val cpg = CpgBasedTool.loadFromFile({scala_string(str(Path(args.work) / f't{number:03d}' / 'joern.cpg'))})")
        if entry.get("semantics"):
            # the default overlays (and the language's post-processing) ran in joern-parse with the default semantics:
            # drop their reaching-definition edges and compute them again with the test's semantics, as the fixture does
            lines.append("    new io.shiftleft.passes.CpgPass(cpg) { override def run(d: DiffGraphBuilder): Unit = cpg.graph.allNodes.foreach(n => n.outE(\"REACHING_DEF\").foreach(e => d.removeEdge(e))) }.createAndApply()")
            lines.append(f"    val testSemantics = {entry['semantics']}")
            lines.append("    new OssDataFlow(new OssDataFlowOptions(semantics = testSemantics)).create(new LayerCreatorContext(cpg))")
            lines.append("    implicit val context: EngineContext = EngineContext(semantics = testSemantics)")
        else:
            lines.append("    implicit val context: EngineContext = EngineContext()")
        lines.append("    val checks = ujson.Arr(")
        lines.append(",\n".join(f"      guard {{ {check_code(check)} }}" for check in entry["checks"]))
        lines.append("    )")
        lines.append(f"    results.value += ujson.Obj(\"id\" -> {scala_string(entry['id'])}, \"checks\" -> checks)")
        lines.append("    cpg.close()")
        lines.append("  }")
    lines.append('  Files.writeString(Paths.get(outputPath), ujson.write(results, indent = 1))')
    lines.append("}")
    return "\n".join(lines) + "\n"


def judge(check, observed):
    """Joern's own verdict on its test's assertion: did the real binary satisfy it?"""
    if observed is None or "error" in observed:
        return "error"
    kind = check["kind"]
    if kind == "size":
        return "pass" if observed["size"] == check["n"] else "fail"
    if kind == "reachableBy":
        return "pass" if observed["n"] == check["n"] else "fail"
    if kind == "nonempty":
        return "pass" if observed["n"] > 0 else "fail"
    if kind == "count":
        if check.get("distinct"):
            return "pass" if len({json.dumps(p) for p in observed["pairs"]}) == check["n"] else "fail"
        return "pass" if observed["n"] == check["n"] else "fail"
    wanted = {json.dumps(flow) for flow in check["flows"]}
    found = {json.dumps(flow) for flow in observed["pairs"]}
    if kind == "set":
        return "pass" if wanted == found else "fail"
    if kind == "list":
        return "pass" if [json.dumps(f) for f in check["flows"]] == [json.dumps(f) for f in observed["pairs"]] else "fail"
    return "error"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--tests", default=str(ROOT / "passes/testdata/joern-tests-full.json"))
    parser.add_argument("--joern-dist", default="/private/tmp/goern-joern-v4.0.690/joern-cli")
    parser.add_argument("--java-options", default="-Xmx4g -XX:ActiveProcessorCount=4")
    parser.add_argument("--work", default="/private/tmp/goern-joern-tests")
    parser.add_argument("--goern-results", required=True)
    parser.add_argument("--output", required=True)
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--batch", type=int, default=25)
    parser.add_argument("--reuse", action="store_true", help="reuse the CPGs of an earlier run")
    parser.add_argument("--only", action="append", help="only entries whose id contains this text")
    args = parser.parse_args()
    entries = [e for e in json.loads(Path(args.tests).read_text()) if e["checks"]]
    if args.only:
        entries = [e for e in entries if any(text in e["id"] for text in args.only)]
    numbered = list(enumerate(entries))
    Path(args.work).mkdir(parents=True, exist_ok=True)
    env = environment(args)
    with ThreadPoolExecutor(args.jobs) as pool:
        cpgs = list(pool.map(lambda item: prepare(args, item[1], item[0], env), numbered))
    usable = [(n, e) for (n, e), cpg in zip(numbered, cpgs) if cpg.exists()]
    skipped = [e["id"] for (n, e), cpg in zip(numbered, cpgs) if not cpg.exists()]
    observed = {}
    batches = [usable[i:i + args.batch] for i in range(0, len(usable), args.batch)]

    def run_batch(item):
        index, batch = item
        sc = Path(args.work) / f"batch{index:02d}.sc"
        out = Path(args.work) / f"batch{index:02d}.json"
        if out.exists():
            out.unlink()
        sc.write_text(script(args, entries, batch))
        command = [str(Path(args.joern_dist) / "bin" / "repl-bridge"), "--script", str(sc), "--param", f"outputPath={out}"]
        done = subprocess.run(command, env=env, capture_output=True, text=True)
        (Path(args.work) / f"batch{index:02d}.log").write_text(done.stdout + done.stderr)
        if out.exists():
            return {item["id"]: item["checks"] for item in json.loads(out.read_text())}
        sys.stderr.write(f"batch {index} failed; see {Path(args.work) / f'batch{index:02d}.log'}\n")
        return {}

    with ThreadPoolExecutor(max(1, args.jobs // 2)) as pool:
        for part in pool.map(run_batch, list(enumerate(batches))):
            observed.update(part)
    goern = {}
    for record in json.loads(Path(args.goern_results).read_text()):
        goern[(record["id"], record["check"])] = record
    rows = []
    for entry in json.loads(Path(args.tests).read_text()):
        if not entry["checks"]:
            rows.append({"id": entry["id"], "language": entry["language"], "status": entry["status"], "untranscribed": entry.get("untranscribed"), "note": entry.get("note")})
            continue
        for index, check in enumerate(entry["checks"]):
            seen = (observed.get(entry["id"]) or [None] * len(entry["checks"]))[index] if entry["id"] in observed else None
            record = goern.get((entry["id"], index), {})
            rows.append({
                "id": entry["id"], "check": index, "language": entry["language"], "kind": check["kind"],
                "joern_test_expects": {k: v for k, v in check.items() if k in ("n", "flows", "distinct")},
                "joern_binary": seen if seen is None or "error" in seen else {k: (v if k != "pairs" else v) for k, v in seen.items()},
                "joern_binary_verdict": judge(check, seen),
                "goern_level": record.get("level"), "goern_observed": record.get("goern"), "goern_detail": record.get("detail"),
            })
    Path(args.output).parent.mkdir(parents=True, exist_ok=True)
    Path(args.output).write_text(json.dumps({"joern_dist": args.joern_dist, "joern_unparsed": skipped, "rows": rows}, indent=1, ensure_ascii=False) + "\n")
    checked = [r for r in rows if "check" in r]
    print("checks", len(checked), "joern pass", sum(r["joern_binary_verdict"] == "pass" for r in checked),
          "fail", sum(r["joern_binary_verdict"] == "fail" for r in checked), "error", sum(r["joern_binary_verdict"] == "error" for r in checked))
    return 0


if __name__ == "__main__":
    sys.exit(main())

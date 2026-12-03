#!/usr/bin/env python3
"""Compare the type structure Goern and Joern build for the same sources.

    python3 evaluation/compare/compare_types.py run --goern bin/goern \
        --joern-dist /private/tmp/goern-joern-v4.0.690/joern-cli --work /private/tmp/goern-compare-types \
        --output evaluation/compare/results/types-<date>.json [--only c cpp ...] [--corpus NAME=LANGUAGE=DIR ...]
    python3 evaluation/compare/compare_types.py table evaluation/compare/results/types-<date>.json

The cases of types_cases.json are written one file per case into one project per language, so each language needs a
single Joern run; every comparison is keyed by the case's file name. Per case it compares the internal TYPE_DECLs
(full name and alias target), the ALIAS_OF edges and the INHERITS_FROM edges; over the whole project it compares the
external TYPE_DECL names and the edge counts of ALIAS_OF, INHERITS_FROM, EVAL_TYPE, DOMINATE, POST_DOMINATE and
TYPE -> TYPE_DECL REF edges. `--corpus` adds a directory of real code, compared project-wide only.

Goern's dump is evaluation/compare/types (Go), Joern's is joern_types.sc.
"""
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path

import compare

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
JAVA17 = "/opt/homebrew/Cellar/openjdk@17/17.0.18/libexec/openjdk.jdk/Contents/Home"
# Joern adds a TYPE_DECL per file namespace and per method scope; Goern does not model them as types.
# Joern gives a TYPE_DECL whose full name is already taken the suffix <duplicate>N; Goern keeps the name. Cases share
# names on purpose, so the suffix is removed before comparing (and the difference is a documented deviation).
DUPLICATE = re.compile(r"<duplicate>\d+")
STRUCTURAL = re.compile(r"^<.*>$|:<global>$|<global>|<clinit>")


def write_project(work, language, cases):
    src = work / language / "src"
    if src.exists():
        shutil.rmtree(src)
    src.mkdir(parents=True)
    for case in cases:
        (src / case["file"]).write_text(case["code"])
    return src


def joern_env(args):
    env = dict(os.environ)
    env["JAVA_HOME"] = args.java_home
    env["PATH"] = f"{args.java_home}/bin{os.pathsep}{env['PATH']}"
    env["JAVA_TOOL_OPTIONS"] = args.java_options
    if shutil.which("greadlink") is None:
        shim = Path(args.work) / "shim"
        shim.mkdir(parents=True, exist_ok=True)
        (shim / "greadlink").write_text('#!/bin/sh\nexec readlink "$@"\n')
        (shim / "greadlink").chmod(0o755)
        env["PATH"] = f"{shim}{os.pathsep}{env['PATH']}"
    return env


def run_goern(args, dumper, language, src, out):
    graph = out / "goern.cpg"
    command = [str(args.goern), "parse", str(src), "--language", compare.GOERN_LANGUAGE[language], "--with-dataflow",
               "--workers", "4", "-o", str(graph)]
    with open(out / "goern-parse.json", "w") as handle:
        result = subprocess.run(command, stdout=handle, stderr=subprocess.STDOUT, check=False)
    if result.returncode != 0:
        return {"error": (out / "goern-parse.json").read_text()[-2000:]}
    dump = out / "goern-types.json"
    result = subprocess.run([str(dumper), "-graph", str(graph), "-output", str(dump)], capture_output=True, text=True, check=False)
    if result.returncode != 0:
        return {"error": result.stderr[-2000:]}
    return json.loads(dump.read_text())


def run_joern(args, language, src, out):
    env = joern_env(args)
    dist = Path(args.joern_dist)
    cpg = out / "joern.cpg"
    if cpg.exists():
        cpg.unlink()
    command = [str(dist / "bin" / "joern-parse"), str(src), "--language", compare.JOERN_LANGUAGE[language], "--output", str(cpg)]
    with open(out / "joern-parse.log", "w") as handle:
        result = subprocess.run(command, env=env, stdout=handle, stderr=subprocess.STDOUT, check=False)
    if result.returncode != 0 or not cpg.exists():
        return {"error": (out / "joern-parse.log").read_text()[-2000:]}
    dump = out / "joern-types.json"
    command = [str(dist / "bin" / "repl-bridge"), "--script", str(HERE / "joern_types.sc"), "--param", f"cpgPath={cpg}",
               "--param", f"outputPath={dump}"]
    with open(out / "joern-types.log", "w") as handle:
        result = subprocess.run(command, env=env, stdout=handle, stderr=subprocess.STDOUT, check=False)
    if result.returncode != 0 or not dump.exists():
        return {"error": (out / "joern-types.log").read_text()[-2000:]}
    return json.loads(dump.read_text())


def plain(name):
    return DUPLICATE.sub("", name)


def base(path):
    return Path(path).name


def structural(full_name):
    return bool(STRUCTURAL.search(full_name))


def by_file(dump):
    """Internal TYPE_DECLs and edges grouped by the base name of their file, plus the external names."""
    decls, edges, external = {}, {"ALIAS_OF": {}, "INHERITS_FROM": {}}, set()
    for entry in (dump.get("typeDecls") or []):
        entry = {**entry, "fullName": plain(entry["fullName"]), "alias": plain(entry["alias"])}
        if entry["external"]:
            external.add(entry["fullName"])
        elif not structural(entry["fullName"]):
            decls.setdefault(base(entry["file"]), []).append(f"{entry['fullName']} = {entry['alias']}" if entry["alias"] else entry["fullName"])
    for kind, items in (dump.get("edges") or {}).items():
        for item in items or []:
            file, _, rest = item.partition("|")
            rest = plain(rest)
            if not structural(rest.split(">")[0]):
                edges[kind].setdefault(base(file), []).append(rest)
    for group in [decls, *edges.values()]:
        for key in group:
            group[key].sort()
    return decls, edges, external


def compare_dumps(goern, joern, files):
    g_decls, g_edges, g_ext = by_file(goern)
    j_decls, j_edges, j_ext = by_file(joern)
    cases = {}
    if not files:
        files = sorted(set(g_decls) | set(j_decls) | set(g_edges["ALIAS_OF"]) | set(j_edges["ALIAS_OF"]) | set(g_edges["INHERITS_FROM"]) | set(j_edges["INHERITS_FROM"]))
    for file in files:
        entry = {}
        for category, left, right in [("typeDecls", g_decls.get(file, []), j_decls.get(file, [])),
                                      ("ALIAS_OF", g_edges["ALIAS_OF"].get(file, []), j_edges["ALIAS_OF"].get(file, [])),
                                      ("INHERITS_FROM", g_edges["INHERITS_FROM"].get(file, []), j_edges["INHERITS_FROM"].get(file, []))]:
            only_goern = [x for x in left if x not in right] if left != right else []
            only_joern = [x for x in right if x not in left] if left != right else []
            entry[category] = {"agree": left == right, "goern": left, "joern": right, "goernOnly": only_goern, "joernOnly": only_joern}
        cases[file] = entry
    return {
        "cases": cases,
        "externals": {"agree": g_ext == j_ext, "goernOnly": sorted(g_ext - j_ext), "joernOnly": sorted(j_ext - g_ext)},
        "counts": {"goern": goern.get("counts", {}), "joern": joern.get("counts", {})},
        "evalTypeBySource": {"goern": goern.get("evalTypeBySource", {}), "joern": joern.get("evalTypeBySource", {})},
        "typeNodes": {"goern": len(goern.get("types") or []), "joern": len(joern.get("types") or [])},
    }


def run(args):
    spec = json.loads((HERE / "types_cases.json").read_text())["cases"]
    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    dumper = work / "goern-types"
    subprocess.run(["go", "build", "-o", str(dumper), "./evaluation/compare/types"], cwd=ROOT, check=True)
    projects = []
    languages = args.only or sorted({case["language"] for case in spec})
    for language in languages:
        cases = [case for case in spec if case["language"] == language]
        if cases:
            projects.append((language, language, write_project(work, language, cases), [case["file"] for case in cases]))
    for item in args.corpus or []:
        name, language, directory = item.split("=", 2)
        projects.append((name, language, Path(directory), []))
    result = {"goern": str(args.goern), "joernDist": None if args.no_joern else str(args.joern_dist), "projects": {}}
    for name, language, src, files in projects:
        out = work / name
        out.mkdir(parents=True, exist_ok=True)
        sys.stderr.write(f"{name}: goern\n")
        goern = run_goern(args, dumper, language, src, out)
        project = {"language": language, "goernError": goern.get("error")}
        if not args.no_joern:
            sys.stderr.write(f"{name}: joern\n")
            joern = run_joern(args, language, src, out)
            project["joernError"] = joern.get("error")
            if "error" not in goern and "error" not in joern:
                project.update(compare_dumps(goern, joern, files))
        result["projects"][name] = project
    Path(args.output).parent.mkdir(parents=True, exist_ok=True)
    Path(args.output).write_text(json.dumps(result, indent=1, sort_keys=True))
    print(table(result))


def table(result):
    lines = ["| project | cases | TYPE_DECLs agree | ALIAS_OF agree | INHERITS_FROM agree | externals agree |", "| --- | --- | --- | --- | --- | --- |"]
    details = []
    for name, project in sorted(result["projects"].items()):
        if project.get("goernError") or project.get("joernError"):
            lines.append(f"| {name} | error | | | | |")
            details.append(f"\n### {name}: error\n```\n{project.get('goernError') or ''}{project.get('joernError') or ''}\n```")
            continue
        if "cases" not in project:
            lines.append(f"| {name} | not compared | | | | |")
            continue
        cases = project["cases"]
        total = len(cases)
        counts = {category: sum(1 for entry in cases.values() if entry[category]["agree"]) for category in ("typeDecls", "ALIAS_OF", "INHERITS_FROM")}
        externals = "yes" if project["externals"]["agree"] else "no"
        lines.append(f"| {name} | {total} | {counts['typeDecls']}/{total} | {counts['ALIAS_OF']}/{total} | {counts['INHERITS_FROM']}/{total} | {externals} |")
        for file, entry in sorted(cases.items()):
            for category, value in entry.items():
                if not value["agree"]:
                    details.append(f"- `{file}` {category}: goern only {value['goernOnly']}, joern only {value['joernOnly']}")
        details.append(f"- **{name}** edge counts goern {project['counts']['goern']}, joern {project['counts']['joern']}; "
                       f"TYPE nodes {project['typeNodes']}; externals goern only {project['externals']['goernOnly'][:12]}, joern only {project['externals']['joernOnly'][:12]}")
    return "\n".join(lines + [""] + details)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    runner = sub.add_parser("run")
    runner.add_argument("--goern", default=str(ROOT / "bin" / "goern"))
    runner.add_argument("--joern-dist", default="/private/tmp/goern-joern-v4.0.690/joern-cli")
    runner.add_argument("--java-home", default=JAVA17)
    runner.add_argument("--java-options", default="-Xmx4g -XX:ActiveProcessorCount=4")
    runner.add_argument("--work", default="/private/tmp/goern-compare-types")
    runner.add_argument("--output", required=True)
    runner.add_argument("--only", nargs="*")
    runner.add_argument("--corpus", nargs="*", help="NAME=LANGUAGE=DIRECTORY")
    runner.add_argument("--no-joern", action="store_true")
    show = sub.add_parser("table")
    show.add_argument("input")
    args = parser.parse_args()
    if args.command == "run":
        run(args)
    else:
        print(table(json.loads(Path(args.input).read_text())))


if __name__ == "__main__":
    main()

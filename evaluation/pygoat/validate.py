#!/usr/bin/env python3
"""Check that source/sink selectors still match the pinned analysis input."""

import argparse
import ast
import json
from pathlib import Path
import re


def validate(root: Path, cases: list[dict], scope: str) -> list[dict]:
    results = []
    for case in cases:
        if scope == "application" and case["scope"] != "application":
            continue
        source_path = root / case["file"]
        source_text = source_path.read_text(encoding="utf-8")
        source_tree = ast.parse(source_text)
        if case.get("sourceKind") == "parameter":
            sources = [
                argument
                for node in ast.walk(source_tree)
                if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef))
                and node.name == case["sourceMethod"]
                for argument in [*node.args.posonlyargs, *node.args.args, *node.args.kwonlyargs]
                if argument.arg == case["sourceName"]
            ]
        else:
            sources = [
                node
                for node in ast.walk(source_tree)
                if isinstance(node, (ast.Call, ast.Attribute, ast.Subscript))
                and node.lineno == case["sourceLine"]
                and re.fullmatch(case["sourceRegex"], ast.get_source_segment(source_text, node) or "")
            ]
        sink_path = root / case.get("sinkFile", case["file"])
        sink_tree = ast.parse(sink_path.read_text(encoding="utf-8"))
        sinks = [
            node
            for node in ast.walk(sink_tree)
            if isinstance(node, ast.Call)
            and node.lineno == case["sinkLine"]
            and (
                (isinstance(node.func, ast.Name) and node.func.id == case["sinkName"])
                or (isinstance(node.func, ast.Attribute) and node.func.attr == case["sinkName"])
            )
        ]
        if not sources or (not sinks and case["expectation"] != "negative"):
            raise ValueError(f"Stale selector for {case['id']}: sources={len(sources)}, sinks={len(sinks)}")
        results.append({"id": case["id"], "ast_sources": len(sources), "ast_sink_calls": len(sinks)})
    return results


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--snapshot", type=Path, required=True)
    parser.add_argument("--cases", type=Path, default=Path(__file__).with_name("cases.json"))
    parser.add_argument("--scope", choices=["application", "with-dependencies"], default="application")
    arguments = parser.parse_args()
    result = validate(arguments.snapshot, json.loads(arguments.cases.read_text()), arguments.scope)
    print(json.dumps({"validated_cases": len(result), "scope": arguments.scope}))


if __name__ == "__main__":
    main()

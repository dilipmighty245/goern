#!/usr/bin/env python3
"""Exercise persisted call paths and flow correlation using original synthetic code."""

import argparse
import json
from pathlib import Path
import subprocess
import tempfile


FIXTURES = {
    "go": ("go", """package sample
func consume(value string) {}
func helper(value string) { consume(value) }
func entry(input string) { helper(input) }
func constant(input string) { consume("fixed") }
func overwritten(input string) { input = "fixed"; consume(input) }
"""),
    "python": ("py", """def consume(value):
    pass
def helper(value):
    consume(value)
def entry(input):
    helper(input)
def constant(input):
    consume("fixed")
def overwritten(input):
    input = "fixed"
    consume(input)
"""),
    "c": ("c", """void consume(const char *value) {}
void helper(const char *value) { consume(value); }
void entry(const char *input) { helper(input); }
void constant(const char *input) { consume("fixed"); }
void overwritten(const char *input) { input = "fixed"; consume(input); }
"""),
    "cpp": ("cpp", """void consume(const char *value) {}
void helper(const char *value) { consume(value); }
void entry(const char *input) { helper(input); }
void constant(const char *input) { consume("fixed"); }
void overwritten(const char *input) { input = "fixed"; consume(input); }
"""),
    "java": ("java", """package sample;
class Sample {
    static void consume(String value) {}
    static void helper(String value) { consume(value); }
    static void entry(String input) { helper(input); }
    static void constant(String input) { consume("fixed"); }
    static void overwritten(String input) { input = "fixed"; consume(input); }
}
"""),
    "javascript": ("js", """function consume(value) {}
function helper(value) { consume(value); }
function entry(input) { helper(input); }
function constant(input) { consume("fixed"); }
function overwritten(input) { input = "fixed"; consume(input); }
"""),
    "typescript": ("ts", """function consume(value: string): void {}
function helper(value: string): void { consume(value); }
function entry(input: string): void { helper(input); }
function constant(input: string): void { consume("fixed"); }
function overwritten(input: string): void { input = "fixed"; consume(input); }
"""),
}


def invoke(binary, *arguments, expected=0):
    result = subprocess.run(
        [str(binary), *map(str, arguments)],
        capture_output=True, text=True, timeout=30, check=False,
    )
    if result.returncode != expected:
        raise AssertionError(
            f"{arguments[0]} exited {result.returncode}, expected {expected}: {result.stderr}"
        )
    return result.stdout


def records(output):
    return [json.loads(line) for line in output.splitlines() if line.strip()]


def check_language(binary, directory, language):
    extension, source = FIXTURES[language]
    root = directory / language
    root.mkdir()
    (root / f"sample.{extension}").write_text(source, encoding="utf-8")
    graph = root / "sample.cpg"
    parsed = records(invoke(binary, "parse", root, "--language", language,
                            "--with-dataflow", "--workers", "1", "-o", graph))[0]
    assert parsed["overlay"].get("syntax_errors", 0) == 0, language
    assert records(invoke(binary, "info", graph)), language

    query = ["query", "callpaths", graph, "--entry-full-name-regex",
             ".*(entry|constant|overwritten).*", "--sink-full-name-regex", ".*consume.*"]
    plain = records(invoke(binary, *query))
    assert len(plain) == 4 and plain[-1]["paths"] == 3, (language, plain)
    assert not plain[-1]["truncated"], (language, plain[-1])
    assert all("flow" not in row for row in plain), language

    flow_query = [*query, "--with-flows", "--flow-source-name", "input"]
    output = invoke(binary, *flow_query)
    assert invoke(binary, *flow_query) == output, f"{language}: nondeterministic output"
    correlated = records(output)
    summary = correlated[-1]
    assert summary["flow"]["paths_with_flows"] == 1, (language, summary)
    assert summary["flow"]["no_flow_found_paths"] == 2, (language, summary)
    assert not summary["flow"]["truncated"], (language, summary)
    first = correlated[0]
    assert "entry" in first["entry_point"]["full_name"], (language, first)
    assert len(first["steps"]) == 2, (language, first)
    assert first["flow"]["status"] == "flow_found", (language, first)
    assert first["flow"]["route_verified"] is False, (language, first)
    assert first["flow"]["witnesses"][0]["argument_index"] == 1, (language, first)

    text = invoke(binary, *flow_query, "--format", "text")
    assert "CANDIDATE" in text and "Flow: flow_found" in text, language
    assert "no_flow_found" in text and "argument 1" in text, language
    for flag, value, reason in [("--flow-max-states", "1", "states"),
                                ("--flow-timeout", "1ns", "deadline")]:
        limited = records(invoke(binary, *flow_query, flag, value))
        assert limited[-1]["flow"]["truncated"], (language, limited[-1])
        assert reason in limited[-1]["flow"]["reasons"], (language, limited[-1])
        assert all(row["flow"]["status"] != "no_flow_found" for row in limited[:-1]), language

    missing = records(invoke(binary, *flow_query, "--flow-sink-argument", "99"))
    assert missing[-1]["flow"]["no_selected_argument_paths"] == 3, (language, missing)
    invoke(binary, *query, "--flow-max-states", "1", expected=2)
    return {"language": language, "status": "passed", "candidate_paths": 3,
            "paths_with_flows": 1, "constant_or_overwritten_paths": 2}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--goern", type=Path, default=Path("bin/goern"))
    parser.add_argument("--output", type=Path)
    parser.add_argument("--languages", nargs="+", choices=FIXTURES, default=list(FIXTURES))
    arguments = parser.parse_args()
    binary = arguments.goern.resolve()
    if not binary.is_file():
        parser.error("build the Goern binary before running this driver")
    with tempfile.TemporaryDirectory(prefix="goern-symbol-e2e-") as temporary:
        results = [check_language(binary, Path(temporary), language)
                   for language in arguments.languages]
    report = {"fixture_kind": "original synthetic programs", "results": results}
    rendered = json.dumps(report, indent=2) + "\n"
    if arguments.output:
        arguments.output.write_text(rendered, encoding="utf-8")
    print(rendered, end="")


if __name__ == "__main__":
    main()

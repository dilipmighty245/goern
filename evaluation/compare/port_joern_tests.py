#!/usr/bin/env python3
"""Transcribe Joern's own data-flow tests (c2cpg and pysrc2cpg) into passes/testdata/joern-tests-full.json.

    python3 evaluation/compare/port_joern_tests.py [--joern /path/to/joern] [--output passes/testdata/joern-tests-full.json]

Each ScalaTest `"title" in { ... }` block becomes one entry: the program(s) (`code(...)` and `.moreCode(...)`,
with Joern's `stripMargin` applied, so line numbers are the ones Joern's test expects), the Scala query expressions
verbatim (`source`, `sink`, ...), and the assertions that could be transcribed:

    count    sink.reachableByFlows(source)<tail> shouldBe N           (tail says whether the flows are de-duplicated by elements)
    reachableBy  sink.reachableBy(source).size shouldBe N
    set      ....map(flowToResultPairs).toSetMutable shouldBe Set(List((code, line), ...), ...)
    list     ....map(flowToResultPairs).l shouldBe List(List(...))     (ordered)
    empty    ... shouldBe empty / List() / size 0 / `should not be 0` (nonEmpty)
    size     <selection>.size shouldBe N                              (a query result that is not a flow)

Whatever the script cannot transcribe is kept in `untranscribed` (the Scala statements) and `note`, and the entry is
marked `status: "unsupported"` when no assertion at all could be read, or `partial` when some were.
The tests are Joern's expectations; they are not changed to suit Goern.
"""
import argparse
import json
import re
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent

C_DIR = "joern-cli/frontends/c2cpg/src/test/scala/io/joern/c2cpg/dataflow"
PY_DIR = "joern-cli/frontends/pysrc2cpg/src/test/scala/io/joern/pysrc2cpg/dataflow"


def mask(text):
    """Return (masked, strings): masked has every string literal's content replaced by 'x' (same length)."""
    out = list(text)
    spans = []
    i, n = 0, len(text)
    while i < n:
        if text.startswith('"""', i):
            j = text.find('"""', i + 3)
            while j != -1 and text.startswith('"', j + 3):  # """" at the end of a string
                j += 1
            j = n if j == -1 else j + 3
            spans.append((i, j, True))
            i = j
        elif text[i] == '"':
            j = i + 1
            while j < n and text[j] != '"':
                j += 2 if text[j] == "\\" else 1
            spans.append((i, j + 1, False))
            i = j + 1
        elif text.startswith("//", i):
            j = text.find("\n", i)
            j = n if j == -1 else j
            for k in range(i, j):
                out[k] = " "
            i = j
        elif text.startswith("/*", i):
            j = text.find("*/", i)
            j = n if j == -1 else j + 2
            for k in range(i, j):
                if out[k] != "\n":
                    out[k] = " "
            i = j
        elif text[i] == "'" and i + 2 < n and (text[i + 2] == "'" or (text[i + 1] == "\\" and i + 3 < n and text[i + 3] == "'")):
            i += 4 if text[i + 1] == "\\" else 3
        else:
            i += 1
    for start, end, _ in spans:
        for k in range(start + 1, end - 1):
            if out[k] != "\n":
                out[k] = "x"
    return "".join(out), spans


def unquote(token):
    """Value of a Scala string literal token (regular or triple quoted)."""
    if token.startswith('"""'):
        return token[3:-3]
    body = token[1:-1]
    return re.sub(r"\\(.)", lambda m: {"n": "\n", "t": "\t", "r": "\r"}.get(m.group(1), m.group(1)), body)


def strip_margin(value):
    return "\n".join(re.sub(r"^\s*\|", "", line) for line in value.split("\n"))


def match_close(masked, start, opener="(", closer=")"):
    depth = 0
    for k in range(start, len(masked)):
        if masked[k] == opener:
            depth += 1
        elif masked[k] == closer:
            depth -= 1
            if depth == 0:
                return k
    return -1


def split_top(masked, text, separator=","):
    """Split text at top-level separators (masked has the same offsets)."""
    parts, depth, last = [], 0, 0
    for k, ch in enumerate(masked):
        if ch in "([{":
            depth += 1
        elif ch in ")]}":
            depth -= 1
        elif ch == separator and depth == 0:
            parts.append(text[last:k])
            last = k + 1
    parts.append(text[last:])
    return [p.strip() for p in parts if p.strip()]


HEADER = re.compile(r"\s*(should|in|must|ignore)\s*\{")


class Block:
    def __init__(self, title, kind, start, end, parent):
        self.title, self.kind, self.start, self.end, self.parent = title, kind, start, end, parent
        self.children = []

    def chain(self):
        node, out = self, []
        while node is not None:
            out.append(node)
            node = node.parent
        return out  # innermost first


def blocks_of(text, masked, spans):
    found = []
    for start, end, triple in spans:
        if triple:
            continue
        match = HEADER.match(masked, end)
        if not match:
            continue
        open_brace = match.end() - 1
        close = match_close(masked, open_brace, "{", "}")
        if close == -1:
            continue
        found.append(Block(unquote(text[start:end]), match.group(1), open_brace + 1, close, None))
    found.sort(key=lambda b: (b.start, -b.end))
    stack, roots = [], []
    for block in found:
        while stack and not (stack[-1].start <= block.start and block.end <= stack[-1].end):
            stack.pop()
        block.parent = stack[-1] if stack else None
        (stack[-1].children if stack else roots).append(block)
        stack.append(block)
    return found


def own_text(block, text, masked):
    """Text of the block without its child blocks (original, masked)."""
    pieces, pieces_masked, position = [], [], block.start
    for child in sorted(block.children, key=lambda c: c.start):
        pieces.append(text[position:child.start])
        pieces_masked.append(masked[position:child.start])
        position = child.end
    pieces.append(text[position:block.end])
    pieces_masked.append(masked[position:block.end])
    return "".join(pieces), "".join(pieces_masked)


STRING = re.compile(r'"""[\s\S]*?"""|"(?:[^"\\\n]|\\.)*"')


def parse_code_call(text, masked):
    """Find `code(<program>[, <file>])` followed by `.moreCode(<program>, <file>)*`; return list of (file, program)."""
    m = re.search(r"(?<![\w.])code\(", masked)
    if not m:
        return None, None, None
    open_paren = m.end() - 1
    close = match_close(masked, open_paren)
    args = split_top(masked[open_paren + 1:close], text[open_paren + 1:close])
    files = [file_arg(args, 0, text)]
    position = close + 1
    semantics = None
    while True:
        chain = re.compile(r"\s*\.(moreCode|withSemantics)\(").match(masked, position)
        if not chain:
            break
        open_paren = chain.end() - 1
        close = match_close(masked, open_paren)
        inner = text[open_paren + 1:close]
        if chain.group(1) == "moreCode":
            files.append(file_arg(split_top(masked[open_paren + 1:close], inner), 0, text))
        else:
            semantics = " ".join(strip_comments(inner).split())
        position = close + 1
    return [f for f in files if f], semantics, position


def strip_comments(text):
    """Remove // and /* */ comments (outside strings)."""
    masked, _ = mask(text)
    return "".join(ch if (m != " " or ch == " " or ch == "\n") else "" for ch, m in zip(text, masked))


def file_arg(args, index, text):
    """Program and optional file name of a (program, name?) argument list."""
    first = args[0]
    program = None
    stripped = first.strip()
    m = re.match(r'("""[\s\S]*?""")(\.stripMargin)?$', stripped)
    if m:
        program = strip_margin(unquote(m.group(1)))
    else:
        program = ("ident", stripped)
    name = None
    if len(args) > 1:
        raw = args[1].strip()
        name = raw
    return {"program": program, "name": name}


def resolve_file_name(raw, default, fixed):
    if raw is None:
        return default
    m = re.match(r'^"([^"]*)"$', raw)
    if m:
        return m.group(1)
    m = re.match(r'^Seq\((.*)\)\.mkString\((?:java\.io\.)?File\.separator\)$', raw)
    if m:
        return "/".join(re.findall(r'"([^"]*)"', m.group(1)))
    if raw == "fileName":
        return fixed.get("fileName", default)
    return None


def definitions(text, masked):
    """`val|def|lazy val name[: T] = expr` statements of a block: name -> expr (continuations joined)."""
    defs = {}
    for m in re.finditer(r"^[ \t]*(?:lazy[ \t]+)?(?:val|def)[ \t]+(\w+)[ \t]*(?::[^=\n]+)?=[ \t]*", masked, re.M):
        name = m.group(1)
        start = m.end()
        end = start
        depth = 0
        n = len(masked)
        k = start
        while k < n:
            ch = masked[k]
            if ch in "([{":
                depth += 1
            elif ch in ")]}":
                depth -= 1
            elif ch == "\n" and depth <= 0:
                look = re.compile(r"\s*\n\s*\.").match(masked, k) or re.compile(r"[ \t]*\n[ \t]*\.").match(masked, k)
                if not look:
                    break
            k += 1
        defs[name] = " ".join(text[start:k].split())
    return defs


def substitute(expr, defs, depth=0):
    """Replace identifiers defined in the test (not preceded by a dot) by their expression."""
    if depth > 6:
        return expr
    masked, _ = mask(expr)

    def repl(m):
        name = m.group(0)
        value = defs.get(name)
        if value is None or name == "cpg" or value.startswith("code("):
            return name
        return "(" + substitute(value, defs, depth + 1) + ")" if re.search(r"\s", value) and not value.startswith("cpg.") else substitute(value, defs, depth + 1)

    out, last = [], 0
    for m in re.finditer(r"(?<![\w.\"])[A-Za-z_]\w*", masked):
        out.append(expr[last:m.start()])
        out.append(repl(m) if True else m.group(0))
        last = m.end()
    out.append(expr[last:])
    return "".join(out)


def strip_traversal_suffix(expr):
    expr = expr.strip()
    while True:
        new = re.sub(r"\.(l|toList|head|toSetMutable|toSet|distinct)$", "", expr)
        if new == expr:
            return expr
        expr = new


PAIR = re.compile(r'\(\s*("(?:[^"\\]|\\.)*")\s*,\s*(-?\d+)\s*\)')


def pairs_of(text):
    """Parse nested List(List((code, line), ...), ...) into a list of lists of [code, line]."""
    text = text.strip()
    masked, _ = mask(text)
    m = re.match(r"(?:List|Set)\(", masked)
    if not m:
        return None
    close = match_close(masked, m.end() - 1)
    inner_masked, inner = masked[m.end():close], text[m.end():close]
    if not inner.strip():
        return []
    parts = split_top(inner_masked, inner)
    if parts and re.match(r"List\(", mask(parts[0])[0]):
        out = []
        for part in parts:
            row = pairs_of(part)
            if row is None:
                return None
            out.append(row)
        return out
    out = []
    for part in parts:
        pm = PAIR.fullmatch(part.strip())
        if not pm:
            return None
        out.append([unquote(pm.group(1)), int(pm.group(2))])
    return out


def find_flow_call(expr):
    """Locate `<sink>.reachableByFlows(<source>)` or `.reachableBy(` at top level; return (sink, source, kind, rest)."""
    masked, _ = mask(expr)
    for name in ("reachableByFlows", "reachableBy"):
        m = re.search(r"\.%s\(" % name, masked)
        if m:
            close = match_close(masked, m.end() - 1)
            return expr[:m.start()].strip(), expr[m.end():close].strip(), name, expr[close + 1:].strip()
    return None


def read_statements(body, masked_body):
    """Top-level statements of a block body (split at newlines outside brackets, continued by a leading dot)."""
    statements, depth, current_start = [], 0, 0
    k = 0
    n = len(masked_body)
    while k < n:
        ch = masked_body[k]
        if ch in "([{":
            depth += 1
        elif ch in ")]}":
            depth -= 1
        elif ch == "\n" and depth == 0:
            nxt = re.compile(r"[ \t]*\n?[ \t]*(\.|shouldBe|should\b)").match(masked_body, k + 1)
            trailing = re.search(r"(shouldBe|should|=|,|&&|\|\||\+|::)\s*$", masked_body[current_start:k])
            if not nxt and not trailing:
                statements.append(body[current_start:k])
                current_start = k + 1
        k += 1
    statements.append(body[current_start:])
    return [" ".join(s.split()) for s in statements if s.strip()]


def classify_assertions(statements, defs):
    """Transcribe the assertions of a test body."""
    checks, left = [], []
    for statement in statements:
        if re.match(r"^(val|def|lazy val|implicit|import)\b", statement) and "shouldBe" not in statement and "should " not in statement:
            continue
        if re.match(r"^(val|lazy val) \w+(\s*:\s*[\w.]+)?\s*=", statement) and "shouldBe" not in statement:
            continue
        if re.match(r"^\(?\s*//", statement):
            continue
        check = transcribe(statement, defs)
        if check is None:
            left.append(statement)
        else:
            checks.append(check)
    return checks, left


def transcribe(statement, defs):
    m = re.match(r"^(?:val\s+List\((\w+)\)\s*=\s*(.*))$", statement)
    if m:  # val List(flow) = sink.reachableByFlows(source).map(flowToResultPairs).l  -> remembered by the caller
        return None
    m = re.match(r"^(.*?)\s+shouldBe\s+(.*)$", statement)
    should_not = re.match(r"^(.*?)\s+should not be\s+(\d+)$", statement)
    if should_not:
        subject = substitute(should_not.group(1), defs)
        flow = find_flow_call(subject)
        if flow and flow[2] == "reachableByFlows" and should_not.group(2) == "0":
            return {"kind": "nonempty", "sink": flow[0], "source": flow[1]}
        return None
    if not m:
        return None
    subject, expected = m.group(1), m.group(2).strip()
    subject_sub = substitute(subject, defs)
    flow = find_flow_call(subject_sub)
    if flow is None:
        # a selection count: `source.size shouldBe 1`
        sm = re.match(r"^(.*)\.size$", subject_sub)
        if sm and re.fullmatch(r"\d+", expected) and "reachableBy" not in subject_sub:
            return {"kind": "size", "query": strip_traversal_suffix(sm.group(1)), "n": int(expected)}
        return None
    sink, source, name, rest = flow
    sink, source = strip_traversal_suffix(sink), strip_traversal_suffix(source)
    common = {"sink": sink, "source": source}
    if name == "reachableBy":
        if re.fullmatch(r"\.size", rest) and re.fullmatch(r"\d+", expected):
            return dict(common, kind="reachableBy", n=int(expected))
        return None
    if re.fullmatch(r"(\.l)?\.size", rest) and re.fullmatch(r"\d+", expected):
        return dict(common, kind="count", n=int(expected), distinct=False)
    if re.search(r"distinct", rest) and re.search(r"\.size$", rest) and re.fullmatch(r"\d+", expected):
        return dict(common, kind="count", n=int(expected), distinct=True)
    if re.fullmatch(r"(\.l)?\.nonEmpty", rest) and expected == "true":
        return dict(common, kind="nonempty")
    if re.fullmatch(r"(\.l)?\.isEmpty", rest) and expected == "true":
        return dict(common, kind="count", n=0, distinct=False)
    if rest in ("", ".l") and (expected == "empty" or expected == "List()"):
        return dict(common, kind="count", n=0, distinct=False)
    if re.fullmatch(r"\.map\(flowToResultPairs\)(\.l|\.toList)?(\.toSetMutable)?", rest) or re.fullmatch(r"\.l\.map\(flowToResultPairs\)(\.toSetMutable)?", rest):
        if expected in ("empty", "List()", "Set()"):
            return dict(common, kind="count", n=0, distinct=False)
        parsed = pairs_of(expected)
        if parsed is None:
            return None
        ordered = "toSetMutable" not in rest and expected.startswith("List(")
        return dict(common, kind="list" if ordered else "set", flows=parsed)
    return None


def list_flow_checks(body_statements, defs):
    """`val List(flow) = sink.reachableByFlows(source).map(flowToResultPairs).l ; flow shouldBe List(...)`."""
    checks = []
    for index, statement in enumerate(body_statements):
        m = re.match(r"^val\s+List\((\w+)\)\s*=\s*(.*)$", statement)
        if not m:
            continue
        for later in body_statements[index + 1:]:
            lm = re.match(r"^%s\s+shouldBe\s+(.*)$" % re.escape(m.group(1)), later)
            if lm:
                flow = find_flow_call(substitute(m.group(2), defs))
                parsed = pairs_of(lm.group(1))
                if flow and parsed is not None:
                    checks.append({"kind": "list", "sink": strip_traversal_suffix(flow[0]), "source": strip_traversal_suffix(flow[1]), "flows": [parsed]})
    return checks


def semantics_in(chain_texts):
    return None


def extract(path, language, joern_root):
    text = path.read_text()
    masked, spans = mask(text)
    blocks = blocks_of(text, masked, spans)
    class_semantics = None
    cm = re.search(r"class\s+(\w+)[\s\S]*?\{\s*\n", masked)
    entries = []
    fixed = {}
    fm = re.search(r'private val fileName = s"Test\$\{FileDefaults\.(\w+)\}"', text)
    if fm:
        fixed["fileName"] = "Test.cpp" if fm.group(1) == "CppExt" else "Test.c"
    for block in blocks:
        if block.kind not in ("in", "ignore"):
            continue
        chain = block.chain()
        own, own_masked = own_text(block, text, masked)
        # the program: the innermost enclosing block that has `code(`
        files, semantics, program_block = None, None, None
        defs = {}
        for ancestor in reversed(chain):  # outermost first, so inner definitions win
            a_text, a_masked = own_text(ancestor, text, masked)
            defs.update(definitions(a_text, a_masked))
        for ancestor in chain:
            a_text, a_masked = own_text(ancestor, text, masked)
            found, sem, _ = parse_code_call(a_text, a_masked)
            if found:
                files, semantics, program_block = found, sem, ancestor
                break
        title = " / ".join(b.title for b in reversed(chain))
        suite = ".".join(b.title for b in reversed(chain[1:])) if len(chain) > 1 else ""
        entry = {"file": path.name, "language": language, "title": title, "ignored": block.kind == "ignore"}
        line = text.count("\n", 0, block.start) + 1
        entry["scalaLine"] = line
        entry["_offset"] = block.start
        if not files:
            entry.update(status="unsupported", note="no code(...) program found in the test", checks=[])
            entries.append(entry)
            continue
        default_name = "Test0.py" if language == "python" else "Test0.c"
        programs = []
        resolved_ok = True
        for index, item in enumerate(files):
            program = item["program"]
            if isinstance(program, tuple):
                value = defs.get(program[1])
                vm = re.match(r'^("""[\s\S]*?""")', text[text.find(value):]) if value else None
                program = None
                if value:
                    # the definition is a stripMargin'd triple-quoted string: re-read it from the source
                    pm = re.search(r"val\s+%s\s*=\s*(\"\"\"[\s\S]*?\"\"\")\s*\.stripMargin" % re.escape(files[index]["program"][1] if isinstance(files[index]["program"], tuple) else ""), text)
                    if pm:
                        program = strip_margin(unquote(pm.group(1)))
                if program is None:
                    resolved_ok = False
                    program = ""
            name = resolve_file_name(item["name"], default_name if index == 0 else None, fixed)
            if name is None and index > 0:
                resolved_ok = False
            programs.append({"name": name or f"Test{index}.{'py' if language == 'python' else 'c'}", "code": program})
        entry["files"] = programs
        if semantics or any(b for b in chain if False):
            entry["semantics"] = semantics
        # semantics given on the fixture class
        statements = read_statements(own, own_masked)
        # a test body may be shared state with ancestors (e.g. `lazy val cpg` in a `should`): only the own statements are checks
        checks, left = classify_assertions(statements, defs)
        checks += list_flow_checks(statements, defs)
        # drop statements explained by a transcribed `val List(x) = ...`
        left = [s for s in left if not re.match(r"^(\w+)\s+shouldBe\s+List\(", s) or not any(c["kind"] == "list" for c in checks)]
        left = [s for s in left if not re.match(r"^(val|lazy val) \w+", s) and not s.startswith("val List(")]
        entry["defs"] = {k: v for k, v in defs.items() if k in ("source", "sink", "src", "snk", "source2", "sink2", "flows", "flows2")}
        entry["checks"] = checks
        if left:
            entry["untranscribed"] = left
        if not resolved_ok:
            entry["note"] = "some program or file name could not be resolved"
        entry["status"] = "unsupported" if not checks else ("partial" if left else "ok")
        entries.append(entry)
    return entries


def fixture_semantics(path, text):
    m = re.search(r"class\s+(\w+)\s*\n?\s*extends\s+PySrc2CpgFixture\(([\s\S]*?)\)\s*\{", text)
    return None


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--joern", default="/path/to/joern")
    parser.add_argument("--output", default=str(ROOT / "passes/testdata/joern-tests-full.json"))
    args = parser.parse_args()
    joern = Path(args.joern)
    entries = []
    for path in sorted((joern / C_DIR).glob("*.scala")):
        entries += extract(path, "c", joern)
    for path in sorted((joern / PY_DIR).glob("*.scala")):
        entries += extract(path, "python", joern)
    # fixture-level semantics: `class X extends PySrc2CpgFixture(withOssDataflow = true, semantics = <expression>) { ... }`
    for path in sorted((joern / PY_DIR).glob("*.scala")):
        text = path.read_text()
        masked, _ = mask(text)
        for m in re.finditer(r"class\s+(\w+)\s+extends\s+PySrc2CpgFixture\(", masked):
            close = match_close(masked, m.end() - 1)
            fixture_args = split_top(masked[m.end():close], text[m.end():close])
            expression = None
            for arg in fixture_args:
                am = re.match(r"semantics\s*=\s*([\s\S]*)$", arg)
                if am:
                    expression = " ".join(strip_comments(am.group(1)).split())
            body = masked.find("{", close)
            end = match_close(masked, body, "{", "}")
            for entry in entries:
                if entry["file"] == path.name and entry["language"] == "python" and body < entry["_offset"] < end:
                    entry["fixtureClass"] = m.group(1)
                    if expression and not entry.get("semantics"):
                        entry["semantics"] = expression
    for entry in entries:
        entry.pop("_offset", None)
    for number, entry in enumerate(entries):
        base = re.sub(r"[^A-Za-z0-9]+", "_", entry["title"]).strip("_")
        entry["id"] = f"{entry['language']}/{entry['file'].replace('.scala', '')}/{base}"[:200]
    ids = {}
    for entry in entries:
        ids[entry["id"]] = ids.get(entry["id"], 0) + 1
        if ids[entry["id"]] > 1:
            entry["id"] += f"_{ids[entry['id']]}"
    Path(args.output).write_text(json.dumps(entries, indent=1, ensure_ascii=False) + "\n")
    by = {}
    for entry in entries:
        key = (entry["language"], entry["file"], entry["status"])
        by[key] = by.get(key, 0) + 1
    for key in sorted(by):
        print(key, by[key])
    print("total", len(entries))
    return 0


if __name__ == "__main__":
    sys.exit(main())

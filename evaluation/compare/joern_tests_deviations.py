#!/usr/bin/env python3
"""Write passes/testdata/joern-tests-deviations.json: why each check of the ported Joern tests that Goern does not
reproduce exactly differs. Input is the file `TestGoernAgainstJoernsOwnTestsFull` writes when GOERN_JOERN_TESTS_OUT is set.
Classes: (a) a Goern bug (none stay listed: they were fixed), (b) a documented deviation, (c) a feature Goern does not have.

    python3 evaluation/compare/joern_tests_deviations.py /tmp/goern-jt.json
"""
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent.parent

STUB = ("Goern creates no METHOD node for a function that is only declared or only called, so `cpg.method.name(...)` "
        "(its parameters or its methodReturn) selects nothing; Joern's FunctionDeclNodePass and MethodStubCreator create them "
        "(docs/gaps.md: external method stubs)")
GLOBALS = ("a module-level Python variable read inside a function is not linked to its definition (no flow from the module "
           "to the function body); Joern follows it")
MEMBERS = "Goern creates no MEMBER nodes for Python class attributes, so `cpg.member(...)` selects nothing"
NOTYPES = ("Goern does no pysrc2cpg type recovery: a call of an imported function has no methodFullName, so full-name "
           "and regex rules of the test's semantics and `methodFullName` queries cannot match")
USE = ("the source is a use (an argument of a call); Joern's reaching definitions treat call arguments as definitions, so "
       "the flow continues from a use to the later uses of the variable, Goern's definitions are assignments, parameters and "
       "output arguments only")
LONGEST = "Joern keeps the longest path between a source and a sink, Goern the shortest representative (docs/gaps.md)"
DICT = ("dictionary displays are not lowered to `tmp0 = {}; tmp0[k] = v; tmp0` as pysrc2cpg does (Goern keeps one literal with "
        "key-value pairs): same flow, different elements")
UNDECLARED = ("a Python name that is never assigned (here `b`) has no symbol, so nothing flows through it; Joern follows variables "
              "by name (the C linker now does too)")
RULES = [
    (r"DataFlowTest(8|9|10|29|33|34|35|37|44)_|DataFlowTest(1|55)_find_flows_to_arguments_of_free|DataFlowTest14_|DataFlowTest(38|42)_.*#1$|DataFlowTest20_", None, "c", STUB),
    (r"DataFlowTest(1|55)_find_flows_to_free", "count", "b", "Joern counts the paths of 5 flows to the argument of `free`, Goern reports one shortest representative per source, sink and call context (4)"),
    (r"DataFlowTest15_", None, "c", STUB + "; the source is also a use (see DataFlowTest18)"),
    (r"DataFlowTest18_", None, "b", USE),
    (r"DataFlowTest(11|24|25)_|ReachingDefTest5_", "shorter", "b", LONGEST),
    (r"DataFlowTests66_", None, "c", "the harness does not evaluate `parameter.asOutput` (METHOD_PARAMETER_OUT); not run"),
    (r"IndirectMemberIndex.*dereference_of_assigned_pointer", None, "b", "Goern's path passes through the elements of line 5 (`data + 8`, the cast, `int_ptr = ...`), Joern's skips them: same source and sink"),
    (r"DataFlowTest40_", None, "b", "Joern's own comment: the assignment `y = 1` flows to the exit node of a method without return, so the literal reaches it even after `y` is assigned again; Goern has no flow into the exit node of a method without a return"),
    (r"DataFlowTest53_.*#1$", None, "c", "the program (`int x.y = source();`) is not valid C: CDT recovers from it, tree-sitter produces an ERROR node and no flow"),
    (r"PureVirtualCall.*pointer_to_the_base_class", None, "c", "the pure virtual `Op::apply` has no METHOD stub (see external method stubs), so the call through the base pointer has neither a callee nor a path to `sink`; not diagnosed further"),
    (r"python/.*(Exception_block|nested_try_except|expression_that_taints_global_variable_to_sink|Import_statement_with_method_ref)", None, "c", NOTYPES + " (Joern's replay also fails Exception_block, see the Joern column)"),
    (r"Flow_correctly_from_parent_scope", None, "c", "closures: a variable of the enclosing function read in a nested function is not linked to its definition (pysrc2cpg captures it)"),
    (r"flow_from_(class|instance)_variable|class_variable_to_sink_in_assignment|flow_from_function_param_to_sink", None, "c", MEMBERS),
    (r"flow_across_interprocedural_module_variables|flow_from_global_variable|dictionary_value_inside_a_method|dictionary_value_inside_a_try|imported_member_call_to_dictionary|imported_dictionary_literal", None, "c", GLOBALS + "; across files, `import` of a module variable is not followed"),
    (r"flow_from_literal_to_class_variable_to_sink_in_assignment", None, "c", MEMBERS),
    (r"DefaultSemantics_cross_taints|NoSemantics_cross_taints|NoCrossTaintSemantics_works_for_specific", None, "c", UNDECLARED),
    (r"NoCrossTaintSemantics_taints_return_values", None, "b", "the call's code is the source text `bar.foo(X=a, b)`, Joern writes `bar.foo(b, X = a)` (pysrc2cpg prints positional arguments first and keywords as `name = value`)"),
    (r"flow_from_literal.*dictionary|flow_from_literals", None, "b", DICT),
    (r"flows_from_receivers", None, "b", "Joern's call `Foo.func()` carries a `Foo.func` member-access receiver call and a flow from the receiver to the result even though `func` has no `self`; Goern passes `Foo` as receiver and does not flow it into the result of a resolved callee"),
    (r"flows_via_tuple_literal_taint", None, "b", "the tuple display is `<operator>.tuple` in Goern, `<operator>.tupleLiteral` in pysrc2cpg, so the query selects nothing"),
    (r"regex_matched_semantic", None, "c", NOTYPES),
]


def main():
    records = json.loads(Path(sys.argv[1]).read_text())
    out, unmatched = {}, []
    for record in records:
        if record["level"] == "exact":
            continue
        key = f"{record['id']}#{record['check']}"
        for pattern, level, klass, reason in RULES:
            if re.search(pattern, key) and (level is None or level == record["level"]):
                out[key] = {"level": record["level"], "class": klass, "reason": reason}
                break
        else:
            unmatched.append((key, record["level"]))
    for entry in json.loads((ROOT / "passes/testdata/joern-tests-full.json").read_text()):
        text = entry.get("semantics") or ""
        if entry["checks"] and ("PassThroughMapping" in text or "FlowMapping(-1" in text or '"A"' in text):
            out[f"{entry['id']}#0"] = {"level": "unsupported", "class": "c", "reason":
                "the test's semantics use PassThroughMapping or named-argument FlowMappings, which Goern's rule files cannot express (positional (from, to) pairs only); not run"}
    for key, level in unmatched:
        print("UNCLASSIFIED", level, key)
    (ROOT / "passes/testdata/joern-tests-deviations.json").write_text(json.dumps(out, indent=1, sort_keys=True) + "\n")
    print(len(out), "listed")
    return 1 if unmatched else 0


if __name__ == "__main__":
    sys.exit(main())

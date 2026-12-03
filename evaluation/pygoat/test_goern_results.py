"""Validate retained Goern evidence; this does not manufacture analysis paths."""

import json
from pathlib import Path
import unittest

ROOT = Path(__file__).parent


# The default run keeps Joern's call-site assumption (an unresolved call that no
# summary describes may have stored its arguments into the receiver and the other
# arguments) but the search prefers paths with the fewest assumed hops, so the
# probes are reached without any. The strict run drops the assumption entirely.
PROBES = {"dependency_urllib3_body", "dependency_urllib3_connection"}
PROBES = {"dependency_urllib3_boundary", "dependency_urllib3_body", "dependency_urllib3_connection"}


class GoernEvidenceTests(unittest.TestCase):
    def test_selectors_controls_and_dependency_evidence(self):
        inventory = json.loads((ROOT / "cases.json").read_text())
        report = json.loads((ROOT / "results/goern-with-http.json").read_text())
        results = {item["case"]["id"]: item for item in report["results"]}
        self.assertEqual(set(results), {item["id"] for item in inventory})
        for case in inventory:
            with self.subTest(case=case["id"]):
                result = results[case["id"]]
                self.assertEqual(result["sourceCount"], 1)
                # The default run may report the call-depth cut (limit 8, Joern's recorded
                # setting): it is a search cut, never the state budget.
                if result["exportTruncated"]:
                    self.assertEqual(result["truncationReasons"], ["call_depth"])
                if case["id"] in PROBES:
                    self.assertGreater(result["pathCount"], 0)
                if case["id"] in PROBES:
                    for path in result["paths"]:
                        self.assertFalse(path.get("argumentFlowCalls"))
                if case["scope"] == "application" and result["pathCount"]:
                    for path in result["paths"]:
                        self.assertFalse(path.get("argumentFlowCalls"))
                if case["expectation"] == "positive":
                    self.assertGreater(result["pathCount"], 0)
                elif case["expectation"] == "negative":
                    self.assertEqual(result["pathCount"], 0)
                if case["scope"] == "dependency" and result["pathCount"]:
                    for path in result["paths"]:
                        self.assertIn("requests", path["dependencyPackages"])
                        self.assertTrue(path["elements"][0]["file"].startswith("dockerized_labs/"))
                        self.assertTrue(any(node["file"].startswith("requests/") for node in path["elements"]))
                        self.assertTrue(path["callSites"])
        for name in ("control_urllib3_urlopen", "control_urllib3_make_request"):
            # Paths come out ordered by assumed hops first, so the counts never decrease.
            hops = [len(path.get("argumentFlowCalls", [])) for path in results[name]["paths"]]
            self.assertEqual(hops, sorted(hops))
            self.assertEqual(hops[0], 0)
        self.assertGreater(results["dependency_requests_get"]["pathCount"], 0)
        self.assertGreater(results["dependency_requests_session"]["pathCount"], 0)
        for name in ("helper_title", "helper_content"):
            self.assertTrue(any(path["applicationInterprocedural"] for path in results[name]["paths"]))

    def test_strict_run_reaches_the_probes_without_assumed_hops(self):
        report = json.loads((ROOT / "results/goern-with-http-strict.json").read_text())
        self.assertFalse(report["overlay"]["report"]["argument_assumption"])
        results = {item["case"]["id"]: item for item in report["results"]}
        for name in PROBES | {"control_urllib3_urlopen", "control_urllib3_make_request"}:
            with self.subTest(case=name):
                self.assertFalse(results[name]["exportTruncated"])
                self.assertEqual(results[name]["pathCount"], 1)
                self.assertFalse(results[name]["paths"][0].get("argumentFlowCalls"))
        for item in report["results"]:
            if item["case"]["expectation"] == "negative":
                self.assertEqual(item["pathCount"], 0)
            if item["case"]["expectation"] == "positive":
                self.assertGreater(item["pathCount"], 0)

    def test_comparison_matches_exports(self):
        comparison = json.loads((ROOT / "results/comparison-python.json").read_text())
        report = json.loads((ROOT / "results/goern-with-http.json").read_text())
        reached = sum(item["case"]["scope"] == "dependency" and item["pathCount"] > 0 for item in report["results"])
        self.assertEqual(comparison["reachability"]["application_to_dependency_probes"]["goern_found"], reached)
        historical = json.loads((ROOT / "results/comparison.json").read_text())
        self.assertEqual(historical["goern"]["status"], "unsupported")


if __name__ == "__main__":
    unittest.main()

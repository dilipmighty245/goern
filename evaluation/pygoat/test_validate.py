from pathlib import Path
import tempfile
import unittest

from validate import validate


class SelectorTests(unittest.TestCase):
    def test_live_nodes_and_comments_are_distinguished(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "app.py").write_text(
                "def handler(request):\n"
                "    value = request.form.get('value')\n"
                "    sink(value)\n"
                "    # obsolete(value)\n"
            )
            case = {
                "id": "fixture", "scope": "application", "file": "app.py",
                "sourceLine": 2, "sourceRegex": r"request\.form\.get\(.*",
                "sinkLine": 3, "sinkName": "sink", "expectation": "positive",
            }
            result = validate(root, [case], "application")
            self.assertEqual(result[0]["ast_sources"], 1)
            self.assertEqual(result[0]["ast_sink_calls"], 1)
            stale = {**case, "sourceLine": 4}
            with self.assertRaises(ValueError):
                validate(root, [stale], "application")
            comment = {**case, "sinkLine": 4, "sinkName": "obsolete", "expectation": "negative"}
            self.assertEqual(validate(root, [comment], "application")[0]["ast_sink_calls"], 0)
            parameter = {
                **case, "sourceKind": "parameter", "sourceMethod": "handler", "sourceName": "request",
            }
            self.assertEqual(validate(root, [parameter], "application")[0]["ast_sources"], 1)


if __name__ == "__main__":
    unittest.main()

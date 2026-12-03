import hashlib
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import zipfile

import prepare


class SnapshotTests(unittest.TestCase):
    def test_only_tracked_python_is_staged_without_modifying_project(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "source"
            source.mkdir()
            subprocess.run(["git", "init", "-q", str(source)], check=True)
            (source / "app.py").write_text("value = 1\n")
            (source / "untracked.py").write_text("raise RuntimeError('must not run')\n")
            subprocess.run(["git", "-C", str(source), "add", "app.py"], check=True)
            subprocess.run(
                ["git", "-C", str(source), "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                 "commit", "-qm", "fixture"], check=True,
            )
            before = prepare.git(source, "status", "--porcelain")
            manifest = prepare.prepare(source, root / "snapshot", {})
            self.assertEqual(manifest["application_python_files"], 1)
            self.assertEqual((root / "snapshot" / "app.py").read_text(), "value = 1\n")
            self.assertFalse((root / "snapshot" / "untracked.py").exists())
            self.assertEqual(before, prepare.git(source, "status", "--porcelain"))
            self.assertEqual(manifest["tracked_python_files"][0]["sha256"], hashlib.sha256(b"value = 1\n").hexdigest())
            with self.assertRaises(ValueError):
                prepare.prepare(source, source / "nested-output", {})

    def test_wheel_hash_metadata_and_path_validation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            wheel = root / "fixture.whl"
            with zipfile.ZipFile(wheel, "w") as archive:
                archive.writestr("sample/__init__.py", "value = 1\n")
                archive.writestr("sample-1.dist-info/METADATA", "Name: sample\nVersion: 1\n")
            digest = hashlib.sha256(wheel.read_bytes()).hexdigest()
            with patch.dict(prepare.PACKAGES, {"sample": ("1", digest)}):
                result = prepare.extract_package(wheel, root / "output", "sample")
                self.assertEqual(result["version"], "1")
                self.assertEqual(len(result["python_files"]), 1)
                with self.assertRaises(ValueError):
                    prepare.extract_package(wheel, root / "output", "sample")
            with patch.dict(prepare.PACKAGES, {"sample": ("1", "wrong")}):
                with self.assertRaises(ValueError):
                    prepare.extract_package(wheel, root / "other", "sample")
            with zipfile.ZipFile(wheel, "w") as archive:
                archive.writestr("../escape.py", "value = 1\n")
            digest = hashlib.sha256(wheel.read_bytes()).hexdigest()
            with patch.dict(prepare.PACKAGES, {"sample": ("1", digest)}):
                with self.assertRaises(ValueError):
                    prepare.extract_package(wheel, root / "other", "sample")


if __name__ == "__main__":
    unittest.main()

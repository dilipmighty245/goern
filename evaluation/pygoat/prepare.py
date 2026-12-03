#!/usr/bin/env python3
"""Stage tracked PyGoat source and optional pinned HTTP dependency source.

This prepares a Joern evaluation input. It is not a Goern Python frontend and
does not execute project code or install packages into the target repository.
"""

from __future__ import annotations

import argparse
import email
import hashlib
import json
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import zipfile


PACKAGES = {
    "requests": (
        "2.28.2",
        "64299f4909223da747622c030b781c0d7811e359c37124b4bd368fb8c6518baa",
    ),
    "urllib3": (
        "1.26.9",
        "44ece4d53fb1706f667c9bd1c648f5469a2ec925fcf3a776667042d645472c14",
    ),
}


def git(source: Path, *arguments: str) -> bytes:
    return subprocess.check_output(["git", "-C", str(source), *arguments])


def tracked_sources(source: Path) -> list[str]:
    return sorted(
        name.decode("utf-8")
        for name in git(source, "ls-files", "-z", "--", "*.py").split(b"\0")
        if name
    )


def extract_package(wheel: Path, output: Path, package: str) -> dict:
    version, expected_hash = PACKAGES[package]
    digest = hashlib.sha256()
    with wheel.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            digest.update(chunk)
    actual_hash = digest.hexdigest()
    if actual_hash != expected_hash:
        raise ValueError(f"SHA256 mismatch for {package}=={version}")
    files = []
    metadata = None
    with zipfile.ZipFile(wheel) as archive:
        for name in sorted(archive.namelist()):
            path = PurePosixPath(name)
            if path.is_absolute() or ".." in path.parts or "\\" in name:
                raise ValueError(f"Unsafe wheel member: {name}")
            if name.endswith(".dist-info/METADATA"):
                metadata = email.message_from_bytes(archive.read(name))
            if name.startswith(package + "/") and name.endswith(".py"):
                target = output.joinpath(*path.parts)
                if target.exists():
                    raise ValueError(f"Dependency would overwrite project file: {name}")
                target.parent.mkdir(parents=True, exist_ok=True)
                data = archive.read(name)
                target.write_bytes(data)
                files.append({"path": name, "sha256": hashlib.sha256(data).hexdigest()})
    if not files or metadata is None or metadata["Version"] != version:
        raise ValueError(f"Missing source or unexpected metadata for {package}")
    return {
        "name": package,
        "version": version,
        "wheel_sha256": actual_hash,
        "requires_dist": metadata.get_all("Requires-Dist", []),
        "python_files": files,
    }


def prepare(source: Path, output: Path, wheels: dict[str, Path]) -> dict:
    source = source.resolve(strict=True)
    output = output.resolve()
    if output.is_relative_to(source):
        raise ValueError("Evaluation output must be outside the target repository")
    names = tracked_sources(source)
    if not names:
        raise ValueError("No tracked Python files")
    output.mkdir(parents=True, exist_ok=False)
    records = []
    for name in names:
        original = source / name
        if original.is_symlink() or not original.resolve().is_relative_to(source):
            raise ValueError(f"Source must be a regular file within the repository: {name}")
        target = output / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(original, target)
        data = target.read_bytes()
        records.append(
            {"path": name, "sha256": hashlib.sha256(data).hexdigest(), "lines": len(data.splitlines())}
        )
    dependencies = [extract_package(wheels[name], output, name) for name in sorted(wheels)]
    requirements = []
    for name in git(source, "ls-files", "-z", "--", "*requirements*.txt").split(b"\0"):
        if name:
            path = name.decode("utf-8")
            data = (source / path).read_bytes()
            requirements.append(
                {"path": path, "sha256": hashlib.sha256(data).hexdigest(), "text": data.decode("utf-8")}
            )
    manifest = {
        "source": str(source),
        "commit": git(source, "rev-parse", "HEAD").decode().strip(),
        "tracked_worktree_changes": git(source, "status", "--porcelain", "--untracked-files=no").decode(),
        "snapshot": str(output),
        "tracked_python_files": records,
        "application_python_files": len(records),
        "application_lines": sum(record["lines"] for record in records),
        "dependency_source": dependencies,
        "requirements_manifests": sorted(requirements, key=lambda record: record["path"]),
        "excluded": ["untracked files", "virtual environments", "existing scanner configuration/results"],
    }
    manifest_path = output.with_name(output.name + "-manifest.json")
    manifest_path.write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    return manifest


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--requests-wheel", type=Path)
    parser.add_argument("--urllib3-wheel", type=Path)
    arguments = parser.parse_args()
    if bool(arguments.requests_wheel) != bool(arguments.urllib3_wheel):
        parser.error("Supply both pinned wheels or neither")
    wheels = {}
    if arguments.requests_wheel:
        wheels = {"requests": arguments.requests_wheel, "urllib3": arguments.urllib3_wheel}
    manifest = prepare(arguments.source, arguments.output, wheels)
    summary_fields = ("commit", "application_python_files", "application_lines", "snapshot")
    print(json.dumps({key: manifest[key] for key in summary_fields}))


if __name__ == "__main__":
    main()

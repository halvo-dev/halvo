#!/usr/bin/env python3
"""Reject exact copies of downloaded fixture files in tracked harness sources.

Only metadata and hashes are retained. Nothing from an upstream archive is extracted.
"""
import argparse
import hashlib
import json
from pathlib import Path
import os
import tarfile
import zipfile

from fixture import profile_artifacts


def sha(data):
    return hashlib.sha256(data).hexdigest()


def inventory(path):
    found = {sha(path.read_bytes()): str(path.name)}
    if zipfile.is_zipfile(path):
        with zipfile.ZipFile(path) as archive:
            for item in archive.infolist():
                if item.is_dir() or item.file_size > 64 * 1024 * 1024:
                    continue
                found[sha(archive.read(item))] = item.filename
    elif tarfile.is_tarfile(path):
        with tarfile.open(path) as archive:
            for item in archive:
                if not item.isfile() or item.size > 64 * 1024 * 1024:
                    continue
                stream = archive.extractfile(item)
                if stream is not None:
                    with stream:
                        found[sha(stream.read())] = item.name
    return found


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path("test/perf"))
    parser.add_argument("--profile", choices=("validation", "gate", "smoke", "absolute"), default="validation")
    args = parser.parse_args()
    lock = json.loads((args.root / "artifacts.lock").read_text())
    upstream = {}
    for artifact in profile_artifacts(lock["artifacts"], args.profile):
        if "image" in artifact:
            continue
        path = args.root / "downloads" / artifact["id"]
        if sha(path.read_bytes()) != artifact["sha256"]:
            raise SystemExit(f"Artifact hash mismatch: {artifact['id']}")
        upstream.update(inventory(path))
    # Include untracked sources too. Runtime artifacts have explicit, narrow
    # exclusions; this also works in a source archive without .git metadata.
    runtime = {Path(x) for x in ("downloads", "work", "results", "bin", "bots/node_modules", "plugin/build")}
    for current, directories, files in os.walk(args.root):
        relative = Path(current).relative_to(args.root)
        directories[:] = [name for name in directories if relative / name not in runtime and name != "__pycache__"]
        for name in files:
            path = Path(current) / name
            match = upstream.get(sha(path.read_bytes()))
            if match:
                raise SystemExit(f"Copied upstream artifact file: {path} matches {match}")
    print("No harness source file matches an upstream artifact or archive member")


if __name__ == "__main__":
    main()

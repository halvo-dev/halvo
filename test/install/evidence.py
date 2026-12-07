#!/usr/bin/env python3
"""Build and run the candidate's nested VM, retaining D24 evidence and Go JSON."""

import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import socket
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]


def evidence_dir(root, kind):
    """The D24 evidence directory of kind (TASK-0324).

    The release evidence is an internal note: it is written at the repository
    root when that has docs/release/evidence, else under the internal notes
    ($HALVO_INTERNAL_DIR, default internal-notes, relative to the root). In
    public mode it goes to a new temporary directory; the second value is
    False and the caller prints where the record went.
    """
    base = Path(root) / "docs/release/evidence"
    if base.is_dir():
        return base / kind, True
    notes = Path(os.environ.get("HALVO_INTERNAL_DIR") or "internal-notes")
    if not notes.is_absolute():
        notes = Path(root) / notes
    if notes.is_dir():
        return notes / "docs/release/evidence" / kind, True
    return Path(tempfile.mkdtemp(prefix=f"halvo-{kind}-evidence-")), False
PACKAGE = "github.com/halvo/halvo/test/install/freshvm"
TEST = "TestFreshVMAcceptance"
# The free space a build and run need under WORK (fresh-vm.sh, TASK-0316).
DEFAULT_MIN_FREE_MIB = 6144


def utc():
    return datetime.now(timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")


def results(log):
    """Only the tagged acceptance test's final Go JSON outcome counts."""
    status = None
    for line in log.decode(errors="replace").splitlines():
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue  # build output is mixed with the Go JSON stream
        if event.get("Package") == PACKAGE and event.get("Test") == TEST:
            action = event.get("Action")
            if action in ("pass", "fail", "skip"):
                status = action
    return f"{PACKAGE}\t{TEST}\t{status}\n" if status else ""


def free_space_error(directory, env):
    """Returns why DIRECTORY's file system is too full for a run, or None."""
    raw = env.get("HALVO_FRESH_VM_MIN_FREE_MIB", "") or str(DEFAULT_MIN_FREE_MIB)
    if not raw.isdigit():
        return "HALVO_FRESH_VM_MIN_FREE_MIB must be a number of MiB"
    need = int(raw)
    free = shutil.disk_usage(directory).free // (1024 * 1024)
    if free < need:
        return (f"only {free} MiB free on the file system of {directory}, a run needs at least "
                f"{need} MiB (HALVO_FRESH_VM_MIN_FREE_MIB); remove old run outputs "
                "(test/install/fresh-vm.sh prune OLD_WORK) or choose another --work")
    return None


def prune(work, env):
    """Removes WORK's large outputs; its artifacts/ and the evidence log stay."""
    if env.get("HALVO_FRESH_VM_KEEP_BUILD") == "1" or not work.exists():
        return
    code = subprocess.run(["bash", "test/install/fresh-vm.sh", "prune", str(work)],
                          cwd=ROOT, check=False).returncode
    if code:
        print(f"warning: pruning {work} failed (exit {code}); remove it by hand", flush=True)


def write_evidence(destination, work, commit, started, ended, code, command):
    log_path = work.with_name(work.name + ".evidence.log")
    log = log_path.read_bytes()
    rows = results(log)
    if code == 0 and rows != f"{PACKAGE}\t{TEST}\tpass\n":
        code = 1
    destination.mkdir(parents=True, exist_ok=True)
    stem = started.replace(":", "").replace(".", "-") + "-" + commit[:12]
    sidecar = destination / (stem + ".results.tsv")
    sidecar.write_text("# file or package\ttest\tstatus\n" + rows)
    summary = work / "artifacts/report.md"
    report = summary.read_text() if summary.exists() else "Scenario did not complete.\n"
    text = (
        f"# Fresh-VM acceptance evidence\n\n- Commit: `{commit}`\n"
        f"- Host: `{socket.gethostname()}`\n- Command: `{command}`\n"
        f"- Start (UTC): {started}\n- End (UTC): {ended}\n- Exit code: {code}\n"
        f"- Summary: SPEC-0012 AC-09 nested-VM regression {'passed' if code == 0 else 'failed'}.\n"
        f"- Log SHA-256: `{hashlib.sha256(log).hexdigest()}`\n"
        f"- Full log: `{log_path}` (retained on halvo-test; build output and Go test JSON).\n"
        f"- Results: [{sidecar.name}]({sidecar.name}) (derived from Go test JSON).\n\n"
        "The caller holds `/var/lock/halvo-vm.lock` for this single run with `GOFLAGS=-p=1`. "
        "This is the nested regression guard; RC VPS acceptance remains pending. "
        "A release candidate needs its own commit-matched fresh-vm record, like every D24 kind.\n\n"
        + report
        + "\n## Log tail (last 2,000 lines)\n\n"
        "Tabs are expanded and trailing whitespace omitted; the hash covers the full original bytes.\n\n"
    )
    text += "\n".join("    " + line.expandtabs(8).rstrip() if line else ""
                      for line in log.decode(errors="replace").splitlines()[-2000:]) + "\n"
    path = destination / (stem + ".md")
    path.write_text(text)
    return code, path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--work", type=Path, required=True)
    args = parser.parse_args()
    work = args.work.resolve()
    if work == ROOT or ROOT in work.parents or work.exists():
        parser.error("--work must be a new directory outside the repository")
    commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    if subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT, text=True).strip():
        parser.error("commit all source changes before collecting candidate evidence")
    work.parent.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, HALVO_FRESH_VM_WORK=str(work))
    error = free_space_error(work.parent, env)
    if error:
        parser.error(error)
    started = utc()
    commands = [
        ["bash", "test/install/fresh-vm.sh", "build", str(work)],
        ["go", "test", "-json", "-count=1", "-tags", "halvo_freshvm", "-timeout", "45m",
         "./test/install/freshvm", "-run", "^TestFreshVMAcceptance$"],
    ]
    code = 0
    with work.with_name(work.name + ".evidence.log").open("wb") as log:
        for command in commands:
            print(shlex.join(command), flush=True)
            log.write(("$ " + shlex.join(command) + "\n").encode())
            log.flush()
            code = subprocess.run(command, cwd=ROOT, env=env, stdout=log,
                                  stderr=subprocess.STDOUT, check=False).returncode
            if code:
                break
    dest, private = evidence_dir(ROOT, "fresh-vm")
    if not private:
        print(f"internal notes not present: fresh-vm evidence skipped (record written to {dest})", flush=True)
    code, path = write_evidence(dest, work, commit,
                                started, utc(), code,
                                shlex.join(["python3", "test/install/evidence.py", "--work", str(work)]))
    print(f"evidence: {path}; exit code: {code}", flush=True)
    prune(work, env)
    return code


if __name__ == "__main__":
    raise SystemExit(main())

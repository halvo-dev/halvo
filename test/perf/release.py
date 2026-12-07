#!/usr/bin/env python3
"""Release performance entry points; fixtures and measurements stay opt-in."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shlex
import socket
import subprocess
import sys
import tempfile

from fixture import Fixture

ROOT = Path(__file__).resolve().parents[2]
BENCH = ROOT / "test/perf"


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
GATE_MARKER = "<!-- gate-results -->"
SMOKE_TEST = "SPEC-0015 smoke measurement"


def utc():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def hardware():
    model = platform.processor() or platform.machine()
    cpuinfo = Path("/proc/cpuinfo")
    if cpuinfo.is_file():
        for line in cpuinfo.read_text().splitlines():
            if line.startswith("model name"):
                model = line.partition(":")[2].strip()
                break
    ram_mib = os.sysconf("SC_PHYS_PAGES") * os.sysconf("SC_PAGE_SIZE") // (1024 * 1024)
    return f"{os.cpu_count()} CPUs, {model}; {ram_mib} MiB RAM"


def preflight(config):
    if platform.system() != "Linux" or platform.machine() != "x86_64":
        raise RuntimeError("Benchmark requires native Linux amd64")
    args = argparse.Namespace(i_own_this_host=True, root=str(BENCH), work=str(BENCH / "work/preflight"),
                              output=str(BENCH / "results/preflight/check"), config=str(config), profile="gate")
    item = Fixture(args)
    item.lock()
    try:
        item.host_preflight()
        for name in ("halvo_binary", "halvod_binary", "paper_egg", "velocity_egg"):
            if not Path(item.config[name]).is_file():
                raise RuntimeError("Missing local fixture input: " + name)
        if item.config["version"] != 1 or item.route["seed"] != item.settings["seed"]:
            raise RuntimeError("Configuration/seed mismatch")
    finally:
        item.unlock()


def default_config(mode):
    path = BENCH / "work" / (mode + "-run.json")
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    config = json.loads((BENCH / "run.example.json").read_text())
    for name, relative in (("halvo_binary", "bin/halvo"), ("halvod_binary", "bin/halvod"),
                           ("paper_egg", "internal/panel/eggs/defaults/paper.json"),
                           ("velocity_egg", "internal/panel/eggs/defaults/velocity.json")):
        config[name] = str(ROOT / relative)
    if mode == "smoke":
        config.update(memory_mib=2048, disk_mib=4096)
    path.write_text(json.dumps(config, indent=2) + "\n")
    path.chmod(0o600)
    return path


class Runner:
    def __init__(self, mode, config):
        self.mode, self.config = mode, config
        self.started = utc()
        self.commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        # Evidence always names a committed source tree, never unrecorded code.
        self.evidence_dir, self.private_evidence = evidence_dir(ROOT, "perf-smoke")
        exclude = [f":(exclude){self.evidence_dir.relative_to(ROOT)}"] if self.evidence_dir.is_relative_to(ROOT) else []
        dirty = subprocess.check_output(["git", "status", "--porcelain", "--untracked-files=normal", "--", ".", *exclude], cwd=ROOT, text=True)
        if dirty.strip():
            raise RuntimeError("Commit the source before recording performance evidence")
        stem = self.started.replace(":", "") + "-" + self.commit[:12]
        self.log_path = BENCH / "results" / (mode + "-" + stem + ".log")
        self.log_path.parent.mkdir(parents=True, exist_ok=True)
        self.log = self.log_path.open("w")
        self.report = None
        self.tap = ""
        self.go_results = ""

    def command(self, args, env=None):
        self.log.write("$ " + shlex.join([str(arg) for arg in args]) + "\n")
        self.log.flush()
        proc = subprocess.run(args, cwd=ROOT, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False)
        self.log.write(proc.stdout)
        self.log.write(f"exit code: {proc.returncode}\n")
        self.log.flush()
        if proc.returncode:
            raise RuntimeError(f"{Path(args[0]).name} exited {proc.returncode}; see {self.log_path}")
        return proc.stdout

    def measure(self):
        self.log.write(f"host: {socket.gethostname()} {platform.platform()}\nstart UTC: {self.started}\n")
        for args in (["uname", "-srvm"], ["uptime"], ["lscpu"], ["docker", "--host", "unix:///var/run/docker.sock", "version", "--format", "{{.Server.Version}}"]):
            self.command(args)
        preflight(self.config)
        self.log.write("Read-only host preflight: passed (empty Docker host, no production state/bridges/firewall).\n")
        # Current halvod verifies its shipped backup executable even when the
        # fixture creates no backup. Reuse the repository's existing pins.
        self.command(["go", "run", "./tools/binaries", "fetch", "-dir", str(BENCH / "bin/backup")])
        binary = str(BENCH / "bin/halvo-bench")
        self.command([binary, "prepare", "--i-own-this-host", "--profile", self.mode])
        variant = "halvod-default" if self.mode == "smoke" else "all"
        output = self.command([binary, "run", "--i-own-this-host", "--profile", self.mode, "--variant", variant, "--config", str(self.config)])
        match = re.search(r"^Raw benchmark batch: (.+)$", output, re.MULTILINE)
        if not match:
            raise RuntimeError("Harness did not name a raw batch")
        batch = Path(match.group(1)).resolve()
        if batch.parent != BENCH / "results":
            raise RuntimeError("Unexpected benchmark batch location")
        self.command([binary, "report", "--input", str(batch), "--output", self.mode + "-release"])
        self.report = json.loads((BENCH / "results" / (self.mode + "-release.json")).read_text())
        if self.mode == "smoke":
            env = {**os.environ, "HALVO_PERF_REPORT": str(BENCH / "results/smoke-release.json")}
            self.command(["python3", "test/perf/check-fixtures.py", "--profile", "smoke"])
            self.tap = self.command(["node", "--test", "--test-reporter=tap", "test/perf/smoke.test.mjs"], env=env)
            self.go_results = self.command(["go", "test", "-json", "-count=1", "-run", "^TestSmokeBoundsAndNoGateVerdict$", "./test/perf/harness"], env=env)
        else:
            write_gate(ROOT / "docs/release/perf.md", self.report, (BENCH / "results/gate-release.md").read_text(), self.commit)
            if not self.report["gate_numbers"] or not self.report["d32"]["evaluated"] or not self.report["d32"]["passed"]:
                raise RuntimeError("Release performance gate failed; docs/release/perf.md records the result")

    def evidence(self, code, reason):
        self.log.write(f"end UTC: {utc()}\nexit code: {code}\n{reason}\n")
        self.log.close()
        log = self.log_path.read_bytes()
        dest = self.evidence_dir
        if not self.private_evidence:
            print(f"internal notes not present: perf-smoke evidence skipped (record written to {dest})", flush=True)
        dest.mkdir(parents=True, exist_ok=True)
        stem = self.started.replace(":", "") + "-" + self.commit[:12]
        results = dest / (stem + ".results.tsv")
        rows = re.findall(r"^(ok|not ok) \d+ - (.+)$", self.tap, re.MULTILINE)
        tsv = "".join(f"test/perf/smoke.test.mjs\t{name}\t{'pass' if status == 'ok' else 'fail'}\n" for status, name in rows)
        for line in self.go_results.splitlines():
            event = json.loads(line)
            if event.get("Test") and event.get("Action") in ("pass", "fail", "skip"):
                tsv += f"{event['Package']}\t{event['Test']}\t{event['Action']}\n"
        results.write_text(tsv)
        tail = "\n".join("    " + line.expandtabs(8).rstrip() if line else "" for line in log.decode(errors="replace").splitlines()[-2000:])
        report = (f"# Performance smoke evidence\n\n- commit: {self.commit}\n- host: {socket.gethostname()} ({platform.platform()})\n"
                  f"- command: `task perf:smoke` (config: `{self.config}`; caller holds halvo-test VM lock)\n"
                  f"- start UTC: {self.started}\n- end UTC: {utc()}\n- exit code: {code}\n- summary: {reason}\n"
                  f"- full log SHA-256: {hashlib.sha256(log).hexdigest()}\n- full log: `{self.log_path}` (retained on runner)\n"
                  f"- results: [{results.name}]({results.name}) (derived from go test JSON and node:test TAP)\n"
                  "- conditions: isolated halvo-test, external `/var/lock/halvo-vm.lock` held; no E2E workload; uptime and CPU details in log.\n"
                  "- gate verdict: **not evaluated**; smoke never passes the M3 or release gate.\n")
        if self.report:
            report += "\n## Measured smoke result\n\n```json\n" + json.dumps({"profile": self.report["profile"], "d32": self.report["d32"], "runs": [{"variant": r["variant"], "valid": r["valid"], "profile": r["manifest"]["profile"], "kernel": r["manifest"]["kernel"], "docker": r["manifest"]["docker"], "seed": r["manifest"]["seed"], "mspt": r["mspt"], "oom": [r["paper_cgroup"]["oom_kills"], r["velocity_cgroup"]["oom_kills"], r["docker_oom_kills"]]} for r in self.report["runs"]]}, indent=2) + "\n```\n"
        report += "\n## Last 2,000 log lines\n\n" + tail + "\n"
        path = dest / (stem + ".md")
        path.write_text(report)
        print("evidence:", path)


def write_gate(path, report, markdown, commit):
    if report["profile"] != "gate" or not report["gate_numbers"]:
        raise RuntimeError("Only the gate profile may write the release gate report")
    template = path.read_text().split(GATE_MARKER)[0]
    verdict = "PASS" if report["d32"]["evaluated"] and report["d32"]["passed"] else "FAIL / incomplete"
    template = re.sub(r"(?m)^\*\*Release gate:.*\*\*$", f"**Release gate: {verdict} (dedicated-machine run).**", template)
    manifest = report["runs"][0]["manifest"]
    versions = ", ".join(a["id"] + " " + a["version"] for a in manifest["artifacts"] if a["id"] in ("paper", "velocity", "yolks"))
    metadata = (f"\n\n- Measured commit: {commit}\n- Host: {socket.gethostname()}\n- Hardware: {hardware()}\n"
                f"- Kernel: {manifest['kernel']}\n- Docker: {manifest['docker']}\n- Builds: {versions}\n- Seed: {manifest['seed']}\n"
                f"- Container memory: {manifest['container_ram_mib']} MiB; CPU: {manifest['cpu_percent']}%\n"
                f"- Pass/fail: {verdict}\n\n")
    path.write_text(template + GATE_MARKER + metadata + markdown)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("smoke", "gate"))
    parser.add_argument("--config", type=Path)
    parser.add_argument("--preflight", action="store_true")
    parser.add_argument("--dedicated-host", action="store_true")
    args = parser.parse_args()
    config = args.config.resolve() if args.config else default_config(args.mode)
    if args.preflight:
        preflight(config)
        print("Host preflight passed; no download, Docker restart or measurement; no gate verdict.")
        return 0
    if args.mode == "gate" and not args.dedicated_host:
        raise RuntimeError("Binding gate is Jonas/operator-only: confirm the dedicated machine with DEDICATED=true; use PREFLIGHT=true on halvo-test")
    runner = Runner(args.mode, config)
    code, reason = 0, "one valid halvod-default smoke run; bounded profile and no gate verdict verified"
    try:
        runner.measure()
    except (RuntimeError, OSError, ValueError) as error:
        code, reason = 1, str(error)
        print(reason, file=sys.stderr)
    finally:
        if args.mode == "smoke":
            runner.evidence(code, reason)
        else:
            runner.log.close()
    return code


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (RuntimeError, OSError, ValueError) as error:
        print("perf:", error, file=sys.stderr)
        sys.exit(1)

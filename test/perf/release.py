#!/usr/bin/env python3
"""Release performance entry points; fixtures and measurements stay opt-in."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import re
import shlex
import socket
import subprocess
import sys
import tempfile

from fixture import Fixture, get_profile, halvo_only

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


def preflight(config, profile="gate"):
    if platform.system() != "Linux" or platform.machine() != "x86_64":
        raise RuntimeError("Benchmark requires native Linux amd64")
    args = argparse.Namespace(i_own_this_host=True, root=str(BENCH), work=str(BENCH / "work/preflight"),
                              output=str(BENCH / "results/preflight/check"), config=str(config), profile=profile)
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
    def __init__(self, mode, config, candidate=None):
        self.mode, self.config = mode, config
        self.started = utc()
        self.commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        self.candidate = candidate or self.commit
        # Evidence always names a committed source tree, never unrecorded code.
        exclude = []
        if mode == "smoke":
            self.evidence_dir, self.private_evidence = evidence_dir(ROOT, "perf-smoke")
            if self.evidence_dir.is_relative_to(ROOT):
                exclude.append(f":(exclude){self.evidence_dir.relative_to(ROOT)}")
        if mode == "absolute":
            exclude.append(":(exclude)docs/release/perf.md")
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
        self.docker_version = "unavailable"
        self.virtualization = "unknown"
        self.background_load = ", ".join(f"{load:.2f}" for load in os.getloadavg())

    def command(self, args, env=None, capture_failure=False):
        self.log.write("$ " + shlex.join([str(arg) for arg in args]) + "\n")
        self.log.flush()
        proc = subprocess.run(args, cwd=ROOT, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False)
        self.log.write(proc.stdout)
        self.log.write(f"exit code: {proc.returncode}\n")
        self.log.flush()
        if capture_failure:
            return proc
        if proc.returncode:
            raise RuntimeError(f"{Path(args[0]).name} exited {proc.returncode}; see {self.log_path}")
        return proc.stdout

    def measure(self):
        self.log.write(f"host: {socket.gethostname()} {platform.platform()}\nstart UTC: {self.started}\n")
        for args in (["uname", "-srvm"], ["uptime"], ["lscpu"]):
            self.command(args)
        if self.mode == "absolute":
            self.virtualization = self.command(["systemd-detect-virt"], capture_failure=True).stdout.strip() or "unknown"
            self.docker_version = self.command(["docker", "--version"]).strip()
            config = json.loads(self.config.read_text())
            for role in ("halvo", "halvod"):
                version = self.command([config[role + "_binary"], "version"])
                if f"(commit {self.candidate}," not in version:
                    raise RuntimeError(f"{role} binary does not report candidate commit {self.candidate}")
        preflight(self.config, self.mode)
        self.docker_version = self.command(["docker", "--host", "unix:///var/run/docker.sock", "version", "--format", "{{.Server.Version}}"]).strip()
        self.log.write("Read-only host preflight: passed (empty Docker host, no production state/bridges/firewall).\n")
        # Current halvod verifies its shipped backup executable even when the
        # fixture creates no backup. Reuse the repository's existing pins.
        self.command(["go", "run", "./tools/binaries", "fetch", "-dir", str(BENCH / "bin/backup")])
        binary = str(BENCH / "bin/halvo-bench")
        self.command([binary, "prepare", "--i-own-this-host", "--profile", self.mode])
        variant = "halvod-default" if halvo_only(self.mode) else "all"
        run = self.command([binary, "run", "--i-own-this-host", "--profile", self.mode, "--variant", variant, "--config", str(self.config)], capture_failure=True)
        if run.returncode and self.mode != "absolute":
            raise RuntimeError(f"halvo-bench exited {run.returncode}; see {self.log_path}")
        match = re.search(r"^Raw benchmark batch: (.+)$", run.stdout, re.MULTILINE)
        if not match:
            raise RuntimeError(f"No raw benchmark batch (halvo-bench exit {run.returncode}); see {self.log_path}")
        batch = Path(match.group(1)).resolve()
        if batch.parent != BENCH / "results":
            raise RuntimeError("Unexpected benchmark batch location")
        if run.returncode and not any(batch.glob("*/measurement.json")):
            raise RuntimeError(f"Fixture exited {run.returncode} before writing a measurement; see {self.log_path}")
        self.command([binary, "report", "--input", str(batch), "--output", self.mode + "-release"])
        self.report = json.loads((BENCH / "results" / (self.mode + "-release.json")).read_text())
        if self.mode == "smoke":
            env = {**os.environ, "HALVO_PERF_REPORT": str(BENCH / "results/smoke-release.json")}
            self.command(["python3", "test/perf/check-fixtures.py", "--profile", "smoke"])
            self.tap = self.command(["node", "--test", "--test-reporter=tap", "test/perf/smoke.test.mjs"], env=env)
            self.go_results = self.command(["go", "test", "-json", "-count=1", "-run", "^TestSmokeBoundsAndNoGateVerdict$", "./test/perf/harness"], env=env)
        elif self.mode == "absolute":
            if run.returncode:
                raise RuntimeError(f"halvo-bench exited {run.returncode}; see {self.log_path}")
            self.command(["python3", "test/perf/check-fixtures.py", "--profile", "absolute"])
        elif not self.report["gate_numbers"] or not self.report["d32"]["evaluated"] or not self.report["d32"]["passed"]:
            raise RuntimeError("Wings comparison failed; test/perf/results/gate-release.md records the result")

    def absolute_evidence(self, error):
        end = utc()
        conditions = {
            "Harness commit": self.commit,
            "Hardware": hardware(),
            "Virtualization": self.virtualization,
            "Kernel": platform.release(),
            "Docker": self.docker_version,
            "Start UTC": self.started,
            "End UTC": end,
            "Host load at start (1 / 5 / 15 min)": self.background_load,
        }
        markdown = (BENCH / "results/absolute-release.md").read_text() if self.report else ""
        passed = write_absolute(ROOT / "docs/release/perf.md", self.report, markdown,
                                self.candidate, conditions, error.split("; see ", 1)[0])
        self.log.write(f"end UTC: {end}\nexit code: {0 if passed else 1}\n{error}\n")
        self.log.close()
        return passed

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


def write_absolute(path, report, markdown, candidate, conditions, error=""):
    template, marker, _ = path.read_text().partition(GATE_MARKER)
    if not marker:
        raise RuntimeError("Missing release performance results marker")
    passed = False
    fields = {"Candidate commit": candidate}
    if report is not None:
        profile = get_profile("absolute")
        if report["profile"] != profile["name"] or len(report["runs"]) != 1:
            raise RuntimeError("The release record requires one absolute smoke run")
        run, = report["runs"]
        manifest = run["manifest"]
        if manifest["profile"] != profile or run["variant"] != "halvod-default":
            raise RuntimeError("Unexpected absolute smoke profile or variant")
        limits = run["memory_limits"]
        paper_mib = manifest["container_ram_mib"]
        velocity_mib = 1024
        mib = 1024 * 1024
        memory_ok = all(actual > 0 and abs(actual - target * mib) <= mib for actual, target in
                        ((limits["paper_bytes"], paper_mib), (limits["velocity_bytes"], velocity_mib)))
        oom_kills = run["paper_cgroup"]["oom_kills"] + run["velocity_cgroup"]["oom_kills"] + run["docker_oom_kills"]
        p99 = run["mspt"]["p99_ms"]
        passed = not error and run["valid"] is True and memory_ok and oom_kills == 0 and math.isfinite(p99) and 0 < p99 <= 50
        fields = {
            "Measured commit": candidate,
            "Variant": run["variant"],
            "Bots": profile["bots"],
            "D70 load valid": str(run["valid"]).lower(),
            "Memory limit matches L": str(memory_ok).lower(),
            "OOM kills": oom_kills,
            "MSPT p99": f"{p99} ms",
            "Healthy / measured ticks": f"{run['healthy_ticks']} / {run['measured_ticks']}",
            "Container limits": (f"Paper {limits['paper_bytes']} bytes (L {paper_mib} MiB, CPU {manifest['cpu_percent']}%), "
                                 f"Velocity {limits['velocity_bytes']} bytes (L {velocity_mib} MiB, CPU 100%)"),
            "Seed": manifest["seed"],
            "Builds": ", ".join(a["id"] + " " + a["version"] for a in manifest["artifacts"] if a["id"] in ("paper", "velocity")),
            "Image digests": ", ".join(a["image"] for a in manifest["artifacts"] if a.get("image")),
        }
    verdict = "PASS" if passed else "FAIL" if report is not None else "NOT RUN"
    template = re.sub(r"(?m)^\*\*Release gate:.*\*\*$", f"**Release gate: {verdict} (absolute smoke).**", template)
    fields.update(conditions)
    if error:
        fields["Run error"] = " ".join(error.splitlines())
    metadata = "".join(f"- {key}: {value}\n" for key, value in fields.items())
    path.write_text(template + marker + "\n\n" + metadata + ("\n" + markdown.rstrip() + "\n" if markdown else ""))
    return passed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("smoke", "absolute", "gate"))
    parser.add_argument("--config", type=Path)
    parser.add_argument("--candidate", help="full commit reported by both candidate binaries")
    parser.add_argument("--preflight", action="store_true")
    parser.add_argument("--dedicated-host", action="store_true")
    args = parser.parse_args()
    if args.mode == "absolute" and not re.fullmatch(r"[0-9a-f]{40}", args.candidate or ""):
        parser.error("absolute requires --candidate with a full commit SHA")
    config = args.config.resolve() if args.config else default_config(args.mode)
    if args.preflight:
        preflight(config, args.mode)
        print("Host preflight passed; no download, Docker restart or measurement; no gate verdict.")
        return 0
    if args.mode == "gate" and not args.dedicated_host:
        raise RuntimeError("Confirm the dedicated comparison host with DEDICATED=true or use PREFLIGHT=true")
    runner = Runner(args.mode, config, args.candidate)
    code, reason = 0, "one valid halvod-default smoke run; bounded profile and no gate verdict verified"
    try:
        runner.measure()
    except (RuntimeError, OSError, ValueError) as error:
        code, reason = 1, str(error)
        print(reason, file=sys.stderr)
    finally:
        if args.mode == "smoke":
            runner.evidence(code, reason)
        elif args.mode == "absolute":
            if not runner.absolute_evidence(reason if code else ""):
                code = 1
                print("Absolute smoke did not pass; see docs/release/perf.md", file=sys.stderr)
        else:
            runner.log.close()
    return code


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (RuntimeError, OSError, ValueError) as error:
        print("perf:", error, file=sys.stderr)
        sys.exit(1)

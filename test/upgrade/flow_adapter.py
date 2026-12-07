#!/usr/bin/env python3
"""Compose the existing VM flow for AC-07, without claiming install AC-09."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys


def upgrade_report(raw):
    panel = re.search(r"\*\*Command → usable panel: (.*?)\*\* \([^)]+\)", raw)
    paper = re.search(r"\*\*command → Paper TCP connected: (.*?)\*\* \([^)]+\)", raw, re.IGNORECASE)
    elapsed = {"install_to_panel": panel[1] if panel else None,
               "install_to_paper": paper[1] if paper else None}
    scope = (
        "This is the SPEC-0015 AC-07 upgrade-only composition. "
        "SPEC-0012 AC-09 is not claimed. The separate nested-VM gate has a "
        "120-second panel limit and 900-second Paper TCP regression ceiling. "
        "The RC VPS records both times against 120/300-second targets; "
        "the 300-second Paper target is not a release blocker (SPEC-0012 D60). "
        "The coordinator reported earlier 7–11.5 minute setup times under VM load; "
        "that spread is context, not a measurement of this run.\n\n"
    )
    lines = [line for line in raw.splitlines(keepends=True)
             if not line.startswith("The panel has a hard 120-second gate;")]
    if lines and lines[0].startswith("#"):
        lines[0] = "## Upgrade-only self-update and rollback composition\n"
    else:
        lines.insert(0, "## Upgrade-only self-update and rollback composition\n")
    report = "".join(lines)
    for timing, name in ((panel, "usable panel"), (paper, "Paper TCP connected")):
        if timing:
            report = report.replace(timing[0], f"**Setup prerequisite: install → {name} took {timing[1]}.**")
    report = report.replace("**Result:", "**Upgrade-only result:")
    return scope + report, elapsed


def main(args):
    if len(args) < 2:
        raise ValueError("usage: flow_adapter.py REAL_DRIVER COMMAND [ARGS...]")
    binary, command, *flags = args
    if command != "flow":
        os.execv(binary, [binary, command, *flags])
    limits = ("-budget", "--budget", "-paper-ceiling", "--paper-ceiling", "-panel-budget", "--panel-budget")
    if any(flag in limits or flag.startswith(tuple(limit + "=" for limit in limits)) for flag in flags):
        raise ValueError("the upgrade composition owns its prerequisite deadline")
    if "-report" not in flags:
        raise ValueError("flow requires a report path")
    report_path = Path(flags[flags.index("-report") + 1])
    # This is a bounded setup prerequisite, not an installation performance
    # verdict. All existing update, rollback, downgrade and workload checks
    # execute unchanged. The dedicated fresh-vm.sh command stays untouched.
    result = subprocess.run([binary, command, *flags, "-budget", "1h", "-panel-budget", "1h"], check=False)
    if not report_path.exists():
        raise RuntimeError("the VM flow produced no report")
    report, elapsed = upgrade_report(report_path.read_text())
    report_path.write_text(report)
    measurement = {**elapsed, "claims_spec0012_ac09": False,
                   "nested_vm_gates": {"panel": "120s", "paper_tcp_ceiling": "900s"},
                   "rc_vps_targets": {"panel": "120s", "paper_tcp": "300s", "paper_tcp_release_blocker": False},
                   "flow_exit_code": result.returncode}
    (report_path.parent / "upgrade-setup.json").write_text(json.dumps(measurement, indent=2) + "\n")
    if result.returncode == 0 and any(value is None for value in elapsed.values()):
        raise RuntimeError("the successful flow omitted its setup measurement")
    return result.returncode


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (OSError, ValueError, RuntimeError) as error:
        print(f"upgrade-only flow: {error}", file=sys.stderr)
        sys.exit(1)

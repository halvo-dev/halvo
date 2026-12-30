#!/usr/bin/env python3
"""Destructive, explicit opt-in purge regression on the authorized test VPS.

No configuration contents are read. Snapshots contain path metadata, mount
identities and resource inventories only. See README.md for inventory depth
and deliberately excluded mutable service internals.
"""

import argparse
from datetime import datetime, timezone
import gzip
import json
import os
from pathlib import Path
import shlex
import shutil
import stat
import subprocess
import sys
import time

OWNED = ("/etc/halvo", "/var/lib/halvo", "/var/lib/halvo-update",
         "/var/lib/halvod")
FIXTURE = Path("/opt/halvo-purge-fixture")
INSIDE = "/var/lib/halvod/servers/purge-bind"
OUTSIDE = "/mnt/halvo-purge-outside"
UNIT_LINKS = tuple("/etc/systemd/system/multi-user.target.wants/" + name for name in (
    "halvo.service", "halvod.service", "halvo-gateway.path",
    "halvo-update.path", "halvo-update-recover.service"))
SERVICE_MOUNTS = ("/run/credentials/halvo.service",)
PANEL_PATHS = ("/var/lib/halvo", "/var/lib/halvo-update", "/var/log/halvo",
               "/var/log/halvo-install.log", "/etc/halvo/halvo.env",
               "/etc/halvo/update.env", "/etc/halvo/backup-gateways")
NODE_PATHS = tuple("/var/lib/halvod/" + name for name in (
    "servers", "backups", "install-logs", "volumes", "node.json", "node.key",
    "node.key.pending", "daemon.db", "daemon.db-wal", "daemon.db-shm",
    "store-enrollment.json", "sftp_host_ed25519_key",
    "sftp_host_ed25519_key.tmp", "macvlan.json", "host-network.json",
    "container-access.status", "bridge-mtu.status", "firewall.state",
    "rootless-firewall.state", "panel-addrs", "mount-namespace.status", "migration",
    "install-scripts", "config-staging", "etc", "machine-id", "orphans.status",
    "daemon-settings.json", "remote-settings.status", "halvod.pid",
    "installer-scratch.status", "acme", "runtime-advisories.cache",
    "runtime-advisories.status", "runtime-advisories.initialized",
    "runtime-advisories.json", "runtime-advisories.json.sigs", "panel.pem",
    ".docker-installed-by-halvo", ".docker-configured-by-halvo",
    ".docker-rootless-by-halvo",
    "update-state.json", "update-reconnect.json", "update-index-state.json",
    "staging", "cache")) + ("/etc/halvo/halvod.env", "/etc/halvo/halvod-tls",
                            "/etc/halvo/panel-trust", "/var/log/halvo-node-install.log")
REGISTRY_AUTH = "/etc/halvo/credentials/registry-auth"
OPERATOR_FILE = "/var/lib/halvod/operator-state/keep.txt"
MUST_SURVIVE = (
    REGISTRY_AUTH,
    "/etc/halvo", "/etc/halvo/credentials", "/var/lib/halvod",
    "/var/lib/halvod/operator-state", OPERATOR_FILE,
    "/etc/docker/daemon.json", "/etc/apt/sources.list.d/docker.sources",
    "/etc/apt/keyrings/docker.asc", "/etc/apt/sources.list.d/pgdg.sources",
    "/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc")
FOREIGN_NAME = "halvo-purge-foreign"
FIXTURE_FILES = {REGISTRY_AUTH: '{"auths":{}}\n', OPERATOR_FILE: "operator data stays\n"}
SHALLOW_ROOTS = ("/var/lib", "/var/log", "/usr/local", "/home", "/root", "/opt", "/srv")


def command(args, text=None, check=True):
    result = subprocess.run(args, input=text, text=True, capture_output=True,
                            check=False, timeout=900)
    if check and result.returncode:
        raise RuntimeError(f"{args[0]} exited {result.returncode}: {result.stderr}")
    return result


def inventory(root, recursive=True, descend=True):
    result = {}
    pending = [Path(root)]
    while pending:
        path = pending.pop()
        try:
            value = path.lstat()
        except FileNotFoundError:
            continue
        result[str(path)] = [stat.S_IFMT(value.st_mode), stat.S_IMODE(value.st_mode),
                             value.st_uid, value.st_gid]
        volatile = (any(below(str(path), p) for p in OWNED) or
                    below(str(path), "/var/log") or str(path) == "/opt/halvo-purge-xfs.img")
        if stat.S_ISREG(value.st_mode) and (not volatile or str(path) in MUST_SURVIVE):
            # Detect writes without opening potential secret-bearing files.
            result[str(path)].extend([value.st_size, value.st_mtime_ns])
        if stat.S_ISLNK(value.st_mode):
            result[str(path)].append(os.readlink(path))
        elif stat.S_ISDIR(value.st_mode) and descend and (recursive or str(path) == root):
            pending.extend(path.iterdir())
    return result


def container_inventory():
    rows = command(["docker", "ps", "-a", "--no-trunc", "--format",
                    "{{.ID}} {{.Names}} {{.State}}"]).stdout.splitlines()
    result = {}
    template = ('{"merged_dir":{{json .GraphDriver.Data.MergedDir}},'
                '"sandbox_key":{{json .NetworkSettings.SandboxKey}},'
                '"server_id":{{json (index .Config.Labels "halvo.server_id")}}}')
    for row in rows:
        identity, name, state = row.split()
        details = json.loads(command(["docker", "inspect", "--type", "container",
                                      "--format", template, identity]).stdout)
        mounts = [os.path.realpath(value) for key in ("merged_dir", "sandbox_key")
                  if (value := details.get(key))]
        result[identity] = {"name": name, "state": state, **details, "mount_targets": mounts}
    return result


def snapshot(package_paths=()):
    paths = inventory("/etc")
    for path in SHALLOW_ROOTS:
        paths.update(inventory(path, recursive=False))
    for path in (*OWNED[1:], "/var/log/halvo", str(FIXTURE)):
        paths.update(inventory(path))
    for path in (*package_paths, *MUST_SURVIVE):
        if path.startswith("/"):
            paths.update(inventory(path, descend=False))
    mounts = command(["findmnt", "-rn", "-o", "TARGET,SOURCE,FSTYPE,OPTIONS"]).stdout
    tables = command(["nft", "list", "tables"]).stdout
    networks = command(["docker", "network", "ls", "--format", "{{.ID}} {{.Name}}"]).stdout
    images = command(["docker", "image", "ls", "--no-trunc", "--format",
                      "{{.ID}} {{.Repository}}:{{.Tag}}"]).stdout
    roles = command(["runuser", "-u", "postgres", "--", "psql", "-Atqc",
                     "select rolname||'|'||rolsuper||'|'||rolcreaterole from pg_roles order by 1"]).stdout
    databases = command(["runuser", "-u", "postgres", "--", "psql", "-Atqc",
                         "select datname from pg_database order by 1"]).stdout
    users = command(["getent", "passwd"]).stdout
    groups = command(["getent", "group"]).stdout
    return {"paths": paths, "containers": container_inventory(),
            **{key: sorted(set(value.splitlines())) for key, value in
            {"mounts": mounts, "tables": tables, "networks": networks,
             "images": images, "roles": roles, "databases": databases,
             "users": users, "groups": groups}.items()}}


def below(path, prefix):
    return path == prefix or path.startswith(prefix + "/")


def owned_container(value):
    server = value.get("server_id") or ""
    return server.startswith("srv_") and value["name"] == "halvo-" + server


def owned_path(path, panel_only=False):
    if any(below(path, kept) for kept in MUST_SURVIVE if kept not in (
            "/etc/halvo", "/etc/halvo/credentials", "/var/lib/halvod")):
        return False
    if any(below(path, prefix) for prefix in PANEL_PATHS):
        return True
    if below(path, "/etc/halvo/credentials"):
        return True
    if not panel_only and any(below(path, prefix) for prefix in NODE_PATHS):
        return True
    return path in ("/etc/halvo", "/var/lib/halvod") and not panel_only


def compare(before, after, package_paths=(), refused=False, panel_only=False):
    """Return every delta and fail closed on changes outside the removal plan."""
    changes, unexpected = [], []
    containers = before.get("containers", {})
    removed = set(containers) - set(after.get("containers", {}))
    allowed_mounts = {target for identity in removed if isinstance(containers, dict) and
                      owned_container(containers[identity])
                      for target in containers[identity]["mount_targets"]
                      if below(target, "/var/lib/docker") or below(target, "/run/docker/netns")}
    for category in before:
        left, right = before[category], after[category]
        if isinstance(left, dict):
            rows = [(p, "added" if p not in left else "removed" if p not in right
                     else "changed") for p in sorted(left.keys() | right.keys())
                    if left.get(p) != right.get(p)]
        else:
            rows = [(p, "removed") for p in sorted(set(left) - set(right))]
            rows += [(p, "added") for p in sorted(set(right) - set(left))]
        for value, action in rows:
            allowed = False
            if not refused and action == "removed":
                if category == "paths":
                    node_path = any(below(value, p) for p in (*NODE_PATHS, "/var/lib/halvod", "/usr/bin/halvod"))
                    protected = value in MUST_SURVIVE or below(value, REGISTRY_AUTH)
                    allowed = (not protected and not (panel_only and node_path) and
                               (owned_path(value, panel_only) or value in package_paths or
                                value in (UNIT_LINKS if not panel_only else UNIT_LINKS[:1] + UNIT_LINKS[2:])))
                elif category == "mounts":
                    target = value.split()[0]
                    allowed = target in SERVICE_MOUNTS or (not panel_only and
                              (target in allowed_mounts or any(below(target, p) for p in
                               (*NODE_PATHS, "/run/halvo/mounts"))))
                elif category == "tables":
                    allowed = not panel_only and value == "table inet halvo"
                elif category == "networks":
                    allowed = not panel_only and value.split()[-1] in ("halvo", "halvo-macvlan")
                elif category == "containers":
                    allowed = not panel_only and owned_container(left[value])
                elif category == "roles":
                    allowed = value.split("|")[0] in (
                        "halvo", "halvo_owner", "halvo_activity_owner", "halvo_maintenance")
                elif category == "databases":
                    allowed = value == "halvo"
            row = {"category": category, "action": action, "value": value}
            if category == "containers":
                row.update(before=left.get(value), after=right.get(value))
            changes.append(row)
            if not allowed:
                unexpected.append(row)
    return {"changes": changes, "unexpected": unexpected}


def quiet_reruns(steps):
    rows = [row for row in steps if row["name"] in ("panel re-run", "node re-run")]
    return len(rows) == 2 and all(
        row["exit"] == 0 and not row["stderr"] and
        len(row["stdout"].splitlines()) == 1 and
        row["stdout"].lower().startswith("nothing left to purge") for row in rows)


def read_snapshot(path):
    """Read plain JSON or a gzip-compressed private evidence archive."""
    if path.suffix == ".gz":
        with gzip.open(path, "rt", encoding="utf-8") as source:
            return json.load(source)
    return json.loads(path.read_text())


def surviving_paths(before, after, required):
    return {path: path in before["paths"] and
            before["paths"][path] == after["paths"].get(path) for path in required}


def foreign_survives(before, after, identity):
    original = before["containers"].get(identity)
    current = after["containers"].get(identity)
    if not original or current != original or current["state"] != "running":
        return False
    mounts = {row.split()[0] for row in after["mounts"]}
    return len(original["mount_targets"]) == 2 and all(target in mounts for target in original["mount_targets"])


def remaining_paths(before, after, paths):
    return [path for path in paths if path in before["paths"] and path in after["paths"]]


def validate_record(result):
    """Recompute every structural claim from recorded observations, never a cached diff."""
    if result.get("schema_version") != 2:
        result.update(passed=False, validation_complete=False,
                      validation_error="historical schema lacks container bindings and post-rerun snapshots")
        return
    required = ("before", "refused_snapshot", "panel_snapshot", "after", "rerun_snapshot")
    if any(key not in result for key in required):
        result.update(passed=False, validation_complete=False,
                      validation_error="missing phase snapshot")
        return
    before, panel, after = result["before"], result["panel_snapshot"], result["after"]
    plan = result["expected"]
    result["refused_diff"] = compare(before, result["refused_snapshot"], refused=True)
    result["panel_diff"] = compare(before, panel, plan["panel_package_paths"], panel_only=True)
    result["diff"] = compare(before, after, plan["package_paths"])
    result["rerun_diff"] = compare(after, result["rerun_snapshot"], refused=True)
    result["preserved_paths"] = surviving_paths(before, after, MUST_SURVIVE)
    result["panel_preserved_paths"] = surviving_paths(before, panel, MUST_SURVIVE)
    result["foreign_after_panel"] = foreign_survives(before, panel, result["foreign_container_id"])
    result["foreign_after_purge"] = foreign_survives(before, after, result["foreign_container_id"])
    result["foreign_after_rerun"] = foreign_survives(before, result["rerun_snapshot"], result["foreign_container_id"])
    result["remaining_panel_paths"] = remaining_paths(before, panel, (*PANEL_PATHS, "/usr/bin/halvo"))
    result["remaining_owned_paths"] = remaining_paths(before, after, (*PANEL_PATHS, *NODE_PATHS,
                                                                    "/usr/bin/halvo", "/usr/bin/halvod"))
    result["database_removed"] = "halvo" not in after["databases"]
    result["roles_removed"] = not any(value.split("|")[0] in (
        "halvo", "halvo_owner", "halvo_activity_owner", "halvo_maintenance") for value in after["roles"])
    result["rerun_quiet"] = quiet_reruns(result["steps"])
    result["validation_complete"] = True
    result["passed"] = (
        result["steps"][0]["exit"] == 1 and all(step["exit"] == 0 for step in result["steps"][1:]) and
        all(not result[key]["unexpected"] for key in ("refused_diff", "panel_diff", "diff", "rerun_diff")) and
        all(result["preserved_paths"].values()) and all(result["panel_preserved_paths"].values()) and
        all(result[key] for key in ("foreign_after_panel", "foreign_after_purge", "foreign_after_rerun",
                                   "database_removed", "roles_removed", "rerun_quiet", "outside_survived",
                                   "inside_unmounted", "fixture_contents_survived")) and
        not result["remaining_panel_paths"] and not result["remaining_owned_paths"])


def host_run():
    if os.geteuid() != 0:
        raise RuntimeError("root required")
    if FIXTURE.exists() or Path(OUTSIDE).exists() or Path(INSIDE).exists():
        raise RuntimeError("fixture already exists; inspect before retrying")
    # Keep copies because dpkg removes both installed executables.
    FIXTURE.mkdir(mode=0o700)
    for binary in ("halvo", "halvod"):
        shutil.copy2("/usr/bin/" + binary, FIXTURE / binary)
    for path, text in FIXTURE_FILES.items():
        file = Path(path)
        file.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
        descriptor = os.open(file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "w", encoding="utf-8") as target:
            target.write(text)
    source = FIXTURE / "source"
    source.mkdir()
    sentinel = source / "sentinel"
    sentinel.write_text("outside data must survive\n")
    for target in (INSIDE, OUTSIDE):
        Path(target).mkdir(parents=True)
        command(["mount", "--bind", str(source), target])
    panel_packages = command(["dpkg-query", "-L", "halvo"]).stdout.splitlines()
    packages = panel_packages + command(["dpkg-query", "-L", "halvod"]).stdout.splitlines()
    foreign = command(["docker", "run", "--pull", "never", "-d", "--name", FOREIGN_NAME,
                       "--label", "task0331.foreign=true", "--network", "bridge", "--entrypoint", "/bin/sh",
                       "ghcr.io/pelican-eggs/installers:alpine", "-c", "exec sleep 86400"]).stdout.strip()
    result = {"schema_version": 2, "started": datetime.now(timezone.utc).isoformat(), "steps": [],
              "foreign_container_id": foreign,
              "expected": {"owned_paths": (*PANEL_PATHS, *NODE_PATHS), "package_paths": packages,
                           "panel_package_paths": panel_packages, "must_survive": MUST_SURVIVE,
                           "unit_links": UNIT_LINKS, "service_mounts": SERVICE_MOUNTS,
                           "kept": "users/groups; egg images; PostgreSQL/Docker; outside bind source and mount"}}
    before = snapshot(packages)
    result["before"] = before
    if not all(surviving_paths(before, before, MUST_SURVIVE).values()) or not foreign_survives(before, before, foreign):
        result.update(passed=False, failure="survivor fixture precondition failed")
        return result

    def step(name, binary, confirmation):
        started = time.monotonic()
        value = command([str(FIXTURE / binary), "uninstall", "--purge"],
                        confirmation, check=False)
        row = {"name": name, "exit": value.returncode,
               "seconds": round(time.monotonic() - started, 3),
               "stdout": value.stdout, "stderr": value.stderr}
        result["steps"].append(row)
        return row

    refused = step("node-first refused", "halvod", "purge\n")
    result["refused_snapshot"] = snapshot(packages)
    result["refused_diff"] = compare(before, result["refused_snapshot"], refused=True)
    # Refusal failure must not continue into destructive actions.
    if refused["exit"] != 1 or result["refused_diff"]["unexpected"]:
        result["failure"] = "node-first refusal changed the host or returned an unexpected status"
        return result
    step("panel purge", "halvo", "delete everything\n")
    result["panel_snapshot"] = snapshot(packages)
    result["panel_diff"] = compare(before, result["panel_snapshot"], panel_packages, panel_only=True)
    if result["panel_diff"]["unexpected"]:
        result.update(passed=False, failure="panel purge changed resources outside its panel-only plan")
        return result
    step("node purge", "halvod", "purge\n")
    result["after"] = snapshot(packages)
    result["outside_survived"] = (
        Path(OUTSIDE, "sentinel").exists() and sentinel.exists() and
        Path(OUTSIDE, "sentinel").read_text() == "outside data must survive\n" and
        sentinel.read_text() == "outside data must survive\n" and
        command(["mountpoint", "-q", OUTSIDE], check=False).returncode == 0)
    result["inside_unmounted"] = command(["mountpoint", "-q", INSIDE], check=False).returncode != 0
    result["fixture_contents_survived"] = all(
        Path(path).exists() and Path(path).read_text() == text for path, text in FIXTURE_FILES.items())
    step("panel re-run", "halvo", "")
    step("node re-run", "halvod", "")
    result["rerun_snapshot"] = snapshot(packages)
    # Leave fixtures and copied binaries for inspection; cleanup is separate.
    validate_record(result)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group(required=True)
    action.add_argument("--allow-wipe", action="store_true")
    action.add_argument("--recheck", type=Path, help="validate saved .json or .json.gz evidence without connecting to a host")
    parser.add_argument("--target", help="explicitly authorized root@host")
    parser.add_argument("--ssh-key", type=Path)
    parser.add_argument("--output", type=Path, required=True, help="JSON destination in a private evidence directory")
    args = parser.parse_args()
    if args.recheck:
        if args.recheck.resolve() == args.output.resolve():
            parser.error("--recheck must preserve the original file; choose a different --output")
        result = read_snapshot(args.recheck)
        result["original_passed"] = result.get("passed", False)
        result["rechecked_from"] = args.recheck.name
        validate_record(result)
    else:
        if not args.target or not args.target.startswith("root@") or not args.ssh_key:
            parser.error("--allow-wipe requires --target root@host and --ssh-key")
        source = Path(__file__).read_text()
        script = "set -eu\npython3 -c " + shlex.quote("__name__ = 'halvo_purge_remote'\n" + source +
                 "\nprint(json.dumps(host_run(), sort_keys=True))\n") + "\n"
        value = command(["ssh", "-i", str(args.ssh_key.expanduser()), "-o",
                         "IdentitiesOnly=yes", args.target, "bash -s"], script)
        result = json.loads(value.stdout)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
    print(f"Evidence: {args.output}; passed={result.get('passed', False)}")
    return 0 if result.get("passed") else 1


if __name__ == "__main__":
    sys.exit(main())

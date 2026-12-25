#!/usr/bin/env python3
"""SPEC-0015 D16/D24/D29 upgrade gate (ADR-0049). Run as root under the VM flock.

Start points are published versions only (test/upgrade/start-points.txt).
Before the first one exists the gate records that and runs the upgrade path
between two locally built candidates: the test-key candidate → candidate+1
self-update and both rollbacks of the SPEC-0012 scenario.
"""

import argparse
import datetime
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import socket
import subprocess
import sys
import tarfile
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
PACKAGE = "github.com/halvo/halvo/test/upgrade"
POSTGRES = "postgres:18.6-alpine"
SERVER = "srv_00000000000000000000000001"
NODE = "node_00000000000000000000000001"
# A published version whose own binary cannot be upgraded in place, keyed
# by its commit, with the expected diagnostic. Every entry is a reviewed
# release decision (the release notes name it); none exists. Unknown
# failures (including network, disk and runner failures) must fail the gate
# until their cause has been inspected, never silently become unsupported.
REINSTALL_REQUIRED = {}

# A published version: v + SemVer 2.0.0 without build metadata.
VERSION = re.compile(r"v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?")


def start_points(path):
    """Published versions as (tag, commit); an empty list is valid.

    Only published releases are start points (report D C7, ADR-0049): the
    dev-build integration merges of the private history are not, and the
    operator guide tells pre-1.0 test-build users to reinstall.
    """
    points = []
    for line in path.read_text().splitlines():
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split()
        if len(fields) != 2 or not VERSION.fullmatch(fields[0]) or not re.fullmatch(r"[0-9a-f]{40}", fields[1]):
            raise ValueError(f"invalid start point (want a published vX.Y.Z[-pre] and its full commit): {line}")
        if fields[0] in [p[0] for p in points] or fields[1] in [p[1] for p in points]:
            raise ValueError(f"duplicate start point: {line}")
        points.append(tuple(fields))
    return points


def utc():
    return datetime.datetime.now(datetime.timezone.utc).isoformat().replace("+00:00", "Z")


def migration_phases(source):
    """Persisted daemon journal step names must never disappear or change."""
    match = re.search(r"// Phases[^\n]*\nconst \((.*?)\n\)", source, re.S)
    if not match:
        raise ValueError("daemon migration phase declaration not found")
    return dict(re.findall(r'\b(\w+)\s*=\s*"([^"]+)"', match[1]))


class Gate:
    def __init__(self, work):
        self.work = work
        self.log = work / "upgrade.log"
        self.rows = []
        self.results = []
        self.commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        self.started = utc()

    def run(self, args, *, cwd=ROOT, env=None, data=None, check=True, timeout=1800):
        # No credential-bearing arguments; PostgreSQL uses loopback trust in
        # its isolated container, and the test user's password uses stdin.
        with self.log.open("a") as log:
            log.write(f"\n$ {shlex.join(map(str, args))}\n")
            log.flush()
            result = subprocess.run(list(map(str, args)), cwd=cwd, env=env, input=data,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                    text=True, timeout=timeout, check=False)
            log.write(result.stdout)
            log.write(f"\nexit code: {result.returncode}\n")
        if check and result.returncode:
            raise RuntimeError(f"{args[0]} exited {result.returncode}; see {self.log}")
        return result

    def record(self, name, status):
        # Scenario assertions use the same machine-readable event shape as
        # go test -json. D24 results are derived from these and Go's events.
        event = {"Package": PACKAGE, "Test": name, "Action": status}
        line = json.dumps(event)
        with self.log.open("a") as log:
            log.write(line + "\n")
        self.results.append((event["Package"], event["Test"], event["Action"]))
        print(line, flush=True)

    def go_tests(self, args, *, required=None):
        start = len(self.results)
        result = self.run(["go", "test", "-json", "-count=1", "-race", "-p", "1", "-timeout", "20m", *args], check=False)
        for line in result.stdout.splitlines():
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                continue
            if event.get("Test") and event.get("Action") in ("pass", "fail", "skip"):
                self.results.append((event["Package"], event["Test"], event["Action"]))
        if result.returncode:
            raise RuntimeError(f"Go upgrade tests exited {result.returncode}")
        if required is not None:
            statuses = [status for package, test, status in self.results[start:]
                        if package == PACKAGE and test == required]
            if statuses != ["pass"]:
                raise RuntimeError(f"{required} must run and pass; got {statuses}")

    def archive(self, commit, dest):
        dest.mkdir()
        self.run(["git", "archive", "--format=tar", "--output", self.work / "source.tar", commit])
        with tarfile.open(self.work / "source.tar") as source:
            source.extractall(dest, filter="data")
        # task build uses git clean on ignored build output, even though
        # this is an archive of an immutable merge commit, not a checkout.
        self.run(["git", "init", "-q", dest])

    def published(self, label, commit, candidate_fixture):
        name = label
        print(f"start: {label} {commit}", flush=True)
        # A published version is a release tag (ADR-0024) on the candidate's
        # history. The local clone must have the tag; never trust the list.
        tagged = self.run(["git", "rev-parse", "--verify", "--quiet", f"refs/tags/{label}^{{commit}}"], check=False).stdout.strip()
        if tagged != commit:
            raise RuntimeError(f"{label}: release tag missing or not at {commit} (fetch the tags first)")
        self.run(["git", "merge-base", "--is-ancestor", commit, self.commit])
        self.run(["git", "diff", "--diff-filter=MD", f"{commit}..{self.commit}", "--",
                  "internal/panel/migrations", "internal/daemon/migrate"])
        # Coordinator correction 2026-11-27: source/test edits do not
        # rewrite an applied migration. Keep the complete diff in the log,
        # enforce immutable SQL files and persisted daemon phase values.
        sql_diff = self.run(["git", "diff", "--name-only", "--diff-filter=MD", f"{commit}..{self.commit}", "--",
                             "internal/panel/migrations/*.sql", "internal/daemon/migrate/*.sql"]).stdout
        if sql_diff:
            raise RuntimeError(f"{label}: published SQL migration changed: {sql_diff}")
        old_migration = self.run(["git", "show", f"{commit}:internal/daemon/migrate/migrate.go"], check=False)
        if old_migration.returncode == 0:
            old_phases = migration_phases(old_migration.stdout)
            current_phases = migration_phases((ROOT / "internal/daemon/migrate/migrate.go").read_text())
            if not old_phases or any(current_phases.get(k) != v for k, v in old_phases.items()):
                raise RuntimeError(f"{label}: published daemon journal step removed or changed")
        self.record(f"ExpandOnly/{name}", "pass")
        source = self.work / name
        self.archive(commit, source)
        # Historical build failures are an explicit unsupported start, not
        # permission to patch old source, replace its lockfile or skip checks.
        reason = ""
        for cmd in (["pnpm", "install", "--frozen-lockfile"],
                    ["task", "build", f"VERSION={label}", f"COMMIT={commit}"]):
            res = self.run(cmd, cwd=source, check=False)
            if res.returncode:
                diagnostic = " ".join(res.stdout.splitlines()[-12:])[-1500:]
                reason = f"published {shlex.join(cmd)} exited {res.returncode}: {diagnostic}"
                break
        if reason:
            self.unsupported(label, commit, reason)
            return
        state = self.work / (name + "-state")
        state.mkdir(mode=0o700)
        # Same small helper linked to EACH start point's actual store.
        helper = source / "test/upgrade/fixture"
        helper.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(ROOT / "test/upgrade/fixture/main.go", helper / "main.go")
        self.run(["go", "build", "-o", state / "fixture", "./test/upgrade/fixture"], cwd=source)
        daemon = state / "daemon"
        self.run([state / "fixture", "write", daemon], cwd=source)
        backup = state / "server-backup.tar"
        with tarfile.open(backup, "w") as archive:
            archive.add(daemon / "servers", arcname="servers")
        backup_hash = hashlib.sha256(backup.read_bytes()).hexdigest()
        container = "halvo-upgrade-" + secrets.token_hex(6)
        self.run(["docker", "run", "--detach", "--rm", "--name", container,
                  "--publish", "127.0.0.1::5432", "--env", "POSTGRES_HOST_AUTH_METHOD=trust",
                  POSTGRES])
        try:
            self.run(["docker", "exec", container, "sh", "-c",
                      "for i in $(seq 1 120); do pg_isready -h 127.0.0.1 -U postgres >/dev/null && exit 0; sleep 1; done; exit 1"])
            port = self.run(["docker", "port", container, "5432/tcp"]).stdout.strip().split(":")[-1]
            env = dict(os.environ, HALVO_DATABASE_URL=f"postgres://postgres@127.0.0.1:{port}/postgres?sslmode=disable",
                       HALVO_MASTER_KEY_FILE=str(state / "master.key"))
            old = source / "bin/halvo"
            res = self.run([old, "migrate", "--dev"], env=env, check=False)
            if res.returncode:
                diagnostic = " ".join(res.stdout.splitlines()[-8:])[-1500:]
                self.unsupported(label, commit, f"published halvo migrate --dev exited {res.returncode}: {diagnostic}")
                return
            self.run([old, "user", "create", "--username", "upgrade-user", "--email", "upgrade@example.test", "--root-admin", "--dev"],
                     env=env, data=secrets.token_hex(24) + "\n")
            self.sql(container, FIXTURE_SQL)
            backups = self.sql(container, "SELECT to_regclass('backups.backups') IS NOT NULL;").strip() == "t"
            if backups:
                self.sql(container, BACKUP_SQL)
            before = self.snapshot(container, backups)
            # Normal operator path: panel first; halvo migrate uses its own
            # embedded migrations and upgrades the existing schema in place.
            self.run([ROOT / "bin/halvo", "migrate", "--dev"], env=env)
            self.run([ROOT / "bin/halvo", "migrate", "--dev"], env=env)
            if self.snapshot(container, backups) != before:
                raise RuntimeError(f"{label}: panel fixture changed after migration")
            # Opening the old daemon DB through the candidate is the same
            # schema initialization run uses; opening twice proves restart.
            for _ in range(2):
                self.run([candidate_fixture, "read", daemon])
            if hashlib.sha256(backup.read_bytes()).hexdigest() != backup_hash:
                raise RuntimeError(f"{label}: backup bytes changed")
            with tarfile.open(backup) as archive:
                member = archive.extractfile(f"servers/{SERVER}/data/server.properties")
                if member is None or member.read() != b"motd=Upgrade fixture\n":
                    raise RuntimeError(f"{label}: backup is not restorable")
            self.rows.append((label, commit, "upgraded", "Users, node, server, signing public key, daemon store and files retained; "
                              + ("backup metadata and archive retained." if backups else "backup archive retained; backup schema did not exist yet.")))
            self.record(f"Published/{name}", "pass")
        finally:
            self.run(["docker", "rm", "--force", container], check=False)

    def sql(self, container, query):
        return self.run(["docker", "exec", "--interactive", container, "psql", "-X", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", "postgres"], data=query).stdout

    def snapshot(self, container, backups):
        result = self.sql(container, SNAPSHOT_SQL)
        if backups:
            result += self.sql(container, "SELECT id,server_id,name,state,snapshot_id,total_bytes,files FROM backups.backups ORDER BY id;")
        return result

    def unsupported(self, label, commit, reason):
        if commit not in REINSTALL_REQUIRED or REINSTALL_REQUIRED[commit] not in reason:
            raise RuntimeError(f"{label}: unclassified published-version failure: {reason}")
        self.rows.append((label, commit, "reinstall required", reason + "; inspect the full log for the original diagnostic. "
                          "Reinstall discards panel users, node identities, server metadata and backup catalog; export server files and backup archives first."))
        self.record("ReinstallRequired/" + label, "pass")

    def no_published_start(self):
        # Before the first published version (v1.0.0-beta.1) there is no
        # start point. The record says so; the candidate → candidate+1
        # self-update and both rollbacks still run between local builds.
        self.rows.append(("none", "-", "no published start point",
                          "No published version exists yet (test/upgrade/start-points.txt lists none). "
                          "The upgrade path ran between two locally built candidates: test-key 0.90.0 → 0.90.1 "
                          "self-update, then the broken 0.90.2 panel and daemon rollback."))
        self.record("NoPublishedStartPoint", "pass")

    def summary(self):
        if any(row[0] == "none" for row in self.rows):
            return "no published start point exists yet; upgrade path between two locally built candidates"
        return f"{len(self.rows)} published start points classified"

    def evidence(self, code):
        dest, private = evidence_dir(ROOT, "upgrade")
        if not private:
            print(f"internal notes not present: upgrade evidence skipped (record written to {dest})", flush=True)
        dest.mkdir(parents=True, exist_ok=True)
        stem = self.started.replace(":", "").replace(".", "-") + "-" + self.commit[:12]
        results = dest / (stem + ".results.tsv")
        results.write_text("".join("\t".join(row) + "\n" for row in self.results))
        log = self.log.read_bytes()
        setup = self.work / "self-update/artifacts/upgrade-setup.json"
        measurement = json.loads(setup.read_text()) if setup.exists() else {}
        panel = measurement.get("install_to_panel") or "not completed"
        elapsed = measurement.get("install_to_paper") or "not completed"
        report = (f"# Upgrade evidence\n\n- Commit: `{self.commit}`\n- Host: `{socket.gethostname()}` (linux)\n"
                  f"- Command: `task test:upgrade WORK={self.work}`\n- Start (UTC): {self.started}\n- End (UTC): {utc()}\n"
                  f"- Exit code: {code}\n- Summary: {self.summary()}; candidate self-update and rollback {'passed' if code == 0 else 'not fully passed'}.\n"
                  f"- Log SHA-256: `{hashlib.sha256(log).hexdigest()}`\n- Full log: `{self.log}` (retained on the runner)\n"
                  f"- Scope: SPEC-0015 AC-07 upgrade only; SPEC-0012 AC-09 is not claimed.\n"
                  f"- Setup prerequisite: install → usable panel {panel}; install → Paper TCP connected {elapsed}; the separate nested-VM gate retains its hard 120s panel limit and 900s Paper regression ceiling. The RC VPS records the separate nonblocking 300s Paper target (SPEC-0012 D60).\n"
                  f"- Prior setup spread: 7–11.5 minutes under VM load, reported by the coordinator (not measurements from this run).\n"
                  f"- Results: [{results.name}]({results.name})\n\n## Start points\n\n| Published version | Commit | Result | Evidence / data loss |\n|---|---|---|---|\n")
        for row in self.rows:
            report += "| " + " | ".join(v.replace("|", "\\|").replace("\n", " ") for v in row) + " |\n"
        report += ("\n## Log tail (at most 2,000 lines)\n\n"
                   "Rendered tabs are expanded and trailing whitespace is omitted; the SHA-256 above covers the unchanged full log bytes.\n\n")
        lines = [line.expandtabs(8).rstrip() for line in log.decode(errors="replace").splitlines()[-2000:]]
        report += "\n".join("    " + line if line else "" for line in lines) + "\n"
        (dest / (stem + ".md")).write_text(report)
        print(f"evidence: {dest / (stem + '.md')}", flush=True)


FIXTURE_SQL = f"""
INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
VALUES('{NODE}','upgrade-node','https://upgrade.example.test',0,0,now());
INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
SELECT '{SERVER}','Upgrade server','{NODE}',id,'halvo-test-server',128,100,256,1,'ready','offline',1,now()
FROM auth.users WHERE username='upgrade-user';
"""

BACKUP_SQL = f"""
INSERT INTO backups.targets(id,name,kind,created_at) VALUES('bkt_00000000000000000000000001','Upgrade target','node_local',now());
INSERT INTO backups.repositories(id,server_id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at)
VALUES('brp_00000000000000000000000001','{SERVER}','{SERVER}','Upgrade server','bkt_00000000000000000000000001','{NODE}','upgrade',decode(repeat('00',32),'hex'),'upgrade',decode('00','hex'),'ready',1073741824,now());
INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,total_bytes,files,created_at,finished_at)
VALUES('bkp_00000000000000000000000001','brp_00000000000000000000000001','{SERVER}','Upgrade backup','succeeded',repeat('a',64),21,1,now(),now());
"""

SNAPSHOT_SQL = f"""
SELECT id,username,email,root_admin FROM auth.users WHERE username='upgrade-user';
SELECT id,name,public_url,enrollment_epoch FROM infra.nodes WHERE id='{NODE}';
SELECT id,name,node_id,owner_id,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state FROM servers.servers WHERE id='{SERVER}';
SELECT kid,encode(public_key,'hex') FROM platform.signing_keys ORDER BY kid;
"""


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--work", type=Path, required=True)
    args = parser.parse_args()
    if sys.platform != "linux" or os.geteuid() != 0:
        parser.error("run as root on halvo-test under /var/lock/halvo-vm.lock")
    # Verify an inherited lock, never acquire a second flock and deadlock
    # against the caller. A separate open file description must be busy.
    with open("/var/lock/halvo-vm.lock", "rb") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            parser.error("caller must hold the halvo-test VM flock")
        try:
            if os.fstat(9).st_ino != os.fstat(lock.fileno()).st_ino or os.fstat(9).st_dev != os.fstat(lock.fileno()).st_dev:
                parser.error("fd 9 must refer to the halvo-test VM lock")
            # A no-op for the caller's already-locked open file description;
            # fails if another process owns the lock on a different one.
            fcntl.flock(9, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError:
            parser.error("caller must inherit its own VM lock on fd 9")
    work = args.work.resolve()
    if work == ROOT or ROOT in work.parents or work.exists():
        parser.error("WORK must be a new directory outside the repository")
    if subprocess.check_output(["git", "status", "--porcelain", "--untracked-files=no"], cwd=ROOT, text=True):
        parser.error("commit tracked changes before collecting candidate evidence")
    work.mkdir(parents=True, mode=0o700)
    # halvo-test's /tmp is a small tmpfs. Keep compiler and testfs scratch
    # on the caller-selected work filesystem, including the nested builder.
    scratch = work / "tmp"
    scratch.mkdir(mode=0o700)
    os.environ["TMPDIR"] = str(scratch)
    gate = Gate(work)
    code = 1
    try:
        points = start_points(ROOT / "test/upgrade/start-points.txt")
        gate.run(["pnpm", "install", "--frozen-lockfile"])
        gate.run(["task", "build"])
        fixture = work / "candidate-fixture"
        gate.run(["go", "build", "-o", fixture, "./test/upgrade/fixture"])
        for label, commit in points:
            gate.published(label, commit, fixture)
        if not points:
            gate.no_published_start()
        gate.go_tests(["./test/upgrade"], required="TestOldDaemonRefusedUntilUpgraded")
        gate.go_tests(["-tags", "halvo_root", "./internal/daemon/migrate"])
        # Reuse the shipped SPEC-0012 scenario: three test-key releases of
        # THIS candidate, panel/node update and broken-release rollback,
        # while a real Paper container's StartedAt remains unchanged.
        # The shared fresh-VM builder clears GOFLAGS for its reproducible
        # builds. A run-local launcher keeps the VM's mandatory -p=1 even
        # for those invocations, without changing that shared test script.
        tools = work / "tools"
        tools.mkdir()
        go = shutil.which("go")
        if go is None:
            raise RuntimeError("go is missing")
        wrapper = tools / "go"
        wrapper.write_text("#!/bin/sh\nexport GOFLAGS=-p=1\nexec " + shlex.quote(go) + ' "$@"\n')
        wrapper.chmod(0o700)
        build_env = dict(os.environ, PATH=str(tools) + os.pathsep + os.environ["PATH"])
        vm_work = work / "self-update"
        gate.run(["bash", "test/install/fresh-vm.sh", "build", vm_work], env=build_env, timeout=10800)
        driver = vm_work / "bin/freshvm"
        real_driver = driver.with_name("freshvm.real")
        driver.rename(real_driver)
        python = shutil.which("python3")
        if python is None:
            raise RuntimeError("python3 is missing")
        driver.write_text("#!/bin/sh\nexec " + shlex.join([python, str(ROOT / "test/upgrade/flow_adapter.py"), str(real_driver)]) + ' "$@"\n')
        driver.chmod(0o700)
        gate.run(["bash", "test/install/fresh-vm.sh", "run", vm_work], env=build_env, timeout=10800)
        gate.record("CandidateSelfUpdateAndRollback", "pass")
        code = 0
    except (RuntimeError, ValueError, OSError, subprocess.TimeoutExpired) as err:
        with gate.log.open("a") as log:
            log.write(f"\nFAILED: {err}\n")
        gate.record("UpgradeGate", "fail")
        print(err, file=sys.stderr)
    finally:
        gate.evidence(code)
    return code


if __name__ == "__main__":
    sys.exit(main())

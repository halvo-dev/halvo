import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { it } from "node:test";
import { internalFile, internalPath, notPresent } from "./internal-notes.ts";
import { REPO_ROOT } from "./run-state.ts";
import { assertSelfHostedGoCachePolicy } from "./ci-test-plan.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
// The runner provisioning and its notes are maintainer notes (TASK-0324):
// read at the root or under the internal notes, skipped without them.
const RUNNER_DIR = internalPath("deploy/ci-runner");
const RUNNER_SKIP = RUNNER_DIR === undefined ? notPresent("deploy/ci-runner") : false;
// The test VPS's name and address come from the private host list, so the
// public tree does not name them.
const VPS_NAMES = new RegExp(
  ["halvo-vps", ...internalFile("scripts/split/internal-hosts.txt").text.split("\n")]
    .map((l) => l.trim())
    .filter((l) => l !== "" && !l.startsWith("#") && /^[0-9.]+$|^halvo-vps$/.test(l))
    .map((l) => l.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
    .join("|"),
);
const readPrivate = (path: string) => {
  const p = internalPath(path);
  assert.ok(p !== undefined, `${path} is not present`);
  return readFileSync(p, "utf8");
};
// Some scratch hooks use /usr/bin:/bin, while macOS installs GNU coreutils
// outside those directories. Exercise the real timeout executable on both OSes.
const installHookTimeout = (bin: string) => {
  const timeout = (process.env.PATH ?? "").split(delimiter).map((dir) => join(dir, "timeout")).find(existsSync);
  assert.ok(timeout, "GNU coreutils timeout is required for the runner hook tests");
  symlinkSync(timeout, join(bin, "timeout"));
};
const switchExpression = `\${{ fromJSON(vars.HALVO_LINUX_RUNNER || '"ubuntu-24.04"') }}`;
const rootSwitchExpression = `\${{ fromJSON(vars.HALVO_ROOT_RUNNER || '"ubuntu-24.04"') }}`;
// TASK-0238 AC-02, TASK-0247 AC-03: every job halvo-ci cannot run (amd64
// fixtures, loop devices, AppArmor) follows the second switch to the Lima VM
// halvo-root on the Mac.
const rootJobs = new Set([
  "restic-daemon-root",
  "daemon-root",
  "dbhost",
  "e2e-sched-db",
  "install-scripts",
  "e2e-backups",
  "e2e-activity",
  "e2e-auth",
  "e2e-admin",
  "e2e-transfers",
  "e2e-network",
  "e2e-parity",
  "e2e-eggs",
  // TASK-0264 AC-03: the deterministic suites delete their servers per
  // project (harness/cleanup.ts) and fit the VM's 6 GiB node.
  "e2e",
  "e2e-tiers",
]);
// TASK-0238 AC-02: the KVM job keeps a GitHub host, and so do the jobs whose
// privileged container shares the kernel of the runner (TASK-0705) or that takes
// over the machine (TASK-0771).
const hosted = new Set(["fresh-vm", "rootless", "rootless-install", "daemon-image"]);
// TASK-0325: the GitHub-hosted required check that fails a pull request from
// a fork, whose self-hosted jobs the guard below skips.
const forkGate = "in-repo";
const forkGuard =
  "(github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)";

// TASK-0209 AC-02, AC-05 and TASK-0238 AC-02: each job follows one of two
// reversible repository variables, including future CI jobs; only the jobs in
// `hosted` keep an explicit GitHub host (TASK-0264 AC-03).
it("routes jobs through the two runner switches and keeps only the named jobs hosted", () => {
  const seenRoot = new Set<string>();
  const seenHosted = new Set<string>();
  let seenGate = false;
  for (const file of ["ci.yml", "e2e-eggs.yml", "release-gates.yml"]) {
    const workflow = read(`.github/workflows/${file}`);
    // TASK-0627 AC-05: a full run on main always finishes; only a run of a
    // pull request is cancelled by its successor. e2e-eggs.yml has no push
    // trigger and cancels as before.
    // A re-run outside a pull request is alone in its group, so it cannot
    // replace the waiting run of a newer commit.
    const [group, cancel] =
      file === "e2e-eggs.yml"
        ? ["${{ github.ref }}", "true"]
        : [
            "${{ (github.event_name == 'pull_request' || github.run_attempt == 1) && github.ref || github.run_id }}",
            "${{ github.event_name == 'pull_request' }}",
          ];
    assert.deepEqual(
      /\nconcurrency:\n {2}group: (.+)\n {2}cancel-in-progress: (.+)\n/.exec(workflow)?.slice(1),
      [`${file.replace(".yml", "")}-${group}`, cancel],
      `${file}: concurrency`,
    );
    const jobs = workflow.slice(workflow.indexOf("\njobs:\n")).split(/^ {2}(?=[\w-]+:\n)/m);
    for (const job of jobs) {
      const name = /^([\w-]+):\n/.exec(job)?.[1];
      if (name === undefined) continue;
      const runner = /^ {4}runs-on: (.+)$/m.exec(job)?.[1];
      const condition = /^ {4}if: (.+)$/m.exec(job)?.[1] ?? "";
      if (runner !== "ubuntu-24.04") {
        // Task: TASK-0325 AC-01
        assert.ok(condition.startsWith(forkGuard), `${file}: ${name} runs fork code on a self-hosted runner`);
      }
      if (name === forkGate) {
        seenGate = true;
        assert.equal(runner, "ubuntu-24.04", name);
        assert.match(job, /^ {4}permissions: \{\}$/m);
        assert.doesNotMatch(job, /actions\/checkout/);
      } else if (rootJobs.has(name)) {
        seenRoot.add(name);
        assert.equal(runner, rootSwitchExpression, `${file}: ${name}`);
        assert.match(job, /# TASK-0247:/);
        assert.doesNotMatch(job, /halvo-vps/);
      } else if (hosted.has(name)) {
        seenHosted.add(name);
        assert.equal(runner, "ubuntu-24.04", name);
        assert.match(job, /# TASK-(0247|0705|0771):/);
      } else {
        assert.equal(runner, switchExpression, `${file}: ${name}`);
      }
    }
  }
  assert.deepEqual(seenRoot, rootJobs);
  assert.deepEqual(seenHosted, hosted);
  assert.ok(seenGate, `ci.yml has no ${forkGate} job`);
  // Persistent root-capable jobs must never precede an OIDC/write-token
  // release job on the same machine (SPEC-0012 D32).
  assert.doesNotMatch(
    read(".github/workflows/release.yml"),
    /HALVO_LINUX_RUNNER|HALVO_ROOT_RUNNER|halvo-orb|halvo-root|halvo-vps/,
  );
});

// TASK-0238 AC-02: no host of either switch has /dev/kvm, so the fresh-VM job
// runs only on demand or for a release candidate; the D24 evidence from
// halvo-test is the per-commit proof (TASK-0214).
it("runs the fresh-VM job only on workflow_dispatch or for a release candidate tag", () => {
  const ci = read(".github/workflows/ci.yml");
  const on = ci.slice(ci.indexOf("\non:\n"), ci.indexOf("\npermissions:"));
  assert.match(on, /\n {2}workflow_dispatch:\n/);
  assert.match(on, /\n {4}tags: \["v\*-rc\.\*"\]\n/);
  const job = ci.slice(ci.indexOf("\n  fresh-vm:\n"), ci.indexOf("\n  scope:\n"));
  assert.match(
    job,
    /\n {4}if: github\.event_name == 'workflow_dispatch' \|\| \(github\.ref_type == 'tag' && contains\(github\.ref_name, '-rc\.'\)\)\n/,
  );
  const coverage = ci.slice(ci.indexOf("\n  ac-coverage:\n"));
  assert.doesNotMatch(/needs: \[(.*)\]/.exec(coverage)?.[1] ?? "", /fresh-vm/);
});

// TASK-0209 AC-01, AC-03, AC-04: regressions in the host boundary and token
// transport are caught before these scripts are ever run against a machine.
it("requires isolated arm64 Ubuntu and transports registration credentials only on stdin", { skip: RUNNER_SKIP }, () => {
  const setup = readPrivate("deploy/ci-runner/setup.sh");
  assert.match(setup, /--isolated --isolate-network --arch arm64/);
  assert.match(setup, /ubuntu:24\.04 halvo-ci/);
  assert.match(setup, /\.record.config.isolated == true/);
  assert.match(setup, /\.record.config.isolate_network == true/);
  assert.match(setup, /\.record.config.forward_ssh_agent == false/);
  assert.match(setup, /test -z "\$\(orb config get machine.halvo-ci.mounts\)"/);
  const register = readPrivate("deploy/ci-runner/register.sh");
  assert.match(register, /registration-token --jq .token \|\n {2}orb -m halvo-ci/);
  assert.match(register, /IFS= read -r ACTIONS_RUNNER_INPUT_TOKEN/);
  assert.match(register, /unset ACTIONS_RUNNER_INPUT_TOKEN/);
  assert.doesNotMatch(register, /--token\b|tee\b/);
  assert.match(register, /--labels halvo-orb.*--disableupdate/);
  const provision = readPrivate("deploy/ci-runner/provision.sh");
  assert.match(provision, /version=2\.338\.2/);
  assert.match(provision, /checksum=[a-f0-9]{64}\n/);
  assert.ok(provision.indexOf("sha256sum -c -") < provision.indexOf("tar -xzf"));
  assert.match(provision, /https:\/\/download.docker.com\/linux\/ubuntu/);
  assert.match(provision, /Signed-By: \/etc\/apt\/keyrings\/docker.asc/);
  assert.match(provision, /ge 29\.4\.3/);
  // TASK-0247 AC-01, AC-02: one provisioning for both arm64 hosts, keyed by
  // host name, with the official arm64 runner checksum.
  assert.match(provision, /halvo-ci\)\n {4}arch=arm64 suite=noble runner_arch=arm64 /);
  assert.match(provision, /lima-halvo-root\)\n {4}arch=arm64 suite=noble runner_arch=arm64 /);
  assert.equal(new Set(provision.match(/checksum=[a-f0-9]{64}\n/g)).size, 1);
  assert.match(provision, /actions-runner-linux-\$\{runner_arch\}-\$\{version\}\.tar\.gz/);
  assert.match(provision, /if \[ "\$\(hostname\)" = lima-halvo-root \]; then\n {2}bash \.\/root-vm\.sh\nfi/);
  // TASK-0247 AC-01: a full vz VM with its own kernel, no Mac mounts, no port
  // forwarding, no SSH agent, no host loopback, Rosetta for linux/amd64.
  const lima = readPrivate("deploy/ci-runner/lima.yaml");
  for (const line of [
    /^vmType: vz$/m,
    /^arch: aarch64$/m,
    /^cpus: 4$/m,
    /^memory: 6GiB$/m,
    /^disk: 60GiB$/m,
    /^plain: true$/m,
    /^mounts: \[\]$/m,
    /^ {2}forwardAgent: false$/m,
    /^ {2}loadDotSSHPubKeys: false$/m,
    /^ {2}hostLoopback: false$/m,
    /^propagateProxyEnv: false$/m,
    /rosetta:\n(?: {6}#.*\n)* {6}enabled: true\n {6}binfmt: true/,
    /ubuntu-24\.04-server-cloudimg-arm64\.img"\n {4}arch: aarch64\n {4}digest: "sha256:[a-f0-9]{64}"/,
  ]) {
    assert.match(lima, line);
  }
  const setupRoot = readPrivate("deploy/ci-runner/setup-root.sh");
  assert.match(setupRoot, /limactl create --tty=false --name halvo-root deploy\/ci-runner\/lima\.yaml/);
  for (const check of [
    '.config.plain == true',
    '((.config.mounts // []) | length) == 0',
    '((.config.portForwards // []) | length) == 0',
    '.config.ssh.forwardAgent == false',
    '.config.networkOpts.hostLoopback == false',
    '.config.vmOpts.vz.rosetta.enabled == true',
  ]) {
    assert.ok(setupRoot.includes(check), `setup-root.sh lacks ${check}`);
  }
  assert.match(setupRoot, /bash \/opt\/halvo-ci-source\/deploy\/ci-runner\/provision\.sh/);
  const rootVM = readPrivate("deploy/ci-runner/root-vm.sh");
  assert.match(rootVM, /vz-rosetta \/mnt\/lima-rosetta virtiofs ro,nofail/);
  assert.match(rootVM, /:rosetta:M::.*:\/mnt\/lima-rosetta\/rosetta:OCF'/);
  assert.match(rootVM, /grep -qx enabled \/proc\/sys\/fs\/binfmt_misc\/rosetta/);
  // TASK-0247: the HWE kernel (>= 6.9) for systemd 255's thread pidfds, with
  // the quota and bfq modules; setup-root.sh restarts a new VM into it once.
  assert.match(rootVM, /apt-get install -y --no-install-recommends linux-image-generic-hwe-24\.04/);
  assert.match(rootVM, /modinfo quota_v2 bfq/);
  assert.match(setupRoot, /if old_kernel; then\n[\s\S]*limactl stop halvo-root\n {2}limactl start --tty=false halvo-root\n {2}provision\n/);
  assert.match(setupRoot, /\$1 == 6 && \$2 < 9/);
  assert.match(readPrivate("deploy/ci-runner/verify.sh"), /dpkg --compare-versions "\$\(uname -r \| cut -d- -f1\)" ge 6\.9/);
  const registerRoot = readPrivate("deploy/ci-runner/register-root.sh");
  assert.match(registerRoot, /registration-token --jq .token \|\n {2}root sudo -u runner -H bash -c '/);
  assert.match(registerRoot, /IFS= read -r ACTIONS_RUNNER_INPUT_TOKEN/);
  assert.match(registerRoot, /unset ACTIONS_RUNNER_INPUT_TOKEN/);
  assert.match(registerRoot, /test "\$\(root hostname\)" = lima-halvo-root/);
  assert.doesNotMatch(registerRoot, /--token\b|tee\b/);
  assert.match(registerRoot, /--name halvo-root --labels halvo-root .*--disableupdate/);
  // TASK-0247 AC-02: the test VPS never hosts a runner again.
  assert.deepEqual(
    readdirSync(RUNNER_DIR ?? "").filter((f) => /vps/i.test(f)),
    [],
  );
  for (const file of readdirSync(RUNNER_DIR ?? "")) {
    assert.doesNotMatch(readPrivate(`deploy/ci-runner/${file}`), VPS_NAMES, file);
  }
  const docs = readPrivate("docs/dev/ci-runner.md");
  assert.doesNotMatch(docs, VPS_NAMES);
  assert.doesNotMatch(docs, /vps-setup|vps-register/);
});

// TASK-0209 AC-06: cleanup cannot depend on a checkout step succeeding;
// crash recovery requires the start hook as well as the completion hook.
it("installs both cleanup hooks and checks a failed-job recovery on the real machine", { skip: RUNNER_SKIP }, () => {
  const hooks = readPrivate("deploy/ci-runner/runner-hooks.conf");
  for (const stage of ["STARTED", "COMPLETED"]) {
    assert.match(
      hooks,
      new RegExp(`ACTIONS_RUNNER_HOOK_JOB_${stage}=/usr/local/lib/halvo-ci/job-hook.sh`),
    );
  }
  // The 8 GiB machine's /tmp is RAM-backed; an OOM kill must not stop the runner.
  assert.match(hooks, /^TMPDIR=\/var\/lib\/halvo-ci\/tmp$/m);
  assert.match(hooks, /^GOMEMLIMIT=\d+GiB$/m);
  assert.doesNotMatch(hooks, /GOFLAGS/);
  const service = readPrivate("deploy/ci-runner/service.sh");
  assert.match(service, /halvo-ci\) cpu_quota=400% memory_high=6G memory_max=7G ;;/);
  for (const setting of [
    "MemoryHigh=%s",
    "MemoryMax=%s",
    "OOMPolicy=continue",
    "Restart=on-failure",
    "KillMode=control-group",
  ]) {
    assert.ok(service.includes(setting), `service drop-in lacks ${setting}`);
  }
  const cleanup = readPrivate("deploy/ci-runner/cleanup.sh");
  assert.match(cleanup, /find \/var\/lib\/halvo-ci\/tmp -mindepth 1 -maxdepth 1 -exec rm -rf/);
  assert.match(cleanup, /case "\$\(hostname\)" in\n {2}halvo-ci \| lima-halvo-root\) ;;\n {2}\*\) exit 1 ;;/);
  assert.match(cleanup, /DOCKER_HOST=unix:\/\/\/var\/run\/docker.sock/);
  assert.match(cleanup, /unset DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH/);
  assert.match(cleanup, /docker rm -fv --/);
  assert.match(cleanup, /docker volume prune --all --force/);
  assert.match(
    cleanup,
    /find "\$workspace" -mindepth 1 -maxdepth 1 -exec rm -rf --one-file-system/,
  );
  assert.doesNotMatch(cleanup, /rm -rf --one-file-system -- \/var\/lib\/halvo-ci\/work\/halvo/);
  const verify = readPrivate("deploy/ci-runner/verify.sh");
  assert.match(verify, /docker run -d --name halvo-ci-failed-job/);
  assert.match(verify, /test -z "\$\(docker ps -aq\)"/);
  assert.match(verify, /test -z "\$\(docker volume ls -q\)"/);
  assert.match(verify, /cd \/var\/lib\/halvo-ci\/work\/halvo\/halvo/);
  assert.match(verify, /sudo -u runner bash -c 'test "\$\(pwd -P\)"/);
  assert.match(verify, /test -d \/var\/lib\/halvo-ci\/work\/halvo\/halvo/);
  assert.match(read(".github/workflows/ci.yml"), /shellcheck deploy\/ci-runner\/\*\.sh/);
});

// TASK-0238 AC-01: both hosts prune their own Docker artefacts when free disk
// space runs low (halvo-ci shares its disk with the Mac's Docker engine), and
// a killed root suite's loop-backed mounts cannot block the next job.
it("installs the disk guard on both hosts and recovers leftover loop mounts", { skip: RUNNER_SKIP }, () => {
  const provision = readPrivate("deploy/ci-runner/provision.sh");
  assert.match(provision, /systemctl enable --now halvo-ci-disk-guard\.timer/);
  assert.match(readPrivate("deploy/ci-runner/disk-guard.timer"), /OnUnitActiveSec=2min/);
  assert.match(
    readPrivate("deploy/ci-runner/disk-guard.service"),
    /Environment=HALVO_DISK_GUARD_MIN_FREE_GIB=\d+\nExecStart=\/usr\/local\/lib\/halvo-ci\/disk-guard\.sh/,
  );
  const guard = readPrivate("deploy/ci-runner/disk-guard.sh");
  assert.match(guard, /DOCKER_HOST=unix:\/\/\/var\/run\/docker.sock/);
  assert.match(guard, /unset DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH/);
  // The guard decides under the hooks' lock, and spares a running job's state.
  const lock = guard.indexOf("flock 9");
  assert.ok(lock > 0 && lock < guard.indexOf("pgrep -x Runner.Worker"));
  assert.match(guard, /docker builder prune --all --force\n {2}docker image prune --force --filter until=10m\nelse\n {2}HALVO_CI_CLEANUP_LOCK_HELD=1 \/usr\/local\/lib\/halvo-ci\/cleanup\.sh/);
  const cleanup = readPrivate("deploy/ci-runner/cleanup.sh");
  assert.match(cleanup, /if \[ "\$\{HALVO_CI_CLEANUP_LOCK_HELD:-\}" != 1 \]; then\n {2}exec 9>\/var\/lock\/halvo-ci-cleanup\.lock\n {2}flock 9\nfi/);
  assert.ok(cleanup.indexOf("umount -l --") < cleanup.indexOf("xargs -r losetup -d"));
  assert.ok(cleanup.indexOf("xargs -r losetup -d") < cleanup.indexOf('find "$workspace"'));
  // Halvo's install paths from an earlier job cannot leak into the next one
  // (TestDoctorRuntimeChecks read a leftover /var/lib/halvod as `runner`).
  assert.match(cleanup, /^installed='\/var\/lib\/halvod \/var\/lib\/halvo \/etc\/halvo \/var\/log\/halvo \/run\/halvo \/srv\/halvo'$/m);
  assert.ok(cleanup.indexOf("xargs -r losetup -d") < cleanup.indexOf("rm -rf --one-file-system -- $installed"));
  const guardVerify = readPrivate("deploy/ci-runner/verify.sh");
  assert.match(guardVerify, /install -d -m 0700 \/var\/lib\/halvod\/backups/);
  assert.match(guardVerify, /test ! -e \/var\/lib\/halvod/);
  // sudo resets the environment: a job cannot skip the lock.
  assert.match(readPrivate("deploy/ci-runner/job-hook.sh"), /^if cleanup_output=\$\(sudo -n \/usr\/local\/lib\/halvo-ci\/cleanup\.sh 2>&1 \| tail -c 16384\); then$/m);
  assert.match(guardVerify, /HALVO_DISK_GUARD_MIN_FREE_GIB=1000000 \/usr\/local\/lib\/halvo-ci\/disk-guard\.sh/);
  assert.match(guardVerify, /mount -o loop -- \/var\/lib\/halvo-ci\/tmp\/failed-job\.img/);
  assert.match(guardVerify, /test -c \/dev\/loop-control/);
  // TASK-0247: util-linux 2.39 refuses "losetup -d --"; a non-autoclear loop
  // device in /tmp (root suites under sudo) must be detached too.
  assert.doesNotMatch(cleanup, /losetup -d --/);
  assert.match(guardVerify, /loop=\$\(losetup --find --show -- \/tmp\/halvo-ci-failed-job\/disk\)/);
  assert.match(guardVerify, /docker run --rm --platform linux\/amd64 alpine:3\.23 uname -m\)" = x86_64/);
  assert.match(
    readPrivate("deploy/ci-runner/service.sh"),
    /lima-halvo-root\) cpu_quota=400% memory_high=4G memory_max=5G ;;/,
  );
});

// TASK-0242 item 3: the runner provisioning (hosts, sudo scope, job hooks)
// needs Jonas's review like the workflows it serves. It belongs to the CI
// block, not to the S-16 list that tools/repocheck pins.
it("puts deploy/ci-runner under Jonas's CODEOWNERS review outside the S-16 block", () => {
  const owners = read(".github/CODEOWNERS");
  const s16Block = owners.slice(0, owners.indexOf("\n\n"));
  assert.match(owners, /^\/deploy\/ci-runner\/ +@fackelmeyer$/m);
  assert.doesNotMatch(s16Block, /ci-runner/);
});

// TASK-0332: the weekly security update of the runner VMs runs from a launchd
// agent on the Mac. The script is exercised with stubbed orb, limactl and
// launchctl: each remote step is logged by name and answered from the env.
const weeklyStubs = (dir: string) => {
  writeFileSync(join(dir, "systemctl"), '#!/bin/sh\necho "systemctl $*" >> "$STUB_LOG"\n', { mode: 0o755 });
  const vm = [
    "#!/bin/sh",
    'echo "$(basename "$0") $*" >> "$STUB_LOG"',
    'cmd=$(basename "$0")',
    'case "$cmd $1" in',
    '  "orb list") printf "halvo-ci  %s  ubuntu  noble  arm64\\n" "${STUB_CI_STATE:-running}"; exit 0 ;;',
    '  "orb restart"|"limactl stop") exit 0 ;;',
    '  "limactl list") echo "${STUB_ROOT_STATE:-Running}"; exit 0 ;;',
    "esac",
    'case "$cmd" in orb) vm=halvo-ci ;; *) vm=halvo-root ;; esac',
    'script=$(cat)',
    'step=$(printf "%s\\n" "$script" | sed -n "s/^# step: //p" | head -n 1)',
    'echo "step $vm $step" >> "$STUB_LOG"',
    'key=$(echo "STUB_${vm}_${step}" | tr "a-z-" "A-Z_")',
    'eval "answer=\\${$key:-}"',
    'case "$step" in',
    '  reboot-required) echo "reboot-required: ${answer:-no}" ;;',
    // The hook steps run for real, below a scratch root per VM.
    '  hooks-*) [ -z "$answer" ] || exit "$answer"; printf "%s\\n" "$script" | sed "s|^prefix=.*|prefix=$STUB_VM_ROOT/$vm|" | bash ;;',
    '  *) exit "${answer:-0}" ;;',
    "esac",
  ].join("\n");
  for (const name of ["orb", "limactl"]) {
    writeFileSync(join(dir, name), vm + "\n", { mode: 0o755 });
  }
  // macOS keeps sha256sum in /sbin, outside the test's PATH.
  writeFileSync(
    join(dir, "sha256sum"),
    '#!/bin/sh\nfor c in /usr/bin/sha256sum /sbin/sha256sum; do [ ! -x "$c" ] || exec "$c" "$@"; done\nexec shasum -a 256 "$@"\n',
    { mode: 0o755 },
  );
  writeFileSync(
    join(dir, "launchctl"),
    '#!/bin/sh\necho "launchctl $*" >> "$STUB_LOG"\n[ "$1" != print ] || exit "${STUB_AGENT_MISSING:-0}"\n',
    { mode: 0o755 },
  );
};

const runWeekly = (dir: string, args: string[], env: Record<string, string> = {}) => {
  const log = join(dir, "calls.log");
  writeFileSync(log, "");
  const result = spawnSync("bash", [join(RUNNER_DIR ?? "", "weekly-update.sh"), ...args], {
    encoding: "utf8",
    env: {
      PATH: `${join(dir, "bin")}:/usr/bin:/bin`,
      HOME: dir,
      STUB_LOG: log,
      HALVO_RUNNER_UPDATE_STATE_DIR: join(dir, "state"),
      HALVO_RUNNER_UPDATE_LOG: join(dir, "update.log"),
      STUB_VM_ROOT: join(dir, "vm"),
      HALVO_RUNNER_UPDATE_IDLE_WAIT: "0",
      HALVO_RUNNER_UPDATE_POLL: "0",
      HALVO_RUNNER_UPDATE_BOOT_WAIT: "5",
      // Sunday 03:30:00 local time.
      HALVO_RUNNER_UPDATE_CLOCK: "1000000000 0 03 30 00",
      ...env,
    },
  });
  return { status: result.status, out: result.stdout + result.stderr, calls: readFileSync(log, "utf8").trim().split("\n") };
};

const steps = (calls: string[], vm: string) =>
  calls.filter((c) => c.startsWith(`step ${vm} `)).map((c) => c.slice(`step ${vm} `.length));

// Task: TASK-0332 AC-01
// Task: TASK-0332 AC-03
it("updates each idle runner VM: stop, upgrade, reboot via launchd, verify, start", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-weekly-"));
  try {
    mkdirSync(join(dir, "bin"));
    weeklyStubs(join(dir, "bin"));
    const run = runWeekly(dir, [], { STUB_HALVO_ROOT_REBOOT_REQUIRED: "yes" });
    assert.equal(run.status, 0, run.out);
    assert.deepEqual(steps(run.calls, "halvo-ci"), ["stop-runner", "upgrade", "reboot-required", "hooks-install", "verify", "start-runner"]);
    assert.deepEqual(steps(run.calls, "halvo-root"), ["stop-runner", "upgrade", "reboot-required", "ready", "hooks-install", "verify", "start-runner"]);
    // halvo-root restarts through its launchd agent, never limactl start.
    const stop = run.calls.indexOf("limactl stop halvo-root");
    const kick = run.calls.findIndex((c) => /^launchctl kickstart gui\/\d+\/dev\.halvo\.lima-halvo-root$/.test(c));
    assert.ok(stop > 0 && kick > stop, run.calls.join("\n"));
    assert.ok(!run.calls.some((c) => /^limactl start/.test(c) || /^orb restart/.test(c)), run.calls.join("\n"));
    assert.match(readFileSync(join(dir, "update.log"), "utf8"), /halvo-root: updated, verified, runner started/);
    // Already updated this week: the catch-up nights leave both VMs alone.
    const monday = runWeekly(dir, [], { HALVO_RUNNER_UPDATE_CLOCK: "1000086400 1 03 30 00" });
    assert.equal(monday.status, 0, monday.out);
    assert.ok(!monday.calls.some((c) => c.startsWith("step ")), monday.calls.join("\n"));
    // The next Sunday is due again.
    const next = runWeekly(dir, ["halvo-ci"], { HALVO_RUNNER_UPDATE_CLOCK: "1000604800 0 03 30 00" });
    assert.equal(next.status, 0, next.out);
    assert.deepEqual(steps(next.calls, "halvo-ci"), ["stop-runner", "upgrade", "reboot-required", "hooks-install", "verify", "start-runner"]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0332 AC-01
// Task: TASK-0332 AC-03
it("refuses a busy runner, retries it the next night and keeps a failed VM's runner stopped", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-weekly-"));
  try {
    mkdirSync(join(dir, "bin"));
    weeklyStubs(join(dir, "bin"));
    const busy = runWeekly(dir, [], { STUB_HALVO_ROOT_STOP_RUNNER: "75" });
    assert.equal(busy.status, 75, busy.out);
    assert.deepEqual(steps(busy.calls, "halvo-root"), ["stop-runner"]);
    assert.deepEqual(steps(busy.calls, "halvo-ci"), ["stop-runner", "upgrade", "reboot-required", "hooks-install", "verify", "start-runner"]);
    assert.match(busy.out, /halvo-root: runner still busy after 0s; refusing to update, retry next night/);
    // Monday night: only the deferred VM is updated.
    const monday = runWeekly(dir, [], { HALVO_RUNNER_UPDATE_CLOCK: "1000086400 1 03 30 00" });
    assert.equal(monday.status, 0, monday.out);
    assert.deepEqual(steps(monday.calls, "halvo-ci"), []);
    assert.deepEqual(steps(monday.calls, "halvo-root"), ["stop-runner", "upgrade", "reboot-required", "hooks-install", "verify", "start-runner"]);
    // verify.sh fails: the runner is not started again and the VM stays due.
    const failed = runWeekly(dir, ["halvo-ci", "--force"], { STUB_HALVO_CI_VERIFY: "1" });
    assert.equal(failed.status, 1, failed.out);
    assert.deepEqual(steps(failed.calls, "halvo-ci"), ["stop-runner", "upgrade", "reboot-required", "hooks-install", "verify"]);
    assert.match(failed.out, /halvo-ci: verify\.sh failed; the runner stays stopped/);
    // A stopped VM is not started for an update.
    const stopped = runWeekly(dir, ["halvo-ci", "--force"], { STUB_CI_STATE: "stopped" });
    assert.equal(stopped.status, 75, stopped.out);
    assert.deepEqual(steps(stopped.calls, "halvo-ci"), []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0332 AC-03
it("changes nothing in a dry run", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-weekly-"));
  try {
    mkdirSync(join(dir, "bin"));
    weeklyStubs(join(dir, "bin"));
    const run = runWeekly(dir, ["--dry-run"], { STUB_HALVO_CI_IDLE: "75" });
    assert.equal(run.status, 0, run.out);
    assert.deepEqual(steps(run.calls, "halvo-ci"), ["idle", "reboot-required", "hooks-check"]);
    assert.deepEqual(steps(run.calls, "halvo-root"), ["idle", "reboot-required", "hooks-check"]);
    // The read-only hook check reports the (missing) hooks and installs none.
    assert.match(run.out, new RegExp(`halvo-ci: HOOK INTEGRITY MISMATCH: ${hookPaths.length} installed runner hook file`));
    assert.ok(!existsSync(join(dir, "vm")), "a dry run installed hook files");
    assert.ok(!run.calls.some((c) => /kickstart|^limactl stop|^orb restart/.test(c)), run.calls.join("\n"));
    assert.match(run.out, /halvo-root: dry run: would run 'limactl stop halvo-root' and 'launchctl kickstart gui\/\d+\/dev\.halvo\.lima-halvo-root'/);
    assert.ok(!existsSync(join(dir, "state")) && !existsSync(join(dir, "update.log")));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// TASK-0335 AC-02: before verify.sh the weekly update compares the VM's
// runner hooks with the reviewed copy on the Mac and installs that copy. The
// stub runs the real remote step below a scratch root per VM.
const hookPaths = [
  "usr/local/lib/halvo-ci/job-hook.sh",
  "usr/local/lib/halvo-ci/cleanup.sh",
  "usr/local/lib/halvo-ci/go-cache-trim.sh",
  "etc/halvo-ci-runner-hooks.conf",
  "opt/halvo-ci-source/deploy/ci-runner/verify.sh",
  "opt/halvo-ci-source/deploy/ci-runner/job-hook.sh",
  "opt/halvo-ci-source/deploy/ci-runner/cleanup.sh",
  "opt/halvo-ci-source/deploy/ci-runner/go-cache-trim.sh",
  "usr/local/lib/halvo-ci/clock.sh",
  "usr/local/lib/halvo-ci/clock-recovery.sh",
  "etc/systemd/system/halvo-ci-clock-recovery.service",
  "etc/systemd/system/halvo-ci-clock-recovery.timer",
  ...["clock.sh", "clock-recovery.sh", "clock.service", "clock-observe.service", "clock-recovery.service", "clock-recovery.timer", "chrony.conf", "chrony-observe.conf"].map((f) => `opt/halvo-ci-source/deploy/ci-runner/${f}`),
  "etc/systemd/system/halvo-ci-clock.service",
  "etc/chrony/chrony.conf",
];
const hookSource = (path: string, vm = "halvo-ci") => {
  let name = path.split("/").pop()?.replace("halvo-ci-runner-hooks.conf", "runner-hooks.conf");
  if (path === "etc/systemd/system/halvo-ci-clock.service") name = vm === "halvo-ci" ? "clock-observe.service" : "clock.service";
  else if (path === "etc/chrony/chrony.conf") name = vm === "halvo-ci" ? "chrony-observe.conf" : "chrony.conf";
  else if (path.startsWith("etc/systemd/system/halvo-ci-clock-recovery")) name = name?.replace("halvo-ci-", "");
  return readPrivate(`deploy/ci-runner/${name}`);
};
const reviewedHookNames = ["job-hook.sh", "cleanup.sh", "go-cache-trim.sh", "verify.sh", "runner-hooks.conf", "clock.sh", "clock-recovery.sh", "clock.service", "clock-observe.service", "clock-recovery.service", "clock-recovery.timer", "chrony.conf", "chrony-observe.conf"];

// Task: TASK-0351 AC-02
it("preserves Go caches between jobs and trims both weekly or above the size cap", { skip: RUNNER_SKIP }, () => {
  const hooks = readPrivate("deploy/ci-runner/runner-hooks.conf");
  assert.match(hooks, /^GOCACHE=\/var\/lib\/halvo-ci\/cache\/go-build$/m);
  assert.match(hooks, /^GOMODCACHE=\/var\/lib\/halvo-ci\/cache\/go-mod$/m);
  assert.match(hooks, /^HALVO_CI_ROOT_GOCACHE=\/var\/lib\/halvo-ci\/cache\/root-go-build$/m);
  assert.match(hooks, /^HALVO_CI_ROOT_GOMODCACHE=\/var\/lib\/halvo-ci\/cache\/root-go-mod$/m);
  assert.match(readPrivate("deploy/ci-runner/provision.sh"), /install -m 0755 go-cache-trim\.sh/);
  assert.match(readPrivate("deploy/ci-runner/cleanup.sh"), /bash \/usr\/local\/lib\/halvo-ci\/go-cache-trim\.sh/);
  const dir = mkdtempSync(join(tmpdir(), "halvo-go-cache-"));
  try {
    mkdirSync(join(dir, "bin"));
    const stub = (name: string, body: string) => writeFileSync(join(dir, "bin", name), `#!/usr/bin/env bash\nset -eu\n${body}\n`, { mode: 0o755 });
    stub("id", "echo 0");
    stub("hostname", 'echo "${STUB_HOST:-halvo-ci}"');
    stub("install", 'args=(); while (($#)); do case "$1" in -o|-g) shift 2 ;; *) args+=("$1"); shift ;; esac; done\nexec /usr/bin/install "${args[@]}"');
    stub("chown", 'printf "%s\\n" "$*" >> "$STUB_CHOWN"');
    stub("date", 'echo "$STUB_NOW"');
    stub("du", 'printf "%s\\tcache\\n" "$STUB_SIZE"');
    stub("rm", 'shift 2; exec /bin/rm -rf -- "$@"');
    const script = join(dir, "trim.sh");
    writeFileSync(script, readPrivate("deploy/ci-runner/go-cache-trim.sh").replaceAll("/var/lib/halvo-ci", dir));
    writeFileSync(join(dir, "provisioned"), "");
    for (const host of ["halvo-ci", "lima-halvo-root"]) {
      for (const mode of ["retain", "weekly", "cap"]) {
        for (const cache of ["go-build", "go-mod", "root-go-build", "root-go-mod"]) {
          mkdirSync(join(dir, "cache", cache), { recursive: true });
          writeFileSync(join(dir, "cache", cache, "sentinel"), "cached test");
        }
        writeFileSync(join(dir, "cache/last-trim"), "1700000000\n");
        const run = spawnSync("bash", [script], { encoding: "utf8", env: { ...process.env,
          PATH: `${join(dir, "bin")}:${process.env.PATH ?? ""}`, STUB_HOST: host,
          STUB_CHOWN: join(dir, "ownership"),
          STUB_NOW: mode === "weekly" ? "1700604800" : "1700000001",
          STUB_SIZE: mode === "cap" ? String(12 * 1024 * 1024 + 1) : "1024",
        } });
        assert.equal(run.status, 0, run.stdout + run.stderr);
        const ownership = readFileSync(join(dir, "ownership"), "utf8");
        assert.ok(ownership.includes(`runner:runner ${dir}/cache/go-build ${dir}/cache/go-mod`));
        assert.ok(ownership.includes(`root:root ${dir}/cache/root-go-build ${dir}/cache/root-go-mod`));
        for (const cache of ["go-build", "go-mod", "root-go-build", "root-go-mod"]) assert.equal(existsSync(join(dir, "cache", cache, "sentinel")), mode === "retain", `${host}/${mode}/${cache}`);
      }
    }
    const denied = spawnSync("bash", [script], { env: { ...process.env, PATH: `${join(dir, "bin")}:${process.env.PATH ?? ""}`, STUB_HOST: "developer-machine" } });
    assert.equal(denied.status, 1);
  } finally { rmSync(dir, { recursive: true, force: true }); }
});

// Task: TASK-0351 AC-01
// Task: TASK-0351 AC-03
// Task: TASK-0351 AC-04
it("wires affected selection and one-attempt quarantine without weakening the blocking suites", () => {
  const taskfile = read("Taskfile.yml");
  assert.match(taskfile, /go run \.\/tools\/ci\/testselect go/);
  assert.match(taskfile, /go run \.\/tools\/ci\/testselect harness/);
  assert.match(taskfile, /go run \.\/tools\/ci\/testselect playwright/);
  assert.ok(taskfile.includes('"GOCACHE=${HALVO_CI_ROOT_GOCACHE:-/root/.cache/go-build}"'));
  assert.ok(taskfile.includes('"GOMODCACHE=${HALVO_CI_ROOT_GOMODCACHE:-/root/go/pkg/mod}"'));
  assert.doesNotMatch(taskfile, /sudo --preserve-env=GOCACHE,GOMODCACHE/);
  const ci = read(".github/workflows/ci.yml");
  const jobs = ci.slice(ci.indexOf("\njobs:\n")).split(/^ {2}(?=[\w-]+:\n)/m);
  for (const id of ["go-tests-1", "go-tests-2", "go-tests-3"]) {
    const job = jobs.find((block) => block.startsWith(`${id}:\n`));
    assert.ok(job, `${id} exists`);
    const [header, body] = job.split(/^ {4}steps:\n/m);
    assert.ok(body, `${id} has steps`);
    assert.doesNotMatch(header ?? "", /^ {4}continue-on-error:/m, id);
    const steps = body.split(/^ {6}- /m);

    const suites = steps.filter((step) => /^(?: {8})?run: go run \.\/tools\/ci\/testselect go\b/m.test(step));
    assert.equal(suites.length, 1, `${id} runs one blocking selector`);
    const suite = suites[0] ?? "";
    const patterns = /^(?: {8})?run: go run \.\/tools\/ci\/testselect go -- (\S.*)$/m.exec(suite)?.[1];
    assert.ok(patterns, `${id} selects explicit packages`);
    assert.doesNotMatch(suite, /^ {8}(?:if|continue-on-error):/m, id);

    const policy = steps.filter((step) => step.startsWith("name: Validate quarantine policy\n"));
    assert.equal(policy.length, 1, `${id} validates quarantine policy once`);
    assert.match(policy[0] ?? "", /^name: Validate quarantine policy\n {8}if: \$\{\{ !cancelled\(\) \}\}\n {8}run: go run \.\/tools\/ci\/testselect check$/m, id);
    assert.doesNotMatch(policy[0] ?? "", /^ {8}continue-on-error:/m, id);

    const reports = steps.filter((step) => /^(?: {8})?run: (?:go run \.\/tools\/ci\/testselect quarantine\b|task test:quarantine\b)/m.test(step));
    assert.equal(reports.length, 1, `${id} reports quarantine once`);
    const report = reports[0] ?? "";
    assert.match(report, /^name: Report quarantined tests \(one attempt\)\n {8}if: \$\{\{ !cancelled\(\) \}\}\n {8}continue-on-error: true$/m, id);
    const node = id === "go-tests-1" ? " -node" : "";
    assert.equal(/^ {8}run: (.+)$/m.exec(report)?.[1], `go run ./tools/ci/testselect quarantine${node} -- ${patterns}`, id);
  }
  assert.match(ci, /schedule:\n {4}- cron:/);
  assertSelfHostedGoCachePolicy();
  const q = JSON.parse(read("tools/ci/quarantine.json")) as Array<{ test: string }>;
  assert.ok(q.every((entry) => entry.test !== "TestHelloLargePayload"));
  assert.ok(q.every((entry) => entry.test !== "TestHelloBudgetSecurity"));
  assert.match(read("internal/panel/servers/holds_test.go"), /Security: S-07 budget rejection/);
});

// Task: TASK-0335 AC-02
it("re-installs the reviewed runner hooks before verify.sh and keeps a tampered VM's runner stopped", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-weekly-"));
  try {
    mkdirSync(join(dir, "bin"));
    weeklyStubs(join(dir, "bin"));
    // First run: nothing installed yet, a reviewed change by definition.
    const first = runWeekly(dir, ["halvo-ci"]);
    assert.equal(first.status, 0, first.out);
    assert.match(first.out, new RegExp(`!!!!!!!! halvo-ci: HOOK INTEGRITY MISMATCH: ${hookPaths.length} installed runner hook file`));
    assert.match(first.out, /halvo-ci: hook-integrity: MISMATCH \/usr\/local\/lib\/halvo-ci\/job-hook\.sh installed missing reviewed [0-9a-f]{64}/);
    assert.match(first.out, /expected after a reviewed hook change/);
    for (const p of hookPaths) assert.equal(readFileSync(join(dir, "vm", "halvo-ci", p), "utf8"), hookSource(p), p);
    // Unchanged on both sides: quiet.
    const quiet = runWeekly(dir, ["halvo-ci", "--hooks-only"]);
    assert.equal(quiet.status, 0, quiet.out);
    assert.deepEqual(steps(quiet.calls, "halvo-ci"), ["stop-runner", "hooks-install", "verify", "start-runner"]);
    assert.doesNotMatch(quiet.out, /MISMATCH/);
    // A job (root through sudo) edits the installed start hook: the reviewed
    // copy is unchanged, so the hook is restored and the runner stays stopped.
    const hook = join(dir, "vm", "halvo-ci", hookPaths[0]);
    writeFileSync(hook, "#!/bin/sh\nexit 0\n");
    const tampered = runWeekly(dir, ["halvo-ci", "--hooks-only"]);
    assert.equal(tampered.status, 1, tampered.out);
    assert.deepEqual(steps(tampered.calls, "halvo-ci"), ["stop-runner", "hooks-install"]);
    assert.match(tampered.out, /halvo-ci: HOOK INTEGRITY MISMATCH: 1 installed runner hook file\(s\) differ/);
    assert.match(tampered.out, /the VM changed its hooks: treat halvo-ci as compromised/);
    assert.match(tampered.out, /halvo-ci: re-installed the reviewed hooks, but the runner stays stopped/);
    assert.equal(readFileSync(hook, "utf8"), hookSource(hookPaths[0]));
    assert.match(readFileSync(join(dir, "update.log"), "utf8"), /HOOK INTEGRITY MISMATCH/);
    // A reviewed change on the Mac (new copy) is installed and logged as such.
    const reviewed = join(dir, "reviewed");
    mkdirSync(reviewed);
    for (const f of ["weekly-update.sh", ...reviewedHookNames]) {
      writeFileSync(join(reviewed, f), readPrivate(`deploy/ci-runner/${f}`));
    }
    writeFileSync(join(reviewed, "job-hook.sh"), hookSource(hookPaths[0]) + "# reviewed change\n");
    const changed = runWeekly(dir, ["halvo-ci", "--hooks-only"], { HALVO_RUNNER_HOOK_SOURCE: reviewed });
    assert.equal(changed.status, 0, changed.out);
    assert.match(changed.out, /HOOK INTEGRITY MISMATCH: 2 installed runner hook file\(s\) differ/);
    assert.match(changed.out, /expected after a reviewed hook change/);
    assert.match(readFileSync(hook, "utf8"), /# reviewed change\n$/);
    // Without a reviewed copy the update does not even stop the runner.
    rmSync(join(reviewed, "verify.sh"));
    const missing = runWeekly(dir, ["halvo-ci", "--force"], { HALVO_RUNNER_HOOK_SOURCE: reviewed });
    assert.equal(missing.status, 1, missing.out);
    assert.deepEqual(steps(missing.calls, "halvo-ci"), []);
    assert.match(missing.out, /reviewed hook copy .*\/verify\.sh is missing/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0335 AC-02
it("reinstall-hook.sh installs the committed hooks as the reviewed copy and runs the hooks-only update", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-reinstall-"));
  try {
    mkdirSync(join(dir, "bin"));
    weeklyStubs(join(dir, "bin"));
    const checkout = join(dir, "checkout");
    mkdirSync(checkout);
    for (const f of ["reinstall-hook.sh", "weekly-update.sh", ...reviewedHookNames]) {
      writeFileSync(join(checkout, f), readPrivate(`deploy/ci-runner/${f}`));
    }
    const git = (...args: string[]) => {
      const r = spawnSync("git", ["-C", checkout, "-c", "user.name=t", "-c", "user.email=t@example.invalid", ...args], { encoding: "utf8" });
      assert.equal(r.status, 0, r.stderr);
    };
    git("init", "-q");
    git("add", "-A");
    git("commit", "-qm", "reviewed");
    const reinstall = (args: string[]) => {
      const log = join(dir, "calls.log");
      writeFileSync(log, "");
      const r = spawnSync("bash", [join(checkout, "reinstall-hook.sh"), ...args], {
        encoding: "utf8",
        env: {
          PATH: `${join(dir, "bin")}:/usr/bin:/bin`,
          HOME: dir,
          STUB_LOG: log,
          STUB_VM_ROOT: join(dir, "vm"),
          HALVO_RUNNER_UPDATE_STATE_DIR: join(dir, "state"),
          HALVO_RUNNER_UPDATE_LOG: join(dir, "update.log"),
          HALVO_RUNNER_UPDATE_IDLE_WAIT: "0",
          HALVO_RUNNER_UPDATE_POLL: "0",
        },
      });
      return { status: r.status, out: r.stdout + r.stderr, calls: readFileSync(log, "utf8").trim().split("\n") };
    };
    const run = reinstall([]);
    assert.equal(run.status, 0, run.out);
    for (const vm of ["halvo-ci", "halvo-root"]) {
      assert.deepEqual(steps(run.calls, vm), ["stop-runner", "hooks-install", "verify", "start-runner"]);
      assert.equal(readFileSync(join(dir, "vm", vm, hookPaths[0]), "utf8"), hookSource(hookPaths[0]));
      for (const p of hookPaths) assert.equal(readFileSync(join(dir, "vm", vm, p), "utf8"), hookSource(p, vm), `${vm}: ${p}`);
    }
    const libexec = join(dir, ".local", "libexec", "halvo");
    assert.equal(readFileSync(join(libexec, "runner-weekly-update.sh"), "utf8"), readPrivate("deploy/ci-runner/weekly-update.sh"));
    for (const f of reviewedHookNames) {
      assert.equal(readFileSync(join(libexec, f), "utf8"), readPrivate(`deploy/ci-runner/${f}`), f);
    }
    // An uncommitted edit is not a reviewed copy.
    writeFileSync(join(checkout, "job-hook.sh"), "#!/bin/sh\nexit 0\n");
    const dirty = reinstall(["halvo-ci"]);
    assert.equal(dirty.status, 2, dirty.out);
    assert.match(dirty.out, /uncommitted changes to the runner hooks/);
    assert.deepEqual(dirty.calls, [""]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0332 AC-01
// Task: TASK-0332 AC-02
// Task: TASK-0335 AC-03
it("pins the idle check, the upgrade options and the Sunday 03:30 launchd schedule", { skip: RUNNER_SKIP }, () => {
  const script = readPrivate("deploy/ci-runner/weekly-update.sh");
  // The runner is stopped only after no Runner.Worker runs, and handed back
  // if a job started in between.
  assert.match(
    script,
    /if pgrep -x Runner\.Worker >\/dev\/null; then echo 'runner busy'; exit 75; fi\nsystemctl disable --now "\$unit"\nif pgrep -x Runner\.Worker >\/dev\/null; then\n[\s\S]*?systemctl enable --now "\$unit"/,
  );
  assert.match(script, /export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l\n/);
  assert.match(script, /grep -qF "\\\$nrconf\{restart\} = 'l';" \/etc\/needrestart\/conf\.d\/halvo-ci\.conf/);
  assert.match(script, /apt-get -q -y --with-new-pkgs -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold upgrade/);
  assert.match(script, /\[ -e \/var\/run\/reboot-required \]/);
  assert.match(script, /bash \/opt\/halvo-ci-source\/deploy\/ci-runner\/verify\.sh/);
  assert.doesNotMatch(script, /limactl start/);
  const plist = readPrivate("deploy/ci-runner/dev.halvo.runner-weekly-update.plist");
  assert.match(plist, /<key>Label<\/key>\n {2}<string>dev\.halvo\.runner-weekly-update<\/string>/);
  assert.match(plist, /<string>\/bin\/bash<\/string>\n {4}<string>@HOME@\/\.local\/libexec\/halvo\/runner-weekly-update\.sh<\/string>/);
  const slots = [...plist.matchAll(/<dict><key>Weekday<\/key><integer>(\d)<\/integer><key>Hour<\/key><integer>(\d+)<\/integer><key>Minute<\/key><integer>(\d+)<\/integer><\/dict>/g)];
  assert.deepEqual(slots.map((m) => m.slice(1).join(":")), ["0:3:30", "1:3:30", "2:3:30", "3:3:30", "4:3:30", "5:3:30", "6:3:30"]);
  assert.doesNotMatch(plist, /RunAtLoad|StartInterval|KeepAlive/);
  // TASK-0335 AC-03: launchd's output goes to the account's Logs, not /tmp.
  for (const key of ["StandardOutPath", "StandardErrorPath"]) {
    assert.match(plist, new RegExp(`<key>${key}</key>\\n {2}<string>@HOME@/Library/Logs/dev\\.halvo\\.runner-weekly-update\\.launchd\\.log</string>`));
  }
  assert.doesNotMatch(plist, /<string>\/tmp\//);
  // Task: TASK-0339 AC-04
  // verify.sh only exercises allowed push events: refusal would stop it.
  const verify = readPrivate("deploy/ci-runner/verify.sh");
  assert.match(verify, /\ntrap 'rm -f -- "\$hook_event"' EXIT\n/);
  assert.doesNotMatch(verify, /GITHUB_EVENT_NAME=pull_request|fork_event/);
  assert.match(verify, /GITHUB_EVENT_NAME=push/);
  assert.match(verify, /test ! -e \/etc\/halvo-ci\/hook-test-refuse/);
  const docs = readPrivate("docs/dev/ci-runner.md");
  assert.match(docs, /launchctl bootstrap gui\/\$\(id -u\) ~\/Library\/LaunchAgents\/dev\.halvo\.runner-weekly-update\.plist/);
  assert.match(docs, /launchctl bootout gui\/\$\(id -u\)\/dev\.halvo\.runner-weekly-update/);
});


// Task: TASK-0325 AC-01
// Task: TASK-0335 AC-03
// The start hook on the runner host is the barrier a fork cannot edit: it
// refuses every job that is not an event of this repository, before any
// step. The test runs the real hook with its cleanup call stubbed out and
// jq taken from this machine's PATH.
it("refuses fork pull requests and unknown events in the runner job hook", { skip: RUNNER_SKIP }, () => {
  const hook = readPrivate("deploy/ci-runner/job-hook.sh");
  const pathLine = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n";
  const cleanupLine = "sudo -n /usr/local/lib/halvo-ci/cleanup.sh 2>&1 | tail -c 16384";
  assert.ok(hook.includes(pathLine) && hook.includes(cleanupLine));
  assert.ok(hook.indexOf(cleanupLine) > hook.indexOf('case "$event" in'));
  const dir = mkdtempSync(join(tmpdir(), "halvo-job-hook-"));
  try {
    mkdirSync(join(dir, "bin"));
    writeFileSync(join(dir, "bin/logger"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    installHookTimeout(join(dir, "bin"));
    const script = join(dir, "job-hook.sh");
    writeFileSync(
      script,
      // Decision matrix only. Process containment is exercised below with
      // real SIGKILL and a disposable worker, never the harness's parent.
      hook.replace(pathLine, `PATH=${JSON.stringify(`${join(dir, "bin")}:${process.env.PATH ?? ""}`)}\n`)
        .replace(cleanupLine, ":")
        .replace("if sudo -n /bin/sh -c 'if test -e /etc/halvo-ci/hook-test-refuse; then exit 0; else exit 3; fi'; then", "if (exit 3); then")
        .replace("  terminate_worker\n}", "  exit 1\n}"),
    );
    const repo = "halvo-dev/halvo";
    const pr = (head: unknown, base: unknown = repo) => ({
      pull_request: { head: { repo: head === null ? null : { full_name: head } }, base: { repo: { full_name: base } } },
      repository: { full_name: repo },
    });
    const run = (event: string | undefined, payload: unknown, env: Record<string, string> = {}) => {
      const file = join(dir, "event.json");
      rmSync(file, { force: true });
      if (payload !== undefined) writeFileSync(file, typeof payload === "string" ? payload : JSON.stringify(payload));
      const r = spawnSync("bash", [script], {
        env: {
          PATH: process.env.PATH ?? "",
          GITHUB_REPOSITORY: repo,
          GITHUB_EVENT_PATH: file,
          ...(event === undefined ? {} : { GITHUB_EVENT_NAME: event }),
          ...env,
        },
        encoding: "utf8",
      });
      return r.status;
    };
    const allowed: [string, string, unknown][] = [
      ["in-repo pull request", "pull_request", pr(repo)],
      ["push", "push", { ref: "refs/heads/main", repository: { full_name: repo } }],
      ["manual run", "workflow_dispatch", { repository: { full_name: repo } }],
      ["schedule without a repository", "schedule", { schedule: "17 3 * * *" }],
      ["schedule of this repository", "schedule", { schedule: "17 3 * * *", repository: { full_name: repo } }],
    ];
    for (const [name, event, payload] of allowed) assert.equal(run(event, payload), 0, name);
    // TASK-0427 AC-04: a relabelled PR payload must never pass a non-PR event.
    for (const event of ["push", "workflow_dispatch", "schedule"]) {
      for (const head of [repo, "stranger/halvo"]) {
        assert.equal(run(event, pr(head)), 1, `${event} carrying a PR from ${head}`);
      }
      assert.equal(run(event, { repository: { full_name: repo }, pull_request: null }), 1, `${event} carrying a null PR`);
    }
    const refused: [string, string | undefined, unknown, Record<string, string>?][] = [
      ["fork pull request", "pull_request", pr("stranger/halvo")],
      ["fork pull request review", "pull_request_review", pr("stranger/halvo")],
      // TASK-0335 AC-03: no workflow uses these, so the hook refuses them
      // even for this repository.
      ["in-repo pull request review", "pull_request_review", pr(repo)],
      ["merge queue", "merge_group", { repository: { full_name: repo } }],
      ["deleted fork (null head repository)", "pull_request", pr(null)],
      ["head repository with a trailing space", "pull_request", pr(`${repo} `)],
      ["head repository with a newline", "pull_request", pr(`${repo}\nstranger/halvo`)],
      ["head repository in another case", "pull_request", pr("Halvo-Dev/Halvo")],
      ["head repository as a list", "pull_request", pr([repo])],
      ["foreign base repository", "pull_request", pr(repo, "stranger/halvo")],
      ["pull request without pull_request object", "pull_request", { repository: { full_name: repo } }],
      ["two JSON values", "pull_request", `${JSON.stringify(pr("stranger/halvo"))} ${JSON.stringify(pr(repo))}`],
      ["malformed JSON", "pull_request", "{"],
      ["JSON that is no object", "push", "[]"],
      ["missing event file", "pull_request", undefined],
      ["missing event file on push", "push", undefined],
      ["missing event name", undefined, pr(repo)],
      ["push of another repository", "push", { repository: { full_name: "stranger/halvo" } }],
      ["schedule of another repository", "schedule", { repository: { full_name: "stranger/halvo" } }],
      ["pull_request_target", "pull_request_target", pr(repo)],
      ["workflow_run", "workflow_run", { repository: { full_name: repo } }],
      ["issue_comment", "issue_comment", { repository: { full_name: repo } }],
      ["missing repository variable", "push", { repository: { full_name: "" } }, { GITHUB_REPOSITORY: "" }],
      ["repository variable written as jq", "pull_request", pr("stranger/halvo"), { GITHUB_REPOSITORY: '") or true or ("' }],
    ];
    for (const [name, event, payload, env] of refused) assert.equal(run(event, payload, env), 1, name);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0429 AC-03
it("journals bounded cleanup output and its status before refusal even if logger fails", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-hook-journal-"));
  try {
    mkdirSync(join(dir, "bin"));
    installHookTimeout(join(dir, "bin"));
    const journal = join(dir, "journal");
    const script = join(dir, "hook.sh");
    const policyMarker = "# TASK-0325: the hard barrier against fork code.";
    const hook = readPrivate("deploy/ci-runner/job-hook.sh");
    assert.ok(hook.includes(policyMarker));
    // This test checks log ordering and bounds; the next test checks real
    // SIGKILL containment with a disposable worker and the original function.
    writeFileSync(script, hook
      .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${dir}/bin:${process.env.PATH ?? ""}'`)
      .replace(policyMarker, `terminate_worker() { printf 'TERMINATE\\n' >> '${journal}'; log_refusal; exit 1; }\n${policyMarker}`));
    writeFileSync(join(dir, "bin/sudo"), `#!/bin/sh
[ "$1" != -n ] || shift
case "$1" in
  /usr/local/lib/halvo-ci/cleanup.sh)
    cat '${dir}/stdout'
    cat '${dir}/stderr' >&2
    exit "$CLEANUP_EXIT" ;;
  /bin/sh) exit 3 ;;
  *) exit 99 ;;
esac
`, { mode: 0o755 });
    writeFileSync(join(dir, "bin/logger"), `#!/bin/sh
printf '%s\\n' "$*" >> '${journal}'
exit "$LOGGER_EXIT"
`, { mode: 0o755 });
    const event = join(dir, "event.json");
    writeFileSync(event, JSON.stringify({ repository: { full_name: "halvo-dev/halvo" } }));
    for (const [name, cleanupExit, loggerExit, oversized, refused] of [
      ["success", 0, 0, false, false],
      ["cleanup failure", 42, 0, false, false],
      ["oversized cleanup failure", 42, 0, true, false],
      ["logger failure", 42, 1, false, false],
      ["event refusal", 0, 0, false, true],
    ] as const) {
      writeFileSync(journal, "");
      writeFileSync(join(dir, "stdout"), `${oversized ? "X".repeat(100_000) : ""}cleanup stdout\n`);
      writeFileSync(join(dir, "stderr"), "cleanup stderr\n");
      const r = spawnSync("bash", [script], { encoding: "utf8", timeout: 2_000, env: {
        ...process.env, CLEANUP_EXIT: String(cleanupExit), LOGGER_EXIT: String(loggerExit),
        GITHUB_EVENT_NAME: refused ? "workflow_run" : "push", GITHUB_REPOSITORY: "halvo-dev/halvo", GITHUB_EVENT_PATH: event,
      } });
      assert.equal(r.error, undefined, name);
      assert.equal(r.status, cleanupExit === 0 && !refused ? 0 : 1, `${name}: ${r.stdout}${r.stderr}`);
      const logged = readFileSync(journal, "utf8");
      if (refused) {
        assert.match(logged, /^TERMINATE\n-t halvo-ci-job-hook --size 20480 -- refused: event workflow_run/);
        assert.doesNotMatch(logged, /cleanup exit=|cleanup stdout|cleanup stderr/);
      } else {
        assert.match(logged, new RegExp(`^-t halvo-ci-job-hook --size 20480 -- cleanup exit=${cleanupExit};`), name);
        assert.match(logged, /cleanup stdout\ncleanup stderr/, name);
      }
      assert.ok(Buffer.byteLength(logged) < 17_000, `${name}: unbounded journal payload`);
      if (oversized) assert.ok(logged.includes("X".repeat(1_000)) && !logged.includes("X".repeat(16_384)));
      if (refused) assert.match(logged, /refused: event workflow_run never runs on the self-hosted runners/);
      if (cleanupExit !== 0) assert.ok(logged.endsWith("TERMINATE\n"), `${name}: termination preceded cleanup diagnostics`);
      else if (refused) assert.ok(logged.startsWith("TERMINATE\n"), `${name}: policy refusal waited for logging`);
      else assert.ok(!logged.includes("TERMINATE"));
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0339 AC-01
// Task: TASK-0339 AC-02
// Task: TASK-0429 AC-03
// Task: TASK-0448 AC-01
// Task: TASK-0448 AC-02
// A disposable executable named Runner.Worker waits for the real hook,
// then launches a subsequent step EVEN AFTER hook failure (like always()).
// Only /proc and installed paths are mapped into a scratch tree, so this
// works on macOS too and can never stop a developer's real runner service.
it("kills only its worker before an always step even when logger hangs or is missing", { skip: RUNNER_SKIP, timeout: 90_000 }, async (t) => {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), "halvo-worker-kill-")));
  try {
    const worker = join(dir, "opt/actions-runner/bin/Runner.Worker");
    mkdirSync(join(dir, "opt/actions-runner/bin"), { recursive: true });
    copyFileSync(process.execPath, worker);
    // Homebrew node uses @rpath/../lib for its dynamic libnode on macOS.
    symlinkSync(join(dirname(process.execPath), "../lib"), join(dir, "opt/actions-runner/lib"));
    const hook = readPrivate("deploy/ci-runner/job-hook.sh");
    const jq = (process.env.PATH ?? "").split(delimiter).map((dir) => join(dir, "jq")).find(existsSync);
    assert.ok(jq, "jq is required for the runner hook tests");
    // Bash cannot reset a signal it inherited as ignored. Start the hook
    // with default dispositions, so the cancellation cases require its trap.
    const signalEnv = ["genv", "env"].flatMap((name) => (process.env.PATH ?? "").split(delimiter).map((dir) => join(dir, name))).find(existsSync);
    assert.ok(signalEnv, "GNU coreutils env is required for the signal tests");
    for (const mode of ["signal-policy-refused-TERM", "signal-policy-refused-INT", "signal-policy-allowed-TERM", "signal-policy-allowed-INT", "signal-cleanup-TERM", "signal-cleanup-INT", "private", "shared", "delayed-worker", "delayed-worker-fallback", "worker-still-present", "ancestor-still-present", "wrong-executable", "wrong-user", "multiple", "missing-proc", "outside-member", "cleanup-failure", "forced-refusal", "helper-failure", "helper-cancelled-hook", "sudo-denied", "hanging-logger", "hanging-logger-fallback", "missing-logger"] as const) {
      const root = join(dir, mode);
      const policySignal = mode.startsWith("signal-policy-");
      const cleanupSignal = mode.startsWith("signal-cleanup-");
      const allowedEvent = mode.startsWith("signal-policy-allowed-") || cleanupSignal || ["cleanup-failure", "forced-refusal", "sudo-denied"].includes(mode);
      const cleanupFailure = mode === "cleanup-failure" || mode.startsWith("signal-policy-allowed-") || cleanupSignal;
      const signal = mode.endsWith("INT") ? "INT" : "TERM";
      const delayed = mode.startsWith("delayed-worker");
      const stillPresent = mode.endsWith("still-present");
      mkdirSync(join(root, "proc"), { recursive: true });
      mkdirSync(join(root, "bin"));
      installHookTimeout(join(root, "bin"));
      // The stub is already running inside the selected stage when it
      // signals the real hook PID. No sleeps or setup/cancellation race.
      const deliverSignal = `printf '%s\\n' '${signal}' > '${root}/signal-delivered'\nkill -${signal} "$(cat '${root}/hook-pid')"`;
      if (policySignal) {
        writeFileSync(join(root, "bin/jq"), `#!/bin/sh\n${deliverSignal}\nexec '${jq}' "$@"\n`, { mode: 0o755 });
      }
      // Ignore TERM to exercise timeout's KILL grace period. The 10-second
      // self-exit also cleans up the fixture when testing the unfixed hook.
      writeFileSync(join(root, "bin/logger"), `#!/bin/sh
printf '%s\\n' "$*" >> '${root}/journal'
case "$*" in
  ${allowedEvent ? "*'SIGKILL Runner.Worker'*|*'EMERGENCY'*|*'refused:'*" : "*"})
    ${delayed ? `[ -f '${root}/death-observed' ] || { echo live-worker-at-containment-log >&2; exit 98; }` : ""}
    state=$(ps -o stat= -p "$FAKE_WORKER_PID" 2>/dev/null || true)
    case "$state" in ''|*Z*|*X*) ;; *) echo live-worker-at-containment-log >&2; exit 98 ;; esac
    ;;
esac
${mode.startsWith("hanging-logger") ? `exec ${JSON.stringify(process.execPath)} -e 'process.on("SIGTERM", () => {}); setTimeout(() => process.exit(0), 10000)'` : ""}
`, { mode: 0o755 });
      const unit = "actions.runner.halvo-dev-halvo.halvo-root.service";
      mkdirSync(join(root, "proc/self"));
      writeFileSync(join(root, "proc/self/cgroup"), `0::/system.slice/${unit}\n`);
      writeFileSync(join(root, "unit"), `${unit}\n`);
      const log = join(root, "fallback");
      const marker = join(root, "always-step");
      const script = join(root, "hook.sh");
      const uid = process.getuid?.() ?? 0;
      writeFileSync(join(root, "bin/id"), `#!/bin/sh\necho ${uid}\n`, { mode: 0o755 });
      // This stub contains the only service-stop path in the test. Its
      // SIGKILL models cgroup.kill and prevents the fake worker continuing.
      writeFileSync(join(root, "bin/sudo"), `#!/bin/sh
[ "$1" != -n ] || shift
case "$1" in
  /bin/sh)
    printf 'checked\\n' > '${root}/test-flag-called'
    ${mode === "forced-refusal" ? "exit 0" : mode === "sudo-denied" ? "exit 1" : "exit 3"} ;;
  /usr/local/lib/halvo-ci/cleanup.sh)
    printf 'called\\n' > '${root}/cleanup-called'
    ${cleanupSignal ? deliverSignal : ":"}
    ${cleanupFailure ? "exit 1" : "exit 0"} ;;
  systemd-run)
    echo "$*" > '${log}'
    ${mode.startsWith("helper-") ? `state=$(ps -o stat= -p "$FAKE_WORKER_PID" 2>/dev/null || true)
    case "$state" in ''|*Z*|*X*) echo ancestor-dead-before-helper >> '${log}' ;; *) echo live-worker-at-helper >> '${log}'; exit 99 ;; esac
    ${mode === "helper-cancelled-hook" ? 'kill -TERM "$PPID";' : ''} exit 1` : 'kill -KILL "$FAKE_WORKER_PID"; exit 0'}
    ;;
  systemctl)
    # Do NOT kill the fake worker: this case proves ancestor SIGKILL
    # already happened before waiting for a helper that then failed.
    echo "$*" >> '${log}'; exit 0
    ;;
  *) exit 99 ;;
esac
`, { mode: 0o755 });
      // Simulate delayed disappearance after SIGKILL until the third probe.
      // No timer controls the fixture; the real hook drives its progress.
      const killProbe = delayed || stillPresent ? `
kill() {
  if [ "$1" = -0 ] && [ "\${3:-}" = "$FAKE_WORKER_PID" ]; then
    probes=$((probes + 1))
    printf '%s\\n' "$probes" > '${root}/death-probes'
    ${stillPresent ? "return 0" : `[ "$probes" -ge 3 ] || return 0
    printf observed > '${root}/death-observed'`}
  fi
  builtin kill "$@"
}
probes=0
${stillPresent ? "sleep() { :; }" : ""}
` : "";
      writeFileSync(script, hook
        .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${join(root, "bin")}:${process.env.PATH ?? ""}'`)
        .replace("export PATH", `export PATH${killProbe}\nprintf '%s\\n' "$$" > '${root}/hook-pid'`)
        // Linux additionally exercises the actual kernel parent chain for
        // both successful containment cases. Other cases inject ambiguity.
        .replaceAll("/proc/", process.platform === "linux" && ["private", "shared"].includes(mode) ? "/proc/" : `${root}/proc/`)
        .replaceAll("/opt/actions-runner/.service", `${root}/unit`)
        .replaceAll("/opt/actions-runner/bin/Runner.Worker", worker)
        // Force ENOENT even on a developer machine with a system logger.
        .replace("logger -t", mode === "missing-logger" ? `'${root}/bin/missing-logger' -t` : "logger -t"));
      const event = join(root, "event.json");
      writeFileSync(event, JSON.stringify(allowedEvent
        ? { repository: { full_name: "halvo-dev/halvo" } }
        : { pull_request: { head: { repo: { full_name: "fork/halvo" } }, base: { repo: { full_name: "halvo-dev/halvo" } } } }));
      const driver = join(root, "driver.mjs");
      writeFileSync(driver, `import { spawnSync } from 'node:child_process';
import { mkdirSync, writeFileSync, symlinkSync } from 'node:fs';
const root = ${JSON.stringify(root)};
const mode = ${JSON.stringify(mode)};
const worker = process.pid;
const group = Number(spawnSync('ps', ['-o', 'pgid=', '-p', String(worker)], {encoding:'utf8'}).stdout.trim());
const record = (pid, parent, pgid, exe, uid = ${uid}) => {
  const path = root + '/proc/' + pid;
  mkdirSync(path, {recursive:true});
  writeFileSync(path + '/stat', pid + ' (a tricky ) comm) S ' + parent + ' ' + pgid + ' ' + Array(16).fill(0).join(' ') + ' 123\\n');
  writeFileSync(path + '/status', 'Uid:\\t' + Array(4).fill(uid).join('\\t') + '\\n');
  writeFileSync(path + '/cgroup', '0::/system.slice/${unit}\\n');
  symlinkSync(exe, path + '/exe');
};
record(process.ppid, 1, mode === 'shared' ? group : 99999997, '/opt/actions-runner/bin/Runner.Listener');
record(worker, mode === 'multiple' ? 99999999 : process.ppid, group,
  mode === 'wrong-executable' || mode.startsWith('helper-') || mode === 'hanging-logger-fallback' || mode === 'delayed-worker-fallback' || mode === 'ancestor-still-present' ? '/wrong/Runner.Worker' : process.execPath, mode === 'wrong-user' ? ${uid + 1} : ${uid});
if (mode === 'missing-proc') writeFileSync(root + '/proc/' + worker + '/stat', 'invalid\\n');
if (mode === 'multiple') record(99999999, 1, group, process.execPath);
if (mode === 'outside-member') record(99999998, 1, group, '/unrelated');
const wrapper = root + '/wrapper.sh';
// No wait/sleep race: the wrapper records itself before exec'ing the hook.
writeFileSync(wrapper, '#!/bin/bash\\nmkdir -p "${root}/proc/$$"\\nprintf "%s (hook) S %s %s 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 123\\n" "$$" "$PPID" "' + group + '" > "${root}/proc/$$/stat"\\nln -s /bin/bash "${root}/proc/$$/exe"\\nexec bash "${script}"\\n');
spawnSync(${JSON.stringify(signalEnv)}, ['--default-signal=INT,TERM', 'bash', wrapper], {stdio:'inherit', env:{...process.env, FAKE_WORKER_PID:String(worker)}});
// Models the unconditional subsequent step in the vulnerable runner.
spawnSync(process.execPath, ['-e', 'require("node:fs").writeFileSync(process.argv[1], "ran")', ${JSON.stringify(marker)}]);
`);
      const result = await new Promise<{ code: number | null; signal: NodeJS.Signals | null; out: string }>((resolve, reject) => {
        // A separate disposable listener isolates even a group-kill
        // regression from the harness and the developer's process group.
        const listener = `const {spawn} = require('node:child_process');
const started = performance.now();
const r = spawn(${JSON.stringify(worker)}, [${JSON.stringify(driver)}], {detached:${mode !== "shared"}});
r.stdout.pipe(process.stdout); r.stderr.pipe(process.stderr);
r.on('error', (err) => { throw err; });
r.on('exit', (code, signal) => {
  if (signal !== 'SIGKILL') { console.error(JSON.stringify({code,signal})); process.exitCode = 1; return; }
  console.log('WORKER KILLED MS=' + Math.ceil(performance.now() - started));
  console.log('LISTENER SURVIVED');
});`;
        const child = spawn(process.execPath, ["-e", listener], {
          detached: true,
          env: { ...process.env, GITHUB_REPOSITORY: "halvo-dev/halvo", GITHUB_EVENT_NAME: allowedEvent ? "push" : "pull_request", GITHUB_EVENT_PATH: event },
          stdio: ["ignore", "pipe", "pipe"],
        });
        let out = "";
        child.stdout.on("data", (data: Buffer) => { out += data.toString(); });
        child.stderr.on("data", (data: Buffer) => { out += data.toString(); });
        child.on("error", reject);
        child.on("close", (code, signal) => resolve({ code, signal, out }));
      });
      assert.equal(existsSync(marker), false, `${mode}: subsequent step started`);
      assert.equal(result.code, 0, `${mode}: ${JSON.stringify(result)}`);
      assert.match(result.out, /LISTENER SURVIVED/);
      assert.doesNotMatch(result.out, /live-worker-at-containment-log/);
      if (mode === "missing-logger") {
        assert.equal(existsSync(join(root, "journal")), false);
        assert.match(result.out, /missing-logger.*(No such file|not found)/);
      } else {
        const journal = readFileSync(join(root, "journal"), "utf8");
        if (cleanupFailure) assert.match(journal, /cleanup exit=1;/);
        else assert.doesNotMatch(journal, /cleanup exit=/);
        assert.match(journal, /SIGKILL Runner.Worker|EMERGENCY/);
      }
      if (delayed || stillPresent) {
        const probes = Number(readFileSync(join(root, "death-probes"), "utf8").trim());
        if (delayed) {
          assert.ok(probes >= 3, `${mode}: death was not observed`);
          assert.doesNotMatch(result.out, /containment wait expired/);
        } else {
          assert.equal(probes, 41, `${mode}: disappearance wait was not bounded`);
          assert.match(result.out, /containment wait expired after 2 seconds; still present pids=/);
          assert.match(readFileSync(join(root, "journal"), "utf8"), /containment wait expired[^\n]*\n[^\n]*(SIGKILL Runner.Worker|EMERGENCY)/);
        }
      }
      const killedMs = Number(/WORKER KILLED MS=(\d+)/.exec(result.out)?.[1]);
      assert.equal(existsSync(join(root, "cleanup-called")), cleanupFailure, `${mode}: refused event entered cleanup`);
      assert.equal(existsSync(join(root, "test-flag-called")), allowedEvent, `${mode}: refused event waited for sudo`);
      if (policySignal || cleanupSignal) {
        assert.equal(readFileSync(join(root, "signal-delivered"), "utf8"), `${signal}\n`);
        assert.ok(killedMs < 3_000, `${mode}: cancellation delayed containment by ${killedMs} ms`);
        t.diagnostic(`${mode}: worker killed after ${killedMs} ms, no always step`);
      }
      if (mode === "hanging-logger" || mode === "hanging-logger-fallback") assert.ok(killedMs < 3_000, `${mode}: worker survived ${killedMs} ms`);
      if (mode === "missing-logger") assert.ok(killedMs < 3_000, `${mode}: worker survived ${killedMs} ms`);
      if (mode.includes("logger")) t.diagnostic(`${mode}: worker killed after ${killedMs} ms`);
      const fallback = ["wrong-executable", "wrong-user", "multiple", "missing-proc", "helper-failure", "helper-cancelled-hook", "hanging-logger-fallback", "delayed-worker-fallback", "ancestor-still-present"].includes(mode);
      assert.equal(existsSync(log), fallback, `${mode}: ${result.out}`);
      if (fallback) {
        assert.match(result.out, /EMERGENCY/);
        assert.match(readFileSync(log, "utf8"), /^systemd-run --quiet --wait --collect \/usr\/local\/lib\/halvo-ci\/job-hook.sh --stop-runner/);
        if (mode.startsWith("helper-")) {
          const calls = readFileSync(log, "utf8").trim().split("\n");
          assert.equal(calls[1], "ancestor-dead-before-helper");
          assert.match(result.out, /root helper failed/);
          assert.deepEqual(calls.slice(2), [
            `systemctl stop --no-block ${unit}`, `systemctl kill --kill-whom=all --signal=SIGKILL ${unit}`, `systemctl stop ${unit}`,
          ]);
        }
      } else {
        assert.match(result.out, new RegExp(`private process group=${mode === "shared" || mode === "outside-member" ? 0 : 1}`));
      }
      if (mode === "sudo-denied") assert.match(result.out, /cannot inspect the root-owned live-test flag/);
      // Reaching here in shared mode proves the listener/test parent survived.
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0339 AC-01
it("stops the unit and kills its remaining cgroup in the root fallback", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-stop-runner-"));
  try {
    const unit = "actions.runner.halvo-dev-halvo.halvo-root.service";
    const group = `/system.slice/${unit}`;
    mkdirSync(join(dir, "bin"));
    mkdirSync(join(dir, "cgroup", group), { recursive: true });
    writeFileSync(join(dir, "bin/logger"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    installHookTimeout(join(dir, "bin"));
    const kill = join(dir, "cgroup", group, "cgroup.kill");
    writeFileSync(join(dir, "unit"), `${unit}\n`);
    writeFileSync(join(dir, "cgroup", group, "cgroup.events"), "populated 0\n");
    writeFileSync(join(dir, "bin/id"), "#!/bin/sh\necho 0\n", { mode: 0o755 });
    writeFileSync(join(dir, "bin/hostname"), "#!/bin/sh\necho lima-halvo-root\n", { mode: 0o755 });
    writeFileSync(join(dir, "bin/systemctl"), `#!/bin/sh
echo "$*" >> '${dir}/calls'
case "$1" in
  show) echo "$STUB_CGROUP_PATH" ;;
  kill) printf '1\\n' > '${kill}'; exit 0 ;;
  stop)
    test "$(cat '${kill}')" = 1
    ;;
  is-active) test "$(cat '${kill}')" = 1 || exit 0; exit 3 ;;
  *) exit 99 ;;
esac
`, { mode: 0o755 });
    const script = join(dir, "hook.sh");
    writeFileSync(script, readPrivate("deploy/ci-runner/job-hook.sh")
      .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${dir}/bin:/usr/bin:/bin'`)
      .replaceAll("/opt/actions-runner/.service", `${dir}/unit`)
      .replaceAll("/sys/fs/cgroup", `${dir}/cgroup`));
    for (const populated of ["0", "1"]) {
      writeFileSync(kill, "");
      writeFileSync(join(dir, "calls"), "");
      writeFileSync(join(dir, "cgroup", group, "cgroup.events"), `populated ${populated}\n`);
      const r = spawnSync("bash", [script, "--stop-runner"], { encoding: "utf8", timeout: 2_000, env: { ...process.env, STUB_CGROUP_PATH: group } });
      assert.equal(r.status, populated === "0" ? 0 : 1, r.stdout + r.stderr);
      assert.equal(readFileSync(kill, "utf8"), "1\n");
      assert.deepEqual(readFileSync(join(dir, "calls"), "utf8").trim().split("\n"), [
        `show --property=ControlGroup --value ${unit}`, `stop ${unit}`,
        ...(populated === "0" ? [`is-active --quiet ${unit}`] : []),
      ]);
    }
    rmSync(kill);
    writeFileSync(join(dir, "calls"), "");
    writeFileSync(join(dir, "cgroup", group, "cgroup.events"), "populated 0\n");
    const oldKernel = spawnSync("bash", [script, "--stop-runner"], {
      encoding: "utf8", timeout: 2_000, env: { ...process.env, STUB_CGROUP_PATH: group },
    });
    assert.equal(oldKernel.status, 0, oldKernel.stdout + oldKernel.stderr);
    assert.deepEqual(readFileSync(join(dir, "calls"), "utf8").trim().split("\n"), [
      `show --property=ControlGroup --value ${unit}`, `kill --kill-whom=all --signal=SIGKILL ${unit}`,
      `stop ${unit}`, `is-active --quiet ${unit}`,
    ]);
    // Neither a forged unit path nor an unexpected cgroup may be targeted.
    writeFileSync(join(dir, "unit"), "../unrelated.service\n");
    writeFileSync(kill, "");
    const invalid = spawnSync("bash", [script, "--stop-runner"], { encoding: "utf8" });
    assert.notEqual(invalid.status, 0, invalid.stdout + invalid.stderr);
    assert.equal(readFileSync(kill, "utf8"), "");
    writeFileSync(join(dir, "unit"), `${unit}\n`);
    const outside = spawnSync("bash", [script, "--stop-runner"], {
      encoding: "utf8", env: { ...process.env, STUB_CGROUP_PATH: "/system.slice/unrelated.service" },
    });
    assert.notEqual(outside.status, 0, outside.stdout + outside.stderr);
    assert.equal(readFileSync(kill, "utf8"), "");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0339 AC-02
// Task: TASK-0339 AC-04
it("returns promptly after cleanup failure outside a worker without stopping the runner", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-manual-hook-"));
  try {
    mkdirSync(join(dir, "bin"));
    writeFileSync(join(dir, "bin/logger"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    installHookTimeout(join(dir, "bin"));
    mkdirSync(join(dir, "proc/self"), { recursive: true });
    writeFileSync(join(dir, "proc/self/cgroup"), "0::/user.slice/manual-verification.scope\n");
    writeFileSync(join(dir, "unit"), "actions.runner.halvo-dev-halvo.halvo-root.service\n");
    writeFileSync(join(dir, "bin/id"), "#!/bin/sh\necho 0\n", { mode: 0o755 });
    writeFileSync(join(dir, "bin/sudo"), `#!/bin/sh
[ "$1" != -n ] || shift
case "$1" in
  /bin/sh) exit 3 ;;
  /usr/local/lib/halvo-ci/cleanup.sh) echo "$*" >> '${dir}/calls'; exit 42 ;;
  *) echo "$*" >> '${dir}/calls'; exit 99 ;;
esac
`, { mode: 0o755 });
    const event = join(dir, "event.json");
    writeFileSync(event, JSON.stringify({ repository: { full_name: "halvo-dev/halvo" } }));
    const script = join(dir, "hook.sh");
    writeFileSync(script, readPrivate("deploy/ci-runner/job-hook.sh")
      .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${dir}/bin:/usr/bin:/bin'`)
      .replaceAll("/opt/actions-runner/.service", `${dir}/unit`)
      .replaceAll("/proc/", `${dir}/proc/`));
    const r = spawnSync("bash", [script], { encoding: "utf8", timeout: 2_000, env: {
      ...process.env, GITHUB_EVENT_NAME: "push", GITHUB_REPOSITORY: "halvo-dev/halvo", GITHUB_EVENT_PATH: event,
    } });
    assert.equal(r.status, 1, r.stdout + r.stderr);
    assert.equal(r.error, undefined);
    assert.match(r.stderr, /refused outside the runner cgroup/);
    assert.doesNotMatch(r.stderr, /EMERGENCY/);
    assert.equal(readFileSync(join(dir, "calls"), "utf8"), "/usr/local/lib/halvo-ci/cleanup.sh\n");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0339 AC-02
it("reports cgroup.kill availability on either VM without changing preflight state", { skip: RUNNER_SKIP }, () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-refusal-preflight-"));
  try {
    mkdirSync(join(dir, "bin"));
    const unit = "actions.runner.halvo-dev-halvo.halvo-root.service";
    const cgroup = `/system.slice/${unit}`;
    mkdirSync(join(dir, "cgroup", cgroup), { recursive: true });
    writeFileSync(join(dir, "unit"), `${unit}\n`);
    writeFileSync(join(dir, "bin/id"), "#!/bin/sh\necho 0\n", { mode: 0o755 });
    writeFileSync(join(dir, "bin/hostname"), '#!/bin/sh\necho "$STUB_HOST"\n', { mode: 0o755 });
    writeFileSync(join(dir, "bin/systemctl"), `#!/bin/sh
echo "$*" >> '${dir}/calls'
case "$2" in --property=ControlGroup) echo '${cgroup}' ;; --property=KillMode) echo control-group ;; *) exit 99 ;; esac
`, { mode: 0o755 });
    const script = join(dir, "preflight.sh");
    writeFileSync(script, readPrivate("deploy/ci-runner/test-refusal.sh")
      .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${dir}/bin:/usr/bin:/bin'`)
      .replaceAll("/opt/actions-runner/.service", `${dir}/unit`)
      .replaceAll("/sys/fs/cgroup", `${dir}/cgroup`));
    const kill = join(dir, "cgroup", cgroup, "cgroup.kill");
    for (const host of ["halvo-ci", "lima-halvo-root"]) {
      for (const present of [false, true]) {
        if (present) writeFileSync(kill, ""); else rmSync(kill, { force: true });
        writeFileSync(join(dir, "calls"), "");
        const r = spawnSync("bash", [script, "preflight"], { encoding: "utf8", env: { ...process.env, STUB_HOST: host } });
        assert.equal(r.status, 0, r.stdout + r.stderr);
        assert.ok(r.stdout.includes(`${host}: unit=${unit} cgroup=${cgroup} cgroup.kill=${present ? "available" : "unavailable"}`));
        assert.deepEqual(readFileSync(join(dir, "calls"), "utf8").trim().split("\n"), [
          `show --property=ControlGroup --value ${unit}`, `show --property=KillMode --value ${unit}`,
        ]);
        if (present) assert.equal(readFileSync(kill, "utf8"), "");
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

// Task: TASK-0339 AC-02
// Task: TASK-0339 AC-04
it("prepares an operator-only refusal probe and provisions whole-service containment", { skip: RUNNER_SKIP }, () => {
  const probe = readPrivate("deploy/ci-runner/test-refusal.sh");
  assert.match(probe, /test "\$\(id -u\)" = 0/);
  assert.match(probe, /install -d -o root -g root -m 0700 \/etc\/halvo-ci/);
  assert.match(probe, /install -o root -g root -m 0400 \/dev\/null "\$flag"/);
  assert.match(probe, /test ! -e "\$marker"/);
  assert.ok(probe.indexOf('rm -f -- "$flag"', probe.indexOf("  check)")) < probe.indexOf('test ! -e "$marker"'));
  const workflow = readPrivate("deploy/ci-runner/test-refusal.workflow.yml");
  assert.match(workflow, /workflow_dispatch:/);
  assert.match(workflow, /if: always\(\)/);
  assert.match(workflow, /always-ran/);
  assert.match(readPrivate("deploy/ci-runner/provision.sh"), /KillMode=control-group/);
  assert.match(readPrivate("deploy/ci-runner/service.sh"), /KillMode=control-group/);
  assert.match(readPrivate("deploy/ci-runner/verify.sh"), /--property=KillMode --value "\$unit"/);
});

// Clock tests execute the reviewed shell scripts below a temporary filesystem.
// Only external commands are stubbed; no VM or real system service is touched.
const clockFixture = () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-clock-"));
  for (const path of ["bin", "runner", "proc/self", "etc/systemd/system", "etc/chrony", "lib"]) {
    mkdirSync(join(dir, path), { recursive: true });
  }
  writeFileSync(join(dir, "runner/.runner"), "registration-presence-only\n");
  writeFileSync(join(dir, "runner/.service"), "actions.runner.halvo.test.service\n");
  writeFileSync(join(dir, "proc/uptime"), "10000.25 0.00\n");
  writeFileSync(join(dir, "proc/self/status"), "CapEff:\t000001ffffffffff\n");
  const stub = (name: string, body: string) => writeFileSync(join(dir, "bin", name), `#!/usr/bin/env bash\nset -eu\necho '${name}' \"$@\" >> \"$STUB_LOG\"\n${body}\n`, { mode: 0o755 });
  stub("id", "echo 0");
  stub("hostname", 'echo "${STUB_HOST:-lima-halvo-root}"');
  stub("systemd-detect-virt", "echo lxc");
  stub("install", 'args=(); while (($#)); do case "$1" in -o|-g) shift 2 ;; *) args+=("$1"); shift ;; esac; done\nexec /usr/bin/install "${args[@]}"');
  stub("flock", 'exit "${STUB_LOCK_BUSY:-0}"');
  stub("sleep", ":");
  stub("timeout", 'exit "${STUB_CLOCK_FAIL:-0}"');
  stub("systemctl", `case "$1" in
  cat) [ "\${STUB_NO_TIMESYNCD:-0}" != 1 ] || [ "$2" != systemd-timesyncd.service ] ;;
  is-enabled|is-active)
    if [ "$2" != --quiet ]; then
      if [ "\${STUB_DISABLE_RACE:-0}" = 1 ] && [ -f "$STUB_DIR/enabled-check" ]; then echo disabled; exit 1; fi
      touch "$STUB_DIR/enabled-check"
      echo "\${STUB_ENABLED:-enabled}"; [ "\${STUB_ENABLED:-enabled}" = enabled ]; exit $?;
    fi
    case "$3" in chrony.service|systemd-timesyncd.service) exit "\${STUB_COMPETING_TIME:-1}" ;; esac
    [ "$3" != "\${STUB_MISSING_SERVICE:-}" ] ;;
  show)
    case "$2" in
      --property=ActiveState)
        if [ "\${STUB_START_RACE:-0}" = 1 ] && [ -f "$STUB_DIR/active-check" ]; then echo active;
        else echo "\${STUB_ACTIVE:-inactive}"; touch "$STUB_DIR/active-check"; fi ;;
      --property=ExecMainStartTimestampMonotonic) echo "\${STUB_STARTED:-100}" ;;
      *) exit 1 ;;
    esac ;;
  start) exit "\${STUB_START_FAIL:-0}" ;;
esac`);
  stub("journalctl", '[ "${STUB_NO_REFUSAL:-0}" != 1 ] || exit 0\nprintf \'{"__MONOTONIC_TIMESTAMP":"%s"}\\n\' "${STUB_JOURNAL_TIME:-200}"');
  stub("chronyc", `case "$*" in
  '-c tracking')
    count=0; [ ! -f "$STUB_DIR/tracking-count" ] || read -r count < "$STUB_DIR/tracking-count"
    echo "$((count + 1))" > "$STUB_DIR/tracking-count"
    ref=1700000000
    if [ "$count" -gt 0 ] && [ "\${STUB_STALE:-0}" != 1 ]; then ref=1700000001; fi
    # chrony 4.5: refid,name,stratum,reftime,correction,last,rms,freq,residual,skew,delay,dispersion,interval,leap.
    printf 'AABBCCDD,192.0.2.1,2,%s,0.0,0.0,0.0,0.0,0.0,0.0,0.0,0.0,16.0,Normal\\n' "$ref" ;;
  'waitsync 20 1.9 0 1') exit "\${STUB_OFFSET_FAIL:-0}" ;;
  makestep) exit "\${STUB_STEP_FAIL:-0}" ;;
  online|'burst 1/2') ;;
  *) exit 1 ;;
esac`);
  for (const name of ["clock-setup.sh", "clock.sh", "clock-recovery.sh", "verify-clock.sh"]) {
    let source = readPrivate(`deploy/ci-runner/${name === "verify-clock.sh" ? "verify.sh" : name}`);
    if (name === "verify-clock.sh") {
      source = "set -euo pipefail\nhost=$(hostname)\n" + source.slice(source.indexOf("for service in halvo-ci-clock.service"), source.indexOf("unit=$(cat /opt/actions-runner/.service)"));
    }
    const script = source
      .replace("PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", `PATH='${join(dir, "bin")}:${process.env.PATH ?? ""}'`)
      .replaceAll("/opt/actions-runner", join(dir, "runner"))
      .replaceAll("/run/halvo-ci-clock-recovery", join(dir, "state"))
      .replaceAll("/proc/uptime", join(dir, "proc/uptime"))
      .replaceAll("/proc/self/status", join(dir, "proc/self/status"))
      .replaceAll("/etc/chrony", join(dir, "etc/chrony"))
      .replaceAll("/etc/systemd/system", join(dir, "etc/systemd/system"))
      .replaceAll("/opt/halvo-ci-source/deploy/ci-runner", dir)
      .replaceAll("/usr/local/lib/halvo-ci", join(dir, "lib"));
    writeFileSync(join(dir, name), script, { mode: 0o755 });
  }
  for (const name of ["chrony.conf", "chrony-observe.conf", "clock.service", "clock-observe.service", "clock-recovery.service", "clock-recovery.timer"]) {
    writeFileSync(join(dir, name), readPrivate(`deploy/ci-runner/${name}`));
  }
  copyFileSync(join(dir, "chrony.conf"), join(dir, "etc/chrony/chrony.conf"));
  const run = (name: string, args: string[] = [], env: Record<string, string> = {}) => {
    writeFileSync(join(dir, "calls"), "");
    const result = spawnSync("bash", [join(dir, name), ...args], {
      cwd: dir, encoding: "utf8", timeout: 5_000,
      env: { ...process.env, PATH: `${join(dir, "bin")}:${process.env.PATH ?? ""}`, STUB_DIR: dir, STUB_LOG: join(dir, "calls"), ...env },
    });
    return { status: result.status, out: result.stdout + result.stderr, calls: readFileSync(join(dir, "calls"), "utf8") };
  };
  return { dir, run, dispose: () => rmSync(dir, { recursive: true, force: true }) };
};

// Task: TASK-0344 AC-01
// Task: TASK-0344 AC-04
it("provisions Lima clock stepping and OrbStack observation with AppArmor-compatible config and a usable Unix socket", { skip: RUNNER_SKIP }, () => {
  const provision = readPrivate("deploy/ci-runner/provision.sh");
  assert.ok(provision.indexOf("systemctl mask --now chrony.service systemd-timesyncd.service") < provision.indexOf("apt-get install"));
  assert.match(readPrivate("deploy/ci-runner/provision.sh"), /packages=\([^\n]*chrony\n/);
  assert.match(readPrivate("deploy/ci-runner/provision.sh"), /bash \.\/clock-setup\.sh/);
  const conf = readPrivate("deploy/ci-runner/chrony.conf");
  assert.match(conf, /^makestep 1 -1$/m);
  assert.match(conf, /^pool ntp\.ubuntu\.com iburst minpoll 4 maxpoll 5$/m);
  assert.match(conf, /^pool 2\.ubuntu\.pool\.ntp\.org iburst minpoll 4 maxpoll 5$/m);
  const service = readPrivate("deploy/ci-runner/clock.service");
  assert.match(service, /ConditionCapability=CAP_SYS_TIME/);
  assert.match(service, /ConditionHost=lima-halvo-root/);
  assert.match(service, /ExecStart=\/usr\/sbin\/chronyd -n -u _chrony -f \/etc\/chrony\/chrony.conf/);
  assert.doesNotMatch(service, /ConditionVirtualization| -x\b/);
  const observer = readPrivate("deploy/ci-runner/clock-observe.service");
  assert.match(observer, /ConditionHost=halvo-ci/);
  assert.match(observer, /CapabilityBoundingSet=~CAP_SYS_TIME/);
  assert.match(observer, /ExecStart=\/usr\/sbin\/chronyd -n -x -u _chrony -f \/etc\/chrony\/chrony.conf/);
  assert.doesNotMatch(readPrivate("deploy/ci-runner/chrony-observe.conf"), /^makestep|^rtcsync/m);
  for (const unit of [service, observer]) {
    assert.match(unit, /ExecStartPre=\/usr\/bin\/install -d -o _chrony -g _chrony -m 0750 \/run\/chrony/);
    assert.doesNotMatch(unit, /RuntimeDirectory|\/etc\/halvo-ci/);
  }
  for (const host of ["halvo-ci", "lima-halvo-root"]) {
    const f = clockFixture();
    try {
      const first = f.run("clock-setup.sh", [], { STUB_HOST: host, STUB_NO_TIMESYNCD: "1" });
      assert.equal(first.status, 0, first.out);
      assert.match(first.calls, /mask --now chrony\.service systemd-timesyncd\.service/);
      assert.equal(readFileSync(join(f.dir, "etc/chrony/chrony.conf"), "utf8"), readPrivate(`deploy/ci-runner/${host === "halvo-ci" ? "chrony-observe.conf" : "chrony.conf"}`));
      assert.equal(readFileSync(join(f.dir, "etc/systemd/system/halvo-ci-clock.service"), "utf8"), host === "halvo-ci" ? observer : service);
      assert.match(first.calls, /enable --now halvo-ci-clock\.service halvo-ci-clock-recovery\.timer/);
      assert.match(first.calls, /restart halvo-ci-clock\.service/);
      assert.match(first.calls, /timeout 75 .*clock\.sh --check/);
      const again = f.run("clock-setup.sh", [], { STUB_HOST: host });
      assert.equal(again.status, 0, again.out);
      assert.match(again.calls, /mask --now chrony\.service systemd-timesyncd\.service/);
      assert.doesNotMatch(again.calls, /restart halvo-ci-clock\.service/);
      writeFileSync(join(f.dir, "proc/self/status"), "CapEff:\t0000000000000000\n");
      const denied = f.run("clock-setup.sh", [], { STUB_HOST: host });
      assert.equal(denied.status, host === "halvo-ci" ? 0 : 1, denied.out);
      if (host === "lima-halvo-root") {
        assert.match(denied.out, /CAP_SYS_TIME is required on the Lima runner/);
        assert.doesNotMatch(denied.calls, /install |enable /);
      }
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-01
// Task: TASK-0344 AC-04
it("requires a fresh synchronized clock below 2 seconds and refuses stale or unreachable NTP", { skip: RUNNER_SKIP }, () => {
  const verify = readPrivate("deploy/ci-runner/verify.sh");
  assert.match(verify, /for service in halvo-ci-clock\.service halvo-ci-clock-recovery\.timer; do\n {2}systemctl is-enabled --quiet "\$service"\n {2}systemctl is-active --quiet "\$service"\n/);
  assert.match(verify, /timeout 75 .*clock\.sh --check/);
  assert.match(verify, /A competing clock service is active/);
  for (const env of [{}, { STUB_OFFSET_FAIL: "1" }, { STUB_STALE: "1" }]) {
    const f = clockFixture();
    try {
      const run = f.run("clock.sh", ["--check"], env);
      assert.equal(run.status, Object.keys(env).length === 0 ? 0 : 1, run.out);
      assert.match(run.calls, /chronyc online\nchronyc burst 1\/2/);
      assert.doesNotMatch(run.calls, /chronyc makestep/);
      if ("STUB_STALE" in env) {
        assert.match(run.out, /No fresh NTP measurement/);
        assert.doesNotMatch(run.calls, /waitsync/);
      } else {
        assert.match(run.calls, /chronyc waitsync 20 1\.9 0 1/);
      }
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-01
// Task: TASK-0344 AC-04
it("verifies the clock service and recovery timer separately and rejects competition or bad clock checks", { skip: RUNNER_SKIP }, () => {
  for (const env of [{}, { STUB_MISSING_SERVICE: "halvo-ci-clock.service" }, { STUB_MISSING_SERVICE: "halvo-ci-clock-recovery.timer" }, { STUB_COMPETING_TIME: "0" }, { STUB_CLOCK_FAIL: "1" }]) {
    const f = clockFixture();
    try {
      assert.equal(f.run("clock-setup.sh").status, 0);
      const run = f.run("verify-clock.sh", [], env);
      assert.equal(run.status, Object.keys(env).length === 0 ? 0 : 1, run.out);
      if (Object.keys(env).length === 0) {
        assert.match(run.calls, /is-active --quiet halvo-ci-clock\.service/);
        assert.match(run.calls, /is-active --quiet halvo-ci-clock-recovery\.timer/);
        assert.match(run.calls, /timeout 75 .*clock\.sh --check/);
      }
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-01
// Task: TASK-0344 AC-02
it("never steps OrbStack's shared clock and restarts its runner only with a verified offset", { skip: RUNNER_SKIP }, () => {
  const f = clockFixture();
  try {
    const refused = f.run("clock.sh", ["--step"], { STUB_HOST: "halvo-ci" });
    assert.equal(refused.status, 1);
    assert.match(refused.out, /stepping is forbidden/);
    assert.doesNotMatch(refused.calls, /chronyc/);
    const skew = f.run("clock.sh", ["--check"], { STUB_HOST: "halvo-ci", STUB_OFFSET_FAIL: "1" });
    assert.equal(skew.status, 1);
    assert.match(skew.out, /orb restart halvo-ci/);
    assert.doesNotMatch(skew.calls, /makestep/);
    const healthy = f.run("clock-recovery.sh", [], { STUB_HOST: "halvo-ci" });
    assert.equal(healthy.status, 0, healthy.out);
    assert.match(healthy.calls, /clock\.sh --check/);
    assert.match(healthy.calls, /systemctl start /);
    assert.doesNotMatch(healthy.calls, /--step/);
    const bad = f.run("clock-recovery.sh", [], { STUB_HOST: "halvo-ci", STUB_CLOCK_FAIL: "1" });
    assert.equal(bad.status, 1);
    assert.doesNotMatch(bad.calls, /systemctl start |--step/);
  } finally { f.dispose(); }
});

// Task: TASK-0344 AC-02
it("steps only after a fresh sample and propagates step failures", { skip: RUNNER_SKIP }, () => {
  for (const env of [{}, { STUB_STEP_FAIL: "1" }]) {
    const f = clockFixture();
    try {
      const run = f.run("clock.sh", ["--step"], env);
      assert.equal(run.status, "STUB_STEP_FAIL" in env ? 1 : 0, run.out);
      assert.match(run.calls, /chronyc burst 1\/2\nchronyc -c tracking\nchronyc makestep/);
      if ("STUB_STEP_FAIL" in env) assert.doesNotMatch(run.calls, /waitsync/);
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-02
it("recovers only a stopped registered runner with a refusal in its latest boot invocation", { skip: RUNNER_SKIP }, () => {
  for (const mode of ["refused", "active", "activating", "deactivating", "no-refusal", "old-refusal", "never-started", "unregistered", "invalid-unit", "locked", "start-race", "disabled", "masked", "disable-race"]) {
    const f = clockFixture();
    try {
      if (mode === "unregistered") rmSync(join(f.dir, "runner/.runner"));
      if (mode === "invalid-unit") writeFileSync(join(f.dir, "runner/.service"), "unrelated.service\n");
      const run = f.run("clock-recovery.sh", [], {
        STUB_ACTIVE: ["active", "activating", "deactivating"].includes(mode) ? mode : "failed",
        STUB_NO_REFUSAL: mode === "no-refusal" ? "1" : "0",
        STUB_JOURNAL_TIME: mode === "old-refusal" ? "99" : "200",
        STUB_STARTED: mode === "never-started" ? "0" : "100",
        STUB_LOCK_BUSY: mode === "locked" ? "1" : "0",
        STUB_START_RACE: mode === "start-race" ? "1" : "0",
        STUB_ENABLED: ["disabled", "masked"].includes(mode) ? mode : "enabled",
        STUB_DISABLE_RACE: mode === "disable-race" ? "1" : "0",
      });
      assert.equal(run.status, mode === "invalid-unit" ? 1 : 0, `${mode}: ${run.out}`);
      assert.equal(run.calls.includes("systemctl start "), mode === "refused", mode);
      if (mode === "refused") {
        assert.match(run.calls, /journalctl --boot --unit actions\.runner\.halvo\.test\.service .*--grep=registration has been deleted/);
        assert.ok(run.calls.indexOf("clock.sh --step") < run.calls.indexOf("systemctl start "));
        assert.equal(readFileSync(join(f.dir, "state/attempts"), "utf8"), "10000\n");
      } else if (!["start-race", "disable-race"].includes(mode)) assert.doesNotMatch(run.calls, /clock\.sh --step/);
      assert.doesNotMatch(run.calls, /config\.sh|register\.sh|gh |\.credentials|cat .*\.runner/);
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-02
it("bounds attempts to three per rolling monotonic hour, including failed clock checks and starts", { skip: RUNNER_SKIP }, () => {
  for (const failure of ["none", "clock", "start"]) {
    const f = clockFixture();
    try {
      for (let attempt = 0; attempt < 4; attempt++) {
        const run = f.run("clock-recovery.sh", [], {
          STUB_CLOCK_FAIL: failure === "clock" ? "1" : "0", STUB_START_FAIL: failure === "start" ? "1" : "0",
        });
        assert.equal(run.status, attempt === 3 || failure === "none" ? 0 : 1, run.out);
        assert.equal(run.calls.includes("clock.sh --step"), attempt < 3);
        if (failure === "clock") assert.doesNotMatch(run.calls, /systemctl start /);
        if (attempt === 3) assert.match(run.out, /3 attempts per rolling hour/);
      }
      // Exactly 3,600 uptime seconds releases the budget, even across a wall-clock step.
      writeFileSync(join(f.dir, "proc/uptime"), "13599.99 0\n");
      assert.doesNotMatch(f.run("clock-recovery.sh").calls, /clock\.sh --step/);
      writeFileSync(join(f.dir, "proc/uptime"), "13600.00 0\n");
      const next = f.run("clock-recovery.sh");
      assert.equal(next.status, 0, next.out);
      assert.match(next.calls, /clock\.sh --step/);
      assert.equal(readFileSync(join(f.dir, "state/attempts"), "utf8"), "13600\n");
    } finally { f.dispose(); }
  }
});

// Task: TASK-0344 AC-03
// Task: TASK-0344 AC-04
it("documents after-sleep recovery and checks the runner every minute without re-registering", { skip: RUNNER_SKIP }, () => {
  const timer = readPrivate("deploy/ci-runner/clock-recovery.timer");
  assert.match(timer, /^OnBootSec=1min$/m);
  assert.match(timer, /^OnUnitActiveSec=1min$/m);
  assert.match(readPrivate("deploy/ci-runner/clock-recovery.service"), /TimeoutStartSec=90s/);
  const docs = readPrivate("docs/dev/ci-runner.md");
  assert.match(docs, /^## After the Mac slept$/m);
  assert.match(docs, /clock\.sh --step/);
  assert.match(docs, /orb restart halvo-ci/);
  assert.match(docs, /CAP_SYS_TIME/);
  assert.match(docs, /three attempts per\s+rolling hour/);
  assert.match(docs, /systemctl stop halvo-ci-clock-recovery\.timer halvo-ci-clock-recovery\.service/);
  assert.match(docs, /rm -f -- \/run\/halvo-ci-clock-recovery\/attempts/);
  assert.doesNotMatch(docs, /orb -m halvo-ci[^\n]*clock\.sh --step/);
});

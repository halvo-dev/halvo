# test/install – nested-VM regression (SPEC-0012 D25, D60, AC-09)

`fresh-vm.sh` guards the install path on a really fresh system: an
Ubuntu 24.04 cloud image (pinned by SHA-256) boots under KVM, and the
scenario of `freshvm/flow.go` runs against it:

1. A tampered package and an expired channel index are refused by the
   installer before anything is installed (no Halvo, PostgreSQL or Docker
   package, no PGDG source, no `halvo.env`).
2. `curl … install.sh | bash` → the setup wizard through the API (setup
   code from the terminal output, the root admin, the first TOTP factor of
   ADR-0029, the terminal-only steps skipped) → `node.sh --local` with the
   token in a `0600` file → Paper from a local, signed egg index → Paper
   reachable over TCP on the published allocation. From the install
   command, the setup API must answer over TLS within 120 seconds. Paper
   has a **900-second regression ceiling**, which is not its performance
   target. The report compares its actual time separately with the
   **300-second target** and states whether it was met; Jonas's decision
   of 2026-11-28 makes that target nonblocking for release for now
   (SPEC-0012 D60). Both hard-limit failures are retained while
   update/rollback checks continue. The node command uses the URL and pin
   returned for the UI; the test never repairs a missing UI fingerprint
   with the setup terminal's fingerprint (audit T1).
3. Two database logins: `halvo_owner` with CREATEROLE and the runtime login
   `halvo` without CREATEROLE and without ADMIN on `halvo_activity_owner`
   (D43, SPEC-0008 D62).
4. Panel update and daemon update with Paper running (its container's
   start time is unchanged).
5. Downgrades are refused: the panel API (422), the installer and a daemon
   run.
6. A broken release (its panel refuses `serve`, its daemon refuses `run`
   and `doctor`): the panel and the daemon roll back to the previous
   version, Paper keeps running.

`report.md` in `WORK/artifacts/` lists every step with its time (the CI
job summary). On a failure the guest's journal and install logs are
collected next to it.

This nested qcow2 runner does not establish RC VPS performance acceptance.
The release candidate's fresh-VPS run records both times and its hardware,
storage, CPU/RAM, link and load conditions in the
RC-INSTALL-BUDGET row of the maintainers' release checklist.
The panel's 120-second limit stays hard; the first Paper TCP time is
recorded against 300 seconds without making it a release blocker.

## Running it

```sh
task test:fresh-vm WORK=/tmp/halvo-fresh-vm        # build and run (the CI job)
test/install/fresh-vm.sh build /tmp/halvo-fresh-vm # Go, pnpm, dpkg-deb or Docker
test/install/fresh-vm.sh run /tmp/halvo-fresh-vm   # /dev/kvm, qemu, cloud-image-utils
```

`build` and `run` may run on different hosts: `run` needs only
`WORK/{site,phases,tls,bin/freshvm,bin/install-command.ts,build.env}` and
never the private key. `run` also needs Node.js >=24.11, the project's
existing runtime, to execute the actual UI command formatter without
reimplementing or repairing its output. The guest's `tc` ingress redirect
and IFB/TBF queue shape all downloads to 100 Mbit/s (1 MiB burst, 100 ms
queue limit); no game image or download
is preloaded. The report records host CPU/load, guest CPU/memory and the
network limit. Installer phase lines, Docker event timestamps and game
console timestamps are retained in `guest-commands.log` for phase analysis,
together with the guest's dpkg.log and apt term.log step timeline, the
apt-daily/unattended-upgrades journal and a `vmstat` sample every 5 seconds
(CPU steal, iowait, blocked processes; TASK-0261). A failed run's
`guest-diagnostics.txt` carries the same timeline.
The throwaway guest disk uses qemu's `cache=unsafe`
(`HALVO_FRESH_VM_DISK_CACHE`, default `unsafe`; `writeback` is qemu's
default) and the guest's sshd skips pam_motd. On the maintainers' test VM the guest runs
three virtualization levels deep: with flushes reaching the outermost
storage, virtio-blk saturated while dpkg unpacked Docker beside the
panel's PostgreSQL (node apt-install ~150 s instead of ~40 s), and each of
the harness's ~80 ssh logins ran landscape-sysinfo for 5-10 s of a vCPU
(TASK-0261). Neither changes what the installers do; the report's
measurement conditions name both.
### Ubuntu mirror, disk space and cleanup (TASK-0316)

The panel's apt-get update fetches ~40 MB of Ubuntu indexes inside the
timed 120 seconds. On 2026-12-01 the maintainers' test VM reached archive.ubuntu.com's
servers at 0.03–0.5 MB/s instead of the usual ~4 MB/s (40.1 MB in 74 s,
apt-update phase 87 s instead of 9–26 s), which alone pushed the panel to
2m32s/2m49s; de.archive.ubuntu.com answered at ~8 MB/s at the same time.

- `HALVO_FRESH_VM_APT_MIRROR` (an http(s) URL of an Ubuntu mirror, default
  empty: the image's archive.ubuntu.com and security.ubuntu.com) replaces
  the guest's main and security sources through cloud-init. The installers
  are unchanged; a real VPS also uses its provider's or country's mirror.
- Before the scenario the host downloads one index (`noble-updates/main`
  `Packages.xz`) from the mirror the guest will use. The report's
  measurement conditions name the mirror and that throughput, so a slow
  mirror shows up next to a slow apt-update phase. `guest-commands.log`
  keeps apt's `Fetched … in …` lines.
- `build` fails at once when the file system under WORK has less than
  `HALVO_FRESH_VM_MIN_FREE_MIB` (default 6144) free, `run` when it has less
  than that minus 1024 (the build's share), and `evidence.py` before it
  starts. A full disk otherwise stalls the guest mid-run (TASK-0301 run 1).
- `all` prunes WORK after the run, pass or fail: the binaries, packages,
  release site, backup binaries, VM files, keys and TLS files go;
  `artifacts/` (report, guest commands and diagnostics, console and
  release-host logs) and `build.env` stay. `evidence.py` prunes after its
  record is written; `WORK.evidence.log` stays next to WORK and the record
  and TSV are in the release evidence (`fresh-vm/`). `run` alone keeps the
  build so it can be run again. `HALVO_FRESH_VM_KEEP_BUILD=1` keeps
  everything; `fresh-vm.sh prune WORK` prunes an old work directory by
  hand. The guest overlay was already deleted after every run; its final
  size is now logged. The cloud image cache and Go's build cache stay.

The run uses `127.0.0.1:10022` (guest ssh), `10443` (guest panel) and
`10444` (the release host); `HALVO_FRESH_VM_*` in `fresh-vm.sh` change
them and the VM size. KVM is required; the script refuses to fall back to
TCG.

## Remote mode: an existing host (TASK-0250)

`fresh-vm.sh remote WORK` runs the same scenario against an existing,
freshly installed amd64 host instead of the nested VM, for example a
test VPS:

```sh
HALVO_FRESH_VM_DISTRO=resolute HALVO_FRESH_VM_ORIGIN_IP=127.0.0.1 \
  test/install/fresh-vm.sh build /tmp/halvo-vps          # the host's codename
HALVO_FRESH_VM_TARGET=root@203.0.113.7 HALVO_FRESH_VM_SSH_KEY=~/.ssh/test_vps \
  test/install/fresh-vm.sh remote /tmp/halvo-vps
```

- The artifacts are the same test-signed `halvo_testkeys,halvo_e2e` builds;
  the build records its distribution and origin in `build.env`, and `run`
  and `remote` refuse a build made for the other target.
- The release host runs on this machine; an `ssh -R` reverse tunnel makes it
  `https://127.0.0.1:10444` on the host. The host trusts the run's
  throwaway CA only while the scenario runs; the test-origin drop-ins of
  `halvo.service`/`halvod.service` stay (inert without the tunnel).
- A preflight refuses a host that is not the build's codename/amd64, already
  has Halvo, PostgreSQL 18 or Docker CE, or fails `apt-get check`, and
  waits for a running apt-daily/unattended-upgrades job (the installers do
  not wait for the dpkg lock).
- No ingress shaping. Before the scenario the run records the host's
  hardware and load, the download speed from its Ubuntu mirror and
  deb.debian.org, and the tunnel's throughput (a 64 MiB probe) in
  `artifacts/remote-conditions.txt` and the report.
- The panel is reached at `https://<host>` (`HALVO_FRESH_VM_PANEL_URL`),
  Paper's CPU limit is 100 % per host vCPU (`HALVO_FRESH_VM_SERVER_CPU`),
  and `HALVO_FRESH_VM_SKIP_UPDATES=1` leaves out the update, downgrade and
  rollback steps. With them, the host ends on the newest good release
  (the rollback target) with Paper running.
- Right after the timed path, the root admin's login (username, email,
  password, TOTP secret, `otpauth://` URI, recovery codes) is written to
  `HALVO_FRESH_VM_HANDOVER` (default `/root/halvo-handover.txt`, `0600
  root`) through the script on ssh's stdin. The log, the report and errors
  never contain these values (they are also redacted from command output).
- `HALVO_FRESH_VM_PUBLIC_URL=https://staging.example.test` passes an explicit
  public URL to the installer; the node is enrolled against that URL and
  advertises the same host on port 8443. Ensure the host resolves its own
  name to the origin address when a proxy fronts the panel.
- `HALVO_FRESH_VM_EDGE=cloudflare` applies `security.edge` through the
  authenticated settings API after admin setup and before node enrollment.
- `HALVO_FRESH_VM_HANDOVER=local:/absolute/path/admin.txt` writes the login
  atomically on the machine running the harness (0600), without sending
  the handover to the VPS. The parent directory must already exist.

## Rootless Docker (TASK-0585)

`rootless.sh` starts a machine with systemd in a privileged container, for a
node with a rootless Docker. It needs Docker and no KVM.

```sh
test/install/rootless.sh daemon ubuntu:24.04   # also ubuntu:26.04, debian:12, debian:13
```

`daemon` runs the functions of `node.sh` that set up the rootless Docker and
then every test with the build tag `halvo_rootless` against it: the
conditions, the S-15 attacks with their negative control, the quarantine,
mounts, limits, disk quotas and ports below 1024. Without
`HALVO_ROOTLESS_DOCKER`, which the script sets, these tests fail.

The whole path, from the install commands to Paper with the update steps:

```sh
test/install/rootless.sh install /tmp/halvo-rootless   # also Go, pnpm and Node.js
```

`install` builds the packages for the architecture of Docker, starts an Ubuntu
24.04 with `up` and runs the scenario against it with `remote`. The report and
the logs are in `artifacts/` of the work directory. CI runs `daemon` for the
changes that can break it and `install` on `main` ([CI](../../docs/dev/ci.md)).

`up` alone leaves the machine running, for example to look around after a
scenario or to install another system:

```sh
ip=$(test/install/rootless.sh up halvo-rootless ~/.ssh/test.pub debian:13)
ssh -i ~/.ssh/test "root@$ip"
test/install/rootless.sh down halvo-rootless
```

- `HALVO_FRESH_VM_ARCH` (`amd64` by default, or `arm64`) is the architecture
  of the build; it must be the one of the container.
- `HALVO_FRESH_VM_DOCKER_MODE=rootless` adds `--docker-mode rootless` to the
  node command and works for `run` and `remote`, too.
- A container uses the kernel of the machine that runs it, on Linux with its
  modules. A real boot and Ubuntu's AppArmor limit on user namespaces are only
  tested by `run` under KVM or `remote` on a real server.

## Destructive VPS purge regression (TASK-0331)

Run only after the coordinator authorizes wiping the test VPS. Pass that
target and SSH identity explicitly to `vps-purge.py`; it sends the script using
`ssh ... 'bash -s'` on stdin. Start with a fresh test-signed integration
build installed through the remote scenario above, including Paper.

```sh
# Use a private evidence directory outside the public test tree.
EVIDENCE=/absolute/private/evidence/vps
python3 -B test/install/vps-purge.py --allow-wipe --target root@TEST_VPS \
  --ssh-key /path/to/authorized/key \
  --output "$EVIDENCE/purge.json"
gzip -9n "$EVIDENCE/purge.json"
python3 -B -m unittest discover -s test/install -p 'test_*.py'
python3 -B test/install/vps-purge.py --recheck "$EVIDENCE/purge.json.gz" \
  --output "$EVIDENCE/rechecked.json"
gzip -9n "$EVIDENCE/rechecked.json"
```

The runner copies the binaries before package removal, adds a bind mount
below the servers path and one outside it, and starts a sleeping foreign
container from the already-local installer image (`--pull never`). It
captures before/refusal/panel/after/post-rerun inventories, then checks
panel-first purge and single-line, quiet re-runs. It records timings, exit
codes, stdout and stderr. Every unexpected delta fails the run. The outside
mount and its source must survive, as must the foreign container in the
running state with its overlay and network-namespace mounts.
`--recheck` validates saved inventories without connecting to a host and
requires a different output file so the original evidence is retained.
It accepts plain `.json` and gzip-compressed `.json.gz` snapshots. Archive
snapshots with `gzip -9n` to omit timestamps and source names from the header.
It also rechecks the recorded re-run output; extra status lines fail the
quiet requirement even when both commands returned zero. Schema 2 stores
the post-rerun snapshot and recomputes all phase diffs offline. Historical
schema-1 records lack these observations and cannot claim complete schema-2
validation; they remain historical evidence.

Snapshots include recursive `/etc`, Halvo data directories, `/var/log/halvo`
and the harness's own fixture directory. They inventory `/var/lib`,
`/var/log`, `/usr/local`, `/home`, `/root`, `/opt` and `/srv` one level deep,
plus exact package-owned files (including installed binaries and units) and
the documented must-survive paths. They also record mounts/options,
users/groups, nft table names, Docker container IDs/names/states,
networks/images and PostgreSQL role flags/database names. Docker inspection
reads only server labels, `GraphDriver.Data.MergedDir` and
`NetworkSettings.SandboxKey`, never container environment variables.

No configuration contents, passwords or database rows are collected. The
only content reads are known non-secret sentinels created by this harness.
Non-Halvo regular files retain size and mtime, except OS log files and the
test XFS backing image, whose contents legitimately change during service
and filesystem activity. Their names/modes/owners are still compared.
Documented survivor files retain size/mtime even inside Halvo's data paths.
Mutable PostgreSQL, Docker and dpkg storage internals and unrelated nested
trees below the shallow roots are not recursively inventoried; resource
inventories cover their relevant objects. File contents, xattrs, nft rule
contents, and writes preserving both size and mtime are outside this scope.

The panel intermediate snapshot uses only the panel's paths, package files,
units, credential mount, database and exact role names. Any node config,
data, container or mount delta fails that stage before node purge runs.
The full purge plan adds only the node's documented entries, Halvo network
and table, and Halvo containers identified by matching server name/label.
Docker overlay/netns mount removals are permitted only for exact paths
inspected before purge and bound to those removed container IDs. There is
no blanket Docker-directory mount allowance.

The documented Docker provenance markers, Docker config/source/key, PGDG
source/key, user-created `credentials/registry-auth` and an operator-state
sentinel must survive with the same metadata. The harness creates only the
two non-secret user-file fixtures, with exclusive creation; it never
overwrites an operator's existing registry credentials. Users/groups,
third-party images, Docker/PostgreSQL and unrelated mounts must stay.
Fixtures and copied binaries remain in `/opt/halvo-purge-fixture` and
`/mnt/halvo-purge-outside` for inspection, along with the foreign container
and user-file sentinels. Remove only these task-created fixtures separately
after evidence is saved; reinstall staging afterwards.

Keep VPS evidence in the maintainers' private evidence directory; the
entire `test/install` tree is public. TASK-0331 uses the existing VPS report
format with compressed snapshots and a compact text diff summary. It is a
pre-RC test-signed run, not D24 or release candidate evidence from `evidence.py`.
- The report is headed as a test-signed pre-RC run: it is not the
  RC-INSTALL-BUDGET record, which needs the rc.1 artifacts.

## Update mode: update a remote install in place (TASK-0276)

A throwaway key per build means a host installed by one build cannot take
the next one: every refresh was a purge and a fresh install, with new
users, a new TOTP and a new node certificate. With a persistent test key,
a host installed once takes later builds the way an operator updates:

```sh
export HALVO_FRESH_VM_KEY_DIR=~/halvo-test-release-key   # outside the repo
HALVO_FRESH_VM_DISTRO=resolute HALVO_FRESH_VM_ORIGIN_IP=127.0.0.1 \
  test/install/fresh-vm.sh build /tmp/halvo-vps-next
HALVO_FRESH_VM_TARGET=root@203.0.113.7 HALVO_FRESH_VM_SSH_KEY=~/.ssh/test_vps \
  test/install/fresh-vm.sh update /tmp/halvo-vps-next
```

A host installed by `remote` with the same `HALVO_FRESH_VM_KEY_DIR` is
ready for `update`. A host installed before the key directory existed
needs `fresh-vm.sh trust WORK` once (see below).

- `HALVO_FRESH_VM_KEY_DIR` (absolute, outside the repository) keeps the
  minisign test key in `key/` (`0700`, seed and id `0600`) and the release
  host's TLS CA in `ca/` (`ca.key` `0600`, valid two years). `build` reuses
  both, or creates them there on first use, and issues each build a new
  server certificate from that CA. They are test keys like the throwaway
  ones: only `halvo_testkeys` builds trust the minisign key, only hosts
  with the trust file below trust the CA, and nothing prints a private
  key. Lose the directory and the next refresh is a fresh install again.
- A host trusts the persistent CA through
  `/usr/local/share/ca-certificates/halvo-test-release-ca.crt` (test only;
  `rm` it and run `update-ca-certificates --fresh` to undo it). `remote`
  with a key directory writes it and keeps it after the scenario.
  `fresh-vm.sh trust WORK` installs it on an existing install and restarts
  `halvo` and `halvod` once, because Go reads the system roots once per
  process; Paper keeps running through that restart.
- Versions only go up. Such a build numbers its three releases
  `0.91.N+1`, `0.91.N+2` and `0.91.N+3` from the counter file `last-patch`
  in the key directory and stores `N+3`, so every build is newer than the
  previous build and than the `0.90.x` releases of the scenario. The
  packages accept updates from `0.90.0` on (`min_upgrade_from`).
- The host must already have an install from a build with the same key
  (`remote` with that `HALVO_FRESH_VM_KEY_DIR`, or the TASK-0276 VPS, whose
  install's key was moved into the directory). `update` refuses a build
  without a key directory.
- `update` serves the build through the same `ssh -R` tunnel. It refuses
  a host whose trust file differs from the build's CA and restarts
  nothing outside the update itself.
- It signs in with the handover file (`HALVO_FRESH_VM_HANDOVER`; read over
  ssh into memory, never printed or logged), picks up the build's
  second release (`0.91.N+2`) through the normal update check, and runs
  the panel update and the daemon update through the API. Both must
  succeed; the panel and the node must report the new version, and the
  Paper container must be the same one (same Docker `StartedAt`). Finally a
  new session signs in with the handover password and the next TOTP code.
- The times are in `artifacts/update-report.md`; the checks after the run
  (panel HTTP, Paper TCP, installed package versions) are in
  `artifacts/update-checks.txt`.

## D24 acceptance evidence (TASK-0214)

Run the candidate from a clean, committed checkout on a Linux host with
nested KVM, under a host-wide lock and with `GOFLAGS=-p=1` (the
maintainers use a shared test VM and send every command to it as a
script). The work directory must be new and outside the repository:

```sh
exec 9</var/lock/halvo-vm.lock
flock 9
export GOFLAGS=-p=1 HALVO_FRESH_VM_APT_MIRROR=http://de.archive.ubuntu.com/ubuntu
python3 test/install/evidence.py --work /var/tmp/halvo-fresh-vm-candidate
```

The maintainers' test VM uses the German country mirror because
archive.ubuntu.com is unreliably slow from there (see above); the record's measurement
conditions name it.

The runner builds the candidate, then runs `TestFreshVMAcceptance` with
the `halvo_freshvm` build tag. It invokes the existing `fresh-vm.sh run`
scenario, with every install, budget, update and rollback check intact.
Normal Go suites do not compile this tagged test; no skipped CI result
can stand in for the expensive run. Build output and Go test JSON remain
in `WORK.evidence.log`; the runner derives the TSV from the acceptance
test's final Go JSON event and writes a D24 Markdown record and sidecar
in the release evidence (`fresh-vm/`), including failures. A missing
passing test result cannot produce successful evidence.

`accheck` maps only this evidence kind to the E-class `e2e-fresh-vm` job,
requires a unique zero exit code and the existing commit/tree match, and
keeps the online egg class separate. Commit the implementation first;
the following evidence commit may only add evidence files. A release
candidate needs its own fresh, candidate-matched record, like every D24
kind; this run does not replace RC-INSTALL-BUDGET or Jonas's approvals.

After copying the evidence back into the same candidate checkout, verify:

```sh
go test -tags halvo_evidence ./tools/accheck -run '^TestCandidateFreshVMEvidence$' -v
```

This results-mode check requires AC-09 to be covered using actual D24
evidence. A repository-wide `accheck -results` additionally needs that
candidate's other CI result bundles; the focused check does not fabricate
their outcomes. For local unit coverage of evidence rendering and JSON
conversion, run `python3 -B -m unittest discover -s test/install -p 'test_*.py'`.

## Test keys and test builds

- `build` generates a throwaway minisign key in `WORK/key` (seed `0600`).
  Its public key reaches the binaries only through the git-ignored
  `internal/shared/release/zz_testkeys.go` (written by `release testkeys`,
  removed again after the build) and `-tags halvo_testkeys` (D32), and the
  install scripts through a copy with the key in `HALVO_RELEASE_KEYS`.
  Production keys are never used (S-16, ADR-0024).
- The binaries are also built with `halvo_e2e`. Its only effect here is
  `HALVO_UPDATE_TEST_ORIGINS`: the guest reaches the run's release host at
  `https://10.0.2.2:10444` (slirp's host address), which release builds'
  safehttp clients refuse (D38(13)). The VM gets the variable through
  systemd drop-ins for `halvo.service` and `halvod.service` and a line in
  the root helper's `/etc/halvo/update.env`; the throwaway CA of the
  release host is trusted through cloud-init.
- The packages are the `.deb` files of `tools/release build` (one skeleton
  for amd64/noble) with the test binary and version swapped in by
  `repack-deb.sh`; the manifests come from `tools/release assemble`, the
  channel and egg indexes from `freshvm channel`/`eggindex`, all signed by
  `freshvm sign` and checked with `internal/shared/release` before use.

## Tooling (docs/licenses.md)

`qemu-system-x86` and `cloud-image-utils` (with `qemu-utils`) and the
Ubuntu 24.04 cloud image are non-shipped test exceptions. The CI job
installs the exact Ubuntu 24.04 versions listed there; the maintainers'
shared test VM (Ubuntu 26.04) uses its distribution's versions.

# Local Mac demo

The persistent demo is for trying the current source before a signed release.
It is not an installation or a CI suite. It runs until `task demo:down`.

Prerequisites: macOS, OrbStack running its Linux Docker engine, Docker Compose
2.24.4 or newer, Go matching `go.mod`, Node matching `package.json`, pnpm
12.21.0 (the repository lockfile), Task and OpenSSL. Install the workspace once
with `task web:install`. Internet is needed for pinned images, verified backup
binaries and Paper's download. Allow at least 8 GiB RAM and enough VM disk
space for images and server data (the node has a sparse 32 GiB ext4 disk).

```sh
export DOCKER_HOST=unix://$HOME/.orbstack/run/docker.sock
task demo:up
task demo:code
```

`demo:up` builds the embedded SPA, panel, daemon and the existing E2E Linux
node image with its own demo tag. The first start can take several minutes;
private build/command logs are in `bin/demo/run/`. A second start reuses the
healthy stack without rebuilding or issuing another setup code. To change the
source, stop it and start again. For a shared development machine, set
`HALVO_DEMO_BUILD_RUNNER=/absolute/path/to/heavy.sh` to schedule **only the
build** through the existing load limiter; the running demo holds no test lock
or build slot.

Open **<https://127.0.0.1:28480/setup>**. `task demo:code` runs the real
`halvo setup code --dev` inside the demo; the code appears only in your terminal.
Enter it in the wizard, choose the language and instance name, and create the
first root admin with your own password. No default admin or password is
created. Optional setup steps can be skipped for this local trial. The demo
node has already enrolled; its online status is checked before startup succeeds.
After finishing setup, sign in at <https://127.0.0.1:28480/login>.

The panel uses local TLS because the normal setup wizard requires it even in
dev mode. The browser warns about the private demo CA. Before accepting,
compare the certificate SHA-256 fingerprint:

```sh
openssl x509 -in bin/demo/run/tls/server.crt -noout -fingerprint -sha256
```

Also visit <https://127.0.0.1:28443> and accept the same certificate if your
browser keeps exceptions per port. An unauthenticated error there is expected;
this enables the browser's direct console and file connections to the node.

The CA certificate is `bin/demo/run/tls/ca.crt`. Its private key and the server
key stay in the private demo runtime directory with mode 0600. No system trust
settings are changed automatically. You can optionally import **the CA
certificate only** into your login keychain using Keychain Access and trust it
for this trial; remove that trust when resetting the demo. The certificate has
SANs for `127.0.0.1` and `localhost`. Nodes pin the panel certificate during
enrollment; TLS verification is not disabled.

## Try Paper

1. Under Admin → Eggs → Import, upload the shipped native egg
   `internal/panel/eggs/defaults/paper.json`, preview it, and save it.
2. Under Admin → Nodes → Demo node → Allocations, add address `0.0.0.0`
   and port `28565`. This wildcard is **inside the isolated node**; the Mac
   publishes the game port on loopback only.
3. Create a server and choose Demo node and Paper.
   Start with 2048 MiB RAM, 200% CPU and 4096 MiB disk. Choose a Minecraft
   version supported by your client (the smoke check pins 1.21.4 and Java 21).
   Set `MINECRAFT_EULA=true` only if you accept the Minecraft EULA.
4. After creation, open the server's admin settings → Allocations, add
   `0.0.0.0:28565` and make it primary. Wait for installation, then start the
   server from its console. Join from
   the Mac Minecraft client at **127.0.0.1:28565**. Only one game port is
   published by this demo. Set the container port to `28565` when creating
   the server so Paper listens on the published allocation port.

Other loopback endpoints: daemon HTTPS `127.0.0.1:28443` and SFTP
`127.0.0.1:28022`. The daemon's SFTP advertisement uses its internal listener
port; use the published port 28022 from the Mac.

## Stop or delete

```sh
task demo:down             # stop; preserve DB, node identity, eggs and worlds
task demo:up               # rebuild if stopped; reconnect the same node
task demo:reset            # type the printed demo project name to confirm
task demo:reset FORCE=1    # explicitly delete without an interactive prompt
```

Reset deletes only this checkout's demo Compose resources and private runtime
directory. It does not delete shared images or other projects. The project is
`halvo-demo-<hash of checkout path>`; containers, volumes and network have both
Compose project labels and `halvo.demo`. Keep this checkout path stable while
the demo exists. Fixed demo ports must be free; another checkout's demo cannot
use the same ports simultaneously. If startup fails, inspect the private logs,
run `demo:down`, fix the cause and retry. Do not print runtime files or publish
the logs: they may contain operational information.
CLI operations use `bin/demo/control.lock` only while a command runs. If a
command was forcibly terminated, confirm it has exited before removing that
stale directory and retrying; do not remove it while a demo command is active.

## Differences from production

The panel and daemon use `--dev`, local builds and a private CA instead of a
signed release and publicly trusted TLS. The node is a privileged **nested
Docker daemon**, based on the pinned E2E dind image; it never mounts the Mac's
Docker socket, host namespaces or E2E paths. PostgreSQL reuses the pinned
`deploy/dev/compose.yaml` service with a persistent named volume replacing its
throwaway tmpfs. Server worlds and node state are on the demo's ext4 disk.
The default ext4 tier uses measured disk limits if the kernel quota probe is
unsupported; the daemon reports this in its log and node capabilities.
All external bindings are on `127.0.0.1`. Game downloads still use the shipped
egg and its real upstream; no test egg or server image is substituted. Mail,
external backup targets, domains and release updates are not provisioned.

The demo does not take `/tmp/halvo-e2e-docker.lock`: its own dockerd owns its
`halvo` bridge, nftables and server containers, so E2E and testcontainers can
run against the outer engine at the same time. This is local test isolation,
not a production sandbox for untrusted tenants.

## Repeatable acceptance smoke

Use only a fresh, disposable demo: this creates the first admin through the
normal setup-code endpoints, imports the shipped Paper egg and creates/starts
Paper through the UI, accepts the Minecraft EULA and checks TCP from the Mac.
The generated password stays in memory; browser traces and screenshots are off.
Install Chromium once with `pnpm --dir test/e2e exec playwright install chromium`.

```sh
task demo:up
HALVO_DEMO_SMOKE=1 node deploy/demo/smoke.ts
task demo:down
task demo:up
node deploy/demo/smoke.ts verify
task demo:reset FORCE=1
```

The verification checks that the same server ID is still in PostgreSQL and
that an exact marker in the server data survives; it starts Paper again and
requires a real Minecraft status reply over the Mac's TCP port. The browser smoke's certificate exception is
scoped to its disposable browser context; normal demo startup and enrollment
verify the demo certificate. This opt-in smoke is not part of CI.

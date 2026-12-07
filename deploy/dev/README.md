# Development services

`compose.yaml` starts throwaway PostgreSQL. The automatic SPEC-0006 runner is
`task e2e:backups`: Playwright stays on the Mac, while the panel, daemon,
rest-server, rclone REST gateway and TLS S3 test endpoint run in the owned
OrbStack Linux node container. Linux hosts use the same fixture natively.
Run it with the shared test lock:

```sh
DOCKER_HOST=unix://$HOME/.orbstack/run/docker.sock lockf -k /tmp/halvo-heavy-tests.lock task e2e:backups
```

The fixture builds the Linux binaries for the Docker engine architecture,
fetches/verifies the pinned backup executables, generates a private CA and
random credentials, and owns startup/reload/stop/wait of every process. All
backup cases run unconditionally after TASK-0055 merged; offline recovery is
last because it drops this run-specific panel database. Only `task e2e:backups`
(and its own CI job) uses this fixture: `task e2e`, `task e2e:tier` and
`task e2e:eggs` run the shipped `halvo serve`. Each fixture gateway is the
verified upstream behind a real `halvo backup-gateway-proxy` process.

## Optional standalone service overlay

`backups.compose.yaml` adds the same real backend types to the PostgreSQL
service graph. Both backends use `halvo backup-gateway-upstream`: that
production command verifies their binaries, enforces append-only/private
repositories, and owns the S3 CONNECT proxy. Neither backend publishes a
port; each public restic endpoint is `halvo backup-gateway-proxy` over TLS.
The S3 test endpoint itself also serves TLS.

```sh
docker compose -f deploy/dev/compose.yaml -f deploy/dev/backups.compose.yaml up -d
docker compose -f deploy/dev/compose.yaml -f deploy/dev/backups.compose.yaml port backup-disk 8443
docker compose -f deploy/dev/compose.yaml -f deploy/dev/backups.compose.yaml port backup-s3 8443
docker compose -f deploy/dev/compose.yaml -f deploy/dev/backups.compose.yaml down --volumes --remove-orphans
```

Supply absolute paths for `HALVO_DEV_HALVO_LINUX`, the verified
`HALVO_DEV_REST_SERVER` and `HALVO_DEV_RCLONE`, and the private
`HALVO_DEV_BACKUP_RUNTIME`, `HALVO_DEV_BACKUP_PROXY_STATE`,
`HALVO_DEV_BACKUP_DISK_ROOT` and `HALVO_DEV_BACKUP_S3_ROOT` directories.
`HALVO_DEV_UID` and `HALVO_DEV_GID` identify the non-root owner of those files.
The panel accepts a `gateway_disk` root only below `/srv/halvo-backups/` or
`/var/lib/halvo/backup-targets/` (SPEC-0012 D57), so `HALVO_DEV_BACKUP_DISK_ROOT`
is a directory such as `/srv/halvo-backups/dev-disk`.
The runtime image is the existing pinned Debian E2E image; it installs no
unverified executables. The Mac harness fetches pins with an explicit Linux
platform; `task binaries` defaults to the native platform on Linux.

`HALVO_DEV_DISK_TARGET_ID` and `HALVO_DEV_S3_TARGET_ID` are the generated
`bkt_` IDs. The runtime directory holds panel gateway-sync output and two
operator-written files; no product code writes `proxy.json`:

| File | Written by | Purpose |
| --- | --- | --- |
| `<target_id>/htpasswd`, `budgets.json`, `upstream.json` | panel gateway sync, atomically | Credentials, budgets and the upstream plan |
| `<s3_target_id>/rclone.conf` | panel gateway sync | The production `halvo` remote with the S3 credentials |
| `<target_id>/proxy.json` | operator | The `halvo backup-gateway-proxy` configuration (below) |
| `s3-endpoint/cert.pem`, `key.pem` | operator | TLS identity of the test S3 endpoint |

`proxy.json` is decoded strictly (unknown keys are refused) and needs
`listen` (`:8443`), `tls_cert`, `tls_key`, `network` (`unix`), `upstream`
(the `socket` path of that target's `upstream.json`), `budgets_file` and
`htpasswd_file` (the two files beside it) and `state_file` (a 0600 file in
`HALVO_DEV_BACKUP_PROXY_STATE` named `<target_id>.json`); `path_prefix` is
optional. Omit `target_id` under Compose: with it, the CLI first asks the
root gateway helper to restart `halvo-backup-gateway@<target_id>` (SPEC-0012
D55), and no helper runs in the Debian container.

Panel gateway sync applies its files through systemd: it queues requests in
`/var/lib/halvo/gateway-spool/requests/` for the root helper `halvo
backup-gateway-helper` (`halvo-gateway.path`), which reloads or restarts
`halvo-backup-gateway@<target_id>` and `halvo-backup-gateway-proxy@<target_id>`
(SPEC-0012 D55). So `halvo serve` cannot drive this overlay by itself: after
each sync, send `SIGHUP` to the backend and proxy services (`docker compose
... kill -s HUP backup-disk backup-disk-proxy`, or restart the S3 backend).
The E2E fixture replaces only that systemd step with its run-local hook.

With a gateway directory other than the packaged `/var/lib/halvo/backup-gateways`
(as here), the panel keeps each target's `upstream.sock` in that target's
directory; the packaged layout puts it in the upstream unit's
`RuntimeDirectory`, `/run/halvo-backup-gateway/<target_id>/` (review R1).

Runtime, disk and state mounts preserve their absolute panel paths inside
the containers, so generated socket, budget and repository paths remain
valid. Backend runtime directories are writable for the Unix socket and its
lock; proxies read configuration through directory mounts, so atomic rename
is visible. Keep directories 0700 and credential/config/state files 0600.
Use a DNS endpoint accepted by the production S3 policy, set
`allow_private_network` explicitly for the private test endpoint, and supply
its trusted CA through the S3 upstream plan `ca_file`; never disable TLS
verification. The panel and upstream must both resolve that endpoint.

`HALVO_DEV_S3_AUTH_KEY` is the CSV-encoded quoted access-key/secret pair for
the test endpoint. It travels in the environment rather than argv. Register
run secrets with the artifact scanner before using them. Validate with
`docker compose ... config --quiet`; full config output includes credentials.

The overlay consumes runtime files; the automatic E2E runner instead runs
the upstream through the same gateway library and starts the shipped
`halvo backup-gateway-proxy` CLI with a fixture-written `proxy.json` (no
`target_id`). Its run-local hook replaces only systemd service management:
credential changes still reload rest-server, restart rclone and send the
proxy `SIGHUP`, then the panel probes acceptance of the new credential and
refusal of the old one. Admission state remains intact across proxy reloads;
production restart proof is owned by the systemd units and the proxy CLI
target identity.

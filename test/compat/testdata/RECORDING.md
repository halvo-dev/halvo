# Recording of the compatibility fixtures

The fixtures below this directory are answers of real, unmodified Pterodactyl 1.15.3 and Pelican 1.0.0 panels (SPEC-0016 D35, TASK-0617). They are the reference for the wire shapes of the compatibility API. Do not edit them by hand: change the cases in `test/compat/record` and record again.

Pterodactyl and its Wings are MIT-licensed. Pelican is AGPL-licensed: the recording holds only what an HTTP client of the panel sees, never its source.

## Layout

`<dialect>/<id>/<case>.json`, where `<id>` is a route of the inventory in `test/compat/record/routes.go` (C12, A34) or, for a request that belongs to no route, an error row of `test/compat/record/inventory.go` (E-not-found-route).

| Field | Content |
|---|---|
| `dialect`, `id`, `case` | the place of the file |
| `error_row` | the error row the case covers, only on error cases |
| `request` | method, path, query, the headers the client set, and `body`, `body_text` or `body_bytes` |
| `response.status`, `response.headers` | the status and the headers Content-Type, Location, Allow, Retry-After and X-RateLimit-Limit |
| `response.body` or `response.body_text` | the JSON answer with sorted keys and numbers as they were sent, or the text of any other answer |

## What was recorded

| | Pterodactyl | Pelican |
|---|---|---|
| Panel | 1.15.3 | 1.0.0 |
| Release archive, SHA-256 | `0d15913f352ff66c050a81487c2c4cf9790a23dba12fd64cc9d3fec4ded68935` | `0c902f9757d8f5f876d57d26d0c4be821f3f0b074dc7cb5000028c79f6fd1d0d` |
| Panel image | `ghcr.io/pterodactyl/panel@sha256:e03af7c4d10b49d385c5d0c233078215ac4bd4f9e8321c597f52a4342a7e99fa` | `ghcr.io/pelican/panel@sha256:3d7cb56d01cf4f4e90a19a19db859d6606c439015e93bd792450eaa717a0fb17` |
| PHP in the image | 8.3.38 | 8.5.14 |
| Wings | 1.13.6 | 1.0.0 |
| Wings binary, SHA-256 | `ce89437f232227cb7a5939e37babbdf4ec320f4b78a096ba1805840579a27ef3` | `384c869e94ce691474efe4443bfcdd393d7fa648dc4c3fef7ed8121188a60767` |

The panel images were rebuilt after the release. `stack.sh verify` compared every PHP file of the release archives with the images: 884 files for Pterodactyl and 1971 for Pelican, no difference.

Shared by both: MariaDB 11.8.10 (`mariadb@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8`), Redis 7.4.12 (`redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe`), Docker 29.10.2 for the nodes (`docker@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`). The game servers ran `ghcr.io/pterodactyl/yolks:alpine` (`sha256:ca888e1a074b77a97294404b6fa5413f2b92bf1dba4571669f97c8a1fa938f4c`), their install scripts `ghcr.io/pterodactyl/installers:alpine` (`sha256:6d3c263a01e94ddb1bf9d375385237ceb917912185e4a95e6102962d1afe4e4a`).

Recorded on 2026-12-27 on a virtual server with 4 vCPUs (QEMU, 2.0 GHz), 14 GB of memory and Ubuntu 24.04.5, Docker 29.10.2. The stack was limited to 2 CPUs and 6 GB of memory.

## Seed data set

Everything is invented; names are below `example.com`, addresses in 192.0.2.0/24.

| Object | Data |
|---|---|
| Users | `admin` (administrator), `owner` (external ID `crm-1001`), `member`, `totp` (second factor) |
| Locations or tags | `fra`, `nyc` |
| Nodes | `node1` with a running Wings, `node2` whose host name does not resolve |
| Nests or tags | `games`, `voice` |
| Eggs | Echo Server and Relay Server in `games`, Voice Stub in `voice`: a shell loop as the game, two variables each; no egg of either project |
| Servers | Alpha (every client change), Beta (suspended, installing, restoring, in transfer), Gamma (of another user), Delta (on `node2`), Epsilon (placed by a deployment) |
| On the way | subuser, databases, backup, schedule with tasks, allocations; for Pelican also mounts, roles, a webhook, an egg import and a database host |

The API creates everything it can. The rest comes from `stack/hook.php` inside the panel container: users and keys, eggs, the database host, the move of Delta to `node2`, the states installing, restoring and transferring, and the cleared rate limiter between two cases. Two more steps make the answers repeatable: every activity event gets a second of its own before the history is read, and the free addresses of `node1` are held back while a server asks for a new one, because Pterodactyl would give it a random free one.

A Pelican role with permissions comes from the hook as well: the API accepts `permissions` in a role request and ignores them, whatever the names are (A75/permissions, A73/permissions-kept). The 73 names of the role Everything (A73/permissions) are the ones the role editor of the panel offered; they were read once in a browser, and a role saved there gave the same answer.

## Redaction

`test/compat/redact` ran on the server that recorded, before any file left it. It replaces keys, passwords, tokens, signed links, private keys, foreign mail addresses, host names and IP addresses by fixed placeholders. `<dialect>/REDACTION.json` lists per file how often each rule matched, never the value.

Matches per rule in this recording:

| Rule | Pterodactyl | Pelican |
|---|---|---|
| `secret-field`: a field or header that carries a secret | 271 in 263 files | 310 in 300 files |
| `api-key`: a key of either panel inside a text | 11 in 7 files | 12 in 7 files |
| `jwt`: a signed token inside a text | 3 in 3 files | 3 in 3 files |

Two files of each dialect hold nothing to redact: requests without a key. No host name, address or mail address had to be replaced, because the seed data set is invented.

`go test ./test/compat/redact/` fails when a fixture holds anything a rule would still replace.

## Record again

On a Linux host with Docker, as root:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/compat-record ./test/compat/record/cmd/compat-record
# copy bin/ and test/compat/record/stack/ to the host below $COMPAT_ROOT
stack/stack.sh fetch      # pinned files, checked by SHA-256
stack/stack.sh verify     # images against the release archives
stack/stack.sh up         # fresh panels with random keys
stack/stack.sh record "$COMPAT_ROOT/out-a"
stack/stack.sh purge      # removes everything, images included
```

The stack publishes no port. Each Wings talks to a Docker daemon inside its own privileged container, so use a host that runs nothing you do not trust with that.

Two recordings of fresh panels differ only in the values of [`normalization.json`](../record/normalization.json): identifiers, times, checksums, archive sizes and the measured load of a running server. A value that is null in one recording only, another type and a missing field always count as a difference.

```bash
bin/compat-record compare -a out-a -b out-b
```

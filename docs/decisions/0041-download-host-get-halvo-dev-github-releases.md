# ADR-0041: Releases are GitHub Release assets of the public repository behind https://get.halvo.dev

- **Status:** accepted
- **Date:** 2026-12-02
- **Decided by:** Jonas (2026-12-02; recorded by TASK-0326)

## Context

SPEC-0012 defines the release layout (`channels/`, `releases/<version>/`, `advisories/`) that the installers, the panel's index check, the root update helper and halvod's self-update download. The download host was a placeholder (`https://releases.halvo.invalid`, "until ADR-0016 names the host"). ADR-0016 was superseded by ADR-0032 (the name), so the host itself was still open. The release workflow already uploads every file of a version to a GitHub Release (`release.yml`, `docs/release.md`), and the public repository `halvo-dev/halvo` will exist once the repository is split.

## Decision

1. **Storage.** Releases are GitHub Release assets of the public repository `halvo-dev/halvo`. No own file server, bucket or CDN is operated.
2. **Stable origin.** Clients use only `https://get.halvo.dev`. That name is a Cloudflare-proxied hostname whose Single Redirect rules answer every path with a **302** to the GitHub asset. The host behind it can change later by changing the rules; no client changes.
3. **Layout mapping** (`<R>` = `https://github.com/halvo-dev/halvo/releases`):

   | `https://get.halvo.dev/…` | redirects (302) to |
   |---|---|
   | `releases/<V>/<file>` | `<R>/download/v<V>/<file>` |
   | `channels/<channel>.json` and `.json.sigs` | `<R>/download/channels/<channel>.json` (`.sigs`) |
   | `channels/install.sh`, `channels/node.sh` (and `.sigs`, `.minisig`) | `<R>/download/channels/<file>` (the newest release of any channel; added 2026-12-24) |
   | `advisories/runtime.json` and `.json.sigs` | `<R>/download/channels/advisories-runtime.json` (`.sigs`) |
   | `install.sh`, `node.sh` (and `.sigs`, `.minisig`) | `<R>/latest/download/<file>` (the newest stable release) |

   `channels` is a fixed **pre-release tag** that is never "Latest". The publish job replaces the published channel's index, the advisory list and the install scripts in it after `release:verify`, once the release they point to is public. The mapping is implemented once in `tools/release` (`githubAssetURL`, tested) and written down as Cloudflare rules in [docs/release/get-halvo-dev.md](../release/get-halvo-dev.md).
4. **Caching.** Responses under `channels/` and `advisories/` are not cached longer than **5 minutes** anywhere Halvo controls (Cloudflare cache rule: bypass; the redirect itself carries no long `Cache-Control`). Versioned paths (`releases/<V>/`) are immutable and may be cached.
5. **Trust stays with minisign** (SPEC-0012 D3, D4, ADR-0024). Cloudflare, `get.halvo.dev` and GitHub are untrusted transport. Every index, manifest, advisory list and script is verified with the release keys built into the binaries and scripts; every artifact by size and SHA-256 from the signed manifest.
6. **Client redirect policy.** Release clients follow at most **3** redirects, each **https** on port 443, without user info, and only to `github.com`, `objects.githubusercontent.com` or `release-assets.githubusercontent.com`. In Go this is `safehttp.NewRelease` (the public "unicast only" client, so every hop is dialed again through the public address policy); the installers' `fetch` follows redirects itself with the same list. A plain-http hop, an IP literal, another port or any other host is refused. The list is fixed in code; no setting or environment variable widens it.
7. **Defaults.** `update.base_url`, halvod's `--release-url`, `update.env` and the installers' default release URL are `https://get.halvo.dev`. The one-line install command is `curl -fsSL https://get.halvo.dev/install.sh | sudo bash`.

## Rejected alternatives

- **Own server or object storage (S3/R2) for the files:** one more system to run, pay for and secure, with no trust gain because minisign is the trust root anyway.
- **Pointing clients straight at `github.com/…/releases/download`:** ties every installed client to GitHub's URL scheme and repository name forever.
- **A Cloudflare Worker or proxy that streams the files:** more code at the edge and bandwidth through Cloudflare; a redirect is enough.
- **Following redirects to any https host:** the trust root makes this safe for integrity, but it lets a compromised redirect rule make every panel and node contact a host of the attacker's choice (tracking, SSRF towards public services). The allow-list keeps the outbound surface to GitHub.

## Consequences

- Jonas sets up DNS and the redirect rules ([docs/release/get-halvo-dev.md](../release/get-halvo-dev.md)) and creates the public repository before the first release; until then `get.halvo.dev` does not answer and updates report the index as unreachable.
- GitHub sees every panel's and node's IP address when they fetch an index or a release (privacy residual PRIV-DT (b): the daily index check now reaches Cloudflare and GitHub instead of a placeholder).
- Moving away from GitHub later needs only new redirect rules if the new host is on the allow-list; a host outside it needs a client release that adds it before the switch.
- `task release:verify:published RELEASE_VERSION=V` downloads a published release through `get.halvo.dev` (or `FROM=github:halvo-dev/halvo`) and runs the publish gate on exactly what clients receive.

# get.halvo.dev: DNS and redirect rules

Setup of the download host for Jonas ([ADR-0041](../decisions/0041-download-host-get-halvo-dev-github-releases.md)). `https://get.halvo.dev` stores nothing: Cloudflare answers every request with a **302** to a GitHub Release asset of the public repository `halvo-dev/halvo`. Clients trust only the minisign release keys, so neither Cloudflare nor GitHub can change what gets installed; they can only make a download fail.

Checked against the Cloudflare documentation of Single Redirects (wildcard pattern, `${n}` references, status code, "Preserve query string"; Cloudflare docs, December 2026).

## Status

Set up by Jonas on 2026-12-02: DNS (`AAAA get` → `100::`, proxied), the five Single Redirects below and **Always Use HTTPS**. The coordinator checked every path the same day, including the `.sigs` and `.minisig` files and a pre-release version: each answers 302 with the target in the table, and `http://` answers 301 to `https://`.

## Before the first release

1. The public repository `halvo-dev/halvo` exists and `release.yml` runs there (repository split).
2. The tag `channels` may be created by the release workflow: the tag ruleset of `v*` does not cover it. The first publish creates the pre-release `channels`; after that the workflow only replaces its assets.
3. DNS and the rules below are in place.

## DNS

In the Cloudflare zone `halvo.dev`:

| Type | Name | Content | Proxy status |
|---|---|---|---|
| `AAAA` | `get` | `100::` | Proxied (orange cloud) |

`100::` is the discard prefix: no origin exists, the redirect rules answer at the edge. The record must be proxied, otherwise the rules never run. Under **SSL/TLS → Edge Certificates**, keep **Always Use HTTPS** on, so `http://get.halvo.dev/…` becomes https before any rule.

## Redirect rules

**Rules → Redirect Rules → Single Redirects**, one rule each, in this order. Every rule: **Wildcard pattern**, **Status code 302**, **Preserve query string off**. A `*` matches any characters, including `/`; paths that do not exist on GitHub answer 404 there.

| # | Name | Request URL | Target URL |
|---|---|---|---|
| 1 | release files | `https://get.halvo.dev/releases/*/*` | `https://github.com/halvo-dev/halvo/releases/download/v${1}/${2}` |
| 2 | channel indexes | `https://get.halvo.dev/channels/*` | `https://github.com/halvo-dev/halvo/releases/download/channels/${1}` |
| 3 | advisory list | `https://get.halvo.dev/advisories/runtime.json*` | `https://github.com/halvo-dev/halvo/releases/download/channels/advisories-runtime.json${1}` |
| 4 | panel installer | `https://get.halvo.dev/install.sh*` | `https://github.com/halvo-dev/halvo/releases/latest/download/install.sh${1}` |
| 5 | node installer | `https://get.halvo.dev/node.sh*` | `https://github.com/halvo-dev/halvo/releases/latest/download/node.sh${1}` |

Rule 2 also serves the install scripts of the newest release of any channel (`channels/install.sh`, `channels/node.sh` with `.sigs` and `.minisig`). `channels/install.sh --channel beta` takes the newest beta from the signed index, so this address needs no version and works before the first stable release, when rules 4 and 5 still answer 404.

`${1}` in rules 3 to 5 carries the suffix `.sigs` or `.minisig` (or nothing). The mapping is the same as `githubAssetURL` in `tools/release/downloadhost.go`, which the tests check.

**No caching longer than 5 minutes for channels.** Cloudflare adds no `Cache-Control` header to a Single Redirect and answers it before the cache, so the redirects themselves are not cached by Cloudflare. Do not add a Cache Rule, Page Rule or Worker for `get.halvo.dev`. If one is ever needed for other paths, add first a Cache Rule "Bypass cache" for `URI Path starts with /channels/` and `URI Path starts with /advisories/`. The 302 is never cached by clients either (it is not 301 or 308).

**Upload order.** The publish job uploads the channel index (and, when it is newer, the advisory list) first and their `.sigs` after them. For the seconds between the two uploads a client can see the new file with the old signature; it refuses it as a signature error, keeps its last verified state and succeeds on the next check. It never accepts the pair.

**Scripts of the newest release.** After the index, `publish-channel` replaces the two scripts and their signatures in the `channels` release and reads them back. It skips them when a newer version of either channel is published. If only this step fails, the release and its index are already public: run the job again.

**Never backwards.** The previous-index lookup ignores the `channels` release (only `v*` tags), the advisory list is replaced only when the published one is missing, does not verify or is older (`release advisories`), and GitHub's "Latest" (which serves `install.sh` and `node.sh`) moves only to a stable version at least as new as the current one (`release latest`); `tools/release check` enforces all three in `release.yml`.

Do not use 301 or 308: browsers and proxies may cache them forever, and the host could not change later.

## Check list

Run after setting up DNS and the rules, and after the first publish. Each `curl` uses the redirect policy of the clients (`--proto-redir =https`, at most three hops).

```sh
# 1. DNS answers through Cloudflare, http is upgraded.
dig +short get.halvo.dev AAAA
curl -sSI http://get.halvo.dev/install.sh | grep -iE '^(HTTP|location)'
#   expect 301 to https://get.halvo.dev/install.sh (Always Use HTTPS)

# 2. Every rule answers 302 with the right target and no long caching.
for p in releases/1.2.3/manifest.json channels/stable.json channels/stable.json.sigs \
         advisories/runtime.json advisories/runtime.json.sigs install.sh install.sh.minisig node.sh; do
  printf '%s -> ' "$p"
  curl -sSI "https://get.halvo.dev/$p" | tr -d '\r' | awk 'tolower($1)=="location:"{l=$2} /^HTTP/{s=$2} tolower($1)=="cache-control:"{c=$0} END{print s, l, c}'
done
#   expect 302 and the targets of the table above; no Cache-Control with
#   a max-age above 300 for channels/ and advisories/

# 3. A published release downloads through the redirect (replace 1.2.3).
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
  -o /tmp/stable.json https://get.halvo.dev/channels/stable.json
curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 3 \
  -o /tmp/manifest.json https://get.halvo.dev/releases/1.2.3/manifest.json

# 4. The publish gate on exactly what clients receive.
task release:verify:published RELEASE_VERSION=1.2.3
#   and, to compare, straight from the GitHub assets:
task release:verify:published RELEASE_VERSION=1.2.3 FROM=github:halvo-dev/halvo DIR=dist/published-github
```

## Install commands

```sh
# One command (trusts TLS to get.halvo.dev and GitHub for the script itself):
curl -fsSL https://get.halvo.dev/install.sh | sudo bash

# The newest beta or release candidate:
curl -fsSL https://get.halvo.dev/channels/install.sh | sudo bash -s -- --channel beta

# Verified first (minisign, the release key from the release announcement):
curl -fsSLO https://get.halvo.dev/install.sh
curl -fsSLO https://get.halvo.dev/install.sh.minisig
minisign -Vm install.sh -P <Halvo release key>
sudo bash install.sh
```

Nodes use `node.sh` the same way; the panel shows the full command with `--panel` and the token.

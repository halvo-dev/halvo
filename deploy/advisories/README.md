# Runtime advisory list

`runtime.json` is the source of the signed runtime advisory list (S-14,
ADR-0030, SPEC-0012 D54). `halvod` fetches the signed copy from its own
`--release-url` (`advisories/runtime.json` and `advisories/runtime.json.sigs`)
at start and every 6 hours, matches the node's Docker, containerd, runc and
kernel versions against it and only warns: `halvod doctor`, a WARN log line,
the node page, an admin notification, a system banner and the activity event
`node:runtime_vulnerable`. Nothing is refused for a match.

## Format

This file holds only `schema` (1) and `advisories`. `task release:assemble`
adds `issued_at` and `expires_at` (at most 30 days later, like the channel
index) and writes the list into the release layout.

Each advisory has an `id` (a CVE or GHSA identifier), a `severity` (`low`,
`medium`, `high` or `critical`) and 1 to 4 `conditions`. A condition names a
`component` (`docker`, `containerd`, `runc` or `kernel`) and 1 to 8 `ranges`
with an optional `introduced` and a required `fixed` version
(`introduced` ≤ installed < `fixed`). An advisory matches when every
condition matches; updating any one matched component to its fixed version
clears it. Versions compare on the numeric X.Y.Z; an upstream pre-release
(`-rc`, `-beta`, `-alpha`) sorts below its release, and distro suffixes such
as `-0ubuntu1~24.04.2` or `-87-generic` are ignored. A distro package with a
backported fix therefore still looks affected: a documented residual, which
the warning text names ("or your distribution's patched package").

## Release process

**Jonas reviews the content of this list before he signs it.** Every entry
needs a source (the upstream advisory) in the commit that adds it; the
ranges must match the upstream fix versions. `task release:sign` signs the
list together with the manifest and the channel index with the offline
release key (ADR-0024), and `task release:verify` refuses a release whose
list does not verify or has expired. The list must be updated and re-signed
when a new Docker, containerd, runc or kernel escape is published.

## Current entries

| ID | Component | Fixed in | Source |
|---|---|---|---|
| CVE-2025-31133 | runc | 1.2.8, 1.3.3, 1.4.0-rc.3 | https://www.cve.org/CVERecord?id=CVE-2025-31133 |
| CVE-2025-52565 | runc | 1.2.8, 1.3.3, 1.4.0-rc.3 | https://www.cve.org/CVERecord?id=CVE-2025-52565 |
| CVE-2025-52881 | runc | 1.2.8, 1.3.3, 1.4.0-rc.3 | https://www.cve.org/CVERecord?id=CVE-2025-52881 |

All three were announced together on 2025-11-05
(https://openwall.com/lists/oss-security/2025/11/05/3); the fixes had
regressions that runc 1.3.4 corrects, which does not change the ranges.

CVE-2026-31431 ("Copy Fail") is not listed: the Docker minimum of 29.4.3
already enforces its mitigation (SPEC-0012 D54).

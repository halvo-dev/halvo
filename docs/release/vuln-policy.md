# Release vulnerability policy

`task vuln` uses govulncheck **v1.10.0**, in symbol/callgraph mode, in both
the root module and `tools/release`, and `pnpm audit --prod --json` across
the locked pnpm workspace. A scanner error, missing report, reachable Go
finding or high/critical production npm advisory fails the gate. Blocking
all reachable Go findings is deliberately stricter than the high/critical
minimum: Go OSV records do not consistently carry a severity score.
Unreachable module/package findings are reported by govulncheck but do not
block. Low/moderate npm advisories remain visible in the audit report.

No environment variable disables a check. A scanner outage fails closed;
it never becomes a successful empty report. Test modules under
`tools/licaudit/testdata/` are scanned explicitly, never imported by Halvo.
No vulnerable fixture is shipped.

## Signed exceptions

There are **no signed exceptions**. Jonas alone may accept a concrete
advisory for an exact package version after reviewing reachability, impact,
mitigations, expiry and the planned fix. An exception requires his signed
entry and an auditable verification rule in this gate; adding unsigned text
or setting an environment variable does not waive a finding. Agents never
populate an approval on Jonas's behalf.

The unreachable `github.com/blakesmith/ar` reader advisory recorded in
`docs/licenses.md` is a reachability assessment, not a signed exception.

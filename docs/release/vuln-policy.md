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

Jonas alone may accept a concrete advisory for an exact package version
after reviewing reachability, impact, mitigations, expiry and the planned
fix. `task vuln` (`tools/licaudit`, `goExceptions`) waives a reachable Go
finding only for a row of the table below that names the same advisory,
module, exact version and scanned module (`.` or `tools/release`), whose
expiry date has not passed, and that has `yes`, `Jonas` and a valid date in
the last three cells. Unsigned rows waive nothing, a malformed signed row
fails the gate, and no environment variable waives a finding. Agents never
populate an approval on Jonas's behalf.

| Advisory | Module | Version | Scanned module | Expires | Reason | Yes/no | Name | Date |
|---|---|---|---|---|---|---|---|---|

No exception is active. The signed row for GO-2026-7043 was removed on
2026-12-22, as the row itself required: the Go database withdrew that entry on
2026-12-11 and govulncheck reports no reachable finding without it.

The unreachable `github.com/blakesmith/ar` reader advisory GO-2026-6905
recorded in `docs/licenses.md` is a reachability assessment, not a signed
exception.

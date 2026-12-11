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
| GO-2026-7043 | `github.com/blakesmith/ar` | `v0.0.0-20190502131153-809d4375e1fb` | `tools/release` | 2027-03-11 | Unreviewed duplicate of GO-2026-6905 without symbol data ([golang/vulndb#7043](https://github.com/golang/vulndb/issues/7043)), so govulncheck reports every use of the package. The flaw is in `Reader.Next`/`Reader.Read` (GHSA-8r27-mm5g-38ww). `tools/release` reaches only the writer through nfpm's deb packager and writes its own packages. No fixed version exists. Remove the row when the Go database marks the entry as a duplicate or adds symbols. | yes | Jonas | 2026-12-11 |

The unreachable `github.com/blakesmith/ar` reader advisory GO-2026-6905
recorded in `docs/licenses.md` is a reachability assessment, not a signed
exception.

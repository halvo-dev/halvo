# ADR-0012: Own structured egg format with import of Pterodactyl and Pelican eggs

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 5")

## Context

Egg import from Pterodactyl/Pelican had already been decided for v1 (01: "Migration: egg import in v1"). In both formats (Pterodactyl `PTDL_v1/v2` JSON, Pelican `PLCN_v3` JSON/YAML), the variable rules are Laravel validation strings like `required|string|max:20`, and egg configs are JSON strings inside JSON. Both panel analyses recommend an own, structured format (`analyses/pterodactyl/00-overview.md` §4 and §5 step 3).

## Decision

- Halvo has an **own, structured egg format**. Variable rules are described in a structured way (e.g. as JSON Schema), not as Laravel strings.
- Halvo **imports** Pterodactyl (`PTDL_v1`/`v2`) and Pelican eggs (`PLCN_v3`) and translates them into its own format in the process.
- **Export** back into third-party formats comes later.

## Rejected alternatives

- **Use the egg format directly:** community eggs run 1:1, but Laravel rules would have to be reimplemented in Go, incl. all legacy baggage.
- **Own format with export already in v1:** no lock-in for users, but more effort.

## Consequences

- The import needs a translator for the common Laravel rules. Rules that cannot be translated are reported during import, not silently discarded. The import validates fully (Pterodactyl bypasses validation on import).
- The import is a good candidate for an early, easily testable spec (test corpus: the public community eggs).
- Egg inheritance (`config_from`, `copy_script_from`), egg features (EULA, Java version …), config parser formats and file denylist must be representable in the own format.
- Upsert via a stable ID on re-import (Pelican: UUID), update via URL.

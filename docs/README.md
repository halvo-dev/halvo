# Halvo – Documentation

| Folder / file | Contents |
|---|---|
| [decisions/](decisions/README.md) | Decisions as ADRs, one file per decision. **Take precedence over everything else.** |
| [architecture/](architecture/README.md) | Technical architecture v1 (draft) and threat model, with decisions ADR-0019 to 0030 |
| [user/](user/README.md) | User guide for server owners and subusers |
| [parity/v1-parity-list.md](parity/v1-parity-list.md) | What v1 has to match (panel + daemon), what is still being built and what is not in v1, with "do not adopt" and known bugs |
| [roadmap-after-v1.md](roadmap-after-v1.md) | Order of the work after v1, including the import module and the plugin API |
| [licenses.md](licenses.md) | Allowed licenses and the licenses of the third-party components chosen so far |

The product documents 01–04 (overview, v1 scope, positioning, guardrails) and the code analyses of Pelican, Pterodactyl and both Wings are maintainer notes. They are not part of the public repository.

## Reading notes for agents

1. In case of conflict: ADR → product documents 01–04 → parity list → analyses.
2. In 01–04, superseded passages are struck through and marked **Superseded (ADR-XXXX)**. Struck-through text is history, not a requirement.
3. Halvo is **not Wings-compatible** (ADR-0007). Recommendations in the Wings analyses to adopt something "1:1 for panel compatibility" do not apply.
4. Do not copy code from the Pelican panel (AGPL, third-party authors, no CLA; ADR-0015). Pterodactyl and Wings are MIT.

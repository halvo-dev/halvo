# Upstream egg schemas

`ptdl_v2.schema.json` and `plcn_v3.schema.json` describe the documents that Pterodactyl 1.12 (`PTDL_v2`) and Pelican 1.0
(`PLCN_v3`) import. Upstream publishes no schema. These were written for Halvo from the panels' observed import behaviour
and the community eggs of `../../importer/testdata/corpus` (sources and licenses: `SOURCES.md` there); they contain no
upstream code.

`TestUpstreamSchemas` validates every upstream file of that corpus against them, so the schemas cannot drift towards
what Halvo writes. `TestExportedFiles` validates Halvo's exports against them and against the frozen contract schemas.

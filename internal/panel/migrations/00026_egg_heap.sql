-- SPEC-0004 D18, AC-31: in an imported egg (source format PTDL_v1, PTDL_v2
-- or PLCN_v3) {{server.memory_mib}} can only stem from the importer's
-- rewrite of {{SERVER_MEMORY}}, {{server.build.memory}},
-- {{server.build.memory_limit}} and {{env.SERVER_MEMORY}}, which meant the
-- JVM heap. Those placeholders now render the heap, server.heap_mib, so the
-- egg keeps running with a heap that fits its container. The egg version
-- and the generation of its servers are bumped; native eggs (halvo.egg/v1
-- or without a source) are not touched. A second run finds nothing to
-- rewrite (idempotent), and nothing is dropped (expand-only).

-- +goose Up
WITH rewritten AS (
    UPDATE eggs.eggs
    SET definition = replace(definition::text, '{{server.memory_mib}}', '{{server.heap_mib}}')::jsonb,
        version = version + 1,
        updated_at = now()
    WHERE source_format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v3')
      AND strpos(definition::text, '{{server.memory_mib}}') > 0
    RETURNING id
)
UPDATE servers.servers SET generation = generation + 1
WHERE egg_id IN (SELECT id FROM rewritten);

-- +goose Down
-- Data rewrite without a reverse: server.heap_mib stays valid for the
-- SPEC-0004 schema and older code never renders templates (D2).
SELECT 1;

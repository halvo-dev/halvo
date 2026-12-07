-- TASK-0414, Jonas 2026-12-02: accept older Pelican format markers in
-- stored sources and previews. Expand only; existing rows are unchanged.
-- +goose Up
ALTER TABLE eggs.eggs DROP CONSTRAINT eggs_source_format_check;
ALTER TABLE eggs.eggs ADD CONSTRAINT eggs_source_format_check
    CHECK (source_format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v1', 'PLCN_v2', 'PLCN_v3', 'halvo.egg/v1'));
ALTER TABLE eggs.import_previews DROP CONSTRAINT import_previews_format_check;
ALTER TABLE eggs.import_previews ADD CONSTRAINT import_previews_format_check
    CHECK (format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v1', 'PLCN_v2', 'PLCN_v3', 'halvo.egg/v1'));

-- +goose Down
-- Intentionally retain the expanded checks: imported eggs and open previews
-- must survive a rollback without deleting rows or rewriting source markers.
-- Reapplying Up safely replaces these checks with the same definitions.
SELECT 1;

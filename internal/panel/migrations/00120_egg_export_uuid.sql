-- TASK-0569: the persistent UUID of an egg's exports (ADR-0048 §1.2).
-- export_uuid is a random UUID stored at the first export of an egg without
-- an imported source_uuid, so its re-exports upsert at the destination.
-- Expand only: nullable without a default, so existing eggs stay unchanged
-- and an older panel, which never names the column, keeps working.
-- +goose Up
ALTER TABLE eggs.eggs ADD COLUMN export_uuid text UNIQUE
    CHECK (export_uuid ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$');

-- +goose Down
ALTER TABLE eggs.eggs DROP COLUMN export_uuid;

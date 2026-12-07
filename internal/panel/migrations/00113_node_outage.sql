-- SPEC-0015 D36: only the latest completed node outage, nullable for old writers.
-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN last_outage_started_at timestamptz,
    ADD COLUMN last_outage_ended_at timestamptz;

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN last_outage_started_at,
    DROP COLUMN last_outage_ended_at;

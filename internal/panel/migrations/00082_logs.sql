-- Health results, the health-token hash, the node SFTP read-only setting
-- and the dashboard's covering index (SPEC-0010 D10, D11, D24, D35, D46,
-- D47, D49, D50, D55; TASK-0093).
--
-- D47 reserves 00082 for TASK-0093; D55 moves platform.health_results and
-- platform.health_token here from 00081 (TASK-0093 is their only reader and
-- writer). The panel logs themselves are files (D12, D34) and need no table.
--
-- Expand only (01 §4): new tables, nullable or defaulted columns and an
-- index; the previous release ignores all of them after a rollback.
--
--   - platform.health_results: one row per check of D10, replaced by every
--     refresh in one transaction (the 5-minute River job and POST
--     /api/application/health/refresh); refreshed_at of the report is the
--     newest checked_at. details holds only counts, durations, sizes,
--     versions, IDs or enum words (HealthCheckDetail, S-13).
--   - platform.health_token: the SHA-256 of the 32-byte token (D35, D49);
--     the token itself is shown once and never stored. No row: GET /health
--     answers 404 for everyone (fail closed).
--   - infra.nodes.sftp_read_only (D46, SPEC-0007 D67): the desired setting,
--     carried by NodeSettings.sftp_read_only = 11; sftp_read_only_revision
--     is the settings_revision of its last change (NULL: never changed).
--     infra.node_settings_delivery.acked_revision and acked_epoch are the
--     last revision and enrollment a node acknowledged as applied; the
--     node's sftp_read_only_state is pending until the acknowledged
--     revision of the current enrollment reaches sftp_read_only_revision.
--     The writer bumps settings_revision itself, so the revision trigger of
--     00064 needs no change.
--   - servers_dashboard: the admin dashboard counts servers by state per
--     node (D14, D24, D31, D50) from this covering index (index-only
--     scans, no sequential scan of servers.servers).

-- +goose Up
CREATE TABLE platform.health_results (
    check_id    text PRIMARY KEY CHECK (check_id ~ '^[a-z][a-z_]{0,31}$'),
    status      text NOT NULL CHECK (status IN ('ok', 'warning', 'failed')),
    message_key text NOT NULL CHECK (message_key ~ '^[a-z][a-z0-9_.]{0,95}$'),
    details     jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(details) = 'array' AND jsonb_array_length(details) <= 16),
    checked_at  timestamptz NOT NULL
);

CREATE TABLE platform.health_token (
    singleton    boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    token_sha256 bytea NOT NULL CHECK (octet_length(token_sha256) = 32),
    created_at   timestamptz NOT NULL
);

ALTER TABLE infra.nodes
    ADD COLUMN sftp_read_only boolean NOT NULL DEFAULT false,
    ADD COLUMN sftp_read_only_revision bigint CHECK (sftp_read_only_revision IS NULL OR sftp_read_only_revision > 0);
ALTER TABLE infra.node_settings_delivery
    ADD COLUMN acked_revision bigint CHECK (acked_revision IS NULL OR acked_revision > 0),
    ADD COLUMN acked_epoch bigint;

CREATE INDEX servers_dashboard ON servers.servers (node_id)
    INCLUDE (runtime_state, provisioning, install_state, suspended_at, deletion_state);

-- +goose Down
DROP INDEX servers.servers_dashboard;
ALTER TABLE infra.node_settings_delivery DROP COLUMN acked_epoch;
ALTER TABLE infra.node_settings_delivery DROP COLUMN acked_revision;
ALTER TABLE infra.nodes DROP COLUMN sftp_read_only_revision;
ALTER TABLE infra.nodes DROP COLUMN sftp_read_only;
DROP TABLE platform.health_token;
DROP TABLE platform.health_results;

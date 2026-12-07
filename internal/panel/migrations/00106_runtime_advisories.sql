-- Runtime advisory warning (SPEC-0012 D54, S-14, ADR-0030).
--
-- Expand only (01 §4): nullable columns, and a notification kind CHECK
-- that only gains a value. The previous release never reads the columns
-- and never writes the new kind, so it keeps working after a rollback.
--
--   infra.nodes                  The D54 part of the latest NodeRuntimeReport:
--                                the reported runtime versions (an object of
--                                four bounded strings), the matched
--                                advisories (≤ 32), the advisory list state
--                                and its issued_at. NULL until a node that
--                                checks advisories reported them.
--   notifications.notifications  The kind node_runtime_vulnerable (admins
--                                with admin.nodes.read on the node, once
--                                per node and matched advisory set).

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN runtime_versions jsonb CHECK (runtime_versions IS NULL OR (jsonb_typeof(runtime_versions) = 'object' AND octet_length(runtime_versions::text) <= 1024)),
    ADD COLUMN runtime_advisories jsonb CHECK (runtime_advisories IS NULL OR (jsonb_typeof(runtime_advisories) = 'array' AND jsonb_array_length(runtime_advisories) <= 32)),
    ADD COLUMN advisory_list text CHECK (advisory_list IS NULL OR advisory_list IN ('verified', 'outdated', 'missing', 'keys_missing')),
    ADD COLUMN advisories_issued_at timestamptz;

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_kind_check
    CHECK (kind IN ('backup_failed', 'restore_finished', 'transfer_finished', 'transfer_failed',
        'server_install_failed', 'update_available', 'node_outdated', 'node_offline', 'recovery_words_missing',
        'node_runtime_vulnerable'));

-- +goose Down
-- node_runtime_vulnerable rows recorded meanwhile stay; the old CHECK comes
-- back NOT VALID, so it checks new rows only.
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_kind_check
    CHECK (kind IN ('backup_failed', 'restore_finished', 'transfer_finished', 'transfer_failed',
        'server_install_failed', 'update_available', 'node_outdated', 'node_offline', 'recovery_words_missing')) NOT VALID;

ALTER TABLE infra.nodes
    DROP COLUMN advisories_issued_at,
    DROP COLUMN advisory_list,
    DROP COLUMN runtime_advisories,
    DROP COLUMN runtime_versions;

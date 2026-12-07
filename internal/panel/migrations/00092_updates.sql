-- Panel and node self-update (SPEC-0012 D9–D17, D26, D41, D47(5), D49;
-- TASK-0114).
--
-- Expand only (01 §4, D26): a new schema and a CHECK that only gains a
-- value. The previous release never reads or writes it and keeps working on
-- this schema after a rollback (D12, D38(10)).
--
--   updates.index_state  D9, D38(8): the last channel index check of the
--                        panel (one row): the verified index and the
--                        manifest of the newest release with their
--                        signatures, so a start re-verifies the stored
--                        bytes (D49(4)). The monotonic issued_at lives
--                        outside the database (D38(8)).
--   updates.runs         D10–D12, D15, D16: panel and node runs; a panel
--                        run's state is imported from the helper's public
--                        state.json (it survives a database restore, D12),
--                        a node run's from UpdateStatus and the
--                        UpdateDaemon result (bound to its node, S-04).
--                        One open panel run and one open run per node.
--   activity.event_subjects  D47(5): subject type update_run, as DDL of
--                        halvo_activity_owner like 00066 (SPEC-0008 D55).

-- +goose Up
CREATE SCHEMA updates;

CREATE TABLE updates.index_state (
    singleton     boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    channel       text NOT NULL CHECK (channel IN ('stable', 'beta')),
    state         text NOT NULL CHECK (state IN ('fresh', 'expired', 'invalid', 'unreachable')),
    checked_at    timestamptz NOT NULL,
    issued_at     timestamptz,
    expires_at    timestamptz,
    error_code    text CHECK (error_code ~ '^[a-z][a-z0-9_]*$' AND length(error_code) <= 64),
    -- The last accepted signed index of channel (≤ 256 KiB, D3) and the
    -- manifest of its newest release (≤ 1 MiB), each with its .sigs.
    index_json    bytea CHECK (octet_length(index_json) <= 262144),
    index_sigs    bytea CHECK (octet_length(index_sigs) <= 16384),
    manifest_json bytea CHECK (octet_length(manifest_json) <= 1048576),
    manifest_sigs bytea CHECK (octet_length(manifest_sigs) <= 16384),
    CHECK ((index_json IS NULL) = (index_sigs IS NULL)),
    CHECK ((manifest_json IS NULL) = (manifest_sigs IS NULL))
);

CREATE TABLE updates.runs (
    id           text PRIMARY KEY CHECK (id ~ '^upd_[0-9a-z]{26}$'),
    target       text NOT NULL CHECK (target IN ('panel', 'node')),
    node_id      text REFERENCES infra.nodes (id) ON DELETE CASCADE,
    from_version text CHECK (length(from_version) <= 64),
    to_version   text NOT NULL CHECK (length(to_version) BETWEEN 1 AND 64),
    channel      text NOT NULL CHECK (channel IN ('stable', 'beta')),
    state        text NOT NULL CHECK (state IN ('requested', 'running', 'succeeded', 'failed', 'rolled_back', 'rollback_failed')),
    step         text CHECK (step IN ('preflight', 'maintenance_on', 'dump', 'cache', 'install', 'migrate', 'restart', 'health',
                                      'maintenance_off', 'fetch', 'verify', 'stage', 'check', 'rollback')),
    failed_step  text CHECK (failed_step IN ('preflight', 'maintenance_on', 'dump', 'cache', 'install', 'migrate', 'restart', 'health',
                                             'maintenance_off', 'fetch', 'verify', 'stage', 'check', 'rollback')),
    error_code   text CHECK (error_code ~ '^[a-z][a-z0-9_]*$' AND length(error_code) <= 64),
    detail       text CHECK (octet_length(detail) <= 65536),
    -- No foreign key: the history outlives a deleted user and an imported
    -- run may name none.
    requested_by text CHECK (requested_by ~ '^usr_[0-9a-z]{26}$'),
    -- Node runs: the UpdateDaemon command (S-04: results bind to node and
    -- command), its enrollment epoch and the latest UpdateStatus sample.
    command_id   text UNIQUE,
    epoch        bigint,
    bytes_done   bigint NOT NULL DEFAULT 0 CHECK (bytes_done >= 0),
    bytes_total  bigint NOT NULL DEFAULT 0 CHECK (bytes_total >= 0),
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    finished_at  timestamptz,
    CHECK ((target = 'node') = (node_id IS NOT NULL)),
    CHECK ((state IN ('requested', 'running')) = (finished_at IS NULL))
);
CREATE UNIQUE INDEX runs_one_open_panel ON updates.runs (target) WHERE target = 'panel' AND state IN ('requested', 'running');
CREATE UNIQUE INDEX runs_one_open_node ON updates.runs (node_id) WHERE target = 'node' AND state IN ('requested', 'running');
CREATE INDEX runs_created ON updates.runs (created_at DESC, id DESC);
CREATE INDEX runs_node ON updates.runs (node_id, created_at DESC) WHERE node_id IS NOT NULL;

-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.event_subjects DROP CONSTRAINT event_subjects_subject_type_check;
    ALTER TABLE activity.event_subjects ADD CONSTRAINT event_subjects_subject_type_check
        CHECK (subject_type IN ('server', 'user', 'backup', 'allocation', 'subuser', 'schedule', 'task', 'database', 'database_host',
                                'node', 'egg', 'backup_target', 'webhook', 'api_key',
                                'passkey', 'ssh_key', 'identity', 'identity_provider', 'session', 'role',
                                'transfer', 'transfer_batch', 'mount', 'update_run'));
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- The activity subject-type CHECK stays widened (append-only activity,
-- SPEC-0008 D46), as in 00070, 00090 and 00091.
DROP SCHEMA updates CASCADE;

-- SPEC-0006 infrastructure and the frozen operation schema. Expand only: old
-- panel versions can continue inserting nodes/servers with safe defaults.
-- +goose Up
CREATE SCHEMA backups;

ALTER TABLE infra.nodes
    ADD COLUMN backup_upload_limit_kib bigint NOT NULL DEFAULT 0 CHECK (backup_upload_limit_kib BETWEEN 0 AND 10000000),
    ADD COLUMN backup_download_limit_kib bigint NOT NULL DEFAULT 0 CHECK (backup_download_limit_kib BETWEEN 0 AND 10000000),
    ADD COLUMN backup_local_max_bytes bigint NOT NULL DEFAULT 0 CHECK (backup_local_max_bytes = 0 OR backup_local_max_bytes >= 1073741824),
    ADD COLUMN backups_dir jsonb CHECK (backups_dir IS NULL OR jsonb_typeof(backups_dir) = 'object');
ALTER TABLE servers.servers
    ADD COLUMN backup_limit integer NOT NULL DEFAULT 0 CHECK (backup_limit BETWEEN 0 AND 1000),
    ADD COLUMN restore_state text CHECK (restore_state IN ('pending', 'running', 'failed')),
    ADD COLUMN restore_id text,
    ADD COLUMN restore_progress jsonb CHECK (restore_progress IS NULL OR jsonb_typeof(restore_progress) = 'object');

CREATE TABLE backups.targets (
    id text PRIMARY KEY,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 191),
    kind text NOT NULL CHECK (kind IN ('gateway_disk', 'gateway_s3', 'node_local')),
    root text,
    s3 jsonb CHECK (s3 IS NULL OR jsonb_typeof(s3) = 'object'),
    s3_credentials bytea,
    gateway_url text,
    gateway_ca_pem text,
    resolved_addresses text[] NOT NULL DEFAULT '{}',
    allow_private_network boolean NOT NULL DEFAULT false,
    is_default boolean NOT NULL DEFAULT false,
    max_bytes bigint CHECK (max_bytes >= 1073741824),
    min_free_bytes bigint CHECK (min_free_bytes >= 0),
    used_bytes bigint CHECK (used_bytes >= 0),
    used_measured_at timestamptz,
    uploaded_at_measure_start bigint NOT NULL DEFAULT 0 CHECK(uploaded_at_measure_start>=0),
    gateway_config_version bigint NOT NULL DEFAULT 1 CHECK(gateway_config_version>0),
    refusal_journal_id text NOT NULL DEFAULT '',
    refusal_ack_sequence bigint NOT NULL DEFAULT 0 CHECK(refusal_ack_sequence>=0),
    gateway_revision bigint NOT NULL DEFAULT 1 CHECK (gateway_revision > 0),
    created_at timestamptz NOT NULL,
    CHECK (kind <> 'gateway_s3' OR (s3 IS NOT NULL AND s3_credentials IS NOT NULL)),
    CHECK (kind <> 'gateway_disk' OR root IS NOT NULL),
    CHECK (kind = 'node_local' OR gateway_url IS NOT NULL)
);
CREATE UNIQUE INDEX targets_default ON backups.targets (is_default) WHERE is_default;
CREATE TABLE backups.target_nodes (
    node_id text PRIMARY KEY REFERENCES infra.nodes(id) ON DELETE CASCADE,
    target_id text NOT NULL REFERENCES backups.targets(id)
);

CREATE TABLE backups.recovery_config (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    public_key bytea NOT NULL CHECK (octet_length(public_key) = 32),
    fingerprint text NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{32}$'),
    old_public_key bytea CHECK (octet_length(old_public_key) = 32),
    old_fingerprint text CHECK (old_fingerprint ~ '^[0-9a-f]{32}$'),
    rotation_id text,
    created_at timestamptz NOT NULL
);
CREATE TABLE backups.repositories (
    id text PRIMARY KEY,
    server_id text REFERENCES servers.servers(id) ON DELETE SET NULL,
    origin_server_id text NOT NULL,
    origin_server_name text NOT NULL,
    target_id text NOT NULL REFERENCES backups.targets(id),
    node_id text NOT NULL REFERENCES infra.nodes(id),
    path text NOT NULL,
    server_key bytea NOT NULL,
    server_restic_key_id text,
    recovery_key_wrapped bytea,
    recovery_restic_key_id text,
    recovery_password_pending bytea,
    recovery_missing boolean NOT NULL DEFAULT true,
    credential_user text NOT NULL,
    credential_password bytea NOT NULL,
    credential_previous bytea,
    credential_epoch bigint NOT NULL DEFAULT 0,
    credential_ready boolean NOT NULL DEFAULT false,
    state text NOT NULL CHECK (state IN ('initializing', 'ready', 'failed')),
    raw_bytes bigint CHECK (raw_bytes >= 0),
    raw_bytes_measured_at timestamptz,
    bound_bytes bigint NOT NULL CHECK (bound_bytes > 0),
    used_bytes bigint CHECK (used_bytes >= 0),
    used_measured_at timestamptz,
    uploaded_at_measure_start bigint NOT NULL DEFAULT 0 CHECK(uploaded_at_measure_start>=0),
    exclusive_op text,
    created_at timestamptz NOT NULL,
    UNIQUE (server_id, target_id)
);
CREATE INDEX repositories_node ON backups.repositories(node_id, id);
CREATE INDEX repositories_target ON backups.repositories(target_id, id);

-- D107: durable gateway 507 evidence is independent of generic daemon errors.
CREATE TABLE backups.gateway_refusals (
 target_id text NOT NULL REFERENCES backups.targets(id) ON DELETE CASCADE,
 journal_id text NOT NULL,
 sequence bigint NOT NULL CHECK(sequence>0),
 repository_id text NOT NULL REFERENCES backups.repositories(id) ON DELETE CASCADE,
 at timestamptz NOT NULL,
 at_unix_nano bigint NOT NULL,
 PRIMARY KEY(target_id,journal_id,sequence)
);
CREATE INDEX gateway_refusals_window ON backups.gateway_refusals(repository_id,at_unix_nano);

CREATE TABLE backups.backups (
    id text PRIMARY KEY,
    repository_id text NOT NULL REFERENCES backups.repositories(id),
    server_id text REFERENCES servers.servers(id) ON DELETE SET NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 191),
    state text NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'failed', 'uncertain')),
    error_code text,
    locked boolean NOT NULL DEFAULT false,
    scheduled boolean NOT NULL DEFAULT false,
    ignored text[] NOT NULL DEFAULT '{}',
    snapshot_id text CHECK (snapshot_id ~ '^[0-9a-f]{64}$'),
    bytes_added bigint CHECK (bytes_added >= 0),
    total_bytes bigint CHECK (total_bytes >= 0),
    files bigint CHECK (files >= 0),
    incomplete boolean NOT NULL DEFAULT false,
    unreadable_files bigint CHECK (unreadable_files >= 0),
    warning text,
    attempt_id text,
    attempts smallint NOT NULL DEFAULT 1 CHECK (attempts BETWEEN 1 AND 2),
    deletion_state text CHECK (deletion_state IN ('cancel_requested', 'pending', 'failed')),
    deletion_reason text CHECK (deletion_reason IN ('user', 'admin', 'rotation')),
    progress jsonb CHECK (progress IS NULL OR jsonb_typeof(progress) = 'object'),
    created_at timestamptz NOT NULL,
    started_at timestamptz,
    finished_at timestamptz,
    deleted_at timestamptz,
    execution_deadline timestamptz
);
CREATE INDEX backups_server ON backups.backups(server_id, id);
CREATE INDEX backups_repository ON backups.backups(repository_id, id);
CREATE UNIQUE INDEX backups_snapshot ON backups.backups(repository_id, snapshot_id) WHERE snapshot_id IS NOT NULL;

CREATE TABLE backups.restores (
    id text PRIMARY KEY,
    server_id text NOT NULL REFERENCES servers.servers(id),
    backup_id text NOT NULL REFERENCES backups.backups(id),
    mode text NOT NULL CHECK (mode IN ('merge', 'replace')),
    state text NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'failed', 'uncertain')),
    phase_reached text,
    error_code text,
    created_at timestamptz NOT NULL,
    finished_at timestamptz
);
CREATE INDEX restores_server ON backups.restores(server_id, created_at);
CREATE TABLE backups.downloads (
    id text PRIMARY KEY,
    backup_id text NOT NULL REFERENCES backups.backups(id),
    user_id text NOT NULL REFERENCES auth.users(id),
    token_jti text NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('preparing', 'ready', 'failed', 'expired')),
    error_code text,
    created_at timestamptz NOT NULL
);

CREATE TABLE backups.repository_leases (
    id text PRIMARY KEY,
    repository_id text NOT NULL REFERENCES backups.repositories(id),
    kind text NOT NULL CHECK (kind IN ('backup', 'restore', 'download', 'check', 'management', 'exclusive')),
    node_id text NOT NULL REFERENCES infra.nodes(id),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    attempt_id text NOT NULL,
    max_duration_seconds bigint NOT NULL CHECK (max_duration_seconds BETWEEN 1 AND 194400),
    command_expires_at timestamptz NOT NULL,
    confirmed_deadline timestamptz,
    state text NOT NULL CHECK (state IN ('pending', 'started', 'renewed', 'ended', 'killed_at_deadline', 'fenced')),
    created_at timestamptz NOT NULL,
    ended_at timestamptz
);
CREATE INDEX repository_leases_open ON backups.repository_leases(repository_id) WHERE ended_at IS NULL;
CREATE TABLE backups.repository_lease_events (
    lease_id text NOT NULL REFERENCES backups.repository_leases(id),
    seq bigint NOT NULL CHECK (seq > 0),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    kind text NOT NULL CHECK (kind IN ('started', 'renewed', 'ended', 'killed_at_deadline')),
    deadline timestamptz,
    at timestamptz NOT NULL,
    process_ended boolean NOT NULL,
    PRIMARY KEY (lease_id, seq)
);
CREATE TABLE backups.recovery_rotations (
 journal_seq bigserial NOT NULL,
    repository_id text NOT NULL REFERENCES backups.repositories(id),
    rotation_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('started', 'key_added', 'file_written', 'verified', 'old_key_removed', 'old_file_removed', 'done')),
    old_key_id text,
    new_key_id text,
    old_fingerprint text NOT NULL,
    new_fingerprint text NOT NULL,
    new_password bytea,
    new_file bytea NOT NULL,
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    error_code text,
    PRIMARY KEY (repository_id, rotation_id)
);

-- One sequence across both kinds: an admin review ID always denotes one record.
CREATE SEQUENCE backups.suspicious_id;
CREATE TABLE backups.suspicious_snapshots (
    id bigint PRIMARY KEY DEFAULT nextval('backups.suspicious_id'),
    repository_id text NOT NULL REFERENCES backups.repositories(id),
    snapshot_id text NOT NULL CHECK (snapshot_id ~ '^[0-9a-f]{64}$'),
    time timestamptz NOT NULL,
    tags text[] NOT NULL DEFAULT '{}',
    attempt_tag text,
    first_seen_at timestamptz NOT NULL,
    reviewed_at timestamptz,
    decision text CHECK (decision IN ('reviewed', 'delete')),
    UNIQUE(repository_id, snapshot_id)
);
CREATE TABLE backups.suspicious_paths (
    id bigint PRIMARY KEY DEFAULT nextval('backups.suspicious_id'),
    repository_id text NOT NULL REFERENCES backups.repositories(id),
    path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 4096),
    bytes bigint NOT NULL CHECK (bytes >= 0),
    first_seen_at timestamptz NOT NULL,
    reviewed_at timestamptz,
    decision text CHECK (decision IN ('reviewed', 'delete')),
    UNIQUE(repository_id, path)
);
CREATE TABLE backups.snapshot_cursors (
    repository_id text PRIMARY KEY REFERENCES backups.repositories(id),
    cursor text NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE SEQUENCE backups.maintenance_event_seq;
CREATE TABLE backups.maintenance_results (
 event_seq bigint NOT NULL DEFAULT nextval('backups.maintenance_event_seq'),
 repository_id text NOT NULL REFERENCES backups.repositories(id),
 operation text NOT NULL, checked_at timestamptz NOT NULL,ok boolean NOT NULL,
 PRIMARY KEY(repository_id,operation)
);

CREATE TABLE backups.management_commands (
 command_id text PRIMARY KEY,
 repository_id text NOT NULL REFERENCES backups.repositories(id),
 node_id text NOT NULL REFERENCES infra.nodes(id),epoch bigint NOT NULL,
 operation text NOT NULL,effect text NOT NULL,state text NOT NULL CHECK(state IN ('pending','accepted','succeeded','failed')),
 payload bytea NOT NULL,result bytea,lease_id text NOT NULL REFERENCES backups.repository_leases(id),
 expires_at timestamptz NOT NULL,created_at timestamptz NOT NULL,completed_at timestamptz
);
CREATE UNIQUE INDEX management_effect_open ON backups.management_commands(repository_id,effect) WHERE state IN ('pending','accepted');
CREATE TABLE nodelink.operation_event_cursors (
 node_id text PRIMARY KEY REFERENCES infra.nodes(id),epoch bigint NOT NULL,seq bigint NOT NULL CHECK(seq>=0)
);

-- +goose Down
-- Production updates are forward-only; this inverse is for local development.
DROP TABLE nodelink.operation_event_cursors;
DROP SCHEMA backups CASCADE;
ALTER TABLE servers.servers DROP COLUMN restore_progress, DROP COLUMN restore_id, DROP COLUMN restore_state, DROP COLUMN backup_limit;
ALTER TABLE infra.nodes DROP COLUMN backups_dir, DROP COLUMN backup_local_max_bytes, DROP COLUMN backup_download_limit_kib, DROP COLUMN backup_upload_limit_kib;

-- SPEC-0006 D116-D122 (TASK-0415): the encrypted panel profile. Expand only:
-- three new tables, nothing existing changes, so a rollback to the previous
-- release keeps working on the same schema.
--   backups.profile_instance   the panel's instance ID (D116), generated once.
--   backups.profile_locations  one row per write location (a gateway target,
--                              or a node_local target x node): debounce digest,
--                              last write, failures and backoff (D119, D120),
--                              and the node_local chunk transfer in flight
--                              (D122). Never plaintext: pending_file is the
--                              HPKE-encrypted envelope.
--   backups.profile_files      the files this instance wrote per location, the
--                              only files retention may delete (D119).
-- +goose Up
CREATE TABLE backups.profile_instance (
    singleton   boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    instance_id text NOT NULL CHECK (instance_id ~ '^ins_[0-9a-z]{26}$'),
    created_at  timestamptz NOT NULL
);
CREATE TABLE backups.profile_locations (
    location           text PRIMARY KEY CHECK (octet_length(location) <= 128),
    target_id          text NOT NULL REFERENCES backups.targets (id) ON DELETE CASCADE,
    node_id            text REFERENCES infra.nodes (id) ON DELETE CASCADE,
    last_digest        bytea CHECK (last_digest IS NULL OR octet_length(last_digest) = 32),
    last_written_at    timestamptz,
    failures           integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    error_code         text CHECK (error_code IN ('profile_too_large', 'target_unavailable', 'node_refused', 'internal')),
    next_attempt_at    timestamptz,
    -- D123: the node's daemon speaks a contract older than the profile
    -- commands; nothing is sent and nothing fails until it reconnects.
    daemon_outdated    boolean NOT NULL DEFAULT false,
    pending_name       text CHECK (pending_name ~ '^ins_[0-9a-z]{26}\.[0-9]{8}T[0-9]{6}Z\.json$'),
    pending_file       bytea CHECK (pending_file IS NULL OR octet_length(pending_file) <= 12582912),
    pending_digest     bytea CHECK (pending_digest IS NULL OR octet_length(pending_digest) = 32),
    pending_offset     bigint CHECK (pending_offset IS NULL OR pending_offset >= 0),
    pending_sent       bigint CHECK (pending_sent IS NULL OR pending_sent >= 0),
    pending_remove     text CHECK (pending_remove ~ '^ins_[0-9a-z]{26}\.[0-9]{8}T[0-9]{6}Z\.json$'),
    pending_command    text UNIQUE,
    pending_epoch      bigint,
    pending_expires_at timestamptz,
    created_at         timestamptz NOT NULL,
    CHECK ((pending_name IS NULL) = (pending_file IS NULL) AND (pending_file IS NULL) = (pending_digest IS NULL) AND (pending_file IS NULL) = (pending_offset IS NULL)),
    CHECK ((pending_command IS NULL) = (pending_epoch IS NULL) AND (pending_command IS NULL) = (pending_expires_at IS NULL)),
    -- A gateway row may hold a pending file (the identity of a write in
    -- flight, D119) but never a node command or removal.
    CHECK (node_id IS NOT NULL OR (pending_command IS NULL AND pending_remove IS NULL AND pending_sent IS NULL)),
    CHECK (node_id IS NOT NULL OR NOT daemon_outdated)
);
CREATE UNIQUE INDEX profile_locations_target_node ON backups.profile_locations (target_id, coalesce(node_id, ''));
CREATE INDEX profile_locations_node ON backups.profile_locations (node_id) WHERE node_id IS NOT NULL;
CREATE TABLE backups.profile_files (
    location   text NOT NULL REFERENCES backups.profile_locations (location) ON DELETE CASCADE,
    name       text NOT NULL CHECK (name ~ '^ins_[0-9a-z]{26}\.[0-9]{8}T[0-9]{6}Z\.json$'),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (location, name)
);

-- +goose Down
DROP TABLE backups.profile_files;
DROP TABLE backups.profile_locations;
DROP TABLE backups.profile_instance;

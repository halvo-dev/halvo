-- SPEC-0006 operations. Expand only; all new columns have safe defaults.
-- +goose Up
ALTER TABLE backups.repositories
 ADD COLUMN last_prune_at timestamptz,
 ADD COLUMN forgets_since_prune bigint NOT NULL DEFAULT 0,
 ADD COLUMN last_check_at timestamptz,
 ADD COLUMN last_check_ok boolean,
 ADD COLUMN last_sample_at timestamptz,
 ADD COLUMN last_sample_ok boolean,
 ADD COLUMN delete_requested boolean NOT NULL DEFAULT false;
ALTER TABLE backups.backups ADD COLUMN description bytea,ADD COLUMN overall_deadline timestamptz;
ALTER TABLE backups.restores ADD COLUMN restore_size_bytes bigint CHECK(restore_size_bytes>=0);
ALTER TABLE backups.downloads ADD COLUMN token_envelope bytea,
 ADD COLUMN issued_auth_version bigint,ADD COLUMN issued_grant_generation bigint;
ALTER TABLE servers.servers ADD COLUMN from_backup_id text,
 ADD COLUMN keep_backups boolean NOT NULL DEFAULT true;
CREATE INDEX backups_throttle ON backups.backups(server_id,created_at);
CREATE INDEX backups_stuck ON backups.backups(state,execution_deadline) WHERE deleted_at IS NULL;
CREATE TABLE backups.operation_commands (
 id text PRIMARY KEY,
 repository_id text NOT NULL REFERENCES backups.repositories(id),
 server_id text REFERENCES servers.servers(id) ON DELETE SET NULL,
 node_id text NOT NULL REFERENCES infra.nodes(id),
 epoch bigint NOT NULL,
 generation bigint NOT NULL DEFAULT 1 CHECK(generation>=1),
 operation text NOT NULL CHECK(operation IN ('backup','restore','download')),
 operation_id text NOT NULL,
 attempt_id text NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','accepted','uncertain','succeeded','failed','fenced')),
 payload bytea,
 lease_id text REFERENCES backups.repository_leases(id),
 expires_at timestamptz NOT NULL,
 execution_deadline timestamptz,
 created_at timestamptz NOT NULL,
 accepted_at timestamptz,
 completed_at timestamptz,
 last_swept_at timestamptz,
 UNIQUE(operation,attempt_id)
);
CREATE INDEX operation_commands_open ON backups.operation_commands(node_id,state,expires_at);
-- +goose Down
DROP TABLE backups.operation_commands;
DROP INDEX backups.backups_stuck;
DROP INDEX backups.backups_throttle;
ALTER TABLE servers.servers DROP COLUMN from_backup_id,DROP COLUMN keep_backups;
ALTER TABLE backups.downloads DROP COLUMN token_envelope,DROP COLUMN issued_auth_version,DROP COLUMN issued_grant_generation;
ALTER TABLE backups.restores DROP COLUMN restore_size_bytes;
ALTER TABLE backups.backups DROP COLUMN description,DROP COLUMN overall_deadline;
ALTER TABLE backups.repositories DROP COLUMN last_prune_at,DROP COLUMN forgets_since_prune,
 DROP COLUMN last_check_at,DROP COLUMN last_check_ok,DROP COLUMN last_sample_at,DROP COLUMN last_sample_ok,DROP COLUMN delete_requested;

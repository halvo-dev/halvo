-- SPEC-0015 D38/D39. Additive storage; older panels ignore these columns.
-- +goose Up
ALTER TABLE backups.backups ADD COLUMN pre_restore_of text,
 ADD COLUMN safety_receipt boolean NOT NULL DEFAULT false;
ALTER TABLE backups.restores ADD COLUMN pre_backup_id text REFERENCES backups.backups(id) ON DELETE SET NULL,
 ADD COLUMN safety_waiting boolean NOT NULL DEFAULT false;
CREATE INDEX restores_pre_backup ON backups.restores(pre_backup_id) WHERE safety_waiting;
CREATE TABLE backups.comparisons (
 id text PRIMARY KEY CHECK(id ~ '^bcm_[0-9a-z]{26}$'),
 server_id text NOT NULL REFERENCES servers.servers(id) ON DELETE CASCADE,
 backup_id text NOT NULL REFERENCES backups.backups(id) ON DELETE CASCADE,
 node_id text NOT NULL REFERENCES infra.nodes(id) ON DELETE CASCADE,
 daemon_version text,
 hello_session bigint NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','succeeded','failed')),
 error_code text,
 result bytea CHECK(result IS NULL OR octet_length(result)<=65536),
 created_at timestamptz NOT NULL,
 finished_at timestamptz
);
CREATE UNIQUE INDEX comparisons_one_pending ON backups.comparisons(server_id) WHERE state='pending';
CREATE INDEX comparisons_recent ON backups.comparisons(server_id,created_at);
CREATE INDEX comparisons_backup ON backups.comparisons(backup_id,created_at DESC,id DESC);
CREATE INDEX comparisons_unsupported_node ON backups.comparisons(node_id,daemon_version,hello_session)
 WHERE error_code='feature_unavailable';
ALTER TABLE backups.operation_commands DROP CONSTRAINT operation_commands_operation_check;
ALTER TABLE backups.operation_commands ADD CONSTRAINT operation_commands_operation_check
 CHECK(operation IN ('backup','restore','download','compare'));

-- +goose Down
DELETE FROM backups.operation_commands WHERE operation='compare';
ALTER TABLE backups.operation_commands DROP CONSTRAINT operation_commands_operation_check;
ALTER TABLE backups.operation_commands ADD CONSTRAINT operation_commands_operation_check
 CHECK(operation IN ('backup','restore','download'));
DROP TABLE backups.comparisons;
DROP INDEX backups.restores_pre_backup;
ALTER TABLE backups.restores DROP COLUMN safety_waiting,DROP COLUMN pre_backup_id;
ALTER TABLE backups.backups DROP COLUMN safety_receipt,DROP COLUMN pre_restore_of;

-- SPEC-0006 D124 (AC-70, AC-71): resumable backup downloads. resumable is null
-- until the node decided whether the grant is served from an export; size and
-- hash are those of the finished export. A node reports in each Hello whether
-- it builds exports. export_drops are the DropBackupExport commands a node did
-- not answer yet. It references nothing: the row outlives the backup and the
-- server, and a foreign key would lock the node row after the repository.
-- Expand only (01 §4): columns and a table the previous release never reads.
-- +goose Up
ALTER TABLE backups.downloads
 ADD COLUMN resumable boolean,
 ADD COLUMN progress_bytes bigint CHECK (progress_bytes >= 0),
 ADD COLUMN size_bytes bigint CHECK (size_bytes >= 0),
 ADD COLUMN sha256 text CHECK (sha256 ~ '^[0-9a-f]{64}$');
ALTER TABLE infra.nodes ADD COLUMN supports_backup_exports boolean NOT NULL DEFAULT false;
CREATE TABLE backups.export_drops (
 command_id text PRIMARY KEY,
 node_id text NOT NULL,
 epoch bigint NOT NULL,
 server_id text NOT NULL,
 backup_id text NOT NULL,
 created_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE backups.export_drops;
ALTER TABLE infra.nodes DROP COLUMN supports_backup_exports;
ALTER TABLE backups.downloads DROP COLUMN sha256, DROP COLUMN size_bytes, DROP COLUMN progress_bytes, DROP COLUMN resumable;

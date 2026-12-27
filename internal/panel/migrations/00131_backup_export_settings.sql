-- SPEC-0006 D124, D125 (AC-72): the settings of a node for backup exports. A
-- null size is the daemon's own default, 0 turns exports off. digest_builds
-- are the backups whose export the panel still has to ask for because of
-- after_backup; download_id names the running PrepareBackupDownload, which
-- belongs to no user and therefore has no row in backups.downloads.
-- operation_commands.for_digest marks that Prepare for good, also after the
-- build was given up. unsent is true while a built command was never handed to
-- a connection of its node; commands of the previous release may have been sent
-- and keep false. export_drops.download_id is set when the DropBackupExport
-- stops a running digest build instead of following a deletion.
-- Expand only (01 §4): columns and a table the previous release never reads.
-- +goose Up
ALTER TABLE infra.nodes
 ADD COLUMN backup_export_max_bytes bigint CHECK (backup_export_max_bytes >= 0),
 ADD COLUMN backup_archive_digest text NOT NULL DEFAULT 'on_download' CHECK (backup_archive_digest IN ('on_download', 'after_backup'));
CREATE TABLE backups.digest_builds (
 backup_id text PRIMARY KEY REFERENCES backups.backups (id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL,
 next_at timestamptz NOT NULL,
 attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
 download_id text UNIQUE
);
ALTER TABLE backups.operation_commands
 ADD COLUMN for_digest boolean NOT NULL DEFAULT false,
 ADD COLUMN unsent boolean NOT NULL DEFAULT false;
ALTER TABLE backups.export_drops ADD COLUMN download_id text UNIQUE;

-- +goose Down
ALTER TABLE backups.export_drops DROP COLUMN download_id;
ALTER TABLE backups.operation_commands DROP COLUMN unsent, DROP COLUMN for_digest;
DROP TABLE backups.digest_builds;
ALTER TABLE infra.nodes DROP COLUMN backup_archive_digest, DROP COLUMN backup_export_max_bytes;

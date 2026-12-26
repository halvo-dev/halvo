-- SPEC-0006 D125 (AC-72): the digests a backup shows in list and detail. They
-- are metadata reported by the node; a restore never reads them. Null is
-- unknown: a backup from before this release until the next snapshot listing,
-- and an archive that was never exported.
-- Expand only (01 §4): nullable columns the previous release never reads.
-- +goose Up
ALTER TABLE backups.backups
 ADD COLUMN content_digest text CHECK (content_digest ~ '^restic-tree:[0-9a-f]{64}$'),
 ADD COLUMN archive_sha256 text CHECK (archive_sha256 ~ '^[0-9a-f]{64}$'),
 ADD COLUMN archive_sha256_at timestamptz,
 ADD CONSTRAINT backup_archive_sha256_pair CHECK ((archive_sha256 IS NULL) = (archive_sha256_at IS NULL));

-- +goose Down
ALTER TABLE backups.backups DROP CONSTRAINT backup_archive_sha256_pair,
 DROP COLUMN archive_sha256_at, DROP COLUMN archive_sha256, DROP COLUMN content_digest;

-- SPEC-0006 D112. Nullable fields preserve older outcomes as unknown.
-- +goose Up
ALTER TABLE backups.restores
 ADD COLUMN skipped_absolute_symlinks bigint CHECK (skipped_absolute_symlinks BETWEEN 0 AND 4294967295),
 ADD COLUMN skipped_sample text[],
 ADD CONSTRAINT restore_skip_sample_bound CHECK (
  skipped_sample IS NULL OR (
   skipped_absolute_symlinks IS NOT NULL AND
   cardinality(skipped_sample) <= 16 AND
   cardinality(skipped_sample) <= skipped_absolute_symlinks));

-- restore_id is the active write fence and clears after success. This pointer
-- is independent so polling retains the current/latest restore read model.
ALTER TABLE servers.servers ADD COLUMN latest_restore_id text
 REFERENCES backups.restores(id) ON DELETE SET NULL;
UPDATE servers.servers s SET latest_restore_id = (
 SELECT r.id FROM backups.restores r WHERE r.server_id=s.id
 ORDER BY (r.id=s.restore_id) DESC NULLS LAST,r.created_at DESC,r.id DESC LIMIT 1)
 WHERE EXISTS (SELECT 1 FROM backups.restores r WHERE r.server_id=s.id);

-- +goose Down
ALTER TABLE servers.servers DROP COLUMN latest_restore_id;
ALTER TABLE backups.restores DROP CONSTRAINT restore_skip_sample_bound,
 DROP COLUMN skipped_sample,DROP COLUMN skipped_absolute_symlinks;

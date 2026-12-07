-- SPEC-0006 D111 (T-K06): the node reports a backup's files plus directories
-- and its restorable-entry ceiling; the UI warns at backup time when a restore
-- must exceed the restore index budget. Nullable: older outcomes are unknown.
-- Expand only (01 §4): the previous release never reads these columns.
-- +goose Up
ALTER TABLE backups.backups
 ADD COLUMN entries bigint CHECK (entries >= 0),
 ADD COLUMN restorable_entry_ceiling bigint CHECK (restorable_entry_ceiling > 0),
 ADD CONSTRAINT backup_entry_ceiling_pair CHECK ((entries IS NULL) = (restorable_entry_ceiling IS NULL));

-- +goose Down
ALTER TABLE backups.backups DROP CONSTRAINT backup_entry_ceiling_pair,
 DROP COLUMN restorable_entry_ceiling, DROP COLUMN entries;

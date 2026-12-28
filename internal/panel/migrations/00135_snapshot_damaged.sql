-- TASK-0663: a repository can also be flagged because restic cannot read one of
-- its snapshots, which keeps every prune from working until the snapshot is
-- deleted. Only the list of reasons grows; the previous release never reads the
-- reason.
-- +goose Up
ALTER TABLE backups.repositories
 DROP CONSTRAINT repositories_integrity_refusal_check,
 ADD CONSTRAINT repositories_integrity_refusal_check CHECK (integrity_refusal IN ('snapshot_missing', 'check_failed', 'read_data_failed', 'snapshot_damaged'));

-- +goose Down
UPDATE backups.repositories SET integrity_refusal='check_failed' WHERE integrity_refusal='snapshot_damaged';
ALTER TABLE backups.repositories
 DROP CONSTRAINT repositories_integrity_refusal_check,
 ADD CONSTRAINT repositories_integrity_refusal_check CHECK (integrity_refusal IN ('snapshot_missing', 'check_failed', 'read_data_failed'));

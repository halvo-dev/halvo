-- T-K01 (threat-model §4.5): the panel refuses a gateway prune when the
-- repository disagrees with its records or with restic check, and flags the
-- repository for the admin health check until a later verification passes.
-- Expand only (01 §4): nullable columns the previous release never reads.
-- +goose Up
ALTER TABLE backups.repositories
 ADD COLUMN integrity_refused_at timestamptz,
 ADD COLUMN integrity_refusal text CHECK (integrity_refusal IN ('snapshot_missing', 'check_failed', 'read_data_failed')),
 ADD CONSTRAINT repository_integrity_refusal_pair CHECK ((integrity_refused_at IS NULL) = (integrity_refusal IS NULL));

-- +goose Down
ALTER TABLE backups.repositories DROP CONSTRAINT repository_integrity_refusal_pair,
 DROP COLUMN integrity_refusal, DROP COLUMN integrity_refused_at;

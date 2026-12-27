-- TASK-0552: choose which node-local backups travel with a transfer
-- (SPEC-0011 D51).
--   take_backup_ids  the selection of the request; NULL without one.
--   drop_backup_ids  the backups the start found next to the selection. The
--                    transaction that commits the transfer marks them for
--                    deletion; a transfer that does not get there deletes
--                    nothing. NULL without a selection.

-- +goose Up
ALTER TABLE servers.transfers
    ADD COLUMN take_backup_ids text[] CHECK (cardinality(take_backup_ids) <= 1000),
    ADD COLUMN drop_backup_ids text[],
    ADD CONSTRAINT transfers_backup_selection CHECK ((take_backup_ids IS NULL) = (drop_backup_ids IS NULL));

-- +goose Down
ALTER TABLE servers.transfers
    DROP CONSTRAINT transfers_backup_selection,
    DROP COLUMN drop_backup_ids,
    DROP COLUMN take_backup_ids;

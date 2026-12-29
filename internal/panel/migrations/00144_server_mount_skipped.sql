-- TASK-0677: why the node of a server left a mount out when the server last
-- started (NodeLink SkippedMount). NULL: it did not, or nothing is known.
-- Expand only (01 §4): the previous release never reads or writes the column.
-- After a rollback a value stays as it is, and the first start or report after
-- the next update sets it right.

-- +goose Up
ALTER TABLE servers.server_mounts
    ADD COLUMN skipped_reason text CHECK (skipped_reason IN ('mount_invalid', 'mount_not_allowed', 'mount_shares_filesystem'));

-- +goose Down
ALTER TABLE servers.server_mounts DROP COLUMN skipped_reason;

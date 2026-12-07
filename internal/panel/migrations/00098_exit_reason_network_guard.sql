-- The exit reason network_guard_failed (SPEC-0013 D6, D8, D23, D32(1);
-- TASK-0121, coordinator msg_5bc6ccbf8ec7): a macvlan server stopped by the
-- guard quarantine reports ExitReason 7, which the panel stores as
-- servers.last_exit_reason 'network_guard_failed' (ServerExit.reason).
--
-- Numbered 00098 (coordinator, after 00092-00097 reserved by other M6
-- tasks) so the order stays monotonic for databases already at 00091.
--
-- Expand only (01 §4): the CHECK of 00025 gains one value. The previous
-- release never writes it; Down maps any stored network_guard_failed row
-- back to 'exited' before restoring the old list, so a rollback keeps every
-- server row.

-- +goose Up
ALTER TABLE servers.servers DROP CONSTRAINT servers_last_exit_reason_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_last_exit_reason_check
    CHECK (last_exit_reason IS NULL OR last_exit_reason IN ('exited', 'out_of_memory', 'stopped', 'killed', 'disk_quota_exceeded', 'disk_reserve_reached', 'network_guard_failed'));

-- +goose Down
UPDATE servers.servers SET last_exit_reason = 'exited' WHERE last_exit_reason = 'network_guard_failed';
ALTER TABLE servers.servers DROP CONSTRAINT servers_last_exit_reason_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_last_exit_reason_check
    CHECK (last_exit_reason IS NULL OR last_exit_reason IN ('exited', 'out_of_memory', 'stopped', 'killed', 'disk_quota_exceeded', 'disk_reserve_reached'));

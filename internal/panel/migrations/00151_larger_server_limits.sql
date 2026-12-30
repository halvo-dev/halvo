-- TASK-0745: a server can have up to 1 TiB of memory and of extra swap.
--
-- Expand only (01 §4): four CHECKs accept larger values, so the previous
-- release keeps reading and writing every row after a rollback. It refuses a
-- request above 64 GiB as before.

-- +goose Up
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_memory_mib_check,
    DROP CONSTRAINT servers_swap_mib_check,
    ADD CONSTRAINT servers_memory_mib_check CHECK (memory_mib BETWEEN 128 AND 1048576),
    ADD CONSTRAINT servers_swap_mib_check CHECK (swap_mib BETWEEN -1 AND 1048576);
ALTER TABLE servers.resource_updates
    DROP CONSTRAINT resource_updates_memory_mib_check,
    DROP CONSTRAINT resource_updates_swap_mib_check,
    ADD CONSTRAINT resource_updates_memory_mib_check CHECK (memory_mib BETWEEN 128 AND 1048576),
    ADD CONSTRAINT resource_updates_swap_mib_check CHECK (swap_mib BETWEEN -1 AND 1048576);

-- +goose Down
-- Larger values become 64 GiB. The old CHECKs could come back NOT VALID and
-- keep them, but PostgreSQL checks the whole row at every update, so nothing of
-- such a server could be written any more, not even its state.
UPDATE servers.servers SET memory_mib = LEAST(memory_mib, 65536), swap_mib = LEAST(swap_mib, 65536)
WHERE memory_mib > 65536 OR swap_mib > 65536;
UPDATE servers.resource_updates SET memory_mib = LEAST(memory_mib, 65536), swap_mib = LEAST(swap_mib, 65536)
WHERE memory_mib > 65536 OR swap_mib > 65536;
ALTER TABLE servers.resource_updates
    DROP CONSTRAINT resource_updates_swap_mib_check,
    DROP CONSTRAINT resource_updates_memory_mib_check,
    ADD CONSTRAINT resource_updates_memory_mib_check CHECK (memory_mib BETWEEN 128 AND 65536),
    ADD CONSTRAINT resource_updates_swap_mib_check CHECK (swap_mib BETWEEN -1 AND 65536);
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_swap_mib_check,
    DROP CONSTRAINT servers_memory_mib_check,
    ADD CONSTRAINT servers_memory_mib_check CHECK (memory_mib BETWEEN 128 AND 65536),
    ADD CONSTRAINT servers_swap_mib_check CHECK (swap_mib BETWEEN -1 AND 65536);

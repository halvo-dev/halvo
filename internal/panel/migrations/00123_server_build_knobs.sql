-- TASK-0534: the per-server container settings of TASK-0508.
--   swap_mib            extra swap above RAM; 0 disables swap, -1 is unlimited.
--   pids                the server's PID limit; NULL inherits the node default.
--   container_settings  the overrides of ServerContainerSettings
--                       (docker_labels, tmpfs_size_mib, tmpfs_exec); a member
--                       that is absent inherits the node default.
-- Existing servers keep today's behavior: no swap, node defaults, no labels.
-- In servers.resource_updates NULL means the update leaves the value as it is,
-- so an update written by an older panel changes none of them.

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN swap_mib integer NOT NULL DEFAULT 0 CHECK (swap_mib BETWEEN -1 AND 65536),
    ADD COLUMN pids integer CHECK (pids BETWEEN 1 AND 32768),
    ADD COLUMN container_settings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(container_settings) = 'object');
ALTER TABLE servers.resource_updates
    ADD COLUMN swap_mib integer CHECK (swap_mib BETWEEN -1 AND 65536),
    ADD COLUMN pids integer CHECK (pids BETWEEN 1 AND 32768),
    ADD COLUMN container_settings jsonb CHECK (jsonb_typeof(container_settings) = 'object');

-- +goose Down
ALTER TABLE servers.resource_updates
    DROP COLUMN container_settings,
    DROP COLUMN pids,
    DROP COLUMN swap_mib;
ALTER TABLE servers.servers
    DROP COLUMN container_settings,
    DROP COLUMN pids,
    DROP COLUMN swap_mib;

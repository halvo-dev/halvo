-- TASK-0534: the container settings of TASK-0508, per server and as defaults
-- of the node.
--   swap_mib            extra swap above RAM; 0 disables swap, -1 is unlimited.
--   pids                the server's PID limit; NULL inherits the node default.
--   container_settings  the overrides of ServerContainerSettings
--                       (docker_labels, tmpfs_size_mib, tmpfs_exec); a member
--                       that is absent inherits the node default.
-- Existing servers keep today's behavior: no swap, node defaults, no labels.
-- In servers.resource_updates NULL means the update leaves the value as it is,
-- so an update written by an older panel changes none of them.
-- The node defaults have the names and bounds of NodeSettings in the API. They
-- start at the values the daemon used so far; bridge_mtu NULL is Docker's.

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN swap_mib integer NOT NULL DEFAULT 0 CHECK (swap_mib BETWEEN -1 AND 65536),
    ADD COLUMN pids integer CHECK (pids BETWEEN 1 AND 32768),
    ADD COLUMN container_settings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(container_settings) = 'object');
ALTER TABLE servers.resource_updates
    ADD COLUMN swap_mib integer CHECK (swap_mib BETWEEN -1 AND 65536),
    ADD COLUMN pids integer CHECK (pids BETWEEN 1 AND 32768),
    ADD COLUMN container_settings jsonb CHECK (jsonb_typeof(container_settings) = 'object');
ALTER TABLE infra.nodes
    ADD COLUMN tmpfs_size_mib integer NOT NULL DEFAULT 100 CHECK (tmpfs_size_mib BETWEEN 1 AND 4096),
    ADD COLUMN tmpfs_exec boolean NOT NULL DEFAULT false,
    ADD COLUMN pids integer NOT NULL DEFAULT 512 CHECK (pids BETWEEN 1 AND 32768),
    ADD COLUMN dns_servers text[] NOT NULL DEFAULT '{}' CHECK (cardinality(dns_servers) <= 3),
    ADD COLUMN bridge_mtu integer CHECK (bridge_mtu BETWEEN 1280 AND 65535),
    ADD COLUMN chown_on_start boolean NOT NULL DEFAULT false,
    ADD COLUMN console_lines_per_second integer NOT NULL DEFAULT 2000 CHECK (console_lines_per_second BETWEEN 1 AND 20000),
    ADD COLUMN console_backlog_lines integer NOT NULL DEFAULT 500 CHECK (console_backlog_lines BETWEEN 1 AND 5000);

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN console_backlog_lines,
    DROP COLUMN console_lines_per_second,
    DROP COLUMN chown_on_start,
    DROP COLUMN bridge_mtu,
    DROP COLUMN dns_servers,
    DROP COLUMN pids,
    DROP COLUMN tmpfs_exec,
    DROP COLUMN tmpfs_size_mib;
ALTER TABLE servers.resource_updates
    DROP COLUMN container_settings,
    DROP COLUMN pids,
    DROP COLUMN swap_mib;
ALTER TABLE servers.servers
    DROP COLUMN container_settings,
    DROP COLUMN pids,
    DROP COLUMN swap_mib;

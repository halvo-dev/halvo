-- TASK-0535: the server settings of SPEC-0017 and SPEC-0002 D66 (TASK-0513).
-- Expand only (01 §4): new columns with today's behavior as the default, and
-- four CHECK constraints that only gain values. The previous release never
-- reads or writes the columns.
--   servers.servers
--     crash_enabled_own, crash_clean_exit_own
--                         a true crash_policy_enabled or
--                         crash_clean_exit_is_crash is the server's own value.
--                         False is always its own value, and true without the
--                         mark follows the node. So nothing is rewritten, and
--                         a value that the previous release stores keeps its
--                         meaning.
--     crash_lock_seconds, crash_excerpt_lines
--                         the server's own values; NULL follows the node.
--     oom_killer          never sent to the node.
--     timezone            NULL: the time zone of the node.
--     autostart           whether the server starts again after its node did.
--     startup_command     the server's own startup line; NULL: the egg's.
--     skip_install        an install runs no script.
--     spec_sync_pending   the running container still has to get the current
--                         crash policy.
--     config_generation   what an administrator's form is checked against
--                         (expected_generation): the number of changes made on
--                         this server. generation also rises when the panel
--                         itself wants a node to load the spec again.
--     last_exit_reason    gains port_conflict (NodeLink ExitReason 8). A rollback
--                         stores it as exited, as in 00098.
--     network_mode        gains host and custom.
--     network_name        the Docker network of a custom server.
--   servers.resource_updates
--     spec_sync           the panel's own update with unchanged values, which
--                         makes a node load the current spec. Never shown.
--   infra.nodes
--     crash_default_*     the crash policy of servers without their own value.
--     default_network_*   the network mode of a new server.
--     host_network_allowed, custom_networks, data_mount_targets_allowed
--                         what the operator allowed on the node, from its
--                         latest runtime report; NULL: not reported.
--   infra.mounts          target_path may lie outside /mnt/; the panel checks
--                         the denied paths.
-- After a rollback the previous release shows and checks generation again. It
-- leaves config_generation as it is, and 1 on a server that it creates. So
-- after the next update a form that was opened before the rollback can miss a
-- change made in between. Only this check of forms is weaker; nodes never get
-- the column.
-- Nothing writes network_mode host and custom, network_name,
-- default_network_*, the three reported columns or another target_path yet.
-- The second part of the task does.

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN crash_enabled_own boolean NOT NULL DEFAULT false,
    ADD COLUMN crash_clean_exit_own boolean NOT NULL DEFAULT false,
    ADD COLUMN crash_lock_seconds integer CHECK (crash_lock_seconds BETWEEN 0 AND 3600),
    ADD COLUMN crash_excerpt_lines integer CHECK (crash_excerpt_lines BETWEEN 0 AND 50),
    ADD COLUMN oom_killer boolean NOT NULL DEFAULT true,
    ADD COLUMN timezone text CHECK (octet_length(timezone) BETWEEN 1 AND 64),
    ADD COLUMN autostart boolean NOT NULL DEFAULT true,
    ADD COLUMN startup_command text CHECK (octet_length(startup_command) BETWEEN 1 AND 4096),
    ADD COLUMN skip_install boolean NOT NULL DEFAULT false,
    ADD COLUMN spec_sync_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN config_generation bigint NOT NULL DEFAULT 1 CHECK (config_generation >= 1),
    ADD COLUMN network_name text CHECK (octet_length(network_name) BETWEEN 1 AND 64),
    DROP CONSTRAINT servers_last_exit_reason_check,
    ADD CONSTRAINT servers_last_exit_reason_check CHECK (last_exit_reason IS NULL OR last_exit_reason IN ('exited', 'out_of_memory', 'stopped',
        'killed', 'disk_quota_exceeded', 'disk_reserve_reached', 'network_guard_failed', 'port_conflict')),
    DROP CONSTRAINT servers_network_mode_check,
    ADD CONSTRAINT servers_network_mode_check CHECK (network_mode IN ('bridge', 'macvlan', 'host', 'custom')),
    -- One direction only: the previous release changes the mode alone.
    ADD CONSTRAINT servers_network_name CHECK (network_mode <> 'custom' OR network_name IS NOT NULL);
CREATE INDEX servers_spec_sync ON servers.servers (node_id, id) WHERE spec_sync_pending;
-- Forms that are open during the update stay valid.
UPDATE servers.servers SET config_generation = generation;

ALTER TABLE servers.resource_updates ADD COLUMN spec_sync boolean NOT NULL DEFAULT false;

ALTER TABLE infra.nodes
    ADD COLUMN crash_default_enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN crash_default_clean_exit boolean NOT NULL DEFAULT true,
    ADD COLUMN crash_default_lock_seconds integer NOT NULL DEFAULT 60 CHECK (crash_default_lock_seconds BETWEEN 0 AND 3600),
    ADD COLUMN crash_default_excerpt_lines integer NOT NULL DEFAULT 2 CHECK (crash_default_excerpt_lines BETWEEN 0 AND 50),
    ADD COLUMN default_network_mode text NOT NULL DEFAULT 'bridge' CHECK (default_network_mode IN ('bridge', 'macvlan', 'host', 'custom')),
    ADD COLUMN default_network_name text CHECK (octet_length(default_network_name) BETWEEN 1 AND 64),
    ADD COLUMN host_network_allowed boolean,
    ADD COLUMN custom_networks jsonb CHECK (custom_networks IS NULL OR (jsonb_typeof(custom_networks) = 'array' AND jsonb_array_length(custom_networks) <= 32)),
    ADD COLUMN data_mount_targets_allowed boolean,
    ADD CONSTRAINT nodes_default_network_name CHECK ((default_network_mode = 'custom') = (default_network_name IS NOT NULL));

ALTER TABLE infra.mounts
    DROP CONSTRAINT mounts_target_path_check,
    ADD CONSTRAINT mounts_target_path_check CHECK (octet_length(target_path) BETWEEN 2 AND 4096 AND left(target_path, 1) = '/');

-- +goose Down
-- A rollback keeps every server. One in host or custom mode becomes a bridge
-- server, without the address of its custom network, as in 00094. A mount that
-- the previous schema cannot hold is deleted.
DELETE FROM infra.mounts WHERE octet_length(target_path) < 6 OR left(target_path, 5) <> '/mnt/';
ALTER TABLE infra.mounts
    DROP CONSTRAINT mounts_target_path_check,
    ADD CONSTRAINT mounts_target_path_check CHECK (octet_length(target_path) BETWEEN 6 AND 4096 AND left(target_path, 5) = '/mnt/');

ALTER TABLE infra.nodes
    DROP CONSTRAINT nodes_default_network_name,
    DROP COLUMN data_mount_targets_allowed,
    DROP COLUMN custom_networks,
    DROP COLUMN host_network_allowed,
    DROP COLUMN default_network_name,
    DROP COLUMN default_network_mode,
    DROP COLUMN crash_default_excerpt_lines,
    DROP COLUMN crash_default_lock_seconds,
    DROP COLUMN crash_default_clean_exit,
    DROP COLUMN crash_default_enabled;

ALTER TABLE servers.resource_updates DROP COLUMN spec_sync;

UPDATE servers.servers s SET primary_allocation_id = NULL
    FROM infra.allocations a WHERE a.id = s.primary_allocation_id AND a.kind = 'macvlan' AND s.network_mode = 'custom';
DELETE FROM infra.allocations a USING servers.servers s
    WHERE a.kind = 'macvlan' AND s.network_mode = 'custom' AND s.id IN (a.server_id, a.hold_server_id);
UPDATE servers.servers SET network_mode = 'bridge' WHERE network_mode IN ('host', 'custom');
UPDATE servers.servers SET last_exit_reason = 'exited' WHERE last_exit_reason = 'port_conflict';
DROP INDEX servers.servers_spec_sync;
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_network_name,
    DROP CONSTRAINT servers_network_mode_check,
    ADD CONSTRAINT servers_network_mode_check CHECK (network_mode IN ('bridge', 'macvlan')),
    DROP CONSTRAINT servers_last_exit_reason_check,
    ADD CONSTRAINT servers_last_exit_reason_check CHECK (last_exit_reason IS NULL OR last_exit_reason IN ('exited', 'out_of_memory', 'stopped',
        'killed', 'disk_quota_exceeded', 'disk_reserve_reached', 'network_guard_failed')),
    DROP COLUMN network_name,
    DROP COLUMN config_generation,
    DROP COLUMN spec_sync_pending,
    DROP COLUMN skip_install,
    DROP COLUMN startup_command,
    DROP COLUMN autostart,
    DROP COLUMN timezone,
    DROP COLUMN oom_killer,
    DROP COLUMN crash_excerpt_lines,
    DROP COLUMN crash_lock_seconds,
    DROP COLUMN crash_clean_exit_own,
    DROP COLUMN crash_enabled_own;

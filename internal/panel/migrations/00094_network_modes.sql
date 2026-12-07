-- Network modes (SPEC-0013 D1, D3, D19, D25(19), D28, D31(1), D32;
-- TASK-0123).
--
-- Expand only (01 §4): new columns with defaults, a CHECK on a new column
-- and a partial unique index. The previous release never writes macvlan
-- and keeps working on this schema after a rollback (self-update,
-- ADR-0022): it reads every server as bridge and ignores the pool columns.
--
--   servers.servers     D1: network_mode bridge (default) | macvlan; only
--                       updateAdminServerStartup changes it.
--   infra.nodes         D1, D28, D32(2): the node's IPv4 macvlan pool
--                       (subnet, gateway, ip_range), all three or none;
--                       delivered as NodeSettings.macvlan = 14 with
--                       settings_revision (SPEC-0007 D67).
--   infra.allocations   D3, D25(19), D31(1): kind port | macvlan. A
--                       macvlan row is a pool address (port = the server's
--                       container port, informational), unique per node by
--                       (node_id, ip); the panel deletes it once neither a
--                       desired holder nor a hold remains (it never
--                       becomes a free row).

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN network_mode text NOT NULL DEFAULT 'bridge' CHECK (network_mode IN ('bridge', 'macvlan'));

ALTER TABLE infra.nodes
    ADD COLUMN macvlan_subnet text CHECK (macvlan_subnet IS NULL OR octet_length(macvlan_subnet) BETWEEN 9 AND 18),
    ADD COLUMN macvlan_gateway text CHECK (macvlan_gateway IS NULL OR octet_length(macvlan_gateway) BETWEEN 7 AND 15),
    ADD COLUMN macvlan_ip_range text CHECK (macvlan_ip_range IS NULL OR octet_length(macvlan_ip_range) BETWEEN 9 AND 18),
    ADD CONSTRAINT nodes_macvlan_pool CHECK ((macvlan_subnet IS NULL) = (macvlan_gateway IS NULL)
        AND (macvlan_subnet IS NULL) = (macvlan_ip_range IS NULL));

ALTER TABLE infra.allocations
    ADD COLUMN kind text NOT NULL DEFAULT 'port' CHECK (kind IN ('port', 'macvlan')),
    -- D32(2): a pool address is IPv4.
    ADD CONSTRAINT allocations_macvlan_ipv4 CHECK (kind = 'port' OR NOT ipv6);
CREATE UNIQUE INDEX allocations_macvlan_address ON infra.allocations (node_id, ip) WHERE kind = 'macvlan';

-- +goose Down
-- A rollback keeps every server: macvlan servers lose their pool address
-- (primary cleared first, composite key of 00041) and run as bridge servers
-- without an allocation until an admin assigns one.
UPDATE servers.servers s SET primary_allocation_id = NULL
    FROM infra.allocations a WHERE a.id = s.primary_allocation_id AND a.kind = 'macvlan';
DELETE FROM infra.allocations WHERE kind = 'macvlan';
DROP INDEX infra.allocations_macvlan_address;
ALTER TABLE infra.allocations
    DROP CONSTRAINT allocations_macvlan_ipv4,
    DROP COLUMN kind;
ALTER TABLE infra.nodes
    DROP CONSTRAINT nodes_macvlan_pool,
    DROP COLUMN macvlan_ip_range,
    DROP COLUMN macvlan_gateway,
    DROP COLUMN macvlan_subnet;
ALTER TABLE servers.servers DROP COLUMN network_mode;

-- Allocations and network (SPEC-0005 TASK-0043, D1–D10, D37, D40, D44–D46,
-- D59–D61, D66–D68): node allocations with one desired holder (server_id)
-- and one port hold (hold_*), the primary allocation as a composite foreign
-- key on the server, the node's auto-allocation range and the v1.4 Hello
-- facts (bridge_ipv6, api_port), the port-set hash of a start command, and
-- the read schema of suspension and deletion (D61) that TASK-0047 needs for
-- effective permissions (TASK-0048 adds the rest in 00042).
--
-- Expand/contract (01 §4): every new column is nullable or has a default and
-- no existing constraint narrows, so the SPEC-0004 code keeps working on this
-- schema (self-update rollback).

-- +goose Up
ALTER TABLE infra.nodes
    -- SystemInfo 17–18 of the last v1.4 Hello (D3, D40); NULL before it.
    ADD COLUMN bridge_ipv6 boolean,
    ADD COLUMN api_port integer CHECK (api_port IS NULL OR api_port BETWEEN 1 AND 65535),
    -- D8: the client auto-allocation range; NULL range until set.
    ADD COLUMN auto_allocation_enabled boolean NOT NULL DEFAULT false,
    ADD COLUMN auto_allocation_port_start integer,
    ADD COLUMN auto_allocation_port_end integer,
    ADD CONSTRAINT nodes_auto_allocation CHECK (
        (auto_allocation_port_start IS NULL AND auto_allocation_port_end IS NULL AND NOT auto_allocation_enabled)
        OR (auto_allocation_port_start BETWEEN 1024 AND 65535 AND auto_allocation_port_end BETWEEN 1024 AND 65535
            AND auto_allocation_port_start <= auto_allocation_port_end
            AND auto_allocation_port_end - auto_allocation_port_start < 10000));

-- One (node, ip, port) pair. server_id is the desired holder; the hold
-- columns are the one port hold of D59 (pending with the start command that
-- may bind it, running with the container that binds it, releasing after a
-- removal until absence is confirmed). Free = no desired holder and no hold.
CREATE TABLE infra.allocations (
    id                text PRIMARY KEY,
    node_id           text NOT NULL REFERENCES infra.nodes (id),
    -- Canonical netip text; 0.0.0.0 and :: are the wildcards (D2).
    ip                text NOT NULL CHECK (octet_length(ip) BETWEEN 2 AND 45),
    ipv6              boolean NOT NULL GENERATED ALWAYS AS (strpos(ip, ':') > 0) STORED,
    port              integer NOT NULL CHECK (port BETWEEN 1024 AND 65535),
    alias             text CHECK (alias IS NULL OR char_length(alias) <= 255),
    server_id         text REFERENCES servers.servers (id) ON DELETE NO ACTION,
    notes             text CHECK (notes IS NULL OR char_length(notes) <= 256),
    hold_server_id    text REFERENCES servers.servers (id) ON DELETE NO ACTION,
    hold_state        text CHECK (hold_state IS NULL OR hold_state IN ('pending', 'running', 'releasing')),
    -- The start command a pending hold (or a releasing one, until its
    -- command is terminal) belongs to; no foreign key: a hold is cleared
    -- before its server and commands are deleted.
    hold_command_id   text,
    -- The container that binds (running) or may still bind the port.
    hold_container_id text CHECK (hold_container_id IS NULL OR octet_length(hold_container_id) BETWEEN 1 AND 128),
    hold_generation   bigint CHECK (hold_generation IS NULL OR hold_generation >= 1),
    created_at        timestamptz NOT NULL,
    CONSTRAINT allocations_node_ip_port UNIQUE (node_id, ip, port),
    CONSTRAINT allocations_id_server UNIQUE (id, server_id),
    CONSTRAINT allocations_hold CHECK ((hold_server_id IS NULL) = (hold_state IS NULL)),
    CONSTRAINT allocations_hold_fields CHECK (hold_state IS NOT NULL
        OR (hold_command_id IS NULL AND hold_container_id IS NULL AND hold_generation IS NULL)),
    CONSTRAINT allocations_pending CHECK (hold_state IS DISTINCT FROM 'pending'
        OR (hold_command_id IS NOT NULL AND hold_generation IS NOT NULL)),
    CONSTRAINT allocations_running CHECK (hold_state IS DISTINCT FROM 'running' OR hold_container_id IS NOT NULL),
    CONSTRAINT allocations_notes CHECK (notes IS NULL OR server_id IS NOT NULL)
);
CREATE INDEX allocations_node_order ON infra.allocations (node_id, (ip::inet), port);
CREATE INDEX allocations_server ON infra.allocations (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX allocations_hold_server ON infra.allocations (hold_server_id) WHERE hold_server_id IS NOT NULL;

ALTER TABLE servers.servers
    -- D1, D45: one of the server's own allocations, enforced by the composite
    -- key; not deferrable, so an ordering bug fails at its statement.
    ADD COLUMN primary_allocation_id text,
    ADD CONSTRAINT servers_primary_allocation FOREIGN KEY (primary_allocation_id, id)
        REFERENCES infra.allocations (id, server_id) ON UPDATE NO ACTION ON DELETE NO ACTION NOT DEFERRABLE,
    -- D8: NULL = no client self-service additions.
    ADD COLUMN allocation_limit integer CHECK (allocation_limit IS NULL OR allocation_limit BETWEEN 0 AND 100),
    -- D10.
    ADD COLUMN force_outgoing_ip boolean NOT NULL DEFAULT false,
    -- D29, D30, D32, D61: the read schema of suspension and deletion.
    ADD COLUMN suspended_at timestamptz,
    ADD COLUMN deletion_state text CHECK (deletion_state IS NULL OR deletion_state IN ('pending', 'failed', 'forced')),
    ADD COLUMN deletion_error_code text,
    ADD CONSTRAINT servers_deletion_error CHECK ((deletion_state IS NOT DISTINCT FROM 'failed') = (deletion_error_code IS NOT NULL));
CREATE INDEX servers_primary_allocation ON servers.servers (primary_allocation_id) WHERE primary_allocation_id IS NOT NULL;

-- D60, D70: the PortSetRef hash of the bindings a start command's spec had
-- when its holds were created; a matching successful result makes them
-- running.
ALTER TABLE servers.commands
    ADD COLUMN port_set_sha256 text CHECK (port_set_sha256 IS NULL OR port_set_sha256 ~ '^[0-9a-f]{64}$');

-- +goose Down
ALTER TABLE servers.commands DROP COLUMN port_set_sha256;
DROP INDEX servers.servers_primary_allocation;
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_deletion_error,
    DROP CONSTRAINT servers_primary_allocation,
    DROP COLUMN deletion_error_code,
    DROP COLUMN deletion_state,
    DROP COLUMN suspended_at,
    DROP COLUMN force_outgoing_ip,
    DROP COLUMN allocation_limit,
    DROP COLUMN primary_allocation_id;
DROP TABLE infra.allocations;
ALTER TABLE infra.nodes
    DROP CONSTRAINT nodes_auto_allocation,
    DROP COLUMN auto_allocation_port_end,
    DROP COLUMN auto_allocation_port_start,
    DROP COLUMN auto_allocation_enabled,
    DROP COLUMN api_port,
    DROP COLUMN bridge_ipv6;

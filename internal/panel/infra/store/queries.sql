-- name: CreateNode :one
INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ($1, $2, $3, 0, 0, $4)
ON CONFLICT (name) DO NOTHING
RETURNING id;

-- name: GetNode :one
SELECT id, name, public_url, enrollment_epoch, enrolled_at, last_seen_at, hello_session, daemon_version, userns_remap, sftp_port, sftp_host_key_fingerprint, contract_version, decommissioned_at, last_outage_started_at, last_outage_ended_at, description, public, sftp_alias, cpu_capacity_percent, cpu_overallocation_percent, deployment, docker_mode
FROM infra.nodes WHERE id = $1;

-- name: ListNodes :many
SELECT id, name, public_url, enrollment_epoch, enrolled_at, last_seen_at, hello_session, daemon_version, userns_remap, sftp_port, sftp_host_key_fingerprint, contract_version, decommissioned_at, last_outage_started_at, last_outage_ended_at, description, public, sftp_alias, cpu_capacity_percent, cpu_overallocation_percent, deployment, docker_mode
FROM infra.nodes
WHERE id > sqlc.arg(after)
ORDER BY id
LIMIT sqlc.arg(max);

-- name: GetNodes :many
SELECT id, name, public_url, enrollment_epoch, enrolled_at, last_seen_at, hello_session, daemon_version, userns_remap, sftp_port, sftp_host_key_fingerprint, contract_version, decommissioned_at, last_outage_started_at, last_outage_ended_at, description, public, sftp_alias, cpu_capacity_percent, cpu_overallocation_percent, deployment, docker_mode
FROM infra.nodes WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: LockNode :one
-- S-11: server create holds this row lock while it counts and inserts. It
-- excludes every other LockNode and every FOR SHARE, but not the FOR KEY
-- SHARE of a foreign key: a stop that holds its server row can still insert
-- its command (Service.LockNode, internal/panel/doc.go).
SELECT id, enrollment_epoch FROM infra.nodes WHERE id = $1 FOR NO KEY UPDATE;

-- name: LockNodeExclusive :one
-- Only to delete the node or change its name, a unique key
-- (Service.LockNodeExclusive).
SELECT id, enrollment_epoch FROM infra.nodes WHERE id = $1 FOR UPDATE;

-- name: GetNodeKey :one
SELECT public_key, enrollment_epoch FROM infra.nodes
WHERE id = $1 AND enrollment_epoch > 0 AND public_key IS NOT NULL;

-- name: EnrolledOrigins :many
SELECT public_url FROM infra.nodes WHERE enrollment_epoch > 0 AND decommissioned_at IS NULL ORDER BY id;

-- name: InsertEnrollmentToken :exec
INSERT INTO infra.enrollment_tokens (token_sha256, node_id, created_at, expires_at)
VALUES ($1, $2, $3, $4);

-- name: InvalidateUnusedTokens :execrows
UPDATE infra.enrollment_tokens
SET invalidated_at = sqlc.arg(now)
WHERE node_id = sqlc.arg(node_id) AND used_at IS NULL AND invalidated_at IS NULL;

-- name: EnrollmentTokenNode :one
-- Unlocked lookup: Enroll finds the node first so it can lock the node row
-- before the token row (the panel's lock order, internal/panel/doc.go).
SELECT node_id FROM infra.enrollment_tokens WHERE token_sha256 = $1;

-- name: LockEnrollmentToken :one
SELECT node_id, expires_at, used_at, invalidated_at
FROM infra.enrollment_tokens WHERE token_sha256 = $1 FOR UPDATE;

-- name: MarkTokenUsed :exec
UPDATE infra.enrollment_tokens SET used_at = $2 WHERE token_sha256 = $1;

-- name: EnrollNode :one
-- Replaces the key on the same row and increments the epoch (D19).
UPDATE infra.nodes
SET public_key = sqlc.arg(public_key),
    enrollment_epoch = enrollment_epoch + 1,
    enrolled_at = sqlc.arg(now),
    last_seen_at = NULL,
    last_outage_started_at = NULL,
    last_outage_ended_at = NULL,
    daemon_version = sqlc.narg(daemon_version),
    contract_version = sqlc.narg(contract_version),
    system_os = sqlc.narg(system_os),
    system_arch = sqlc.narg(system_arch),
    system_kernel = sqlc.narg(system_kernel),
    docker_version = sqlc.narg(docker_version),
    cpu_count = sqlc.narg(cpu_count),
    memory_bytes = sqlc.narg(memory_bytes),
    -- TASK-0580, TASK-0535: they describe the host of the previous enrollment
    -- and what its operator allows.
    interface_addresses = NULL,
    swap_accounting = NULL,
    host_network_allowed = NULL,
    custom_networks = NULL,
    data_mount_targets_allowed = NULL,
    -- TASK-0685, TASK-0725: the next Hello reports them.
    deployment = NULL,
    docker_mode = NULL,
    decommissioned_at = NULL
WHERE id = sqlc.arg(id)
RETURNING enrollment_epoch;

-- name: FenceNode :one
-- SPEC-0006 D114 (TASK-0218): the decommission fence. The epoch moves on and
-- the key is removed, so every assertion, Hello and heartbeat of the old
-- daemon fails; only a new enrollment (a new token) stores a key again.
UPDATE infra.nodes
SET enrollment_epoch = CASE WHEN enrollment_epoch > 0 THEN enrollment_epoch + 1 ELSE 0 END,
    public_key = NULL,
    last_seen_at = NULL,
    decommissioned_at = coalesce(decommissioned_at, sqlc.arg(now)::timestamptz)
WHERE id = sqlc.arg(id)
RETURNING enrollment_epoch;

-- name: RecordHello :one
-- Only for the node's current epoch; a Hello of another epoch changes nothing.
-- D36: both outage columns use the old last_seen_at in this atomic UPDATE.
-- A gap that began before panel startup leaves the previous outage intact.
UPDATE infra.nodes
SET last_seen_at = sqlc.arg(now),
    last_outage_started_at = CASE
        WHEN last_seen_at >= sqlc.arg(panel_started_at)::timestamptz AND last_seen_at <= sqlc.arg(outage_cutoff)::timestamptz
        THEN last_seen_at ELSE last_outage_started_at END,
    last_outage_ended_at = CASE
        WHEN last_seen_at >= sqlc.arg(panel_started_at)::timestamptz AND last_seen_at <= sqlc.arg(outage_cutoff)::timestamptz
        THEN sqlc.arg(now)::timestamptz ELSE last_outage_ended_at END,
    hello_session = hello_session + 1,
    daemon_version = sqlc.arg(daemon_version),
    contract_version = sqlc.arg(contract_version),
    system_os = sqlc.narg(system_os),
    system_arch = sqlc.narg(system_arch),
    system_kernel = sqlc.narg(system_kernel),
    docker_version = sqlc.narg(docker_version),
    cpu_count = sqlc.narg(cpu_count),
    memory_bytes = sqlc.narg(memory_bytes),
    userns_remap = sqlc.arg(userns_remap),
    sftp_port = sqlc.narg(sftp_port),
    sftp_host_key_fingerprint = sqlc.narg(sftp_host_key_fingerprint),
    bridge_ipv6 = sqlc.narg(bridge_ipv6),
    api_port = sqlc.narg(api_port)
WHERE id = sqlc.arg(id) AND enrollment_epoch = sqlc.arg(epoch)
RETURNING hello_session;

-- name: TouchNode :execrows
-- Matches only the node's current epoch; last_seen_at never moves back.
-- D36: the same outage predicate as RecordHello, including the offline boundary.
UPDATE infra.nodes
SET last_seen_at = GREATEST(COALESCE(last_seen_at, sqlc.arg(now)::timestamptz), sqlc.arg(now)::timestamptz),
    last_outage_started_at = CASE
        WHEN last_seen_at >= sqlc.arg(panel_started_at)::timestamptz AND last_seen_at <= sqlc.arg(outage_cutoff)::timestamptz
        THEN last_seen_at ELSE last_outage_started_at END,
    last_outage_ended_at = CASE
        WHEN last_seen_at >= sqlc.arg(panel_started_at)::timestamptz AND last_seen_at <= sqlc.arg(outage_cutoff)::timestamptz
        THEN sqlc.arg(now)::timestamptz ELSE last_outage_ended_at END
WHERE id = sqlc.arg(id) AND enrollment_epoch = sqlc.arg(epoch);

-- name: NodeEpochForShare :one
-- Locks the epoch against a concurrent re-enrollment for the rest of the
-- transaction (D27 epoch binding).
SELECT enrollment_epoch, hello_session, last_seen_at FROM infra.nodes WHERE id = $1 FOR SHARE;

-- name: EnrolledNodeIDs :many
-- Every enrolled node: a user-wide revocation is delivered to each of them
-- (SPEC-0003 § Behavior 6.2). No lock.
-- A decommissioned node gets nothing (SPEC-0006 D114).
SELECT id FROM infra.nodes WHERE enrollment_epoch > 0 AND decommissioned_at IS NULL ORDER BY id;

-- name: RecordFacts :exec
-- The SPEC-0004 SystemInfo facts of a v1.3 Hello, in the Hello transaction
-- after RecordHello (which holds the node row).
UPDATE infra.nodes
SET disk_quota_mode = sqlc.arg(disk_quota_mode),
    userland_proxy = sqlc.arg(userland_proxy),
    transparent_huge_pages = sqlc.arg(transparent_huge_pages),
    cpu_burst_supported = sqlc.arg(cpu_burst_supported),
    docker_data_root_separate = sqlc.narg(docker_data_root_separate),
    servers_dir_separate = sqlc.narg(servers_dir_separate),
    legacy_volume_count = sqlc.arg(legacy_volume_count),
    checks = sqlc.arg(checks),
    cpu_cores = sqlc.arg(cpu_cores),
    migrations = sqlc.arg(migrations)
WHERE id = sqlc.arg(id);

-- name: SetNodeMigrations :exec
UPDATE infra.nodes SET migrations = sqlc.arg(migrations) WHERE id = sqlc.arg(id);

-- name: NodeResources :one
-- Facts, settings and capacity of one node (admission, Node JSON).
SELECT id, cpu_count, memory_bytes, disk_quota_mode, userland_proxy, transparent_huge_pages, cpu_burst_supported,
       docker_data_root_separate, servers_dir_separate, legacy_volume_count, checks, cpu_cores, migrations,
       disk_overallocation_percent, memory_overallocation_percent, reserved_shared_cores, memory_reserve_mib,
       bridge_ipv6, api_port, sftp_port, auto_allocation_enabled, auto_allocation_port_start, auto_allocation_port_end
FROM infra.nodes WHERE id = $1;

-- name: SetNodeSettings :exec
UPDATE infra.nodes
SET disk_overallocation_percent = sqlc.arg(disk_overallocation_percent),
    memory_overallocation_percent = sqlc.arg(memory_overallocation_percent),
    reserved_shared_cores = sqlc.arg(reserved_shared_cores),
    memory_reserve_mib = sqlc.arg(memory_reserve_mib)
WHERE id = sqlc.arg(id);

-- name: LockUsage :one
SELECT received_at, sampled_at FROM infra.node_usage WHERE node_id = $1 FOR UPDATE;

-- name: UpsertUsage :exec
INSERT INTO infra.node_usage (node_id, sampled_at, received_at, cpu_pressure_avg10, cpu_pressure_avg60,
                              memory_available_bytes, data_capacity_bytes, data_free_bytes, data_committed_bytes,
                              reserve_monitor_tripped)
VALUES (sqlc.arg(node_id), sqlc.arg(sampled_at), sqlc.arg(received_at), sqlc.arg(cpu_pressure_avg10),
        sqlc.arg(cpu_pressure_avg60), sqlc.arg(memory_available_bytes), sqlc.arg(data_capacity_bytes),
        sqlc.arg(data_free_bytes), sqlc.arg(data_committed_bytes), sqlc.arg(reserve_monitor_tripped))
ON CONFLICT (node_id) DO UPDATE
SET sampled_at = EXCLUDED.sampled_at, received_at = EXCLUDED.received_at,
    cpu_pressure_avg10 = EXCLUDED.cpu_pressure_avg10, cpu_pressure_avg60 = EXCLUDED.cpu_pressure_avg60,
    memory_available_bytes = EXCLUDED.memory_available_bytes, data_capacity_bytes = EXCLUDED.data_capacity_bytes,
    data_free_bytes = EXCLUDED.data_free_bytes, data_committed_bytes = EXCLUDED.data_committed_bytes,
    reserve_monitor_tripped = EXCLUDED.reserve_monitor_tripped;

-- name: GetUsage :one
SELECT sampled_at, cpu_pressure_avg10, cpu_pressure_avg60, memory_available_bytes, data_capacity_bytes,
       data_free_bytes, data_committed_bytes, reserve_monitor_tripped
FROM infra.node_usage WHERE node_id = $1;

-- name: SetAutoAllocation :exec
-- SPEC-0005 D8; the caller holds the node row.
UPDATE infra.nodes
SET auto_allocation_enabled = sqlc.arg(enabled),
    auto_allocation_port_start = sqlc.arg(port_start),
    auto_allocation_port_end = sqlc.arg(port_end)
WHERE id = sqlc.arg(id);

-- Allocations (SPEC-0005 § Behavior 1, 2; D1–D8, D44, D59). Every writer
-- holds the node row (LockNode when the desired set or the node's count
-- can change, FOR SHARE otherwise) and locks allocation rows in ID order.

-- name: ListAllocations :many
-- Ordered by (ip as an address, port); keyset after (after_ip, after_port).
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations
WHERE node_id = sqlc.arg(node_id)
  AND (sqlc.narg(ip)::text IS NULL OR ip = sqlc.narg(ip)::text)
  AND (sqlc.narg(port)::integer IS NULL OR port = sqlc.narg(port)::integer)
  AND (sqlc.narg(assigned)::boolean IS NULL OR (server_id IS NOT NULL) = sqlc.narg(assigned)::boolean)
  AND (sqlc.narg(after_ip)::text IS NULL
       OR (ip::inet, port) > (sqlc.narg(after_ip)::text::inet, sqlc.arg(after_port)::integer))
ORDER BY ip::inet, port
LIMIT sqlc.arg(max);

-- name: GetAllocation :one
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE id = $1;

-- name: GetAllocations :many
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: LockAllocations :many
-- Row locks in ID order (D37).
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE id = ANY (sqlc.arg(ids)::text[])
ORDER BY id FOR UPDATE;

-- name: LockAllocationsOnIP :many
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE node_id = sqlc.arg(node_id) AND ip = sqlc.arg(ip)
ORDER BY id FOR UPDATE;

-- name: ServerAllocations :many
-- The desired allocations of a server, ordered by (ip, port).
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE server_id = $1
ORDER BY ip::inet, port;

-- name: ServersAllocations :many
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE server_id = ANY (sqlc.arg(server_ids)::text[])
ORDER BY server_id, ip::inet, port;

-- name: HeldBy :many
-- The allocations a server holds (any hold state), in ID order.
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE hold_server_id = $1
ORDER BY id;

-- name: NodeHolds :many
-- Every allocation of a node with a hold, in ID order (Hello).
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations WHERE node_id = $1 AND hold_state IS NOT NULL
ORDER BY id;

-- name: AllocationsAt :many
-- The node's allocations at the given (ip, port) pairs (Hello bindings).
SELECT a.id, a.node_id, a.ip, a.port, a.alias, a.server_id, a.notes, a.hold_server_id, a.hold_state,
       a.hold_command_id, a.hold_container_id, a.hold_generation, a.kind, a.show_port, a.is_locked
FROM infra.allocations a
WHERE a.node_id = sqlc.arg(node_id)
  AND (a.ip, a.port) IN (SELECT unnest(sqlc.arg(ips)::text[]), unnest(sqlc.arg(ports)::integer[]))
ORDER BY a.id;

-- name: CountCommitted :one
-- D68: the node's allocations with a desired holder or any hold, each once.
-- SPEC-0013 D31(1): a macvlan address publishes no host port.
SELECT count(*)::bigint FROM infra.allocations
WHERE node_id = $1 AND (server_id IS NOT NULL OR hold_state IS NOT NULL) AND kind = 'port';

-- name: WildcardConflict :many
-- D4: on one node and family a port is on the wildcard or on concrete
-- addresses, never both. Lists the existing allocations that conflict with
-- new ones of the given kind (wildcard or concrete) at these ports.
SELECT ip, port FROM infra.allocations
WHERE node_id = sqlc.arg(node_id) AND ipv6 = sqlc.arg(ipv6) AND port = ANY (sqlc.arg(ports)::integer[])
  AND (ip IN ('0.0.0.0', '::')) <> sqlc.arg(wildcard)::boolean AND kind = 'port'
ORDER BY port
LIMIT 1;

-- name: InsertAllocations :execrows
-- Existing (node, ip, port) pairs are skipped (§ Behavior 1.2).
INSERT INTO infra.allocations (id, node_id, ip, port, alias, created_at)
SELECT unnest(sqlc.arg(ids)::text[]), sqlc.arg(node_id)::text, unnest(sqlc.arg(ips)::text[]),
       unnest(sqlc.arg(ports)::integer[]), sqlc.narg(alias)::text, sqlc.arg(created_at)::timestamptz
ON CONFLICT (node_id, ip, port) DO NOTHING;

-- name: SetAllocationDisplay :execrows
UPDATE infra.allocations
SET alias = sqlc.narg(alias), show_port = sqlc.arg(show_port), is_locked = sqlc.arg(is_locked)
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: DeleteAllocations :execrows
-- Only free allocations: a desired or held one is never deleted (D44).
DELETE FROM infra.allocations
WHERE id = ANY (sqlc.arg(ids)::text[]) AND node_id = sqlc.arg(node_id)
  AND server_id IS NULL AND hold_state IS NULL AND kind = 'port';

-- name: AssignAllocation :execrows
UPDATE infra.allocations SET server_id = sqlc.arg(server_id)
WHERE id = sqlc.arg(id) AND server_id IS NULL
  AND (hold_server_id IS NULL OR hold_server_id = sqlc.arg(server_id));

-- name: ReleaseAllocation :execrows
-- D44, D45, D59: clears the desired holder, the notes and the lock (it is
-- for this assignment, TASK-0537); a pending or running hold of the server
-- becomes releasing (it may still be bound). A transfer source keeps its lock
-- until ClearHold, because a revert assigns it again.
UPDATE infra.allocations
SET server_id = NULL, notes = NULL, is_locked = is_locked AND hold_state IS NOT DISTINCT FROM 'transfer_source',
    hold_state = CASE WHEN hold_state IN ('pending', 'running') THEN 'releasing' ELSE hold_state END
WHERE id = sqlc.arg(id) AND server_id = sqlc.arg(server_id);

-- name: SetAllocationNotes :execrows
UPDATE infra.allocations SET notes = sqlc.narg(notes) WHERE id = sqlc.arg(id) AND server_id = sqlc.arg(server_id);

-- name: SetHold :exec
UPDATE infra.allocations
SET hold_server_id = sqlc.arg(hold_server_id), hold_state = sqlc.arg(hold_state),
    hold_command_id = sqlc.narg(hold_command_id), hold_container_id = sqlc.narg(hold_container_id),
    hold_generation = sqlc.narg(hold_generation), hold_transfer_id = sqlc.narg(hold_transfer_id)
WHERE id = sqlc.arg(id);

-- name: ClearHold :exec
-- A transfer source that nobody holds afterwards loses its lock like any
-- released allocation.
UPDATE infra.allocations
SET is_locked = is_locked AND (server_id IS NOT NULL OR hold_state IS DISTINCT FROM 'transfer_source'),
    hold_server_id = NULL, hold_state = NULL, hold_command_id = NULL, hold_container_id = NULL, hold_generation = NULL,
    hold_transfer_id = NULL
WHERE id = $1;

-- name: FreeAllocations :many
-- Free rows (no desired holder, no hold) for auto-allocation (D5, D8),
-- lowest first; IPv6 rows only when allowed (D40).
SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked
FROM infra.allocations
WHERE node_id = sqlc.arg(node_id) AND server_id IS NULL AND hold_state IS NULL AND kind = 'port'
  AND (sqlc.narg(ip)::text IS NULL OR ip = sqlc.narg(ip)::text)
  AND (sqlc.arg(ipv6_allowed)::boolean OR NOT ipv6)
  AND port BETWEEN sqlc.arg(port_start)::integer AND sqlc.arg(port_end)::integer
ORDER BY ip::inet, port
LIMIT sqlc.arg(max);

-- name: DedicatedAddresses :many
-- D5, D46: addresses of the node none of whose allocations has a desired
-- holder or a hold, lowest first.
SELECT ip FROM infra.allocations
WHERE node_id = sqlc.arg(node_id) AND (sqlc.arg(ipv6_allowed)::boolean OR NOT ipv6) AND kind = 'port'
GROUP BY ip
HAVING bool_and(server_id IS NULL AND hold_state IS NULL)
ORDER BY ip::inet;

-- name: UsedPorts :many
-- The ports in [port_start, port_end] that a new allocation on ip cannot
-- use: taken on ip itself, or on the other kind (wildcard or concrete) of
-- the same family (D4).
SELECT DISTINCT port FROM infra.allocations
WHERE node_id = sqlc.arg(node_id) AND port BETWEEN sqlc.arg(port_start)::integer AND sqlc.arg(port_end)::integer AND kind = 'port'
  AND (ip = sqlc.arg(ip) OR (ipv6 = sqlc.arg(ipv6) AND (ip IN ('0.0.0.0', '::')) <> sqlc.arg(wildcard)::boolean))
ORDER BY port;

-- name: InsertAllocation :exec
INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ($1, $2, $3, $4, $5);

-- name: DeleteOrphanMacvlan :execrows
-- SPEC-0013 D31(1), D32(3): a released macvlan address is deleted once
-- neither a desired holder nor a hold remains.
DELETE FROM infra.allocations
WHERE id = $1 AND kind = 'macvlan' AND server_id IS NULL AND hold_state IS NULL;

-- name: InsertMacvlanAllocation :exec
-- SPEC-0013 D3, D31(1): a pool address; unique per node (allocations_macvlan_address).
INSERT INTO infra.allocations (id, node_id, ip, port, kind, created_at) VALUES ($1, $2, $3, $4, 'macvlan', $5);

-- name: MacvlanAddresses :many
-- SPEC-0013 D32(3): every macvlan address of a node (assigned, held or a
-- transfer's pending target address).
SELECT ip FROM infra.allocations WHERE node_id = $1 AND kind = 'macvlan' ORDER BY ip::inet;

-- name: PortAddresses :many
-- SPEC-0013 D32(3): the distinct addresses of the node's port allocations.
SELECT DISTINCT ip FROM infra.allocations WHERE node_id = $1 AND kind = 'port' AND NOT ipv6 ORDER BY ip;

-- TASK-0571
-- name: NodePublicURLs :many
SELECT DISTINCT public_url FROM infra.nodes WHERE decommissioned_at IS NULL ORDER BY public_url;

-- name: AllAllocationAddresses :many
SELECT DISTINCT ip FROM infra.allocations ORDER BY ip;

-- TASK-0537
-- name: AllocationIPConflict :one
-- Whether moving the node's port allocations from old_ip to new_ip meets
-- another allocation: the same address and port, the other kind (wildcard or
-- concrete) of the same family at a port (D4), or a macvlan address.
SELECT EXISTS (
    SELECT 1 FROM infra.allocations m
    JOIN infra.allocations o ON o.node_id = m.node_id AND o.ip <> m.ip AND o.kind = 'port' AND o.port = m.port
    WHERE m.node_id = sqlc.arg(node_id) AND m.ip = sqlc.arg(old_ip) AND m.kind = 'port'
      AND (o.ip = sqlc.arg(new_ip)
           OR (o.ipv6 = sqlc.arg(ipv6)::boolean AND (o.ip IN ('0.0.0.0', '::')) <> sqlc.arg(wildcard)::boolean))
) OR EXISTS (
    SELECT 1 FROM infra.allocations v
    WHERE v.node_id = sqlc.arg(node_id) AND v.ip = sqlc.arg(new_ip) AND v.kind = 'macvlan'
);

-- name: MoveAllocationsIP :execrows
-- The caller holds the node row (LockNode) and the rows on old_ip.
UPDATE infra.allocations SET ip = sqlc.arg(new_ip)
WHERE node_id = sqlc.arg(node_id) AND ip = sqlc.arg(old_ip)
  AND server_id IS NULL AND hold_state IS NULL AND kind = 'port';

-- TASK-0580
-- name: NodeAdvertisedIPs :one
SELECT advertised_ips FROM infra.nodes WHERE id = $1;

-- name: SetNodeAdvertisedIPs :exec
-- The caller holds the node row.
UPDATE infra.nodes SET advertised_ips = sqlc.arg(advertised_ips) WHERE id = sqlc.arg(id);

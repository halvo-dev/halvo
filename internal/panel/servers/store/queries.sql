-- name: CountServersOnNode :one
-- SPEC-0011 D2: a server with a transfer to the node in the conflict state
-- counts on it already (S-11).
SELECT count(*)::bigint FROM servers.servers s
WHERE s.node_id = $1
   OR EXISTS (SELECT 1 FROM servers.transfers t WHERE t.server_id = s.id AND t.target_node_id = $1
              AND t.state NOT IN ('done', 'failed', 'canceled', 'reverted', 'committed', 'source_cleaned'));

-- name: InsertServer :exec
INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib,
                             generation, provisioning, runtime_state, observed_generation, last_command_id, created_at,
                             egg_id, image_label, startup_label, container_port, install_state,
                             unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags,
                             description, external_id, swap_mib, pids, container_settings)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(node_id), sqlc.arg(owner_id), sqlc.arg(egg), sqlc.arg(memory_mib),
        sqlc.arg(cpu_percent), sqlc.arg(disk_mib), 1, 'pending', 'unknown', 0, sqlc.arg(last_command_id),
        sqlc.arg(created_at), sqlc.arg(egg_id), sqlc.arg(image_label), sqlc.arg(startup_label),
        sqlc.arg(container_port), sqlc.arg(install_state), sqlc.arg(unlimited_disk), sqlc.arg(unlimited_cpu),
        sqlc.arg(cpu_mode), sqlc.narg(dedicated_cores), sqlc.arg(jvm_mode), sqlc.narg(jvm_profile),
        sqlc.arg(jvm_extra_flags), sqlc.arg(description), sqlc.narg(external_id), sqlc.arg(swap_mib), sqlc.narg(pids),
        sqlc.arg(container_settings));

-- name: InsertCommand :exec
INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at)
VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7);

-- name: SetLastCommand :exec
UPDATE servers.servers SET last_command_id = $2 WHERE id = $1;

-- name: GetServer :one
SELECT s.id, s.name, s.node_id, s.owner_id, s.egg, s.memory_mib, s.cpu_percent, s.disk_mib, s.generation,
       s.provisioning, s.provisioning_error_code, s.runtime_state, s.observed_generation, s.created_at,
       c.id AS cmd_id, c.action AS cmd_action, c.status AS cmd_status, c.error_code AS cmd_error_code,
       c.created_at AS cmd_created_at, c.completed_at AS cmd_completed_at,
       s.egg_id, s.image_label, s.startup_label, s.container_port, s.install_state, s.install_error_code,
       s.install_command_id, s.install_exit_code, s.install_log_tail, s.install_log_truncated,
       s.install_started_at, s.install_finished_at,
       s.unlimited_disk, s.unlimited_cpu, s.cpu_mode, s.dedicated_cores, s.jvm_mode, s.jvm_profile, s.jvm_extra_flags,
       s.restart_required, s.restart_required_fields, s.restart_required_generation,
       s.last_exit_reason, s.last_exit_code, s.last_exit_at, s.effective_startup, s.applied_resources,
       s.quota_repair_pending, s.storage_migration,
       s.primary_allocation_id, s.allocation_limit, s.force_outgoing_ip, s.suspended_at, s.deletion_state,
       s.description, s.external_id, s.custom_image, s.deletion_error_code, s.deletion_attempts, s.deletion_retry_at,
       s.network_mode, s.swap_mib, s.pids, s.container_settings, s.startup_command, s.skip_install, s.network_name,
       s.config_generation
FROM servers.servers s
LEFT JOIN servers.commands c ON c.id = s.last_command_id
WHERE s.id = $1;

-- name: GetServersByIDs :many
-- TASK-0228 (PANEL-05): GetServer for one page of IDs (the member servers
-- of listServers) in one statement.
SELECT s.id, s.name, s.node_id, s.owner_id, s.egg, s.memory_mib, s.cpu_percent, s.disk_mib, s.generation,
       s.provisioning, s.provisioning_error_code, s.runtime_state, s.observed_generation, s.created_at,
       c.id AS cmd_id, c.action AS cmd_action, c.status AS cmd_status, c.error_code AS cmd_error_code,
       c.created_at AS cmd_created_at, c.completed_at AS cmd_completed_at,
       s.egg_id, s.image_label, s.startup_label, s.container_port, s.install_state, s.install_error_code,
       s.install_command_id, s.install_exit_code, s.install_log_tail, s.install_log_truncated,
       s.install_started_at, s.install_finished_at,
       s.unlimited_disk, s.unlimited_cpu, s.cpu_mode, s.dedicated_cores, s.jvm_mode, s.jvm_profile, s.jvm_extra_flags,
       s.restart_required, s.restart_required_fields, s.restart_required_generation,
       s.last_exit_reason, s.last_exit_code, s.last_exit_at, s.effective_startup, s.applied_resources,
       s.quota_repair_pending, s.storage_migration,
       s.primary_allocation_id, s.allocation_limit, s.force_outgoing_ip, s.suspended_at, s.deletion_state,
       s.description, s.external_id, s.custom_image, s.deletion_error_code, s.deletion_attempts, s.deletion_retry_at,
       s.network_mode, s.swap_mib, s.pids, s.container_settings, s.startup_command, s.skip_install, s.network_name,
       s.config_generation
FROM servers.servers s
LEFT JOIN servers.commands c ON c.id = s.last_command_id
WHERE s.id = ANY (sqlc.arg(ids)::text[])
ORDER BY s.id;

-- name: EveryServerID :many
-- TASK-0530: one page of the servers of all users; the caller checks the
-- access to each one.
SELECT id FROM servers.servers
WHERE id > sqlc.arg(after)::text AND deletion_state IS NULL
ORDER BY id LIMIT sqlc.arg(max)::bigint;

-- name: ListServersByOwner :many
SELECT s.id, s.name, s.node_id, s.owner_id, s.egg, s.memory_mib, s.cpu_percent, s.disk_mib, s.generation,
       s.provisioning, s.provisioning_error_code, s.runtime_state, s.observed_generation, s.created_at,
       c.id AS cmd_id, c.action AS cmd_action, c.status AS cmd_status, c.error_code AS cmd_error_code,
       c.created_at AS cmd_created_at, c.completed_at AS cmd_completed_at,
       s.egg_id, s.image_label, s.startup_label, s.container_port, s.install_state, s.install_error_code,
       s.install_command_id, s.install_exit_code, s.install_log_tail, s.install_log_truncated,
       s.install_started_at, s.install_finished_at,
       s.unlimited_disk, s.unlimited_cpu, s.cpu_mode, s.dedicated_cores, s.jvm_mode, s.jvm_profile, s.jvm_extra_flags,
       s.restart_required, s.restart_required_fields, s.restart_required_generation,
       s.last_exit_reason, s.last_exit_code, s.last_exit_at, s.effective_startup, s.applied_resources,
       s.quota_repair_pending, s.storage_migration,
       s.primary_allocation_id, s.allocation_limit, s.force_outgoing_ip, s.suspended_at, s.deletion_state,
       s.description, s.external_id, s.custom_image, s.deletion_error_code, s.deletion_attempts, s.deletion_retry_at,
       s.network_mode, s.swap_mib, s.pids, s.container_settings, s.startup_command, s.skip_install, s.network_name,
       s.config_generation
FROM servers.servers s
LEFT JOIN servers.commands c ON c.id = s.last_command_id
WHERE s.owner_id = sqlc.arg(owner_id) AND s.id > sqlc.arg(after)
ORDER BY s.id
LIMIT sqlc.arg(max);

-- name: ServerIDsOnNode :many
SELECT id FROM servers.servers WHERE node_id = $1 ORDER BY id;

-- name: ServerNode :one
SELECT node_id FROM servers.servers WHERE id = $1;

-- name: SetRuntimeState :execrows
-- Bound to the node: a server of another node is never changed (S-04). It
-- leaves a waiting start alone: the report of one can overtake the buffered
-- state changes before it, and the node reports its end (TASK-0653).
UPDATE servers.servers
SET runtime_state = sqlc.arg(runtime_state),
    observed_generation = sqlc.arg(observed_generation)
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: ClearPendingStart :exec
-- TASK-0653: a stop or a kill canceled it. Bound to the node (S-04).
UPDATE servers.servers SET pending_start = NULL, pending_start_at = NULL
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id) AND pending_start IS NOT NULL;

-- name: ClearNodePendingStarts :exec
-- TASK-0653: the node does not report them any more.
UPDATE servers.servers SET pending_start = NULL, pending_start_at = NULL
WHERE node_id = sqlc.arg(node_id) AND pending_start IS NOT NULL;

-- name: SetUnknownExcept :execrows
UPDATE servers.servers
SET runtime_state = 'unknown', pending_start = NULL, pending_start_at = NULL
WHERE node_id = sqlc.arg(node_id) AND NOT (id = ANY (sqlc.arg(keep)::text[]));

-- name: SetProvisioning :exec
UPDATE servers.servers
SET provisioning = sqlc.arg(provisioning), provisioning_error_code = sqlc.narg(error_code)
WHERE id = sqlc.arg(id);

-- name: GetCommand :one
SELECT id, server_id, node_id, action, generation, status, error_code, expires_at, execution_deadline,
       open_hello_session, created_at, accepted_at, completed_at
FROM servers.commands WHERE id = $1;

-- name: LockCommand :one
-- Locks the command only if it belongs to the node: another node's command
-- is never row-locked, so transactions of different nodes cannot wait for
-- each other (S-04, lock order in internal/panel/doc.go).
SELECT id, server_id, node_id, action, generation, status, error_code, expires_at, execution_deadline,
       open_hello_session, created_at, accepted_at, completed_at
FROM servers.commands WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id) FOR UPDATE;

-- name: MarkCommandSent :execrows
UPDATE servers.commands SET status = 'sent', sent_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status IN ('pending', 'sent');

-- name: MarkCommandAccepted :exec
UPDATE servers.commands
SET status = 'accepted',
    error_code = NULL,
    completed_at = NULL,
    execution_deadline = COALESCE(sqlc.narg(execution_deadline), execution_deadline),
    accepted_at = COALESCE(accepted_at, sqlc.arg(now)),
    open_hello_session = COALESCE(sqlc.narg(open_hello_session), open_hello_session)
WHERE id = sqlc.arg(id);

-- name: CompleteCommand :exec
UPDATE servers.commands
SET status = sqlc.arg(status), error_code = sqlc.narg(error_code), completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id);

-- name: ExpirableCommands :many
-- Commands not accepted before expires_at (delivery window over).
SELECT id FROM servers.commands
WHERE status IN ('pending', 'sent') AND expires_at <= sqlc.arg(now) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: LostCandidates :many
-- Accepted commands without a result 60 s after their execution deadline,
-- one keyset page after the given ID (the sweep pages past candidates it
-- keeps, so protected ones cannot starve later ones).
SELECT id, node_id, open_hello_session FROM servers.commands
WHERE status = 'accepted' AND execution_deadline IS NOT NULL AND execution_deadline <= sqlc.arg(cutoff)
  AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: InsertIdempotencyKey :execrows
INSERT INTO servers.idempotency_keys (caller_id, key, request_sha256, created_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (caller_id, key) DO NOTHING;

-- name: GetIdempotencyKey :one
SELECT request_sha256, status, response FROM servers.idempotency_keys WHERE caller_id = $1 AND key = $2;

-- name: PruneIdempotencyKeys :execrows
-- The deletion of an account deletes the keys of its user, in another order.
-- The cleanup waits for no key: a locked one is being deleted already, or
-- stays for the next run.
DELETE FROM servers.idempotency_keys WHERE (caller_id, key) IN (
    SELECT o.caller_id, o.key FROM servers.idempotency_keys o WHERE o.created_at < sqlc.arg(before) FOR UPDATE SKIP LOCKED);

-- name: SetIdempotencyResponse :exec
UPDATE servers.idempotency_keys SET status = $3, response = $4 WHERE caller_id = $1 AND key = $2;

-- name: LockServer :one
-- Power and reinstall lock the server row before their checks (§ Behavior
-- 6.6): a start and a reinstall racing each other are serialized.
SELECT id FROM servers.servers WHERE id = $1 FOR UPDATE;

-- name: InsertServerVariable :exec
INSERT INTO servers.server_variables (server_id, egg_id, env_name, value) VALUES ($1, $2, $3, $4);

-- name: ServerVariables :many
SELECT env_name, value FROM servers.server_variables WHERE server_id = $1;

-- name: ServersVariables :many
-- ServerVariables of several servers (TASK-0530).
SELECT server_id, env_name, value FROM servers.server_variables
WHERE server_id = ANY (sqlc.arg(ids)::text[]) ORDER BY server_id, env_name;

-- name: ServersOfEggForUpdate :many
-- An egg update locks every server of the egg (after the egg row) and
-- applies D17 in the same transaction.
SELECT id, node_id, image_label, startup_label FROM servers.servers WHERE egg_id = $1 ORDER BY id FOR UPDATE;

-- name: VariablesOfEgg :many
SELECT server_id, env_name, value FROM servers.server_variables WHERE egg_id = $1 ORDER BY server_id, env_name;

-- name: CountServersOfEgg :one
SELECT count(*)::bigint FROM servers.servers WHERE egg_id = $1;

-- name: CountServersByEggs :many
SELECT egg_id::text AS egg_id, count(*)::bigint AS n FROM servers.servers
WHERE egg_id = ANY (sqlc.arg(egg_ids)::text[]) GROUP BY egg_id;

-- name: BumpGenerations :exec
UPDATE servers.servers SET generation = generation + 1, config_generation = config_generation + 1
WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: SetServerLabels :exec
UPDATE servers.servers SET image_label = sqlc.arg(image_label), startup_label = sqlc.arg(startup_label),
    generation = generation + 1, config_generation = config_generation + 1
WHERE id = sqlc.arg(id);

-- name: SetInstallAttempt :exec
-- A new current install attempt (D43): the previous attempt's state, tail
-- and times are cleared; its own command row keeps its history.
UPDATE servers.servers
SET install_command_id = sqlc.arg(install_command_id), install_state = 'pending', install_error_code = NULL,
    install_exit_code = NULL, install_log_tail = NULL, install_log_truncated = false,
    install_started_at = NULL, install_finished_at = NULL
WHERE id = sqlc.arg(id);

-- name: SetInstallRunning :execrows
-- Only for the current attempt.
-- A lost attempt that is accepted again is running again (its command was
-- not final; callers never pass a final command).
UPDATE servers.servers
SET install_state = 'running', install_error_code = NULL, install_started_at = COALESCE(install_started_at, sqlc.arg(now))
WHERE id = sqlc.arg(id) AND install_command_id = sqlc.arg(command_id);

-- name: SetInstallOutcome :execrows
-- Only for the current attempt; a result of another attempt never changes
-- install_state (D43).
UPDATE servers.servers
SET install_state = sqlc.arg(install_state), install_error_code = sqlc.narg(install_error_code),
    install_exit_code = sqlc.narg(install_exit_code), install_log_tail = sqlc.narg(install_log_tail),
    install_log_truncated = sqlc.arg(install_log_truncated),
    install_started_at = COALESCE(install_started_at, sqlc.arg(finished_at)),
    install_finished_at = sqlc.arg(finished_at)
WHERE id = sqlc.arg(id) AND install_command_id = sqlc.arg(command_id);

-- name: SetCommandInstallOutcome :exec
UPDATE servers.commands
SET install_exit_code = sqlc.narg(install_exit_code), install_log_tail = sqlc.narg(install_log_tail),
    install_log_truncated = sqlc.arg(install_log_truncated)
WHERE id = sqlc.arg(id);

-- name: CommandInstallOutcome :one
SELECT install_exit_code, install_log_tail, install_log_truncated FROM servers.commands WHERE id = $1;

-- name: LockServerForShare :one
-- Credential issuance holds the server row FOR SHARE (SPEC-0003 D28): a
-- grant_generation bump (FOR UPDATE) waits for it and vice versa.
-- suspended_at and deletion_state feed the grant model (SPEC-0005 D15).
SELECT id, node_id, owner_id, provisioning, grant_generation, suspended_at, deletion_state FROM servers.servers WHERE id = $1 FOR SHARE;

-- name: BumpGrantGeneration :one
-- authz.RevokeServer: the server row is locked FOR UPDATE by this UPDATE.
UPDATE servers.servers SET grant_generation = grant_generation + 1 WHERE id = $1
RETURNING node_id, grant_generation;

-- name: ServerGrant :one
-- The state a renewal or snapshot reads (no lock; one snapshot per call).
SELECT id, node_id, owner_id, grant_generation FROM servers.servers WHERE id = $1;

-- name: ServerGrants :many
SELECT id, node_id, owner_id, grant_generation, suspended_at, deletion_state FROM servers.servers WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: NodeServerGenerations :many
-- One keyset page of the grant_generation of every server of a node.
SELECT id, grant_generation FROM servers.servers
WHERE node_id = sqlc.arg(node_id) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: NodeServerOwners :many
SELECT DISTINCT owner_id FROM servers.servers WHERE node_id = $1 ORDER BY owner_id;

-- SPEC-0004 resources (TASK-0033).

-- name: NodeClaims :many
-- Every server of a node with its desired values, the reported applied
-- resources and its open resource update, for admission (D54). The caller
-- holds the node row. SPEC-0011 D2, D36, D49: a server in the transfer
-- conflict state counts on its source and its target node until committed
-- or final, so neither a commit nor a revert can overcommit a node.
SELECT s.id, s.memory_mib, s.cpu_percent, s.disk_mib, s.unlimited_disk, s.unlimited_cpu, s.cpu_mode,
       s.applied_resources,
       u.command_id AS upd_command_id, u.memory_mib AS upd_memory_mib, u.cpu_percent AS upd_cpu_percent,
       u.disk_mib AS upd_disk_mib, u.unlimited_disk AS upd_unlimited_disk, u.unlimited_cpu AS upd_unlimited_cpu,
       u.cpu_mode AS upd_cpu_mode
FROM servers.servers s
LEFT JOIN servers.resource_updates u ON u.server_id = s.id AND u.state IN ('pending', 'uncertain')
WHERE s.node_id = $1
   OR EXISTS (SELECT 1 FROM servers.transfers t WHERE t.server_id = s.id AND (t.source_node_id = $1 OR t.target_node_id = $1)
              AND t.state NOT IN ('done', 'failed', 'canceled', 'reverted', 'committed', 'source_cleaned'))
ORDER BY s.id;

-- name: LockNodeCores :many
-- The dedicated core rows of a node, locked after the node and server rows
-- (D49).
SELECT core_index, server_id, desired, running, pending_command_id, contention_acknowledged
FROM servers.dedicated_cores WHERE node_id = $1 ORDER BY core_index FOR UPDATE;

-- name: LockServerCores :many
-- The dedicated core rows of servers on every node, locked after the server rows
-- in the order of internal/panel/doc.go.
SELECT node_id, core_index, server_id, desired, running, pending_command_id, contention_acknowledged
FROM servers.dedicated_cores WHERE server_id = ANY (sqlc.arg(server_ids)::text[]) ORDER BY node_id, core_index FOR UPDATE;

-- name: NodeCores :many
SELECT core_index, server_id, desired, running, pending_command_id, contention_acknowledged
FROM servers.dedicated_cores WHERE node_id = $1 ORDER BY core_index;

-- name: ServerCores :many
-- SPEC-0011 D2, D36: a transfer's reservations (transfer_role set) are no
-- cores of the server.
SELECT core_index, desired, running, pending_command_id FROM servers.dedicated_cores
WHERE server_id = $1 AND transfer_role IS NULL ORDER BY core_index;

-- name: ServersCores :many
-- ServerCores of several servers (TASK-0228, PANEL-05).
SELECT server_id, core_index, desired, running, pending_command_id FROM servers.dedicated_cores
WHERE server_id = ANY (sqlc.arg(ids)::text[]) AND transfer_role IS NULL ORDER BY server_id, core_index;

-- name: InsertCore :exec
INSERT INTO servers.dedicated_cores (node_id, core_index, server_id, desired, running, pending_command_id)
VALUES (sqlc.arg(node_id), sqlc.arg(core_index), sqlc.arg(server_id), true, false, sqlc.narg(pending_command_id));

-- name: InsertRunningCore :execrows
-- A core that only a container uses; none if the core is taken.
INSERT INTO servers.dedicated_cores (node_id, core_index, server_id, desired, running)
VALUES (sqlc.arg(node_id), sqlc.arg(core_index), sqlc.arg(server_id), false, true)
ON CONFLICT (node_id, core_index) DO NOTHING;

-- name: SetCoreFlags :exec
UPDATE servers.dedicated_cores
SET desired = sqlc.arg(desired), running = sqlc.arg(running), pending_command_id = sqlc.narg(pending_command_id)
WHERE node_id = sqlc.arg(node_id) AND core_index = sqlc.arg(core_index);

-- name: DeleteCore :exec
DELETE FROM servers.dedicated_cores WHERE node_id = $1 AND core_index = $2;

-- name: AcknowledgeCores :exec
-- D51: the confirmation is stored on every dedicated allocation of the node.
UPDATE servers.dedicated_cores
SET contention_acknowledged = true, acknowledged_at = sqlc.arg(now), acknowledged_by = sqlc.arg(actor)
WHERE node_id = sqlc.arg(node_id) AND NOT contention_acknowledged;

-- name: ClearAcknowledgement :exec
UPDATE servers.dedicated_cores
SET contention_acknowledged = false, acknowledged_at = NULL, acknowledged_by = NULL
WHERE server_id = $1;

-- name: InsertResourceUpdate :exec
INSERT INTO servers.resource_updates (command_id, server_id, node_id, state, base_generation, new_generation,
    memory_mib, cpu_percent, disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode,
    jvm_profile, jvm_extra_flags, requested_at, swap_mib, pids, container_settings)
VALUES (sqlc.arg(command_id), sqlc.arg(server_id), sqlc.arg(node_id), 'pending', sqlc.arg(base_generation)::bigint,
    sqlc.arg(base_generation)::bigint + 1, sqlc.arg(memory_mib), sqlc.arg(cpu_percent), sqlc.arg(disk_mib),
    sqlc.arg(unlimited_disk), sqlc.arg(unlimited_cpu), sqlc.arg(cpu_mode), sqlc.narg(dedicated_cores),
    sqlc.arg(jvm_mode), sqlc.narg(jvm_profile), sqlc.arg(jvm_extra_flags), sqlc.arg(requested_at),
    sqlc.narg(swap_mib), sqlc.narg(pids), sqlc.narg(container_settings));

-- name: GetResourceUpdate :one
SELECT command_id, server_id, node_id, state, outdated, base_generation, new_generation, memory_mib, cpu_percent,
       disk_mib, unlimited_disk, unlimited_cpu, cpu_mode, dedicated_cores, jvm_mode, jvm_profile, jvm_extra_flags,
       error_code, requested_at, finished_at, swap_mib, pids, container_settings, spec_sync
FROM servers.resource_updates WHERE command_id = $1;

-- name: LatestResourceUpdates :many
-- The latest update of each server, also a spec sync.
SELECT DISTINCT ON (server_id) command_id, server_id, state, outdated, error_code, requested_at, finished_at, spec_sync
FROM servers.resource_updates WHERE server_id = ANY (sqlc.arg(ids)::text[])
ORDER BY server_id, requested_at DESC, command_id DESC;

-- name: SetResourceUpdateState :exec
UPDATE servers.resource_updates
SET state = sqlc.arg(state), error_code = sqlc.narg(error_code), outdated = sqlc.arg(outdated),
    finished_at = sqlc.narg(finished_at)
WHERE command_id = sqlc.arg(command_id);

-- name: UncertainUpdatesOfNode :many
SELECT command_id FROM servers.resource_updates WHERE node_id = $1 AND state = 'uncertain' ORDER BY command_id;

-- name: ApplyResources :exec
-- An applied resource update (§ Behavior 17): the new values become the
-- desired resources with the new generation. A spec sync applies the values the
-- server has, so it is no change of its configuration.
UPDATE servers.servers
SET memory_mib = sqlc.arg(memory_mib), cpu_percent = sqlc.arg(cpu_percent), disk_mib = sqlc.arg(disk_mib),
    unlimited_disk = sqlc.arg(unlimited_disk), unlimited_cpu = sqlc.arg(unlimited_cpu), cpu_mode = sqlc.arg(cpu_mode),
    dedicated_cores = sqlc.narg(dedicated_cores), jvm_mode = sqlc.arg(jvm_mode), jvm_profile = sqlc.narg(jvm_profile),
    jvm_extra_flags = sqlc.arg(jvm_extra_flags), generation = sqlc.arg(generation),
    config_generation = config_generation + CASE WHEN sqlc.arg(spec_sync)::boolean THEN 0 ELSE 1 END,
    restart_required = sqlc.arg(restart_required), restart_required_fields = sqlc.arg(restart_required_fields),
    restart_required_generation = sqlc.narg(restart_required_generation),
    swap_mib = sqlc.arg(swap_mib), pids = sqlc.narg(pids), container_settings = sqlc.arg(container_settings)
WHERE id = sqlc.arg(id);

-- name: ClearRestartRequired :exec
UPDATE servers.servers
SET restart_required = false, restart_required_fields = '{}', restart_required_generation = NULL
WHERE id = sqlc.arg(id) AND restart_required AND restart_required_generation <= sqlc.arg(generation);

-- name: SetApplied :execrows
-- Bound to the node (S-04).
UPDATE servers.servers
SET applied_resources = sqlc.arg(applied_resources), quota_repair_pending = COALESCE(sqlc.narg(quota_repair_pending), quota_repair_pending)
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: SetStorageMigration :execrows
UPDATE servers.servers SET storage_migration = sqlc.narg(storage_migration)
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: ClearNodeMigrations :exec
-- Servers of the node whose migration is no longer reported.
UPDATE servers.servers SET storage_migration = NULL
WHERE node_id = sqlc.arg(node_id) AND storage_migration IS NOT NULL AND NOT (id = ANY (sqlc.arg(keep)::text[]));

-- name: SetQuotaRepairPending :exec
-- The flag of the listed servers of a node: set for pending_ids, else
-- cleared. Only a server whose flag changes is written.
UPDATE servers.servers s SET quota_repair_pending = (s.id = ANY (sqlc.arg(pending_ids)::text[]))
WHERE s.id = ANY (sqlc.arg(ids)::text[]) AND s.node_id = sqlc.arg(node_id)
  AND s.quota_repair_pending <> (s.id = ANY (sqlc.arg(pending_ids)::text[]));

-- name: SetLastExit :exec
UPDATE servers.servers
SET last_exit_reason = sqlc.arg(reason), last_exit_code = sqlc.narg(code), last_exit_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: SetEffectiveStartup :exec
UPDATE servers.servers SET effective_startup = sqlc.arg(effective_startup) WHERE id = sqlc.arg(id);

-- name: GetApplied :one
SELECT applied_resources FROM servers.servers WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id);

-- name: UpsertSamples :many
-- The samples of one report (samples[n] is the one of ids[n]) for the
-- servers that belong to the node; returns the stored ones. The latest
-- sample wins (only a newer sampled_at replaces it).
INSERT INTO servers.resource_samples (server_id, sampled_at, sample)
SELECT s.id, sqlc.arg(sampled_at), u.sample
FROM (SELECT unnest(sqlc.arg(ids)::text[]) AS id, unnest(sqlc.arg(samples)::jsonb[]) AS sample) u
JOIN servers.servers s ON s.id = u.id
WHERE s.node_id = sqlc.arg(node_id)
ORDER BY s.id
ON CONFLICT (server_id) DO UPDATE SET sampled_at = EXCLUDED.sampled_at, sample = EXCLUDED.sample
WHERE servers.resource_samples.sampled_at < EXCLUDED.sampled_at
RETURNING server_id;

-- name: Samples :many
SELECT server_id, sample FROM servers.resource_samples WHERE server_id = ANY (sqlc.arg(ids)::text[]);

-- name: ReportSampleBaselines :many
SELECT rs.server_id, rs.sample FROM servers.resource_samples rs
JOIN servers.servers s ON s.id = rs.server_id
WHERE s.node_id = sqlc.arg(node_id) AND s.id = ANY (sqlc.arg(ids)::text[]);

-- name: UpsertResourceHistory :exec
-- One minute of several servers: element n of every array belongs to ids[n].
-- A negative disk_bytes is an unknown one (NULL).
INSERT INTO servers.resource_history (server_id, minute, cpu_percent, memory_bytes, disk_bytes, rx_bytes_per_s, tx_bytes_per_s)
SELECT u.id, sqlc.arg(minute), u.cpu, u.memory, CASE WHEN u.disk >= 0 THEN u.disk END, u.rx, u.tx
FROM (SELECT unnest(sqlc.arg(ids)::text[]) AS id, unnest(sqlc.arg(cpu_percent)::double precision[]) AS cpu,
             unnest(sqlc.arg(memory_bytes)::bigint[]) AS memory, unnest(sqlc.arg(disk_bytes)::bigint[]) AS disk,
             unnest(sqlc.arg(rx_bytes_per_s)::double precision[]) AS rx, unnest(sqlc.arg(tx_bytes_per_s)::double precision[]) AS tx) u
ORDER BY u.id
ON CONFLICT (server_id, minute) DO UPDATE
SET cpu_percent = greatest(resource_history.cpu_percent, EXCLUDED.cpu_percent),
    memory_bytes = EXCLUDED.memory_bytes,
    disk_bytes = coalesce(EXCLUDED.disk_bytes, resource_history.disk_bytes),
    rx_bytes_per_s = greatest(resource_history.rx_bytes_per_s, EXCLUDED.rx_bytes_per_s),
    tx_bytes_per_s = greatest(resource_history.tx_bytes_per_s, EXCLUDED.tx_bytes_per_s);

-- name: ResourceHistory :many
SELECT minute, cpu_percent, memory_bytes, disk_bytes, rx_bytes_per_s, tx_bytes_per_s
FROM servers.resource_history
WHERE server_id = sqlc.arg(server_id) AND minute >= sqlc.arg(from_minute) AND minute < sqlc.arg(to_minute)
ORDER BY minute LIMIT 1440;

-- name: PruneResourceHistory :execrows
WITH batch AS (
    SELECT h.server_id, h.minute FROM servers.resource_history h
    WHERE h.minute < sqlc.arg(cutoff)
    ORDER BY h.minute, h.server_id LIMIT 10000
    FOR UPDATE SKIP LOCKED
)
DELETE FROM servers.resource_history h USING batch b
WHERE h.server_id = b.server_id AND h.minute = b.minute;

-- name: ServerNodeIDs :many
SELECT id FROM servers.servers WHERE node_id = sqlc.arg(node_id) AND id = ANY (sqlc.arg(ids)::text[]);

-- name: OpenUpdatesOfEgg :one
-- Servers of an egg with a pending or uncertain resource update (review M2:
-- a generation bump would make the update's success outdated). A spec sync
-- does not count: nobody sees it, and an outdated one is requested again.
SELECT count(*)::bigint FROM servers.resource_updates u JOIN servers.servers s ON s.id = u.server_id
WHERE s.egg_id = $1 AND u.state IN ('pending', 'uncertain') AND NOT u.spec_sync;

-- SPEC-0005 allocations (TASK-0043). The primary is set last at create and
-- moved before a release (D45); every change the daemon must see bumps the
-- generation (D7).

-- name: SetPrimaryAllocation :exec
UPDATE servers.servers SET primary_allocation_id = sqlc.narg(primary_allocation_id) WHERE id = sqlc.arg(id);

-- name: SetServerNetwork :exec
UPDATE servers.servers
SET allocation_limit = sqlc.narg(allocation_limit), force_outgoing_ip = sqlc.arg(force_outgoing_ip)
WHERE id = sqlc.arg(id);

-- name: BumpGeneration :one
-- A change made on the server that its node must see. generation makes the node
-- load the spec again, config_generation refuses the forms that were opened
-- before the change.
UPDATE servers.servers SET generation = generation + 1, config_generation = config_generation + 1
WHERE id = $1 RETURNING generation, config_generation;

-- name: BumpNodeGeneration :one
-- The node must load the spec again, for a change that was made elsewhere or
-- that is counted already.
UPDATE servers.servers SET generation = generation + 1 WHERE id = $1 RETURNING generation;

-- name: BumpConfigGeneration :exec
-- A change made on the server that its node does not need, or not yet.
UPDATE servers.servers SET config_generation = config_generation + 1 WHERE id = $1;

-- name: ServerNames :many
SELECT id, name, primary_allocation_id FROM servers.servers WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: SetCommandPortSet :exec
UPDATE servers.commands SET port_set_sha256 = sqlc.arg(port_set_sha256) WHERE id = sqlc.arg(id);

-- name: CommandStates :many
-- The status and port-set hash of the given commands of a node (holds).
SELECT id, server_id, action, generation, status, port_set_sha256 FROM servers.commands
WHERE id = ANY (sqlc.arg(ids)::text[]) AND node_id = sqlc.arg(node_id);

-- name: ServersOfNode :many
SELECT id FROM servers.servers WHERE node_id = $1 ORDER BY id;

-- SPEC-0005 lifecycle (TASK-0048): details, settings, startup, suspension,
-- install state and deletion (D24–D33, D49, D62).

-- name: SetServerDetails :exec
-- D24: name, description, external ID and owner; none is daemon-relevant
-- (D7), so the generation stays.
UPDATE servers.servers
SET name = sqlc.arg(name), description = sqlc.arg(description), external_id = sqlc.narg(external_id),
    owner_id = sqlc.arg(owner_id)
WHERE id = sqlc.arg(id);

-- name: ExternalIDHolder :one
SELECT id FROM servers.servers WHERE external_id = $1;

-- name: SetServerStartup :exec
-- D26, D27: egg, image label or custom image and startup label; the caller
-- bumps the generation.
UPDATE servers.servers
SET egg_id = sqlc.arg(egg_id), image_label = sqlc.arg(image_label), custom_image = sqlc.narg(custom_image),
    startup_label = sqlc.arg(startup_label)
WHERE id = sqlc.arg(id);

-- name: DeleteServerVariables :exec
DELETE FROM servers.server_variables WHERE server_id = $1;

-- name: UpsertServerVariable :exec
INSERT INTO servers.server_variables (server_id, egg_id, env_name, value) VALUES ($1, $2, $3, $4)
ON CONFLICT (server_id, env_name) DO UPDATE SET value = EXCLUDED.value;

-- name: SetSuspended :one
-- D30: suspend (now) or unsuspend (NULL); both bump the generations, neither
-- touches install_state (D29). A waiting start stays stored and is not shown
-- meanwhile: after an unsuspension the node may have nothing new to report.
UPDATE servers.servers
SET suspended_at = sqlc.narg(suspended_at), generation = generation + 1, config_generation = config_generation + 1
WHERE id = sqlc.arg(id) RETURNING generation, config_generation;

-- name: OverrideInstallState :exec
-- D28: succeeded clears the error code, failed stores install_state_overridden.
UPDATE servers.servers SET install_state = sqlc.arg(install_state), install_error_code = sqlc.narg(install_error_code)
WHERE id = sqlc.arg(id);

-- name: SetDeletion :exec
-- D32, D62: the deletion state, its last error code, the failed attempts and
-- when the next automatic attempt is due. A tombstone (forced) is found no more,
-- so its external ID is free for a new server, although the row stays until the
-- node confirms.
UPDATE servers.servers
SET deletion_state = sqlc.narg(deletion_state), deletion_error_code = sqlc.narg(deletion_error_code),
    deletion_attempts = sqlc.arg(deletion_attempts), deletion_retry_at = sqlc.narg(deletion_retry_at),
    external_id = CASE WHEN sqlc.narg(deletion_state) = 'forced' THEN NULL ELSE external_id END,
    pending_start = NULL, pending_start_at = NULL
WHERE id = sqlc.arg(id);

-- name: OpenServerCommand :one
-- The newest open command of an action of a server (pending, sent or
-- accepted), if any.
SELECT id FROM servers.commands
WHERE server_id = sqlc.arg(server_id) AND action = sqlc.arg(action) AND status IN ('pending', 'sent', 'accepted')
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: DeletionCandidates :many
-- D49, D62: servers of one node in a deletion state without an open
-- DeleteServer command; after a failed attempt only once its backoff has
-- passed.
SELECT s.id, s.generation FROM servers.servers s
WHERE s.node_id = sqlc.arg(node_id) AND s.deletion_state IS NOT NULL AND NOT s.purge_after_cleanup
  AND (s.deletion_retry_at IS NULL OR s.deletion_retry_at <= sqlc.arg(now))
  AND NOT EXISTS (SELECT 1 FROM servers.commands c
                  WHERE c.server_id = s.id AND c.action = 'delete' AND c.status IN ('pending', 'sent', 'accepted'))
ORDER BY s.id LIMIT sqlc.arg(max);

-- name: DeletingNodes :many
-- The nodes with a server in a deletion state, one keyset page (the sweep
-- side of D49).
SELECT DISTINCT node_id FROM servers.servers
WHERE deletion_state IS NOT NULL AND node_id > sqlc.arg(after)
ORDER BY node_id LIMIT sqlc.arg(max);

-- name: LockNodeServers :many
-- Every server of a node, and each server on another node that the node's
-- records still reach: one with an open transfer cleanup of this node (the
-- cleanup command refers to it), one with an uncertain resource update of
-- this node (a Hello settles it) and one with a listed command or backup
-- operation of this node that is not final (lockOwnCommand, commandOpen;
-- backups lockReportedTx). In ID order; the mode is that of the updates that
-- follow.
SELECT s.id FROM servers.servers s
WHERE s.node_id = sqlc.arg(node_id)
   OR s.id IN (SELECT c.server_id FROM servers.transfer_cleanups c WHERE c.node_id = sqlc.arg(node_id) AND c.done_at IS NULL)
   OR s.id IN (SELECT u.server_id FROM servers.resource_updates u WHERE u.node_id = sqlc.arg(node_id) AND u.state = 'uncertain')
   OR s.id IN (SELECT m.server_id FROM servers.commands m
               WHERE m.node_id = sqlc.arg(node_id) AND m.id = ANY (sqlc.arg(command_ids)::text[])
                 AND (m.status IN ('pending', 'sent', 'accepted', 'expired')
                      OR (m.status = 'failed' AND m.error_code IN ('command_lost', 'console_write_uncertain'))))
   OR s.id IN (SELECT o.server_id FROM backups.operation_commands o
               WHERE o.node_id = sqlc.arg(node_id) AND o.id = ANY (sqlc.arg(command_ids)::text[])
                 AND o.state NOT IN ('succeeded', 'failed', 'fenced'))
ORDER BY s.id FOR NO KEY UPDATE OF s;

-- name: LockServerOfNode :one
-- The server row FOR UPDATE, only if it belongs to the node (S-04).
SELECT id FROM servers.servers WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id) FOR UPDATE;

-- name: ClearServerReferences :exec
-- D45: before a server row is deleted: no primary, no last command and no
-- install attempt reference its commands any more.
UPDATE servers.servers SET primary_allocation_id = NULL, last_command_id = NULL, install_command_id = NULL
WHERE id = $1;

-- name: DeleteServerResourceUpdates :exec
DELETE FROM servers.resource_updates WHERE server_id = $1;

-- name: DeleteServerCores :exec
DELETE FROM servers.dedicated_cores WHERE server_id = $1;

-- name: DeleteServerCommands :exec
DELETE FROM servers.commands WHERE server_id = $1;

-- name: DeleteServerRow :execrows
-- Variables, subusers and samples cascade (D32).
DELETE FROM servers.servers WHERE id = $1;

-- name: AdminListServers :many
-- D22: every server except tombstones, ordered by ID after the cursor; the
-- search matches the name (case-insensitive substring), an ID prefix, the
-- external ID and ip:port of an assigned allocation. owner_id (TASK-0221,
-- audit J-13) keeps only the servers of that owner. egg_id and state
-- (TASK-0321) narrow it further; the states may overlap (see the contract).
SELECT s.id, s.name, s.node_id, s.owner_id, s.external_id, s.runtime_state, s.suspended_at, s.deletion_state,
       s.primary_allocation_id, COALESCE(s.egg_id, '')::text AS egg_id, i.updated_at AS icon_updated_at
FROM servers.servers s
LEFT JOIN servers.server_icons i ON i.server_id = s.id
WHERE s.id > sqlc.arg(after)
  AND s.deletion_state IS DISTINCT FROM 'forced'
  AND (sqlc.narg(node_id)::text IS NULL OR s.node_id = sqlc.narg(node_id))
  AND (sqlc.narg(owner_id)::text IS NULL OR s.owner_id = sqlc.narg(owner_id))
  AND (sqlc.narg(egg_id)::text IS NULL OR s.egg_id = sqlc.narg(egg_id))
  AND (sqlc.narg(state)::text IS NULL
       OR (sqlc.narg(state) = 'running' AND s.runtime_state = 'running')
       OR (sqlc.narg(state) = 'transitioning' AND s.runtime_state IN ('starting', 'stopping'))
       OR (sqlc.narg(state) = 'offline' AND s.runtime_state = 'offline')
       OR (sqlc.narg(state) = 'unknown' AND s.runtime_state = 'unknown')
       OR (sqlc.narg(state) = 'installing' AND s.install_state IN ('pending', 'running'))
       OR (sqlc.narg(state) = 'suspended' AND s.suspended_at IS NOT NULL))
  -- SPEC-0010 D4, D27 (TASK-0092): only the nodes the caller holds
  -- admin.servers.read on (all_nodes for an unrestricted grant).
  AND (sqlc.arg(all_nodes)::boolean OR s.node_id = ANY(sqlc.arg(node_ids)::text[]))
  AND (sqlc.narg(query)::text IS NULL
       OR s.name ILIKE '%' || sqlc.narg(name_pattern)::text || '%' ESCAPE '\'
       OR s.id LIKE sqlc.narg(name_pattern)::text || '%' ESCAPE '\'
       OR s.external_id = sqlc.narg(query)
       OR EXISTS (SELECT 1 FROM infra.allocations a
                  WHERE a.server_id = s.id AND a.ip = sqlc.narg(ip)::text AND a.port = sqlc.narg(port)::integer))
ORDER BY s.id
LIMIT sqlc.arg(max);

-- name: NodeTombstones :many
-- D32: the force-deleted servers of a node that the daemon has not
-- confirmed yet (the admin node page).
SELECT id, name, deletion_error_code FROM servers.servers
WHERE node_id = $1 AND deletion_state = 'forced' ORDER BY id;

-- name: OpenStartCommands :one
-- D59, D66: executable start and restart commands of a server.
SELECT count(*)::bigint FROM servers.commands
WHERE server_id = $1 AND action IN ('start', 'restart') AND status IN ('pending', 'sent', 'accepted');

-- TASK-0533
-- name: SetStartOnCompletion :exec
UPDATE servers.servers SET start_on_completion = true WHERE id = $1;

-- name: ConsumeStartOnCompletion :one
UPDATE servers.servers s SET start_on_completion = false
WHERE s.id = sqlc.arg(server_id) AND s.start_on_completion
  AND (NOT sqlc.arg(create_succeeded)::boolean OR s.provisioning = 'failed'
       OR (s.install_state = 'skipped' AND s.from_backup_id IS NULL))
  AND (sqlc.narg(restore_id)::text IS NULL OR EXISTS (
    SELECT 1 FROM backups.restores r
    WHERE r.id = sqlc.narg(restore_id) AND r.id = s.restore_id
      AND r.server_id = s.id AND r.backup_id = s.from_backup_id))
RETURNING s.node_id, s.config_generation, s.last_command_id, s.provisioning;

-- name: CompletionStartCurrent :one
SELECT EXISTS (
    SELECT 1 FROM servers.servers
    WHERE id = sqlc.arg(server_id) AND node_id = sqlc.arg(node_id)
      AND config_generation = sqlc.arg(config_generation)
      AND last_command_id IS NOT DISTINCT FROM sqlc.narg(last_command_id)::text
);

-- TASK-0571
-- name: GetServerIcon :one
SELECT png, sha256, width, height, updated_at FROM servers.server_icons WHERE server_id = $1;

-- name: UpsertServerIcon :exec
INSERT INTO servers.server_icons (server_id, png, sha256, width, height, updated_at)
VALUES (sqlc.arg(server_id), sqlc.arg(png), sqlc.arg(sha256), sqlc.arg(width), sqlc.arg(height), sqlc.arg(updated_at))
ON CONFLICT (server_id) DO UPDATE
SET png = EXCLUDED.png, sha256 = EXCLUDED.sha256, width = EXCLUDED.width, height = EXCLUDED.height,
    updated_at = EXCLUDED.updated_at;

-- name: DeleteServerIcon :execrows
DELETE FROM servers.server_icons WHERE server_id = $1;

-- TASK-0534
-- name: BumpGenerationOfInheritedPids :exec
-- The daemon keeps the PID limit of the spec it has (512 from an older
-- panel) until a start asks for a newer generation. The rows are locked in ID
-- order like those of an egg update, which does not take the node lock. A
-- server with an open resource update is left out, because its success would
-- be outdated; it gets a new generation from that success, and after a
-- failure from the next restart.
WITH inheriting AS (
    SELECT l.id FROM servers.servers l
    WHERE l.node_id = sqlc.arg(node_id) AND l.pids IS NULL
    ORDER BY l.id FOR UPDATE
)
UPDATE servers.servers s SET generation = s.generation + 1
FROM inheriting i
WHERE s.id = i.id
  AND NOT EXISTS (SELECT 1 FROM servers.resource_updates u WHERE u.server_id = s.id AND u.state IN ('pending', 'uncertain'));

-- name: FilterVisibleServerIDs :many
-- One keyset page of the servers the user owns or is a subuser of (D22),
-- narrowed by ownership (owner, others, all) and a search, a
-- case-insensitive substring: the name of every such server, and only for
-- the user's own ones also the ID and the address of an assigned allocation
-- (ip:port, IPv6 also in brackets, or the alias), so that a search tells a
-- subuser nothing about a shared server's addresses.
SELECT s.id FROM servers.servers s
WHERE s.id > sqlc.arg(after)
  AND s.id IN (
    SELECT o.id FROM servers.servers o
    WHERE o.owner_id = sqlc.arg(user_id) AND sqlc.arg(ownership)::text <> 'others'
    UNION ALL
    SELECT m.server_id FROM authz.subusers m
    WHERE m.user_id = sqlc.arg(user_id) AND sqlc.arg(ownership)::text <> 'owner')
  AND (sqlc.arg(ownership)::text = 'all' OR (s.owner_id = sqlc.arg(user_id)) = (sqlc.arg(ownership)::text = 'owner'))
  AND (sqlc.narg(pattern)::text IS NULL
       OR s.name ILIKE '%' || sqlc.narg(pattern)::text || '%' ESCAPE '\'
       OR (s.owner_id = sqlc.arg(user_id)
           AND (s.id ILIKE '%' || sqlc.narg(pattern)::text || '%' ESCAPE '\'
                OR EXISTS (SELECT 1 FROM infra.allocations a
                           WHERE a.server_id = s.id
                             AND (a.ip || ':' || a.port ILIKE '%' || sqlc.narg(pattern)::text || '%' ESCAPE '\'
                                  OR '[' || a.ip || ']:' || a.port ILIKE '%' || sqlc.narg(pattern)::text || '%' ESCAPE '\'
                                  OR a.alias ILIKE '%' || sqlc.narg(pattern)::text || '%' ESCAPE '\')))))
ORDER BY s.id
LIMIT sqlc.arg(max);

-- TASK-0535

-- name: SetServerStartupSettings :exec
-- The server's own startup line (NULL: the egg's) and the install switch;
-- the caller bumps the generation.
UPDATE servers.servers SET startup_command = sqlc.narg(startup_command), skip_install = sqlc.arg(skip_install)
WHERE id = sqlc.arg(id);

-- name: StartupCommandsOfEgg :many
-- The servers of an egg with their own startup line, for an egg update that
-- holds the rows.
SELECT id, startup_command::text AS startup_command FROM servers.servers
WHERE egg_id = sqlc.arg(egg_id) AND startup_command IS NOT NULL ORDER BY id;

-- name: ServerSkipsInstall :one
SELECT skip_install FROM servers.servers WHERE id = $1;

-- name: SetServerLifecycle :exec
-- The lifecycle settings of SPEC-0017 D1 and D2. A crash value without its
-- own mark, or NULL, follows the node.
UPDATE servers.servers
SET crash_policy_enabled = sqlc.arg(crash_policy_enabled), crash_enabled_own = sqlc.arg(crash_enabled_own),
    crash_clean_exit_is_crash = sqlc.arg(crash_clean_exit_is_crash), crash_clean_exit_own = sqlc.arg(crash_clean_exit_own),
    crash_lock_seconds = sqlc.narg(crash_lock_seconds), crash_excerpt_lines = sqlc.narg(crash_excerpt_lines),
    oom_killer = sqlc.arg(oom_killer), timezone = sqlc.narg(timezone), autostart = sqlc.arg(autostart)
WHERE id = sqlc.arg(id);

-- name: RequestSpecSync :exec
-- The node has to get the current spec of the server.
UPDATE servers.servers SET spec_sync_pending = true WHERE id = $1;

-- name: LockServersOfNodeDefaults :exec
-- Every server that a change of the node's PID limit or of its crash defaults
-- can reach, at once and in ID order, before the first update (doc.go).
SELECT id FROM servers.servers
WHERE node_id = sqlc.arg(node_id)
  AND (sqlc.arg(pids)::boolean AND pids IS NULL
       OR sqlc.arg(crash)::boolean AND deletion_state IS NULL
          AND (crash_policy_enabled AND NOT crash_enabled_own OR crash_clean_exit_is_crash AND NOT crash_clean_exit_own
               OR crash_lock_seconds IS NULL OR crash_excerpt_lines IS NULL))
ORDER BY id FOR UPDATE;

-- name: RequestSpecSyncOfCrashDefaults :exec
-- The servers that follow a changed crash default of their node. The caller
-- holds their rows (LockServersOfNodeDefaults); the order here is the same.
WITH inheriting AS (
    SELECT l.id FROM servers.servers l
    WHERE l.node_id = sqlc.arg(node_id) AND l.deletion_state IS NULL
      AND (sqlc.arg(enabled)::boolean AND l.crash_policy_enabled AND NOT l.crash_enabled_own
           OR sqlc.arg(clean_exit)::boolean AND l.crash_clean_exit_is_crash AND NOT l.crash_clean_exit_own
           OR sqlc.arg(lock_seconds)::boolean AND l.crash_lock_seconds IS NULL
           OR sqlc.arg(excerpt_lines)::boolean AND l.crash_excerpt_lines IS NULL)
    ORDER BY l.id FOR UPDATE
)
UPDATE servers.servers s SET spec_sync_pending = true FROM inheriting i WHERE s.id = i.id;

-- name: SpecSyncNodes :many
SELECT DISTINCT node_id FROM servers.servers
WHERE spec_sync_pending AND node_id > sqlc.arg(after) ORDER BY node_id LIMIT sqlc.arg(max);

-- name: OpenSpecSyncsOfNode :one
SELECT count(*)::bigint FROM servers.resource_updates
WHERE node_id = $1 AND spec_sync AND state IN ('pending', 'uncertain');

-- name: DueSpecSyncs :many
-- The servers of a node whose spec sync can go on (with id: only that one),
-- those with a container first. One with an open update or start waits, because
-- the node works on an older generation then. So does one that is suspended,
-- installed, restored or moved, and one that the node did not report. After n
-- failures since the last success the pause is 5 minutes, doubled n - 1 times,
-- at most 6 hours. The transfer states are those outside transferstate.Settled.
SELECT s.id FROM servers.servers s
LEFT JOIN LATERAL (
    SELECT count(*) AS n, max(u.finished_at) AS last FROM servers.resource_updates u
    WHERE u.server_id = s.id AND u.spec_sync AND u.state = 'failed'
      AND NOT EXISTS (SELECT 1 FROM servers.resource_updates a WHERE a.server_id = s.id
                      AND a.spec_sync AND a.state = 'applied' AND a.new_generation > u.new_generation)
) f ON true
WHERE s.node_id = sqlc.arg(node_id) AND s.spec_sync_pending AND s.deletion_state IS NULL
  AND (sqlc.narg(id)::text IS NULL OR s.id = sqlc.narg(id)::text)
  AND s.provisioning = 'ready' AND s.runtime_state <> 'unknown' AND s.suspended_at IS NULL
  AND s.install_state NOT IN ('pending', 'running') AND coalesce(s.restore_state, '') NOT IN ('pending', 'running')
  AND (f.n = 0
       OR f.last + least(interval '5 minutes' * power(2, least(f.n, 10) - 1), interval '6 hours') <= sqlc.arg(now)::timestamptz)
  AND NOT EXISTS (SELECT 1 FROM servers.resource_updates u WHERE u.server_id = s.id AND u.state IN ('pending', 'uncertain'))
  AND NOT EXISTS (SELECT 1 FROM servers.commands c WHERE c.server_id = s.id
                  AND c.action IN ('start', 'restart') AND c.status IN ('pending', 'sent', 'accepted'))
  AND NOT EXISTS (SELECT 1 FROM servers.transfers t WHERE t.server_id = s.id
                  AND t.state NOT IN ('done', 'failed', 'canceled', 'reverted', 'committed', 'source_cleaned'))
ORDER BY s.runtime_state IN ('offline', 'stopping'), s.id LIMIT sqlc.arg(max);

-- name: TakeSpecSync :one
-- Raises the generation of a marked server, so that the node loads the current
-- spec. The new generation is above everything the node can hold: a
-- sync that expired here may have run there, and after a restore of the
-- panel's database the node is ahead. The update that follows takes the hint
-- away that a restart was already needed, so restart_pending keeps it. keep:
-- the request stays.
WITH next AS (
    SELECT greatest(l.generation, l.observed_generation,
                    (SELECT max(u.new_generation) FROM servers.resource_updates u WHERE u.server_id = l.id)) + 1 AS generation
    FROM servers.servers l WHERE l.id = sqlc.arg(id)
)
UPDATE servers.servers s
SET spec_sync_pending = sqlc.arg(keep)::boolean, generation = next.generation,
    restart_required = s.restart_required OR sqlc.arg(restart_pending)::boolean,
    restart_required_generation = CASE WHEN sqlc.arg(restart_pending)::boolean THEN next.generation ELSE s.restart_required_generation END
FROM next WHERE s.id = sqlc.arg(id) AND s.spec_sync_pending RETURNING s.generation;

-- name: DropOldSpecSyncs :exec
-- A sync that keeps failing leaves only its latest failures. The caller holds
-- the server, which comes after the commands in the lock order (doc.go): a late
-- result of a node that the server has left can hold one of these commands and
-- wait for the server. So this waits for no command. One that is locked stays
-- until the next change or sync drops it, and until then it can only make the
-- pause of DueSpecSyncs one step longer.
WITH old AS (
    SELECT u.command_id FROM servers.resource_updates u
    WHERE u.server_id = sqlc.arg(server_id) AND u.spec_sync AND u.state = 'failed'
    ORDER BY u.new_generation DESC OFFSET sqlc.arg(keep)::integer
), free AS (
    SELECT c.id FROM servers.commands c JOIN old o ON o.command_id = c.id FOR UPDATE OF c SKIP LOCKED
), dropped AS (
    DELETE FROM servers.resource_updates WHERE command_id IN (SELECT id FROM free) RETURNING command_id
)
DELETE FROM servers.commands WHERE id IN (SELECT command_id FROM dropped);

-- name: MarkSpecSync :exec
UPDATE servers.resource_updates SET spec_sync = true WHERE command_id = $1;

-- name: RetrySpecSync :execrows
-- A sync that did not reach the container is requested again.
UPDATE servers.servers s SET spec_sync_pending = true
FROM servers.resource_updates u
WHERE u.command_id = sqlc.arg(command_id) AND u.spec_sync AND s.id = u.server_id;

-- name: MoveServer :exec
-- The server goes to the other node of its transfer. That node has the spec of
-- an earlier moment, and the new generation makes the next start load it again
-- with the crash defaults of the node by now. An open resource update that
-- somebody asked for may still succeed on the node before and needs the
-- generation it started from, so a spec sync after it brings the spec. The
-- node and the allocations change, so forms of before are outdated in any case.
UPDATE servers.servers s
SET node_id = sqlc.arg(node_id), runtime_state = 'unknown', pending_start = NULL, pending_start_at = NULL,
    generation = s.generation + CASE WHEN u.open THEN 0 ELSE 1 END, config_generation = s.config_generation + 1,
    spec_sync_pending = s.spec_sync_pending OR u.open
FROM (SELECT EXISTS (SELECT 1 FROM servers.resource_updates r WHERE r.server_id = sqlc.arg(id)
                     AND r.state IN ('pending', 'uncertain') AND NOT r.spec_sync) AS open) u
WHERE s.id = sqlc.arg(id);

-- name: RequireRestart :exec
-- A change that waits for the open update of a running server.
UPDATE servers.servers SET restart_required = true, restart_required_generation = generation + 1 WHERE id = $1;

-- name: PendingResourceUpdates :many
-- The latest update of each server that somebody asked for (API:
-- pending_resource_update).
SELECT DISTINCT ON (server_id) command_id, server_id, state, outdated, error_code, requested_at, finished_at
FROM servers.resource_updates WHERE server_id = ANY (sqlc.arg(ids)::text[]) AND NOT spec_sync
ORDER BY server_id, requested_at DESC, command_id DESC;

-- name: OwnSpecSyncs :many
-- The servers whose generation was last raised by a spec sync: what the node
-- lacks is the panel's own doing. The node keeps reporting the base generation
-- after a success, because that is the spec it loaded.
SELECT u.server_id FROM servers.resource_updates u JOIN servers.servers s ON s.id = u.server_id
WHERE u.server_id = ANY (sqlc.arg(ids)::text[]) AND u.spec_sync
  AND (u.base_generation = s.generation OR u.new_generation = s.generation AND u.state = 'applied' AND NOT u.outdated);

-- name: FreeAllocationsInRanges :many
-- SPEC-0017 D8: the free allocations of a node, as infra.FreeAllocations
-- selects them, whose port is in one of the ranges, lowest (ip, port) first.
-- dedicated: only on an address without any holder or hold (SPEC-0005 D46).
-- The addresses are grouped once, as infra.DedicatedAddresses does. A lookup
-- per port reads the whole table for each of them right after the ports were
-- added, when there are no statistics yet.
SELECT a.id FROM infra.allocations a
WHERE a.node_id = sqlc.arg(node_id) AND a.server_id IS NULL AND a.hold_state IS NULL AND a.kind = 'port'
  AND (sqlc.arg(ipv6_allowed)::boolean OR NOT a.ipv6)
  AND EXISTS (SELECT 1 FROM generate_subscripts(sqlc.arg(port_starts)::integer[], 1) i
              WHERE a.port BETWEEN (sqlc.arg(port_starts)::integer[])[i] AND (sqlc.arg(port_ends)::integer[])[i])
  AND (NOT sqlc.arg(dedicated)::boolean
       OR a.ip IN (SELECT o.ip FROM infra.allocations o WHERE o.node_id = sqlc.arg(node_id) AND o.kind = 'port'
                   GROUP BY o.ip HAVING bool_and(o.server_id IS NULL AND o.hold_state IS NULL)))
ORDER BY a.ip::inet, a.port
LIMIT sqlc.arg(max);

-- name: NodeHasHostServer :one
-- Node.reduced_isolation (SPEC-0017 D3).
SELECT EXISTS (SELECT 1 FROM servers.servers WHERE node_id = $1 AND network_mode = 'host');

-- Resources (SPEC-0004, TASK-0033): node facts of a v1.3 Hello, node
-- settings (D42, D46, D50), the latest resource sample per node and server
-- (D15), dedicated core rows with desired and running flags on the
-- exclusive per-core key (D54, D74), the server resource model (D40, D41,
-- D23), resource updates (D41, D55) and the start and exit facts (D19, D24).
--
-- Expand/contract (01 §4): every new column is nullable or has a default and
-- the cpu_percent bound only widens (D53), so the SPEC-0003 code keeps
-- working on this schema (self-update rollback).

-- +goose Up
ALTER TABLE infra.nodes
    -- SystemInfo of the last v1.3 Hello; NULL before it.
    ADD COLUMN disk_quota_mode text CHECK (disk_quota_mode IS NULL OR disk_quota_mode IN ('project_quota', 'project_quota_without_userns', 'measured')),
    ADD COLUMN userland_proxy text CHECK (userland_proxy IS NULL OR userland_proxy IN ('enabled', 'disabled', 'unknown')),
    ADD COLUMN transparent_huge_pages text CHECK (transparent_huge_pages IS NULL OR transparent_huge_pages IN ('always', 'madvise', 'never', 'unknown')),
    ADD COLUMN cpu_burst_supported boolean,
    ADD COLUMN docker_data_root_separate boolean,
    ADD COLUMN servers_dir_separate boolean,
    ADD COLUMN legacy_volume_count integer CHECK (legacy_volume_count IS NULL OR legacy_volume_count >= 0),
    -- [{"id": ..., "status": ...}], at most 32, each id once (validated).
    ADD COLUMN checks jsonb CHECK (checks IS NULL OR jsonb_typeof(checks) = 'array'),
    -- [{"index": n, "logical_cpus": [...]}], at most 256, indexes 0..n-1.
    ADD COLUMN cpu_cores jsonb CHECK (cpu_cores IS NULL OR jsonb_typeof(cpu_cores) = 'array'),
    -- MigrationStatus entries of the last Hello or report (D60).
    ADD COLUMN migrations jsonb CHECK (migrations IS NULL OR jsonb_typeof(migrations) = 'array'),
    -- Node settings (D42, D46, D50); the defaults are safe without a change.
    ADD COLUMN disk_overallocation_percent integer NOT NULL DEFAULT 0 CHECK (disk_overallocation_percent BETWEEN 0 AND 1000),
    ADD COLUMN memory_overallocation_percent integer NOT NULL DEFAULT 0 CHECK (memory_overallocation_percent BETWEEN 0 AND 1000),
    ADD COLUMN reserved_shared_cores integer NOT NULL DEFAULT 1 CHECK (reserved_shared_cores BETWEEN 1 AND 256),
    ADD COLUMN memory_reserve_mib integer NOT NULL DEFAULT 1024 CHECK (memory_reserve_mib BETWEEN 512 AND 1048576);

-- The latest NodeResources sample per node (no history, D15). received_at
-- is the panel time of the last accepted report: more than one report per
-- 10 s per node is dropped (S-07).
CREATE TABLE infra.node_usage (
    node_id                 text PRIMARY KEY REFERENCES infra.nodes (id) ON DELETE CASCADE,
    sampled_at              timestamptz NOT NULL,
    received_at             timestamptz NOT NULL,
    cpu_pressure_avg10      integer NOT NULL CHECK (cpu_pressure_avg10 BETWEEN 0 AND 1000),
    cpu_pressure_avg60      integer NOT NULL CHECK (cpu_pressure_avg60 BETWEEN 0 AND 1000),
    memory_available_bytes  bigint NOT NULL CHECK (memory_available_bytes >= 0),
    data_capacity_bytes     bigint NOT NULL CHECK (data_capacity_bytes >= 0),
    data_free_bytes         bigint NOT NULL CHECK (data_free_bytes >= 0),
    data_committed_bytes    bigint NOT NULL CHECK (data_committed_bytes >= 0),
    reserve_monitor_tripped boolean NOT NULL
);

ALTER TABLE servers.servers DROP CONSTRAINT servers_cpu_percent_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_cpu_percent_check CHECK (cpu_percent BETWEEN 10 AND 6400);
ALTER TABLE servers.servers
    ADD COLUMN unlimited_disk boolean NOT NULL DEFAULT false,
    ADD COLUMN unlimited_cpu boolean NOT NULL DEFAULT false,
    ADD COLUMN cpu_mode text NOT NULL DEFAULT 'shared' CHECK (cpu_mode IN ('shared', 'dedicated')),
    ADD COLUMN dedicated_cores integer CHECK (dedicated_cores IS NULL OR dedicated_cores BETWEEN 1 AND 64),
    ADD COLUMN jvm_mode text NOT NULL DEFAULT 'auto' CHECK (jvm_mode IN ('auto', 'profile', 'off')),
    ADD COLUMN jvm_profile text CHECK (jvm_profile IS NULL OR octet_length(jvm_profile) BETWEEN 1 AND 64),
    ADD COLUMN jvm_extra_flags jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(jvm_extra_flags) = 'array'),
    -- restart_required (D41): set by an applied update whose fields apply at
    -- the next start; cleared by the first successful start of a spec
    -- generation >= restart_required_generation.
    ADD COLUMN restart_required boolean NOT NULL DEFAULT false,
    ADD COLUMN restart_required_fields text[] NOT NULL DEFAULT '{}',
    ADD COLUMN restart_required_generation bigint,
    -- The last exit reason (D19) and the latest effective command line,
    -- stored as received (already redacted by the daemon, S-13, D24).
    ADD COLUMN last_exit_reason text CHECK (last_exit_reason IS NULL OR last_exit_reason IN ('exited', 'out_of_memory', 'stopped', 'killed', 'disk_quota_exceeded', 'disk_reserve_reached')),
    ADD COLUMN last_exit_code integer,
    ADD COLUMN last_exit_at timestamptz,
    ADD COLUMN effective_startup jsonb CHECK (effective_startup IS NULL OR jsonb_typeof(effective_startup) = 'object'),
    -- The daemon's AppliedResources of the server (D54, D74): what the
    -- current container runs with and the storage facts.
    ADD COLUMN applied_resources jsonb CHECK (applied_resources IS NULL OR jsonb_typeof(applied_resources) = 'object'),
    ADD COLUMN quota_repair_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN storage_migration jsonb CHECK (storage_migration IS NULL OR jsonb_typeof(storage_migration) = 'object'),
    ADD CONSTRAINT servers_dedicated_cores CHECK ((cpu_mode = 'dedicated') = (dedicated_cores IS NOT NULL)),
    ADD CONSTRAINT servers_unlimited_cpu_shared CHECK (NOT (unlimited_cpu AND cpu_mode = 'dedicated')),
    ADD CONSTRAINT servers_jvm_profile CHECK ((jvm_mode = 'profile') = (jvm_profile IS NOT NULL));

ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install', 'reinstall', 'update_resources'));

-- The latest ServerResources sample per server (no history, D15).
CREATE TABLE servers.resource_samples (
    server_id   text PRIMARY KEY REFERENCES servers.servers (id) ON DELETE CASCADE,
    sampled_at  timestamptz NOT NULL,
    sample      jsonb NOT NULL CHECK (jsonb_typeof(sample) = 'object')
);

-- Resource updates (D41, § Behavior 17): at most one pending or uncertain
-- update per server (the partial unique index, S-11).
CREATE TABLE servers.resource_updates (
    command_id        text PRIMARY KEY REFERENCES servers.commands (id),
    server_id         text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    node_id           text NOT NULL REFERENCES infra.nodes (id),
    state             text NOT NULL CHECK (state IN ('pending', 'uncertain', 'applied', 'failed')),
    -- A success that arrived for an outdated base generation is recorded
    -- only: the desired values were not changed.
    outdated          boolean NOT NULL DEFAULT false,
    base_generation   bigint NOT NULL CHECK (base_generation >= 1),
    new_generation    bigint NOT NULL CHECK (new_generation = base_generation + 1),
    memory_mib        integer NOT NULL CHECK (memory_mib BETWEEN 128 AND 65536),
    cpu_percent       integer NOT NULL CHECK (cpu_percent BETWEEN 10 AND 6400),
    disk_mib          integer NOT NULL CHECK (disk_mib BETWEEN 256 AND 1048576),
    unlimited_disk    boolean NOT NULL,
    unlimited_cpu     boolean NOT NULL,
    cpu_mode          text NOT NULL CHECK (cpu_mode IN ('shared', 'dedicated')),
    dedicated_cores   integer CHECK (dedicated_cores IS NULL OR dedicated_cores BETWEEN 1 AND 64),
    jvm_mode          text NOT NULL CHECK (jvm_mode IN ('auto', 'profile', 'off')),
    jvm_profile       text,
    jvm_extra_flags   jsonb NOT NULL CHECK (jsonb_typeof(jvm_extra_flags) = 'array'),
    error_code        text,
    requested_at      timestamptz NOT NULL,
    finished_at       timestamptz,
    CHECK ((state = 'failed') = (error_code IS NOT NULL)),
    CHECK ((cpu_mode = 'dedicated') = (dedicated_cores IS NOT NULL))
);
CREATE UNIQUE INDEX resource_updates_open ON servers.resource_updates (server_id) WHERE state IN ('pending', 'uncertain');
CREATE INDEX resource_updates_server ON servers.resource_updates (server_id, requested_at);
CREATE INDEX resource_updates_node_open ON servers.resource_updates (node_id) WHERE state IN ('pending', 'uncertain');

-- Dedicated cores (§ Behavior 8, D54, D74): the primary key is exclusive
-- per core, so two servers can never hold one core (S-11); a row exists
-- while the core is desired or running and is deleted when both are false.
-- pending_command_id marks a row added by a resource update that is not
-- applied yet; the contention acknowledgement belongs to the allocation
-- (D51).
CREATE TABLE servers.dedicated_cores (
    node_id                 text NOT NULL REFERENCES infra.nodes (id),
    core_index              integer NOT NULL CHECK (core_index BETWEEN 0 AND 255),
    server_id               text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    desired                 boolean NOT NULL,
    running                 boolean NOT NULL,
    pending_command_id      text REFERENCES servers.commands (id),
    contention_acknowledged boolean NOT NULL DEFAULT false,
    acknowledged_at         timestamptz,
    acknowledged_by         text,
    PRIMARY KEY (node_id, core_index),
    CHECK (desired OR running),
    CHECK (contention_acknowledged = (acknowledged_at IS NOT NULL))
);
CREATE INDEX dedicated_cores_server ON servers.dedicated_cores (server_id);

-- +goose Down
DROP TABLE servers.dedicated_cores;
DROP TABLE servers.resource_updates;
DROP TABLE servers.resource_samples;
UPDATE servers.servers SET last_command_id = NULL
WHERE last_command_id IN (SELECT id FROM servers.commands WHERE action = 'update_resources');
DELETE FROM servers.commands WHERE action = 'update_resources';
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install', 'reinstall'));
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_jvm_profile,
    DROP CONSTRAINT servers_unlimited_cpu_shared,
    DROP CONSTRAINT servers_dedicated_cores,
    DROP COLUMN storage_migration,
    DROP COLUMN quota_repair_pending,
    DROP COLUMN applied_resources,
    DROP COLUMN effective_startup,
    DROP COLUMN last_exit_at,
    DROP COLUMN last_exit_code,
    DROP COLUMN last_exit_reason,
    DROP COLUMN restart_required_generation,
    DROP COLUMN restart_required_fields,
    DROP COLUMN restart_required,
    DROP COLUMN jvm_extra_flags,
    DROP COLUMN jvm_profile,
    DROP COLUMN jvm_mode,
    DROP COLUMN dedicated_cores,
    DROP COLUMN cpu_mode,
    DROP COLUMN unlimited_cpu,
    DROP COLUMN unlimited_disk;
UPDATE servers.servers SET cpu_percent = 1600 WHERE cpu_percent > 1600;
ALTER TABLE servers.servers DROP CONSTRAINT servers_cpu_percent_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_cpu_percent_check CHECK (cpu_percent BETWEEN 10 AND 1600);
DROP TABLE infra.node_usage;
ALTER TABLE infra.nodes
    DROP COLUMN memory_reserve_mib,
    DROP COLUMN reserved_shared_cores,
    DROP COLUMN memory_overallocation_percent,
    DROP COLUMN disk_overallocation_percent,
    DROP COLUMN migrations,
    DROP COLUMN cpu_cores,
    DROP COLUMN checks,
    DROP COLUMN legacy_volume_count,
    DROP COLUMN servers_dir_separate,
    DROP COLUMN docker_data_root_separate,
    DROP COLUMN cpu_burst_supported,
    DROP COLUMN transparent_huge_pages,
    DROP COLUMN userland_proxy,
    DROP COLUMN disk_quota_mode;

-- Crash policy, IO weight, the runtime reports and the egg re-import
-- warning (SPEC-0014 D1, D2, D23, D28, D35, D37, D49, D59, D63; TASK-0136).
--
-- Expand only (01 §4): new columns with defaults or NULL. The previous
-- release never reads or writes them and keeps working after a rollback.
--
--   servers.servers         D1: crash_policy (enabled, clean_exit_is_crash,
--                           both default true; admin.servers.details); D23,
--                           D49: io_weight 10–1000, default 500
--                           (admin.servers.resources), sent as
--                           ServerSpec.io_weight to v1.10 nodes. The latest
--                           ServerRuntimeReport (D37): crash_locked, the
--                           last crash (at, exit code, OOM, decision),
--                           console_detached and io_weight_state; a sample,
--                           the latest wins.
--   servers.resource_updates D49: the io_weight an update sets (NULL keeps
--                           the server's).
--   eggs.eggs               D35: parser_reimport. Halvo kept no per-egg
--                           import record before this release (previews
--                           are pruned), so every egg imported from a
--                           Pelican or Pterodactyl source is marked: its
--                           import may have dropped ini, xml or toml config
--                           files (parser_unsupported, SPEC-0002 D9). The
--                           egg page shows the re-import warning; the next
--                           import clears it. The egg is never changed
--                           automatically.
--   infra.nodes             The latest NodeRuntimeReport (D2, D37, D59):
--                           orphan containers (≤ 100), remote settings
--                           switch and its locked fields, IO weight
--                           support; NULL until a v1.10 node reported it.

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN crash_policy_enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN crash_clean_exit_is_crash boolean NOT NULL DEFAULT true,
    ADD COLUMN io_weight integer NOT NULL DEFAULT 500 CHECK (io_weight BETWEEN 10 AND 1000),
    ADD COLUMN crash_locked boolean NOT NULL DEFAULT false,
    ADD COLUMN last_crash_at timestamptz,
    ADD COLUMN last_crash_exit_code integer,
    ADD COLUMN last_crash_oom boolean,
    ADD COLUMN last_crash_decision text CHECK (last_crash_decision IS NULL OR last_crash_decision IN ('restarted', 'crash_locked', 'policy_disabled')),
    ADD COLUMN console_detached boolean NOT NULL DEFAULT false,
    ADD COLUMN io_weight_state text CHECK (io_weight_state IS NULL OR io_weight_state IN ('applied', 'unsupported', 'pending')),
    ADD CONSTRAINT servers_last_crash CHECK ((last_crash_at IS NULL) = (last_crash_exit_code IS NULL)
        AND (last_crash_at IS NULL) = (last_crash_oom IS NULL) AND (last_crash_at IS NULL) = (last_crash_decision IS NULL));

ALTER TABLE servers.resource_updates
    ADD COLUMN io_weight integer CHECK (io_weight IS NULL OR io_weight BETWEEN 10 AND 1000);

ALTER TABLE eggs.eggs ADD COLUMN parser_reimport boolean NOT NULL DEFAULT false;
UPDATE eggs.eggs SET parser_reimport = true WHERE source_format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v3');

ALTER TABLE infra.nodes
    ADD COLUMN runtime_reported_at timestamptz,
    ADD COLUMN orphan_containers jsonb CHECK (orphan_containers IS NULL OR (jsonb_typeof(orphan_containers) = 'array' AND jsonb_array_length(orphan_containers) <= 100)),
    ADD COLUMN remote_settings_disabled boolean,
    ADD COLUMN remote_settings_locked_fields text[] CHECK (remote_settings_locked_fields IS NULL OR cardinality(remote_settings_locked_fields) <= 16),
    ADD COLUMN io_weight_supported boolean;

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN io_weight_supported,
    DROP COLUMN remote_settings_locked_fields,
    DROP COLUMN remote_settings_disabled,
    DROP COLUMN orphan_containers,
    DROP COLUMN runtime_reported_at;
ALTER TABLE eggs.eggs DROP COLUMN parser_reimport;
ALTER TABLE servers.resource_updates DROP COLUMN io_weight;
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_last_crash,
    DROP COLUMN io_weight_state,
    DROP COLUMN console_detached,
    DROP COLUMN last_crash_decision,
    DROP COLUMN last_crash_oom,
    DROP COLUMN last_crash_exit_code,
    DROP COLUMN last_crash_at,
    DROP COLUMN crash_locked,
    DROP COLUMN io_weight,
    DROP COLUMN crash_clean_exit_is_crash,
    DROP COLUMN crash_policy_enabled;

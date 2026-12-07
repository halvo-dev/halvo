-- Eggs (SPEC-0002 § Behavior 1, 3, 4; D6, D18, D26, D43): stored egg
-- definitions with one row per variable, import previews, the per-user
-- import quota row; servers gain their egg, labels, container port, install
-- state with the current install attempt, and variable values.
--
-- Expand/contract (01 §4): every new server and command column is nullable
-- or has a default, so the M1 code keeps working on this schema (self-update
-- rollback); the deprecated servers.egg column stays (D30).

-- +goose Up
CREATE SCHEMA eggs;

-- definition is the canonical EggDefinition, validated before every write.
CREATE TABLE eggs.eggs (
    id                 text PRIMARY KEY,
    version            bigint NOT NULL CHECK (version >= 1),
    definition         jsonb NOT NULL CHECK (jsonb_typeof(definition) = 'object'),
    source_format      text CHECK (source_format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v3', 'halvo.egg/v1')),
    source_uuid        text UNIQUE,
    source_update_url  text CHECK (source_update_url IS NULL OR octet_length(source_update_url) <= 2048),
    source_sha256      text CHECK (source_sha256 IS NULL OR source_sha256 ~ '^[0-9a-f]{64}$'),
    source_imported_at timestamptz,
    created_at         timestamptz NOT NULL,
    updated_at         timestamptz NOT NULL,
    CHECK ((source_format IS NULL) = (source_sha256 IS NULL)),
    CHECK ((source_format IS NULL) = (source_imported_at IS NULL)),
    CHECK (source_format IS NOT NULL OR (source_uuid IS NULL AND source_update_url IS NULL))
);

-- One row per declared variable: server values reference (egg_id,
-- env_name) with a foreign key (D18).
CREATE TABLE eggs.egg_variables (
    egg_id   text NOT NULL REFERENCES eggs.eggs (id) ON DELETE CASCADE,
    env_name text NOT NULL CHECK (env_name ~ '^[A-Z_][A-Z0-9_]{0,63}$'),
    PRIMARY KEY (egg_id, env_name)
);

-- Import previews (D6): the translated definition and the issue report,
-- never the raw source; pruned after expires_at.
CREATE TABLE eggs.import_previews (
    id               text PRIMARY KEY,
    created_by       text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    format           text NOT NULL CHECK (format IN ('PTDL_v1', 'PTDL_v2', 'PLCN_v3', 'halvo.egg/v1')),
    encoding         text NOT NULL CHECK (encoding IN ('json', 'yaml')),
    sha256           text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    source_uuid      text,
    update_url       text CHECK (update_url IS NULL OR octet_length(update_url) <= 2048),
    definition       jsonb,
    issues           jsonb NOT NULL CHECK (jsonb_typeof(issues) = 'array'),
    issues_truncated boolean NOT NULL,
    error_count      integer NOT NULL CHECK (error_count >= 0),
    warning_count    integer NOT NULL CHECK (warning_count >= 0),
    match_egg_id     text REFERENCES eggs.eggs (id) ON DELETE SET NULL,
    match_version    bigint,
    expires_at       timestamptz NOT NULL,
    created_at       timestamptz NOT NULL
);
CREATE INDEX import_previews_user ON eggs.import_previews (created_by, expires_at);
CREATE INDEX import_previews_expiry ON eggs.import_previews (expires_at);

-- One row per importing user: the preview quota is checked under a row
-- lock on it (S-11, D26).
CREATE TABLE eggs.import_quota (
    user_id text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE
);

ALTER TABLE servers.servers DROP CONSTRAINT servers_egg_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_egg_check CHECK (egg IN ('halvo-test-server', 'egg_id'));
ALTER TABLE servers.servers
    ADD COLUMN egg_id                text REFERENCES eggs.eggs (id),
    ADD COLUMN image_label           text CHECK (image_label IS NULL OR char_length(image_label) BETWEEN 1 AND 64),
    ADD COLUMN startup_label         text CHECK (startup_label IS NULL OR char_length(startup_label) BETWEEN 1 AND 64),
    ADD COLUMN container_port        integer CHECK (container_port IS NULL OR container_port BETWEEN 1024 AND 65535),
    ADD COLUMN install_state         text CHECK (install_state IS NULL OR install_state IN ('pending', 'running', 'succeeded', 'failed', 'skipped')),
    ADD COLUMN install_error_code    text,
    -- The command ID of the current install attempt (D43).
    ADD COLUMN install_command_id    text,
    ADD COLUMN install_exit_code     integer,
    ADD COLUMN install_log_tail      jsonb CHECK (install_log_tail IS NULL OR jsonb_typeof(install_log_tail) = 'array'),
    ADD COLUMN install_log_truncated boolean NOT NULL DEFAULT false,
    ADD COLUMN install_started_at    timestamptz,
    ADD COLUMN install_finished_at   timestamptz,
    ADD CONSTRAINT servers_install_error CHECK (install_state IS DISTINCT FROM 'failed' OR install_error_code IS NOT NULL),
    ADD CONSTRAINT servers_id_egg UNIQUE (id, egg_id);
CREATE INDEX servers_egg ON servers.servers (egg_id);

ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install', 'reinstall'));
-- The InstallOutcome of every install attempt, also of attempts that are
-- no longer current (their history, D43).
ALTER TABLE servers.commands
    ADD COLUMN install_exit_code     integer,
    ADD COLUMN install_log_tail      jsonb CHECK (install_log_tail IS NULL OR jsonb_typeof(install_log_tail) = 'array'),
    ADD COLUMN install_log_truncated boolean NOT NULL DEFAULT false;
ALTER TABLE servers.servers
    ADD CONSTRAINT servers_install_command FOREIGN KEY (install_command_id)
        REFERENCES servers.commands (id) DEFERRABLE INITIALLY DEFERRED;

-- One value per egg variable of the server (D18); the composite keys keep
-- every value on the server's own egg and its declared variables.
CREATE TABLE servers.server_variables (
    server_id text NOT NULL,
    egg_id    text NOT NULL,
    env_name  text NOT NULL,
    value     text NOT NULL CHECK (octet_length(value) <= 4096),
    PRIMARY KEY (server_id, env_name),
    FOREIGN KEY (server_id, egg_id) REFERENCES servers.servers (id, egg_id) ON DELETE CASCADE,
    FOREIGN KEY (egg_id, env_name) REFERENCES eggs.egg_variables (egg_id, env_name) ON DELETE CASCADE
);

-- Node.userns_remap (D29): NULL until the first Hello.
ALTER TABLE infra.nodes ADD COLUMN userns_remap boolean;

-- AC-20: existing M1 servers of the built-in test egg become servers of an
-- egg row with the test-server definition (format.TestServer(), canonical
-- JSON; TestMigrationFromM1 compares both).
INSERT INTO eggs.eggs (id, version, definition, created_at, updated_at)
SELECT 'egg_01m82v7m00ee9a1gxjf9j38rc5', 1,
       '{"format":"halvo.egg/v1","name":"Halvo test server","author":"Halvo","description":"The built-in M1 test server (SPEC-0001 § Test egg), migrated to an egg row.","tags":[],"features":[],"images":[{"label":"Test server","ref":"halvo/test-server:m1"}],"startup":[{"label":"Default","argv":["/halvo-test-server"]}],"default_port":25565,"stop":{"kind":"command","signal":null,"command":"stop"},"stop_timeout_seconds":30,"startup_timeout_seconds":30,"started":{"substrings":["Halvo test server ready"],"regexes":[],"strip_ansi":false},"config_files":[],"install":null,"variables":[{"env_name":"HALVO_TEST_GREETING","name":"Greeting","description":"The greeting the test server prints.","default":"Halvo test server","user_access":"read","rules":{"type":"string","required":true,"min_length":null,"max_length":null,"patterns":[],"minimum":null,"maximum":null,"true_value":null,"false_value":null,"values":[]}}],"file_denylist":[]}'::jsonb,
       now(), now()
WHERE EXISTS (SELECT 1 FROM servers.servers WHERE egg = 'halvo-test-server');
INSERT INTO eggs.egg_variables (egg_id, env_name)
SELECT id, 'HALVO_TEST_GREETING' FROM eggs.eggs WHERE id = 'egg_01m82v7m00ee9a1gxjf9j38rc5';
UPDATE servers.servers
SET egg_id = 'egg_01m82v7m00ee9a1gxjf9j38rc5', image_label = 'Test server', startup_label = 'Default',
    container_port = 25565, install_state = 'skipped'
WHERE egg = 'halvo-test-server';
INSERT INTO servers.server_variables (server_id, egg_id, env_name, value)
SELECT id, egg_id, 'HALVO_TEST_GREETING', 'Halvo test server' FROM servers.servers
WHERE egg_id = 'egg_01m82v7m00ee9a1gxjf9j38rc5';

-- +goose Down
DROP TABLE servers.server_variables;
ALTER TABLE infra.nodes DROP COLUMN userns_remap;
ALTER TABLE servers.servers DROP CONSTRAINT servers_install_command;
ALTER TABLE servers.commands
    DROP COLUMN install_exit_code,
    DROP COLUMN install_log_tail,
    DROP COLUMN install_log_truncated;
UPDATE servers.servers SET last_command_id = NULL
WHERE last_command_id IN (SELECT id FROM servers.commands WHERE action IN ('install', 'reinstall'));
DELETE FROM servers.commands WHERE action IN ('install', 'reinstall');
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop'));
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_id_egg,
    DROP CONSTRAINT servers_install_error,
    DROP COLUMN egg_id,
    DROP COLUMN image_label,
    DROP COLUMN startup_label,
    DROP COLUMN container_port,
    DROP COLUMN install_state,
    DROP COLUMN install_error_code,
    DROP COLUMN install_command_id,
    DROP COLUMN install_exit_code,
    DROP COLUMN install_log_tail,
    DROP COLUMN install_log_truncated,
    DROP COLUMN install_started_at,
    DROP COLUMN install_finished_at;
ALTER TABLE servers.servers DROP CONSTRAINT servers_egg_check;
ALTER TABLE servers.servers ADD CONSTRAINT servers_egg_check CHECK (egg IN ('halvo-test-server'));
DROP SCHEMA eggs CASCADE;

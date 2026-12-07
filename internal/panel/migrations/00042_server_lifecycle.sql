-- Server lifecycle (SPEC-0005 TASK-0048, D24–D33, D36, D47, D49, D61, D62):
-- the description, external ID and custom image of a server, the re-queue
-- state of a failed deletion and the new command actions (restart, kill,
-- delete). The read schema of suspension and deletion (suspended_at,
-- deletion_state, deletion_error_code) is already in 00041 (D61).
--
-- Expand/contract (01 §4): every new column is nullable or has a default and
-- the action check only gains values, so the code of 00041 keeps working on
-- this schema (self-update rollback).

-- +goose Up
ALTER TABLE servers.servers
    -- D24: 0–500 characters; the panel checks UTF-8 and control characters.
    ADD COLUMN description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    -- D24: NULL or 1–64 of [A-Za-z0-9._:-], unique across servers.
    ADD COLUMN external_id text CHECK (external_id IS NULL OR external_id ~ '^[A-Za-z0-9._:-]{1,64}$'),
    -- D26: an admin-set image reference (SPEC-0002 rule 7) instead of an
    -- egg image label; NULL runs the image of image_label.
    ADD COLUMN custom_image text CHECK (custom_image IS NULL OR octet_length(custom_image) BETWEEN 1 AND 255),
    -- D62: failed DeleteServer attempts of the current deletion and when
    -- the panel re-queues the next one (2^n minutes, at most 6 hours).
    ADD COLUMN deletion_attempts integer NOT NULL DEFAULT 0 CHECK (deletion_attempts >= 0),
    ADD COLUMN deletion_retry_at timestamptz,
    ADD CONSTRAINT servers_external_id UNIQUE (external_id);
-- D49: the deletion reconciliation reads the servers of one node in a
-- deletion state.
CREATE INDEX servers_deleting ON servers.servers (node_id, id) WHERE deletion_state IS NOT NULL;

-- D31, D32: RestartServer, KillServer and DeleteServer are outbox commands.
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check
    CHECK (action IN ('create', 'start', 'stop', 'install', 'reinstall', 'update_resources', 'restart', 'kill', 'delete'));

-- +goose Down
-- The deferred command foreign keys are checked at once, so the ALTER below
-- finds no pending trigger events.
SET CONSTRAINTS ALL IMMEDIATE;
UPDATE servers.servers SET last_command_id = NULL
WHERE last_command_id IN (SELECT id FROM servers.commands WHERE action IN ('restart', 'kill', 'delete'));
DELETE FROM servers.commands WHERE action IN ('restart', 'kill', 'delete');
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check
    CHECK (action IN ('create', 'start', 'stop', 'install', 'reinstall', 'update_resources'));
DROP INDEX servers.servers_deleting;
ALTER TABLE servers.servers
    DROP CONSTRAINT servers_external_id,
    DROP COLUMN deletion_retry_at,
    DROP COLUMN deletion_attempts,
    DROP COLUMN custom_image,
    DROP COLUMN external_id,
    DROP COLUMN description;

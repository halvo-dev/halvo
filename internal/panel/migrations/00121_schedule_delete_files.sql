-- TASK-0622: the schedule task action delete_files and its outbox command
-- (NodeLink DeleteServerFiles).
--
-- Expand only (01 §4): the action checks only gain a value and the new
-- columns are nullable without a default. An older panel never names the
-- columns and keeps working on this schema (self-update rollback). It does not
-- know the action, so with a v1.0.0-beta.1 panel a schedule that has a
-- delete_files task
--
--   works    for reading, listing, replacing its tasks, deleting the task and
--            deleting the schedule;
--   fails    (500) for renaming, pausing and executing it;
--   sends    nothing: a run that is already reserved is tried again every 5 s
--            and ends as failed after about 10 minutes.
--
-- Every other schedule is unaffected.
--
--   servers.commands.delete_paths    the paths of a delete_files command, in
--                                    request order.
--   servers.commands.delete_results  the node's outcome, one entry per path in
--                                    the same order: {"error_code", "partial",
--                                    "deleted_entries", "kept_entries"}. NULL
--                                    until a result carried it.

-- +goose Up
ALTER TABLE schedules.tasks DROP CONSTRAINT tasks_action_check;
ALTER TABLE schedules.tasks ADD CONSTRAINT tasks_action_check
    CHECK (action IN ('power', 'command', 'backup', 'delete_files'));
ALTER TABLE schedules.run_steps DROP CONSTRAINT run_steps_action_check;
ALTER TABLE schedules.run_steps ADD CONSTRAINT run_steps_action_check
    CHECK (action IN ('power', 'command', 'backup', 'delete_files'));

ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install',
    'reinstall', 'update_resources', 'restart', 'kill', 'delete', 'console',
    'transfer_prepare', 'transfer_out', 'transfer_commit', 'transfer_cancel', 'transfer_cleanup', 'delete_files'));
ALTER TABLE servers.commands
    ADD COLUMN delete_paths text[] CONSTRAINT commands_delete_paths_check
        CHECK (delete_paths IS NULL OR (action = 'delete_files' AND cardinality(delete_paths) BETWEEN 1 AND 20
            AND array_position(delete_paths, NULL) IS NULL)),
    ADD COLUMN delete_results jsonb CONSTRAINT commands_delete_results_check
        CHECK (delete_results IS NULL OR (delete_paths IS NOT NULL
            AND CASE WHEN jsonb_typeof(delete_results) = 'array'
                THEN jsonb_array_length(delete_results) = cardinality(delete_paths) ELSE false END));

-- +goose Down
-- Forward-only in production. The rows of the new action go first: an open
-- run with such a step ends as failed, the remaining tasks and steps of a
-- schedule or run are numbered again without a gap.
UPDATE schedules.schedules s SET last_run_state = 'failed', last_run_at = now()
WHERE EXISTS (SELECT 1 FROM schedules.runs r JOIN schedules.run_steps t ON t.run_id = r.id
    WHERE r.schedule_id = s.id AND r.state IN ('queued', 'waiting', 'running') AND t.action = 'delete_files');
WITH ended AS (
    UPDATE schedules.runs r SET state = 'failed', finished_at = now()
    WHERE r.state IN ('queued', 'waiting', 'running')
      AND EXISTS (SELECT 1 FROM schedules.run_steps t WHERE t.run_id = r.id AND t.action = 'delete_files')
    RETURNING r.id
)
UPDATE schedules.run_steps t SET state = 'skipped', finished_at = now()
FROM ended WHERE t.run_id = ended.id AND t.state IN ('pending', 'waiting', 'running');
DELETE FROM schedules.run_steps WHERE action = 'delete_files';
DELETE FROM schedules.tasks WHERE action = 'delete_files';
-- +goose StatementBegin
DO $$
DECLARE
    r record;
BEGIN
    -- In ascending order each new number is free: it is at most the old one.
    FOR r IN SELECT id, sequence, row_number() OVER (PARTITION BY schedule_id ORDER BY sequence) AS n
             FROM schedules.tasks ORDER BY schedule_id, sequence LOOP
        IF r.sequence <> r.n THEN
            UPDATE schedules.tasks SET sequence = r.n WHERE id = r.id;
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd
ALTER TABLE schedules.run_steps DROP CONSTRAINT run_steps_action_check;
ALTER TABLE schedules.run_steps ADD CONSTRAINT run_steps_action_check CHECK (action IN ('power', 'command', 'backup'));
ALTER TABLE schedules.tasks DROP CONSTRAINT tasks_action_check;
ALTER TABLE schedules.tasks ADD CONSTRAINT tasks_action_check CHECK (action IN ('power', 'command', 'backup'));

ALTER TABLE servers.commands DROP COLUMN delete_results, DROP COLUMN delete_paths;
-- The deferred command foreign keys are checked at once, so the ALTER below
-- finds no pending trigger events.
SET CONSTRAINTS ALL IMMEDIATE;
UPDATE servers.servers SET last_command_id = NULL
WHERE last_command_id IN (SELECT id FROM servers.commands WHERE action = 'delete_files');
DELETE FROM servers.commands WHERE action = 'delete_files';
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install',
    'reinstall', 'update_resources', 'restart', 'kill', 'delete', 'console',
    'transfer_prepare', 'transfer_out', 'transfer_commit', 'transfer_cancel', 'transfer_cleanup'));

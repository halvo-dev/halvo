-- Durable schedules, frozen runs and atomic effect links (SPEC-0007).
-- +goose Up
CREATE SCHEMA schedules;
CREATE TABLE schedules.schedules (
 id text PRIMARY KEY,
 server_id text NOT NULL REFERENCES servers.servers(id) ON DELETE CASCADE,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 191),
 cron text NOT NULL CHECK (octet_length(cron) <= 640),
 timezone text NOT NULL CHECK (octet_length(timezone) BETWEEN 1 AND 64),
 active boolean NOT NULL,
 only_when_online boolean NOT NULL,
 authority_user_id text NOT NULL,
 version bigint NOT NULL DEFAULT 1,
 paused_reason text CHECK (paused_reason IN ('schedule_authority_lost')),
 dispatch_error_type text CHECK (char_length(dispatch_error_type)<=191 AND dispatch_error_type ~ '^urn:halvo:problem:[a-z][a-z0-9_]*$'),
 next_run_at timestamptz,
 last_run_at timestamptz,
 last_run_state text,
 created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL
);
CREATE INDEX schedules_due ON schedules.schedules(next_run_at,id) WHERE active;
CREATE INDEX schedules_server ON schedules.schedules(server_id,id);
CREATE TABLE schedules.tasks (
 id text PRIMARY KEY,
 schedule_id text NOT NULL REFERENCES schedules.schedules(id) ON DELETE CASCADE,
 sequence integer NOT NULL CHECK (sequence BETWEEN 1 AND 10),
 action text NOT NULL CHECK (action IN ('power','command','backup')),
 payload jsonb NOT NULL,
 offset_seconds integer NOT NULL CHECK (offset_seconds BETWEEN 0 AND 900),
 continue_on_failure boolean NOT NULL,
 UNIQUE(schedule_id,sequence)
);
CREATE TABLE schedules.runs (
 id text PRIMARY KEY,
 schedule_id text REFERENCES schedules.schedules(id) ON DELETE SET NULL,
 schedule_ref text NOT NULL,
 server_id text NOT NULL,
 authority_user_id text NOT NULL,
 schedule_version bigint NOT NULL,
 only_when_online boolean NOT NULL,
 kind text NOT NULL CHECK (kind IN ('due','manual')),
 state text NOT NULL CHECK (state IN ('queued','waiting','running','succeeded','failed','skipped_offline','skipped_overlap','skipped_missed','skipped_deleted')),
 scheduled_for timestamptz,
 started_at timestamptz,
 finished_at timestamptz,
 created_at timestamptz NOT NULL,
 deadline timestamptz NOT NULL
);
CREATE UNIQUE INDEX runs_reservation ON schedules.runs(schedule_id) WHERE state IN ('queued','waiting','running');
CREATE UNIQUE INDEX runs_slot ON schedules.runs(schedule_ref,scheduled_for) WHERE kind='due';
CREATE INDEX runs_history ON schedules.runs(schedule_ref,created_at DESC,id DESC);
CREATE TABLE schedules.run_steps (
 run_id text NOT NULL REFERENCES schedules.runs(id) ON DELETE CASCADE,
 sequence integer NOT NULL CHECK (sequence BETWEEN 1 AND 10),
 action text NOT NULL CHECK (action IN ('power','command','backup')),
 payload jsonb NOT NULL,
 offset_seconds integer NOT NULL CHECK (offset_seconds BETWEEN 0 AND 900),
 continue_on_failure boolean NOT NULL,
 state text NOT NULL CHECK (state IN ('pending','waiting','running','succeeded','failed','uncertain','timed_out','skipped')),
 intent boolean NOT NULL DEFAULT false,
 effect_id text NOT NULL UNIQUE,
 effect_linked boolean NOT NULL DEFAULT false,
 ready_at timestamptz NOT NULL,
 deadline timestamptz NOT NULL,
 started_at timestamptz,
 finished_at timestamptz,
 error_code text,
 PRIMARY KEY(run_id,sequence)
);
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create','start','stop','install','reinstall','update_resources','restart','kill','delete','console'));
ALTER TABLE servers.commands ADD COLUMN console_line text, ADD COLUMN console_state text CHECK (console_state IN ('written','not_written','uncertain'));

-- +goose Down
-- Forward-only in production; development rollback requires no console commands.
ALTER TABLE servers.commands DROP COLUMN console_line, DROP COLUMN console_state;
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create','start','stop','install','reinstall','update_resources','restart','kill','delete'));
DROP SCHEMA schedules CASCADE;

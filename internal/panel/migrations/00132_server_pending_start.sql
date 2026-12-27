-- TASK-0653: the start that the node of a server is going to make by itself
-- while the server is offline, from its latest ServerRuntimeReport.
--   pending_start      why it starts; NULL: none waits, or the node does not
--                      report it.
--   pending_start_at   not before this time, on the node's clock; NULL: the
--                      node cannot know it.

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN pending_start text CHECK (pending_start IN ('crash_backoff', 'host_restart')),
    ADD COLUMN pending_start_at timestamptz;

-- +goose Down
ALTER TABLE servers.servers
    DROP COLUMN pending_start_at,
    DROP COLUMN pending_start;

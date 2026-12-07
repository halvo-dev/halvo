-- SPEC-0015 D37, TASK-0454: nullable markers preserve older panel writes.
-- +goose Up
ALTER TABLE auth.users
    ADD COLUMN last_visit_at timestamptz,
    ADD COLUMN dashboard_seen_at timestamptz;

-- The per-server range scan is covering and partitions prune by time.
-- DDL follows 00103: activity's owner role is granted only for this block.
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    CREATE INDEX events_summary ON activity.events (server_id, occurred_at DESC, id DESC)
        INCLUDE (event, actor_kind, actor_id, actor_is_admin) WHERE scope = 'server';
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    DROP INDEX activity.events_summary;
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd
ALTER TABLE auth.users DROP COLUMN dashboard_seen_at, DROP COLUMN last_visit_at;

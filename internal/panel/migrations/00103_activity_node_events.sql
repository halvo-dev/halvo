-- Node-scope activity events (SPEC-0014 D24, D64; number by D71).
--
-- Expand only (01 §4): the event-name CHECK of activity.events gains the
-- node: namespace, so the panel stores node:maintenance.cleanup and
-- node:maintenance.image-prune, which halvod reports without a server and
-- the panel binds to the reporting node. The previous release never writes
-- node: names and keeps working after a rollback. DDL of
-- halvo_activity_owner like 00066 and 00092 (SPEC-0008 D55).

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.events DROP CONSTRAINT events_event_check;
    ALTER TABLE activity.events ADD CONSTRAINT events_event_check
        CHECK (octet_length(event) <= 96 AND event ~ '^(server|account|admin|auth|node):[a-z_.-]+$');
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Activity is append-only (SPEC-0008 D46): node: rows recorded meanwhile
-- stay. The old CHECK comes back NOT VALID, so it checks new rows only.
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.events DROP CONSTRAINT events_event_check;
    ALTER TABLE activity.events ADD CONSTRAINT events_event_check
        CHECK (octet_length(event) <= 96 AND event ~ '^(server|account|admin|auth):[a-z_.-]+$') NOT VALID;
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

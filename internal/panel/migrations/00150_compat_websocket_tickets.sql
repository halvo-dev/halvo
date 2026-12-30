-- +goose Up
-- The tickets of the WebSocket bridge of the compatible API (SPEC-0016 D28,
-- TASK-0530). Only the hash of a ticket is stored; it opens one connection
-- within 10 minutes and is deleted by that. The IDs are those of other
-- modules, so there is no foreign key: what a ticket opens is checked again
-- when it is used.
CREATE TABLE compat.websocket_tickets (
    token_sha256 bytea PRIMARY KEY CHECK (octet_length(token_sha256) = 32),
    key_id text NOT NULL,
    user_id text NOT NULL,
    server_id text NOT NULL,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX websocket_tickets_expires_at ON compat.websocket_tickets (expires_at);
CREATE INDEX websocket_tickets_key ON compat.websocket_tickets (key_id, server_id);

-- +goose Down
DROP TABLE compat.websocket_tickets;

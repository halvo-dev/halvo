-- The commit-ordered revocation log and its per-node delivery commands
-- (SPEC-0003 D15, D42, D47, § Behavior 6.2–6.4, S-03).
--
-- Every revocation takes the single head row FOR UPDATE, uses head + 1 as
-- its seq and writes the new head in the same transaction. The lock is held
-- until commit, so seq order is commit order and a rolled-back transaction
-- consumes no seq. Catch-up reads entries and head from one REPEATABLE READ
-- snapshot. Rows are kept 7 days.

-- +goose Up
CREATE SCHEMA authz;

CREATE TABLE authz.revocation_log_head (
    id   boolean PRIMARY KEY DEFAULT true CHECK (id),
    head bigint NOT NULL CHECK (head >= 0)
);
INSERT INTO authz.revocation_log_head (id, head) VALUES (true, 0);

-- kind user: (user_id, auth_version) after a user-wide trigger; kind server:
-- (server_id, grant_generation) after a server-scoped one, with the node
-- the server was on, so catch-up selects a node's entries without reading
-- another module's tables.
CREATE TABLE authz.revocation_log (
    seq              bigint PRIMARY KEY CHECK (seq >= 1),
    kind             text NOT NULL CHECK (kind IN ('user', 'server')),
    user_id          text,
    auth_version     bigint CHECK (auth_version IS NULL OR auth_version >= 1),
    server_id        text,
    node_id          text,
    grant_generation bigint CHECK (grant_generation IS NULL OR grant_generation >= 1),
    created_at       timestamptz NOT NULL,
    CHECK (kind <> 'user' OR (user_id IS NOT NULL AND auth_version IS NOT NULL
        AND server_id IS NULL AND node_id IS NULL AND grant_generation IS NULL)),
    CHECK (kind <> 'server' OR (server_id IS NOT NULL AND node_id IS NOT NULL AND grant_generation IS NOT NULL
        AND user_id IS NULL AND auth_version IS NULL))
);
CREATE INDEX revocation_log_node ON authz.revocation_log (node_id, seq) WHERE kind = 'server';
CREATE INDEX revocation_log_created ON authz.revocation_log (created_at);

-- One RevokeSessions command per affected node (the transactional outbox,
-- delivered by River jobs; never a network call in the transaction). The
-- node_id has no foreign key: a password change must not take key locks on
-- node rows (lock order, internal/panel/doc.go); nodes are never deleted.
CREATE TABLE authz.revocation_commands (
    id                 text PRIMARY KEY,
    node_id            text NOT NULL,
    seq                bigint NOT NULL REFERENCES authz.revocation_log (seq) ON DELETE CASCADE,
    status             text NOT NULL CHECK (status IN ('pending', 'sent', 'accepted', 'succeeded', 'failed', 'expired')),
    error_code         text,
    expires_at         timestamptz NOT NULL,
    execution_deadline timestamptz,
    created_at         timestamptz NOT NULL,
    sent_at            timestamptz,
    accepted_at        timestamptz,
    completed_at       timestamptz,
    CHECK ((status IN ('failed', 'expired')) = (error_code IS NOT NULL))
);
CREATE INDEX revocation_commands_seq ON authz.revocation_commands (seq);
CREATE INDEX revocation_commands_open ON authz.revocation_commands (status) WHERE status IN ('pending', 'sent', 'accepted');

-- +goose Down
DROP SCHEMA authz CASCADE;

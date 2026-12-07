-- Subusers and passwordless accounts (SPEC-0005 D15–D19, D36, D37, D52,
-- § Behavior 4).
--
-- Expand only (01 §4): authz.subusers is new; auth.users gains
-- setup_pending (default false, the value of every existing account) and
-- password_hash becomes nullable. A NULL hash exists only together with
-- setup_pending (the passwordless account of an invitation, D17); the
-- SPEC-0004 binary always inserts a hash and never sets setup_pending, so it
-- keeps working on this schema.
--
-- authz.subusers is written only by authz.Subusers. id is the server-local,
-- opaque membership ID (sub_…, D52); the global user ID never leaves the
-- panel. Rows go away with their server (deletion success, D32) and with
-- their user. Lock order of the subuser transactions (D37):
-- servers.servers FOR UPDATE → auth.users (FOR KEY SHARE through the
-- foreign key, or the insert of a passwordless account) → authz.subusers →
-- authz.revocation_log_head.

-- +goose Up
ALTER TABLE auth.users
    ALTER COLUMN password_hash DROP NOT NULL,
    ADD COLUMN setup_pending boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT users_setup_pending_hash CHECK (setup_pending = (password_hash IS NULL));

CREATE TABLE authz.subusers (
    id          text PRIMARY KEY CHECK (id ~ '^sub_[0-9a-z]{26}$'),
    server_id   text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    user_id     text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    permissions text[] NOT NULL CHECK (cardinality(permissions) <= 64),
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    UNIQUE (server_id, user_id)
);
-- ServerIDsFor (D22) and the grant lookup by user; NodeUserIDs (D54) joins
-- the server's node through the primary key of servers.servers.
CREATE INDEX subusers_user ON authz.subusers (user_id, server_id);

-- +goose Down
DROP TABLE authz.subusers;
ALTER TABLE auth.users DROP CONSTRAINT users_setup_pending_hash;
ALTER TABLE auth.users DROP COLUMN setup_pending;
-- Fails while a passwordless account exists; such accounts must get a
-- password (halvo user set-password) or be removed first.
ALTER TABLE auth.users ALTER COLUMN password_hash SET NOT NULL;

-- One-time tokens of the account setup and password reset flows
-- (SPEC-0008 D15, D16, D35; T-M01, S-03, S-09, S-13).
--
-- Expand only (01 §4): a new table, nothing existing changes. Only the
-- SHA-256 of a token is stored; the token itself exists in the mail
-- payload (mail.auth_payloads, D35) until the mail is sent, and nowhere
-- else. A token is valid while used_at IS NULL and expires_at lies in the
-- future; a newer token of the same kind replaces the older ones, and a
-- password change, reset or setup removes every open token of the user, in
-- the transaction that holds the user row FOR UPDATE (lock order: auth.users
-- FOR UPDATE, then the token row). Consumed rows stay until their expiry
-- so a replay finds a used token; the maintenance job prunes expired rows.
--
-- The user reference is checked at commit (DEFERRABLE INITIALLY DEFERRED):
-- an unauthenticated reset or setup-resend request for an unknown account
-- runs the same statements as for a known one against a random user ID
-- inside a savepoint that it rolls back (SPEC-0008 D61, T-B06), so the
-- decoy insert must not fail before the rollback. A committed token always
-- names an existing user; the issuing transaction holds that user row FOR
-- UPDATE.

-- +goose Up
CREATE TABLE auth.one_time_tokens (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind         text NOT NULL CHECK (kind IN ('setup', 'reset')),
    user_id      text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    token_sha256 bytea NOT NULL UNIQUE CHECK (length(token_sha256) = 32),
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL CHECK (expires_at > created_at),
    used_at      timestamptz CHECK (used_at IS NULL OR used_at >= created_at)
);
CREATE INDEX one_time_tokens_user ON auth.one_time_tokens (user_id, kind);
CREATE INDEX one_time_tokens_expiry ON auth.one_time_tokens (expires_at);

-- +goose Down
DROP TABLE auth.one_time_tokens;

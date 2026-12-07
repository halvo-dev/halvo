-- Auth: users, server-side sessions and login lockout counters
-- (SPEC-0001 § Behavior 1–2, § Session, § Limits; S-09).

-- +goose Up
CREATE SCHEMA auth;

CREATE TABLE auth.users (
    id            text PRIMARY KEY,
    username      text NOT NULL UNIQUE CHECK (username ~ '^[a-z0-9][a-z0-9_.-]{2,31}$'),
    email         text NOT NULL UNIQUE CHECK (octet_length(email) BETWEEN 3 AND 254 AND email = lower(email)),
    password_hash text NOT NULL CHECK (password_hash LIKE '$argon2id$%'),
    root_admin    boolean NOT NULL,
    created_at    timestamptz NOT NULL
);

-- Only the SHA-256 of the session token is stored.
CREATE TABLE auth.sessions (
    id                    bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    token_sha256          bytea NOT NULL UNIQUE CHECK (length(token_sha256) = 32),
    user_id               text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    state                 text NOT NULL CHECK (state IN ('authenticated', 'mfa_pending')),
    authenticated_factors text[] NOT NULL,
    created_at            timestamptz NOT NULL,
    last_seen_at          timestamptz NOT NULL,
    idle_expires_at       timestamptz NOT NULL,
    absolute_expires_at   timestamptz NOT NULL,
    ip                    text NOT NULL,
    user_agent            text NOT NULL
);
CREATE INDEX sessions_user ON auth.sessions (user_id);
CREATE INDEX sessions_absolute_expiry ON auth.sessions (absolute_expires_at);

-- Lockout counters per normalized identifier (known or not) and per client
-- IP (IPv6 per /64). key = SHA-256 of kind and value, so unknown
-- identifiers are not stored in clear.
CREATE TABLE auth.login_counters (
    key             bytea PRIMARY KEY CHECK (length(key) = 32),
    kind            text NOT NULL CHECK (kind IN ('identifier', 'ip')),
    failures        integer NOT NULL CHECK (failures >= 0),
    last_failure_at timestamptz NOT NULL,
    locked_until    timestamptz
);
CREATE INDEX login_counters_last_failure ON auth.login_counters (last_failure_at);

-- +goose Down
DROP SCHEMA auth CASCADE;

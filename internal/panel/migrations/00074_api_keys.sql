-- Account and application API keys (SPEC-0009 D16–D20, D41, D56, D85;
-- TASK-0084; T-B10, T-B02, T-D02, S-01, S-09, S-13).
--
-- Expand only (01 §4): one new table, so the previous release keeps
-- working after a rollback (it never reads it; keys then simply stop
-- working until the release returns).
--
-- auth.api_keys: one key. kind is account (halvo_k_…, client API, the
-- user's server grants ∩ scopes) or application (halvo_a_…, application
-- API, scopes ∩ the creator's current admin grants); user_id is the
-- account key's user or the application key's creator, and the key ends
-- with that account (ON DELETE CASCADE, D20, D26). Only the SHA-256 of the
-- full key is stored (S-13, parity D1: never reversible); prefix is the
-- public first 8 characters of the random part, unique, the lookup index
-- of an authentication (D56). scopes NULL is an account key with every
-- server permission of its user (D56); application keys always carry a
-- non-empty set. allowed_ips holds canonical prefixes (an address is its
-- /32 or /128). password_sha256 binds the key to the user's password at
-- creation (SHA-256 of the stored Argon2id string, NULL without a
-- password): every password set (change, reset, setup, recovery, the
-- admin set) writes a new salted hash, so it ends the key (D20) without a
-- per-path deletion. last_used_at moves at most once per minute.
--
-- Lock order (D31, D58, D70; internal/panel/auth/rootguard.go): the
-- login-method advisory lock (if any) → auth.users rows ascending →
-- auth.sessions → auth.tickets → auth.identity_providers →
-- auth.identities → the application-key instance lock → auth.api_keys →
-- the revocation log head last.

-- +goose Up
CREATE TABLE auth.api_keys (
    id              text PRIMARY KEY CHECK (id ~ '^key_[0-9a-z]{26}$'),
    kind            text NOT NULL CHECK (kind IN ('account', 'application')),
    user_id         text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    prefix          text NOT NULL UNIQUE CHECK (prefix ~ '^[a-z2-7]{8}$'),
    key_sha256      bytea NOT NULL CHECK (length(key_sha256) = 32),
    password_sha256 bytea CHECK (password_sha256 IS NULL OR length(password_sha256) = 32),
    description     text NOT NULL CHECK (char_length(description) <= 191),
    scopes          text[] CHECK (scopes IS NULL OR cardinality(scopes) BETWEEN 1 AND 64),
    allowed_ips     text[] NOT NULL DEFAULT '{}' CHECK (cardinality(allowed_ips) <= 50),
    expires_at      timestamptz,
    last_used_at    timestamptz,
    last_used_ip    text CHECK (last_used_ip IS NULL OR octet_length(last_used_ip) <= 45),
    created_at      timestamptz NOT NULL,
    CHECK (kind = 'account' OR scopes IS NOT NULL)
);
CREATE INDEX api_keys_user ON auth.api_keys (user_id, kind, id);
CREATE INDEX api_keys_kind ON auth.api_keys (kind, id);

-- +goose Down
DROP TABLE auth.api_keys;

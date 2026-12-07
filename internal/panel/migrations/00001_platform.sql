-- Platform: envelope-encrypted key material and generic rate-limit counters
-- (SPEC-0001 § Secret storage, § Limits; 06 §2).

-- +goose Up
CREATE SCHEMA platform;

-- Data keys per record class, each wrapped (AES-256-GCM) by the master key,
-- which lives outside the database.
CREATE TABLE platform.data_keys (
    id         text PRIMARY KEY,
    class      text NOT NULL CHECK (class IN ('signing_key')),
    wrapped    bytea NOT NULL,
    created_at timestamptz NOT NULL
);

-- Panel signing keys (Ed25519). M1 has only the current slot (D5); the
-- other slots exist for later rotation. The unique slot index makes two
-- concurrent bootstraps create exactly one current key.
CREATE TABLE platform.signing_keys (
    kid                    text PRIMARY KEY,
    slot                   text NOT NULL CHECK (slot IN ('current', 'next', 'previous')),
    public_key             bytea NOT NULL CHECK (length(public_key) = 32),
    private_key_ciphertext bytea NOT NULL,
    data_key_id            text NOT NULL REFERENCES platform.data_keys (id),
    created_at             timestamptz NOT NULL
);
CREATE UNIQUE INDEX signing_keys_slot ON platform.signing_keys (slot);

-- Fixed-window request counters (S-09: never a global key).
CREATE TABLE platform.rate_counters (
    key          bytea PRIMARY KEY,
    window_start timestamptz NOT NULL,
    count        integer NOT NULL CHECK (count >= 0)
);
CREATE INDEX rate_counters_window ON platform.rate_counters (window_start);

-- +goose Down
-- Forward-only in production (01 §4); Down exists for local development.
DROP SCHEMA platform CASCADE;

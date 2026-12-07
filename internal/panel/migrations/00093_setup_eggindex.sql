-- The setup wizard and the egg index (SPEC-0012 D19, D20, D24, D26, D33,
-- D35, D38(13), D45, D47(5), D49(3); TASK-0116).
--
-- Expand only (01 §4): new schemas and tables, CHECKs that only gain
-- values. The previous release never reads them and keeps working on this
-- schema after a rollback (self-update, ADR-0022).
--
--   setup.state            one row: the hashed setup code (SHA-256 of the
--                          normalized code, D19), its generation, expiry,
--                          the wizard's step states, the domain of the
--                          instance step, the root admin of the admin step,
--                          the master-key export confirmation (D33) and the
--                          completion. An install that already has accounts
--                          when this migration runs (an upgrade) starts
--                          completed: no wizard can add a root admin there.
--   setup.sessions         setup sessions (cookie __Host-halvo_setup, 2 h),
--                          SHA-256 of the token, bound to the code generation.
--   setup.handover_tokens  the one-time handover tokens (60 s, D35), bound to
--                          the session they hand over.
--   setup.failures         code attempts per client bucket (IPv4 address
--                          or IPv6 /64) for the D35 limits: every attempt
--                          commits its row first and a successful one
--                          removes it, so parallel attempts count each
--                          other; pruned on every attempt.
--   egg_index.sources      D24: url, name, enabled and the last accepted
--                          index (entries, signed flag, issued_at high-water
--                          mark) with the state of the last fetch; the
--                          default source (Halvo's index, placeholder URL
--                          until ADR-0016) is inserted once.
--   activity.event_subjects D47(5): subject type egg_index_source (eis),
--                          together with update_run of 00092, as DDL of
--                          halvo_activity_owner like 00066 (SPEC-0008 D55).

-- +goose Up
CREATE SCHEMA setup;

CREATE TABLE setup.state (
    singleton              boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    code_hash              bytea CHECK (code_hash IS NULL OR octet_length(code_hash) = 32),
    code_generation        bigint NOT NULL DEFAULT 0 CHECK (code_generation >= 0),
    code_expires_at        timestamptz,
    -- {"language": "done", ...}: pending steps are absent.
    steps                  jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(steps) = 'object'),
    domain                 text CHECK (domain IS NULL OR octet_length(domain) BETWEEN 1 AND 253),
    admin_user_id          text REFERENCES auth.users (id) ON DELETE SET NULL,
    master_key_exported_at timestamptz,
    completed_at           timestamptz,
    updated_at             timestamptz NOT NULL
);

INSERT INTO setup.state (singleton, completed_at, updated_at)
SELECT true, CASE WHEN EXISTS (SELECT 1 FROM auth.users) THEN now() END, now();

CREATE TABLE setup.sessions (
    token_hash      bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    code_generation bigint NOT NULL,
    expires_at      timestamptz NOT NULL,
    created_at      timestamptz NOT NULL
);

CREATE TABLE setup.handover_tokens (
    token_hash   bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    session_hash bytea NOT NULL REFERENCES setup.sessions (token_hash) ON DELETE CASCADE,
    expires_at   timestamptz NOT NULL
);
CREATE INDEX handover_tokens_session ON setup.handover_tokens (session_hash);

CREATE TABLE setup.failures (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    bucket    text NOT NULL CHECK (octet_length(bucket) BETWEEN 1 AND 64),
    failed_at timestamptz NOT NULL
);
CREATE INDEX failures_bucket ON setup.failures (bucket, failed_at);
CREATE INDEX failures_at ON setup.failures (failed_at);

CREATE SCHEMA egg_index;

CREATE TABLE egg_index.sources (
    id             text PRIMARY KEY CHECK (id ~ '^eis_[0-9a-z]{26}$'),
    name           text NOT NULL UNIQUE CHECK (char_length(name) BETWEEN 1 AND 64),
    url            text NOT NULL UNIQUE CHECK (octet_length(url) BETWEEN 9 AND 2048),
    enabled        boolean NOT NULL,
    state          text NOT NULL DEFAULT 'never_fetched'
                   CHECK (state IN ('never_fetched', 'signed', 'unsigned', 'expired', 'invalid', 'unreachable')),
    error_code     text CHECK (error_code IS NULL OR error_code ~ '^[a-z][a-z0-9_]{0,63}$'),
    fetched_at     timestamptz,
    -- The last accepted index: its entries, whether it verified with the
    -- built-in release keys, and its issued_at/expires_at. issued_at is the
    -- high-water mark: an older index is refused (D2, D38(13)).
    entries        jsonb CHECK (entries IS NULL OR jsonb_typeof(entries) = 'array'),
    signed         boolean NOT NULL DEFAULT false,
    issued_at      timestamptz,
    expires_at     timestamptz,
    created_at     timestamptz NOT NULL
);

INSERT INTO egg_index.sources (id, name, url, enabled, created_at)
VALUES ('eis_01m8cgah5cepx81wx0begrj196', 'Halvo', 'https://eggs.halvo.invalid/index.json', true, now());

-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.event_subjects DROP CONSTRAINT event_subjects_subject_type_check;
    ALTER TABLE activity.event_subjects ADD CONSTRAINT event_subjects_subject_type_check
        CHECK (subject_type IN ('server', 'user', 'backup', 'allocation', 'subuser', 'schedule', 'task', 'database', 'database_host',
                                'node', 'egg', 'backup_target', 'webhook', 'api_key',
                                'passkey', 'ssh_key', 'identity', 'identity_provider', 'session', 'role',
                                'transfer', 'transfer_batch', 'mount', 'update_run', 'egg_index_source'));
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- The activity subject-type CHECK stays widened (append-only activity,
-- SPEC-0008 D46), as in 00070, 00090 and 00091.
DROP SCHEMA egg_index CASCADE;
DROP SCHEMA setup CASCADE;

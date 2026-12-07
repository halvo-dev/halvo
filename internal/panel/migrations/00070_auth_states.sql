-- Login states, purpose-bound tickets and the MFA policy stamp (SPEC-0009
-- D1, D38–D41, D45, D55, D62, D75, D84, D85; TASK-0081; S-03, S-10).
--
-- Expand only (01 §4): every new column has a default or is nullable, so
-- the previous release keeps inserting sessions after a rollback (its
-- inserts get the defaults: a password session without remember, policy
-- stamp 0, no public ID). The new code assigns a missing public ID on the
-- next use of a session and re-evaluates a stamp that differs from
-- auth.policy (D40). The previous release only ever reads
-- state = 'authenticated' sessions, so the new mfa_setup_required state
-- never reaches it.
--
-- auth.sessions:
--   - public_id is the ses_… ID of /api/client/account/sessions/{id}
--     (D85); it stays with a session across rotations (rotateSession,
--     D62), the cookie token and the row ID change.
--   - state gains mfa_setup_required (D1, D38).
--   - auth_method is the first factor that created the session (the
--     auth:login method, D28); remember the D55 lifetimes; policy_version
--     the auth.policy version the session's compliance was computed for
--     (D40).
--
-- auth.policy is the one-row policy version of D40/D84: auth.Service.
-- BumpPolicy increments it in the transaction of an auth.mfa_required
-- change; every session authentication compares its stamp with it.
--
-- auth.tickets are the purpose-bound tickets of D38, D45, D46, D63, D64:
-- a ticket of one purpose, session, user or auth_version is refused for
-- every other (challenge_invalid). Tokens are 256-bit random values of which
-- only the SHA-256 is stored; a sudo ticket has no token, it is bound to its
-- session (one per session). Single use is DELETE … RETURNING (D31). Lock
-- order (D31, D58): auth.users → auth.sessions → auth.tickets → the
-- revocation log head last.
--
-- activity.event_subjects.subject_type gains the SPEC-0009/0010 subject
-- types (D75), as DDL of halvo_activity_owner like 00066 (SPEC-0008 D55).

-- +goose Up
ALTER TABLE auth.sessions
    ADD COLUMN public_id text UNIQUE CHECK (public_id ~ '^ses_[0-9a-z]{26}$'),
    ADD COLUMN auth_method text NOT NULL DEFAULT 'password'
        CHECK (auth_method IN ('password', 'passkey', 'oidc', 'discord', 'github', 'steam', 'recovery')),
    ADD COLUMN remember boolean NOT NULL DEFAULT false,
    ADD COLUMN policy_version bigint NOT NULL DEFAULT 0 CHECK (policy_version >= 0);
ALTER TABLE auth.sessions DROP CONSTRAINT sessions_state_check;
ALTER TABLE auth.sessions ADD CONSTRAINT sessions_state_check
    CHECK (state IN ('authenticated', 'mfa_pending', 'mfa_setup_required'));

CREATE TABLE auth.policy (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version   bigint NOT NULL CHECK (version >= 1)
);
INSERT INTO auth.policy (singleton, version) VALUES (true, 1);

CREATE TABLE auth.tickets (
    id           text PRIMARY KEY CHECK (id ~ '^tkt_[0-9a-z]{26}$'),
    purpose      text NOT NULL CHECK (purpose IN ('sudo', 'first_factor', 'mfa_challenge', 'passkey_login', 'passkey_register',
                                                  'email_change', 'recovery_login', 'oauth_login', 'oauth_link', 'oauth_sudo', 'sudo_email')),
    user_id      text REFERENCES auth.users (id) ON DELETE CASCADE,
    session_id   bigint REFERENCES auth.sessions (id) ON DELETE CASCADE,
    auth_version bigint CHECK (auth_version >= 1),
    token_sha256 bytea UNIQUE CHECK (length(token_sha256) = 32),
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL CHECK (expires_at > created_at),
    CHECK (purpose <> 'sudo' OR (session_id IS NOT NULL AND user_id IS NOT NULL AND token_sha256 IS NULL)),
    CHECK (purpose = 'sudo' OR token_sha256 IS NOT NULL)
);
CREATE UNIQUE INDEX tickets_sudo_session ON auth.tickets (session_id) WHERE purpose = 'sudo';
CREATE INDEX tickets_session ON auth.tickets (session_id) WHERE session_id IS NOT NULL;
CREATE INDEX tickets_user ON auth.tickets (user_id, purpose);
CREATE INDEX tickets_expiry ON auth.tickets (expires_at);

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
                                'passkey', 'ssh_key', 'identity', 'identity_provider', 'session', 'role'));
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- The activity subject-type CHECK stays widened: activity is append-only
-- (SPEC-0008 D46), so events with the new subject types cannot be removed
-- and a narrowed CHECK would fail on them; the wider set is harmless to the
-- earlier release, and the Up step replaces the constraint again.
DROP TABLE auth.tickets;
DROP TABLE auth.policy;
DELETE FROM auth.sessions WHERE state = 'mfa_setup_required';
ALTER TABLE auth.sessions DROP CONSTRAINT sessions_state_check;
ALTER TABLE auth.sessions ADD CONSTRAINT sessions_state_check CHECK (state IN ('authenticated', 'mfa_pending'));
ALTER TABLE auth.sessions
    DROP COLUMN policy_version,
    DROP COLUMN remember,
    DROP COLUMN auth_method,
    DROP COLUMN public_id;

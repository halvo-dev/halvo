-- Passkeys: credentials and server-side WebAuthn challenges (SPEC-0009 D6,
-- D7, D9, D38, D47, D64; TASK-0082; T-B01, T-A02, S-09, S-13).
--
-- Expand only (01 §4): new tables and one nullable column, so the previous
-- release keeps working after a rollback (it never reads them).
--
-- auth.users.webauthn_handle is the opaque WebAuthn user handle of the
-- account (32 random bytes, never the usr_ ID): a discoverable credential
-- carries it as userHandle and the usernameless login finds the account by
-- it (D6). It is assigned at the first registration begin.
--
-- auth.passkeys: the credentials of a user (≤ 20, D6): credential ID,
-- COSE public key, sign count, transports, backup flags, AAGUID, name
-- (1–64 characters), created and last used. suspect marks a credential
-- whose sign count did not advance over a stored non-zero count (possible
-- clone, D47); a suspect credential is refused at every use. The sign count
-- and the backup state are updated only by a compare-and-set on the stored
-- count (UPDATE … WHERE sign_count = $stored, D47).
--
-- auth.webauthn_challenges: one begun ceremony (D47), 5 min, single use by
-- DELETE … RETURNING. It is bound to its purpose (login, second_factor,
-- sudo, register), the browser (SHA-256 of the __Host-halvo_wa cookie),
-- the RP ID and origin it was issued for and its user-verification
-- requirement (required for login, sudo and register; preferred only as a
-- second factor). Every purpose except the usernameless login is also
-- bound to the user, the session row (a rotated or deleted session takes
-- its challenges with it) and the user's auth_version, with at most one
-- open challenge per session and purpose (unique; a new begin replaces the
-- older one under the session or user row lock); a first-factor
-- registration hangs on its setup ticket (D38). session_data is the
-- library's session state (JSON, ≤ 4 KiB).
--
-- Lock order (D31, D58): auth.users → auth.sessions → auth.tickets → these
-- rows.

-- +goose Up
ALTER TABLE auth.users ADD COLUMN webauthn_handle bytea UNIQUE CHECK (webauthn_handle IS NULL OR length(webauthn_handle) = 32);

CREATE TABLE auth.passkeys (
    id              text PRIMARY KEY CHECK (id ~ '^pk_[0-9a-z]{26}$'),
    user_id         text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    credential_id   bytea NOT NULL UNIQUE CHECK (length(credential_id) BETWEEN 1 AND 1023),
    public_key      bytea NOT NULL CHECK (length(public_key) BETWEEN 1 AND 2048),
    sign_count      bigint NOT NULL CHECK (sign_count BETWEEN 0 AND 4294967295),
    transports      text[] NOT NULL DEFAULT '{}'
        CHECK (cardinality(transports) <= 8 AND transports <@ ARRAY['usb', 'nfc', 'ble', 'smart-card', 'hybrid', 'internal']::text[]),
    backup_eligible boolean NOT NULL,
    backup_state    boolean NOT NULL CHECK (backup_eligible OR NOT backup_state),
    aaguid          bytea NOT NULL CHECK (length(aaguid) = 16),
    name            text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    suspect         boolean NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL,
    last_used_at    timestamptz
);
CREATE INDEX passkeys_user ON auth.passkeys (user_id, created_at, id);

CREATE TABLE auth.webauthn_challenges (
    id                text PRIMARY KEY CHECK (id ~ '^wac_[0-9a-z]{26}$'),
    purpose           text NOT NULL CHECK (purpose IN ('login', 'second_factor', 'sudo', 'register')),
    user_id           text REFERENCES auth.users (id) ON DELETE CASCADE,
    session_id        bigint REFERENCES auth.sessions (id) ON DELETE CASCADE,
    ticket_id         text REFERENCES auth.tickets (id) ON DELETE CASCADE,
    browser_binding   bytea NOT NULL CHECK (length(browser_binding) = 32),
    auth_version      bigint CHECK (auth_version >= 1),
    rp_id             text NOT NULL CHECK (octet_length(rp_id) BETWEEN 1 AND 253),
    origin            text NOT NULL CHECK (octet_length(origin) BETWEEN 1 AND 2048),
    user_verification text NOT NULL CHECK (user_verification IN ('required', 'preferred')),
    session_data      bytea NOT NULL CHECK (octet_length(session_data) BETWEEN 1 AND 4096),
    created_at        timestamptz NOT NULL,
    expires_at        timestamptz NOT NULL CHECK (expires_at > created_at),
    CHECK ((purpose = 'login') = (user_id IS NULL)),
    CHECK ((purpose = 'login') = (session_id IS NULL)),
    CHECK ((purpose = 'login') = (auth_version IS NULL)),
    CHECK (ticket_id IS NULL OR purpose = 'register'),
    CHECK ((purpose = 'second_factor') = (user_verification = 'preferred'))
);
CREATE INDEX webauthn_challenges_expiry ON auth.webauthn_challenges (expires_at);
CREATE UNIQUE INDEX webauthn_challenges_session ON auth.webauthn_challenges (session_id, purpose) WHERE session_id IS NOT NULL;
CREATE INDEX webauthn_challenges_user ON auth.webauthn_challenges (user_id) WHERE user_id IS NOT NULL;

-- +goose Down
DROP TABLE auth.webauthn_challenges;
DROP TABLE auth.passkeys;
ALTER TABLE auth.users DROP COLUMN webauthn_handle;

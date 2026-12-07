-- Second factors: TOTP, recovery codes and email MFA (SPEC-0009 D2–D5, D7,
-- D53, D54, D64, D93, D95; TASK-0150; S-09, S-10, S-13).
--
-- Expand only (01 §4): new tables and one column with a default, so the
-- previous release keeps working after a rollback (it never reads them).
--
-- auth.users.email_verified (D93): an address counts as verified only after
-- a mailed link proved the mailbox (account-setup completion, password-reset
-- redeem; later the D46 email-change confirm, a verified IdP claim, or a
-- root marking it). No backfill. Email MFA and the sudo email code need it.
--
-- auth.totp_factors: one active TOTP factor per user. The 20-byte secret is
-- envelope-encrypted (keys.Seal, identity auth.totp/<user_id>); last_step
-- is the last accepted RFC 6238 time step, advanced only by a
-- compare-and-set (UPDATE … WHERE last_step < $step), so a step at or below
-- it is refused (replay protection, D2, D53, S-10).
--
-- auth.totp_enrollments: a pending, not yet active TOTP secret per user,
-- bound to the session that began it (its public ID, stable across
-- rotations) and its auth_version; the first-factor enrollment additionally
-- hangs on its setup ticket (purpose first_factor, D38), so it dies with it.
--
-- auth.email_mfa: email MFA enabled for the user (D5).
--
-- auth.one_time_tokens.mailed_to (D95): the address a setup or reset link
-- was mailed to; its redeem verifies the account's address only while it
-- is still exactly that one (tokens issued before 00071 have none and
-- verify nothing).
--
-- auth.recovery_codes: HMAC-SHA256(server key, user ID ‖ code) of each
-- recovery code (50 bits of entropy, D3, D95: keyed, so a copy of the table
-- cannot be searched offline without the master key); use is DELETE,
-- regeneration deletes and inserts under the user row lock (D53).
--
-- auth.email_codes: the open email code of a user and purpose (mfa, sudo,
-- setup), stored as HMAC-SHA256(server secret, user ID ‖ code), never in
-- plain text (D54); bound to the requesting session (public ID) and
-- auth_version; at most 5 attempts, then void (D5). One per user and
-- purpose: a resend replaces it under the user row lock (D53).
-- auth.email_code_sends counts the sends of the last 15 min per user
-- (≤ 3, D5).
--
-- auth.mfa_counters: the second-factor attempt delays per account and per
-- IP (/64 for IPv6), never global (D4, S-09). Account: from 5 failures a
-- delay of 30 s doubling up to 15 min, reset after a success or 1 h without
-- failure. IP: 20 failures per 10 min window.
--
-- Lock order (D31, D58): auth.users → auth.sessions → auth.tickets → these
-- rows.

-- +goose Up
ALTER TABLE auth.users ADD COLUMN email_verified boolean NOT NULL DEFAULT false;
ALTER TABLE auth.one_time_tokens ADD COLUMN mailed_to text CHECK (mailed_to IS NULL OR octet_length(mailed_to) <= 254);

CREATE TABLE auth.totp_factors (
    user_id         text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    secret_envelope bytea NOT NULL CHECK (octet_length(secret_envelope) <= 4096),
    last_step       bigint NOT NULL CHECK (last_step >= 0),
    created_at      timestamptz NOT NULL
);

CREATE TABLE auth.totp_enrollments (
    user_id           text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    session_public_id text NOT NULL CHECK (session_public_id ~ '^ses_[0-9a-z]{26}$'),
    auth_version      bigint NOT NULL CHECK (auth_version >= 1),
    ticket_id         text REFERENCES auth.tickets (id) ON DELETE CASCADE,
    secret_envelope   bytea NOT NULL CHECK (octet_length(secret_envelope) <= 4096),
    created_at        timestamptz NOT NULL,
    expires_at        timestamptz NOT NULL CHECK (expires_at > created_at)
);
CREATE INDEX totp_enrollments_expiry ON auth.totp_enrollments (expires_at);

CREATE TABLE auth.email_mfa (
    user_id    text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL
);

CREATE TABLE auth.recovery_codes (
    user_id    text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    code_hmac  bytea NOT NULL CHECK (length(code_hmac) = 32),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, code_hmac)
);

CREATE TABLE auth.email_codes (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id           text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    purpose           text NOT NULL CHECK (purpose IN ('mfa', 'sudo', 'setup')),
    session_public_id text NOT NULL CHECK (session_public_id ~ '^ses_[0-9a-z]{26}$'),
    auth_version      bigint NOT NULL CHECK (auth_version >= 1),
    ticket_id         text REFERENCES auth.tickets (id) ON DELETE CASCADE,
    code_hmac         bytea NOT NULL CHECK (length(code_hmac) = 32),
    attempts          integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 5),
    created_at        timestamptz NOT NULL,
    expires_at        timestamptz NOT NULL CHECK (expires_at > created_at),
    UNIQUE (user_id, purpose),
    CHECK (purpose <> 'setup' OR ticket_id IS NOT NULL)
);
CREATE INDEX email_codes_expiry ON auth.email_codes (expires_at);

CREATE TABLE auth.email_code_sends (
    user_id text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    sent_at timestamptz NOT NULL
);
CREATE INDEX email_code_sends_user ON auth.email_code_sends (user_id, sent_at);

CREATE TABLE auth.mfa_counters (
    key          bytea PRIMARY KEY CHECK (length(key) = 32),
    kind         text NOT NULL CHECK (kind IN ('user', 'ip')),
    failures     integer NOT NULL CHECK (failures >= 0),
    window_start timestamptz NOT NULL,
    last_failure timestamptz NOT NULL,
    locked_until timestamptz
);
CREATE INDEX mfa_counters_last_failure ON auth.mfa_counters (last_failure);

-- +goose Down
DROP TABLE auth.mfa_counters;
DROP TABLE auth.email_code_sends;
DROP TABLE auth.email_codes;
DROP TABLE auth.recovery_codes;
DROP TABLE auth.email_mfa;
DROP TABLE auth.totp_enrollments;
DROP TABLE auth.totp_factors;
ALTER TABLE auth.one_time_tokens DROP COLUMN mailed_to;
ALTER TABLE auth.users DROP COLUMN email_verified;

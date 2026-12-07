-- Account SSH keys and the key-only SFTP mode (SPEC-0009 D21, D22, D23,
-- D42, D72, D96; TASK-0151; T-A02, T-A03, S-03, S-07, S-12).
--
-- Expand only (01 §4): one new table and one new column with a default, so
-- the previous release keeps working after a rollback (it never reads
-- either; its preference upserts leave the column at its value or the
-- default).
--
-- auth.ssh_keys: the public keys a user logs in to SFTP with (≤ 50 per
-- user, D21). public_key is the SSH wire blob the parser accepted
-- (x/crypto/ssh, the type list of D21, RSA 2048–16384 bits); the line's
-- options and comment are never stored, only the user's name (1–64
-- characters). fingerprint is the SHA-256 fingerprint of the blob
-- (SHA256:<base64 without padding>), unique per user: the lookup key of an
-- SFTP key login (D22) and the duplicate refusal (409 ssh_key_exists).
-- The key ends with its user (ON DELETE CASCADE): an account deletion is a
-- hard delete of auth.users (D96), which also deletes the keys explicitly.
--
-- auth.account_preferences.sftp_password_login is the D23 key-only switch
-- (default true: password SFTP allowed). false makes the panel refuse
-- every password SFTP login of the user with invalid_credentials.
--
-- Lock order (D31, D58, D70; internal/panel/auth/rootguard.go): for an
-- SFTP key grant the node fence and the target server FOR SHARE first;
-- then auth.users rows (FOR UPDATE for a creation or removal, FOR SHARE
-- for a grant) → auth.account_preferences → auth.sessions (the removal's
-- rotation) → auth.ssh_keys → the revocation log head last. No SSH-key path
-- takes the login-method advisory lock: an SSH key is no panel login
-- method.

-- +goose Up
CREATE TABLE auth.ssh_keys (
    id          text PRIMARY KEY CHECK (id ~ '^sshk_[0-9a-z]{26}$'),
    user_id     text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    name        text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    key_type    text NOT NULL CHECK (key_type IN ('ssh-ed25519', 'ecdsa-sha2-nistp256', 'ecdsa-sha2-nistp384',
                                                  'ecdsa-sha2-nistp521', 'ssh-rsa', 'sk-ssh-ed25519@openssh.com',
                                                  'sk-ecdsa-sha2-nistp256@openssh.com')),
    public_key  bytea NOT NULL CHECK (octet_length(public_key) BETWEEN 1 AND 16384),
    fingerprint text NOT NULL CHECK (fingerprint ~ '^SHA256:[A-Za-z0-9+/]{43}$'),
    created_at  timestamptz NOT NULL,
    CONSTRAINT ssh_keys_user_fingerprint UNIQUE (user_id, fingerprint)
);
CREATE INDEX ssh_keys_user ON auth.ssh_keys (user_id, created_at, id);

ALTER TABLE auth.account_preferences ADD COLUMN sftp_password_login boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE auth.account_preferences DROP COLUMN sftp_password_login;
DROP TABLE auth.ssh_keys;

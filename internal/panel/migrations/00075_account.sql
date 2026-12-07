-- Profile, preferences, email-change tickets and account deletion
-- (SPEC-0009 D25, D26, D33, D46, D77, D80, D95, D96; TASK-0085; S-03,
-- S-13).
--
-- Expand only (01 §4): new tables, a nullable column with a CHECK that no
-- earlier row violates (the previous release never wrote email_change
-- tickets: the operation was a 501 stub) and two foreign keys that gain
-- ON DELETE CASCADE (no earlier release deletes users), so the previous
-- release keeps working after a rollback.
--
-- auth.account_preferences is the auth-owned profile row of a user (D25,
-- D77, D96): time zone, language, the typed display preferences and the
-- per-user security_notices mail toggle. A missing row or a NULL column is
-- the default: UTC, en, the instance's app.default_navigation and
-- app.default_console_font, font size 14, scrollback 5000, graph period 5
-- minutes; units NULL follows the instance's app.units. The mail module
-- reads language and security_notices through auth (Service.Language,
-- Service.SecurityNotices; TASK-0086), never this table.
--
-- auth.account_changes counts the rate-limited account changes under the
-- user row lock (exact sliding windows, not rate buckets): username
-- changes (3 per 30 days, D25) and email-change requests (3 per 24 h, D33).
--
-- auth.tickets.target_email is the address an email_change ticket was
-- mailed to (D46, D95): the confirmation sets exactly that address with
-- email_verified = true and only while the ticket's auth_version equals
-- the user's. The link token lives only in mail.auth_payloads (SPEC-0008
-- D35); the ticket stores its SHA-256 (token_sha256, 00070).
--
-- servers.idempotency_keys.caller_id and backups.downloads.user_id get ON
-- DELETE CASCADE (D96): an account deletion is a hard delete of
-- auth.users; a deleted caller's idempotency replays and a deleted user's
-- download rows are dead (their tokens die with RevokeUser). This is DDL
-- only; no statement here writes another module's rows. Every other
-- foreign key to auth.users already cascades, except servers.servers
-- .owner_id, which the account_owns_servers refusal guards (D26).
--
-- Lock order of the account transactions (D31, D58, D70;
-- internal/panel/auth/rootguard.go): the login-method advisory lock (the
-- deletion) → servers.servers of the user's memberships (the deletion,
-- FOR UPDATE, ascending, as every subuser transaction takes the server
-- before the user) → auth.users FOR UPDATE → auth.account_preferences →
-- auth.account_changes → auth.sessions → auth.tickets → auth.identities
-- → auth.api_keys → the revocation log head last.

-- +goose Up
CREATE TABLE auth.account_preferences (
    user_id              text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    timezone             text CHECK (timezone IS NULL OR timezone ~ '^[A-Za-z0-9_+/-]{1,64}$'),
    language             text CHECK (language IS NULL OR language IN ('en', 'de')),
    navigation           text CHECK (navigation IS NULL OR navigation IN ('sidebar', 'top')),
    console_font_family  text CHECK (console_font_family IS NULL OR
                                     console_font_family IN ('system', 'jetbrains_mono', 'fira_code', 'source_code_pro', 'ibm_plex_mono')),
    console_font_size    integer CHECK (console_font_size IS NULL OR console_font_size BETWEEN 10 AND 24),
    console_scrollback   integer CHECK (console_scrollback IS NULL OR console_scrollback BETWEEN 500 AND 100000),
    graph_period_minutes integer CHECK (graph_period_minutes IS NULL OR graph_period_minutes BETWEEN 1 AND 60),
    units                text CHECK (units IS NULL OR units IN ('binary', 'decimal')),
    security_notices     boolean NOT NULL DEFAULT true,
    updated_at           timestamptz NOT NULL
);

CREATE TABLE auth.account_changes (
    user_id    text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    kind       text NOT NULL CHECK (kind IN ('username', 'email_request')),
    created_at timestamptz NOT NULL
);
CREATE INDEX account_changes_user ON auth.account_changes (user_id, kind, created_at);
CREATE INDEX account_changes_created ON auth.account_changes (created_at);

ALTER TABLE auth.tickets
    ADD COLUMN target_email text CHECK (target_email IS NULL OR
                                        (octet_length(target_email) BETWEEN 3 AND 254 AND target_email = lower(target_email)));
ALTER TABLE auth.tickets ADD CONSTRAINT tickets_email_change_target
    CHECK (purpose <> 'email_change' OR (target_email IS NOT NULL AND user_id IS NOT NULL AND auth_version IS NOT NULL));

ALTER TABLE servers.idempotency_keys DROP CONSTRAINT idempotency_keys_caller_id_fkey;
ALTER TABLE servers.idempotency_keys ADD CONSTRAINT idempotency_keys_caller_id_fkey
    FOREIGN KEY (caller_id) REFERENCES auth.users (id) ON DELETE CASCADE;
ALTER TABLE backups.downloads DROP CONSTRAINT downloads_user_id_fkey;
ALTER TABLE backups.downloads ADD CONSTRAINT downloads_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES auth.users (id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE backups.downloads DROP CONSTRAINT downloads_user_id_fkey;
ALTER TABLE backups.downloads ADD CONSTRAINT downloads_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES auth.users (id);
ALTER TABLE servers.idempotency_keys DROP CONSTRAINT idempotency_keys_caller_id_fkey;
ALTER TABLE servers.idempotency_keys ADD CONSTRAINT idempotency_keys_caller_id_fkey
    FOREIGN KEY (caller_id) REFERENCES auth.users (id);
DELETE FROM auth.tickets WHERE purpose = 'email_change';
ALTER TABLE auth.tickets DROP CONSTRAINT tickets_email_change_target;
ALTER TABLE auth.tickets DROP COLUMN target_email;
DROP TABLE auth.account_changes;
DROP TABLE auth.account_preferences;

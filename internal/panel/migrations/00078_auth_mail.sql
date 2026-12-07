-- The SPEC-0009 auth mail templates (D52, D68, D77, D82, D96; TASK-0086).
--
-- Expand only (01 §4): the mail.outbox.template CHECK of 00066 gains the
-- seven D77 templates, and the generated lane column of 00068 puts the two
-- token-bearing ones in the reserved auth lane next to account_setup and
-- password_reset:
--
--   email_mfa_code        auth lane: the email MFA and sudo code (D5, D64);
--                         the code lives only in mail.auth_payloads (D54,
--                         D82), never in data, events, jobs or logs.
--   email_change_confirm  auth lane: the D46 confirmation link to the new
--                         address (token in mail.auth_payloads).
--   recovery_code_used, passkey_suspect, factor_added, factor_removed,
--   email_change_notice   notify lane: security notices without a token.
--
-- The previous release never writes the new templates and treats every
-- lane value it reads as before, so it keeps working after a rollback.
-- The per-user security_notices toggle is no column here: it lives in the
-- auth-owned auth.account_preferences row (00075, D96).
--
-- ALTER COLUMN … SET EXPRESSION needs PostgreSQL 17 (the panel runs 18);
-- it rewrites mail.outbox and its indexes (a bounded table: settled rows
-- are kept 30 days, D12).
-- +goose Up
ALTER TABLE mail.outbox DROP CONSTRAINT outbox_template_check;
ALTER TABLE mail.outbox ADD CONSTRAINT outbox_template_check CHECK (template IN (
    'account_setup', 'password_reset', 'password_changed', 'subuser_added', 'subuser_removed',
    'install_finished', 'reinstall_finished', 'backup_finished', 'restore_finished', 'test',
    'email_mfa_code', 'recovery_code_used', 'passkey_suspect', 'factor_added', 'factor_removed',
    'email_change_confirm', 'email_change_notice'));
ALTER TABLE mail.outbox ALTER COLUMN lane SET EXPRESSION AS (
    CASE WHEN template IN ('account_setup', 'password_reset', 'email_mfa_code', 'email_change_confirm') THEN 'auth' ELSE 'notify' END);

-- +goose Down
DELETE FROM mail.outbox WHERE template IN ('email_mfa_code', 'recovery_code_used', 'passkey_suspect', 'factor_added',
    'factor_removed', 'email_change_confirm', 'email_change_notice');
ALTER TABLE mail.outbox ALTER COLUMN lane SET EXPRESSION AS (
    CASE WHEN template IN ('account_setup', 'password_reset') THEN 'auth' ELSE 'notify' END);
ALTER TABLE mail.outbox DROP CONSTRAINT outbox_template_check;
ALTER TABLE mail.outbox ADD CONSTRAINT outbox_template_check CHECK (template IN (
    'account_setup', 'password_reset', 'password_changed', 'subuser_added', 'subuser_removed',
    'install_finished', 'reinstall_finished', 'backup_finished', 'restore_finished', 'test'));

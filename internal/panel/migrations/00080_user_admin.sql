-- User suspension (SPEC-0010 D9, D33, D47; SPEC-0009 D51; TASK-0155;
-- S-03).
--
-- Expand only (01 §4): two nullable columns and a CHECK that no earlier
-- row violates (every existing row has both NULL), so the previous release
-- keeps working after a rollback; it ignores the columns, and a suspended
-- user's sessions were deleted and auth_version bumped when the
-- suspension was written.
--
-- suspended_at is the instant of the suspension, suspended_by the actor
-- that wrote it: a user ID (usr_…), an application key ID (key_…) or
-- 'system' (the CLI, SPEC-0010 D41). No foreign key: the actor may be
-- deleted later, and the column is an audit aid beside the activity log
-- (admin:user.suspend), never an authorization input. auth.Admin is the
-- only writer (SPEC-0010 D33); the auth owner refuses a suspended user at
-- login, every session creator, session authentication, API keys,
-- credential issuance and SFTP grants and renewals (SPEC-0009 D51). The
-- root guard (SPEC-0010 D26, D50) counts only roots that are not
-- suspended; it needs no table (SPEC-0009 D65).

-- +goose Up
ALTER TABLE auth.users
    ADD COLUMN suspended_at timestamptz,
    ADD COLUMN suspended_by text,
    ADD CONSTRAINT users_suspension CHECK (
        (suspended_at IS NULL AND suspended_by IS NULL)
        OR (suspended_at IS NOT NULL AND suspended_by IS NOT NULL AND suspended_by ~ '^(system|usr_[0-9a-z]{26}|key_[0-9a-z]{26})$')
    );

-- +goose Down
ALTER TABLE auth.users DROP CONSTRAINT users_suspension;
ALTER TABLE auth.users DROP COLUMN suspended_by;
ALTER TABLE auth.users DROP COLUMN suspended_at;

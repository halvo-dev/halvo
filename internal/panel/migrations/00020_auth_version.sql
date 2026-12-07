-- auth_version on users and sessions (SPEC-0003 D28, D43, D45).
--
-- Expand only: both columns start at 1, the initial version of every user
-- and every session. Data-path tokens carry the session's auth_version as
-- av. Nothing bumps auth.users.auth_version before TASK-0024 (password
-- change), so the default is exact for every existing and new row. M1 code
-- that inserts without the columns keeps working (self-update rollback).

-- +goose Up
ALTER TABLE auth.users
    ADD COLUMN auth_version bigint NOT NULL DEFAULT 1 CHECK (auth_version >= 1);
ALTER TABLE auth.sessions
    ADD COLUMN auth_version bigint NOT NULL DEFAULT 1 CHECK (auth_version >= 1);

-- +goose Down
ALTER TABLE auth.sessions DROP COLUMN auth_version;
ALTER TABLE auth.users DROP COLUMN auth_version;

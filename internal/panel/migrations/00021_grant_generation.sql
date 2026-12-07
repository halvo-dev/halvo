-- grant_generation of servers and the password change time of users
-- (SPEC-0003 D28, D47, § Behavior 6.1).
--
-- Expand only: grant_generation starts at 1, the generation every
-- data-path token carried as gg before this migration (D45), so the default
-- is exact for every existing row. authz.RevokeServer increments it under
-- the server row lock. M1/M2 code that inserts servers without the column
-- keeps working (self-update rollback).

-- +goose Up
ALTER TABLE servers.servers
    ADD COLUMN grant_generation bigint NOT NULL DEFAULT 1 CHECK (grant_generation >= 1);
ALTER TABLE auth.users
    ADD COLUMN password_changed_at timestamptz;

-- +goose Down
ALTER TABLE auth.users DROP COLUMN password_changed_at;
ALTER TABLE servers.servers DROP COLUMN grant_generation;

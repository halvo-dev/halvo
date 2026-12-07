-- SPEC-0007 D31/D39/D53: persistent external DDL, no network transaction.
-- +goose Up
-- UUIDv4's first 40 bits contain no fixed version/variant bits.
-- +goose StatementBegin
CREATE FUNCTION databases.new_prefix() RETURNS text LANGUAGE plpgsql VOLATILE AS $$
DECLARE n bigint := ('x' || left(replace(gen_random_uuid()::text,'-',''),10))::bit(40)::bigint;
DECLARE result text := '';
BEGIN
 FOR i IN 1..8 LOOP
  result := substr('abcdefghijklmnopqrstuvwxyz234567',(n & 31)::integer+1,1) || result;
  n := n >> 5;
 END LOOP;
 RETURN result;
END $$;
-- +goose StatementEnd
ALTER TABLE servers.servers ADD COLUMN database_limit integer NOT NULL DEFAULT 0 CHECK(database_limit BETWEEN 0 AND 100);
ALTER TABLE servers.servers ADD COLUMN db_prefix text NOT NULL DEFAULT databases.new_prefix() CHECK(db_prefix ~ '^[a-z2-7]{8}$');
CREATE UNIQUE INDEX servers_db_prefix ON servers.servers(db_prefix);
ALTER TABLE databases.databases ADD COLUMN user_owned boolean NOT NULL DEFAULT false;
ALTER TABLE databases.databases ADD COLUMN schema_owned boolean NOT NULL DEFAULT false;
ALTER TABLE databases.databases ADD COLUMN connection jsonb;
CREATE INDEX databases_server ON databases.databases(server_id);
CREATE TABLE databases.operations (
 id text PRIMARY KEY CHECK(id ~ '^dbo_[0-9a-z]{26}$'),
 -- Retain terminal operations after successful deletion for polling.
 database_id text NOT NULL,
 server_id text,
 kind text NOT NULL CHECK(kind IN ('create','rotate','delete')),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','running','unknown','succeeded','failed','canceled')),
 phase text NOT NULL DEFAULT 'none' CHECK(phase IN ('none','user_created','schema_created','granted','verified','altered','revoked','user_dropped','schema_dropped')),
 pending_password bytea,
 password_confirmed boolean NOT NULL DEFAULT false,
 host_credential_version bigint NOT NULL,
 engine text NOT NULL,
 version text NOT NULL,
 grant_escape text NOT NULL CHECK(grant_escape IN ('escaped','literal')),
 connection jsonb NOT NULL,
 -- A preflight records absence before the first CREATE. It does not by
 -- itself authorize cleanup: ownership requires subsequent read-back.
 preflight boolean NOT NULL DEFAULT false,
 user_intent boolean NOT NULL DEFAULT false,
 schema_intent boolean NOT NULL DEFAULT false,
 cleanup boolean NOT NULL DEFAULT false,
 lease_id text,
 attempt integer NOT NULL DEFAULT 0 CHECK(attempt BETWEEN 0 AND 1000),
 error_type text CHECK(error_type ~ '^urn:halvo:problem:[a-z][a-z0-9_]*$' AND length(error_type)<=191),
 next_attempt_at timestamptz,
 created_at timestamptz NOT NULL,
 finished_at timestamptz
);
CREATE UNIQUE INDEX database_operation_active ON databases.operations(database_id) WHERE state IN ('pending','running','unknown');
CREATE INDEX database_operations_due ON databases.operations(next_attempt_at,id) WHERE state IN ('pending','running','unknown');

-- +goose Down
DROP TABLE databases.operations;
ALTER TABLE databases.databases DROP COLUMN connection, DROP COLUMN schema_owned, DROP COLUMN user_owned;
DROP INDEX databases.databases_server;
ALTER TABLE servers.servers DROP COLUMN db_prefix, DROP COLUMN database_limit;
DROP FUNCTION databases.new_prefix();

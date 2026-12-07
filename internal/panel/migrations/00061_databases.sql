-- Database hosts and immutable credential pairs (SPEC-0007 D43).
-- +goose Up
CREATE SCHEMA databases;
CREATE TABLE databases.hosts (
 id text PRIMARY KEY,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 191),
 host text NOT NULL CHECK (char_length(host) BETWEEN 1 AND 253),
 port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
 display_address text NOT NULL,
 admin_user text NOT NULL CHECK (char_length(admin_user) BETWEEN 1 AND 32),
 credential_version bigint NOT NULL CHECK (credential_version > 0),
 max_databases integer CHECK (max_databases >= 0),
 tls_mode text NOT NULL CHECK (tls_mode IN ('verify_identity','verify_ca','required','disabled')),
 ca_pem text,
 allow_private_network boolean NOT NULL DEFAULT false,
 container_access jsonb NOT NULL DEFAULT '[]',
 engine text NOT NULL CHECK (engine IN ('mysql','mariadb')),
 version text NOT NULL CHECK (char_length(version) BETWEEN 1 AND 64),
 grant_escape text NOT NULL CHECK (grant_escape IN ('escaped','literal')),
 revision bigint NOT NULL DEFAULT 1,
 created_at timestamptz NOT NULL
);
CREATE TABLE databases.host_credentials (
 host_id text NOT NULL REFERENCES databases.hosts(id) ON DELETE CASCADE,
 version bigint NOT NULL CHECK (version > 0),
 admin_user text NOT NULL,
 password bytea NOT NULL,
 created_at timestamptz NOT NULL,
 PRIMARY KEY(host_id,version)
);
ALTER TABLE databases.hosts ADD CONSTRAINT hosts_current_credential
 FOREIGN KEY(id,credential_version) REFERENCES databases.host_credentials(host_id,version) DEFERRABLE INITIALLY DEFERRED;
CREATE TABLE databases.host_nodes (
 host_id text NOT NULL REFERENCES databases.hosts(id) ON DELETE CASCADE,
 node_id text NOT NULL REFERENCES infra.nodes(id),
 PRIMARY KEY(host_id,node_id)
);

-- The saga/API tasks extend the database tables; hosts can already protect
-- references created by those tasks, including orphaned cleanup references.
CREATE TABLE databases.databases (
 id text PRIMARY KEY,
 host_id text NOT NULL REFERENCES databases.hosts(id),
 server_id text REFERENCES servers.servers(id) ON DELETE SET NULL,
 schema text NOT NULL,
 username text NOT NULL,
 remote text NOT NULL DEFAULT '%',
 max_connections integer NOT NULL DEFAULT 0 CHECK (max_connections BETWEEN 0 AND 1000),
 state text NOT NULL CHECK (state IN ('creating','ready','rotating','deleting','failed','orphaned')),
 password bytea,
 host_credential_version bigint NOT NULL,
 error_type text,
 current_operation_id text,
 former_server_id text,
 former_server_name text,
 orphaned_at timestamptz,
 cleanup_attempts integer NOT NULL DEFAULT 0,
 last_cleanup_at timestamptz,
 created_at timestamptz NOT NULL,
 FOREIGN KEY(host_id,host_credential_version) REFERENCES databases.host_credentials(host_id,version),
 UNIQUE(host_id,schema), UNIQUE(host_id,username)
);
CREATE INDEX databases_host ON databases.databases(host_id);

-- +goose Down
DROP SCHEMA databases CASCADE;

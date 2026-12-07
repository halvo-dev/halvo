-- Servers: servers, commands (transactional outbox rows) and idempotency
-- keys (SPEC-0001 § Behavior 4–5, § Command lifecycle).

-- +goose Up
CREATE SCHEMA servers;

-- provisioning, runtime_state and last_command are separate (P-SRV-04, D2).
CREATE TABLE servers.servers (
    id                      text PRIMARY KEY,
    name                    text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    node_id                 text NOT NULL REFERENCES infra.nodes (id),
    owner_id                text NOT NULL REFERENCES auth.users (id),
    egg                     text NOT NULL CHECK (egg IN ('halvo-test-server')),
    memory_mib              integer NOT NULL CHECK (memory_mib BETWEEN 128 AND 65536),
    cpu_percent             integer NOT NULL CHECK (cpu_percent BETWEEN 10 AND 1600),
    disk_mib                integer NOT NULL CHECK (disk_mib BETWEEN 256 AND 1048576),
    generation              bigint NOT NULL CHECK (generation >= 1),
    provisioning            text NOT NULL CHECK (provisioning IN ('pending', 'ready', 'failed')),
    provisioning_error_code text,
    runtime_state           text NOT NULL CHECK (runtime_state IN ('unknown', 'offline', 'starting', 'running', 'stopping')),
    observed_generation     bigint NOT NULL CHECK (observed_generation >= 0),
    last_command_id         text,
    created_at              timestamptz NOT NULL,
    CHECK ((provisioning = 'failed') = (provisioning_error_code IS NOT NULL))
);
CREATE INDEX servers_node ON servers.servers (node_id);
CREATE INDEX servers_owner ON servers.servers (owner_id, id);

CREATE TABLE servers.commands (
    id                 text PRIMARY KEY,
    server_id          text NOT NULL REFERENCES servers.servers (id),
    node_id            text NOT NULL REFERENCES infra.nodes (id),
    action             text NOT NULL CHECK (action IN ('create', 'start', 'stop')),
    generation         bigint NOT NULL CHECK (generation >= 1),
    status             text NOT NULL CHECK (status IN ('pending', 'sent', 'accepted', 'succeeded', 'failed', 'expired')),
    error_code         text,
    -- Bounds delivery only (D18).
    expires_at         timestamptz NOT NULL,
    -- Set by CommandAccepted or a Hello entry.
    execution_deadline timestamptz,
    -- The node's Hello session that last listed the command as open (D25).
    open_hello_session bigint,
    created_at         timestamptz NOT NULL,
    sent_at            timestamptz,
    accepted_at        timestamptz,
    completed_at       timestamptz,
    CHECK ((status IN ('failed', 'expired')) = (error_code IS NOT NULL))
);
CREATE INDEX commands_server ON servers.commands (server_id);
CREATE INDEX commands_open ON servers.commands (status) WHERE status IN ('pending', 'sent', 'accepted');

ALTER TABLE servers.servers
    ADD CONSTRAINT servers_last_command FOREIGN KEY (last_command_id)
        REFERENCES servers.commands (id) DEFERRABLE INITIALLY DEFERRED;

-- Idempotency-Key per caller: the first response is replayed for the same
-- key and body.
CREATE TABLE servers.idempotency_keys (
    caller_id      text NOT NULL REFERENCES auth.users (id),
    key            text NOT NULL CHECK (octet_length(key) BETWEEN 1 AND 128),
    request_sha256 bytea NOT NULL CHECK (length(request_sha256) = 32),
    status         integer,
    response       bytea,
    created_at     timestamptz NOT NULL,
    PRIMARY KEY (caller_id, key)
);

-- +goose Down
DROP SCHEMA servers CASCADE;

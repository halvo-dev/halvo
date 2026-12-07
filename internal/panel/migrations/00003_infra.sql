-- Infra: nodes and enrollment tokens (SPEC-0001 § Behavior 3, D19).

-- +goose Up
CREATE SCHEMA infra;

CREATE TABLE infra.nodes (
    id               text PRIMARY KEY,
    name             text NOT NULL UNIQUE CHECK (char_length(name) BETWEEN 1 AND 64),
    public_url       text NOT NULL CHECK (octet_length(public_url) BETWEEN 1 AND 255),
    -- Ed25519 node public key; NULL until the first enrollment.
    public_key       bytea CHECK (public_key IS NULL OR length(public_key) = 32),
    -- 0 until the first enrollment; every enrollment increments it (D19).
    enrollment_epoch bigint NOT NULL CHECK (enrollment_epoch >= 0),
    enrolled_at      timestamptz,
    last_seen_at     timestamptz,
    -- Incremented on every Hello; open command observations are bound to
    -- the Hello session that listed them (D25).
    hello_session    bigint NOT NULL CHECK (hello_session >= 0),
    daemon_version   text CHECK (daemon_version IS NULL OR octet_length(daemon_version) <= 64),
    contract_version text CHECK (contract_version IS NULL OR octet_length(contract_version) <= 16),
    system_os        text,
    system_arch      text,
    system_kernel    text,
    docker_version   text,
    cpu_count        bigint,
    memory_bytes     bigint,
    created_at       timestamptz NOT NULL,
    CHECK ((public_key IS NULL) = (enrollment_epoch = 0)),
    CHECK ((enrolled_at IS NULL) = (enrollment_epoch = 0))
);

-- One-time enrollment tokens; only the SHA-256 is stored.
CREATE TABLE infra.enrollment_tokens (
    token_sha256   bytea PRIMARY KEY CHECK (length(token_sha256) = 32),
    node_id        text NOT NULL REFERENCES infra.nodes (id) ON DELETE CASCADE,
    created_at     timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    used_at        timestamptz,
    invalidated_at timestamptz
);
CREATE INDEX enrollment_tokens_node ON infra.enrollment_tokens (node_id);

-- +goose Down
DROP SCHEMA infra CASCADE;

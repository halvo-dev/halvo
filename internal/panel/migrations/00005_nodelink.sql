-- NodeLink: per-node event cursor and node assertion replay records
-- (SPEC-0001 § Events, § Node assertion; D19, D22).

-- +goose Up
CREATE SCHEMA nodelink;

-- The cursor (epoch, seq) of the last processed event per node.
CREATE TABLE nodelink.event_cursors (
    node_id text PRIMARY KEY REFERENCES infra.nodes (id) ON DELETE CASCADE,
    epoch   bigint NOT NULL CHECK (epoch >= 1),
    seq     bigint NOT NULL CHECK (seq >= 0)
);

-- Every accepted node assertion jti; the unique key makes a replay (also
-- a concurrent one) fail. Rows are kept until retain_until (exp + skew) and
-- pruned no earlier than exp + 60 s.
CREATE TABLE nodelink.assertion_jtis (
    node_id      text NOT NULL,
    jti          text NOT NULL CHECK (octet_length(jti) = 22),
    retain_until timestamptz NOT NULL,
    PRIMARY KEY (node_id, jti)
);
CREATE INDEX assertion_jtis_retain ON nodelink.assertion_jtis (retain_until);

-- +goose Down
DROP SCHEMA nodelink CASCADE;

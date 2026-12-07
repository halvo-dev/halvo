-- Node tags (SPEC-0014 D20, D21, D28; TASK-0136).
--
-- Expand only (01 §4): one new table. A tag is lowercase [a-z0-9-]{1,32};
-- at most 16 tags per node (enforced by updateNodeSettings under the node
-- row lock). Node lists filter by tags (AND) and server creation with
-- deploy picks among the nodes that carry every requested tag. The
-- previous release never reads the table and keeps working after a
-- rollback.

-- +goose Up
CREATE TABLE infra.node_tags (
    node_id text NOT NULL REFERENCES infra.nodes (id) ON DELETE CASCADE,
    tag     text NOT NULL CHECK (tag ~ '^[a-z0-9-]{1,32}$'),
    PRIMARY KEY (node_id, tag)
);
CREATE INDEX node_tags_tag ON infra.node_tags (tag, node_id);

-- +goose Down
DROP TABLE infra.node_tags;

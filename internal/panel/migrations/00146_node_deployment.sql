-- TASK-0685: how the daemon of a node is installed, as its last Hello reported
-- it. NULL: not reported (a daemon below NodeLink v1.13, or no Hello since the
-- enrollment).

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN deployment text CHECK (deployment IN ('native', 'image'));

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN deployment;

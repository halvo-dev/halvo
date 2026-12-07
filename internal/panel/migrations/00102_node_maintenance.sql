-- Node maintenance mode (SPEC-0014 D70, D71; TASK-0183).
--
-- Expand only (01 §4): one column with a default, so the previous release
-- (which never reads it) keeps working after a rollback. While it is true
-- the panel refuses the client operations of the node's servers that reach
-- the node with 409 node_maintenance; it is panel-only and never sent to
-- the node.

-- +goose Up
ALTER TABLE infra.nodes ADD COLUMN maintenance_mode boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE infra.nodes DROP COLUMN maintenance_mode;

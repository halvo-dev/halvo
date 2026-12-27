-- TASK-0537: display and lock flags of an allocation (TASK-0509). They are
-- panel-only: nothing of them is sent to the node.
--   show_port    the address shown to users includes the port.
--   is_locked    only an admin can take the allocation from its server.

-- +goose Up
ALTER TABLE infra.allocations
    ADD COLUMN show_port boolean NOT NULL DEFAULT true,
    ADD COLUMN is_locked boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE infra.allocations
    DROP COLUMN is_locked,
    DROP COLUMN show_port;

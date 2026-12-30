-- TASK-0725: whether the Docker of a node runs as root or rootless, as its last
-- Hello reported it. NULL: not reported (a daemon below NodeLink v1.13, or no
-- Hello since the enrollment).

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN docker_mode text CHECK (docker_mode IN ('root', 'rootless'));

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN docker_mode;

-- TASK-0675: the MTU of the Docker network the servers of a node share.
--   bridge_mtu  0 is Docker's default; any other value has the bounds of
--               NodeSettings.bridge_mtu in the API.
-- Existing nodes keep Docker's default.
--
-- Expand only: a new column with a constant default. The previous release
-- names its columns and ignores it.

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN bridge_mtu integer NOT NULL DEFAULT 0 CHECK (bridge_mtu = 0 OR bridge_mtu BETWEEN 1280 AND 65535);

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN bridge_mtu;

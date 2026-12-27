-- TASK-0580: the addresses of a node and its swap accounting (TASK-0512).
--   advertised_ips         addresses an admin added, in canonical text form.
--                          Panel-only: never sent to the node.
--   interface_addresses    the addresses of the node's interfaces, a list of
--                          {interface, address}; NULL: not reported.
--   swap_accounting        whether the kernel accounts swap per container;
--                          NULL: not reported.
-- The last two are the latest NodeRuntimeReport, so an offline node keeps
-- them over a panel restart.

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN advertised_ips text[] NOT NULL DEFAULT '{}' CHECK (cardinality(advertised_ips) <= 32),
    ADD COLUMN interface_addresses jsonb CHECK (interface_addresses IS NULL OR (jsonb_typeof(interface_addresses) = 'array' AND jsonb_array_length(interface_addresses) <= 64)),
    ADD COLUMN swap_accounting text CHECK (swap_accounting IN ('supported', 'unsupported'));

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN swap_accounting,
    DROP COLUMN interface_addresses,
    DROP COLUMN advertised_ips;

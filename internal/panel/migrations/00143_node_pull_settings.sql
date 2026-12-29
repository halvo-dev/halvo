-- SPEC-0014 D78: what the remote pulls of a node may reach, as an admin sets it
-- in the panel. pull_private_allowlist is a list of {host, ports} with at most
-- 32 entries; the entries are checked when they are saved and by the node again.
-- The defaults are those of the daemon: no private target, no http://, five
-- redirects.
-- Expand only (01 §4): columns the previous release never reads.

-- +goose Up
ALTER TABLE infra.nodes
 ADD COLUMN pull_private_allowlist jsonb NOT NULL DEFAULT '[]' CHECK (CASE WHEN jsonb_typeof(pull_private_allowlist) = 'array' THEN jsonb_array_length(pull_private_allowlist) <= 32 ELSE false END),
 ADD COLUMN pull_plain_http text NOT NULL DEFAULT 'off' CHECK (pull_plain_http IN ('off', 'private', 'all')),
 ADD COLUMN pull_max_redirects integer NOT NULL DEFAULT 5 CHECK (pull_max_redirects BETWEEN 0 AND 10);

-- +goose Down
ALTER TABLE infra.nodes DROP COLUMN pull_max_redirects, DROP COLUMN pull_plain_http, DROP COLUMN pull_private_allowlist;

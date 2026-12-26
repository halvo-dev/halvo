-- TASK-0536: the operator's fields of a node (TASK-0509). They are panel-only:
-- nothing of them is sent to the node.
--   public                        automatic placement may use the node.
--   cpu_capacity_percent          100 is one logical core; 0 uses the CPU the
--                                 node reports.
--   cpu_overallocation_percent    extra CPU allowance in percent of it.
--   sftp_alias                    the host shown in SFTP connection details
--                                 instead of the host of public_url.

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN description text CHECK (char_length(description) BETWEEN 1 AND 500),
    ADD COLUMN public boolean NOT NULL DEFAULT true,
    ADD COLUMN sftp_alias text CHECK (char_length(sftp_alias) BETWEEN 1 AND 253),
    ADD COLUMN cpu_capacity_percent integer NOT NULL DEFAULT 0 CHECK (cpu_capacity_percent BETWEEN 0 AND 25600),
    ADD COLUMN cpu_overallocation_percent integer NOT NULL DEFAULT 0 CHECK (cpu_overallocation_percent BETWEEN 0 AND 1000);

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN cpu_overallocation_percent,
    DROP COLUMN cpu_capacity_percent,
    DROP COLUMN sftp_alias,
    DROP COLUMN public,
    DROP COLUMN description;

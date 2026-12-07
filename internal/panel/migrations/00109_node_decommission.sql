-- SPEC-0006 D114, SPEC-0011 D50 (TASK-0218, audit F-02): decommissioning a
-- lost node. Expand only: a nullable column and widened checks, so a
-- rollback to the previous release keeps working on the same schema.
--   infra.nodes.decommissioned_at     set by the decommission, which fences
--                                     the node (epoch + 1, key removed);
--                                     cleared by the next enrollment, which
--                                     stores a new key.
--   infra.nodes key/epoch check       an enrolled node (epoch > 0) may have
--                                     no key only while decommissioned.
--   servers.transfer_cleanups.result  node_lost: the record of a
--                                     decommissioned node, done without its
--                                     node's answer.
-- +goose Up
ALTER TABLE infra.nodes ADD COLUMN decommissioned_at timestamptz;
-- +goose StatementBegin
DO $$
DECLARE c text;
BEGIN
    SELECT conname INTO STRICT c FROM pg_constraint
    WHERE conrelid = 'infra.nodes'::regclass AND contype = 'c'
      AND pg_get_constraintdef(oid) = 'CHECK (((public_key IS NULL) = (enrollment_epoch = 0)))';
    EXECUTE format('ALTER TABLE infra.nodes DROP CONSTRAINT %I', c);
END $$;
-- +goose StatementEnd
ALTER TABLE infra.nodes ADD CONSTRAINT nodes_key_epoch_check
    CHECK ((enrollment_epoch > 0 OR public_key IS NULL)
       AND (public_key IS NOT NULL OR enrollment_epoch = 0 OR decommissioned_at IS NOT NULL));
ALTER TABLE servers.transfer_cleanups DROP CONSTRAINT transfer_cleanups_result_check;
ALTER TABLE servers.transfer_cleanups ADD CONSTRAINT transfer_cleanups_result_check
    CHECK (result IN ('staging', 'published', 'unknown', 'node_lost'));

-- +goose Down
-- Production updates are forward-only; this inverse is for local
-- development and refuses while a decommissioned node has no key.
UPDATE servers.transfer_cleanups SET result = 'unknown' WHERE result = 'node_lost';
ALTER TABLE servers.transfer_cleanups DROP CONSTRAINT transfer_cleanups_result_check;
ALTER TABLE servers.transfer_cleanups ADD CONSTRAINT transfer_cleanups_result_check
    CHECK (result IN ('staging', 'published', 'unknown'));
ALTER TABLE infra.nodes DROP CONSTRAINT nodes_key_epoch_check;
ALTER TABLE infra.nodes ADD CONSTRAINT nodes_check CHECK ((public_key IS NULL) = (enrollment_epoch = 0));
ALTER TABLE infra.nodes DROP COLUMN decommissioned_at;

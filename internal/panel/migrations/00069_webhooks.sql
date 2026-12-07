-- SPEC-0008 D23, D42, D43, D52 (TASK-0071): webhook delivery columns on the
-- 00066 foundation tables. Only additive (D36): the lease of a claimed
-- attempt, the fixed error class of a failed or held delivery and the
-- masked endpoint snapshot the log keeps after its webhook is deleted.
-- +goose Up
ALTER TABLE webhooks.deliveries
    ADD COLUMN lease_id uuid,
    ADD COLUMN lease_expires_at timestamptz,
    ADD COLUMN error_type text CHECK (octet_length(error_type) <= 191 AND error_type ~ '^urn:halvo:problem:[a-z][a-z0-9_]*$'),
    ADD COLUMN endpoint_display text CHECK (octet_length(endpoint_display) <= 2048);
ALTER TABLE webhooks.deliveries
    ADD CONSTRAINT deliveries_lease CHECK ((state = 'sending') = (lease_id IS NOT NULL AND lease_expires_at IS NOT NULL));
CREATE INDEX deliveries_leased ON webhooks.deliveries (lease_expires_at, id) WHERE state = 'sending';
CREATE INDEX webhooks_global ON webhooks.webhooks (id) WHERE scope = 'global';
COMMENT ON COLUMN webhooks.webhooks.payload_template IS
    'D24 template source, stored verbatim as a JSON string (member order and formatting kept); NULL without a template';

-- +goose Down
COMMENT ON COLUMN webhooks.webhooks.payload_template IS NULL;
DROP INDEX webhooks.webhooks_global;
DROP INDEX webhooks.deliveries_leased;
ALTER TABLE webhooks.deliveries DROP CONSTRAINT deliveries_lease;
ALTER TABLE webhooks.deliveries
    DROP COLUMN endpoint_display,
    DROP COLUMN error_type,
    DROP COLUMN lease_expires_at,
    DROP COLUMN lease_id;

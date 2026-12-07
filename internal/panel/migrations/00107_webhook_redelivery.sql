-- SPEC-0008 D67 (TASK-0191): durable, caller-scoped redelivery calls.
-- Delivery IDs are snapshots rather than foreign keys: pruning a source must
-- neither delete a newer redelivery nor take delivery locks in reverse order.
-- +goose Up
CREATE TABLE webhooks.redelivery_calls (
    caller_id text NOT NULL,
    user_id text NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    key text NOT NULL CHECK (octet_length(key) BETWEEN 1 AND 128 AND key ~ '^[ -~]+$'),
    webhook_id text NOT NULL REFERENCES webhooks.webhooks(id) ON DELETE CASCADE,
    source_id text NOT NULL,
    delivery_id text NOT NULL,
    response jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (caller_id, key)
);
CREATE INDEX redelivery_calls_retention ON webhooks.redelivery_calls (created_at);

-- +goose Down
DROP TABLE webhooks.redelivery_calls;

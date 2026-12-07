-- SPEC-0008 D12, D29, D35, D41, D58, D63 (TASK-0070): mail delivery
-- columns, indexes and state on the outbox of 00066 (expand only).
--
-- Delivery claims one row per SMTP connection in a short transaction
-- (lease_id, lease_expires_at), sends outside any transaction and settles
-- in a new one that matches the lease (TASK-0069 re-check R1, D43 pattern).
-- lane separates auth mails (the reserved lane, D41) from notifications;
-- claims read the pending rows of one lane through outbox_claim in
-- next_attempt_at order (D63: no table scan). fair_key is the D41 fairness
-- key: the causing server, else the causing actor, else the recipient;
-- mail.fair_keys remembers when each key was last claimed, so a claim takes
-- the least recently served key within the head of its lane.
-- +goose Up
ALTER TABLE mail.outbox
    ADD COLUMN lease_id         uuid,
    ADD COLUMN lease_expires_at timestamptz,
    ADD COLUMN last_attempt_at  timestamptz,
    ADD COLUMN fair_key         text GENERATED ALWAYS AS (
        COALESCE('srv:' || cause_server_id, 'act:' || cause_actor_id, 'rcpt:' || lower(recipient_address))) STORED,
    ADD COLUMN lane             text GENERATED ALWAYS AS (
        CASE WHEN template IN ('account_setup', 'password_reset') THEN 'auth' ELSE 'notify' END) STORED;
ALTER TABLE mail.outbox ADD CONSTRAINT outbox_lease CHECK ((state = 'sending') = (lease_id IS NOT NULL AND lease_expires_at IS NOT NULL));

-- D63: the claim index; 00066's outbox_pending is superseded by it.
CREATE INDEX outbox_claim ON mail.outbox (lane, next_attempt_at, id) WHERE state = 'pending';
DROP INDEX mail.outbox_pending;
-- Leases that expired are released back to pending before a claim.
CREATE INDEX outbox_sending ON mail.outbox (lease_expires_at) WHERE state = 'sending';
-- D41 rate windows: claims of the last hour per recipient and per key.
CREATE INDEX outbox_recipient_window ON mail.outbox (lower(recipient_address), last_attempt_at) WHERE state IN ('sending', 'sent');
CREATE INDEX outbox_key_window ON mail.outbox (fair_key, last_attempt_at) WHERE state IN ('sending', 'sent');
-- Deferral of the held rows of a key or recipient over its limit.
CREATE INDEX outbox_pending_key ON mail.outbox (fair_key) WHERE state = 'pending';
CREATE INDEX outbox_pending_recipient ON mail.outbox (lower(recipient_address)) WHERE state = 'pending';
-- D12 retention: settled rows are kept 30 days.
CREATE INDEX outbox_settled ON mail.outbox (created_at) WHERE state IN ('sent', 'failed', 'canceled');

CREATE TABLE mail.fair_keys (
    fair_key        text PRIMARY KEY CHECK (octet_length(fair_key) <= 300),
    last_claimed_at timestamptz NOT NULL
);

-- D63: notification enqueues dropped because the outbox held 10 000
-- pending notifications, counted per fairness key.
CREATE TABLE mail.dropped (
    fair_key        text PRIMARY KEY CHECK (octet_length(fair_key) <= 300),
    dropped         bigint NOT NULL CHECK (dropped > 0),
    last_dropped_at timestamptz NOT NULL
);

-- D63: the instance's delivery status. A session-level failure pauses
-- delivery (paused_until, backoff 1 min up to 1 h) and records the failure
-- class for the admin settings view; a successful session or a settings
-- change (fingerprint) resumes it. Never holds credentials: detail is the
-- scrubbed SMTP reply, fingerprint a hash of the non-secret settings and
-- their last change time.
CREATE TABLE mail.delivery_status (
    singleton    boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    failures     integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    paused_until timestamptz,
    error_type   text CHECK (octet_length(error_type) <= 191),
    error_stage  text CHECK (octet_length(error_stage) <= 32),
    error_code   integer,
    detail       text CHECK (octet_length(detail) <= 1024),
    failed_at    timestamptz,
    fingerprint  bytea CHECK (length(fingerprint) = 32)
);
INSERT INTO mail.delivery_status (singleton) VALUES (true);

-- +goose Down
DROP TABLE mail.delivery_status;
DROP TABLE mail.dropped;
DROP TABLE mail.fair_keys;
DROP INDEX mail.outbox_settled;
DROP INDEX mail.outbox_pending_recipient;
DROP INDEX mail.outbox_pending_key;
DROP INDEX mail.outbox_key_window;
DROP INDEX mail.outbox_recipient_window;
DROP INDEX mail.outbox_sending;
CREATE INDEX outbox_pending ON mail.outbox (next_attempt_at, id) WHERE state = 'pending';
DROP INDEX mail.outbox_claim;
ALTER TABLE mail.outbox DROP CONSTRAINT outbox_lease;
ALTER TABLE mail.outbox DROP COLUMN lane, DROP COLUMN fair_key, DROP COLUMN last_attempt_at, DROP COLUMN lease_expires_at, DROP COLUMN lease_id;

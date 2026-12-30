-- TASK-0543: the state of the opt-in telemetry (SPEC-0010 D59). The switch is
-- the setting integrations.telemetry.enabled; this row holds what belongs to
-- one time of being switched on: the random instance ID, the random minute of
-- the day (UTC) of the sending and the time of the switch. All three are null
-- while telemetry is off. The last sending stays for the preview; it is stored
-- as failed before the request goes out, so a crash never shows a success.
-- Expand only (01 §4): a table the previous release never reads.
-- +goose Up
CREATE TABLE platform.telemetry (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    instance_id uuid,
    send_minute smallint CHECK (send_minute BETWEEN 0 AND 1439),
    enabled_at timestamptz,
    last_sent_at timestamptz,
    last_status text CHECK (last_status IN ('succeeded', 'failed')),
    CONSTRAINT telemetry_enabled_check CHECK (num_nulls(instance_id, send_minute, enabled_at) IN (0, 3)),
    CONSTRAINT telemetry_last_check CHECK (num_nulls(last_sent_at, last_status) IN (0, 2))
);

-- +goose Down
DROP TABLE platform.telemetry;

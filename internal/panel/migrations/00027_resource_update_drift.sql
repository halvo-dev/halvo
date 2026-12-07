-- SPEC-0004 TASK-0033 review M1: a late success for a resource update that
-- had already failed (command_lost) is reconciled by admission; when it no
-- longer fits, the update is recorded as drift: the node runs the applied
-- values (admission counts them, D54), the desired values stay, and the
-- server shows the drift until an operator resolves it with a new update.
-- Expand-only: one CHECK widens.

-- +goose Up
ALTER TABLE servers.resource_updates DROP CONSTRAINT resource_updates_state_check;
ALTER TABLE servers.resource_updates ADD CONSTRAINT resource_updates_state_check
    CHECK (state IN ('pending', 'uncertain', 'applied', 'failed', 'drift'));
-- resource_updates_check1 is 00025's unnamed (state = 'failed') = (error_code IS NOT NULL).
ALTER TABLE servers.resource_updates DROP CONSTRAINT resource_updates_check1;
ALTER TABLE servers.resource_updates ADD CONSTRAINT resource_updates_state_error
    CHECK ((state IN ('failed', 'drift')) = (error_code IS NOT NULL));

-- +goose Down
UPDATE servers.resource_updates SET state = 'failed' WHERE state = 'drift';
ALTER TABLE servers.resource_updates DROP CONSTRAINT resource_updates_state_error;
ALTER TABLE servers.resource_updates ADD CONSTRAINT resource_updates_check1
    CHECK ((state = 'failed') = (error_code IS NOT NULL));
ALTER TABLE servers.resource_updates DROP CONSTRAINT resource_updates_state_check;
ALTER TABLE servers.resource_updates ADD CONSTRAINT resource_updates_state_check
    CHECK (state IN ('pending', 'uncertain', 'applied', 'failed'));

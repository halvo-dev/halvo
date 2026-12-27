-- TASK-0570: the update check of eggs with a source URL.
--
--   update_checked_at  the last check, successful or not. The daily job
--                      takes the eggs with the oldest one first.
--   update_available   what the last successful check found; NULL before it.
--
-- Expand only: both columns are nullable without a default, so existing eggs
-- stay unchanged and an older panel, which never names them, keeps working.
-- +goose Up
ALTER TABLE eggs.eggs
    ADD COLUMN update_checked_at timestamptz,
    ADD COLUMN update_available boolean;

-- +goose Down
ALTER TABLE eggs.eggs
    DROP COLUMN update_available,
    DROP COLUMN update_checked_at;

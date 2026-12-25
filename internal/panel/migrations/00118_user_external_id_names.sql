-- TASK-0544: defaults keep existing accounts and older panel writes valid.
-- +goose Up
ALTER TABLE auth.users
    ADD COLUMN external_id text COLLATE "C"
        CHECK (char_length(external_id) BETWEEN 1 AND 64
               AND external_id ~ '^[.]*[A-Za-z0-9_:-][A-Za-z0-9._:-]*$'),
    ADD CONSTRAINT users_external_id UNIQUE (external_id),
    ADD COLUMN is_managed_externally boolean NOT NULL DEFAULT false,
    ADD COLUMN first_name text NOT NULL DEFAULT '' CHECK (char_length(first_name) <= 64),
    ADD COLUMN last_name text NOT NULL DEFAULT '' CHECK (char_length(last_name) <= 64);

-- +goose Down
ALTER TABLE auth.users
    DROP COLUMN last_name,
    DROP COLUMN first_name,
    DROP COLUMN is_managed_externally,
    DROP COLUMN external_id;

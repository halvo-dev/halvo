-- TASK-0614: API keys in the format of another panel (SPEC-0016 D5; T-A06,
-- S-13).
--
-- Expand only (01 §4). format is halvo for every existing key and for every
-- key that the previous release creates. identifier is the first 16 characters
-- of a key in another format, in clear: what a request is looked up by. A
-- native key keeps its lookup by prefix and has none here. For another format
-- prefix holds the 8 characters after the underscore of the identifier, so the
-- unique prefix makes the identifier unique too, and a list of the previous
-- release still shows which key it is.
--
-- After a rollback the previous release lists and deletes such keys, but they
-- open nothing: it looks a key up by a prefix it parsed from a halvo_ key and
-- compares the SHA-256 of all of it.

-- +goose Up
ALTER TABLE auth.api_keys
    ADD COLUMN format text NOT NULL DEFAULT 'halvo'
        CONSTRAINT api_keys_format_check CHECK (format IN ('halvo', 'pterodactyl', 'pelican')),
    ADD COLUMN identifier text,
    DROP CONSTRAINT api_keys_prefix_check,
    ADD CONSTRAINT api_keys_prefix_check
        CHECK (prefix ~ CASE format WHEN 'halvo' THEN '^[a-z2-7]{8}$' ELSE '^[A-Za-z0-9]{8}$' END),
    ADD CONSTRAINT api_keys_identifier_check
        CHECK (CASE format
                   WHEN 'halvo' THEN identifier IS NULL
                   ELSE identifier IS NOT NULL
                        AND identifier ~ '^(ptlc|ptla|pacc|papp)_[A-Za-z0-9]{11}$'
                        AND left(identifier, 5) = CASE format || ' ' || kind
                                WHEN 'pterodactyl account' THEN 'ptlc_'
                                WHEN 'pterodactyl application' THEN 'ptla_'
                                WHEN 'pelican account' THEN 'pacc_'
                                ELSE 'papp_' END
                        AND substr(identifier, 6, 8) = prefix
               END);
CREATE UNIQUE INDEX api_keys_identifier ON auth.api_keys (identifier) WHERE identifier IS NOT NULL;

-- +goose Down
-- A key in another format cannot be told apart without these columns, and it
-- works nowhere without them.
DELETE FROM auth.api_keys WHERE format <> 'halvo';
ALTER TABLE auth.api_keys
    DROP CONSTRAINT api_keys_identifier_check,
    DROP CONSTRAINT api_keys_prefix_check,
    DROP COLUMN identifier,
    DROP COLUMN format,
    ADD CONSTRAINT api_keys_prefix_check CHECK (prefix ~ '^[a-z2-7]{8}$');

-- SPEC-0012 D58: preserve enrollment identity and credential RP binding.
-- +goose Up
ALTER TABLE infra.nodes ADD COLUMN enrolled_panel_origin text NOT NULL DEFAULT '' CHECK (octet_length(enrolled_panel_origin) <= 255);
ALTER TABLE infra.nodes ADD COLUMN supports_panel_origins boolean NOT NULL DEFAULT false;
-- The accepted effective value is separate from the DB override and ENV.
-- Startup reconciles it under the same invariant lock as API changes.
CREATE TABLE platform.public_origin_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    origin text NOT NULL CHECK (octet_length(origin) BETWEEN 1 AND 255),
    previous_origin text NOT NULL DEFAULT '' CHECK (octet_length(previous_origin) <= 255)
);
CREATE TABLE infra.panel_origins (origin text PRIMARY KEY CHECK (octet_length(origin) BETWEEN 1 AND 255));
ALTER TABLE auth.passkeys ADD COLUMN rp_id text NOT NULL DEFAULT '' CHECK (octet_length(rp_id) <= 253);
-- Preserve the exact identity already pinned by legacy daemons; browser
-- origins are canonicalized separately. Startup fills environment-only installs.
UPDATE infra.nodes SET enrolled_panel_origin = (SELECT lower(split_part(value #>> '{}', '://', 1)) || '://' || rtrim(split_part(value #>> '{}', '://', 2), '/') FROM platform.settings WHERE key='app.public_url')
WHERE public_key IS NOT NULL AND EXISTS (SELECT 1 FROM platform.settings WHERE key='app.public_url');
UPDATE auth.passkeys SET rp_id = coalesce(lower(split_part(split_part(split_part((SELECT value #>> '{}' FROM platform.settings WHERE key='app.public_url'), '://', 2), '/', 1), ':', 1)), '');

-- +goose Down
DROP TABLE platform.public_origin_state;
ALTER TABLE auth.passkeys DROP COLUMN rp_id;
DROP TABLE infra.panel_origins;
ALTER TABLE infra.nodes DROP COLUMN supports_panel_origins;
ALTER TABLE infra.nodes DROP COLUMN enrolled_panel_origin;

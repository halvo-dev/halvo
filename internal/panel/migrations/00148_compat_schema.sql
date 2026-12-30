-- TASK-0527: the identifiers of the compatible API (SPEC-0016 D13 to D17;
-- T-A07).
--
-- Expand only (01 §4): a schema of its own, which no other module reads and an
-- earlier release ignores. Nothing refers to a table of another module, so an
-- entity can be deleted without this schema, and a job marks its row.
--
-- legacy_ids gives every entity the number that Pterodactyl and Pelican would
-- have given it. A number belongs to one entity for ever: a row is never
-- deleted, and retired_at says that the entity is gone. The integrations keep
-- these numbers, so a sequence never goes back. native_id is the ID of the
-- entity; the text of a tag for a location and a nest ('' for the nodes
-- without a tag); and egg ID, slash and name for a variable of an egg.
--
-- locations are the node tags that the compatible API created before a node
-- has them, with the text that only the other panels know.

-- +goose Up
CREATE SCHEMA compat;
CREATE TABLE compat.legacy_ids (
    kind       text NOT NULL CONSTRAINT legacy_ids_kind_check
                   CHECK (kind IN ('user', 'server', 'node', 'allocation', 'location', 'nest',
                                  'egg', 'egg_variable', 'database', 'database_host', 'schedule', 'task',
                                  'subuser', 'mount', 'role', 'webhook')),
    legacy_id  bigint NOT NULL CONSTRAINT legacy_ids_legacy_id_check CHECK (legacy_id > 0),
    native_id  text NOT NULL CONSTRAINT legacy_ids_native_id_check CHECK (octet_length(native_id) <= 1024),
    short_id   text CONSTRAINT legacy_ids_short_id_check
                   CHECK (CASE kind
                              WHEN 'server' THEN short_id IS NOT NULL AND short_id ~ '^[0-9a-f]{8}$'
                              WHEN 'database' THEN short_id IS NOT NULL AND short_id ~ '^[0-9a-z]{8}$'
                              ELSE short_id IS NULL END),
    created_at timestamptz NOT NULL,
    retired_at timestamptz,
    PRIMARY KEY (kind, legacy_id)
);
CREATE UNIQUE INDEX legacy_ids_native_id ON compat.legacy_ids (kind, native_id);
CREATE UNIQUE INDEX legacy_ids_short_id ON compat.legacy_ids (kind, short_id) WHERE short_id IS NOT NULL;

CREATE SEQUENCE compat.legacy_ids_user;
CREATE SEQUENCE compat.legacy_ids_server;
CREATE SEQUENCE compat.legacy_ids_node;
CREATE SEQUENCE compat.legacy_ids_allocation;
CREATE SEQUENCE compat.legacy_ids_location;
CREATE SEQUENCE compat.legacy_ids_nest;
CREATE SEQUENCE compat.legacy_ids_egg;
CREATE SEQUENCE compat.legacy_ids_egg_variable;
CREATE SEQUENCE compat.legacy_ids_database;
CREATE SEQUENCE compat.legacy_ids_database_host;
CREATE SEQUENCE compat.legacy_ids_schedule;
CREATE SEQUENCE compat.legacy_ids_task;
CREATE SEQUENCE compat.legacy_ids_subuser;
CREATE SEQUENCE compat.legacy_ids_mount;
CREATE SEQUENCE compat.legacy_ids_role;
CREATE SEQUENCE compat.legacy_ids_webhook;

CREATE TABLE compat.locations (
    tag        text PRIMARY KEY CONSTRAINT locations_tag_check CHECK (tag ~ '^[a-z0-9-]{1,32}$'),
    long       text CONSTRAINT locations_long_check CHECK (char_length(long) <= 191),
    created_at timestamptz NOT NULL
);

-- +goose Down
-- The numbers are lost: only for a database that no integration has used.
DROP SCHEMA compat CASCADE;

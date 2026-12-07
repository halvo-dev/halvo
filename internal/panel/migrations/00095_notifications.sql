-- In-app notifications and banners (SPEC-0013 D13, D14, D19, D30, D31(2);
-- P-UI-16; TASK-0123).
--
-- Expand only (01 §4): a new schema. The previous release never reads or
-- writes it and keeps working on this schema after a rollback.
--
--   notifications.notifications  D13, D30(3): one row per recipient: the
--                      kind and its catalog parameters (never rendered
--                      text), a relative SPA link without a token, and the
--                      server or node it concerns (pruned with it). At
--                      most 500 per user, 90 days retention. dedupe_key
--                      makes a direct system-state notification idempotent
--                      per user (one per update version, node outage, ...).
--   notifications.banners        D14, D31(2): the admin banners (at most 10,
--                      in list order). The contract's settings key banners
--                      is this table: platform.settings only takes dotted
--                      catalog keys, and a row per banner keeps its ID.
--   notifications.dismissals     D14, D31(2): per-user dismissals of a
--                      banner ID (bnr_… or system-<kind>[-<subject>]); no
--                      foreign key (system IDs have no row), removing an
--                      admin banner deletes its dismissals in the same
--                      transaction.

-- +goose Up
CREATE SCHEMA notifications;

CREATE TABLE notifications.notifications (
    id         text PRIMARY KEY CHECK (id ~ '^ntf_[0-9a-z]{26}$'),
    user_id    text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    kind       text NOT NULL CHECK (kind IN ('backup_failed', 'restore_finished', 'transfer_finished', 'transfer_failed',
                   'server_install_failed', 'update_available', 'node_outdated', 'node_offline', 'recovery_words_missing')),
    params     jsonb NOT NULL CHECK (jsonb_typeof(params) = 'object' AND octet_length(params::text) <= 2048),
    link       text CHECK (link IS NULL OR (octet_length(link) BETWEEN 1 AND 512 AND link ~ '^/')),
    server_id  text REFERENCES servers.servers (id) ON DELETE CASCADE,
    node_id    text REFERENCES infra.nodes (id) ON DELETE CASCADE,
    dedupe_key text CHECK (dedupe_key IS NULL OR octet_length(dedupe_key) BETWEEN 1 AND 160),
    created_at timestamptz NOT NULL,
    read_at    timestamptz
);
CREATE INDEX notifications_user ON notifications.notifications (user_id, created_at DESC, id DESC);
CREATE INDEX notifications_created ON notifications.notifications (created_at);
CREATE INDEX notifications_server ON notifications.notifications (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX notifications_node ON notifications.notifications (node_id) WHERE node_id IS NOT NULL;
CREATE UNIQUE INDEX notifications_dedupe ON notifications.notifications (user_id, dedupe_key) WHERE dedupe_key IS NOT NULL;

CREATE TABLE notifications.banners (
    id         text PRIMARY KEY CHECK (id ~ '^bnr_[0-9a-z]{26}$'),
    position   smallint NOT NULL CHECK (position BETWEEN 0 AND 9),
    text_en    text NOT NULL CHECK (char_length(text_en) BETWEEN 1 AND 500),
    text_de    text NOT NULL CHECK (char_length(text_de) BETWEEN 1 AND 500),
    severity   text NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    audience   text NOT NULL CHECK (audience IN ('all', 'admins')),
    starts_at  timestamptz,
    ends_at    timestamptz,
    updated_at timestamptz NOT NULL,
    CHECK (starts_at IS NULL OR ends_at IS NULL OR ends_at > starts_at)
);

CREATE TABLE notifications.dismissals (
    user_id      text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    banner_id    text NOT NULL CHECK (octet_length(banner_id) BETWEEN 8 AND 80),
    dismissed_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, banner_id)
);
CREATE INDEX dismissals_banner ON notifications.dismissals (banner_id);

-- +goose Down
DROP SCHEMA notifications CASCADE;

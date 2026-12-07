-- Admin-defined mounts (SPEC-0011 D15–D17, D19, D20, D32, D42, D47(5);
-- TASK-0106).
--
-- Expand only (01 §4): new tables and a CHECK that only gains a value. The
-- previous release never reads or writes a mount and keeps working on this
-- schema after a rollback (self-update, ADR-0022).
--
--   infra.mounts          D15: one row per mount. source_path is only
--                         stored; the panel never resolves it, every daemon
--                         re-validates it against its --mount-root
--                         allowlist (D16, S-12). target_path lies below
--                         /mnt/ (D32). The byte bounds mirror the API rules
--                         (D47(5)); the segment rules are the panel's.
--   infra.mount_nodes     D15: the nodes a mount is restricted to; none =
--                         every node.
--   infra.mount_eggs      D15: the eggs a mount is restricted to; none =
--                         every egg. No foreign key to eggs.eggs: deleting
--                         an egg keeps its ID here, so a mount restricted to
--                         deleted eggs fits no egg instead of every egg (a
--                         deletion never widens a restriction).
--   servers.server_mounts D15: the mounts enabled on a server, applied at
--                         its next start; enabled_by tells an admin
--                         assignment (setServerMounts) from a user toggle
--                         (setServerMount), so clearing user_mountable
--                         removes only the user-enabled rows.
--   activity.event_subjects D42: subject type mount, as DDL of
--                         halvo_activity_owner like 00066 (SPEC-0008 D55).

-- +goose Up
CREATE TABLE infra.mounts (
    id             text PRIMARY KEY CHECK (id ~ '^mnt_[0-9a-z]{26}$'),
    name           text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    description    text NOT NULL DEFAULT '' CHECK (char_length(description) <= 512),
    source_path    text NOT NULL CHECK (octet_length(source_path) BETWEEN 2 AND 4096 AND left(source_path, 1) = '/'),
    target_path    text NOT NULL CHECK (octet_length(target_path) BETWEEN 6 AND 4096 AND left(target_path, 5) = '/mnt/'),
    read_only      boolean NOT NULL DEFAULT true,
    user_mountable boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL
);
CREATE UNIQUE INDEX mounts_name ON infra.mounts (name);

CREATE TABLE infra.mount_nodes (
    mount_id text NOT NULL REFERENCES infra.mounts (id) ON DELETE CASCADE,
    node_id  text NOT NULL REFERENCES infra.nodes (id),
    PRIMARY KEY (mount_id, node_id)
);
CREATE INDEX mount_nodes_node ON infra.mount_nodes (node_id);

CREATE TABLE infra.mount_eggs (
    mount_id text NOT NULL REFERENCES infra.mounts (id) ON DELETE CASCADE,
    egg_id   text NOT NULL CHECK (egg_id ~ '^egg_[0-9a-z]{26}$'),
    PRIMARY KEY (mount_id, egg_id)
);

CREATE TABLE servers.server_mounts (
    server_id  text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    mount_id   text NOT NULL REFERENCES infra.mounts (id) ON DELETE CASCADE,
    enabled_by text NOT NULL CHECK (enabled_by IN ('admin', 'user')),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (server_id, mount_id)
);
CREATE INDEX server_mounts_mount ON servers.server_mounts (mount_id);

-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.event_subjects DROP CONSTRAINT event_subjects_subject_type_check;
    ALTER TABLE activity.event_subjects ADD CONSTRAINT event_subjects_subject_type_check
        CHECK (subject_type IN ('server', 'user', 'backup', 'allocation', 'subuser', 'schedule', 'task', 'database', 'database_host',
                                'node', 'egg', 'backup_target', 'webhook', 'api_key',
                                'passkey', 'ssh_key', 'identity', 'identity_provider', 'session', 'role',
                                'transfer', 'transfer_batch', 'mount'));
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
-- The activity subject-type CHECK stays widened (append-only activity,
-- SPEC-0008 D46), as in 00070 and 00090.
DROP TABLE servers.server_mounts;
DROP TABLE infra.mount_eggs;
DROP TABLE infra.mount_nodes;
DROP TABLE infra.mounts;

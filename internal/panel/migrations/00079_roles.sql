-- Admin roles (SPEC-0010 D1, D4–D6, D24, D27, D30; TASK-0091; P-PERM-02,
-- T-A04, S-01, S-03, S-11).
--
-- Expand only (01 §4): two new tables, so the previous release keeps
-- working after a rollback (it never reads them; its root admins keep
-- every permission and nobody else holds an admin permission).
--
-- authz.roles: a named set of admin-scope keys grantable to admin_role
-- (stored as given, implied keys are expanded by authz when it computes
-- grants, § Permission implications) and the nodes it grants on: node_ids
-- NULL grants everywhere, including the node-independent resources; a set
-- of 1–256 node IDs grants only on those nodes' resources (D4, D27). The
-- node IDs carry no foreign key: a deleted node's ID grants on nothing, and
-- the node deletion never takes a role lock. A role never grants root
-- (P-PERM-01). Bounds (D1, D24): ≤ 100 roles per instance (counted under
-- the role-creation advisory lock), 64 keys and 256 nodes per role (checks
-- below), names unique.
--
-- authz.user_roles: the assignments; ≤ 20 per user (counted under the
-- user's row lock). An assignment ends with its user (ON DELETE CASCADE:
-- the account deletion of SPEC-0009 D96 is a hard delete); a role with
-- holders cannot be deleted (409 role_in_use, and RESTRICT below).
--
-- authz.Roles is the only writer of both tables. Lock order (SPEC-0009
-- D31, D58, D70; internal/panel/auth/rootguard.go): auth.users rows FOR
-- UPDATE (ascending ID: the actor or the key's creator, the target and
-- every holder of a changed role) → the role-creation advisory lock →
-- authz.roles rows (FOR UPDATE by updates and deletions, FOR SHARE by
-- assignments, ascending ID) → authz.user_roles → the revocation log head
-- last. No role path takes the root guard's login-method lock: a role is
-- neither a login method nor the root flag.

-- +goose Up
CREATE TABLE authz.roles (
    id          text PRIMARY KEY CHECK (id ~ '^rol_[0-9a-z]{26}$'),
    name        text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 1024),
    permissions text[] NOT NULL CHECK (cardinality(permissions) BETWEEN 1 AND 64),
    node_ids    text[] CHECK (node_ids IS NULL OR cardinality(node_ids) BETWEEN 1 AND 256),
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    CONSTRAINT roles_name UNIQUE (name)
);

CREATE TABLE authz.user_roles (
    user_id    text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    role_id    text NOT NULL REFERENCES authz.roles (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, role_id)
);
-- The holders of a role (revocation on change, user_count, role_in_use).
CREATE INDEX user_roles_role ON authz.user_roles (role_id, user_id);

-- +goose Down
DROP TABLE authz.user_roles;
DROP TABLE authz.roles;

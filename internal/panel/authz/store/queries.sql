-- name: LockHead :one
-- Every revocation takes the single head row FOR UPDATE first and holds it
-- until commit: seq order is commit order, a rollback consumes no seq (D42).
SELECT head FROM authz.revocation_log_head WHERE id FOR UPDATE;

-- name: SetHead :exec
UPDATE authz.revocation_log_head SET head = $1 WHERE id;

-- name: GetHead :one
SELECT head FROM authz.revocation_log_head WHERE id;

-- name: InsertUserEntry :exec
INSERT INTO authz.revocation_log (seq, kind, user_id, auth_version, created_at)
VALUES ($1, 'user', $2, $3, $4);

-- name: InsertServerEntry :exec
INSERT INTO authz.revocation_log (seq, kind, server_id, node_id, grant_generation, created_at)
VALUES ($1, 'server', $2, $3, $4, $5);

-- name: NodeEntries :many
-- The entries cursor < seq <= head that concern a node: every user entry and
-- the server entries of the node's servers, ascending (§ Behavior 6.4).
SELECT seq, kind, user_id, auth_version, server_id, grant_generation FROM authz.revocation_log
WHERE seq > sqlc.arg(cursor) AND seq <= sqlc.arg(head) AND (kind = 'user' OR node_id = sqlc.arg(node_id))
ORDER BY seq LIMIT sqlc.arg(max);

-- name: OldestSeq :one
-- The oldest retained seq; 0 when the log is empty.
SELECT coalesce(min(seq), 0)::bigint FROM authz.revocation_log;

-- name: GetEntry :one
SELECT seq, kind, user_id, auth_version, server_id, grant_generation FROM authz.revocation_log WHERE seq = $1;

-- name: PrunableSeqs :many
-- One batch of log rows older than the retention (7 days), oldest first.
SELECT seq FROM authz.revocation_log WHERE created_at < sqlc.arg(before) ORDER BY seq LIMIT sqlc.arg(max);

-- name: NodesOfSeqs :many
-- The nodes whose commands a prune batch deletes, in lock order.
SELECT DISTINCT node_id FROM authz.revocation_commands WHERE seq = ANY (sqlc.arg(seqs)::bigint[]) ORDER BY node_id;

-- name: DeleteCommandsOfSeqs :execrows
DELETE FROM authz.revocation_commands WHERE seq = ANY (sqlc.arg(seqs)::bigint[]);

-- name: DeleteEntries :execrows
DELETE FROM authz.revocation_log WHERE seq = ANY (sqlc.arg(seqs)::bigint[]);

-- name: InsertRevocationCommand :exec
INSERT INTO authz.revocation_commands (id, node_id, seq, status, expires_at, created_at)
VALUES ($1, $2, $3, 'pending', $4, $5);

-- name: GetRevocationCommand :one
SELECT c.id, c.node_id, c.seq, c.status, c.sent_at, c.expires_at, c.created_at,
       l.kind, l.user_id, l.auth_version, l.server_id, l.grant_generation
FROM authz.revocation_commands c JOIN authz.revocation_log l ON l.seq = c.seq
WHERE c.id = $1;

-- name: LockRevocationCommand :one
-- Locks the command only if it belongs to the node (S-04, lock order in
-- internal/panel/doc.go): another node's command is never row-locked.
SELECT id, status, error_code, execution_deadline FROM authz.revocation_commands
WHERE id = sqlc.arg(id) AND node_id = sqlc.arg(node_id) FOR UPDATE;

-- name: MarkRevocationSent :execrows
UPDATE authz.revocation_commands SET status = 'sent', sent_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status IN ('pending', 'sent');

-- name: MarkRevocationAccepted :exec
UPDATE authz.revocation_commands
SET status = 'accepted',
    execution_deadline = COALESCE(sqlc.narg(execution_deadline), execution_deadline),
    accepted_at = COALESCE(accepted_at, sqlc.arg(now))
WHERE id = sqlc.arg(id);

-- name: CompleteRevocation :exec
UPDATE authz.revocation_commands
SET status = sqlc.arg(status), error_code = sqlc.narg(error_code), completed_at = sqlc.arg(completed_at)
WHERE id = sqlc.arg(id);

-- name: ExpirableRevocations :many
SELECT id FROM authz.revocation_commands
WHERE status IN ('pending', 'sent') AND expires_at <= sqlc.arg(now) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: LostRevocations :many
SELECT id FROM authz.revocation_commands
WHERE status = 'accepted' AND execution_deadline IS NOT NULL AND execution_deadline <= sqlc.arg(cutoff)
  AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: RevocationCommandsOfSeq :many
SELECT id, node_id, status FROM authz.revocation_commands WHERE seq = $1 ORDER BY node_id;

-- name: ExpireRevocation :execrows
-- One statement on one row (outside the lock-order rule): a command not
-- accepted before expires_at is expired; harmless, catch-up delivers the
-- same seq (§ Behavior 6.2).
UPDATE authz.revocation_commands
SET status = 'expired', error_code = 'command_expired', completed_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status IN ('pending', 'sent') AND expires_at <= sqlc.arg(now);

-- name: LoseRevocation :execrows
-- An accepted command without result 60 s after its execution deadline.
UPDATE authz.revocation_commands
SET status = 'failed', error_code = 'command_lost', completed_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND status = 'accepted' AND execution_deadline <= sqlc.arg(cutoff);

-- Subusers (SPEC-0005 D15–D19, D22, D52, D54). authz.Subusers is the only
-- writer of authz.subusers. The reads below join servers.servers and
-- auth.users only to read (01 §4: no writes across module schemas).

-- name: LockSubuserServer :one
-- The server row FOR UPDATE, first in every subuser transaction (D37). The
-- caller normally holds it already; taking it again in the same
-- transaction is a no-op and keeps the S-11 count serialized even if a
-- caller forgot it.
SELECT owner_id, node_id, name FROM servers.servers WHERE id = $1 FOR UPDATE;

-- name: SubuserGrant :one
-- The stored permissions of a user on a server (the grant model, D15).
SELECT permissions FROM authz.subusers WHERE server_id = $1 AND user_id = $2;

-- name: CountSubusers :one
SELECT count(*) FROM authz.subusers WHERE server_id = $1;

-- name: InsertSubuser :one
-- 0 rows when the user is already a subuser of the server (409 conflict).
INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $5)
ON CONFLICT (server_id, user_id) DO NOTHING
RETURNING id, created_at, updated_at;

-- name: LockSubuser :one
-- One membership of the server, locked; a membership ID of another server
-- finds nothing (D21).
SELECT s.id, s.user_id, s.permissions, s.created_at, s.updated_at, u.email
FROM authz.subusers s JOIN auth.users u ON u.id = s.user_id
WHERE s.id = sqlc.arg(id) AND s.server_id = sqlc.arg(server_id)
FOR UPDATE OF s;

-- name: UpdateSubuserPermissions :one
UPDATE authz.subusers SET permissions = sqlc.arg(permissions), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND server_id = sqlc.arg(server_id)
RETURNING updated_at;

-- name: DeleteSubuser :execrows
DELETE FROM authz.subusers WHERE id = $1 AND server_id = $2;

-- name: DeleteSubuserOfUser :execrows
DELETE FROM authz.subusers WHERE server_id = $1 AND user_id = $2;

-- name: ListSubusers :many
-- The memberships of a server ordered by email (≤ 50 exist, D18).
SELECT s.id, s.user_id, s.permissions, s.created_at, s.updated_at, u.email
FROM authz.subusers s JOIN auth.users u ON u.id = s.user_id
WHERE s.server_id = $1
ORDER BY u.email, s.id
LIMIT 50;

-- name: SubuserServerIDs :many
-- One keyset page of the servers a user is a subuser of (D22).
SELECT server_id FROM authz.subusers
WHERE user_id = sqlc.arg(user_id) AND server_id > sqlc.arg(after)
ORDER BY server_id LIMIT sqlc.arg(max);

-- name: SubuserMembershipID :one
SELECT id FROM authz.subusers WHERE server_id = $1 AND user_id = $2;

-- name: SubuserMembershipIDs :many
-- SubuserMembershipID of one user on several servers (TASK-0228).
SELECT server_id, id FROM authz.subusers WHERE user_id = sqlc.arg(user_id) AND server_id = ANY (sqlc.arg(server_ids)::text[]);

-- name: NodeSubuserIDs :many
-- One keyset page of the users with a membership on a server of the node
-- (D54); memberships on other nodes' servers are never read.
SELECT DISTINCT s.user_id FROM authz.subusers s
JOIN servers.servers v ON v.id = s.server_id
WHERE v.node_id = sqlc.arg(node_id) AND s.user_id > sqlc.arg(after)
ORDER BY s.user_id LIMIT sqlc.arg(max);

-- Account deletion (SPEC-0009 D26, D96; TASK-0085). The servers are read
-- and locked only (01 §4); the memberships are authz's own rows.

-- name: LockUserMembershipServers :many
-- The servers the user is a subuser of, FOR UPDATE in ascending ID order
-- (a server row before the user row, as in every subuser transaction).
SELECT v.id FROM servers.servers v JOIN authz.subusers s ON s.server_id = v.id
WHERE s.user_id = $1 ORDER BY v.id FOR UPDATE OF v;

-- name: UserMembershipServers :many
SELECT server_id FROM authz.subusers WHERE user_id = $1 ORDER BY server_id;

-- name: UserOwnsServers :one
SELECT EXISTS (SELECT 1 FROM servers.servers WHERE owner_id = $1)::boolean;

-- name: UserExportServers :many
-- The account export (TASK-0148 FT-P1): the servers the user owns and the
-- memberships the user holds, newest first, at most max rows.
SELECT x.server_id::text AS server_id, x.name::text AS name, x.role::text AS role,
       x.permissions::text[] AS permissions, x.created_at::timestamptz AS created_at
FROM (
    SELECT v.id AS server_id, v.name, 'owner' AS role, '{}'::text[] AS permissions, v.created_at
    FROM servers.servers v WHERE v.owner_id = sqlc.arg(user_id)
    UNION ALL
    SELECT v.id, v.name, 'subuser', s.permissions, s.created_at
    FROM authz.subusers s JOIN servers.servers v ON v.id = s.server_id
    WHERE s.user_id = sqlc.arg(user_id)
) x
ORDER BY x.created_at DESC, x.server_id
LIMIT sqlc.arg(max);

-- name: DeleteUserSubusers :many
-- The user's memberships on the locked servers.
DELETE FROM authz.subusers WHERE user_id = sqlc.arg(user_id) AND server_id = ANY (sqlc.arg(server_ids)::text[])
RETURNING server_id;

-- Admin roles (SPEC-0010 D1, D4–D6, D24, D27; TASK-0091). authz.Roles is
-- the only writer of authz.roles and authz.user_roles; the lock order is in
-- 00079_roles.sql. auth.users, infra.nodes and servers.servers are read
-- only (01 §4).

-- name: UserRoleGrants :many
-- The roles a user holds with their stored keys and nodes (the grant
-- model, D27).
SELECT r.id, r.permissions, r.node_ids
FROM authz.user_roles ur JOIN authz.roles r ON r.id = ur.role_id
WHERE ur.user_id = $1
ORDER BY r.id;

-- name: CountRoles :one
SELECT count(*) FROM authz.roles;

-- name: InsertRole :one
-- 0 rows when the name is taken (409 conflict).
INSERT INTO authz.roles (id, name, description, permissions, node_ids, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(description), sqlc.arg(permissions), sqlc.narg(node_ids), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (name) DO NOTHING
RETURNING created_at;

-- name: GetRole :one
SELECT r.id, r.name, r.description, r.permissions, r.node_ids, r.created_at, r.updated_at,
       (SELECT count(*) FROM authz.user_roles ur WHERE ur.role_id = r.id)::bigint AS user_count
FROM authz.roles r WHERE r.id = $1;

-- name: ListRoles :many
-- One keyset page in name order (≤ 100 roles exist, D24); an empty
-- after_id starts at the first.
SELECT r.id, r.name, r.description, r.permissions, r.node_ids, r.created_at, r.updated_at,
       (SELECT count(*) FROM authz.user_roles ur WHERE ur.role_id = r.id)::bigint AS user_count
FROM authz.roles r
WHERE sqlc.arg(after_id)::text = '' OR (r.name, r.id) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::text)
ORDER BY r.name, r.id
LIMIT sqlc.arg(max);

-- name: RoleName :one
SELECT name FROM authz.roles WHERE id = $1;

-- name: LockRole :one
-- A role FOR UPDATE (update, delete), after the holders' user rows.
SELECT id, name, description, permissions, node_ids, created_at FROM authz.roles WHERE id = $1 FOR UPDATE;

-- name: LockRolesForShare :many
-- The roles of an assignment change FOR SHARE in ascending ID order, after
-- the user rows; an update or deletion of one of them waits.
SELECT id, name, permissions, node_ids FROM authz.roles
WHERE id = ANY (sqlc.arg(ids)::text[]) ORDER BY id FOR SHARE;

-- name: RoleHolders :many
-- The users holding a role, ascending.
SELECT user_id FROM authz.user_roles WHERE role_id = $1 ORDER BY user_id;

-- name: UpdateRole :one
UPDATE authz.roles
SET name = sqlc.arg(name), description = sqlc.arg(description), permissions = sqlc.arg(permissions),
    node_ids = sqlc.narg(node_ids), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
RETURNING created_at;

-- name: DeleteRole :execrows
DELETE FROM authz.roles WHERE id = $1;

-- name: UserRoles :many
-- A user's roles in name order (≤ 20, D24).
SELECT r.id, r.name FROM authz.user_roles ur JOIN authz.roles r ON r.id = ur.role_id
WHERE ur.user_id = $1 ORDER BY r.name, r.id;

-- name: UserRoleIDs :many
SELECT role_id FROM authz.user_roles WHERE user_id = $1 ORDER BY role_id;

-- name: InsertUserRole :exec
INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, $3);

-- name: DeleteUserRole :execrows
DELETE FROM authz.user_roles WHERE user_id = $1 AND role_id = $2;

-- name: ExistingNodes :many
-- The node IDs of the set that exist (a role names only existing nodes).
SELECT id FROM infra.nodes WHERE id = ANY (sqlc.arg(ids)::text[]) ORDER BY id;

-- name: UserServerNodes :many
-- The nodes of the servers a user owns or is a subuser of: their
-- server-scope access counts in the dominance rule (SPEC-0010 D52).
SELECT DISTINCT v.node_id FROM servers.servers v
WHERE v.owner_id = sqlc.arg(user_id)
   OR EXISTS (SELECT 1 FROM authz.subusers s WHERE s.server_id = v.id AND s.user_id = sqlc.arg(user_id))
ORDER BY v.node_id;

-- name: RoleHolderIDs :many
-- Every user holding at least one admin role (auth.Admin's
-- AdminsWithoutFactor, TASK-0155, SPEC-0010 D50).
SELECT DISTINCT user_id FROM authz.user_roles ORDER BY user_id;

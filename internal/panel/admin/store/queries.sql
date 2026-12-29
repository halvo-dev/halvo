-- Queries of the admin module (SPEC-0010, TASK-0092). The module owns the
-- branding rows; every other table is read only: auth.* and authz.* are
-- written by their owners alone (D33; the seam test in
-- internal/panel/admin/seam_test.go refuses any write here).

-- name: GetBranding :one
SELECT asset, png, sha256, width, height, updated_at FROM platform.branding WHERE asset = $1;

-- name: UpsertBranding :exec
INSERT INTO platform.branding (asset, png, sha256, width, height, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (asset) DO UPDATE SET png = excluded.png, sha256 = excluded.sha256,
    width = excluded.width, height = excluded.height, updated_at = excluded.updated_at;

-- name: DeleteBranding :execrows
DELETE FROM platform.branding WHERE asset = $1;

-- name: GetAdminUser :one
-- One user as admins see it (D8); never a credential column. The language and
-- the time zone are NULL until the user or an admin chose one (TASK-0693).
SELECT u.id, u.username, u.email, u.email_verified, u.root_admin, u.suspended_at, u.setup_pending,
       (u.password_hash IS NOT NULL)::boolean AS has_password, u.created_at,
       u.external_id, u.is_managed_externally, u.first_name, u.last_name, p.language, p.timezone
FROM auth.users u LEFT JOIN auth.account_preferences p ON p.user_id = u.id
WHERE u.id = sqlc.narg(id) OR u.external_id = sqlc.narg(external_id);

-- name: ListAdminUsers :many
-- One keyset page of the user directory with the D8 filters: prefix match
-- on username or email (LIKE-escaped by the caller), suspension, root flag
-- and role, ordered by ID.
SELECT u.id, u.username, u.email, u.root_admin, u.setup_pending, (u.suspended_at IS NOT NULL)::boolean AS suspended, u.created_at
FROM auth.users u
WHERE (sqlc.arg(prefix)::text = '' OR u.username LIKE sqlc.arg(prefix) || '%' ESCAPE '\'
       OR u.email LIKE sqlc.arg(prefix) || '%' ESCAPE '\')
  AND (sqlc.narg(suspended)::boolean IS NULL OR (u.suspended_at IS NOT NULL) = sqlc.narg(suspended)::boolean)
  AND (sqlc.narg(root_admin)::boolean IS NULL OR u.root_admin = sqlc.narg(root_admin)::boolean)
  AND (sqlc.narg(role_id)::text IS NULL OR EXISTS (
        SELECT 1 FROM authz.user_roles ur WHERE ur.user_id = u.id AND ur.role_id = sqlc.narg(role_id)::text))
  AND u.id > sqlc.arg(after)
ORDER BY u.id LIMIT sqlc.arg(max);

-- name: RolesOfUsers :many
-- The roles of a page of users, per user in name order (≤ 20 each, D24).
SELECT ur.user_id, r.id, r.name FROM authz.user_roles ur JOIN authz.roles r ON r.id = ur.role_id
WHERE ur.user_id = ANY(sqlc.arg(user_ids)::text[])
ORDER BY ur.user_id, r.name, r.id;

-- name: FindUserID :one
-- The account a CLI argument names: its email or its username (both
-- unique and stored lowercase).
SELECT id FROM auth.users WHERE email = sqlc.arg(identifier) OR username = sqlc.arg(identifier) ORDER BY id LIMIT 1;

-- name: RolesByID :many
-- The permissions and nodes of roles (the updateAdminUser precheck of the
-- D5 grant rule; authz.Roles decides again under its locks).
SELECT id, permissions, node_ids FROM authz.roles WHERE id = ANY(sqlc.arg(ids)::text[]);

-- name: IdentifierTaken :one
-- Whether another account uses the email or the username.
SELECT EXISTS (SELECT 1 FROM auth.users WHERE id <> sqlc.arg(id)
    AND (email = sqlc.arg(identifier) OR username = sqlc.arg(identifier)))::boolean;

-- name: OtherActiveRoots :one
-- The root admins other than id that are not suspended (the precheck of
-- the root guard; auth.RootGuard decides under its lock).
SELECT count(*) FROM auth.users WHERE root_admin AND suspended_at IS NULL AND id <> sqlc.arg(id);

-- TASK-0544

-- name: UserExternalIDTaken :one
SELECT EXISTS (SELECT 1 FROM auth.users WHERE external_id = sqlc.arg(external_id)
               AND id <> sqlc.arg(id))::boolean;

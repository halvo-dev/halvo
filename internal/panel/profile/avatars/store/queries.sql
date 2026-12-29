-- Queries of the avatars (SPEC-0009 D102, D104; TASK-0548). The module writes
-- profile.avatars alone; auth.users, servers.servers and authz.subusers are
-- read only.

-- name: VisibleUsers :many
-- The users among user_ids and avatar_ids whose picture the viewer may see.
-- This is the one place of the rule, for the picture and for every address of
-- it: everybody for an admin (everybody), else the viewer and who shares a
-- server with them, its owner and its subusers; with a server_id only that
-- server. A subuser stays hidden until they signed in after they were added to
-- that server: a picture must not tell that an added email address already had
-- an account (SPEC-0005 D17, D52).
WITH shared AS (
    SELECT s.id, s.owner_id FROM servers.servers s
    WHERE (sqlc.narg(server_id)::text IS NULL OR s.id = sqlc.narg(server_id)::text)
      AND (s.owner_id = sqlc.arg(viewer_id)::text
        OR s.id IN (SELECT m.server_id FROM authz.subusers m WHERE m.user_id = sqlc.arg(viewer_id)::text)))
SELECT u.id, u.avatar_id, u.username, u.email, a.version
FROM auth.users u LEFT JOIN profile.avatars a ON a.user_id = u.id
WHERE (u.id = ANY(sqlc.arg(user_ids)::text[]) OR u.avatar_id = ANY(sqlc.arg(avatar_ids)::text[]))
  AND (sqlc.arg(everybody)::boolean OR u.id = sqlc.arg(viewer_id)::text 
    OR u.id IN (SELECT owner_id FROM shared)
    OR EXISTS (SELECT 1 FROM shared JOIN authz.subusers m ON m.server_id = shared.id
        WHERE m.user_id = u.id AND m.created_at < u.last_sign_in_at));

-- name: UsersWithAvatar :many
-- Which of the users have an uploaded picture.
SELECT user_id FROM profile.avatars WHERE user_id = ANY(sqlc.arg(user_ids)::text[]);

-- name: GetAvatar :one
SELECT png, sha256, width, height, updated_at FROM profile.avatars WHERE user_id = $1;

-- name: PutAvatar :one
-- Stores the picture and returns the avatar ID of its user.
WITH put AS (
    INSERT INTO profile.avatars (user_id, png, sha256, width, height, version, updated_at)
    VALUES ($1, $2, $3, $4, $5, $6, $7)
    ON CONFLICT (user_id) DO UPDATE SET png = excluded.png, sha256 = excluded.sha256, width = excluded.width,
        height = excluded.height, version = excluded.version, updated_at = excluded.updated_at
    RETURNING user_id)
SELECT u.avatar_id FROM auth.users u JOIN put ON put.user_id = u.id;

-- name: DeleteAvatar :execrows
DELETE FROM profile.avatars WHERE user_id = $1;

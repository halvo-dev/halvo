-- Queries of the link tokens module (schema linktokens, SPEC-0016 D27).

-- A row counts until it expires, in every state: the node may hold its link
-- that long.
-- name: CountLinkTokens :one
SELECT (SELECT count(*) FROM linktokens.link_tokens s WHERE s.server_id = sqlc.arg(server_id) AND s.expires_at > sqlc.arg(now)) AS server,
       (SELECT count(*) FROM linktokens.link_tokens m WHERE m.server_id = sqlc.arg(server_id) AND m.user_id = sqlc.arg(user_id) AND m.expires_at > sqlc.arg(now)) AS of_member,
       (SELECT count(*) FROM linktokens.link_tokens u WHERE u.user_id = sqlc.arg(user_id) AND u.expires_at > sqlc.arg(now)) AS of_user,
       (SELECT count(*) FROM linktokens.link_tokens o WHERE o.owner_id = sqlc.arg(owner_id) AND o.node_id = sqlc.arg(node_id) AND o.expires_at > sqlc.arg(now)) AS of_owner;

-- name: InsertLinkToken :exec
INSERT INTO linktokens.link_tokens (command_id, token_sha256, node_id, epoch, server_id, user_id, owner_id, operation, path, replace,
    backup_id, download_jti, auth_version, grant_generation, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16);

-- name: GetLinkToken :one
SELECT * FROM linktokens.link_tokens WHERE command_id = $1;

-- name: LinkTokenState :one
SELECT state, error_code FROM linktokens.link_tokens WHERE command_id = $1;

-- A row that is locked is being ended; the message of a node never waits for
-- it.
-- name: SettleLinkToken :execrows
UPDATE linktokens.link_tokens
SET state = CASE WHEN sqlc.narg(error_code)::text IS NULL THEN 'active' ELSE 'refused' END, error_code = sqlc.narg(error_code)
WHERE command_id = (SELECT t.command_id FROM linktokens.link_tokens t
    WHERE t.command_id = sqlc.arg(command_id) AND t.node_id = sqlc.arg(node_id) AND t.epoch = sqlc.arg(epoch) AND t.state = 'pending'
    FOR UPDATE SKIP LOCKED);

-- name: EndLinkToken :exec
UPDATE linktokens.link_tokens SET state = 'ended' WHERE command_id = $1 AND state IN ('pending', 'active');

-- name: PruneLinkTokens :execrows
DELETE FROM linktokens.link_tokens WHERE command_id IN (
    SELECT t.command_id FROM linktokens.link_tokens t WHERE t.expires_at <= sqlc.arg(now) FOR UPDATE SKIP LOCKED);

-- name: HasLinkToken :one
SELECT EXISTS (SELECT 1 FROM linktokens.link_tokens WHERE command_id = $1 AND node_id = $2 AND epoch = $3);

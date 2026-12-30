-- Queries of the compat module (SPEC-0016 D13 to D17, TASK-0527) on its own
-- schema. The job that finds entities without a number reads the ID columns of
-- the other modules (identity/entities.go).

-- name: AssignLegacyIDs :exec
-- The next numbers for entities that have none, in the order of the input. A
-- native ID that got one meanwhile, and a short ID that is taken, are left
-- out; the caller reads what there is.
INSERT INTO compat.legacy_ids (kind, legacy_id, native_id, short_id, created_at)
SELECT sqlc.arg(kind)::text, nextval(('compat.legacy_ids_' || sqlc.arg(kind)::text)::regclass), o.native_id, nullif(o.short_id, ''), sqlc.arg(created_at)::timestamptz
FROM (SELECT unnest(sqlc.arg(native_ids)::text[]) AS native_id, unnest(sqlc.arg(short_ids)::text[]) AS short_id,
             generate_subscripts(sqlc.arg(native_ids)::text[], 1) AS position) o
WHERE NOT EXISTS (SELECT 1 FROM compat.legacy_ids l WHERE l.kind = sqlc.arg(kind)::text AND l.native_id = o.native_id)
ORDER BY o.position
ON CONFLICT DO NOTHING;

-- name: LegacyIDsOf :many
SELECT native_id, legacy_id, short_id, created_at, (retired_at IS NOT NULL)::boolean AS retired FROM compat.legacy_ids
WHERE kind = sqlc.arg(kind) AND native_id = ANY(sqlc.arg(native_ids)::text[]);

-- name: NativeIDsOf :many
SELECT legacy_id, native_id FROM compat.legacy_ids
WHERE kind = sqlc.arg(kind) AND legacy_id = ANY(sqlc.arg(legacy_ids)::bigint[]) AND retired_at IS NULL;

-- name: NativeIDOfShortID :one
SELECT native_id FROM compat.legacy_ids WHERE kind = $1 AND short_id = $2 AND retired_at IS NULL;

-- name: RetireLegacyIDs :exec
UPDATE compat.legacy_ids SET retired_at = sqlc.arg(now)
WHERE kind = sqlc.arg(kind) AND native_id = ANY(sqlc.arg(native_ids)::text[]) AND retired_at IS NULL;

-- name: ReviveLegacyIDs :exec
-- A tag or a variable of an egg that is there again has its number back (D16).
UPDATE compat.legacy_ids SET retired_at = NULL
WHERE kind = sqlc.arg(kind) AND native_id = ANY(sqlc.arg(native_ids)::text[]) AND retired_at IS NOT NULL;

-- name: RetireLocationForGood :exec
-- The number that a tag had before another location took its name.
UPDATE compat.legacy_ids SET native_id = native_id || '#' || legacy_id, retired_at = coalesce(retired_at, sqlc.arg(now))
WHERE kind = 'location' AND native_id = sqlc.arg(tag);

-- name: RenameLocationID :execrows
UPDATE compat.legacy_ids SET native_id = sqlc.arg(new_tag), retired_at = NULL WHERE kind = 'location' AND native_id = sqlc.arg(old_tag);

-- name: ListLocations :many
SELECT tag, long, created_at FROM compat.locations ORDER BY tag COLLATE "C";

-- name: UpsertLocation :exec
INSERT INTO compat.locations (tag, long, created_at) VALUES ($1, $2, $3) ON CONFLICT (tag) DO UPDATE SET long = excluded.long;

-- name: ImportLocation :exec
-- The long name of a location that the panel has already stays.
INSERT INTO compat.locations (tag, long, created_at) VALUES ($1, $2, $3) ON CONFLICT (tag) DO NOTHING;

-- name: LocationCreated :one
SELECT EXISTS (SELECT 1 FROM compat.locations WHERE tag = $1);

-- name: LocationHasNumber :one
SELECT EXISTS (SELECT 1 FROM compat.legacy_ids
               WHERE kind = 'location' AND native_id = sqlc.arg(tag)::text AND legacy_id = sqlc.arg(number)::bigint AND retired_at IS NULL);

-- name: DeleteLocation :exec
DELETE FROM compat.locations WHERE tag = $1;

-- name: LockLegacyIDs :exec
-- An import lets nothing assign a number while it runs.
LOCK TABLE compat.legacy_ids, compat.locations IN SHARE ROW EXCLUSIVE MODE;

-- name: ExportLegacyIDs :many
SELECT kind, legacy_id, native_id, short_id, created_at, retired_at FROM compat.legacy_ids ORDER BY kind, legacy_id;

-- name: ImportLegacyID :exec
INSERT INTO compat.legacy_ids (kind, legacy_id, native_id, short_id, created_at, retired_at) VALUES ($1, $2, $3, $4, $5, $6);

-- name: AdvanceLegacyIDs :exec
-- The next number of a kind is above every number it ever had, also the
-- retired ones, and never below what the sequence would give now.
SELECT setval(s.sequence, greatest((SELECT max(l.legacy_id) + 1 FROM compat.legacy_ids l WHERE l.kind = sqlc.arg(kind)::text), nextval(s.sequence)), false)
FROM (SELECT ('compat.legacy_ids_' || sqlc.arg(kind)::text)::regclass AS sequence) s;

-- name: LockWebsocketTickets :exec
-- A key gets its tickets for a server one after the other, or requests at the
-- same time would leave more of them than one alone (SPEC-0016 D28).
SELECT pg_advisory_xact_lock(hashtextextended('compat.websocket_tickets:' || sqlc.arg(key_id)::text || ':' || sqlc.arg(server_id)::text, 0));

-- name: DeleteExpiredWebsocketTickets :execrows
-- Those that another request deletes at the moment are left to it.
DELETE FROM compat.websocket_tickets WHERE token_sha256 IN (
    SELECT t.token_sha256 FROM compat.websocket_tickets t WHERE t.expires_at <= sqlc.arg(now) ORDER BY t.expires_at LIMIT sqlc.arg(max)::bigint FOR UPDATE SKIP LOCKED);

-- name: InsertWebsocketTicket :exec
INSERT INTO compat.websocket_tickets (token_sha256, key_id, user_id, server_id, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, $6);

-- name: DeleteOldestWebsocketTickets :exec
-- What a key has for a server beyond the newest ones.
DELETE FROM compat.websocket_tickets WHERE token_sha256 IN (
    SELECT t.token_sha256 FROM compat.websocket_tickets t
    WHERE t.key_id = sqlc.arg(key_id) AND t.server_id = sqlc.arg(server_id) AND t.expires_at > sqlc.arg(now)
    ORDER BY t.created_at DESC, t.token_sha256 OFFSET sqlc.arg(keep));

-- name: UseWebsocketTicket :one
-- One statement looks a ticket up, checks its end and deletes it, so it opens
-- one connection however many ask at the same time.
DELETE FROM compat.websocket_tickets WHERE token_sha256 = sqlc.arg(token_sha256) AND expires_at > sqlc.arg(now)
RETURNING key_id, user_id, server_id, expires_at;

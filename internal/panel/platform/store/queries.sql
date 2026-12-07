-- name: InsertDataKey :exec
INSERT INTO platform.data_keys (id, class, wrapped, created_at)
VALUES ($1, $2, $3, $4);

-- name: GetDataKey :one
SELECT id, class, wrapped FROM platform.data_keys WHERE id = $1;

-- name: CountEncryptedRecords :one
-- Every row that needs the master key to be read.
SELECT (SELECT count(*) FROM platform.data_keys)::bigint AS n;

-- name: InsertSigningKey :execrows
INSERT INTO platform.signing_keys (kid, slot, public_key, private_key_ciphertext, data_key_id, created_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (slot) DO NOTHING;

-- name: GetSigningKey :one
SELECT k.kid, k.public_key, k.private_key_ciphertext, k.data_key_id, d.wrapped
FROM platform.signing_keys k
JOIN platform.data_keys d ON d.id = k.data_key_id
WHERE k.slot = $1;

-- name: HitRateCounter :one
-- Fixed window per key: a hit in a new window resets the count.
INSERT INTO platform.rate_counters AS c (key, window_start, count)
VALUES (sqlc.arg(key), sqlc.arg(window_start), 1)
ON CONFLICT (key) DO UPDATE SET
    count = CASE WHEN c.window_start = EXCLUDED.window_start THEN c.count + 1 ELSE 1 END,
    window_start = EXCLUDED.window_start
RETURNING count;

-- name: PruneRateCounters :execrows
DELETE FROM platform.rate_counters WHERE window_start < $1;

-- name: EnsureRateBucket :exec
-- A new bucket starts full.
INSERT INTO platform.rate_buckets (key, tokens, refilled_at)
VALUES (sqlc.arg(key), sqlc.arg(burst), sqlc.arg(now))
ON CONFLICT (key) DO NOTHING;

-- name: LockRateBucket :one
SELECT tokens, refilled_at FROM platform.rate_buckets WHERE key = $1 FOR UPDATE;

-- name: SetRateBucket :exec
UPDATE platform.rate_buckets SET tokens = $2, refilled_at = $3 WHERE key = $1;

-- name: PruneRateBuckets :execrows
-- A bucket untouched this long is full again; dropping it changes nothing.
DELETE FROM platform.rate_buckets WHERE refilled_at <= $1;

-- name: ListSettings :many
-- SPEC-0008 D20: the stored overrides; secret values stay ciphertext.
SELECT key, value, (ciphertext IS NOT NULL)::boolean AS secret_set FROM platform.settings ORDER BY key;

-- name: GetSetting :one
SELECT value, ciphertext FROM platform.settings WHERE key = $1;

-- name: LockSettings :many
SELECT key, value, ciphertext FROM platform.settings WHERE key = ANY(sqlc.arg(keys)::text[]) ORDER BY key FOR UPDATE;

-- name: UpsertSettingValue :exec
INSERT INTO platform.settings (key, value, ciphertext, updated_at, updated_by)
VALUES (sqlc.arg(key), sqlc.arg(value)::jsonb, NULL, sqlc.arg(now), sqlc.narg(updated_by))
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, ciphertext = NULL, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by;

-- name: UpsertSettingSecret :exec
INSERT INTO platform.settings (key, value, ciphertext, updated_at, updated_by)
VALUES (sqlc.arg(key), NULL, sqlc.arg(ciphertext), sqlc.arg(now), sqlc.narg(updated_by))
ON CONFLICT (key) DO UPDATE SET value = NULL, ciphertext = EXCLUDED.ciphertext, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by;

-- name: DeleteSetting :execrows
DELETE FROM platform.settings WHERE key = $1;

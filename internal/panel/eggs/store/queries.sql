-- name: InsertEgg :exec
INSERT INTO eggs.eggs (id, version, definition, source_format, source_uuid, source_update_url, source_sha256,
                       source_definition_sha256, source_imported_at, created_at, updated_at)
VALUES (sqlc.arg(id), 1, sqlc.arg(definition), sqlc.narg(source_format), sqlc.narg(source_uuid),
        sqlc.narg(source_update_url), sqlc.narg(source_sha256), sqlc.narg(source_definition_sha256),
        sqlc.narg(source_imported_at), sqlc.arg(now), sqlc.arg(now));

-- name: InsertTestServerEgg :execrows
-- The migrated test-server egg (D30): inserted once, on demand.
INSERT INTO eggs.eggs (id, version, definition, created_at, updated_at)
VALUES (sqlc.arg(id), 1, sqlc.arg(definition), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (id) DO NOTHING;

-- name: GetEgg :one
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at
FROM eggs.eggs WHERE id = $1;

-- name: GetEggs :many
-- One statement for a page of eggs (TASK-0529).
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at
FROM eggs.eggs WHERE id = ANY (sqlc.arg(ids)::text[]);

-- name: LockEgg :one
-- Every change of an egg holds this row lock (Service.lock). It excludes every
-- other LockEgg and every FOR SHARE, but not the FOR KEY SHARE of a foreign
-- key: a transaction that holds a server row, for which an egg update waits,
-- can still reach the server's egg (internal/panel/doc.go).
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at
FROM eggs.eggs WHERE id = $1 FOR NO KEY UPDATE;

-- name: LockEggExclusive :one
-- Only to delete the egg or set its export UUID, a unique key
-- (Service.lockExclusive).
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at
FROM eggs.eggs WHERE id = $1 FOR UPDATE;

-- name: LockEggForShare :one
-- Server creation reads the egg under a share lock (§ Behavior 4): an
-- update or delete waits until the server is committed.
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at
FROM eggs.eggs WHERE id = $1 FOR SHARE;

-- name: LockEggVersionForShare :one
-- A preview that matches an egg locks it FOR SHARE before the quota row (lock
-- order, doc.go), so it waits for a running update and names the new version.
SELECT id, version FROM eggs.eggs WHERE id = $1 FOR SHARE;

-- name: EggBySourceUUID :one
-- An export of this panel's own egg matches it too (TASK-0569).
SELECT id, version FROM eggs.eggs
WHERE source_uuid = sqlc.arg(uuid)::text OR export_uuid = sqlc.arg(uuid)::text
ORDER BY (source_uuid = sqlc.arg(uuid)::text) DESC NULLS LAST
LIMIT 1;

-- name: ListEggs :many
SELECT id, version, (definition->>'name')::text AS name, (definition->'tags')::jsonb AS tags,
       jsonb_array_length(definition->'images')::bigint AS image_count, source_format, updated_at
FROM eggs.eggs
WHERE id > sqlc.arg(after)
ORDER BY id
LIMIT sqlc.arg(max);

-- name: UpdateEgg :exec
UPDATE eggs.eggs
SET version = version + 1, definition = sqlc.arg(definition), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: UpdateEggSource :exec
UPDATE eggs.eggs
SET source_format = sqlc.arg(source_format), source_uuid = sqlc.narg(source_uuid),
    source_update_url = sqlc.narg(source_update_url), source_sha256 = sqlc.arg(source_sha256),
    source_definition_sha256 = sqlc.narg(source_definition_sha256), source_imported_at = sqlc.arg(source_imported_at)
WHERE id = sqlc.arg(id);

-- name: DeleteEgg :exec
DELETE FROM eggs.eggs WHERE id = $1;

-- name: InsertEggVariable :exec
INSERT INTO eggs.egg_variables (egg_id, env_name) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: DeleteEggVariablesExcept :exec
-- Values of removed variables go with them (ON DELETE CASCADE, D17).
DELETE FROM eggs.egg_variables
WHERE egg_id = sqlc.arg(egg_id) AND NOT (env_name = ANY (sqlc.arg(keep)::text[]));

-- name: EnsureQuotaRow :exec
INSERT INTO eggs.import_quota (user_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: LockQuotaRow :one
SELECT user_id FROM eggs.import_quota WHERE user_id = $1 FOR UPDATE;

-- name: CountOpenPreviews :one
SELECT count(*)::bigint FROM eggs.import_previews WHERE created_by = sqlc.arg(user_id) AND expires_at > sqlc.arg(now);

-- name: InsertPreview :exec
INSERT INTO eggs.import_previews (id, created_by, format, encoding, sha256, source_uuid, update_url, definition, issues,
                                  issues_truncated, error_count, warning_count, match_egg_id, match_version,
                                  expires_at, created_at)
VALUES (sqlc.arg(id), sqlc.arg(created_by), sqlc.arg(format), sqlc.arg(encoding), sqlc.arg(sha256),
        sqlc.narg(source_uuid), sqlc.narg(update_url), sqlc.narg(definition), sqlc.arg(issues),
        sqlc.arg(issues_truncated), sqlc.arg(error_count), sqlc.arg(warning_count), sqlc.narg(match_egg_id),
        sqlc.narg(match_version), sqlc.arg(expires_at), sqlc.arg(created_at));

-- name: GetPreview :one
-- Only the creator's own, unexpired preview; everything else is not_found.
SELECT id, created_by, format, encoding, sha256, source_uuid, update_url, definition, issues, issues_truncated,
       error_count, warning_count, match_egg_id, match_version, expires_at, created_at
FROM eggs.import_previews
WHERE id = sqlc.arg(id) AND created_by = sqlc.arg(created_by) AND expires_at > sqlc.arg(now);

-- name: LockPreview :one
SELECT id, created_by, format, encoding, sha256, source_uuid, update_url, definition, issues, issues_truncated,
       error_count, warning_count, match_egg_id, match_version, expires_at, created_at
FROM eggs.import_previews
WHERE id = sqlc.arg(id) AND created_by = sqlc.arg(created_by) AND expires_at > sqlc.arg(now)
FOR UPDATE;

-- name: DeletePreview :exec
DELETE FROM eggs.import_previews WHERE id = $1;

-- name: DiscardPreview :exec
DELETE FROM eggs.import_previews WHERE id = sqlc.arg(id) AND created_by = sqlc.arg(created_by);

-- name: PrunePreviews :execrows
DELETE FROM eggs.import_previews WHERE expires_at <= $1;

-- TASK-0569
-- name: EggForExport :one
-- Definition, source and UUID as one state of the row.
SELECT id, version, definition, source_format, source_uuid, source_update_url, source_sha256, source_imported_at,
       created_at, updated_at, export_uuid
FROM eggs.eggs WHERE id = $1;

-- name: SetEggExportUUID :exec
-- The first export of an egg without a source UUID, under its row lock; the
-- egg's version and updated_at do not change.
UPDATE eggs.eggs SET export_uuid = sqlc.arg(export_uuid)::text WHERE id = sqlc.arg(id);

-- name: OtherEggExportsUUID :one
SELECT EXISTS (SELECT 1 FROM eggs.eggs WHERE export_uuid = sqlc.arg(uuid)::text AND id <> sqlc.arg(egg_id)::text);

-- name: CopyEggImportWarning :exec
-- A copy lacks the same config files as its original (SPEC-0014 D35).
UPDATE eggs.eggs SET parser_reimport = (SELECT o.parser_reimport FROM eggs.eggs o WHERE o.id = sqlc.arg(original_id))
WHERE eggs.eggs.id = sqlc.arg(id);

-- TASK-0571
-- name: GetEggIcon :one
SELECT png, sha256, width, height, updated_at FROM eggs.egg_icons WHERE egg_id = $1;

-- name: EggIconTimes :many
-- One statement for a page of eggs or servers.
SELECT egg_id, updated_at FROM eggs.egg_icons WHERE egg_id = ANY (sqlc.arg(egg_ids)::text[]);

-- name: UpsertEggIcon :exec
INSERT INTO eggs.egg_icons (egg_id, png, sha256, width, height, updated_at)
VALUES (sqlc.arg(egg_id), sqlc.arg(png), sqlc.arg(sha256), sqlc.arg(width), sqlc.arg(height), sqlc.arg(updated_at))
ON CONFLICT (egg_id) DO UPDATE
SET png = EXCLUDED.png, sha256 = EXCLUDED.sha256, width = EXCLUDED.width, height = EXCLUDED.height,
    updated_at = EXCLUDED.updated_at;

-- name: DeleteEggIcon :execrows
DELETE FROM eggs.egg_icons WHERE egg_id = $1;

-- name: CopyEggIcon :exec
-- The copy of an egg gets the picture of its original, if it has one.
INSERT INTO eggs.egg_icons (egg_id, png, sha256, width, height, updated_at)
SELECT sqlc.arg(id)::text, o.png, o.sha256, o.width, o.height, sqlc.arg(now)::timestamptz
FROM eggs.egg_icons o WHERE o.egg_id = sqlc.arg(original_id)::text;

-- TASK-0564
-- name: EggStartupModes :many
-- One statement for a page of eggs; an egg in argv mode has no row.
SELECT id, (definition ->> 'startup_mode')::text AS startup_mode FROM eggs.eggs
WHERE id = ANY (sqlc.arg(egg_ids)::text[]) AND definition ? 'startup_mode';

-- TASK-0570
-- name: EggUpdateChecks :many
-- The update marker of a page of eggs; an egg without a source URL or before
-- its first check has no row.
SELECT id, update_checked_at::timestamptz AS checked_at, update_available FROM eggs.eggs
WHERE id = ANY (sqlc.arg(egg_ids)::text[]) AND source_update_url IS NOT NULL AND update_checked_at IS NOT NULL;

-- name: EggsDueForUpdateCheck :many
-- A check in the future is one of a clock that ran ahead: the egg is due.
SELECT id FROM eggs.eggs
WHERE source_update_url IS NOT NULL
  AND (update_checked_at IS NULL OR update_checked_at <= sqlc.arg(checked_before)::timestamptz
       OR update_checked_at > sqlc.arg(now)::timestamptz)
ORDER BY update_checked_at NULLS FIRST, id
LIMIT sqlc.arg(max);

-- name: SetEggUpdateCheck :execrows
-- What a check found, for the version it compared: an egg that was changed
-- meanwhile keeps its marker and stays due. A check that found nothing newer
-- also stores the hash of the definition the source serves.
UPDATE eggs.eggs SET update_checked_at = sqlc.arg(now)::timestamptz, update_available = sqlc.arg(available)::boolean,
    source_definition_sha256 = coalesce(sqlc.narg(source_definition_sha256), source_definition_sha256)
WHERE id = sqlc.arg(id) AND version = sqlc.arg(version) AND source_update_url IS NOT NULL;

-- name: SetEggUpdateCheckFailed :exec
-- A check without a result keeps what the last one found. The version is NULL
-- for an egg that could not be read.
UPDATE eggs.eggs SET update_checked_at = sqlc.arg(now)::timestamptz
WHERE id = sqlc.arg(id) AND version = coalesce(sqlc.narg(version), version) AND source_update_url IS NOT NULL;

-- name: ResetEggUpdateCheck :exec
-- A new source has not been checked yet.
UPDATE eggs.eggs SET update_checked_at = NULL, update_available = NULL WHERE id = $1;

-- name: ResetNewerEggUpdateCheck :exec
-- An edit by hand may be the newer version itself: the next run decides.
UPDATE eggs.eggs SET update_checked_at = NULL, update_available = NULL WHERE id = $1 AND update_available;

-- name: EggSourceDefinitionSHA256 :one
SELECT source_definition_sha256 FROM eggs.eggs WHERE id = $1;

-- TASK-0573
-- name: SeededBundledEggs :many
SELECT key FROM eggs.bundled_eggs;

-- name: SettleBundledEgg :execrows
-- No row: another panel process was faster. The statement waits for its commit.
INSERT INTO eggs.bundled_eggs (key, seeded_at) VALUES (sqlc.arg(key), sqlc.arg(now)) ON CONFLICT (key) DO NOTHING;

-- name: HasEggLike :one
-- The setup wizard compares the names too.
SELECT EXISTS (
    SELECT 1 FROM eggs.eggs
    WHERE definition ->> 'name' = sqlc.arg(name)::text OR source_sha256 = sqlc.arg(source_sha256)::text
       OR source_uuid = sqlc.narg(source_uuid)::text OR export_uuid = sqlc.narg(source_uuid)::text
);

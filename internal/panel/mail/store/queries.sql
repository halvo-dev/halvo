-- Queries of the mail module on the mail schema only (SPEC-0008 D12, D35,
-- D57). TASK-0070 adds the delivery queries.

-- name: InsertOutbox :one
INSERT INTO mail.outbox (template, recipient_user_id, recipient_address, locale, data, next_attempt_at,
                         cause_actor_id, cause_server_id, event_id, created_at)
VALUES (sqlc.arg(template), sqlc.narg(recipient_user_id), sqlc.arg(recipient_address), sqlc.arg(locale),
        sqlc.arg(data)::jsonb, sqlc.arg(now), sqlc.narg(cause_actor_id), sqlc.narg(cause_server_id),
        sqlc.narg(event_id), sqlc.arg(now))
RETURNING id;

-- name: CancelPending :many
-- D35: a re-issue cancels the older pending mails of the same template and
-- recipient; their payloads are deleted by DeletePayloads.
UPDATE mail.outbox SET state = 'canceled'
WHERE recipient_user_id = sqlc.arg(recipient_user_id) AND template = sqlc.arg(template) AND state = 'pending'
RETURNING id;

-- name: DeletePayloads :execrows
DELETE FROM mail.auth_payloads WHERE outbox_id = ANY(sqlc.arg(ids)::bigint[]);

-- name: InsertAuthPayload :exec
INSERT INTO mail.auth_payloads (outbox_id, ciphertext, expires_at) VALUES ($1, $2, $3);

-- Delivery (TASK-0070, D12, D35, D41, D63). Claim, send and settle are
-- three steps: the claim transaction locks one row (SKIP LOCKED, bounded
-- lock_timeout set by the caller), starts its attempt under a fresh lease
-- and commits; the SMTP send runs outside any transaction; the settle
-- transaction updates the row only while the lease still matches. Rate
-- windows count claimed attempts (state sending or sent) of the last hour;
-- auth templates are neither limited nor counted (their own limits are
-- upstream, D16, D47).

-- name: ReleaseExpired :execrows
-- An expired lease returns its row to pending (the attempt stays counted).
-- SKIP LOCKED: a claim never waits on a row another lane holds.
UPDATE mail.outbox SET state = 'pending', lease_id = NULL, lease_expires_at = NULL
WHERE id IN (SELECT e.id FROM mail.outbox e
             WHERE e.state = 'sending' AND e.lease_expires_at <= sqlc.arg(now) AND e.attempts < sqlc.arg(max_attempts)::integer
             FOR UPDATE SKIP LOCKED);

-- name: ClaimCandidate :one
-- D63: the head of one lane through outbox_claim (lane, next_attempt_at,
-- id), at most 64 rows; within it the least recently claimed fairness key
-- goes first (D41 round-robin). Held rows are deferred out of the head.
SELECT o.id, o.template, o.recipient_address, o.locale, o.data, o.attempts, o.fair_key::text AS fair_key
FROM (
    SELECT h.id FROM mail.outbox h
    WHERE h.lane = sqlc.arg(lane) AND h.state = 'pending' AND h.next_attempt_at <= sqlc.arg(now)
    ORDER BY h.next_attempt_at, h.id
    LIMIT 64
) head
JOIN mail.outbox o ON o.id = head.id
LEFT JOIN mail.fair_keys k ON k.fair_key = o.fair_key
WHERE o.state = 'pending'
ORDER BY k.last_claimed_at ASC NULLS FIRST, o.next_attempt_at, o.id
LIMIT 1
FOR UPDATE OF o SKIP LOCKED;

-- name: StartAttempt :exec
UPDATE mail.outbox
SET state = 'sending', lease_id = sqlc.arg(lease_id), lease_expires_at = sqlc.arg(lease_expires_at),
    last_attempt_at = sqlc.arg(now), attempts = attempts + 1
WHERE id = sqlc.arg(id);

-- name: TouchFairKey :exec
INSERT INTO mail.fair_keys (fair_key, last_claimed_at) VALUES (sqlc.arg(fair_key), sqlc.arg(now))
ON CONFLICT (fair_key) DO UPDATE SET last_claimed_at = EXCLUDED.last_claimed_at;

-- name: LockRecipient :exec
-- D41: serializes claims per recipient so the hourly limit is exact
-- across concurrent lanes (the fair key row is locked by TouchFairKey).
SELECT pg_advisory_xact_lock(hashtextextended('mail.recipient:' || lower(sqlc.arg(recipient)::text), 0));

-- name: OverLimit :one
-- Recounts under the key and recipient locks with a fresh snapshot.
SELECT ((SELECT count(*) FROM mail.outbox b
         WHERE b.state IN ('sending', 'sent') AND b.last_attempt_at > sqlc.arg(window_start)
           AND b.lane = 'notify'
           AND lower(b.recipient_address) = lower(sqlc.arg(recipient)::text)) >= sqlc.arg(recipient_limit)::bigint)::boolean AS recipient_over,
       (sqlc.arg(fair_key)::text NOT LIKE 'rcpt:%'
        AND (SELECT count(*) FROM mail.outbox b
             WHERE b.state IN ('sending', 'sent') AND b.last_attempt_at > sqlc.arg(window_start)
               AND b.lane = 'notify'
               AND b.fair_key = sqlc.arg(fair_key)::text) >= sqlc.arg(key_limit)::bigint)::boolean AS key_over;

-- name: DeferKey :execrows
-- D41: the held notifications of a key over its limit wait for the window.
-- SKIP LOCKED: the claim holds the key row, so waiting on a row another
-- lane holds could close a cycle; a skipped row is deferred by the lane
-- that claimed it.
UPDATE mail.outbox SET next_attempt_at = sqlc.arg(until)
WHERE id IN (SELECT h.id FROM mail.outbox h
             WHERE h.fair_key = sqlc.arg(fair_key)::text AND h.state = 'pending' AND h.lane = 'notify' AND h.next_attempt_at < sqlc.arg(until)
             FOR UPDATE SKIP LOCKED);

-- name: DeferRecipient :execrows
UPDATE mail.outbox SET next_attempt_at = sqlc.arg(until)
WHERE id IN (SELECT h.id FROM mail.outbox h
             WHERE lower(h.recipient_address) = lower(sqlc.arg(recipient)::text) AND h.state = 'pending' AND h.lane = 'notify'
               AND h.next_attempt_at < sqlc.arg(until)
             FOR UPDATE SKIP LOCKED);

-- name: GetAuthPayload :one
SELECT ciphertext, expires_at FROM mail.auth_payloads WHERE outbox_id = $1;

-- name: DropClaimed :exec
-- D41: an auth mail whose payload expired (or is gone) is dropped.
UPDATE mail.outbox SET state = 'canceled', lease_id = NULL, lease_expires_at = NULL WHERE id = $1;

-- name: SettleSent :execrows
UPDATE mail.outbox
SET state = 'sent', sent_at = sqlc.arg(now), last_error_type = NULL, lease_id = NULL, lease_expires_at = NULL
WHERE id = sqlc.arg(id) AND lease_id = sqlc.arg(lease_id) AND state = 'sending';

-- name: SettleRetry :execrows
UPDATE mail.outbox
SET state = 'pending', next_attempt_at = sqlc.arg(next_attempt_at), last_error_type = sqlc.arg(error_type),
    lease_id = NULL, lease_expires_at = NULL
WHERE id = sqlc.arg(id) AND lease_id = sqlc.arg(lease_id) AND state = 'sending';

-- name: SettleRequeue :execrows
-- D63: a session-level failure says nothing about the message: it returns
-- to pending, due as before, and the attempt is not counted.
UPDATE mail.outbox
SET state = 'pending', attempts = attempts - 1, lease_id = NULL, lease_expires_at = NULL
WHERE id = sqlc.arg(id) AND lease_id = sqlc.arg(lease_id) AND state = 'sending' AND attempts > 0;

-- name: SettleFailed :execrows
UPDATE mail.outbox
SET state = 'failed', last_error_type = sqlc.arg(error_type), lease_id = NULL, lease_expires_at = NULL
WHERE id = sqlc.arg(id) AND lease_id = sqlc.arg(lease_id) AND state = 'sending';

-- name: ExpirePayloads :many
-- D35 sweep: expired payloads are deleted; their unsent mails are dropped.
WITH gone AS (
    DELETE FROM mail.auth_payloads WHERE expires_at <= sqlc.arg(now) RETURNING outbox_id
)
UPDATE mail.outbox o SET state = 'canceled'
FROM gone WHERE o.id = gone.outbox_id AND o.state = 'pending'
RETURNING o.id;

-- name: FailExhausted :many
-- A row whose last lease expired after its final attempt fails.
UPDATE mail.outbox
SET state = 'failed', last_error_type = sqlc.arg(error_type), lease_id = NULL, lease_expires_at = NULL
WHERE state = 'sending' AND lease_expires_at <= sqlc.arg(now) AND attempts >= sqlc.arg(max_attempts)::integer
RETURNING id;

-- name: PruneSettled :execrows
-- D12: sent, failed and canceled rows are kept 30 days.
DELETE FROM mail.outbox WHERE state IN ('sent', 'failed', 'canceled') AND created_at < sqlc.arg(before);

-- name: PruneFairKeys :execrows
DELETE FROM mail.fair_keys WHERE last_claimed_at < sqlc.arg(before);

-- D63 outbox bound and delivery status.

-- name: CountPendingNotifications :one
-- Bounded: reads at most limit entries of outbox_claim.
SELECT count(*) FROM (
    SELECT 1 FROM mail.outbox WHERE lane = 'notify' AND state = 'pending' LIMIT sqlc.arg(max_rows)::integer
) p;

-- name: CountPendingForKey :one
-- D63: bounded through outbox_pending_key; reads at most limit entries.
SELECT count(*) FROM (
    SELECT 1 FROM mail.outbox
    WHERE fair_key = sqlc.arg(fair_key)::text AND state = 'pending' AND lane = 'notify'
    LIMIT sqlc.arg(max_rows)::integer
) p;

-- name: CountDropped :exec
-- Flushed from the panel's drop counter outside any business transaction.
INSERT INTO mail.dropped (fair_key, dropped, last_dropped_at) VALUES (sqlc.arg(fair_key), sqlc.arg(n)::bigint, sqlc.arg(now))
ON CONFLICT (fair_key) DO UPDATE SET dropped = mail.dropped.dropped + EXCLUDED.dropped, last_dropped_at = EXCLUDED.last_dropped_at;

-- name: GetDeliveryStatus :one
SELECT failures, paused_until, error_type, error_stage, error_code, detail, failed_at, fingerprint
FROM mail.delivery_status WHERE singleton;

-- name: RecordSessionFailure :one
-- D63 backoff: 1 min, doubling per consecutive failure under the same
-- settings, at most 1 h; changed settings start again at 1 min (the
-- right-hand sides read the row before this update).
UPDATE mail.delivery_status
SET failures = CASE WHEN fingerprint = sqlc.arg(fingerprint) THEN failures + 1 ELSE 1 END,
    paused_until = sqlc.arg(now)::timestamptz + LEAST(interval '1 hour', interval '1 minute' *
        power(2, CASE WHEN fingerprint = sqlc.arg(fingerprint) THEN LEAST(failures, 10) ELSE 0 END)),
    error_type = sqlc.arg(error_type),
    error_stage = sqlc.arg(error_stage), error_code = sqlc.narg(error_code), detail = sqlc.arg(detail),
    failed_at = sqlc.arg(now), fingerprint = sqlc.arg(fingerprint)
WHERE singleton
RETURNING failures, paused_until;

-- name: ClearDeliveryStatus :execrows
-- A successful session resumes delivery and clears the status.
UPDATE mail.delivery_status
SET failures = 0, paused_until = NULL, error_type = NULL, error_stage = NULL, error_code = NULL, detail = NULL,
    failed_at = NULL, fingerprint = NULL
WHERE singleton AND (failures > 0 OR error_type IS NOT NULL);

-- name: MailSettingsChangedAt :one
-- The last change of a stored mail.* setting (part of the D63 fingerprint).
SELECT COALESCE(max(updated_at), 'epoch'::timestamptz)::timestamptz AS changed_at FROM platform.settings WHERE key LIKE 'mail.%';

-- Recipient lookups of the mail OutboxWriter (read-only across schemas,
-- 01 §4).

-- name: GetUserAddress :one
SELECT id, email FROM auth.users WHERE id = $1;

-- name: GetServerForMail :one
SELECT s.name, s.owner_id, u.email AS owner_email
FROM servers.servers s JOIN auth.users u ON u.id = s.owner_id
WHERE s.id = $1;

-- name: GetBackupName :one
SELECT name FROM backups.backups WHERE id = $1;

-- name: ProtectedTuples :one
-- SPEC-0007 D71: the stored protection view (never rediscovered here).
SELECT tuples FROM infra.panel_protection WHERE singleton;

-- name: GetBackupScheduled :one
-- TASK-0072: whether a backup_finished mail is about a scheduled backup
-- (the per-user toggles of SPEC-0008 D14 are separate per kind).
SELECT scheduled FROM backups.backups WHERE id = $1;

-- name: GetServerNotificationSettings :one
SELECT backup_finished_manual, backup_finished_scheduled
FROM mail.server_notification_settings
WHERE user_id = $1 AND server_id = $2;

-- name: UpsertServerNotificationSettings :one
INSERT INTO mail.server_notification_settings (user_id, server_id, backup_finished_manual, backup_finished_scheduled, updated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, server_id) DO UPDATE
SET backup_finished_manual = excluded.backup_finished_manual,
    backup_finished_scheduled = excluded.backup_finished_scheduled,
    updated_at = excluded.updated_at
RETURNING backup_finished_manual, backup_finished_scheduled;

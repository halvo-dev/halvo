-- name: LockCursor :one
SELECT epoch, seq FROM nodelink.event_cursors WHERE node_id = $1 FOR UPDATE;

-- name: GetCursor :one
SELECT epoch, seq FROM nodelink.event_cursors WHERE node_id = $1;

-- name: ResetCursor :exec
INSERT INTO nodelink.event_cursors (node_id, epoch, seq)
VALUES ($1, $2, 0)
ON CONFLICT (node_id) DO UPDATE SET epoch = EXCLUDED.epoch, seq = 0;

-- name: AdvanceCursor :execrows
UPDATE nodelink.event_cursors SET seq = sqlc.arg(seq)
WHERE node_id = sqlc.arg(node_id) AND epoch = sqlc.arg(epoch) AND seq = sqlc.arg(seq) - 1;

-- name: RecordJTI :execrows
INSERT INTO nodelink.assertion_jtis (node_id, jti, retain_until)
VALUES ($1, $2, $3)
ON CONFLICT (node_id, jti) DO NOTHING;

-- name: PruneJTIs :execrows
DELETE FROM nodelink.assertion_jtis WHERE retain_until < $1;

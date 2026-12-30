-- Queries of the activity module (SPEC-0008 D1, D4, D9, D37, D40, D55).
-- Writes touch only the activity schema; auth.users, servers.servers and
-- authz.subusers are read for the D4 projection and the S-04 binding
-- (01 §4: no writes across module schemas).

-- name: InsertEvent :one
INSERT INTO activity.events (occurred_at, received_at, clock_adjusted, event, scope, actor_kind, actor_id,
                             actor_is_admin, ip, user_agent, batch_id, server_id, properties, reported_by_node)
VALUES (sqlc.arg(occurred_at), sqlc.narg(received_at), sqlc.arg(clock_adjusted), sqlc.arg(event), sqlc.arg(scope),
        sqlc.arg(actor_kind), sqlc.narg(actor_id), sqlc.arg(actor_is_admin), sqlc.narg(ip), sqlc.narg(user_agent),
        sqlc.narg(batch_id), sqlc.narg(server_id), sqlc.arg(properties)::jsonb, sqlc.arg(reported_by_node))
RETURNING id;

-- name: ListSummaryEvents :many
-- D37: client membership only; root/admin never adds another server.
-- Check applies the key scope before this query; these predicates intersect
-- it with the user's current ownership/subuser grant in the same snapshot.
WITH eligible AS (
    SELECT id FROM servers.servers WHERE owner_id = sqlc.arg(user_id)::text
    UNION
    SELECT server_id FROM authz.subusers
    WHERE user_id = sqlc.arg(user_id)::text AND sqlc.arg(activity_permission)::text = ANY(permissions)
), own_keys AS MATERIALIZED (
    SELECT id FROM auth.api_keys WHERE user_id = sqlc.arg(user_id)::text
)
SELECT e.id, e.occurred_at, e.event, s.id AS server_id, s.name
FROM eligible v
JOIN servers.servers s ON s.id = v.id
CROSS JOIN LATERAL (
    SELECT e.id, e.occurred_at, e.event
    FROM activity.events e
    WHERE e.server_id = s.id AND e.scope = 'server' AND e.event LIKE 'server:%'
      AND e.occurred_at > sqlc.arg(since)::timestamptz AND e.occurred_at <= sqlc.arg(until)::timestamptz
      AND (sqlc.arg(show_admin)::boolean OR NOT e.actor_is_admin)
      AND NOT (e.actor_kind = 'user' AND e.actor_id IS NOT DISTINCT FROM sqlc.arg(user_id)::text)
      AND NOT (e.actor_kind = 'api_key' AND e.actor_id IN (SELECT id FROM own_keys))
    ORDER BY e.occurred_at DESC, e.id DESC LIMIT 10001
) e
WHERE s.deletion_state IS NULL AND (s.suspended_at IS NULL OR sqlc.arg(root_admin)::boolean)
ORDER BY e.occurred_at DESC, e.id DESC LIMIT 10001;

-- name: InsertSubjects :exec
INSERT INTO activity.event_subjects (event_id, occurred_at, position, subject_type, subject_id)
SELECT sqlc.arg(event_id)::bigint, sqlc.arg(occurred_at)::timestamptz, (t.ord - 1)::smallint, t.subject_type, (sqlc.arg(subject_ids)::text[])[t.ord]
FROM unnest(sqlc.arg(subject_types)::text[]) WITH ORDINALITY AS t(subject_type, ord);

-- name: ListServerEvents :many
-- D4: server:* events of one server, newest first; admin actions only with
-- show_admin (activity.show_admin_on_servers).
SELECT e.id, e.occurred_at, e.event, e.actor_kind, e.actor_id, e.ip, e.batch_id, e.properties, e.reported_by_node,
       coalesce((SELECT jsonb_agg(jsonb_build_array(s.subject_type, s.subject_id) ORDER BY s.position)
                 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '[]')::jsonb AS subjects
FROM activity.events e
WHERE e.server_id = sqlc.arg(server_id)::text AND e.scope = 'server'
  AND (sqlc.arg(show_admin)::boolean OR NOT e.actor_is_admin)
  AND (sqlc.narg(event)::text IS NULL OR e.event = sqlc.narg(event)::text)
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (e.occurred_at, e.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::bigint))
ORDER BY e.occurred_at DESC, e.id DESC
LIMIT sqlc.arg(max)::bigint;

-- name: ListAccountEvents :many
-- D4, D5: the events a user performed and the account events about them,
-- as two index-driven branches (events_actor, event_subjects_subject) merged
-- by key. auth:login.failed is never shown to its subject (no enumeration,
-- both branches); admin:* audit events only with include_admin
-- (admin.audit.read, Terms). TASK-0540: the exact event and IP filters apply
-- in both branches, before their limits, so a page is never short of matches.
WITH keys AS (
    (SELECT e.occurred_at, e.id FROM activity.events e
     WHERE e.actor_id = sqlc.arg(user_id)::text AND e.actor_kind = 'user' AND e.event <> 'auth:login.failed'
       AND (e.scope <> 'admin' OR sqlc.arg(include_admin)::boolean)
       AND (sqlc.narg(event)::text IS NULL OR e.event = sqlc.narg(event)::text)
       AND (sqlc.narg(ip)::inet IS NULL OR e.ip = sqlc.narg(ip)::inet)
       AND (sqlc.narg(before_at)::timestamptz IS NULL OR (e.occurred_at, e.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::bigint))
     ORDER BY e.occurred_at DESC, e.id DESC
     LIMIT sqlc.arg(max)::bigint)
    UNION
    (SELECT s.occurred_at, s.event_id FROM activity.event_subjects s
     JOIN activity.events e ON e.occurred_at = s.occurred_at AND e.id = s.event_id
     WHERE s.subject_type = 'user' AND s.subject_id = sqlc.arg(user_id)::text
       AND e.scope = 'account' AND e.event <> 'auth:login.failed'
       AND (sqlc.narg(event)::text IS NULL OR e.event = sqlc.narg(event)::text)
       AND (sqlc.narg(ip)::inet IS NULL OR e.ip = sqlc.narg(ip)::inet)
       AND (sqlc.narg(before_at)::timestamptz IS NULL OR (s.occurred_at, s.event_id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::bigint))
     ORDER BY s.occurred_at DESC, s.event_id DESC
     LIMIT sqlc.arg(max)::bigint)
)
SELECT e.id, e.occurred_at, e.event, e.actor_kind, e.actor_id, e.ip, e.batch_id, e.properties, e.reported_by_node,
       coalesce((SELECT jsonb_agg(jsonb_build_array(s.subject_type, s.subject_id) ORDER BY s.position)
                 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '[]')::jsonb AS subjects
FROM keys k
JOIN activity.events e ON e.occurred_at = k.occurred_at AND e.id = k.id
ORDER BY e.occurred_at DESC, e.id DESC
LIMIT sqlc.arg(max)::bigint;

-- name: CountServerEvents :one
-- The number of the events that PageServerEvents pages through, counted up
-- to max (SPEC-0016 D21).
SELECT count(*)::bigint FROM (
    SELECT 1 FROM activity.events e
    WHERE e.server_id = sqlc.arg(server_id)::text AND e.scope = 'server'
      AND (sqlc.arg(show_admin)::boolean OR NOT e.actor_is_admin)
      AND e.event = ANY (sqlc.arg(events)::text[])
    LIMIT sqlc.arg(max)::bigint) AS n;

-- name: PageServerEvents :many
-- ListServerEvents by number instead of by cursor, with several events. The
-- keys come first: only the events of the page need their subjects, not the
-- ones before it.
WITH shown AS (
    SELECT e.occurred_at, e.id FROM activity.events e
    WHERE e.server_id = sqlc.arg(server_id)::text AND e.scope = 'server'
      AND (sqlc.arg(show_admin)::boolean OR NOT e.actor_is_admin)
      AND e.event = ANY (sqlc.arg(events)::text[])
    ORDER BY e.occurred_at DESC, e.id DESC
    LIMIT sqlc.arg(max)::bigint OFFSET sqlc.arg(skip)::bigint
)
SELECT e.id, e.occurred_at, e.event, e.actor_kind, e.actor_id, e.ip, e.batch_id, e.properties, e.reported_by_node,
       coalesce((SELECT jsonb_agg(jsonb_build_array(s.subject_type, s.subject_id) ORDER BY s.position)
                 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '[]')::jsonb AS subjects
FROM shown k
JOIN activity.events e ON e.occurred_at = k.occurred_at AND e.id = k.id
ORDER BY e.occurred_at DESC, e.id DESC;

-- name: CountAccountEvents :one
-- The number of the events that PageAccountEvents pages through, counted up
-- to max in each branch (SPEC-0016 D21).
SELECT count(*)::bigint FROM (
    (SELECT e.occurred_at, e.id FROM activity.events e
     WHERE e.actor_id = sqlc.arg(user_id)::text AND e.actor_kind = 'user' AND e.event <> 'auth:login.failed'
       AND (e.scope <> 'admin' OR sqlc.arg(include_admin)::boolean)
       AND e.event = ANY (sqlc.arg(events)::text[])
     LIMIT sqlc.arg(max)::bigint)
    UNION
    (SELECT s.occurred_at, s.event_id FROM activity.event_subjects s
     JOIN activity.events e ON e.occurred_at = s.occurred_at AND e.id = s.event_id
     WHERE s.subject_type = 'user' AND s.subject_id = sqlc.arg(user_id)::text
       AND e.scope = 'account' AND e.event <> 'auth:login.failed'
       AND e.event = ANY (sqlc.arg(events)::text[])
     LIMIT sqlc.arg(max)::bigint)) AS n;

-- name: PageAccountEvents :many
-- ListAccountEvents by number instead of by cursor, with several events:
-- each branch reads up to the end of the page.
WITH keys AS (
    (SELECT e.occurred_at, e.id FROM activity.events e
     WHERE e.actor_id = sqlc.arg(user_id)::text AND e.actor_kind = 'user' AND e.event <> 'auth:login.failed'
       AND (e.scope <> 'admin' OR sqlc.arg(include_admin)::boolean)
       AND e.event = ANY (sqlc.arg(events)::text[])
     ORDER BY e.occurred_at DESC, e.id DESC
     LIMIT sqlc.arg(max)::bigint + sqlc.arg(skip)::bigint)
    UNION
    (SELECT s.occurred_at, s.event_id FROM activity.event_subjects s
     JOIN activity.events e ON e.occurred_at = s.occurred_at AND e.id = s.event_id
     WHERE s.subject_type = 'user' AND s.subject_id = sqlc.arg(user_id)::text
       AND e.scope = 'account' AND e.event <> 'auth:login.failed'
       AND e.event = ANY (sqlc.arg(events)::text[])
     ORDER BY s.occurred_at DESC, s.event_id DESC
     LIMIT sqlc.arg(max)::bigint + sqlc.arg(skip)::bigint)
), shown AS (
    SELECT k.occurred_at, k.id FROM keys k
    ORDER BY k.occurred_at DESC, k.id DESC
    LIMIT sqlc.arg(max)::bigint OFFSET sqlc.arg(skip)::bigint
)
SELECT e.id, e.occurred_at, e.event, e.actor_kind, e.actor_id, e.ip, e.batch_id, e.properties, e.reported_by_node,
       coalesce((SELECT jsonb_agg(jsonb_build_array(s.subject_type, s.subject_id) ORDER BY s.position)
                 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '[]')::jsonb AS subjects
FROM shown k
JOIN activity.events e ON e.occurred_at = k.occurred_at AND e.id = k.id
ORDER BY e.occurred_at DESC, e.id DESC;

-- name: OwnKeys :many
-- Those of the API keys that belong to the user.
SELECT id FROM auth.api_keys WHERE user_id = sqlc.arg(user_id)::text AND id = ANY (sqlc.arg(ids)::text[]);

-- name: ListAdminEvents :many
-- D4: every event with the admin filters; since is inclusive, until exclusive.
SELECT e.id, e.occurred_at, e.event, e.actor_kind, e.actor_id, e.ip, e.batch_id, e.properties, e.reported_by_node,
       coalesce((SELECT jsonb_agg(jsonb_build_array(s.subject_type, s.subject_id) ORDER BY s.position)
                 FROM activity.event_subjects s WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id), '[]')::jsonb AS subjects
FROM activity.events e
WHERE (sqlc.narg(event)::text IS NULL OR e.event = sqlc.narg(event)::text)
  AND (sqlc.narg(scope)::text IS NULL OR e.scope = sqlc.narg(scope)::text)
  AND (sqlc.narg(actor_id)::text IS NULL OR e.actor_id = sqlc.narg(actor_id)::text)
  AND (sqlc.narg(server_id)::text IS NULL OR e.server_id = sqlc.narg(server_id)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR e.occurred_at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR e.occurred_at < sqlc.narg(until)::timestamptz)
  AND ((sqlc.narg(subject_type)::text IS NULL AND sqlc.narg(subject_id)::text IS NULL) OR EXISTS (
      SELECT 1 FROM activity.event_subjects s
      WHERE s.occurred_at = e.occurred_at AND s.event_id = e.id
        AND (sqlc.narg(subject_type)::text IS NULL OR s.subject_type = sqlc.narg(subject_type)::text)
        AND (sqlc.narg(subject_id)::text IS NULL OR s.subject_id = sqlc.narg(subject_id)::text)))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (e.occurred_at, e.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::bigint))
ORDER BY e.occurred_at DESC, e.id DESC
LIMIT sqlc.arg(max)::bigint;

-- name: UserNames :many
SELECT id, username FROM auth.users WHERE id = ANY(sqlc.arg(ids)::text[]);

-- name: ServerNames :many
SELECT id, name FROM servers.servers WHERE id = ANY(sqlc.arg(ids)::text[]);

-- name: ServerMemberships :many
-- D4 (SPEC-0005 D52): the server-local membership IDs of users.
SELECT user_id, id FROM authz.subusers WHERE server_id = sqlc.arg(server_id) AND user_id = ANY(sqlc.arg(user_ids)::text[]);

-- name: ServerAccess :one
-- The owner and state of a server for the server activity route.
SELECT owner_id, (suspended_at IS NOT NULL)::boolean AS suspended, (deletion_state IS NOT NULL)::boolean AS deleting
FROM servers.servers WHERE id = $1;

-- name: NodeServerBinding :one
-- S-04, D9: the server must be on the reporting node; the user, if any, must
-- be its owner, one of its subusers or a root admin. is_admin marks a root
-- admin acting without being owner or subuser (D4).
SELECT s.owner_id,
       (sqlc.arg(user_id)::text = '' OR s.owner_id = sqlc.arg(user_id)::text
        OR EXISTS (SELECT 1 FROM authz.subusers m WHERE m.server_id = s.id AND m.user_id = sqlc.arg(user_id)::text)
        OR EXISTS (SELECT 1 FROM auth.users u WHERE u.id = sqlc.arg(user_id)::text AND u.root_admin))::boolean AS user_allowed,
       (sqlc.arg(user_id)::text <> '' AND s.owner_id <> sqlc.arg(user_id)::text
        AND NOT EXISTS (SELECT 1 FROM authz.subusers m WHERE m.server_id = s.id AND m.user_id = sqlc.arg(user_id)::text))::boolean AS user_is_admin
FROM servers.servers s
WHERE s.id = sqlc.arg(server_id) AND s.node_id = sqlc.arg(node_id);

-- name: EnsurePartition :one
SELECT activity.ensure_partition(sqlc.arg(month)::date)::boolean AS created;

-- name: DropPartitionsBefore :one
SELECT activity.drop_partitions_before(sqlc.arg(cutoff)::date)::integer AS dropped;

-- name: EnsureInbox :exec
INSERT INTO activity.node_inbox (node_id, epoch, last_seq, updated_at)
VALUES (sqlc.arg(node_id), sqlc.arg(epoch), 0, sqlc.arg(now))
ON CONFLICT (node_id) DO NOTHING;

-- name: LockInbox :one
SELECT epoch, last_seq, dropped, rejected, refused_batches FROM activity.node_inbox WHERE node_id = $1 FOR UPDATE;

-- name: GetInbox :one
SELECT epoch, last_seq, dropped, rejected, refused_batches FROM activity.node_inbox WHERE node_id = $1;

-- name: ResetInbox :exec
-- D37: a new daemon epoch starts its cursor at 0.
UPDATE activity.node_inbox SET epoch = sqlc.arg(epoch), last_seq = 0, dropped = 0, updated_at = sqlc.arg(now)
WHERE node_id = sqlc.arg(node_id);

-- name: AdvanceInbox :exec
UPDATE activity.node_inbox
SET last_seq = sqlc.arg(last_seq), dropped = dropped + sqlc.arg(dropped_add), rejected = rejected + sqlc.arg(rejected_add), updated_at = sqlc.arg(now)
WHERE node_id = sqlc.arg(node_id) AND epoch = sqlc.arg(epoch);

-- name: RefuseInboxBatch :exec
UPDATE activity.node_inbox SET refused_batches = refused_batches + 1, updated_at = sqlc.arg(now)
WHERE node_id = sqlc.arg(node_id);

-- name: NodeEventExists :one
-- D9, D51 (TASK-0073 restore note): a node event that already arrived
-- under an older seq (the daemon restarts its sequence above the ACK after
-- a state restore) has the same identity: server (none for node-scope
-- events, SPEC-0014 D64), name, actor, exact occurred_at and properties.
-- occurred_at leads the primary key.
SELECT EXISTS (
    SELECT 1 FROM activity.events e
    WHERE e.occurred_at = sqlc.arg(occurred_at) AND e.reported_by_node AND e.server_id IS NOT DISTINCT FROM sqlc.narg(server_id)::text
      AND e.event = sqlc.arg(event) AND e.actor_kind = sqlc.arg(actor_kind) AND e.actor_id IS NOT DISTINCT FROM sqlc.narg(actor_id)::text
      AND e.properties = sqlc.arg(properties)::jsonb
)::boolean AS found;

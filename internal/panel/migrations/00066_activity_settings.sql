-- SPEC-0008 D1, D20, D29, D36, D37, D40, D46 (1), D53, D55, D58 (TASK-0068):
-- the activity store with its partition maintenance roles and every
-- outbox/inbox foundation (mail, webhooks, node inbox, per-user server
-- notification settings). Later SPEC-0008 migrations only extend these.
--
-- Ownership (D55): the activity schema, both partitioned tables, their
-- partitions and the maintenance functions belong to the NOLOGIN role
-- halvo_activity_owner; the application login (the role running this
-- migration) keeps INSERT and SELECT on the two parents only and may call
-- the SECURITY DEFINER functions only after SET ROLE halvo_maintenance.
-- Roles are cluster-wide, so they are created idempotently and never
-- dropped by Down.
-- +goose Up
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_activity_owner') THEN
        CREATE ROLE halvo_activity_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_maintenance') THEN
        CREATE ROLE halvo_maintenance NOLOGIN;
    END IF;
END $$;
-- +goose StatementEnd

CREATE SCHEMA activity;

-- D1, D40, D53: one row per event, partitioned by month; occurred_at is
-- part of every key because PostgreSQL partitions by it.
CREATE TABLE activity.events (
    id               bigint GENERATED ALWAYS AS IDENTITY,
    occurred_at      timestamptz NOT NULL,
    received_at      timestamptz,
    clock_adjusted   boolean NOT NULL DEFAULT false,
    event            text NOT NULL CHECK (octet_length(event) <= 96 AND event ~ '^(server|account|admin|auth):[a-z_.-]+$'),
    scope            text NOT NULL CHECK (scope IN ('server', 'account', 'admin')),
    actor_kind       text NOT NULL CHECK (actor_kind IN ('user', 'api_key', 'system', 'node')),
    actor_id         text CHECK (octet_length(actor_id) <= 64 AND actor_id ~ '^[a-z]+_[0-9a-z]{26}$'),
    actor_is_admin   boolean NOT NULL DEFAULT false,
    ip               inet,
    user_agent       text CHECK (octet_length(user_agent) <= 255),
    batch_id         text CHECK (octet_length(batch_id) <= 64),
    server_id        text CHECK (server_id ~ '^srv_[0-9a-z]{26}$'),
    properties       jsonb NOT NULL CHECK (jsonb_typeof(properties) = 'object' AND octet_length(properties::text) <= 13312),
    reported_by_node boolean NOT NULL DEFAULT false,
    PRIMARY KEY (occurred_at, id)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX events_server ON activity.events (server_id, occurred_at DESC, id DESC) WHERE server_id IS NOT NULL;
CREATE INDEX events_actor ON activity.events (actor_id, occurred_at DESC, id DESC) WHERE actor_id IS NOT NULL;

-- D7: the subjects of one event in their recorded order.
CREATE TABLE activity.event_subjects (
    event_id     bigint NOT NULL,
    occurred_at  timestamptz NOT NULL,
    position     smallint NOT NULL CHECK (position BETWEEN 0 AND 31),
    subject_type text NOT NULL CHECK (subject_type IN ('server', 'user', 'backup', 'allocation', 'subuser', 'schedule', 'task', 'database', 'database_host', 'node', 'egg', 'backup_target', 'webhook', 'api_key')),
    subject_id   text NOT NULL CHECK (octet_length(subject_id) <= 64 AND subject_id ~ '^[a-z]+_[0-9a-z]{26}$'),
    PRIMARY KEY (occurred_at, event_id, position)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX event_subjects_subject ON activity.event_subjects (subject_type, subject_id, occurred_at DESC, event_id DESC);

-- D1, D46 (1): append-only. Row triggers on a partitioned table apply to
-- every partition; the TRUNCATE statement trigger is repeated on each
-- partition by ensure_partition. Only dropping whole partitions removes data.
-- +goose StatementBegin
CREATE FUNCTION activity.refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'activity is append-only' USING ERRCODE = '42501';
END $$;
-- +goose StatementEnd
CREATE TRIGGER events_append_only BEFORE UPDATE OR DELETE ON activity.events
    FOR EACH ROW EXECUTE FUNCTION activity.refuse_change();
CREATE TRIGGER events_no_truncate BEFORE TRUNCATE ON activity.events
    FOR EACH STATEMENT EXECUTE FUNCTION activity.refuse_change();
CREATE TRIGGER event_subjects_append_only BEFORE UPDATE OR DELETE ON activity.event_subjects
    FOR EACH ROW EXECUTE FUNCTION activity.refuse_change();
CREATE TRIGGER event_subjects_no_truncate BEFORE TRUNCATE ON activity.event_subjects
    FOR EACH STATEMENT EXECUTE FUNCTION activity.refuse_change();

-- D37, D51: the per-node cursor of activity batches (one row per node; a
-- new daemon epoch resets it to 0). Owned by the application role.
CREATE TABLE activity.node_inbox (
    node_id         text PRIMARY KEY REFERENCES infra.nodes(id) ON DELETE CASCADE,
    epoch           bigint NOT NULL CHECK (epoch >= 1),
    last_seq        bigint NOT NULL DEFAULT 0 CHECK (last_seq >= 0),
    dropped         bigint NOT NULL DEFAULT 0 CHECK (dropped >= 0),
    rejected        bigint NOT NULL DEFAULT 0 CHECK (rejected >= 0),
    refused_batches bigint NOT NULL DEFAULT 0 CHECK (refused_batches >= 0),
    updated_at      timestamptz NOT NULL
);

-- D55: partition maintenance. ensure_partition creates both tables'
-- partitions of one month; drop_partitions_before drops whole months whose
-- upper bound is at or before cutoff and refuses a cutoff inside the
-- retention read here (never from the caller).
-- +goose StatementBegin
CREATE FUNCTION activity.ensure_partition(month date) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, activity, pg_temp AS $$
DECLARE
    suffix  text;
    created boolean := false;
    lower   timestamptz;
    upper   timestamptz;
    parent  text;
    child   text;
BEGIN
    IF month IS NULL OR month <> date_trunc('month', month)::date THEN
        RAISE EXCEPTION 'month must be the first day of a month' USING ERRCODE = '22023';
    END IF;
    -- At most two months ahead; never older than the longest retention the
    -- settings catalog admits (3650 days), so neither a node nor a caller can
    -- create far-future or ancient partitions.
    IF month > (date_trunc('month', now() AT TIME ZONE 'UTC') + interval '2 months')::date
        OR month < date_trunc('month', (now() AT TIME ZONE 'UTC') - interval '3650 days')::date THEN
        RAISE EXCEPTION 'month outside the partition window' USING ERRCODE = '22023';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('activity.partitions'));
    suffix := to_char(month, 'YYYYMM');
    lower := month::timestamp AT TIME ZONE 'UTC';
    upper := (month + interval '1 month')::timestamp AT TIME ZONE 'UTC';
    FOREACH parent IN ARRAY ARRAY['events', 'event_subjects'] LOOP
        child := parent || '_p' || suffix;
        IF to_regclass(format('activity.%I', child)) IS NULL THEN
            EXECUTE format('CREATE TABLE activity.%I PARTITION OF activity.%I FOR VALUES FROM (%L) TO (%L)', child, parent, lower, upper);
            EXECUTE format('CREATE TRIGGER %I BEFORE TRUNCATE ON activity.%I FOR EACH STATEMENT EXECUTE FUNCTION activity.refuse_change()', child || '_no_truncate', child);
            created := true;
        ELSIF NOT EXISTS (SELECT FROM pg_catalog.pg_inherits i WHERE i.inhrelid = to_regclass(format('activity.%I', child)) AND i.inhparent = to_regclass(format('activity.%I', parent))) THEN
            RAISE EXCEPTION 'relation %.% is not a partition of %', 'activity', child, parent USING ERRCODE = '42P07';
        END IF;
    END LOOP;
    RETURN created;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION activity.drop_partitions_before(cutoff date) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, activity, pg_temp AS $$
DECLARE
    retention  integer := 90; -- the catalog default of activity.retention_days
    configured jsonb;
    r          record;
    dropped    integer := 0;
BEGIN
    IF cutoff IS NULL THEN
        RAISE EXCEPTION 'cutoff required' USING ERRCODE = '22023';
    END IF;
    SELECT s.value INTO configured FROM platform.settings s WHERE s.key = 'activity.retention_days';
    IF configured IS NOT NULL AND jsonb_typeof(configured) = 'number' THEN
        retention := greatest(30, least(3650, floor((configured #>> '{}')::numeric)::integer));
    END IF;
    IF cutoff > ((now() AT TIME ZONE 'UTC') - make_interval(days => retention))::date THEN
        RAISE EXCEPTION 'cutoff lies inside the activity retention' USING ERRCODE = '22023';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('activity.partitions'));
    FOR r IN
        SELECT c.relname
        FROM pg_catalog.pg_inherits i
        JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
        JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        WHERE i.inhparent IN ('activity.events'::regclass, 'activity.event_subjects'::regclass)
          AND n.nspname = 'activity'
          AND c.relname ~ '^(events|event_subjects)_p[0-9]{6}$'
        ORDER BY c.relname
    LOOP
        IF (to_date(right(r.relname, 6), 'YYYYMM') + interval '1 month')::date <= cutoff THEN
            EXECUTE format('DROP TABLE activity.%I', r.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION activity.ensure_partition(date) FROM PUBLIC;
REVOKE ALL ON FUNCTION activity.drop_partitions_before(date) FROM PUBLIC;
REVOKE ALL ON FUNCTION activity.refuse_change() FROM PUBLIC;

-- D20: the typed settings store; keys and types come from
-- contracts/settings.yaml. A secret key holds an envelope in ciphertext,
-- every other key a JSON value.
CREATE TABLE platform.settings (
    key        text PRIMARY KEY CHECK (octet_length(key) <= 96 AND key ~ '^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$'),
    value      jsonb,
    ciphertext bytea,
    updated_at timestamptz NOT NULL,
    updated_by text,
    CHECK ((value IS NULL) <> (ciphertext IS NULL))
);

-- D12, D35, D41: the mail outbox (delivery columns and indexes: 00068).
CREATE SCHEMA mail;
CREATE TABLE mail.outbox (
    id                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    template          text NOT NULL CHECK (template IN ('account_setup', 'password_reset', 'password_changed', 'subuser_added', 'subuser_removed', 'install_finished', 'reinstall_finished', 'backup_finished', 'restore_finished', 'test')),
    recipient_user_id text CHECK (recipient_user_id ~ '^usr_[0-9a-z]{26}$'),
    recipient_address text NOT NULL CHECK (octet_length(recipient_address) BETWEEN 3 AND 254),
    locale            text NOT NULL CHECK (locale IN ('en', 'de')),
    data              jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object' AND octet_length(data::text) <= 16384),
    state             text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sending', 'sent', 'failed', 'canceled')),
    attempts          integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at   timestamptz NOT NULL,
    last_error_type   text CHECK (octet_length(last_error_type) <= 191),
    cause_actor_id    text CHECK (octet_length(cause_actor_id) <= 64),
    cause_server_id   text CHECK (cause_server_id ~ '^srv_[0-9a-z]{26}$'),
    event_id          bigint,
    created_at        timestamptz NOT NULL,
    sent_at           timestamptz
);
CREATE INDEX outbox_pending ON mail.outbox (next_attempt_at, id) WHERE state = 'pending';
CREATE INDEX outbox_reissue ON mail.outbox (recipient_user_id, template) WHERE state IN ('pending', 'sending');
CREATE TABLE mail.auth_payloads (
    outbox_id  bigint PRIMARY KEY REFERENCES mail.outbox(id) ON DELETE CASCADE,
    ciphertext bytea NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX auth_payloads_expiry ON mail.auth_payloads (expires_at);
-- D14, D58: per-user and per-server notification toggles (default off).
CREATE TABLE mail.server_notification_settings (
    user_id                   text NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    server_id                 text NOT NULL REFERENCES servers.servers(id) ON DELETE CASCADE,
    backup_finished_manual    boolean NOT NULL DEFAULT false,
    backup_finished_scheduled boolean NOT NULL DEFAULT false,
    updated_at                timestamptz NOT NULL,
    PRIMARY KEY (user_id, server_id)
);
CREATE INDEX server_notification_settings_server ON mail.server_notification_settings (server_id);

-- D21, D23, D42, D43, D50: webhooks (delivery columns: 00069).
CREATE SCHEMA webhooks;
CREATE TABLE webhooks.webhooks (
    id                   text PRIMARY KEY CHECK (id ~ '^whk_[0-9a-z]{26}$'),
    scope                text NOT NULL CHECK (scope IN ('global', 'server')),
    server_id            text REFERENCES servers.servers(id) ON DELETE CASCADE,
    name                 text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 191),
    description          text NOT NULL DEFAULT '' CHECK (char_length(description) <= 1024),
    type                 text NOT NULL CHECK (type IN ('regular', 'discord')),
    endpoint             bytea NOT NULL,
    endpoint_display     text NOT NULL CHECK (octet_length(endpoint_display) <= 2048),
    events               text[] NOT NULL DEFAULT '{}' CHECK (cardinality(events) <= 256),
    payload_template     jsonb,
    headers              jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(headers) = 'array'),
    active               boolean NOT NULL DEFAULT true,
    deactivated_reason   text CHECK (octet_length(deactivated_reason) <= 64),
    consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    created_by           text CHECK (created_by ~ '^usr_[0-9a-z]{26}$'),
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    CHECK ((scope = 'server') = (server_id IS NOT NULL))
);
CREATE INDEX webhooks_server ON webhooks.webhooks (server_id) WHERE server_id IS NOT NULL;
CREATE TABLE webhooks.webhook_secrets (
    webhook_id text NOT NULL REFERENCES webhooks.webhooks(id) ON DELETE CASCADE,
    version    integer NOT NULL CHECK (version >= 1),
    secret     bytea NOT NULL,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (webhook_id, version)
);
CREATE TABLE webhooks.deliveries (
    id              text PRIMARY KEY CHECK (id ~ '^whd_[0-9a-z]{26}$'),
    webhook_id      text REFERENCES webhooks.webhooks(id) ON DELETE SET NULL,
    event_id        bigint,
    event           text NOT NULL CHECK (octet_length(event) <= 96),
    occurred_at     timestamptz NOT NULL,
    payload         bytea NOT NULL CHECK (length(payload) <= 65536),
    state           text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sending', 'sent', 'failed', 'canceled')),
    attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    status_code     integer CHECK (status_code BETWEEN 100 AND 599),
    secret_version  integer,
    next_attempt_at timestamptz NOT NULL,
    last_attempt_at timestamptz,
    created_at      timestamptz NOT NULL
);
CREATE INDEX deliveries_webhook ON webhooks.deliveries (webhook_id, created_at DESC, id DESC);
CREATE INDEX deliveries_pending ON webhooks.deliveries (next_attempt_at, id) WHERE state = 'pending';
CREATE INDEX deliveries_created ON webhooks.deliveries (created_at);

-- D55: hand the activity tables, functions and schema to
-- halvo_activity_owner, keep INSERT/SELECT for the application login and
-- give it halvo_maintenance (SET only, no inherited rights). The temporary
-- membership in halvo_activity_owner exists only for the transfer.
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    GRANT USAGE, CREATE ON SCHEMA activity TO halvo_activity_owner;
    GRANT USAGE ON SCHEMA platform TO halvo_activity_owner;
    GRANT SELECT (key, value) ON platform.settings TO halvo_activity_owner;
    ALTER TABLE activity.events OWNER TO halvo_activity_owner;
    ALTER TABLE activity.event_subjects OWNER TO halvo_activity_owner;
    ALTER FUNCTION activity.refuse_change() OWNER TO halvo_activity_owner;
    ALTER FUNCTION activity.ensure_partition(date) OWNER TO halvo_activity_owner;
    ALTER FUNCTION activity.drop_partitions_before(date) OWNER TO halvo_activity_owner;
    ALTER SCHEMA activity OWNER TO halvo_activity_owner;
    SET LOCAL ROLE halvo_activity_owner;
    EXECUTE format('GRANT USAGE ON SCHEMA activity TO %I', app);
    EXECUTE format('GRANT INSERT, SELECT ON activity.events, activity.event_subjects TO %I', app);
    GRANT USAGE ON SCHEMA activity TO halvo_maintenance;
    GRANT EXECUTE ON FUNCTION activity.ensure_partition(date), activity.drop_partitions_before(date) TO halvo_maintenance;
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
    -- SET without INHERIT; a grant of this login re-granted updates its
    -- options. Roles are compared by name (a login that needs quoting is
    -- fine), and no membership row of any grantor may inherit.
    EXECUTE format('GRANT halvo_maintenance TO %I WITH INHERIT FALSE, SET TRUE', app);
    IF EXISTS (
        SELECT FROM pg_catalog.pg_auth_members m
        JOIN pg_catalog.pg_roles g ON g.oid = m.roleid
        JOIN pg_catalog.pg_roles r ON r.oid = m.member
        WHERE g.rolname = 'halvo_maintenance' AND r.rolname = app AND m.inherit_option
    ) THEN
        RAISE EXCEPTION 'login % inherits halvo_maintenance; revoke that membership first', app USING ERRCODE = '42501';
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE webhooks.deliveries;
DROP TABLE webhooks.webhook_secrets;
DROP TABLE webhooks.webhooks;
DROP SCHEMA webhooks;
DROP TABLE mail.server_notification_settings;
DROP TABLE mail.auth_payloads;
DROP TABLE mail.outbox;
DROP SCHEMA mail;
DROP TABLE activity.node_inbox;
-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    DROP TABLE activity.event_subjects;
    DROP TABLE activity.events;
    DROP FUNCTION activity.drop_partitions_before(date);
    DROP FUNCTION activity.ensure_partition(date);
    DROP FUNCTION activity.refuse_change();
    DROP SCHEMA activity;
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd
REVOKE SELECT (key, value) ON platform.settings FROM halvo_activity_owner;
REVOKE USAGE ON SCHEMA platform FROM halvo_activity_owner;
DROP TABLE platform.settings;

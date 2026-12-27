-- TASK-0539: the daemon settings an admin changes in the panel, and what the
-- node says about them (SPEC-0017 D9 to D11).
--   configured         the values set in the panel; a member that is absent is
--                      not set, so the node uses its local value or default.
--   changed_revision   infra.nodes.settings_revision of the last change; NULL:
--                      never changed.
--   status             the node's answer to the settings_revision in
--                      outcome_revision, in the enrollment outcome_epoch. It
--                      counts only for the current enrollment and from
--                      changed_revision on; until then the change is pending.
--   rejected_fields    the refused fields of that answer: {field, code}.
--   listeners          the listener addresses of the last changes and which of
--                      them the node uses, so that a refused change gives the
--                      node its previous public address back.
--   open_listeners     previous listeners the node still serves for a while.
--   effective          the values in force of the last runtime report; NULL:
--                      none reported.
--   locked_fields      the locked fields of the last runtime report, all of
--                      them. infra.nodes.remote_settings_locked_fields keeps
--                      the ones the previous release knows.
-- A node without a row has no settings of the panel and has reported nothing.
-- A row is only written with the row of its node locked.
--
-- Expand only: a new table that the previous release ignores.

-- +goose Up
CREATE TABLE infra.node_daemon_settings (
    node_id          text PRIMARY KEY REFERENCES infra.nodes (id) ON DELETE CASCADE,
    configured       jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(configured) = 'object'),
    changed_revision bigint CHECK (changed_revision > 0),
    status           text CHECK (status IN ('applied', 'rejected', 'rolled_back')),
    rejected_fields  jsonb NOT NULL DEFAULT '[]' CHECK (CASE WHEN jsonb_typeof(rejected_fields) = 'array' THEN jsonb_array_length(rejected_fields) <= 32 ELSE false END),
    outcome_revision bigint CHECK (outcome_revision > 0),
    outcome_epoch    bigint,
    listeners        jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(listeners) = 'object'),
    open_listeners   jsonb NOT NULL DEFAULT '[]' CHECK (CASE WHEN jsonb_typeof(open_listeners) = 'array' THEN jsonb_array_length(open_listeners) <= 8 ELSE false END),
    effective        jsonb CHECK (CASE WHEN jsonb_typeof(effective) = 'array' THEN jsonb_array_length(effective) <= 128 ELSE effective IS NULL END),
    locked_fields    text[] CHECK (cardinality(locked_fields) <= 64),
    CHECK ((status IS NULL) = (outcome_revision IS NULL) AND (status IS NULL) = (outcome_epoch IS NULL))
);

-- +goose Down
DROP TABLE infra.node_daemon_settings;

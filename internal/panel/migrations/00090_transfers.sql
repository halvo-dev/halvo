-- Server transfers between nodes (SPEC-0011 D1–D13, D24–D27, D30, D35–D37,
-- D40–D42; TASK-0105).
--
-- Expand only (01 §4): new tables and nullable columns, CHECKs that only
-- gain values. The previous release never writes a transfer, a transfer
-- hold or a transfer command and keeps working on this schema after a
-- rollback (self-update, ADR-0022).
--
--   servers.transfer_batches  D12: one row per batch.
--   servers.transfers         D1: the persisted state machine, one
--                             non-terminal transfer per server (partial
--                             unique index); the current attempt's command
--                             IDs and its sealed stream token (S-13).
--   servers.transfer_cleanups D27, D37: per-node cleanup records: the
--                             source's DeleteServer after committed
--                             (pending_transfer_cleanup), the target's
--                             CancelTransfer after a revert
--                             (reverted_transfer_cleanup), and the
--                             CancelTransfer of a cancel or a failure on
--                             either side (canceled_transfer_cleanup);
--                             reconciled from the node's Hello until done.
--   infra.allocations         D2, D36: hold states transfer (a target
--                             allocation held for the transfer) and
--                             transfer_source (a source allocation kept
--                             reserved from the commit until final), tied
--                             to the transfer by hold_transfer_id.
--   servers.dedicated_cores   D2, D6, D36: transfer_role target (cores
--                             reserved on the target until the commit) and
--                             source (the source's cores kept from the
--                             commit until final).
--   servers.commands          the transfer commands 40–43 and the cleanup
--                             DeleteServer, bound to one node (S-04, D27).
--   infra.nodes               D40: the SPKI SHA-256 of the node's data-path
--                             certificate from its latest Hello.
--   activity.event_subjects   D42: subject types transfer and
--                             transfer_batch, as DDL of halvo_activity_owner
--                             like 00066 (SPEC-0008 D55).
--   mail.outbox               D42: template transfer_finished (notify lane).

-- +goose Up
CREATE TABLE servers.transfer_batches (
    id             text PRIMARY KEY CHECK (id ~ '^tfb_[0-9a-z]{26}$'),
    target_node_id text NOT NULL REFERENCES infra.nodes (id),
    requested_by   text REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL
);

CREATE TABLE servers.transfers (
    id                         text PRIMARY KEY CHECK (id ~ '^trf_[0-9a-z]{26}$'),
    server_id                  text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    source_node_id             text NOT NULL REFERENCES infra.nodes (id),
    target_node_id             text NOT NULL REFERENCES infra.nodes (id),
    batch_id                   text REFERENCES servers.transfer_batches (id) ON DELETE SET NULL,
    state                      text NOT NULL CHECK (state IN ('pending', 'claimed', 'source_stopped', 'streaming', 'verified',
                                   'committing', 'committed', 'source_cleaned', 'done', 'failed', 'canceling', 'canceled',
                                   'commit_failed', 'reverting', 'reverted')),
    -- The terminal state a canceling transfer ends in: canceled for an admin
    -- cancel, failed for the cleanup of a failed transfer (D30).
    cancel_outcome             text CHECK (cancel_outcome IN ('canceled', 'failed')),
    phase                      text CHECK (phase IN ('claimed', 'source_stopped', 'streaming', 'verifying', 'verified',
                                   'publishing', 'published')),
    attempt                    integer NOT NULL DEFAULT 0 CHECK (attempt BETWEEN 0 AND 4),
    error_code                 text CHECK (error_code IS NULL OR octet_length(error_code) <= 64),
    bytes_done                 bigint NOT NULL DEFAULT 0 CHECK (bytes_done >= 0),
    bytes_total                bigint NOT NULL DEFAULT 0 CHECK (bytes_total >= 0),
    skipped_special_files      bigint NOT NULL DEFAULT 0 CHECK (skipped_special_files >= 0),
    skipped_symlinks           bigint NOT NULL DEFAULT 0 CHECK (skipped_symlinks >= 0),
    take_node_local_repository boolean NOT NULL,
    start_on_completion        boolean NOT NULL,
    requested_by               text REFERENCES auth.users (id) ON DELETE SET NULL,
    -- The data-path token of the current attempt (scope transfer, aud the
    -- target): its jti goes into PrepareTransferIn, the token itself,
    -- envelope-encrypted, into TransferOut (D4, D47(2), S-13).
    token_jti                  text CHECK (token_jti IS NULL OR octet_length(token_jti) BETWEEN 1 AND 64),
    token_sealed               bytea,
    prepare_command_id         text,
    out_command_id             text,
    commit_command_id          text,
    -- The earliest time the engine acts again (retry backoff, D10, D24).
    next_step_at               timestamptz,
    committing_since           timestamptz,
    -- D37: what the target's CancelTransfer found before a revert.
    target_cancel_state        text CHECK (target_cancel_state IN ('staging', 'published', 'unknown')),
    -- D2: the target allocation that becomes the primary at the commit;
    -- D24: the source primary the commit replaced, restored by a revert.
    target_primary_id          text,
    source_primary_id          text,
    created_at                 timestamptz NOT NULL,
    started_at                 timestamptz,
    finished_at                timestamptz,
    CHECK (source_node_id <> target_node_id),
    CHECK ((state IN ('done', 'failed', 'canceled', 'reverted')) = (finished_at IS NOT NULL)),
    CHECK ((state = 'canceling') = (cancel_outcome IS NOT NULL)),
    CHECK ((token_jti IS NULL) = (token_sealed IS NULL))
);
-- D1, D49: one transfer per server in the conflict state (non-terminal and
-- not yet committed; after committed the server is live on the target).
CREATE UNIQUE INDEX transfers_active ON servers.transfers (server_id)
    WHERE state NOT IN ('done', 'failed', 'canceled', 'reverted', 'committed', 'source_cleaned');
CREATE INDEX transfers_list ON servers.transfers (created_at DESC, id DESC);
CREATE INDEX transfers_server ON servers.transfers (server_id, created_at DESC);
CREATE INDEX transfers_batch ON servers.transfers (batch_id) WHERE batch_id IS NOT NULL;
CREATE INDEX transfers_open ON servers.transfers (state) WHERE state NOT IN ('done', 'failed', 'canceled', 'reverted');
CREATE INDEX transfers_source ON servers.transfers (source_node_id);
CREATE INDEX transfers_target ON servers.transfers (target_node_id);

-- The records outlive the server's deletion: its purge waits until they are
-- done (servers.servers.purge_after_cleanup); deleting a node drops its
-- records (D49).
CREATE TABLE servers.transfer_cleanups (
    transfer_id text NOT NULL REFERENCES servers.transfers (id) ON DELETE CASCADE,
    node_id     text NOT NULL REFERENCES infra.nodes (id) ON DELETE CASCADE,
    server_id   text NOT NULL,
    kind        text NOT NULL CHECK (kind IN ('pending_transfer_cleanup', 'reverted_transfer_cleanup', 'canceled_transfer_cleanup')),
    command_id  text,
    attempts    integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    retry_at    timestamptz,
    -- D37: the CancelTransferOutcome state of the finishing result.
    result      text CHECK (result IN ('staging', 'published', 'unknown')),
    created_at  timestamptz NOT NULL,
    done_at     timestamptz,
    PRIMARY KEY (transfer_id, node_id)
);
CREATE INDEX transfer_cleanups_open ON servers.transfer_cleanups (node_id, server_id) WHERE done_at IS NULL;

-- A confirmed deletion of a server with an open transfer cleanup record:
-- the purge runs once the records are done (review M2).
ALTER TABLE servers.servers ADD COLUMN purge_after_cleanup boolean NOT NULL DEFAULT false;

ALTER TABLE servers.commands ADD COLUMN transfer_id text;
CREATE INDEX commands_transfer ON servers.commands (transfer_id) WHERE transfer_id IS NOT NULL;
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install',
    'reinstall', 'update_resources', 'restart', 'kill', 'delete', 'console',
    'transfer_prepare', 'transfer_out', 'transfer_commit', 'transfer_cancel', 'transfer_cleanup'));

ALTER TABLE infra.allocations ADD COLUMN hold_transfer_id text;
ALTER TABLE infra.allocations DROP CONSTRAINT allocations_hold_state_check;
ALTER TABLE infra.allocations ADD CONSTRAINT allocations_hold_state_check
    CHECK (hold_state IS NULL OR hold_state IN ('pending', 'running', 'releasing', 'transfer', 'transfer_source'));
ALTER TABLE infra.allocations ADD CONSTRAINT allocations_transfer_hold
    CHECK ((hold_transfer_id IS NOT NULL) = (hold_state IS NOT NULL AND hold_state IN ('transfer', 'transfer_source')));
CREATE INDEX allocations_hold_transfer ON infra.allocations (hold_transfer_id) WHERE hold_transfer_id IS NOT NULL;

ALTER TABLE servers.dedicated_cores
    ADD COLUMN transfer_id text,
    ADD COLUMN transfer_role text CHECK (transfer_role IN ('target', 'source')),
    ADD CONSTRAINT dedicated_cores_transfer CHECK ((transfer_id IS NULL) = (transfer_role IS NULL));

ALTER TABLE infra.nodes ADD COLUMN data_tls_spki_sha256 bytea CHECK (data_tls_spki_sha256 IS NULL OR length(data_tls_spki_sha256) = 32);

-- +goose StatementBegin
DO $$
DECLARE
    app text := current_user;
BEGIN
    EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT FALSE, SET TRUE', app);
    SET LOCAL ROLE halvo_activity_owner;
    ALTER TABLE activity.event_subjects DROP CONSTRAINT event_subjects_subject_type_check;
    ALTER TABLE activity.event_subjects ADD CONSTRAINT event_subjects_subject_type_check
        CHECK (subject_type IN ('server', 'user', 'backup', 'allocation', 'subuser', 'schedule', 'task', 'database', 'database_host',
                                'node', 'egg', 'backup_target', 'webhook', 'api_key',
                                'passkey', 'ssh_key', 'identity', 'identity_provider', 'session', 'role',
                                'transfer', 'transfer_batch'));
    RESET ROLE;
    EXECUTE format('REVOKE halvo_activity_owner FROM %I', app);
END $$;
-- +goose StatementEnd

ALTER TABLE mail.outbox DROP CONSTRAINT outbox_template_check;
ALTER TABLE mail.outbox ADD CONSTRAINT outbox_template_check CHECK (template IN (
    'account_setup', 'password_reset', 'password_changed', 'subuser_added', 'subuser_removed',
    'install_finished', 'reinstall_finished', 'backup_finished', 'restore_finished', 'test',
    'email_mfa_code', 'recovery_code_used', 'passkey_suspect', 'factor_added', 'factor_removed',
    'email_change_confirm', 'email_change_notice', 'transfer_finished'));

-- +goose Down
-- The activity subject-type CHECK stays widened (append-only activity,
-- SPEC-0008 D46), as in 00070.
DELETE FROM mail.outbox WHERE template = 'transfer_finished';
ALTER TABLE mail.outbox DROP CONSTRAINT outbox_template_check;
ALTER TABLE mail.outbox ADD CONSTRAINT outbox_template_check CHECK (template IN (
    'account_setup', 'password_reset', 'password_changed', 'subuser_added', 'subuser_removed',
    'install_finished', 'reinstall_finished', 'backup_finished', 'restore_finished', 'test',
    'email_mfa_code', 'recovery_code_used', 'passkey_suspect', 'factor_added', 'factor_removed',
    'email_change_confirm', 'email_change_notice'));
ALTER TABLE infra.nodes DROP COLUMN data_tls_spki_sha256;
DELETE FROM servers.dedicated_cores WHERE transfer_role = 'target';
UPDATE servers.dedicated_cores SET transfer_id = NULL, transfer_role = NULL;
ALTER TABLE servers.dedicated_cores DROP CONSTRAINT dedicated_cores_transfer, DROP COLUMN transfer_role, DROP COLUMN transfer_id;
UPDATE infra.allocations SET hold_server_id = NULL, hold_state = NULL, hold_transfer_id = NULL
    WHERE hold_state IN ('transfer', 'transfer_source');
DROP INDEX infra.allocations_hold_transfer;
ALTER TABLE infra.allocations DROP CONSTRAINT allocations_transfer_hold;
ALTER TABLE infra.allocations DROP CONSTRAINT allocations_hold_state_check;
ALTER TABLE infra.allocations ADD CONSTRAINT allocations_hold_state_check
    CHECK (hold_state IS NULL OR hold_state IN ('pending', 'running', 'releasing'));
ALTER TABLE infra.allocations DROP COLUMN hold_transfer_id;
DELETE FROM servers.commands WHERE action IN ('transfer_prepare', 'transfer_out', 'transfer_commit', 'transfer_cancel', 'transfer_cleanup');
ALTER TABLE servers.commands DROP CONSTRAINT commands_action_check;
ALTER TABLE servers.commands ADD CONSTRAINT commands_action_check CHECK (action IN ('create', 'start', 'stop', 'install',
    'reinstall', 'update_resources', 'restart', 'kill', 'delete', 'console'));
DROP INDEX servers.commands_transfer;
ALTER TABLE servers.commands DROP COLUMN transfer_id;
ALTER TABLE servers.servers DROP COLUMN purge_after_cleanup;
DROP TABLE servers.transfer_cleanups;
DROP TABLE servers.transfers;
DROP TABLE servers.transfer_batches;

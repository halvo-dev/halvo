-- SPEC-0007 D67: restart-safe, node-bound desired settings and acknowledgements.
-- +goose Up
ALTER TABLE infra.nodes ADD COLUMN settings_revision bigint NOT NULL DEFAULT 1 CHECK (settings_revision > 0);
CREATE TABLE infra.panel_protection (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 tuples jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(tuples)='array' AND jsonb_array_length(tuples)<=64)
);
INSERT INTO infra.panel_protection(singleton) VALUES(true);
CREATE TABLE infra.node_settings_delivery (
 node_id text PRIMARY KEY REFERENCES infra.nodes(id) ON DELETE CASCADE,
 revision bigint NOT NULL CHECK(revision>0),
 acked boolean NOT NULL DEFAULT false,
 epoch bigint,
 command_id text UNIQUE,
 expires_at timestamptz,
 payload bytea,
 next_attempt_at timestamptz NOT NULL DEFAULT 'epoch'
);
INSERT INTO infra.node_settings_delivery(node_id,revision) SELECT id,settings_revision FROM infra.nodes;
CREATE INDEX node_settings_pending ON infra.node_settings_delivery(next_attempt_at,node_id) WHERE NOT acked;

-- +goose StatementBegin
CREATE FUNCTION infra.node_settings_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.settings_revision < OLD.settings_revision THEN
  RAISE EXCEPTION 'node settings revision cannot decrease';
 END IF;
 IF ROW(NEW.disk_overallocation_percent,NEW.memory_overallocation_percent,NEW.reserved_shared_cores,NEW.memory_reserve_mib,NEW.backup_upload_limit_kib,NEW.backup_download_limit_kib,NEW.backup_local_max_bytes,NEW.auto_allocation_enabled,NEW.auto_allocation_port_start,NEW.auto_allocation_port_end,NEW.public_url,NEW.api_port,NEW.sftp_port,NEW.enrollment_epoch)
 IS DISTINCT FROM ROW(OLD.disk_overallocation_percent,OLD.memory_overallocation_percent,OLD.reserved_shared_cores,OLD.memory_reserve_mib,OLD.backup_upload_limit_kib,OLD.backup_download_limit_kib,OLD.backup_local_max_bytes,OLD.auto_allocation_enabled,OLD.auto_allocation_port_start,OLD.auto_allocation_port_end,OLD.public_url,OLD.api_port,OLD.sftp_port,OLD.enrollment_epoch) THEN
  NEW.settings_revision=greatest(NEW.settings_revision,OLD.settings_revision+1);
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER node_settings_revision BEFORE UPDATE ON infra.nodes FOR EACH ROW EXECUTE FUNCTION infra.node_settings_revision();

-- +goose StatementBegin
CREATE FUNCTION infra.queue_node_settings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO infra.node_settings_delivery(node_id,revision) VALUES(NEW.id,NEW.settings_revision)
 ON CONFLICT(node_id) DO UPDATE SET revision=EXCLUDED.revision,acked=false,epoch=NULL,command_id=NULL,expires_at=NULL,payload=NULL,next_attempt_at='epoch';
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER node_settings_insert AFTER INSERT ON infra.nodes FOR EACH ROW EXECUTE FUNCTION infra.queue_node_settings();
CREATE TRIGGER node_settings_change AFTER UPDATE ON infra.nodes FOR EACH ROW WHEN(OLD.settings_revision IS DISTINCT FROM NEW.settings_revision) EXECUTE FUNCTION infra.queue_node_settings();

-- Protection changes are rare administrative writes. Locking nodes in
-- one stable order serializes their revisions; no network effects occur here.
-- +goose StatementBegin
CREATE FUNCTION infra.invalidate_node_settings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM id FROM infra.nodes ORDER BY id FOR UPDATE;
 UPDATE infra.nodes SET settings_revision=settings_revision+1;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER panel_protection_change AFTER UPDATE ON infra.panel_protection FOR EACH STATEMENT EXECUTE FUNCTION infra.invalidate_node_settings();

-- +goose Down
DROP TRIGGER panel_protection_change ON infra.panel_protection;
DROP TRIGGER node_settings_change ON infra.nodes;
DROP TRIGGER node_settings_insert ON infra.nodes;
DROP TRIGGER node_settings_revision ON infra.nodes;
DROP FUNCTION infra.invalidate_node_settings();
DROP FUNCTION infra.queue_node_settings();
DROP FUNCTION infra.node_settings_revision();
DROP TABLE infra.node_settings_delivery;
DROP TABLE infra.panel_protection;
ALTER TABLE infra.nodes DROP COLUMN settings_revision;

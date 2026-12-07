-- SPEC-0007 D71: a restored panel must advance above daemon-persisted revisions.
-- Expand-only: existing writers and the persistent outbox remain compatible.
-- +goose Up
ALTER TABLE infra.nodes ALTER COLUMN settings_revision SET DEFAULT floor(extract(epoch FROM clock_timestamp())*1000000)::bigint;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION infra.node_settings_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.settings_revision < OLD.settings_revision THEN
  RAISE EXCEPTION 'node settings revision cannot decrease';
 END IF;
 IF NEW.settings_revision IS DISTINCT FROM OLD.settings_revision OR
 ROW(NEW.disk_overallocation_percent,NEW.memory_overallocation_percent,NEW.reserved_shared_cores,NEW.memory_reserve_mib,NEW.backup_upload_limit_kib,NEW.backup_download_limit_kib,NEW.backup_local_max_bytes,NEW.auto_allocation_enabled,NEW.auto_allocation_port_start,NEW.auto_allocation_port_end,NEW.public_url,NEW.api_port,NEW.sftp_port,NEW.enrollment_epoch)
 IS DISTINCT FROM ROW(OLD.disk_overallocation_percent,OLD.memory_overallocation_percent,OLD.reserved_shared_cores,OLD.memory_reserve_mib,OLD.backup_upload_limit_kib,OLD.backup_download_limit_kib,OLD.backup_local_max_bytes,OLD.auto_allocation_enabled,OLD.auto_allocation_port_start,OLD.auto_allocation_port_end,OLD.public_url,OLD.api_port,OLD.sftp_port,OLD.enrollment_epoch) THEN
  NEW.settings_revision=greatest(NEW.settings_revision,OLD.settings_revision+1,floor(extract(epoch FROM clock_timestamp())*1000000)::bigint);
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE infra.nodes ALTER COLUMN settings_revision SET DEFAULT 1;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION infra.node_settings_revision() RETURNS trigger LANGUAGE plpgsql AS $$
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

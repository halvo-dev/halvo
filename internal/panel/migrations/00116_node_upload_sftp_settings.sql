-- TASK-0538. Defaults preserve the upload and SFTP behavior of older panels.
-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN upload_limit_mib integer NOT NULL DEFAULT 0 CHECK (upload_limit_mib BETWEEN 0 AND 1048576),
    ADD COLUMN sftp_max_sessions_per_user_server integer NOT NULL DEFAULT 4 CHECK (sftp_max_sessions_per_user_server BETWEEN 1 AND 128),
    ADD COLUMN sftp_max_authenticating_connections_per_ip integer NOT NULL DEFAULT 8 CHECK (sftp_max_authenticating_connections_per_ip BETWEEN 1 AND 256),
    ADD COLUMN sftp_key_only boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE infra.nodes
    DROP COLUMN upload_limit_mib,
    DROP COLUMN sftp_max_sessions_per_user_server,
    DROP COLUMN sftp_max_authenticating_connections_per_ip,
    DROP COLUMN sftp_key_only;

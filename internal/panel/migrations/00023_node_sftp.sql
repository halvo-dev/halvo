-- The SFTP listener a node reports in Hello (SPEC-0003 § Behavior 5.1, D37):
-- both NULL until the first Hello with sftp set, and again after a Hello
-- without it (SFTP disabled).

-- +goose Up
ALTER TABLE infra.nodes
    ADD COLUMN sftp_port integer CHECK (sftp_port IS NULL OR sftp_port BETWEEN 1 AND 65535),
    ADD COLUMN sftp_host_key_fingerprint text
        CHECK (sftp_host_key_fingerprint IS NULL OR sftp_host_key_fingerprint ~ '^SHA256:[A-Za-z0-9+/]{43}$'),
    ADD CONSTRAINT nodes_sftp CHECK ((sftp_port IS NULL) = (sftp_host_key_fingerprint IS NULL));

-- +goose Down
ALTER TABLE infra.nodes
    DROP CONSTRAINT nodes_sftp,
    DROP COLUMN sftp_host_key_fingerprint,
    DROP COLUMN sftp_port;

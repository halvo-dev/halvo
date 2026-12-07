-- SPEC-0004 D90, TASK-0343: additive history alongside the latest sample.
-- +goose Up
CREATE TABLE servers.resource_history (
    server_id       text NOT NULL REFERENCES servers.servers (id) ON DELETE CASCADE,
    minute          timestamptz NOT NULL CHECK (minute = date_trunc('minute', minute, 'UTC')),
    cpu_percent     double precision NOT NULL CHECK (cpu_percent >= 0 AND cpu_percent < 'Infinity'::double precision),
    memory_bytes    bigint NOT NULL CHECK (memory_bytes >= 0),
    disk_bytes      bigint CHECK (disk_bytes >= 0),
    rx_bytes_per_s  double precision NOT NULL CHECK (rx_bytes_per_s >= 0 AND rx_bytes_per_s < 'Infinity'::double precision),
    tx_bytes_per_s  double precision NOT NULL CHECK (tx_bytes_per_s >= 0 AND tx_bytes_per_s < 'Infinity'::double precision),
    PRIMARY KEY (server_id, minute)
);
CREATE INDEX resource_history_prune ON servers.resource_history (minute, server_id);

-- +goose Down
DROP TABLE servers.resource_history;

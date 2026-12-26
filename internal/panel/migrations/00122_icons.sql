-- Server and egg icons (F2-UI-01; TASK-0571; S-07).
--
-- Expand only (01 §4): two new tables, so the previous release keeps working
-- on this schema after a rollback. It never names them; an egg or server it
-- deletes takes its icon along (ON DELETE CASCADE).
--
-- A row holds the PNG the panel encoded from an uploaded or fetched picture,
-- never the bytes it received. Each module is the only reader and writer of
-- its own table. png has the bound of IconInfo.size_bytes in the API.

-- +goose Up
CREATE TABLE eggs.egg_icons (
    egg_id     text PRIMARY KEY REFERENCES eggs.eggs (id) ON DELETE CASCADE,
    png        bytea NOT NULL CHECK (octet_length(png) BETWEEN 8 AND 1048576),
    sha256     bytea NOT NULL CHECK (octet_length(sha256) = 32),
    width      integer NOT NULL CHECK (width BETWEEN 1 AND 512),
    height     integer NOT NULL CHECK (height BETWEEN 1 AND 512),
    updated_at timestamptz NOT NULL
);
CREATE TABLE servers.server_icons (
    server_id  text PRIMARY KEY REFERENCES servers.servers (id) ON DELETE CASCADE,
    png        bytea NOT NULL CHECK (octet_length(png) BETWEEN 8 AND 1048576),
    sha256     bytea NOT NULL CHECK (octet_length(sha256) = 32),
    width      integer NOT NULL CHECK (width BETWEEN 1 AND 512),
    height     integer NOT NULL CHECK (height BETWEEN 1 AND 512),
    updated_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE servers.server_icons;
DROP TABLE eggs.egg_icons;

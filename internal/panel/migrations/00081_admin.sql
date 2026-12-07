-- Branding images (SPEC-0010 D17, D32, D47, D55; TASK-0092; S-07).
--
-- Expand only (01 §4): one new table, so the previous release keeps
-- working after a rollback (it never reads it and serves no branding).
--
-- A row holds the re-encoded PNG of the logo or the favicon: the upload is
-- decoded under the D32 bounds and encoded again by the panel, so the
-- stored bytes never are the uploaded bytes. The admin module is the only
-- writer (PUT/DELETE /api/application/settings/branding/{asset}); GET
-- /branding/{asset}.png serves png as image/png. The size bound is the
-- largest PNG the encoder writes for 1024 × 1024 RGBA pixels with margin.
-- The health tables of D47 are TASK-0093's (00082, D55).

-- +goose Up
CREATE TABLE platform.branding (
    asset      text PRIMARY KEY CHECK (asset IN ('logo', 'favicon')),
    png        bytea NOT NULL CHECK (octet_length(png) BETWEEN 8 AND 8388608),
    sha256     bytea NOT NULL CHECK (length(sha256) = 32),
    width      integer NOT NULL CHECK (width BETWEEN 1 AND 1024),
    height     integer NOT NULL CHECK (height BETWEEN 1 AND 1024),
    updated_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE platform.branding;

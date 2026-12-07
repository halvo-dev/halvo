-- Token buckets per key (ADR-0026: rate-limit state lives in the
-- database): the per-node AuthenticateSftp budget of SPEC-0003 § Limits
-- (20/s, burst 50). key = SHA-256 of the class and the subject; there is
-- no global key (S-09).

-- +goose Up
CREATE TABLE platform.rate_buckets (
    key         bytea PRIMARY KEY CHECK (length(key) = 32),
    tokens      double precision NOT NULL CHECK (tokens >= 0),
    refilled_at timestamptz NOT NULL
);
CREATE INDEX rate_buckets_refilled ON platform.rate_buckets (refilled_at);

-- +goose Down
DROP TABLE platform.rate_buckets;

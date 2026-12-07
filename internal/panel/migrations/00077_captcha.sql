-- The proof-of-work redemptions of the built-in captcha (SPEC-0009 D15,
-- D48, D59, D71, D94; TASK-0152; T-B01, T-B06, T-B13, S-07, S-09).
--
-- Expand only (01 §4): one new table that the previous release never
-- reads, so a rollback keeps working.
--
-- auth.pow_redeemed: the SHA-256 of every redeemed v1 challenge (the 38
-- challenge bytes, not the MAC). A redemption is one atomic
-- INSERT … ON CONFLICT DO NOTHING; the primary key makes a second
-- redemption of the same challenge insert nothing (single use, D48). A row
-- is kept until the challenge's expiry + 1 min (keep_until) and pruned
-- afterwards; an expired challenge is refused by the verifier before it is
-- redeemed, so a pruned row can never be redeemed again.
--
-- Lock order (internal/panel/auth/rootguard.go, next to keepUsableRoot):
-- the redemption is a lone autocommit statement that runs before the
-- request's first transaction; it holds no lock of that order and takes
-- none while one is held.

-- +goose Up
CREATE TABLE auth.pow_redeemed (
    challenge_sha256 bytea PRIMARY KEY CHECK (octet_length(challenge_sha256) = 32),
    keep_until       timestamptz NOT NULL
);
CREATE INDEX pow_redeemed_keep_until ON auth.pow_redeemed (keep_until);

-- +goose Down
DROP TABLE auth.pow_redeemed;

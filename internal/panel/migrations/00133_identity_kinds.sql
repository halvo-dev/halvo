-- TASK-0547: identity providers of the kinds facebook, x and bitbucket
-- (SPEC-0009 D99, D100, D104; T-A01).
--
-- Expand only (01 §4): two CHECKs accept three more values and one new CHECK is
-- about these values only, so the previous release keeps working after a
-- rollback. It answers the sign-in with such a provider with its neutral
-- failure page; its users need another login method until the update is back.
--
-- Facebook and X never give Halvo a confirmed email, so like Steam they create
-- no users and never link by email (D104).

-- +goose Up
ALTER TABLE auth.identity_providers
    DROP CONSTRAINT identity_providers_kind_check,
    ADD CONSTRAINT identity_providers_kind_check
        CHECK (kind IN ('oidc', 'discord', 'github', 'steam', 'facebook', 'x', 'bitbucket')),
    ADD CONSTRAINT identity_providers_without_email_check
        CHECK (kind NOT IN ('facebook', 'x') OR (NOT create_users AND NOT link_by_email));
ALTER TABLE auth.sessions
    DROP CONSTRAINT sessions_auth_method_check,
    ADD CONSTRAINT sessions_auth_method_check
        CHECK (auth_method IN ('password', 'passkey', 'oidc', 'discord', 'github', 'steam', 'recovery', 'facebook', 'x', 'bitbucket'));

-- +goose Down
-- The providers and the linked identities stay, disabled, for the next update.
-- The old CHECK comes back NOT VALID: it accepts the rows that are there, but
-- checks every new row and every update, so the old release can delete such a
-- provider and not change it. A session keeps running under the method that the
-- old release records for a kind it does not know.
UPDATE auth.identity_providers SET enabled = false WHERE kind IN ('facebook', 'x', 'bitbucket');
UPDATE auth.sessions SET auth_method = 'oidc' WHERE auth_method IN ('facebook', 'x', 'bitbucket');
ALTER TABLE auth.identity_providers
    DROP CONSTRAINT identity_providers_without_email_check,
    DROP CONSTRAINT identity_providers_kind_check,
    ADD CONSTRAINT identity_providers_kind_check
        CHECK (kind IN ('oidc', 'discord', 'github', 'steam')) NOT VALID;
ALTER TABLE auth.sessions
    DROP CONSTRAINT sessions_auth_method_check,
    ADD CONSTRAINT sessions_auth_method_check
        CHECK (auth_method IN ('password', 'passkey', 'oidc', 'discord', 'github', 'steam', 'recovery'));

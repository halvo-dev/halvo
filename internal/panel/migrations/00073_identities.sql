-- Identity providers, linked identities, OAuth state rows and the Steam
-- nonce replay table (SPEC-0009 D13, D14, D43, D44, D57, D63, D64, D69,
-- D78, D89; TASK-0083; T-A01, T-B12, S-09, S-13).
--
-- Expand only (01 §4): new tables and a relaxed CHECK, so the previous
-- release keeps working after a rollback (it never reads the tables, and a
-- passwordless account without setup_pending answers its login like an
-- unknown one).
--
-- auth.identity_providers: one OIDC, Discord, GitHub or Steam provider
-- (≤ 64, D13). The client secret is envelope-encrypted with the master key
-- (identity auth.idp/<id>/client_secret, S-13) and never returned. issuer
-- and discovery_url exist only for oidc; a provider with linked identities
-- keeps them (409 identity_provider_in_use, D43). ca_pem replaces the
-- system roots of the provider's policy client (D78). revision is bumped by
-- every update: a callback whose state row was written under another
-- revision is refused. Steam asserts no email, so it never creates users or
-- links by email (D14).
--
-- auth.identities: an external identity bound to (idp_id, issuer, subject)
-- (D43): issuer is the ID token's iss for oidc and the fixed adapter domain
-- (discord.com, github.com, steamcommunity.com) otherwise; unique, and one
-- identity per user and provider.
--
-- auth.oauth_states: the provider side of an oauth_login, oauth_link or
-- oauth_sudo ticket (auth.tickets, D63): the provider and its revision, the
-- browser (SHA-256 of the __Host-halvo_oauth cookie), the OIDC nonce and,
-- for oauth_link, the sudo ticket the link is bound to. The ticket's token
-- is the state parameter; consuming the ticket (DELETE … RETURNING) takes
-- the row with it. The PKCE verifier is never stored: it is derived from
-- the browser cookie and the ticket ID.
--
-- auth.steam_nonces: every accepted openid.response_nonce, kept 10 min
-- (D44); a nonce seen before is a replay.
--
-- auth.users: a passwordless account created by an identity provider
-- (create_users, D14) is not setup_pending, so the CHECK of 00040 becomes
-- "setup_pending implies no password".
--
-- Lock order (D31, D58): auth.users → auth.sessions → auth.tickets →
-- auth.identity_providers → auth.identities.

-- +goose Up
ALTER TABLE auth.users DROP CONSTRAINT users_setup_pending_hash;
ALTER TABLE auth.users ADD CONSTRAINT users_setup_pending_hash CHECK (NOT setup_pending OR password_hash IS NULL);

CREATE TABLE auth.identity_providers (
    id                     text PRIMARY KEY CHECK (id ~ '^idp_[0-9a-z]{26}$'),
    kind                   text NOT NULL CHECK (kind IN ('oidc', 'discord', 'github', 'steam')),
    name                   text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    client_id              text NOT NULL DEFAULT '' CHECK (octet_length(client_id) <= 256),
    client_secret_envelope bytea CHECK (client_secret_envelope IS NULL OR octet_length(client_secret_envelope) BETWEEN 1 AND 4096),
    issuer                 text CHECK (issuer IS NULL OR (octet_length(issuer) BETWEEN 9 AND 512 AND issuer ~ '^https://')),
    discovery_url          text CHECK (discovery_url IS NULL OR (octet_length(discovery_url) BETWEEN 9 AND 512 AND discovery_url ~ '^https://')),
    scopes                 text[] NOT NULL DEFAULT '{}' CHECK (cardinality(scopes) <= 16),
    allowed_algs           text[] NOT NULL DEFAULT ARRAY['RS256', 'ES256', 'EdDSA']::text[]
        CHECK (cardinality(allowed_algs) BETWEEN 1 AND 4 AND allowed_algs <@ ARRAY['RS256', 'ES256', 'EdDSA', 'PS256']::text[]),
    azp_required           boolean NOT NULL DEFAULT false,
    allow_private_network  boolean NOT NULL DEFAULT false,
    create_users           boolean NOT NULL DEFAULT false,
    link_by_email          boolean NOT NULL DEFAULT false,
    enabled                boolean NOT NULL DEFAULT false,
    ca_pem                 text CHECK (ca_pem IS NULL OR octet_length(ca_pem) BETWEEN 1 AND 65536),
    revision               bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at             timestamptz NOT NULL,
    updated_at             timestamptz NOT NULL,
    CHECK (kind = 'oidc' OR (issuer IS NULL AND discovery_url IS NULL)),
    CHECK (kind <> 'steam' OR (NOT create_users AND NOT link_by_email AND client_id = '' AND client_secret_envelope IS NULL))
);
CREATE INDEX identity_providers_enabled ON auth.identity_providers (enabled, id);

CREATE TABLE auth.identities (
    id            text PRIMARY KEY CHECK (id ~ '^ido_[0-9a-z]{26}$'),
    user_id       text NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    idp_id        text NOT NULL REFERENCES auth.identity_providers (id) ON DELETE CASCADE,
    issuer        text NOT NULL CHECK (octet_length(issuer) BETWEEN 1 AND 512),
    subject       text NOT NULL CHECK (octet_length(subject) BETWEEN 1 AND 255),
    external_name text CHECK (external_name IS NULL OR char_length(external_name) <= 191),
    created_at    timestamptz NOT NULL,
    UNIQUE (idp_id, issuer, subject),
    UNIQUE (user_id, idp_id)
);
CREATE INDEX identities_user ON auth.identities (user_id, created_at, id);

CREATE TABLE auth.oauth_states (
    ticket_id      text PRIMARY KEY REFERENCES auth.tickets (id) ON DELETE CASCADE,
    idp_id         text NOT NULL REFERENCES auth.identity_providers (id) ON DELETE CASCADE,
    idp_revision   bigint NOT NULL CHECK (idp_revision >= 1),
    browser_sha256 bytea NOT NULL CHECK (length(browser_sha256) = 32),
    nonce          text NOT NULL CHECK (nonce ~ '^[A-Za-z0-9_-]{43}$'),
    sudo_ticket_id text REFERENCES auth.tickets (id) ON DELETE CASCADE
);
CREATE INDEX oauth_states_idp ON auth.oauth_states (idp_id);
CREATE INDEX oauth_states_sudo ON auth.oauth_states (sudo_ticket_id) WHERE sudo_ticket_id IS NOT NULL;

CREATE TABLE auth.steam_nonces (
    nonce      text PRIMARY KEY CHECK (octet_length(nonce) BETWEEN 21 AND 255),
    expires_at timestamptz NOT NULL
);
CREATE INDEX steam_nonces_expiry ON auth.steam_nonces (expires_at);

-- +goose Down
DROP TABLE auth.steam_nonces;
DROP TABLE auth.oauth_states;
DROP TABLE auth.identities;
DROP TABLE auth.identity_providers;
UPDATE auth.users SET setup_pending = true WHERE password_hash IS NULL AND NOT setup_pending;
ALTER TABLE auth.users DROP CONSTRAINT users_setup_pending_hash;
ALTER TABLE auth.users ADD CONSTRAINT users_setup_pending_hash CHECK (setup_pending = (password_hash IS NULL));

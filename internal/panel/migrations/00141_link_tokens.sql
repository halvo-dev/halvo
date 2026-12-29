-- TASK-0615: the panel's side of a link token (SPEC-0016 D27) from the moment
-- it is made until it expires.
--   command_id     the GrantLinkToken that brings it to the node.
--   token_sha256   the only trace of the token: the token itself is shown once
--                  in the URL and stored nowhere.
--   epoch          the enrollment of the node the token was made for; only an
--                  answer from it counts (S-04).
--   owner_id       the owner of the server when the link was made; an owner has
--                  a share of the places of a node (S-09, S-11).
--   state          pending until the node answers, then active or refused;
--                  ended when nobody may have the link any more: its user or
--                  server was revoked or the request was given up (S-03).
-- The node alone decides about a request with the token; no state here opens
-- anything. The rows deliver the link and hold the limits. The node may hold a
-- link until it expires, whatever happened here, so a row is deleted only once
-- it has expired and counts until then in every state.
--
-- There are no foreign keys: a row lives 15 minutes, and a cascade would lock
-- rows in an order of its own. The triggers skip a row somebody else holds, so
-- a revocation never waits for a link; such a row is either being ended or
-- being answered, and the versions in it are checked again before a delivery
-- and by the node.
--
-- Expand only: a new schema that the previous release ignores. The triggers
-- also serve the revocations of the previous release, whose login gets its
-- rights on this schema only after all migrations: they run with the rights of
-- their owner, name every object with its schema and take nothing but the row
-- of the trigger.

-- +goose Up
CREATE SCHEMA linktokens;
CREATE TABLE linktokens.link_tokens (
    command_id       text PRIMARY KEY,
    token_sha256     bytea NOT NULL UNIQUE CHECK (octet_length(token_sha256) = 32),
    node_id          text NOT NULL,
    epoch            bigint NOT NULL,
    server_id        text NOT NULL,
    user_id          text NOT NULL,
    owner_id         text NOT NULL,
    operation        text NOT NULL CHECK (operation IN ('file_download', 'file_upload', 'backup_download')),
    path             text NOT NULL CHECK (octet_length(path) <= 4096),
    replace          boolean NOT NULL,
    backup_id        text NOT NULL,
    download_jti     text NOT NULL,
    auth_version     bigint NOT NULL CHECK (auth_version >= 1),
    grant_generation bigint NOT NULL CHECK (grant_generation >= 1),
    state            text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'active', 'refused', 'ended')),
    error_code       text,
    created_at       timestamptz NOT NULL,
    expires_at       timestamptz NOT NULL CHECK (expires_at > created_at AND expires_at <= created_at + interval '15 minutes'),
    CHECK ((operation = 'backup_download') = (path = '')),
    CHECK ((operation = 'backup_download') = (backup_id <> '' AND download_jti <> '')),
    CHECK ((operation = 'backup_download') OR (backup_id = '' AND download_jti = '')),
    CHECK (operation = 'file_upload' OR NOT replace),
    CHECK ((state = 'refused') = (error_code IS NOT NULL))
);
CREATE INDEX link_tokens_server ON linktokens.link_tokens (server_id);
CREATE INDEX link_tokens_user ON linktokens.link_tokens (user_id);
CREATE INDEX link_tokens_owner ON linktokens.link_tokens (owner_id, node_id);
CREATE INDEX link_tokens_expires ON linktokens.link_tokens (expires_at);

-- +goose StatementBegin
CREATE FUNCTION linktokens.end_user() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
 UPDATE linktokens.link_tokens SET state = 'ended' WHERE command_id IN (
  SELECT t.command_id FROM linktokens.link_tokens t WHERE t.user_id = OLD.id AND t.state IN ('pending', 'active') FOR UPDATE SKIP LOCKED);
 RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION linktokens.end_server() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
 UPDATE linktokens.link_tokens SET state = 'ended' WHERE command_id IN (
  SELECT t.command_id FROM linktokens.link_tokens t WHERE t.server_id = OLD.id AND t.state IN ('pending', 'active') FOR UPDATE SKIP LOCKED);
 RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION linktokens.end_user() FROM PUBLIC;
REVOKE ALL ON FUNCTION linktokens.end_server() FROM PUBLIC;
CREATE TRIGGER link_tokens_revoke AFTER UPDATE OF auth_version ON auth.users
    FOR EACH ROW WHEN (OLD.auth_version IS DISTINCT FROM NEW.auth_version) EXECUTE FUNCTION linktokens.end_user();
CREATE TRIGGER link_tokens_delete AFTER DELETE ON auth.users
    FOR EACH ROW EXECUTE FUNCTION linktokens.end_user();
CREATE TRIGGER link_tokens_revoke AFTER UPDATE OF grant_generation ON servers.servers
    FOR EACH ROW WHEN (OLD.grant_generation IS DISTINCT FROM NEW.grant_generation) EXECUTE FUNCTION linktokens.end_server();
CREATE TRIGGER link_tokens_delete AFTER DELETE ON servers.servers
    FOR EACH ROW EXECUTE FUNCTION linktokens.end_server();

-- +goose Down
DROP TRIGGER link_tokens_delete ON servers.servers;
DROP TRIGGER link_tokens_revoke ON servers.servers;
DROP TRIGGER link_tokens_delete ON auth.users;
DROP TRIGGER link_tokens_revoke ON auth.users;
DROP FUNCTION linktokens.end_server();
DROP FUNCTION linktokens.end_user();
DROP TABLE linktokens.link_tokens;
DROP SCHEMA linktokens;

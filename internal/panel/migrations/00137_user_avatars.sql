-- User avatars (F2-UI-02; SPEC-0009 D102, D104; TASK-0548; S-07).
--
-- Expand only (01 §4): one column with a default, one that may be empty and one
-- new schema, so the previous release keeps working on this schema after a
-- rollback. It never names them: a user it creates gets an avatar ID from the
-- default, and a user it deletes takes the picture along (ON DELETE CASCADE).
--
-- avatar_id stands in the address of a user's picture, which people see who
-- must not learn the user ID (SPEC-0005 D52, SPEC-0008 D4). It is random, and
-- every user has one, with or without a picture. The default is evaluated for
-- every row, so existing users get their own values too.
--
-- last_sign_in_at is when the user last completed a sign-in, with any method and
-- after the second factor; empty means not known. A membership shows a picture
-- only when it is later than the membership (SPEC-0009 D104): an account that
-- was added by its email address must not give away that it existed before.
-- Existing users get the start of their newest authenticated session, others
-- keep it empty and show initials to the members of a server until they sign in
-- again. While the previous release runs after a rollback, nobody writes it, so
-- a picture can only stay hidden for longer.
--
-- A row of profile.avatars holds the PNG the panel encoded from an uploaded
-- picture, never the bytes it received. version is random and new with every
-- upload; the address carries it, so that a browser does not keep showing the
-- picture before.

-- +goose Up
ALTER TABLE auth.users ADD COLUMN avatar_id text NOT NULL
    DEFAULT 'avt_' || left(replace(gen_random_uuid()::text, '-', ''), 26)
    CONSTRAINT users_avatar_id CHECK (avatar_id ~ '^avt_[0-9a-z]{26}$');
ALTER TABLE auth.users ADD CONSTRAINT users_avatar_id_key UNIQUE (avatar_id);
ALTER TABLE auth.users ADD COLUMN last_sign_in_at timestamptz;
UPDATE auth.users u SET last_sign_in_at = s.newest
FROM (SELECT user_id, max(created_at) AS newest FROM auth.sessions WHERE state = 'authenticated' GROUP BY user_id) s
WHERE s.user_id = u.id;

CREATE SCHEMA profile;
CREATE TABLE profile.avatars (
    user_id    text PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    png        bytea NOT NULL CHECK (octet_length(png) BETWEEN 8 AND 1048576),
    sha256     bytea NOT NULL CHECK (octet_length(sha256) = 32),
    width      integer NOT NULL CHECK (width BETWEEN 1 AND 512),
    height     integer NOT NULL CHECK (height BETWEEN 1 AND 512),
    version    text NOT NULL CHECK (version ~ '^[0-9a-f]{8}$'),
    updated_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE profile.avatars;
DROP SCHEMA profile;
ALTER TABLE auth.users DROP COLUMN last_sign_in_at;
ALTER TABLE auth.users DROP COLUMN avatar_id;

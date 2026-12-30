-- name: CreateUser :exec
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetUserByIdentifier :one
-- auth_version is the snapshot the login compares under the user row lock
-- after the (expensive, outside-transaction) password check (D28).
SELECT id, username, email, password_hash, root_admin, auth_version
FROM auth.users
WHERE username = sqlc.arg(identifier) OR email = sqlc.arg(identifier)
LIMIT 1;

-- name: GetUser :one
SELECT id, username, email, root_admin FROM auth.users WHERE id = $1;

-- name: UserExists :one
SELECT EXISTS (SELECT 1 FROM auth.users WHERE id = $1);

-- name: InsertSession :one
-- The only insert into auth.sessions (SPEC-0009 D39, D62): called only by
-- auth.Service.establish (EstablishSession and its transition path) and
-- rotateSession. auth_version is the user's auth_version, read under the
-- user row lock in the same transaction (SPEC-0003 D43, AC-34).
INSERT INTO auth.sessions (token_sha256, user_id, state, authenticated_factors, created_at,
                           last_seen_at, idle_expires_at, absolute_expires_at, ip, user_agent, auth_version,
                           public_id, auth_method, remember, policy_version)
VALUES (sqlc.arg(token_sha256), sqlc.arg(user_id), sqlc.arg(state), sqlc.arg(authenticated_factors), sqlc.arg(created_at),
        sqlc.arg(last_seen_at), sqlc.arg(idle_expires_at), sqlc.arg(absolute_expires_at), sqlc.arg(ip), sqlc.arg(user_agent),
        sqlc.arg(auth_version), sqlc.arg(public_id), sqlc.arg(auth_method), sqlc.arg(remember), sqlc.arg(policy_version))
RETURNING id;

-- name: TouchSession :one
-- Validates and extends a session in one statement (D7): the idle expiry
-- moves to now + idle (the remember idle for remember sessions, SPEC-0009
-- D55), never past the absolute expiry. A session whose auth_version is
-- not the user's is refused (SPEC-0009 D41, D72: a revocation bumps the
-- version and every other session logs in again). A session without a
-- public ID (written by an earlier release) gets fresh_public_id. Every
-- state is returned: the access matrix decides (SPEC-0009 D38).
UPDATE auth.sessions s
SET last_seen_at = sqlc.arg(now),
    idle_expires_at = LEAST(CASE WHEN s.remember THEN sqlc.arg(remember_idle_until)::timestamptz
                                 ELSE sqlc.arg(idle_until)::timestamptz END, s.absolute_expires_at),
    public_id = COALESCE(s.public_id, sqlc.arg(fresh_public_id)::text)
FROM auth.users u, auth.policy p
WHERE s.token_sha256 = sqlc.arg(token_sha256)
  AND u.id = s.user_id
  AND s.auth_version = u.auth_version
  AND s.idle_expires_at > sqlc.arg(now)
  AND s.absolute_expires_at > sqlc.arg(now)
RETURNING s.id, s.auth_version, s.idle_expires_at, s.absolute_expires_at, s.state, s.authenticated_factors,
          COALESCE(s.public_id, '')::text AS public_id, s.auth_method, s.remember, s.policy_version, s.created_at,
          p.version AS current_policy,
          COALESCE((SELECT max(k.expires_at) FROM auth.tickets k
                    WHERE k.session_id = s.id AND k.purpose = 'sudo' AND k.expires_at > sqlc.arg(now)),
                   'epoch'::timestamptz)::timestamptz AS sudo_until,
          u.id AS user_id, u.username, u.email, u.root_admin, (u.password_hash IS NOT NULL)::boolean AS has_password,
          (u.suspended_at IS NOT NULL)::boolean AS suspended;

-- name: DeleteSession :execrows
DELETE FROM auth.sessions WHERE token_sha256 = $1;

-- name: PruneSessions :execrows
-- Expired sessions (a pending one after its 10 min, SPEC-0009 D38) and
-- sessions a revocation left behind (auth_version not the user's, D72).
DELETE FROM auth.sessions s
WHERE s.absolute_expires_at <= $1 OR s.idle_expires_at <= $1
   OR s.auth_version <> (SELECT u.auth_version FROM auth.users u WHERE u.id = s.user_id);

-- name: LockedUntil :one
-- The latest lock among the given counters that is still inside the window.
SELECT locked_until
FROM auth.login_counters
WHERE key = ANY (sqlc.arg(keys)::bytea[])
  AND last_failure_at > sqlc.arg(window_start)::timestamptz
  AND locked_until > sqlc.arg(now)::timestamptz
ORDER BY locked_until DESC
LIMIT 1;

-- name: RecordLoginFailure :one
-- Counts one failure; a counter whose last failure is outside the window
-- starts again at 1.
INSERT INTO auth.login_counters AS c (key, kind, failures, last_failure_at, locked_until)
VALUES (sqlc.arg(key), sqlc.arg(kind), 1, sqlc.arg(now), NULL)
ON CONFLICT (key) DO UPDATE SET
    failures = CASE WHEN c.last_failure_at <= sqlc.arg(window_start) THEN 1 ELSE c.failures + 1 END,
    locked_until = CASE WHEN c.last_failure_at <= sqlc.arg(window_start) THEN NULL ELSE c.locked_until END,
    last_failure_at = EXCLUDED.last_failure_at
RETURNING failures;

-- name: LockCounter :exec
UPDATE auth.login_counters
SET locked_until = GREATEST(COALESCE(locked_until, sqlc.arg(locked_until)::timestamptz), sqlc.arg(locked_until)::timestamptz)
WHERE key = sqlc.arg(key);

-- name: ResetLoginCounter :exec
DELETE FROM auth.login_counters WHERE key = $1;

-- name: PruneLoginCounters :execrows
DELETE FROM auth.login_counters WHERE last_failure_at <= $1;

-- name: GetUserByUsername :one
-- SFTP authentication looks a user up by username only (SPEC-0003 D12).
SELECT id, username, email, password_hash, root_admin, auth_version
FROM auth.users WHERE username = $1;

-- name: GetUserCredentials :one
-- The password hash and the auth_version snapshot of a password change.
SELECT username, password_hash, auth_version FROM auth.users WHERE id = $1;

-- name: LockUserForShare :one
-- Credential issuance (session insert, token signing, SFTP grants) holds
-- the user row FOR SHARE until commit; a password change waits for it and
-- vice versa (SPEC-0003 D28). suspended refuses every issuance (SPEC-0009
-- D51, TASK-0155): a suspension takes the row FOR UPDATE, so it is serial
-- with every holder of this lock.
SELECT auth_version, root_admin, (suspended_at IS NOT NULL)::boolean AS suspended
FROM auth.users WHERE id = $1 FOR SHARE;

-- name: LockUserForSignIn :one
-- LockUserForShare for a transaction that signs the user in. It writes
-- last_sign_in_at (SetLastSignIn), so it takes the lock of that update at
-- once: two sign-ins of one user that both held the row FOR SHARE would wait
-- for each other. The foreign keys of other tables (FOR KEY SHARE) do not wait
-- for it.
SELECT auth_version, root_admin, (suspended_at IS NOT NULL)::boolean AS suspended
FROM auth.users WHERE id = $1 FOR NO KEY UPDATE;

-- name: SetLastSignIn :exec
-- Called only by auth.Service.establish for an authenticated session; the
-- transaction holds LockUserForSignIn or a stronger lock.
UPDATE auth.users SET last_sign_in_at = sqlc.arg(now)::timestamptz WHERE id = sqlc.arg(id);

-- name: LockUserForUpdate :one
-- The password change locks the user row exclusively (D28, § Behavior 6.1).
SELECT auth_version FROM auth.users WHERE id = $1 FOR UPDATE;

-- name: ValidSessionVersion :one
-- Re-validates a session inside an issuing transaction (D43): it still
-- exists, belongs to the user, is authenticated and not expired.
SELECT auth_version FROM auth.sessions
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id) AND state = 'authenticated'
  AND idle_expires_at > sqlc.arg(now) AND absolute_expires_at > sqlc.arg(now);

-- name: LockSessionForUpdate :one
-- The acting session of a session-changing transaction (rotation, state
-- transition, sudo, revocation; SPEC-0009 D41, D62), after the user row.
SELECT id, user_id, state, authenticated_factors, created_at, idle_expires_at, absolute_expires_at, ip, user_agent,
       auth_version, COALESCE(public_id, '')::text AS public_id, auth_method, remember, policy_version
FROM auth.sessions
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND idle_expires_at > sqlc.arg(now) AND absolute_expires_at > sqlc.arg(now)
FOR UPDATE;

-- name: DeleteSessionByID :execrows
-- The old row of a rotation or state transition (SPEC-0009 D62).
DELETE FROM auth.sessions WHERE id = $1;

-- name: DeleteOtherUserSessions :many
-- Every session of the user but the acting one (password change, session
-- deletion and revoke-others, SPEC-0009 D41, D62, D72).
DELETE FROM auth.sessions WHERE user_id = sqlc.arg(user_id) AND id <> sqlc.arg(keep)
RETURNING COALESCE(public_id, '')::text AS public_id;

-- name: RestampSession :execrows
-- A compliant session's policy stamp after a policy change (SPEC-0009 D40).
UPDATE auth.sessions SET policy_version = sqlc.arg(policy_version) WHERE id = sqlc.arg(id);

-- name: ListUserSessions :many
-- The sessions overview (SPEC-0009 D11): the user's live sessions in
-- public ID (creation) order, one keyset page.
SELECT s.id, s.public_id::text AS public_id, s.state, s.auth_method, s.remember, s.created_at, s.last_seen_at, s.ip, s.user_agent
FROM auth.sessions s JOIN auth.users u ON u.id = s.user_id
WHERE s.user_id = sqlc.arg(user_id) AND s.public_id IS NOT NULL
  AND s.auth_version = u.auth_version
  AND s.idle_expires_at > sqlc.arg(now) AND s.absolute_expires_at > sqlc.arg(now)
  AND s.public_id > sqlc.arg(after)::text
ORDER BY s.public_id
LIMIT sqlc.arg(max);

-- name: SessionsWithoutPublicID :many
-- Sessions written by an earlier release (00070, expand only).
SELECT id FROM auth.sessions WHERE user_id = $1 AND public_id IS NULL;

-- name: SetSessionPublicID :exec
UPDATE auth.sessions SET public_id = sqlc.arg(public_id) WHERE id = sqlc.arg(id) AND public_id IS NULL;

-- name: FindUserSessionByPublicID :one
SELECT id FROM auth.sessions WHERE user_id = sqlc.arg(user_id) AND public_id = sqlc.arg(public_id);

-- name: CurrentPolicy :one
-- The policy version of SPEC-0009 D40, D84.
SELECT version FROM auth.policy;

-- name: BumpPolicy :one
UPDATE auth.policy SET version = version + 1 RETURNING version;

-- name: BumpAuthVersion :one
-- A revocation of the user's sessions and credentials without a password
-- change (SPEC-0009 D41, D45, D72); the caller holds the user row FOR
-- UPDATE.
UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1 RETURNING auth_version;

-- name: GetUserState :one
-- The account facts the login state machine and compliance need.
SELECT id, username, email, root_admin, auth_version, (password_hash IS NOT NULL)::boolean AS has_password
FROM auth.users WHERE id = $1;

-- name: LockUserByUsernameForUpdate :one
-- The recovery CLI (SPEC-0009 D45) locks the account first.
SELECT id, username, email, root_admin, auth_version FROM auth.users WHERE username = $1 FOR UPDATE;

-- name: InsertTicket :exec
-- A purpose-bound ticket (SPEC-0009 D38); the caller holds the user row.
INSERT INTO auth.tickets (id, purpose, user_id, session_id, auth_version, token_sha256, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ConsumeTicket :one
-- Single use (SPEC-0009 D31): the ticket is gone whatever its binding;
-- the caller compares purpose, user, session and auth_version.
DELETE FROM auth.tickets WHERE token_sha256 = $1
RETURNING id, purpose, user_id, session_id, auth_version, created_at, expires_at;

-- name: FindOpenTicket :one
-- The unlocked pre-check of a ticket redeem (the redeem locks the user row
-- and consumes the ticket afterwards).
SELECT id, user_id FROM auth.tickets
WHERE token_sha256 = sqlc.arg(token_sha256) AND purpose = sqlc.arg(purpose) AND expires_at > sqlc.arg(now);

-- name: DeleteUserTickets :execrows
-- Every open ticket of a purpose of the user (a newer recovery ticket
-- replaces older ones).
DELETE FROM auth.tickets WHERE user_id = $1 AND purpose = $2;

-- name: SessionSudo :one
-- The sudo ticket of a session, if any (SPEC-0009 D9).
SELECT expires_at FROM auth.tickets WHERE session_id = $1 AND purpose = 'sudo';

-- name: DeleteSessionSudo :execrows
DELETE FROM auth.tickets WHERE session_id = $1 AND purpose = 'sudo';

-- name: PruneTickets :execrows
DELETE FROM auth.tickets WHERE expires_at <= $1;

-- name: OtherRootLogins :many
-- The root guard's candidates (SPEC-0009 D65, SPEC-0010 D26) under its
-- advisory lock: the other root admins with a login method — a password
-- (a setup-pending root has none, 00040) or a passkey that is not suspect
-- (the usernameless login, TASK-0082); the guard decides with the
-- password-login policy and the passkey availability whether they can log
-- in. A suspended root is no usable root (TASK-0155, SPEC-0010 D26, D50).
-- A linked identity counts while its provider is enabled (TASK-0083).
SELECT u.id, (u.password_hash IS NOT NULL)::boolean AS has_password,
       EXISTS (SELECT 1 FROM auth.passkeys p WHERE p.user_id = u.id AND NOT p.suspect)::boolean AS has_passkey,
       EXISTS (SELECT 1 FROM auth.identities i JOIN auth.identity_providers ip ON ip.id = i.idp_id
               WHERE i.user_id = u.id AND ip.enabled)::boolean AS has_identity
FROM auth.users u
WHERE u.root_admin AND u.id <> $1 AND u.suspended_at IS NULL
  AND (u.password_hash IS NOT NULL OR EXISTS (SELECT 1 FROM auth.passkeys p WHERE p.user_id = u.id AND NOT p.suspect)
       OR EXISTS (SELECT 1 FROM auth.identities i JOIN auth.identity_providers ip ON ip.id = i.idp_id
                  WHERE i.user_id = u.id AND ip.enabled))
ORDER BY u.id;

-- name: SetPassword :one
-- The new hash and auth_version + 1 in one statement, only if the version
-- is still the locked one. A passwordless account leaves setup_pending
-- with its first password (SPEC-0005 D17).
UPDATE auth.users
SET password_hash = sqlc.arg(password_hash), auth_version = auth_version + 1, password_changed_at = sqlc.arg(now),
    setup_pending = false
WHERE id = sqlc.arg(id) AND auth_version = sqlc.arg(auth_version)
RETURNING auth_version;

-- name: DeleteUserSessions :execrows
DELETE FROM auth.sessions WHERE user_id = $1;

-- name: UserVersions :many
-- The current auth_version of users for SFTP lease renewals. A suspended
-- user is left out, so every lease of the user is refused at its next
-- renewal (SPEC-0009 D51, TASK-0155).
SELECT id, auth_version, root_admin FROM auth.users
WHERE id = ANY (sqlc.arg(ids)::text[]) AND suspended_at IS NULL;

-- name: SnapshotUserVersions :many
-- One keyset page of the users with access to a server of a node: the
-- owners given and every root admin (M1 grants; SPEC-0003 § Behavior 6.4).
SELECT id, auth_version FROM auth.users
WHERE (root_admin OR id = ANY (sqlc.arg(owners)::text[])) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: FindUserByEmailForKeyShare :one
-- Find-or-create of a subuser invitation (SPEC-0005 D17, D37): the found
-- row FOR KEY SHARE, the lock the membership's foreign key takes anyway.
SELECT id FROM auth.users WHERE email = $1 FOR KEY SHARE;

-- name: InsertPasswordlessUser :execrows
-- The passwordless setup_pending account of D17. 0 rows when the username
-- or the email is taken (the caller retries or re-reads the email).
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at, setup_pending)
VALUES ($1, $2, $3, NULL, false, $4, true)
ON CONFLICT DO NOTHING;

-- name: LockUserByEmailForUpdate :one
-- halvo user set-password (D17) locks the account like a password change.
SELECT id, auth_version FROM auth.users WHERE email = $1 FOR UPDATE;

-- name: DirectoryUsers :many
-- One keyset page of the user directory (D23): prefix match on username or
-- email (the prefix is LIKE-escaped by the caller), ordered by ID.
SELECT id, username, email, root_admin, setup_pending, created_at FROM auth.users
WHERE (sqlc.arg(prefix)::text = '' OR username LIKE sqlc.arg(prefix) || '%' ESCAPE '\'
       OR email LIKE sqlc.arg(prefix) || '%' ESCAPE '\')
  AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(max);

-- name: DeleteSessionOfUser :one
-- Logout deletes its session and learns whose it was (auth:logout,
-- SPEC-0008 D5).
DELETE FROM auth.sessions WHERE token_sha256 = $1 RETURNING user_id;

-- name: InsertPasswordlessAccount :exec
-- A passwordless setup_pending account with a chosen username
-- (auth.Service.CreateUserPasswordless, SPEC-0008 D15, SPEC-0005 D17). A
-- taken username or email is a unique violation.
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at, setup_pending)
VALUES ($1, $2, $3, NULL, $4, $5, true);

-- name: GetUserForSetup :one
-- The account of an admin setup resend (SPEC-0008 D47).
SELECT id, email, setup_pending FROM auth.users WHERE id = $1;

-- name: LockUserForToken :one
-- Issuing, consuming or invalidating a one-time token locks the user row
-- FOR UPDATE first, then the token rows (SPEC-0008 D35).
SELECT auth_version, email, setup_pending FROM auth.users WHERE id = $1 FOR UPDATE;

-- name: InsertOneTimeToken :exec
INSERT INTO auth.one_time_tokens (kind, user_id, token_sha256, created_at, expires_at, mailed_to)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: DeleteOpenTokensOfKind :execrows
-- A newer token of a kind replaces every open older one (D15, D16, D35).
DELETE FROM auth.one_time_tokens WHERE user_id = $1 AND kind = $2 AND used_at IS NULL;

-- name: DeleteOpenTokens :execrows
-- A password change, reset or setup invalidates every open token of the
-- user (D35).
DELETE FROM auth.one_time_tokens WHERE user_id = $1 AND used_at IS NULL;

-- name: FindOpenToken :one
-- The unlocked pre-check of a token (the confirm then locks the user row
-- and the token row in that order and checks again).
SELECT id, user_id FROM auth.one_time_tokens
WHERE token_sha256 = sqlc.arg(token_sha256) AND kind = sqlc.arg(kind)
  AND used_at IS NULL AND expires_at > sqlc.arg(now);

-- name: LockOneTimeToken :one
SELECT user_id, kind, expires_at, used_at, mailed_to FROM auth.one_time_tokens WHERE id = $1 FOR UPDATE;

-- name: ConsumeOneTimeToken :execrows
UPDATE auth.one_time_tokens SET used_at = sqlc.arg(now) WHERE id = sqlc.arg(id) AND used_at IS NULL;

-- name: PruneOneTimeTokens :execrows
DELETE FROM auth.one_time_tokens WHERE expires_at <= $1;

-- name: LockUserByEmailForToken :one
-- The account of an unauthenticated reset or setup-resend request, locked
-- FOR UPDATE inside the request's transaction (SPEC-0008 D35, D61). No row
-- is an unknown email; the request then runs the same work against a decoy.
SELECT id, email, setup_pending FROM auth.users WHERE email = $1 FOR UPDATE;

-- Second factors (SPEC-0009 D2–D5, D53, D54, D93; TASK-0150, 00071).

-- name: MarkEmailVerified :execrows
-- A mailed link proved the mailbox it was mailed to (account setup,
-- password reset; D93, D95): only while the account still has exactly
-- that address.
UPDATE auth.users SET email_verified = true WHERE id = sqlc.arg(id) AND email = sqlc.arg(mailed_to)::text;

-- name: GetMfaUser :one
-- The account facts of the factor services.
SELECT id, username, email, email_verified, root_admin, auth_version FROM auth.users WHERE id = $1;

-- name: LockMfaUserForUpdate :one
-- Factor changes lock the user row exclusively (D53: a regeneration or a
-- resend excludes a concurrent use).
SELECT id, username, email, email_verified, root_admin, auth_version FROM auth.users WHERE id = $1 FOR UPDATE;

-- name: LockUserByEmailForMfaReset :one
-- `halvo user disable-mfa <email>` (D27) locks the account first.
SELECT id, username, auth_version FROM auth.users WHERE email = $1 FOR UPDATE;

-- name: StoredFactors :one
-- The factor kinds of a user (D7), the number of passkeys (a suspect one
-- still counts: it is refused at every use, but its presence never
-- downgrades the account to password-only, D47) and the remaining
-- recovery codes.
SELECT EXISTS (SELECT 1 FROM auth.totp_factors t WHERE t.user_id = $1)::boolean AS totp,
       EXISTS (SELECT 1 FROM auth.email_mfa e WHERE e.user_id = $1)::boolean AS email,
       (SELECT count(*) FROM auth.passkeys p WHERE p.user_id = $1)::bigint AS passkeys,
       (SELECT count(*) FROM auth.recovery_codes r WHERE r.user_id = $1)::bigint AS recovery_codes;

-- name: GetTotpFactor :one
SELECT secret_envelope, last_step FROM auth.totp_factors WHERE user_id = $1;

-- name: InsertTotpFactor :execrows
INSERT INTO auth.totp_factors (user_id, secret_envelope, last_step, created_at)
VALUES ($1, $2, $3, $4) ON CONFLICT (user_id) DO NOTHING;

-- name: AdvanceTotpStep :execrows
-- The replay protection's compare-and-set (D53): of two requests with a
-- code of the same step one wins.
UPDATE auth.totp_factors SET last_step = sqlc.arg(step)
WHERE user_id = sqlc.arg(user_id) AND last_step < sqlc.arg(step);

-- name: DeleteTotpFactor :execrows
DELETE FROM auth.totp_factors WHERE user_id = $1;

-- name: UpsertTotpEnrollment :exec
-- A pending TOTP secret; a new begin replaces the user's older one.
INSERT INTO auth.totp_enrollments (user_id, session_public_id, auth_version, ticket_id, secret_envelope, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (user_id) DO UPDATE SET session_public_id = EXCLUDED.session_public_id, auth_version = EXCLUDED.auth_version,
    ticket_id = EXCLUDED.ticket_id, secret_envelope = EXCLUDED.secret_envelope, created_at = EXCLUDED.created_at,
    expires_at = EXCLUDED.expires_at;

-- name: GetTotpEnrollment :one
SELECT session_public_id, auth_version, ticket_id, secret_envelope, expires_at
FROM auth.totp_enrollments WHERE user_id = $1 FOR UPDATE;

-- name: DeleteTotpEnrollment :execrows
DELETE FROM auth.totp_enrollments WHERE user_id = $1;

-- name: InsertEmailMfa :execrows
INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, $2) ON CONFLICT (user_id) DO NOTHING;

-- name: DeleteEmailMfa :execrows
DELETE FROM auth.email_mfa WHERE user_id = $1;

-- name: DeleteRecoveryCodes :execrows
DELETE FROM auth.recovery_codes WHERE user_id = $1;

-- name: InsertRecoveryCode :exec
INSERT INTO auth.recovery_codes (user_id, code_hmac, created_at) VALUES ($1, $2, $3);

-- name: UseRecoveryCode :execrows
-- Single use (D53): of two uses of one code, and of a use racing a
-- regeneration, at most one deletes the row.
DELETE FROM auth.recovery_codes WHERE user_id = sqlc.arg(user_id) AND code_hmac = sqlc.arg(code_hmac);

-- name: DeleteUserEmailCodes :execrows
-- A resend replaces the user's open code of the purpose (D53).
DELETE FROM auth.email_codes WHERE user_id = $1 AND purpose = $2;

-- name: DeleteAllEmailCodes :execrows
DELETE FROM auth.email_codes WHERE user_id = $1;

-- name: InsertEmailCode :exec
INSERT INTO auth.email_codes (user_id, purpose, session_public_id, auth_version, ticket_id, code_hmac, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ConsumeEmailCode :one
-- Verify is DELETE … RETURNING (D53): the open, unexpired code of the user,
-- purpose, session and auth_version with fewer than 5 attempts that equals
-- the presented HMAC; a racing resend or second verify finds nothing.
DELETE FROM auth.email_codes
WHERE user_id = sqlc.arg(user_id) AND purpose = sqlc.arg(purpose) AND session_public_id = sqlc.arg(session_public_id)
  AND auth_version = sqlc.arg(auth_version) AND code_hmac = sqlc.arg(code_hmac) AND attempts < 5
  AND expires_at > sqlc.arg(now)
RETURNING id, ticket_id;

-- name: FailEmailCode :one
-- A wrong code spends one of the code's 5 attempts (D5).
UPDATE auth.email_codes SET attempts = attempts + 1
WHERE user_id = sqlc.arg(user_id) AND purpose = sqlc.arg(purpose) AND session_public_id = sqlc.arg(session_public_id)
  AND attempts < 5
RETURNING attempts;

-- name: DeleteSpentEmailCode :execrows
DELETE FROM auth.email_codes WHERE user_id = $1 AND purpose = $2 AND attempts >= 5;

-- name: CountEmailCodeSends :one
-- The sends of the last 15 min (≤ 3 per user, D5); the caller holds the
-- user row FOR UPDATE.
SELECT count(*)::bigint FROM auth.email_code_sends WHERE user_id = sqlc.arg(user_id) AND sent_at > sqlc.arg(since);

-- name: InsertEmailCodeSend :exec
INSERT INTO auth.email_code_sends (user_id, sent_at) VALUES ($1, $2);

-- name: FindSessionTicket :one
-- The setup ticket of a session (purpose first_factor, D38), locked.
SELECT id, purpose, user_id, session_id, auth_version, expires_at FROM auth.tickets
WHERE session_id = sqlc.arg(session_id) AND purpose = sqlc.arg(purpose) AND expires_at > sqlc.arg(now)
ORDER BY created_at DESC LIMIT 1 FOR UPDATE;

-- name: GetTicketForUpdate :one
SELECT id, purpose, user_id, session_id, auth_version, expires_at FROM auth.tickets WHERE id = $1 FOR UPDATE;

-- name: DeleteTicketByID :execrows
DELETE FROM auth.tickets WHERE id = $1;

-- name: DeleteSessionTickets :execrows
DELETE FROM auth.tickets WHERE session_id = sqlc.arg(session_id) AND purpose = sqlc.arg(purpose);

-- name: InsertMfaCounter :exec
INSERT INTO auth.mfa_counters (key, kind, failures, window_start, last_failure)
VALUES ($1, $2, 0, $3, $3) ON CONFLICT (key) DO NOTHING;

-- name: LockMfaCounter :one
-- The attempt counter of an account or an IP, locked for the attempt
-- (D4): attempts of one account serialize, so parallel guesses cannot
-- overrun the delay.
SELECT failures, window_start, last_failure, locked_until FROM auth.mfa_counters WHERE key = $1 FOR UPDATE;

-- name: GetMfaCounter :one
SELECT failures, window_start, last_failure, locked_until FROM auth.mfa_counters WHERE key = $1;

-- name: SetMfaCounter :exec
UPDATE auth.mfa_counters
SET failures = sqlc.arg(failures), window_start = sqlc.arg(window_start), last_failure = sqlc.arg(last_failure),
    locked_until = sqlc.arg(locked_until)
WHERE key = sqlc.arg(key);

-- name: ResetMfaCounter :exec
-- A success resets the account's counter (D4); the row stays, so a
-- concurrent attempt waiting for its lock still finds it.
UPDATE auth.mfa_counters SET failures = 0, locked_until = NULL WHERE key = $1;

-- name: PruneMfaState :exec
-- Expired enrollments, codes, sends and counters.
WITH e AS (DELETE FROM auth.totp_enrollments WHERE expires_at <= sqlc.arg(now)::timestamptz),
     c AS (DELETE FROM auth.email_codes WHERE expires_at <= sqlc.arg(now)::timestamptz),
     s AS (DELETE FROM auth.email_code_sends WHERE sent_at <= sqlc.arg(sends_before)::timestamptz)
DELETE FROM auth.mfa_counters WHERE last_failure <= sqlc.arg(counters_before)::timestamptz
  AND (locked_until IS NULL OR locked_until <= sqlc.arg(now)::timestamptz);

-- Passkeys (SPEC-0009 D6, D47; TASK-0082).

-- name: GetWebauthnHandle :one
-- The account's WebAuthn user handle, if assigned.
SELECT webauthn_handle FROM auth.users WHERE id = $1;

-- name: AssignWebauthnHandle :execrows
-- The first registration begin assigns the handle (the caller holds the
-- user row FOR UPDATE).
UPDATE auth.users SET webauthn_handle = sqlc.arg(handle) WHERE id = sqlc.arg(id) AND webauthn_handle IS NULL;

-- name: UserByWebauthnHandle :one
-- The usernameless login finds the account by the credential's user handle.
SELECT id, username, email, root_admin, auth_version FROM auth.users WHERE webauthn_handle = $1;

-- name: ListUserPasskeys :many
-- Every passkey of a user, oldest first (≤ 20, D6).
SELECT id, credential_id, public_key, sign_count, transports, backup_eligible, backup_state, aaguid, name, suspect,
       created_at, last_used_at, rp_id
FROM auth.passkeys WHERE user_id = $1 ORDER BY created_at, id;

-- name: CountUserPasskeys :one
SELECT count(*)::bigint FROM auth.passkeys WHERE user_id = $1;

-- name: InsertPasskey :execrows
-- A registered credential; a credential ID that is already stored (for this
-- or another account) inserts nothing.
INSERT INTO auth.passkeys (id, user_id, credential_id, public_key, sign_count, transports, backup_eligible, backup_state,
                           aaguid, name, created_at, rp_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
ON CONFLICT (credential_id) DO NOTHING;

-- name: UsePasskey :execrows
-- The counter compare-and-set of D47: the new sign count, the backup state
-- and the last use, only while the stored count is still the one the
-- verification compared against and the credential is not suspect.
UPDATE auth.passkeys SET sign_count = sqlc.arg(new_count), backup_state = sqlc.arg(backup_state), last_used_at = sqlc.arg(now)::timestamptz
WHERE id = sqlc.arg(id) AND sign_count = sqlc.arg(stored_count) AND NOT suspect;

-- name: MarkPasskeySuspect :one
-- A sign count that did not advance over a stored non-zero count (D47);
-- the name is returned for the event. A credential that is already suspect
-- is not marked again.
UPDATE auth.passkeys SET suspect = true WHERE id = $1 AND user_id = $2 AND NOT suspect RETURNING name;

-- name: RenamePasskey :one
-- The old name is returned for the event (account:passkey.rename).
UPDATE auth.passkeys n SET name = sqlc.arg(name)
FROM (SELECT p.id, p.name FROM auth.passkeys p WHERE p.id = sqlc.arg(id) AND p.user_id = sqlc.arg(user_id) FOR UPDATE) o
WHERE n.id = o.id
RETURNING o.name AS old_name, n.id, n.credential_id, n.public_key, n.sign_count, n.transports, n.backup_eligible,
          n.backup_state, n.aaguid, n.name, n.suspect, n.created_at, n.last_used_at;

-- name: DeletePasskey :one
DELETE FROM auth.passkeys WHERE id = $1 AND user_id = $2 RETURNING name;

-- name: DeleteUserPasskeys :execrows
DELETE FROM auth.passkeys WHERE user_id = $1;

-- name: InsertWebauthnChallenge :exec
-- A begun ceremony (D47); the caller holds the user row of a bound user.
INSERT INTO auth.webauthn_challenges (id, purpose, user_id, session_id, ticket_id, browser_binding, auth_version, rp_id,
                                      origin, user_verification, session_data, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: ConsumeWebauthnChallenge :one
-- Single use (D31, D47): the challenge is gone whatever its binding; the
-- caller compares purpose, user, session, browser, auth_version, RP ID,
-- origin, the user-verification requirement and the expiry.
DELETE FROM auth.webauthn_challenges WHERE id = $1
RETURNING id, purpose, user_id, session_id, ticket_id, browser_binding, auth_version, rp_id, origin, user_verification,
          session_data, created_at, expires_at;

-- name: DeleteSessionWebauthnChallenges :execrows
-- A new begin replaces the older challenges of the same session and
-- purpose, so a session holds at most one open challenge per purpose.
DELETE FROM auth.webauthn_challenges WHERE session_id = $1 AND purpose = $2;

-- name: DeleteUserWebauthnChallenges :execrows
DELETE FROM auth.webauthn_challenges WHERE user_id = sqlc.arg(user_id)::text;

-- name: PruneWebauthnChallenges :execrows
DELETE FROM auth.webauthn_challenges WHERE expires_at <= $1;

-- Identity providers, identities and OAuth state rows (SPEC-0009 D13,
-- D14, D43, D44, D63, D64; TASK-0083).

-- name: CountIdentityProviders :one
SELECT count(*)::bigint FROM auth.identity_providers;

-- name: InsertIdentityProvider :exec
INSERT INTO auth.identity_providers (id, kind, name, client_id, client_secret_envelope, issuer, discovery_url, scopes,
                                     allowed_algs, azp_required, allow_private_network, create_users, link_by_email,
                                     enabled, ca_pem, revision, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, 1, $16, $16);

-- name: GetIdentityProvider :one
SELECT p.id, p.kind, p.name, p.client_id, p.client_secret_envelope, p.issuer, p.discovery_url, p.scopes, p.allowed_algs,
       p.azp_required, p.allow_private_network, p.create_users, p.link_by_email, p.enabled, p.ca_pem, p.revision,
       p.created_at, p.updated_at,
       (SELECT count(*) FROM auth.identities i WHERE i.idp_id = p.id)::bigint AS identity_count
FROM auth.identity_providers p WHERE p.id = $1;

-- name: LockIdentityProviderForUpdate :one
-- An update or deletion locks the provider row; identity inserts take it
-- FOR KEY SHARE through the foreign key, so the identity count read after
-- the lock stays true until commit (D43).
SELECT p.id, p.kind, p.name, p.client_id, p.client_secret_envelope, p.issuer, p.discovery_url, p.scopes, p.allowed_algs,
       p.azp_required, p.allow_private_network, p.create_users, p.link_by_email, p.enabled, p.ca_pem, p.revision,
       p.created_at, p.updated_at
FROM auth.identity_providers p WHERE p.id = $1 FOR UPDATE;

-- name: CountProviderIdentities :one
SELECT count(*)::bigint FROM auth.identities WHERE idp_id = $1;

-- name: ListIdentityProviders :many
-- One keyset page by ID (the admin list).
SELECT p.id, p.kind, p.name, p.client_id, p.client_secret_envelope, p.issuer, p.discovery_url, p.scopes, p.allowed_algs,
       p.azp_required, p.allow_private_network, p.create_users, p.link_by_email, p.enabled, p.ca_pem, p.revision,
       p.created_at, p.updated_at,
       (SELECT count(*) FROM auth.identities i WHERE i.idp_id = p.id)::bigint AS identity_count
FROM auth.identity_providers p
WHERE p.id > sqlc.arg(after)::text
ORDER BY p.id
LIMIT sqlc.arg(row_limit);

-- name: ListEnabledIdentityProviders :many
-- The login page's providers: ID, kind and name only (≤ 64).
SELECT id, kind, name FROM auth.identity_providers WHERE enabled ORDER BY name, id LIMIT 64;

-- name: UpdateIdentityProvider :exec
UPDATE auth.identity_providers
SET name = $2, client_id = $3, client_secret_envelope = $4, issuer = $5, discovery_url = $6, scopes = $7,
    allowed_algs = $8, azp_required = $9, allow_private_network = $10, create_users = $11, link_by_email = $12,
    enabled = $13, ca_pem = $14, revision = revision + 1, updated_at = $15
WHERE id = $1;

-- name: DeleteIdentityProvider :execrows
DELETE FROM auth.identity_providers WHERE id = $1;

-- name: ProviderLastLoginUsers :one
-- The number of users for whom an identity of this provider is the last
-- login method (no password, no passkey, no identity of another enabled
-- provider; D14): deleting the provider is refused while it is not zero.
SELECT count(*)::bigint FROM auth.identities i JOIN auth.users u ON u.id = i.user_id
WHERE i.idp_id = $1 AND u.password_hash IS NULL
  AND NOT EXISTS (SELECT 1 FROM auth.passkeys p WHERE p.user_id = u.id)
  AND NOT EXISTS (SELECT 1 FROM auth.identities o JOIN auth.identity_providers op ON op.id = o.idp_id
                  WHERE o.user_id = u.id AND o.idp_id <> i.idp_id AND op.enabled);

-- name: UserLoginMethods :one
-- The login methods of a user other than the identity except_identity
-- (empty: none excluded): a password, a passkey and the identities of
-- enabled providers (the last-method refusal of D14).
SELECT (u.password_hash IS NOT NULL)::boolean AS has_password,
       (SELECT count(*) FROM auth.passkeys p WHERE p.user_id = u.id)::bigint AS passkeys,
       (SELECT count(*) FROM auth.identities i JOIN auth.identity_providers ip ON ip.id = i.idp_id
        WHERE i.user_id = u.id AND ip.enabled AND i.id <> sqlc.arg(except_identity)::text)::bigint AS identities
FROM auth.users u WHERE u.id = sqlc.arg(user_id);

-- name: InsertIdentity :execrows
-- 0 rows when the (provider, issuer, subject) or the (user, provider) pair
-- is taken (D43).
INSERT INTO auth.identities (id, user_id, idp_id, issuer, subject, external_name, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT DO NOTHING;

-- name: FindIdentity :one
SELECT id, user_id FROM auth.identities WHERE idp_id = $1 AND issuer = $2 AND subject = $3;

-- name: UserProviderIdentity :one
SELECT id, issuer, subject FROM auth.identities WHERE user_id = $1 AND idp_id = $2;

-- name: CountUserIdentities :one
SELECT count(*)::bigint FROM auth.identities WHERE user_id = $1;

-- name: ListUserIdentities :many
SELECT i.id, i.idp_id, p.name AS idp_name, p.kind, i.external_name, i.created_at
FROM auth.identities i JOIN auth.identity_providers p ON p.id = i.idp_id
WHERE i.user_id = $1 ORDER BY i.created_at, i.id LIMIT 64;

-- name: DeleteIdentity :one
DELETE FROM auth.identities WHERE id = $1 AND user_id = $2 RETURNING idp_id;

-- name: FindLinkTarget :one
-- The auto-link candidate of link_by_email (D14, D43): the user with this
-- email, with the facts that decide whether it may be linked. holds_role
-- reports any admin role (SPEC-0010 D6); the user row is locked and role
-- assignment locks the user row first, so the answer cannot go stale before
-- the link commits.
SELECT u.id, u.username, u.email, u.email_verified, u.root_admin, u.auth_version,
       EXISTS (SELECT 1 FROM authz.user_roles r WHERE r.user_id = u.id)::boolean AS holds_role
FROM auth.users u WHERE u.email = $1 FOR UPDATE OF u;

-- name: InsertIdentityUser :execrows
-- A user created by an identity provider (create_users, D14): no password,
-- not setup_pending, the IdP's verified email. 0 rows when the username or
-- the email is taken.
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at, setup_pending, email_verified)
VALUES ($1, $2, $3, NULL, false, $4, false, true)
ON CONFLICT DO NOTHING;

-- name: InsertOAuthState :exec
INSERT INTO auth.oauth_states (ticket_id, idp_id, idp_revision, browser_sha256, nonce, sudo_ticket_id)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ConsumeOAuthState :one
-- Single use (D13, D31): the ticket and its state row are gone whatever
-- their binding; the caller compares purpose, provider, revision, browser,
-- user, session, sudo ticket and expiry.
-- (The state row is deleted by the cascade at the end of the statement, so
-- the join still sees it.)
WITH t AS (DELETE FROM auth.tickets AS d WHERE d.token_sha256 = sqlc.arg(token_sha256)
           RETURNING d.id, d.purpose, d.user_id, d.session_id, d.auth_version, d.created_at, d.expires_at)
SELECT t.id, t.purpose, t.user_id, t.session_id, t.auth_version, t.created_at, t.expires_at,
       o.idp_id, o.idp_revision, o.browser_sha256, o.nonce, o.sudo_ticket_id
FROM t JOIN auth.oauth_states o ON o.ticket_id = t.id;

-- name: SessionSudoTicket :one
-- The sudo ticket of a session with its ID (the oauth_link binding, D63).
SELECT id, expires_at FROM auth.tickets WHERE session_id = $1 AND purpose = 'sudo';

-- name: InsertSteamNonce :execrows
-- A Steam response nonce (D44): 0 rows when it was seen before (replay).
INSERT INTO auth.steam_nonces (nonce, expires_at) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: PruneSteamNonces :execrows
DELETE FROM auth.steam_nonces WHERE expires_at <= $1;

-- name: LockProviderUsers :many
-- The users with an identity of a provider and the acting user (actor, ""
-- for none), locked as one set in ascending ID order (D70: after the root
-- guard's lock, before the provider row) by a provider deletion or
-- disable (TASK-0083 review R1, R2, R5).
SELECT u.id FROM auth.users u
WHERE u.id IN (SELECT i.user_id FROM auth.identities i WHERE i.idp_id = sqlc.arg(idp_id))
   OR u.id = sqlc.arg(actor)::text
ORDER BY u.id
FOR UPDATE OF u;

-- name: LockIdentityProviderForShare :one
-- A login, link or IdP sudo holds the provider row FOR SHARE until commit
-- and compares its revision with the state row's (TASK-0083 review R3): a
-- configuration update (FOR UPDATE) waits for it, and a change that
-- committed during the flow is refused.
SELECT enabled, revision FROM auth.identity_providers WHERE id = $1 FOR SHARE;

-- name: CountApiKeys :one
-- The keys of one kind a user holds (account keys) or created
-- (application keys); the caller holds the user row FOR UPDATE (D56).
SELECT count(*) FROM auth.api_keys WHERE user_id = $1 AND kind = $2;

-- name: CountApiKeysOfKind :one
-- The instance-wide application key count; the caller holds the
-- application-key instance lock (D56).
SELECT count(*) FROM auth.api_keys WHERE kind = $1;

-- name: InsertApiKey :execrows
-- A new key bound to the user's current password hash (D20): 0 rows when
-- the prefix is taken (D56: the caller draws a new key).
INSERT INTO auth.api_keys (id, kind, format, user_id, identifier, prefix, key_sha256, password_sha256, description, scopes, allowed_ips, expires_at, created_at)
SELECT sqlc.arg(id), sqlc.arg(kind), sqlc.arg(format), u.id, sqlc.narg(identifier), sqlc.arg(prefix), sqlc.arg(key_sha256),
       CASE WHEN u.password_hash IS NULL THEN NULL ELSE sha256(convert_to(u.password_hash, 'UTF8')) END,
       sqlc.arg(description), sqlc.narg(scopes)::text[], sqlc.arg(allowed_ips)::text[], sqlc.narg(expires_at), sqlc.arg(created_at)
FROM auth.users u WHERE u.id = sqlc.arg(user_id)
ON CONFLICT (prefix) DO NOTHING;

-- name: ApiKeyByPrefix :one
-- The native key of a presented prefix with its user (D16, D18): the stored hash,
-- whether the user's password is still the one the key was bound to, and
-- the user facts of the subject and the compliance check.
SELECT k.id, k.kind, k.format, k.user_id, k.key_sha256, k.scopes, k.allowed_ips, k.expires_at, k.last_used_at,
       (k.password_sha256 IS NOT DISTINCT FROM
        CASE WHEN u.password_hash IS NULL THEN NULL ELSE sha256(convert_to(u.password_hash, 'UTF8')) END)::boolean AS password_current,
       u.username, u.email, u.root_admin, u.auth_version, (u.suspended_at IS NOT NULL)::boolean AS suspended
FROM auth.api_keys k JOIN auth.users u ON u.id = k.user_id
WHERE k.prefix = $1 AND k.format = 'halvo';

-- name: LockApiKeyForShare :one
-- LockForIssueKey (D41): the key row FOR SHARE after the user row, with
-- its expiry and password binding; a deletion (user row FOR UPDATE, then
-- the key) cannot interleave.
SELECT k.kind, k.expires_at,
       (k.password_sha256 IS NOT DISTINCT FROM
        CASE WHEN u.password_hash IS NULL THEN NULL ELSE sha256(convert_to(u.password_hash, 'UTF8')) END)::boolean AS password_current
FROM auth.api_keys k JOIN auth.users u ON u.id = k.user_id
WHERE k.id = $1 AND k.user_id = $2
FOR SHARE OF k;

-- name: TouchApiKey :exec
-- last_used_at and last_used_ip move at most once per minute (D16).
UPDATE auth.api_keys SET last_used_at = sqlc.arg(now), last_used_ip = sqlc.arg(ip)
WHERE id = sqlc.arg(id) AND (last_used_at IS NULL OR last_used_at <= sqlc.arg(cutoff));

-- name: ListAccountApiKeys :many
-- One keyset page of a user's account keys (never the hash, S-13).
SELECT id, kind, format, user_id, identifier, prefix, description, scopes, allowed_ips, expires_at, last_used_at, last_used_ip, created_at
FROM auth.api_keys
WHERE user_id = sqlc.arg(user_id) AND kind = 'account' AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(n);

-- name: ListApplicationApiKeys :many
-- One keyset page of every creator's application keys (never the hash).
SELECT id, kind, format, user_id, identifier, prefix, description, scopes, allowed_ips, expires_at, last_used_at, last_used_ip, created_at
FROM auth.api_keys
WHERE kind = 'application' AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(n);

-- name: ApiKeyUser :one
-- The user (or creator) of a key of a kind, read before the user rows are
-- locked; the deletion re-checks it under the locks.
SELECT user_id FROM auth.api_keys WHERE id = $1 AND kind = $2;

-- name: DeleteApiKey :execrows
-- The caller holds the key user's row FOR UPDATE (D41).
DELETE FROM auth.api_keys WHERE id = $1 AND kind = $2 AND user_id = $3;

-- name: LockUsersForUpdate :many
-- A set of user rows FOR UPDATE in ascending ID order (D58, D70).
SELECT id, auth_version, root_admin FROM auth.users WHERE id = ANY (sqlc.arg(ids)::text[]) ORDER BY id FOR UPDATE;

-- Profile, email change and account deletion (SPEC-0009 D25, D26, D33,
-- D46, D96; TASK-0085). Lock order in 00075_account.sql.

-- name: GetAccount :one
-- The own account with its preferences row (NULL columns: defaults).
SELECT u.id, u.username, u.email, u.email_verified, u.root_admin, (u.password_hash IS NOT NULL)::boolean AS has_password,
       u.created_at, u.last_visit_at, u.dashboard_seen_at, p.timezone, p.language, p.navigation, p.console_font_family, p.console_font_size, p.console_scrollback,
       p.graph_period_minutes, p.units, coalesce(p.security_notices, true)::boolean AS security_notices,
       coalesce(p.sftp_password_login, true)::boolean AS sftp_password_login,
       u.first_name, u.last_name, u.is_managed_externally,
       p.content_width, p.dashboard_layout, p.button_style, p.servers_per_page,
       coalesce(p.redirect_to_admin, false)::boolean AS redirect_to_admin,
       coalesce(p.use_custom_console_font, false)::boolean AS use_custom_console_font,
       (p.console_font_mime IS NOT NULL)::boolean AS has_custom_console_font
FROM auth.users u LEFT JOIN auth.account_preferences p ON p.user_id = u.id
WHERE u.id = $1;

-- name: LockAccountForUpdate :one
-- The account row of a profile, email or deletion change, exclusively.
SELECT id, username, email, root_admin, auth_version, password_hash, is_managed_externally, first_name, last_name
FROM auth.users WHERE id = $1 FOR UPDATE;

-- name: GetDashboardVisit :one
SELECT last_visit_at, dashboard_seen_at FROM auth.users WHERE id = $1;

-- name: SetDashboardVisit :exec
UPDATE auth.users SET last_visit_at = sqlc.narg(last_visit_at), dashboard_seen_at = sqlc.arg(dashboard_seen_at)
WHERE id = sqlc.arg(id);

-- name: GetMailPreferences :one
-- The language and security-notice toggle the mail module renders with
-- (D77, D81, D96); no row is the defaults.
SELECT p.language, p.security_notices FROM auth.account_preferences p WHERE p.user_id = $1;

-- name: LockAccountPreferences :one
SELECT timezone, language, navigation, console_font_family, console_font_size, console_scrollback,
       graph_period_minutes, units, security_notices,
       content_width, dashboard_layout, button_style, redirect_to_admin, servers_per_page, use_custom_console_font,
       (console_font_mime IS NOT NULL)::boolean AS has_custom_console_font
FROM auth.account_preferences WHERE user_id = $1 FOR UPDATE;

-- name: UpsertAccountPreferences :exec
INSERT INTO auth.account_preferences (user_id, timezone, language, navigation, console_font_family, console_font_size,
                                      console_scrollback, graph_period_minutes, units, security_notices, updated_at,
                                      content_width, dashboard_layout, button_style, redirect_to_admin, servers_per_page)
VALUES (sqlc.arg(user_id), sqlc.narg(timezone), sqlc.narg(language), sqlc.narg(navigation), sqlc.narg(console_font_family),
        sqlc.narg(console_font_size), sqlc.narg(console_scrollback), sqlc.narg(graph_period_minutes), sqlc.narg(units),
        sqlc.arg(security_notices), sqlc.arg(updated_at), sqlc.narg(content_width), sqlc.narg(dashboard_layout),
        sqlc.narg(button_style), sqlc.arg(redirect_to_admin), sqlc.narg(servers_per_page))
ON CONFLICT (user_id) DO UPDATE SET
    timezone = excluded.timezone, language = excluded.language, navigation = excluded.navigation,
    console_font_family = excluded.console_font_family, console_font_size = excluded.console_font_size,
    console_scrollback = excluded.console_scrollback, graph_period_minutes = excluded.graph_period_minutes,
    units = excluded.units, security_notices = excluded.security_notices, updated_at = excluded.updated_at,
    content_width = excluded.content_width, dashboard_layout = excluded.dashboard_layout, button_style = excluded.button_style,
    redirect_to_admin = excluded.redirect_to_admin, servers_per_page = excluded.servers_per_page;

-- name: CountAccountChanges :one
-- The changes of a kind since a time, and the oldest of them (the retry
-- time of a spent window); the caller holds the user row FOR UPDATE.
SELECT count(*)::integer AS n, coalesce(min(created_at), sqlc.arg(since))::timestamptz AS oldest FROM auth.account_changes
WHERE user_id = sqlc.arg(user_id) AND kind = sqlc.arg(kind) AND created_at > sqlc.arg(since);

-- name: InsertAccountChange :exec
INSERT INTO auth.account_changes (user_id, kind, created_at) VALUES ($1, $2, $3);

-- name: PruneAccountChanges :execrows
DELETE FROM auth.account_changes WHERE created_at < $1;

-- name: SetUsername :execrows
UPDATE auth.users SET username = sqlc.arg(username) WHERE id = sqlc.arg(id);

-- name: EmailTaken :one
-- Whether another account has the address (unique index on email, which
-- is stored lowercase).
SELECT EXISTS (SELECT 1 FROM auth.users WHERE email = sqlc.arg(email) AND id <> sqlc.arg(id))::boolean;

-- name: InsertEmailChangeTicket :exec
-- An email_change ticket bound to user, target address and auth_version
-- (D46); the caller holds the user row FOR UPDATE.
INSERT INTO auth.tickets (id, purpose, user_id, auth_version, token_sha256, target_email, created_at, expires_at)
VALUES ($1, 'email_change', $2, $3, $4, $5, $6, $7);

-- name: FindOpenEmailChange :one
-- The unlocked pre-check of a confirmation (D46, D80): the confirm then
-- locks the user row, consumes the ticket and checks again.
SELECT user_id FROM auth.tickets
WHERE token_sha256 = sqlc.arg(token_sha256) AND purpose = 'email_change' AND expires_at > sqlc.arg(now);

-- name: ConsumeEmailChange :one
-- Single use (D31, D46): the ticket is gone whatever its binding.
DELETE FROM auth.tickets WHERE token_sha256 = $1
RETURNING purpose, user_id, auth_version, target_email, expires_at;

-- name: ApplyEmailChange :one
-- The confirmed address, verified (it received the link, D93, D95), and
-- the revocation of every session and credential (S-03).
UPDATE auth.users SET email = sqlc.arg(email), email_verified = true, auth_version = auth_version + 1
WHERE id = sqlc.arg(id) AND auth_version = sqlc.arg(auth_version)
RETURNING auth_version;

-- name: DeleteAllUserTickets :execrows
-- Every open ticket of the user (sudo, enrollment, recovery, OAuth state
-- tickets and the other email changes).
DELETE FROM auth.tickets WHERE user_id = $1;

-- name: DeleteUserApiKeys :execrows
DELETE FROM auth.api_keys WHERE user_id = $1;

-- name: DeleteUserIdentities :execrows
DELETE FROM auth.identities WHERE user_id = $1;

-- name: DeleteAccount :execrows
-- The hard delete (D26, D96); every remaining row of the user cascades.
DELETE FROM auth.users WHERE id = $1;

-- Account SSH keys and the key-only SFTP mode (SPEC-0009 D21–D23, D42,
-- D72; TASK-0151). Lock order in 00076_ssh_keys.sql.

-- name: ListUserSshKeys :many
-- Every SSH key of a user, oldest first (≤ 50, D21).
SELECT id, name, key_type, fingerprint, created_at FROM auth.ssh_keys WHERE user_id = $1 ORDER BY created_at, id;

-- name: CountUserSshKeys :one
-- The caller holds the user row FOR UPDATE, so the count is exact.
SELECT count(*)::bigint FROM auth.ssh_keys WHERE user_id = $1;

-- name: InsertSshKey :execrows
-- A fingerprint the user already has inserts nothing (409 ssh_key_exists).
INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (user_id, fingerprint) DO NOTHING;

-- name: DeleteSshKey :one
-- The caller holds the user row FOR UPDATE (D42); the name and fingerprint
-- are returned for the event.
DELETE FROM auth.ssh_keys WHERE id = $1 AND user_id = $2 RETURNING name, fingerprint;

-- name: DeleteUserSshKeys :execrows
DELETE FROM auth.ssh_keys WHERE user_id = $1;

-- name: SshKeyByFingerprint :one
-- The SFTP key lookup of a user (D22), without locks; the grant
-- transaction re-reads it with LockSshKeyByFingerprint.
SELECT id, name, key_type, fingerprint, created_at FROM auth.ssh_keys WHERE user_id = $1 AND fingerprint = $2;

-- name: LockSshKeyByFingerprint :one
-- An SFTP key grant holds the key row FOR SHARE after the user row FOR
-- SHARE, so a removal (user row FOR UPDATE) either waits for the grant,
-- whose session then ends at the removal's revocation, or the grant waits
-- for it and finds no key (one serial order, D42).
SELECT id, name, key_type, fingerprint, created_at FROM auth.ssh_keys WHERE user_id = $1 AND fingerprint = $2 FOR SHARE;

-- name: SshKeyExists :one
-- A lease renewal of a key grant (D42): the key still exists for the user.
SELECT EXISTS (SELECT 1 FROM auth.ssh_keys WHERE id = $1 AND user_id = $2)::boolean;

-- name: GetSftpPasswordLogin :one
-- The D23 switch; no preferences row is the default (true).
SELECT sftp_password_login FROM auth.account_preferences WHERE user_id = $1;

-- name: SetSftpPasswordLogin :execrows
-- The caller holds the user row FOR UPDATE; an unchanged value updates
-- nothing (no event).
INSERT INTO auth.account_preferences (user_id, sftp_password_login, updated_at)
VALUES (sqlc.arg(user_id), sqlc.arg(password_login), sqlc.arg(updated_at))
ON CONFLICT (user_id) DO UPDATE SET sftp_password_login = excluded.sftp_password_login, updated_at = excluded.updated_at
WHERE auth.account_preferences.sftp_password_login IS DISTINCT FROM excluded.sftp_password_login;

-- User administration (SPEC-0010 D8, D9, D25–D27, D33, D40, D50, D52;
-- TASK-0155). auth.Admin is the only caller; lock order next to
-- keepUsableRoot (rootguard.go) and in admin.go.

-- name: LockAdminTarget :one
-- The target of an admin mutation, exclusively (after the root guard's
-- advisory lock, in ascending ID order with the actor's row).
SELECT id, username, email, email_verified, root_admin, auth_version, setup_pending,
       (password_hash IS NOT NULL)::boolean AS has_password, suspended_at,
       external_id, is_managed_externally, first_name, last_name
FROM auth.users WHERE id = $1 FOR UPDATE;

-- name: SetSuspension :one
-- Suspends (both arguments set) or unsuspends (both NULL) a user with
-- auth_version + 1 (S-03); the caller holds the row FOR UPDATE.
UPDATE auth.users
SET suspended_at = sqlc.narg(suspended_at), suspended_by = sqlc.narg(suspended_by), auth_version = auth_version + 1
WHERE id = sqlc.arg(id)
RETURNING auth_version;

-- name: SetRootAdmin :one
-- Grants or revokes the root flag with auth_version + 1 (SPEC-0010 D6).
UPDATE auth.users SET root_admin = sqlc.arg(root_admin), auth_version = auth_version + 1
WHERE id = sqlc.arg(id)
RETURNING auth_version;

-- name: AdminSetEmail :one
-- An admin sets a user's email; email_verified as given (true only by a
-- human root in sudo, D8), auth_version + 1.
UPDATE auth.users SET email = sqlc.arg(email), email_verified = sqlc.arg(email_verified), auth_version = auth_version + 1
WHERE id = sqlc.arg(id)
RETURNING auth_version;

-- name: ActiveRootAdmins :many
-- The root admins that are not suspended (AdminsWithoutFactor, D50).
SELECT id, username, email FROM auth.users WHERE root_admin AND suspended_at IS NULL ORDER BY id;

-- name: ActiveUsers :many
-- The users of ids that are not suspended (AdminsWithoutFactor's role
-- holders).
SELECT id, username, email, root_admin FROM auth.users
WHERE id = ANY (sqlc.arg(ids)::text[]) AND suspended_at IS NULL ORDER BY id;

-- name: RedeemPowChallenge :execrows
-- The single atomic redemption of a proof-of-work challenge (D48,
-- 00077_captcha.sql): 1 row for the first redemption, 0 for every later
-- one (the primary key), also under concurrency.
INSERT INTO auth.pow_redeemed (challenge_sha256, keep_until) VALUES ($1, $2)
ON CONFLICT (challenge_sha256) DO NOTHING;

-- name: PrunePowRedeemed :execrows
DELETE FROM auth.pow_redeemed WHERE keep_until <= $1;

-- Admin roles (SPEC-0010 D6, SPEC-0009 D40, D82; TASK-0091). authz.Roles
-- writes the role tables; auth only reads them for the MFA coverage of
-- `admins` and locks and revokes its own user rows for the role writer.

-- name: HoldsAdminRole :one
-- Whether the user holds any admin role: `admins` covers root admins and
-- role holders (SPEC-0009 D8, D40, D82).
SELECT EXISTS (SELECT 1 FROM authz.user_roles WHERE user_id = $1)::boolean;

-- Retention of client data outside the activity log (TASK-0148 FT-P2,
-- PRIV-NC): the daily activity retention job clears the IP and user agent
-- of sessions created before the cutoff and the last-use IP of API keys
-- last used before it (activity.retention_days). auth.sessions.ip and
-- user_agent are NOT NULL, and the previous release scans them into
-- strings, so they are cleared to '' rather than NULL (expand/contract:
-- no migration, rollback-safe). SKIP LOCKED: a row a session or key
-- transaction holds is left for the next run, so the job never waits on
-- (or deadlocks with) the D31 lock order.

-- name: PruneSessionClientData :execrows
UPDATE auth.sessions SET ip = '', user_agent = ''
WHERE id IN (SELECT s.id FROM auth.sessions s
             WHERE s.created_at < sqlc.arg(cutoff) AND (s.ip <> '' OR s.user_agent <> '')
             FOR UPDATE SKIP LOCKED);

-- name: PruneApiKeyLastUsedIP :execrows
UPDATE auth.api_keys SET last_used_ip = NULL
WHERE id IN (SELECT k.id FROM auth.api_keys k
             WHERE k.last_used_ip IS NOT NULL AND (k.last_used_at IS NULL OR k.last_used_at < sqlc.arg(cutoff)::timestamptz)
             FOR UPDATE SKIP LOCKED);

-- TASK-0544

-- name: SetUserIdentity :exec
UPDATE auth.users
SET external_id = CASE WHEN sqlc.arg(external_id_set)::boolean THEN sqlc.narg(external_id) ELSE external_id END,
    is_managed_externally = coalesce(sqlc.narg(is_managed_externally), is_managed_externally),
    first_name = coalesce(sqlc.narg(first_name), first_name),
    last_name = coalesce(sqlc.narg(last_name), last_name)
WHERE id = sqlc.arg(id);

-- TASK-0546

-- name: GetAccountConsoleFont :one
SELECT console_font, coalesce(console_font_mime, '')::text AS mime
FROM auth.account_preferences
WHERE user_id = $1 AND console_font_mime IS NOT NULL;

-- name: PutAccountConsoleFont :exec
INSERT INTO auth.account_preferences (user_id, console_font, console_font_mime, updated_at)
VALUES (sqlc.arg(user_id), sqlc.arg(console_font), sqlc.arg(console_font_mime), sqlc.arg(updated_at))
ON CONFLICT (user_id) DO UPDATE SET
    console_font = excluded.console_font, console_font_mime = excluded.console_font_mime, updated_at = excluded.updated_at;

-- name: SetAccountConsoleFontUse :exec
UPDATE auth.account_preferences SET use_custom_console_font = sqlc.arg(enabled), updated_at = sqlc.arg(updated_at)
WHERE user_id = sqlc.arg(user_id);

-- name: DeleteAccountConsoleFont :exec
UPDATE auth.account_preferences SET
    console_font = NULL, console_font_mime = NULL, use_custom_console_font = false, updated_at = sqlc.arg(updated_at)
WHERE user_id = sqlc.arg(user_id) AND console_font_mime IS NOT NULL;

-- TASK-0545

-- name: ListUserApiKeys :many
-- One keyset page of the account keys a user owns and the application keys it
-- created, as an admin may see them: no hash, prefix, scope or IP address
-- (S-13).
SELECT id, kind, description, expires_at, last_used_at, created_at
FROM auth.api_keys
WHERE user_id = sqlc.arg(user_id) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(n);

-- name: DeleteUserApiKey :execrows
-- A key of either kind; the caller holds the key user's row FOR UPDATE (D41).
DELETE FROM auth.api_keys WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- TASK-0614

-- name: CompatApiKeyByIdentifier :one
-- The key of another panel's format with a presented identifier (SPEC-0016 D5),
-- with the columns of ApiKeyByPrefix. A native key has no identifier here.
SELECT k.id, k.kind, k.format, k.user_id, k.key_sha256, k.scopes, k.allowed_ips, k.expires_at, k.last_used_at,
       (k.password_sha256 IS NOT DISTINCT FROM
        CASE WHEN u.password_hash IS NULL THEN NULL ELSE sha256(convert_to(u.password_hash, 'UTF8')) END)::boolean AS password_current,
       u.username, u.email, u.root_admin, u.auth_version, (u.suspended_at IS NOT NULL)::boolean AS suspended
FROM auth.api_keys k JOIN auth.users u ON u.id = k.user_id
WHERE k.identifier = sqlc.arg(identifier)::text;

-- name: CompatApiKeyByID :one
-- The key of another panel's format that a ticket stands for (SPEC-0016 D29),
-- with the columns of ApiKeyByPrefix.
SELECT k.id, k.kind, k.format, k.user_id, k.key_sha256, k.scopes, k.allowed_ips, k.expires_at, k.last_used_at,
       (k.password_sha256 IS NOT DISTINCT FROM
        CASE WHEN u.password_hash IS NULL THEN NULL ELSE sha256(convert_to(u.password_hash, 'UTF8')) END)::boolean AS password_current,
       u.username, u.email, u.root_admin, u.auth_version, (u.suspended_at IS NOT NULL)::boolean AS suspended
FROM auth.api_keys k JOIN auth.users u ON u.id = k.user_id
WHERE k.id = sqlc.arg(id) AND k.user_id = sqlc.arg(user_id) AND k.format <> 'halvo';

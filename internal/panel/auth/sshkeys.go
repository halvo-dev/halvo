package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Account SSH keys and the key-only SFTP mode (SPEC-0009 D9, D21–D23,
// D40, D42, D72; P-AUTH-11, D-SFTP-02; TASK-0151; T-A02, T-A03, S-03,
// S-07, S-09).
//
// A key is added and removed in sudo mode (D9) by a compliant user (D40):
// one authorized_keys line (sshkey_parse.go), its SHA-256 fingerprint
// unique per user, at most SSHKeysPerUser keys. A removal is a credential
// change (D42, D72): in its transaction it bumps the user's auth_version,
// deletes the user's other sessions, re-stamps the acting session on a
// rotated ID (rotateSession, sudo kept), deletes the key and writes
// RevokeUser, so every SFTP session of the user ends at its next 60 s
// authorization check and every renewal of a lease opened with the key is
// invalid (the auth_version moved and the key is gone, SSHKeys.Exists).
//
// AuthenticateSftpKey is the panel half of an SFTP key login
// (AuthenticateSftpKey over NodeLink, wired by TASK-0086): the daemon
// verified the client's signature first (D42, D67), the panel matches the
// fingerprint in the named user's keys under the lockout counters shared
// with passwords (S-09) and grants like a password login, without the
// SPEC-0003 second-factor refusal (D42: it applies to password grants
// only). The key-only switch (sftp.password_login, D23) is stored per user
// in auth.account_preferences; AuthenticateSftp refuses passwords while it
// is off.
//
// Lock order (00076_ssh_keys.sql, rootguard.go): (grants only: the node
// fence, then the target server FOR SHARE in the pre-user phase,
// LockTarget) → the user row (FOR UPDATE for a creation, removal or
// switch change; FOR SHARE for a grant) → the preferences row → the
// sessions (rotation) → the key row → the revocation log head last. No SSH-key path takes the login-method
// advisory lock: an SSH key is no panel login method, so its removal can
// never leave an account (or the last root) without one.

// Hook points of the SSH-key race tests.
const (
	// HookSSHKeyCreateLocked: a creation holds the user row, before the
	// count and the insert.
	HookSSHKeyCreateLocked = "auth.ssh_key.create.locked"
	// HookSSHKeyDeleted: a removal deleted the key, bumped auth_version and
	// wrote the revocation, before commit.
	HookSSHKeyDeleted = "auth.ssh_key.deleted"
	// HookSftpKeyMatched: an SFTP key login found the key, before the
	// grant transaction.
	HookSftpKeyMatched = "auth.sftp_key.matched"
	// HookSftpKeyLocked: an SFTP key grant holds the user and key rows FOR
	// SHARE, before authorize.
	HookSftpKeyLocked = "auth.sftp_key.locked"
)

var (
	// ErrSSHKeyExists refuses a key whose fingerprint the user already has.
	ErrSSHKeyExists = problem.New(apierrors.SshKeyExists, "This SSH key is already added to the account.")
	// ErrSSHKeyLimit refuses a key beyond SSHKeysPerUser.
	ErrSSHKeyLimit = problem.New(apierrors.SshKeyLimitReached, "The SSH key limit is reached.")
	// ErrSSHKeyNotFound answers an unknown key ID (or another user's key).
	ErrSSHKeyNotFound = problem.New(apierrors.NotFound, "No such SSH key.")
)

// SSHKey is a stored key without its blob (SshKey).
type SSHKey struct {
	ID          string
	Name        string
	Type        string
	Fingerprint string
	CreatedAt   time.Time
}

// ValidSSHKeyName reports whether name is a key name of D21: 1–64
// characters of valid UTF-8 without U+0000.
func ValidSSHKeyName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 1 && n <= MaxSSHKeyName && utf8.ValidString(name) && !strings.ContainsRune(name, 0)
}

// ListSSHKeys returns every key of sess's user, oldest first.
func (s *Service) ListSSHKeys(ctx context.Context, sess Session) ([]SSHKey, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	return s.listSSHKeys(ctx, sess.User.ID)
}

func (s *Service) listSSHKeys(ctx context.Context, userID string) ([]SSHKey, error) {
	rows, err := store.New(s.pool).ListUserSshKeys(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: list ssh keys: %w", err)
	}
	return sshKeyList(rows), nil
}

func sshKeyList(rows []store.ListUserSshKeysRow) []SSHKey {
	out := make([]SSHKey, 0, len(rows))
	for _, r := range rows {
		out = append(out, SSHKey{ID: r.ID, Name: r.Name, Type: r.KeyType, Fingerprint: r.Fingerprint, CreatedAt: r.CreatedAt})
	}
	return out
}

// CreateSSHKey adds the key line publicKey named name to sess's user in
// sudo mode (D9, D21): the name and the line are checked first
// (validation_failed, ssh_key_invalid with a fixed reason); then one
// transaction holds the user row FOR UPDATE, re-checks the session and its
// sudo ticket and the user's compliance (D40), counts the keys
// (ssh_key_limit_reached at SSHKeysPerUser), inserts the key
// (ssh_key_exists for a fingerprint the user has) and records
// account:ssh-key.create.
func (s *Service) CreateSSHKey(ctx context.Context, sess Session, name, publicKey string, c Client) (SSHKey, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return SSHKey{}, ErrUnauthorized
	}
	if !ValidSSHKeyName(name) {
		return SSHKey{}, problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
	}
	parsed, err := ParseSSHKey(publicKey)
	if err != nil {
		return SSHKey{}, err
	}
	var key SSHKey
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		av, err := q.LockUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if err := s.requireSudo(ctx, tx, sess, av, now); err != nil {
			return err
		}
		u, err := q.GetUserState(ctx, sess.User.ID)
		if err != nil {
			return err
		}
		ok, err := s.Compliant(ctx, tx, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
		if err != nil {
			return err
		}
		if !ok {
			return ErrMfaRequired
		}
		s.Hooks.Run(ctx, HookSSHKeyCreateLocked)
		n, err := q.CountUserSshKeys(ctx, sess.User.ID)
		if err != nil {
			return err
		}
		if n >= SSHKeysPerUser {
			return ErrSSHKeyLimit
		}
		key = SSHKey{ID: ids.New(ids.SSHKey), Name: name, Type: parsed.Type, Fingerprint: parsed.Fingerprint, CreatedAt: now}
		rows, err := q.InsertSshKey(ctx, store.InsertSshKeyParams{
			ID: key.ID, UserID: sess.User.ID, Name: name, KeyType: parsed.Type, PublicKey: parsed.Blob,
			Fingerprint: parsed.Fingerprint, CreatedAt: now,
		})
		if err != nil {
			return fmt.Errorf("auth: insert ssh key: %w", err)
		}
		if rows != 1 {
			return ErrSSHKeyExists
		}
		return s.recordSSHKey(ctx, tx, activity.AccountSshKeyCreate, sess.User.ID, key.ID, u.RootAdmin, c,
			activity.AccountSshKeyCreateProperties{Name: name, Fingerprint: parsed.Fingerprint})
	})
	var pe *problem.Error
	switch {
	case errors.As(err, &pe):
		return SSHKey{}, err
	case err != nil:
		return SSHKey{}, fmt.Errorf("auth: create ssh key: %w", err)
	}
	s.logger.InfoContext(ctx, "SSH key added", "user_id", sess.User.ID, "ssh_key_id", key.ID, "fingerprint", key.Fingerprint)
	return key, nil
}

// DeleteSSHKey removes the key keyID of sess's user in sudo mode (D9, D42,
// D72): one transaction holds the user row FOR UPDATE, re-checks the
// session and its sudo ticket, bumps auth_version, deletes the user's
// other sessions and re-stamps the acting one on a rotated ID (sudo kept),
// deletes the key (another user's or an unknown key is ErrSSHKeyNotFound
// and changes nothing), writes the RevokeUser entry (the revocation log
// head last) and records account:ssh-key.delete. The result is the acting
// session's rotated cookie.
func (s *Service) DeleteSSHKey(ctx context.Context, sess Session, keyID string, c Client) (*LoginResult, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, ErrUnauthorized
	}
	if s.revoker == nil {
		return nil, errors.New("auth: no revoker wired; refusing an SSH key removal without revocation")
	}
	if !ids.Valid(ids.SSHKey, keyID) {
		return nil, ErrSSHKeyNotFound
	}
	userID := sess.User.ID
	var res *LoginResult
	var next int64
	var fingerprint string
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if err := s.requireSudo(ctx, tx, sess, u.AuthVersion, s.clock.Now()); err != nil {
			return err
		}
		if next, err = q.BumpAuthVersion(ctx, userID); err != nil {
			return err
		}
		// D72: every other session of the user logs in again, the acting
		// one is re-stamped with the new auth_version.
		if _, err := q.DeleteOtherUserSessions(ctx, store.DeleteOtherUserSessionsParams{UserID: userID, Keep: sess.ID}); err != nil {
			return err
		}
		if res, err = s.rotateSession(ctx, tx, userID, sess.ID, next, true); err != nil {
			return err
		}
		removed, err := q.DeleteSshKey(ctx, store.DeleteSshKeyParams{ID: keyID, UserID: userID})
		if db.IsNoRows(err) {
			return ErrSSHKeyNotFound
		}
		if err != nil {
			return err
		}
		fingerprint = removed.Fingerprint
		if err := s.revoker.RevokeUser(ctx, tx, userID, next); err != nil {
			return err
		}
		s.Hooks.Run(ctx, HookSSHKeyDeleted)
		return s.recordSSHKey(ctx, tx, activity.AccountSshKeyDelete, userID, keyID, u.RootAdmin, c,
			activity.AccountSshKeyDeleteProperties{Name: removed.Name, Fingerprint: removed.Fingerprint})
	})
	var pe *problem.Error
	switch {
	case errors.As(err, &pe):
		return nil, err
	case err != nil:
		return nil, fmt.Errorf("auth: delete ssh key: %w", err)
	}
	s.logger.InfoContext(ctx, "SSH key removed; every SFTP session and credential of the user was revoked",
		"user_id", userID, "ssh_key_id", keyID, "fingerprint", fingerprint, "auth_version", next)
	return res, nil
}

// recordSSHKey records an SSH-key event of the user's own account
// (subjects the user and the key).
func (s *Service) recordSSHKey(ctx context.Context, tx pgx.Tx, name activity.Name, userID, keyID string, isAdmin bool, c Client, p interface {
	Build() (map[string]any, error)
},
) error {
	props, err := p.Build()
	if err != nil {
		return err
	}
	ev := userEvent(name, userID, c, props)
	ev.Subjects = append(ev.Subjects, activity.Subject{Type: "ssh_key", ID: keyID})
	ev.Actor.IsAdmin = isAdmin
	return s.record(ctx, tx, ev)
}

// SftpPasswordLogin reports the user's D23 switch: false is key-only SFTP.
// A missing preferences row is the default, true. q may be a transaction
// or nil (the pool).
func (s *Service) SftpPasswordLogin(ctx context.Context, q db.DBTX, userID string) (bool, error) {
	if q == nil {
		q = s.pool
	}
	v, err := store.New(q).GetSftpPasswordLogin(ctx, userID)
	if db.IsNoRows(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: sftp password login: %w", err)
	}
	return v, nil
}

// UpdateSftp sets the D23 switch of sess's user (PATCH
// /api/client/account/sftp; an authenticated session, no sudo): one
// transaction holds the user row FOR UPDATE, re-validates the session,
// stores the value and records account:sftp.update when it changed. It
// returns the stored value. Turning password SFTP off ends no live
// session by itself; a password lease is refused at its renewal once the
// renewal checks SftpPasswordLogin (TASK-0086), and new password logins
// are refused at once.
func (s *Service) UpdateSftp(ctx context.Context, sess Session, passwordLogin bool, c Client) (bool, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return false, ErrUnauthorized
	}
	userID := sess.User.ID
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if err := s.requireSession(ctx, tx, sess, u.AuthVersion, now); err != nil {
			return err
		}
		cur, err := s.SftpPasswordLogin(ctx, tx, userID)
		if err != nil {
			return err
		}
		if cur == passwordLogin {
			return nil
		}
		if _, err := q.SetSftpPasswordLogin(ctx, store.SetSftpPasswordLoginParams{UserID: userID, PasswordLogin: passwordLogin, UpdatedAt: now}); err != nil {
			return fmt.Errorf("auth: store sftp password login: %w", err)
		}
		return s.recordUser(ctx, tx, activity.AccountSftpUpdate, userID, u.RootAdmin, c, activity.AccountSftpUpdateProperties{PasswordLogin: passwordLogin})
	})
	var pe *problem.Error
	switch {
	case errors.As(err, &pe):
		return false, err
	case err != nil:
		return false, fmt.Errorf("auth: update sftp: %w", err)
	}
	return passwordLogin, nil
}

// SSHKeys is the key lookup of the SFTP grant and renewal paths (TASK-0086:
// AuthenticateSftpKey and RenewSftpSessions).
type SSHKeys struct{ s *Service }

// SSHKeys returns the key lookup.
func (s *Service) SSHKeys() SSHKeys { return SSHKeys{s: s} }

// Lookup returns the key of userID with fingerprint, read through q (nil:
// the pool); ok is false when the user has no such key.
func (k SSHKeys) Lookup(ctx context.Context, q db.DBTX, userID, fingerprint string) (key SSHKey, ok bool, err error) {
	if q == nil {
		q = k.s.pool
	}
	r, err := store.New(q).SshKeyByFingerprint(ctx, store.SshKeyByFingerprintParams{UserID: userID, Fingerprint: fingerprint})
	if db.IsNoRows(err) {
		return SSHKey{}, false, nil
	}
	if err != nil {
		return SSHKey{}, false, fmt.Errorf("auth: ssh key lookup: %w", err)
	}
	return SSHKey{ID: r.ID, Name: r.Name, Type: r.KeyType, Fingerprint: r.Fingerprint, CreatedAt: r.CreatedAt}, true, nil
}

// Exists reports whether the key keyID still exists for userID (a lease
// renewal of a key grant, D42), read through q (nil: the pool). A
// malformed ID does not exist.
func (k SSHKeys) Exists(ctx context.Context, q db.DBTX, userID, keyID string) (bool, error) {
	if !ids.Valid(ids.SSHKey, keyID) || userID == "" {
		return false, nil
	}
	if q == nil {
		q = k.s.pool
	}
	ok, err := store.New(q).SshKeyExists(ctx, store.SshKeyExistsParams{ID: keyID, UserID: userID})
	if err != nil {
		return false, fmt.Errorf("auth: ssh key exists: %w", err)
	}
	return ok, nil
}

// SftpKeyInput is one SFTP public-key login as the daemon reports it after
// it verified the client's signature (AuthenticateSftpKey, D42).
type SftpKeyInput struct {
	Username string
	KeyType  string
	KeyBlob  []byte
	ClientIP netip.Addr
	// Fence runs first in the grant transaction (SftpInput.Fence).
	Fence func(ctx context.Context, tx pgx.Tx) error
	// LockTarget is the grant's pre-user phase (SftpInput.LockTarget).
	LockTarget func(ctx context.Context, tx pgx.Tx) error
}

// inertUserID is looked up for an unknown username, so the fingerprint
// query runs for every login (rv0151 F2); no user has this ID (it is no
// UUIDv7, so ids.New never draws it and ids.Valid refuses it).
const inertUserID = "usr_00000000000000000000000000"

// AuthenticateSftpKey checks an SFTP key login (D22, D42, S-09, T-A03):
// the lockout counters shared with password logins, the key (D21 types and
// bounds, ParseSSHKeyWire), the user by username and the key by
// fingerprint in that user's keys (an unknown user looks up an inert ID,
// so both run the same queries), all outside a transaction against a
// snapshot of auth_version; then one transaction with the fence, the
// pre-user phase (LockTarget: the server FOR SHARE, before the user row as
// every account transaction), the user row FOR SHARE, auth_version
// unchanged, the key row FOR SHARE (a removal either waits for this grant
// and then revokes it, or this grant finds no key), compliance (D40) and
// authorize, which revalidates the grant under these locks. A user with a
// second factor is not refused (D42). Every refusal is
// ErrInvalidCredentials (or a rate limit), counts on both counters and
// answers after ResponseFloor since the call began (WaitFloor, rv0151 F2),
// so the malformed key, the unknown user, the absent key, the version race
// and the policy or authorization refusal cost the same; success resets
// the identifier counter. The result carries the key's ID and fingerprint
// (SftpUser.SSHKeyID, KeyFingerprint) for the grant and every renewal.
func (s *Service) AuthenticateSftpKey(ctx context.Context, in SftpKeyInput, authorize SftpAuthorize) (SftpUser, error) {
	start := s.clock.Now()
	name := NormalizeIdentifier(in.Username)
	identKey := counterKey("identifier", name)
	ipKey := counterKey("ip", ipSubject(in.ClientIP))
	q := store.New(s.pool)
	if err := s.checkLockout(ctx, q, identKey, ipKey); err != nil {
		return SftpUser{}, err
	}
	refuse := func() (SftpUser, error) {
		return SftpUser{}, s.sftpRefusal(ctx, start, s.fail(ctx, q, identKey, ipKey))
	}
	parsed, perr := ParseSSHKeyWire(in.KeyType, in.KeyBlob)
	row, err := q.GetUserByUsername(ctx, name)
	found := err == nil
	if err != nil && !db.IsNoRows(err) {
		return SftpUser{}, fmt.Errorf("auth: look up user: %w", err)
	}
	lookupID := inertUserID
	if found {
		lookupID = row.ID
	}
	key, matched, err := s.SSHKeys().Lookup(ctx, s.pool, lookupID, parsed.Fingerprint)
	if err != nil {
		return SftpUser{}, err
	}
	if perr != nil || !found || !matched {
		return refuse()
	}
	s.Hooks.Run(ctx, HookSftpKeyMatched)
	u := SftpUser{
		User:        User{ID: row.ID, Username: row.Username, Email: row.Email, RootAdmin: row.RootAdmin},
		AuthVersion: row.AuthVersion, SSHKeyID: key.ID, KeyFingerprint: key.Fingerprint,
	}
	var fenced error
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := runPreUser(ctx, tx, in.Fence, in.LockTarget, &fenced); err != nil {
			return err
		}
		tq := store.New(tx)
		locked, err := tq.LockUserForShare(ctx, row.ID)
		if db.IsNoRows(err) || (err == nil && locked.AuthVersion != row.AuthVersion) {
			return errVersionRace
		}
		if err != nil {
			return err
		}
		// SPEC-0009 D51 (TASK-0155): refused like a wrong key.
		if locked.Suspended {
			return ErrInvalidCredentials
		}
		k, err := tq.LockSshKeyByFingerprint(ctx, store.LockSshKeyByFingerprintParams{UserID: row.ID, Fingerprint: parsed.Fingerprint})
		if db.IsNoRows(err) || (err == nil && k.ID != key.ID) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return err
		}
		user := u.User
		user.RootAdmin = locked.RootAdmin
		compliant, err := s.Compliant(ctx, tx, user)
		if err != nil {
			return err
		}
		if !compliant {
			return ErrInvalidCredentials
		}
		s.Hooks.Run(ctx, HookSftpKeyLocked)
		if err := authorize(ctx, tx, u); err != nil {
			return err
		}
		return tq.ResetLoginCounter(ctx, identKey)
	})
	switch {
	case fenced != nil:
		return SftpUser{}, fenced
	case errors.Is(err, errVersionRace), errors.Is(err, ErrGrantUnavailable):
		return SftpUser{}, s.sftpRefusal(ctx, start, ErrInvalidCredentials)
	case errors.Is(err, ErrInvalidCredentials):
		return refuse()
	case err != nil:
		return SftpUser{}, fmt.Errorf("auth: sftp key grant: %w", err)
	}
	return u, nil
}

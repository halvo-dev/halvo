package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Second factors: TOTP, recovery codes and email MFA (SPEC-0009 D2–D5, D7,
// D27, D53, D54, D64, D90, D93; TASK-0150; S-09, S-10, S-13).
//
// The factor services live in this package: the stored factor kinds are
// the default FactorSource (SetFactors overrides it for tests), a
// challenge completes through CompleteFactor (D39) and a sudo
// confirmation through GrantSudo (D64). Every attempt to verify a code —
// at the MFA step, in sudo and when an enrollment is confirmed — runs
// under the attempt gate of the account and the client IP (D4): both
// counter rows are locked for the attempt, a locked one answers mfa_locked
// with Retry-After, and a failure is committed while the request answers
// mfa_invalid.
//
// Lock order (D31, D58): auth.users, auth.sessions, auth.tickets, the
// attempt counters (account, then IP), the factor rows.

// Limits of SPEC-0009 D3–D5 and § Limits.
const (
	// TotpEnrollmentTTL bounds a pending TOTP secret.
	TotpEnrollmentTTL = 10 * time.Minute
	// TotpIssuer is the issuer of the otpauth URI.
	TotpIssuer = "Halvo"

	RecoveryCodeCount = 10
	recoveryCodeChars = 10

	EmailCodeDigits     = 8
	EmailCodeTTL        = 10 * time.Minute
	EmailCodeAttempts   = 5
	EmailCodesPerWindow = 3
	EmailCodeWindow     = 15 * time.Minute

	MfaAccountThreshold = 5
	MfaAccountBaseDelay = 30 * time.Second
	MfaAccountMaxDelay  = 15 * time.Minute
	MfaAccountReset     = time.Hour
	MfaIPLimit          = 20
	MfaIPWindow         = 10 * time.Minute
)

// Errors of the factor services.
var (
	// ErrMfaInvalid: a wrong, used, replayed or expired code.
	ErrMfaInvalid = problem.New(apierrors.MfaInvalid, "The code is wrong or has expired.")
	// ErrMfaLastFactor: removing the last factor of a user under
	// auth.mfa_required (D7, D90).
	ErrMfaLastFactor = problem.New(apierrors.MfaLastFactor, "Your last second factor cannot be removed while a second factor is required.")
	// ErrFactorNotFound: the factor to remove is not enrolled.
	ErrFactorNotFound = problem.New(apierrors.NotFound, "This second factor is not enrolled.")

	errNoMasterKey = errors.New("auth: no master key wired; second factors are unavailable")
)

// mfaKeys are the master key of the TOTP secret envelopes (D2) and the
// HMAC keys derived from it with a purpose label: email codes (D54) and
// recovery codes (D95).
type mfaKeys struct {
	master      secret.Secret
	codeKey     []byte
	recoveryKey []byte
	// powKey is the HMAC key of the proof-of-work challenges (SPEC-0009
	// D48, TASK-0152; captcha.go).
	powKey []byte
}

// deriveKey is HMAC-SHA256(master, label): one server key per purpose.
func deriveKey(master secret.Secret, label string) []byte {
	m := hmac.New(sha256.New, master.RevealBytes())
	m.Write([]byte(label))
	return m.Sum(nil)
}

// SetMasterKey wires the panel's envelope master key (set once at startup,
// app.go): TOTP secrets are sealed with it and the email-code and
// recovery-code HMAC keys and the proof-of-work challenge key (D48) are
// derived from it. A zero key leaves the factor services unavailable
// (every enrollment and verification fails with an internal error).
func (s *Service) SetMasterKey(master secret.Secret) {
	if master.IsZero() {
		s.keys.Store(nil)
		return
	}
	s.keys.Store(&mfaKeys{
		master: master, codeKey: deriveKey(master, "halvo/auth/email-code/v1"),
		recoveryKey: deriveKey(master, "halvo/auth/recovery-code/v1"),
		powKey:      deriveKey(master, "halvo/auth/pow-challenge/v1"),
	})
}

func (s *Service) mfaKeys() (*mfaKeys, error) {
	k := s.keys.Load()
	if k == nil {
		return nil, errNoMasterKey
	}
	return k, nil
}

// storedFactors is the default FactorSource: the kinds of 00071 and
// 00072 in the order of MfaFactorKind (a suspect passkey still counts,
// D47: it is refused at every use but never downgrades the account).
func (s *Service) storedFactors(ctx context.Context, dbtx db.DBTX, userID string) ([]FactorKind, error) {
	f, err := store.New(dbtx).StoredFactors(ctx, userID)
	if err != nil {
		return nil, err
	}
	var kinds []FactorKind
	if f.Totp {
		kinds = append(kinds, FactorTOTP)
	}
	if f.Email {
		kinds = append(kinds, FactorEmail)
	}
	if f.Passkeys > 0 {
		kinds = append(kinds, FactorPasskey)
	}
	return kinds, nil
}

// MfaStatus is GET /api/client/account/mfa.
type MfaStatus struct {
	Factors                []FactorKind
	Passkeys               int
	RecoveryCodesRemaining int
	Required               bool
	EmailVerified          bool
}

// MfaStatus returns the session user's factors (D7, D8).
func (s *Service) MfaStatus(ctx context.Context, sess Session) (MfaStatus, error) {
	return s.mfaStatus(ctx, sess.User.ID)
}

func (s *Service) mfaStatus(ctx context.Context, userID string) (MfaStatus, error) {
	q := store.New(s.pool)
	u, err := q.GetMfaUser(ctx, userID)
	if db.IsNoRows(err) {
		return MfaStatus{}, ErrUnauthorized
	}
	if err != nil {
		return MfaStatus{}, fmt.Errorf("auth: user: %w", err)
	}
	kinds, err := s.UserFactors(ctx, nil, u.ID)
	if err != nil {
		return MfaStatus{}, err
	}
	f, err := q.StoredFactors(ctx, u.ID)
	if err != nil {
		return MfaStatus{}, fmt.Errorf("auth: factors: %w", err)
	}
	required, err := s.Covered(ctx, nil, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
	if err != nil {
		return MfaStatus{}, err
	}
	return MfaStatus{
		Factors: kinds, Passkeys: int(f.Passkeys), RecoveryCodesRemaining: int(f.RecoveryCodes), EmailVerified: u.EmailVerified, Required: required,
	}, nil
}

// resetFactors removes every factor (TOTP, email MFA, passkeys), pending
// enrollment, open email code, passkey challenge and recovery code of a
// user inside the caller's transaction (the recovery CLI D45 and
// `halvo user disable-mfa` D27), then the factors of the other factor
// services (SetFactorReset).
func (s *Service) resetFactors(ctx context.Context, tx pgx.Tx, userID string) error {
	q := store.New(tx)
	for _, del := range []func(context.Context, string) (int64, error){
		q.DeleteTotpFactor, q.DeleteTotpEnrollment, q.DeleteEmailMfa, q.DeleteRecoveryCodes, q.DeleteAllEmailCodes,
		q.DeleteUserPasskeys, q.DeleteUserWebauthnChallenges,
	} {
		if _, err := del(ctx, userID); err != nil {
			return fmt.Errorf("auth: remove factors: %w", err)
		}
	}
	if fn := s.factorReset.Load(); fn != nil {
		if err := (*fn)(ctx, tx, userID); err != nil {
			return fmt.Errorf("auth: remove factors: %w", err)
		}
	}
	return nil
}

// DisableMfa is `halvo user disable-mfa <email>` (D27; the CLI binding is
// TASK-0086's): in one transaction under the user row lock it removes
// TOTP, email MFA, passkeys and recovery codes, bumps auth_version,
// deletes every session, writes the SPEC-0003 revocation and records
// admin:user.mfa-disabled with actor system.
func (s *Service) DisableMfa(ctx context.Context, email string) error {
	if s.revoker == nil {
		return errors.New("auth: no revoker wired; refusing to remove factors without revocation")
	}
	email = NormalizeIdentifier(email)
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockLoginMethods(ctx, tx); err != nil {
			return err
		}
		q := store.New(tx)
		u, err := q.LockUserByEmailForMfaReset(ctx, email)
		if db.IsNoRows(err) {
			return ErrNoSuchAccount
		}
		if err != nil {
			return err
		}
		if err := s.resetFactors(ctx, tx, u.ID); err != nil {
			return err
		}
		next, err := q.BumpAuthVersion(ctx, u.ID)
		if err != nil {
			return err
		}
		if _, err := q.DeleteUserSessions(ctx, u.ID); err != nil {
			return err
		}
		if err := s.revoker.RevokeUser(ctx, tx, u.ID, next); err != nil {
			return err
		}
		return s.record(ctx, tx, activity.Event{
			Name: activity.AdminUserMfaDisabled, Actor: activity.Actor{Kind: activity.SystemActor},
			Subjects: []activity.Subject{{Type: "user", ID: u.ID}}, Properties: noProps(),
		})
	})
	if errors.Is(err, ErrNoSuchAccount) {
		return err
	}
	if err != nil {
		return fmt.Errorf("auth: disable mfa: %w", err)
	}
	s.logger.InfoContext(ctx, "second factors removed by the CLI; every session and credential of the user revoked")
	return nil
}

// The attempt gate (D4, S-09).

// attemptGate is the locked counters of one attempt.
type attemptGate struct {
	userKey, ipKey []byte
}

func mfaUserKey(userID string) []byte { return counterKey("mfa_user", userID) }
func mfaIPKey(ip netip.Addr) []byte   { return counterKey("mfa_ip", ipSubject(ip)) }

// beginAttempt locks the account's and the client IP's counter rows (in
// that order) for the attempt and refuses with mfa_locked while either is
// locked; a refusal writes nothing.
func (s *Service) beginAttempt(ctx context.Context, tx pgx.Tx, userID string, ip netip.Addr) (attemptGate, error) {
	g := attemptGate{userKey: mfaUserKey(userID), ipKey: mfaIPKey(ip)}
	now := s.clock.Now()
	q := store.New(tx)
	var until time.Time
	for _, c := range []struct {
		key  []byte
		kind string
	}{{g.userKey, "user"}, {g.ipKey, "ip"}} {
		row, err := lockCounter(ctx, q, c.key, c.kind, now)
		if err != nil {
			return attemptGate{}, err
		}
		if row.LockedUntil != nil && row.LockedUntil.After(now) && row.LockedUntil.After(until) {
			until = *row.LockedUntil
		}
	}
	if !until.IsZero() {
		return attemptGate{}, mfaLocked(until.Sub(now))
	}
	return g, nil
}

// lockCounter inserts the counter row if missing and locks it; a row that
// a concurrent prune deleted while this attempt waited for it is inserted
// again.
func lockCounter(ctx context.Context, q *store.Queries, key []byte, kind string, now time.Time) (store.LockMfaCounterRow, error) {
	for range 3 {
		if err := q.InsertMfaCounter(ctx, store.InsertMfaCounterParams{Key: key, Kind: kind, WindowStart: now}); err != nil {
			return store.LockMfaCounterRow{}, fmt.Errorf("auth: attempt counter: %w", err)
		}
		row, err := q.LockMfaCounter(ctx, key)
		if db.IsNoRows(err) {
			continue
		}
		if err != nil {
			return store.LockMfaCounterRow{}, fmt.Errorf("auth: attempt counter: %w", err)
		}
		return row, nil
	}
	return store.LockMfaCounterRow{}, errors.New("auth: attempt counter vanished repeatedly")
}

// mfaLockedCheck refuses with mfa_locked while the account or the IP is
// locked, without counting (code requests).
func (s *Service) mfaLockedCheck(ctx context.Context, dbtx db.DBTX, userID string, ip netip.Addr) error {
	now := s.clock.Now()
	q := store.New(dbtx)
	var until time.Time
	for _, key := range [][]byte{mfaUserKey(userID), mfaIPKey(ip)} {
		row, err := q.GetMfaCounter(ctx, key)
		if db.IsNoRows(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("auth: attempt counter: %w", err)
		}
		if row.LockedUntil != nil && row.LockedUntil.After(now) && row.LockedUntil.After(until) {
			until = *row.LockedUntil
		}
	}
	if !until.IsZero() {
		return mfaLocked(until.Sub(now))
	}
	return nil
}

func mfaLocked(retry time.Duration) error {
	return &problem.Error{Code: apierrors.MfaLocked, Detail: "Too many wrong codes. Please wait before trying again.", RetryAfter: retry}
}

// attemptFailed counts a failure on both counters: the account locks from
// MfaAccountThreshold failures for MfaAccountDelay (the count restarts
// after MfaAccountReset without a failure); the IP locks for the rest of
// its MfaIPWindow from MfaIPLimit failures.
func (s *Service) attemptFailed(ctx context.Context, tx pgx.Tx, g attemptGate) error {
	now := s.clock.Now()
	q := store.New(tx)
	u, err := q.LockMfaCounter(ctx, g.userKey)
	if err != nil {
		return fmt.Errorf("auth: attempt counter: %w", err)
	}
	failures := u.Failures
	if failures > 0 && now.Sub(u.LastFailure) >= MfaAccountReset {
		failures = 0
	}
	failures++
	var until *time.Time
	if failures >= MfaAccountThreshold {
		t := now.Add(MfaAccountDelay(int(failures - MfaAccountThreshold)))
		until = &t
	}
	if err := q.SetMfaCounter(ctx, store.SetMfaCounterParams{Key: g.userKey, Failures: failures, WindowStart: u.WindowStart, LastFailure: now, LockedUntil: until}); err != nil {
		return fmt.Errorf("auth: attempt counter: %w", err)
	}
	ip, err := q.LockMfaCounter(ctx, g.ipKey)
	if err != nil {
		return fmt.Errorf("auth: attempt counter: %w", err)
	}
	start, n := ip.WindowStart, ip.Failures
	if now.Sub(start) >= MfaIPWindow {
		start, n = now, 0
	}
	n++
	until = nil
	if n >= MfaIPLimit {
		t := start.Add(MfaIPWindow)
		until = &t
	}
	if err := q.SetMfaCounter(ctx, store.SetMfaCounterParams{Key: g.ipKey, Failures: n, WindowStart: start, LastFailure: now, LockedUntil: until}); err != nil {
		return fmt.Errorf("auth: attempt counter: %w", err)
	}
	return nil
}

// attemptSucceeded resets the account's counter (D4); the IP's stays.
func (s *Service) attemptSucceeded(ctx context.Context, tx pgx.Tx, g attemptGate) error {
	if err := store.New(tx).ResetMfaCounter(ctx, g.userKey); err != nil {
		return fmt.Errorf("auth: attempt counter: %w", err)
	}
	return nil
}

// MfaAccountDelay is the account delay after the threshold was reached
// with extra further failures: 30 s, 1 min, 2 min, … up to 15 min (D4).
func MfaAccountDelay(extra int) time.Duration {
	if extra < 0 {
		extra = 0
	}
	if extra >= 6 {
		return MfaAccountMaxDelay
	}
	return min(MfaAccountBaseDelay<<extra, MfaAccountMaxDelay)
}

// The MFA step (D1, D38, D39).

// errAttemptFailed marks a committed failed attempt inside a transaction
// function; the caller answers ErrMfaInvalid after the commit.
var errAttemptFailed = errors.New("auth: attempt failed")

// codeCheck verifies a code inside the attempt's transaction; false is a
// wrong code (its side effects, e.g. a spent email-code attempt, commit).
type codeCheck func(ctx context.Context, tx pgx.Tx) (bool, error)

// mfaStep completes the pending session sess with a second factor: the
// session must be mfa_pending, the user must own the factor kind need
// (any factor when need is ""), the attempt gate must be open, then check
// verifies the code. A success runs after (if any), completes the factor
// (CompleteFactor: a new session ID, authenticated) and records
// auth:mfa.success and auth:login; a failure records auth:mfa.failure.
func (s *Service) mfaStep(ctx context.Context, sess Session, need FactorKind, satisfied, kind string, c Client, check codeCheck, after func(context.Context, pgx.Tx) error) (*LoginResult, error) {
	if sess.ID == 0 || sess.State != StateMfaPending {
		return nil, ErrMfaRequired
	}
	var res *LoginResult
	err := s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserForSignIn(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if row.AuthVersion != locked.AuthVersion {
			return ErrUnauthorized
		}
		if row.State != StateMfaPending {
			return ErrMfaRequired
		}
		kinds, err := s.UserFactors(ctx, tx, sess.User.ID)
		if err != nil {
			return err
		}
		if len(kinds) == 0 || (need != "" && !slices.Contains(kinds, need)) {
			return ErrMfaRequired
		}
		g, err := s.beginAttempt(ctx, tx, sess.User.ID, c.IP)
		if err != nil {
			return err
		}
		ok, err := check(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			if err := s.attemptFailed(ctx, tx, g); err != nil {
				return err
			}
			if err := s.recordUser(ctx, tx, activity.AuthMfaFailure, sess.User.ID, locked.RootAdmin, c, activity.AuthMfaFailureProperties{Kind: kind}); err != nil {
				return err
			}
			return errAttemptFailed
		}
		if err := s.attemptSucceeded(ctx, tx, g); err != nil {
			return err
		}
		if after != nil {
			if err := after(ctx, tx); err != nil {
				return err
			}
		}
		if res, err = s.CompleteFactor(ctx, tx, sess, satisfied); err != nil {
			return err
		}
		if err := s.recordUser(ctx, tx, activity.AuthMfaSuccess, sess.User.ID, locked.RootAdmin, c, activity.AuthMfaSuccessProperties{Kind: kind}); err != nil {
			return err
		}
		return s.recordUser(ctx, tx, activity.AuthLogin, sess.User.ID, locked.RootAdmin, c, activity.AuthLoginProperties{Method: row.AuthMethod})
	})
	if errors.Is(err, errAttemptFailed) {
		return nil, ErrMfaInvalid
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return res, nil
}

// sudoStep enters sudo mode for the authenticated session sess with a code
// (D9, D64): the user must own the factor kind need (any factor when ""),
// the attempt gate must be open, then check verifies the code; a success
// runs after and GrantSudo (rotation, ticket, auth:sudo with method).
func (s *Service) sudoStep(ctx context.Context, sess Session, need FactorKind, method string, c Client, check codeCheck, after func(context.Context, pgx.Tx) error) (*SudoGrant, error) {
	if sess.ID == 0 || sess.State != StateAuthenticated {
		return nil, ErrMfaRequired
	}
	var g *SudoGrant
	err := s.inTxKeeping(ctx, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && sv != locked.AuthVersion) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if need != FactorEmail {
			kinds, err := s.UserFactors(ctx, tx, sess.User.ID)
			if err != nil {
				return err
			}
			if len(kinds) == 0 || (need != "" && !slices.Contains(kinds, need)) {
				return ErrMfaInvalid
			}
		}
		gate, err := s.beginAttempt(ctx, tx, sess.User.ID, c.IP)
		if err != nil {
			return err
		}
		ok, err := check(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			if err := s.attemptFailed(ctx, tx, gate); err != nil {
				return err
			}
			return errAttemptFailed
		}
		if err := s.attemptSucceeded(ctx, tx, gate); err != nil {
			return err
		}
		if after != nil {
			if err := after(ctx, tx); err != nil {
				return err
			}
		}
		g, err = s.GrantSudo(ctx, tx, sess, method, c, locked.AuthVersion)
		return err
	})
	if errors.Is(err, errAttemptFailed) {
		return nil, ErrMfaInvalid
	}
	if errors.Is(err, errVersionRace) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, mfaErr(err)
	}
	return g, nil
}

// EnterSudoCode enters sudo mode with a TOTP or recovery code
// (POST /api/client/auth/sudo, methods totp and recovery_code, D9). A
// recovery code is used up, logs auth:recovery-code.use and mails the user
// (D3). Failures count on the attempt gate (D4).
func (s *Service) EnterSudoCode(ctx context.Context, sess Session, method string, code secret.Secret, c Client) (*SudoGrant, error) {
	switch method {
	case SudoMethodTOTP:
		return s.sudoStep(ctx, sess, FactorTOTP, method, c, s.totpCheck(sess.User.ID, code), nil)
	case SudoMethodRecoveryCode:
		h, ok, err := s.recoveryCodeMAC(sess.User.ID, code)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrMfaInvalid
		}
		return s.sudoStep(ctx, sess, "", method, c, s.recoveryCheck(sess.User.ID, h), s.recoveryUsed(sess.User.ID, sess.User.RootAdmin, c))
	default:
		return nil, ErrMfaInvalid
	}
}

// recordUser records a user-actor event of the user's own account with
// properties p.
func (s *Service) recordUser(ctx context.Context, tx pgx.Tx, name activity.Name, userID string, isAdmin bool, c Client, p interface {
	Build() (map[string]any, error)
},
) error {
	props := noProps()
	if p != nil {
		var err error
		if props, err = p.Build(); err != nil {
			return err
		}
	}
	ev := userEvent(name, userID, c, props)
	ev.Actor.IsAdmin = isAdmin
	return s.record(ctx, tx, ev)
}

// noticeMail queues a security notice (factor added or removed, recovery
// code used) in a savepoint of tx: a notice that cannot be queued is
// logged and does not undo the change it reports (the mail templates are
// TASK-0086's; without configured mail nothing is queued).
func (s *Service) noticeMail(ctx context.Context, tx pgx.Tx, what, userID string, send func(context.Context, pgx.Tx) error) error {
	ok, err := s.mailConfigured(ctx)
	if err != nil || !ok {
		if err != nil {
			s.logger.WarnContext(ctx, "security notice not queued", "notice", what, "user_id", userID, "error", err.Error())
		}
		return nil
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := send(ctx, sp); err != nil {
		_ = sp.Rollback(ctx)
		s.logger.WarnContext(ctx, "security notice not queued", "notice", what, "user_id", userID, "error", err.Error())
		return nil
	}
	return sp.Commit(ctx)
}

// factorChanged records account:mfa.enable or .disable of kind and queues
// the factor_added or factor_removed notice.
func (s *Service) factorChanged(ctx context.Context, tx pgx.Tx, userID string, isAdmin bool, c Client, kind FactorKind, added bool) error {
	var err error
	if added {
		err = s.recordUser(ctx, tx, activity.AccountMfaEnable, userID, isAdmin, c, activity.AccountMfaEnableProperties{Kind: string(kind)})
	} else {
		err = s.recordUser(ctx, tx, activity.AccountMfaDisable, userID, isAdmin, c, activity.AccountMfaDisableProperties{Kind: string(kind)})
	}
	if err != nil {
		return err
	}
	return s.noticeMail(ctx, tx, "factor_changed", userID, func(ctx context.Context, tx pgx.Tx) error {
		return s.mailer.SendFactorChanged(ctx, tx, userID, kind, added)
	})
}

// removeFactor is DELETE …/mfa/totp and …/mfa/email (sudo, D7, D90): the
// factor must exist (404); the last factor of a user under
// auth.mfa_required is refused (409 mfa_last_factor). Without any factor
// left, the recovery codes go too.
func (s *Service) removeFactor(ctx context.Context, sess Session, kind FactorKind, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockLoginMethods(ctx, tx); err != nil {
			return err
		}
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		kinds, err := s.UserFactors(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if !slices.Contains(kinds, kind) {
			return ErrFactorNotFound
		}
		if len(kinds) == 1 {
			covered, err := s.Covered(ctx, tx, User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin})
			if err != nil {
				return err
			}
			if covered {
				return ErrMfaLastFactor
			}
		}
		return s.RootGuard().keepUsableRoot(ctx, tx, ErrMfaLastFactor, func() error {
			q := store.New(tx)
			switch kind {
			case FactorTOTP:
				if _, err := q.DeleteTotpFactor(ctx, u.ID); err != nil {
					return err
				}
			case FactorEmail:
				if _, err := q.DeleteEmailMfa(ctx, u.ID); err != nil {
					return err
				}
				if _, err := q.DeleteUserEmailCodes(ctx, store.DeleteUserEmailCodesParams{UserID: u.ID, Purpose: EmailCodeMfa}); err != nil {
					return err
				}
			}
			if len(kinds) == 1 {
				if _, err := q.DeleteRecoveryCodes(ctx, u.ID); err != nil {
					return err
				}
			}
			return s.factorChanged(ctx, tx, u.ID, u.RootAdmin, c, kind, false)
		})
	})
	return mfaErr(err)
}

// DisableTotp removes TOTP (DELETE /api/client/account/mfa/totp).
func (s *Service) DisableTotp(ctx context.Context, sess Session, c Client) error {
	return s.removeFactor(ctx, sess, FactorTOTP, c)
}

// DisableEmailMfa removes email MFA (DELETE /api/client/account/mfa/email).
func (s *Service) DisableEmailMfa(ctx context.Context, sess Session, c Client) error {
	return s.removeFactor(ctx, sess, FactorEmail, c)
}

// lockForAccountChange locks the session user's row FOR UPDATE and
// re-validates the sudo session (D9) for an account mutation.
func (s *Service) lockForAccountChange(ctx context.Context, tx pgx.Tx, sess Session) (store.LockMfaUserForUpdateRow, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return store.LockMfaUserForUpdateRow{}, ErrUnauthorized
	}
	u, err := store.New(tx).LockMfaUserForUpdate(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return store.LockMfaUserForUpdateRow{}, ErrUnauthorized
	}
	if err != nil {
		return store.LockMfaUserForUpdateRow{}, err
	}
	if err := s.requireSudo(ctx, tx, sess, u.AuthVersion, s.clock.Now()); err != nil {
		return store.LockMfaUserForUpdateRow{}, err
	}
	return u, nil
}

// lockPendingSession locks the user row FOR UPDATE and the pending session
// of state for a first-factor enrollment (D38): it must still be in state
// with the user's auth_version, and the user must have no factor.
func (s *Service) lockSetupSession(ctx context.Context, tx pgx.Tx, sess Session) (store.LockMfaUserForUpdateRow, store.LockSessionForUpdateRow, error) {
	var zu store.LockMfaUserForUpdateRow
	var zs store.LockSessionForUpdateRow
	if sess.ID == 0 || sess.State != StateMfaSetupRequired {
		return zu, zs, ErrMfaRequired
	}
	q := store.New(tx)
	u, err := q.LockMfaUserForUpdate(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return zu, zs, ErrUnauthorized
	}
	if err != nil {
		return zu, zs, err
	}
	row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: u.ID, Now: s.clock.Now()})
	if db.IsNoRows(err) || (err == nil && row.AuthVersion != u.AuthVersion) {
		return zu, zs, ErrUnauthorized
	}
	if err != nil {
		return zu, zs, err
	}
	if row.State != StateMfaSetupRequired {
		return zu, zs, ErrMfaRequired
	}
	has, err := s.HasSecondFactor(ctx, tx, u.ID)
	if err != nil {
		return zu, zs, err
	}
	if has {
		return zu, zs, ErrMfaRequired
	}
	return u, row, nil
}

// newSetupTicket replaces the session's setup ticket (purpose
// first_factor, bound to session, user and auth_version, D38) by a new
// one; the pending enrollment or email code of the old one dies with it.
func (s *Service) newSetupTicket(ctx context.Context, tx pgx.Tx, userID string, sessionID, authVersion int64) (Ticket, error) {
	if _, err := store.New(tx).DeleteSessionTickets(ctx, store.DeleteSessionTicketsParams{SessionID: &sessionID, Purpose: PurposeFirstFactor}); err != nil {
		return Ticket{}, err
	}
	return s.IssueTicket(ctx, tx, TicketBinding{Purpose: PurposeFirstFactor, UserID: userID, SessionID: sessionID, AuthVersion: authVersion}, PendingLifetime)
}

// setupTicket returns the session's valid setup ticket bound to exactly
// user and auth_version, locked; anything else is ErrChallengeInvalid.
func (s *Service) setupTicket(ctx context.Context, tx pgx.Tx, userID string, sessionID, authVersion int64) (string, error) {
	t, err := store.New(tx).FindSessionTicket(ctx, store.FindSessionTicketParams{SessionID: &sessionID, Purpose: PurposeFirstFactor, Now: s.clock.Now()})
	if db.IsNoRows(err) {
		return "", ErrChallengeInvalid
	}
	if err != nil {
		return "", err
	}
	if deref(t.UserID) != userID || derefInt(t.AuthVersion) != authVersion {
		return "", ErrChallengeInvalid
	}
	return t.ID, nil
}

// inTxKeeping is db.InTx that also commits when fn returns
// errAttemptFailed (a failed attempt whose counting must persist) and then
// returns it.
func (s *Service) inTxKeeping(ctx context.Context, fn func(pgx.Tx) error) error {
	var kept error
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := fn(tx)
		if errors.Is(err, errAttemptFailed) {
			kept = err
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	return kept
}

// mfaErr passes problems through and wraps everything else.
func mfaErr(err error) error {
	if err == nil {
		return nil
	}
	var p *problem.Error
	if errors.As(err, &p) {
		return err
	}
	return fmt.Errorf("auth: second factor: %w", err)
}

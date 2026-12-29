package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The login state machine (SPEC-0009 D1, D38–D40, D55, D62; T-A02, T-D02,
// S-10).
//
// Exactly two functions write a session row: establish (EstablishSession
// and its transition path: CompleteFactor and the compliance demotion of
// Authenticate) and rotateSession (the state-keeping rotation of a password
// change, a session revocation and sudo entry). TestSessionWriters
// enumerates every statement that inserts into or deletes from
// auth.sessions and the functions that call it.
//
// Lock order (D31, D58, D70): the root guard's advisory lock (if any),
// auth.users, auth.sessions, auth.tickets, the revocation log head last.

// Session states (D1). One state field decides access (§ Access matrix).
const (
	StateAuthenticated    = "authenticated"
	StateMfaPending       = "mfa_pending"
	StateMfaSetupRequired = "mfa_setup_required"
)

// Login methods: the first factor that created a session (Session.Method,
// the auth:login method of D28).
const (
	MethodPassword  = "password"
	MethodPasskey   = "passkey"
	MethodOIDC      = "oidc"
	MethodDiscord   = "discord"
	MethodGitHub    = "github"
	MethodSteam     = "steam"
	MethodFacebook  = "facebook"
	MethodX         = "x"
	MethodBitbucket = "bitbucket"
	MethodRecovery  = "recovery"
)

// Satisfied factors as stored in authenticated_factors. SatisfiedIdentity
// is an IdP callback (first factor only; the IdP's amr is never trusted,
// D39); SatisfiedPasskeyUV is a user-verified passkey login, which
// satisfies both factors (D1).
const (
	SatisfiedPassword     = "password"
	SatisfiedIdentity     = "identity"
	SatisfiedPasskeyUV    = "passkey_uv"
	SatisfiedTOTP         = "totp"
	SatisfiedEmail        = "email"
	SatisfiedPasskey      = "passkey"
	SatisfiedRecoveryCode = "recovery_code"
)

// Lifetimes of SPEC-0009 § Limits.
const (
	// PendingLifetime bounds an mfa_pending or mfa_setup_required session
	// (D38).
	PendingLifetime = 10 * time.Minute
	// RememberIdle and RememberAbsolute are the remember-me lifetimes
	// (D55).
	RememberIdle     = 30 * 24 * time.Hour
	RememberAbsolute = 90 * 24 * time.Hour
)

// FactorSet is a set of satisfied factors.
type FactorSet []string

// complete reports whether the set satisfies the second factor: a second
// factor was verified or the first one was a user-verified passkey (D1).
func (f FactorSet) complete() bool {
	for _, x := range f {
		switch x {
		case SatisfiedPasskeyUV, SatisfiedTOTP, SatisfiedEmail, SatisfiedPasskey, SatisfiedRecoveryCode:
			return true
		}
	}
	return false
}

func (f FactorSet) with(x string) FactorSet {
	if slices.Contains(f, x) {
		return slices.Clone(f)
	}
	return append(slices.Clone(f), x)
}

// Errors of the access matrix and the state machine.
var (
	// ErrMfaRequired: the session is not MFA-authenticated, or the user
	// does not comply with auth.mfa_required (D38, D40).
	ErrMfaRequired = problem.New(apierrors.MfaRequired, "A second factor is required.")
	// ErrSudoRequired: the operation needs a sudo ticket of the last
	// 15 min (D9).
	ErrSudoRequired = problem.New(apierrors.SudoRequired, "Please confirm your identity again.")
	// ErrRootSessionRequired: the operation needs a human root admin's
	// session in sudo mode (D49).
	ErrRootSessionRequired = problem.New(apierrors.RootSessionRequired, "This change needs a root administrator in sudo mode.")
	// ErrChallengeInvalid: a ticket of another purpose, session, user or
	// auth_version, or an unknown, used or expired one (D38).
	ErrChallengeInvalid = problem.New(apierrors.ChallengeInvalid, "The confirmation is invalid or has expired.")

	// errVersionRace: auth_version moved between the snapshot and the lock
	// (a concurrent password change); refused like a wrong password.
	errVersionRace = errors.New("auth: auth_version changed during the attempt")
	// errPasswordLoginDisabled: auth.password_login = disabled (D12).
	errPasswordLoginDisabled = errors.New("auth: password login is disabled")
)

// EstablishInput is one session creation (D39).
type EstablishInput struct {
	User User
	// Method is the first factor (Method*); Satisfied the factors verified
	// by this login (Satisfied*).
	Method    string
	Satisfied FactorSet
	Remember  bool
	Client    Client
	// AuthVersion, if not zero, is the auth_version snapshot the caller
	// verified the credential against; another version under the lock
	// fails with errVersionRace.
	AuthVersion int64
	// Replace is a session token the client presented: that session is
	// deleted, never reused (no session fixation; a primary login replaces
	// the session, § Access matrix).
	Replace secret.Secret
}

// EstablishSession is the only function that creates a session (D39),
// inside the caller's transaction: it locks the user row for a sign-in
// (LockUserForSignIn; a caller that locks it before must not take a weaker
// lock) and applies D1 and D40: with a second factor and the second factor
// not yet satisfied → mfa_pending; MFA required (auth.mfa_required covers
// the user) but no factor → mfa_setup_required; else authenticated. A
// pending session lives PendingLifetime absolute. The result carries the new
// session and its cookie token. The caller records its own event.
func (s *Service) EstablishSession(ctx context.Context, tx pgx.Tx, in EstablishInput) (*LoginResult, error) {
	q := store.New(tx)
	locked, err := q.LockUserForSignIn(ctx, in.User.ID)
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: lock user: %w", err)
	}
	if in.AuthVersion != 0 && locked.AuthVersion != in.AuthVersion {
		return nil, errVersionRace
	}
	// SPEC-0009 D51 (TASK-0155): no session for a suspended user, whatever
	// the first factor (password, passkey, identity provider, recovery
	// ticket).
	if locked.Suspended {
		return nil, ErrAccountSuspended
	}
	u, err := q.GetUserState(ctx, in.User.ID)
	if err != nil {
		return nil, fmt.Errorf("auth: user: %w", err)
	}
	user := User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin}
	state, err := s.stateFor(ctx, tx, user, in.Satisfied)
	if err != nil {
		return nil, err
	}
	if h, ok := hashPresented(in.Replace); ok {
		if _, err := q.DeleteSession(ctx, h); err != nil {
			return nil, err
		}
	}
	policy, err := q.CurrentPolicy(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: policy: %w", err)
	}
	now := s.clock.Now()
	return s.establish(ctx, tx, sessionRow{
		user: user, hasPassword: u.HasPassword, state: state, factors: in.Satisfied, method: in.Method,
		remember: in.Remember, policyVersion: policy, authVersion: locked.AuthVersion,
		createdAt: now, client: in.Client, publicID: ids.New(ids.Session),
	}, 0)
}

// stateFor applies D1 and D40 to a user and the satisfied factors.
func (s *Service) stateFor(ctx context.Context, dbtx db.DBTX, u User, satisfied FactorSet) (string, error) {
	if satisfied.complete() {
		return StateAuthenticated, nil
	}
	has, err := s.HasSecondFactor(ctx, dbtx, u.ID)
	if err != nil {
		return "", err
	}
	if has {
		return StateMfaPending, nil
	}
	covered, err := s.Covered(ctx, dbtx, u)
	if err != nil {
		return "", err
	}
	if covered {
		return StateMfaSetupRequired, nil
	}
	return StateAuthenticated, nil
}

// sessionRow is a session to write.
type sessionRow struct {
	user          User
	hasPassword   bool
	state         string
	factors       FactorSet
	method        string
	remember      bool
	policyVersion int64
	authVersion   int64
	createdAt     time.Time
	// absolute, if not zero, caps the absolute expiry (the demotion keeps
	// a shorter remaining lifetime).
	absolute time.Time
	client   Client
	publicID string
}

// establish writes a new session in state row.state with fresh lifetimes
// (pending: PendingLifetime; else the remember or default lifetimes) and
// deletes the session replacing, if not zero, in the same transaction:
// EstablishSession and its transition path (D1: the session ID is rotated
// at every state change, and the transition drops sudo with the old row).
// An authenticated session completes a sign-in, whatever its method: it sets
// last_sign_in_at. A rotated session (rotateSession) does not.
func (s *Service) establish(ctx context.Context, tx pgx.Tx, row sessionRow, replacing int64) (*LoginResult, error) {
	q := store.New(tx)
	if replacing != 0 {
		if _, err := q.DeleteSessionByID(ctx, replacing); err != nil {
			return nil, err
		}
	}
	now := s.clock.Now()
	idle, absolute := now.Add(SessionIdle), now.Add(SessionAbsolute)
	if row.remember {
		idle, absolute = now.Add(RememberIdle), now.Add(RememberAbsolute)
	}
	if row.state != StateAuthenticated {
		idle, absolute = now.Add(PendingLifetime), now.Add(PendingLifetime)
	}
	if !row.absolute.IsZero() && row.absolute.Before(absolute) {
		absolute = row.absolute
	}
	idle = minTime(idle, absolute)
	token, hashToken := newSessionToken()
	if row.factors == nil {
		row.factors = FactorSet{}
	}
	id, err := q.InsertSession(ctx, store.InsertSessionParams{
		TokenSha256: hashToken, UserID: row.user.ID, State: row.state, AuthenticatedFactors: row.factors,
		CreatedAt: row.createdAt, LastSeenAt: now, IdleExpiresAt: idle, AbsoluteExpiresAt: absolute,
		Ip: addrText(row.client.IP), UserAgent: truncate(row.client.UserAgent, 512), AuthVersion: row.authVersion,
		PublicID: &row.publicID, AuthMethod: row.method, Remember: row.remember, PolicyVersion: row.policyVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("auth: insert session: %w", err)
	}
	if row.state == StateAuthenticated {
		if err := q.SetLastSignIn(ctx, store.SetLastSignInParams{Now: now, ID: row.user.ID}); err != nil {
			return nil, fmt.Errorf("auth: last sign-in: %w", err)
		}
	}
	return &LoginResult{Token: token, Session: Session{
		ID: id, AuthVersion: row.authVersion, PublicID: row.publicID, User: row.user, State: row.state,
		Factors: row.factors, Method: row.method, Remember: row.remember, PolicyVersion: row.policyVersion,
		CreatedAt: row.createdAt, IdleExpiresAt: idle, ExpiresAt: absolute, HasPassword: row.hasPassword,
	}}, nil
}

// CompleteFactor is EstablishSession's transition path (D1, D38, D62) for
// the factor services (TASK-0150, TASK-0082): the pending session sess
// satisfied factor (Satisfied*) in the caller's transaction. The session is
// replaced by a new one (new ID and cookie) whose state is computed again:
// a satisfied second factor yields authenticated with the normal (or
// remember) lifetimes. A session that is gone, expired, not pending or of
// another auth_version is ErrUnauthorized.
func (s *Service) CompleteFactor(ctx context.Context, tx pgx.Tx, sess Session, factor string) (*LoginResult, error) {
	q := store.New(tx)
	locked, err := q.LockUserForSignIn(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: lock user: %w", err)
	}
	row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: session: %w", err)
	}
	if row.State == StateAuthenticated || row.AuthVersion != locked.AuthVersion {
		return nil, ErrUnauthorized
	}
	if locked.Suspended {
		return nil, ErrAccountSuspended
	}
	u, err := q.GetUserState(ctx, sess.User.ID)
	if err != nil {
		return nil, fmt.Errorf("auth: user: %w", err)
	}
	user := User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin}
	satisfied := FactorSet(row.AuthenticatedFactors).with(factor)
	state, err := s.stateFor(ctx, tx, user, satisfied)
	if err != nil {
		return nil, err
	}
	policy, err := q.CurrentPolicy(ctx)
	if err != nil {
		return nil, fmt.Errorf("auth: policy: %w", err)
	}
	return s.establish(ctx, tx, sessionRow{
		user: user, hasPassword: u.HasPassword, state: state, factors: satisfied, method: row.AuthMethod,
		remember: row.Remember, policyVersion: policy, authVersion: locked.AuthVersion, createdAt: row.CreatedAt,
		client: clientOf(row.Ip, row.UserAgent), publicID: publicIDOr(row.PublicID),
	}, row.ID)
}

// rotateSession is the second sanctioned session writer (D62): in the
// caller's transaction, which holds the user row lock, it replaces the
// session sessionID of userID by a new row with a new ID and cookie and the
// same state, satisfied factors, method, remember flag, policy stamp,
// public ID, creation time and absolute expiry; the idle expiry restarts.
// The new row carries newAuthVersion. With keepSudo the session's valid
// sudo ticket moves to the new row with its original expiry; otherwise it
// is gone with the old row. A session that is gone or expired is
// ErrUnauthorized.
func (s *Service) rotateSession(ctx context.Context, tx pgx.Tx, userID string, sessionID, newAuthVersion int64, keepSudo bool) (*LoginResult, error) {
	q := store.New(tx)
	now := s.clock.Now()
	row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sessionID, UserID: userID, Now: now})
	if db.IsNoRows(err) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, fmt.Errorf("auth: session: %w", err)
	}
	var sudoUntil time.Time
	if keepSudo {
		exp, err := q.SessionSudo(ctx, &row.ID)
		switch {
		case err == nil && exp.After(now):
			sudoUntil = exp
		case err != nil && !db.IsNoRows(err):
			return nil, fmt.Errorf("auth: sudo ticket: %w", err)
		}
	}
	u, err := q.GetUserState(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: user: %w", err)
	}
	if _, err := q.DeleteSessionByID(ctx, row.ID); err != nil {
		return nil, err
	}
	idle := now.Add(SessionIdle)
	if row.Remember {
		idle = now.Add(RememberIdle)
	}
	idle = minTime(idle, row.AbsoluteExpiresAt)
	publicID := publicIDOr(row.PublicID)
	token, hashToken := newSessionToken()
	id, err := q.InsertSession(ctx, store.InsertSessionParams{
		TokenSha256: hashToken, UserID: userID, State: row.State, AuthenticatedFactors: row.AuthenticatedFactors,
		CreatedAt: row.CreatedAt, LastSeenAt: now, IdleExpiresAt: idle, AbsoluteExpiresAt: row.AbsoluteExpiresAt,
		Ip: row.Ip, UserAgent: row.UserAgent, AuthVersion: newAuthVersion,
		PublicID: &publicID, AuthMethod: row.AuthMethod, Remember: row.Remember, PolicyVersion: row.PolicyVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("auth: insert session: %w", err)
	}
	if !sudoUntil.IsZero() {
		if err := s.insertSudoTicket(ctx, tx, userID, id, newAuthVersion, sudoUntil); err != nil {
			return nil, err
		}
	}
	return &LoginResult{Token: token, Session: Session{
		ID: id, AuthVersion: newAuthVersion, PublicID: publicID,
		User:  User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin},
		State: row.State, Factors: row.AuthenticatedFactors, Method: row.AuthMethod, Remember: row.Remember,
		PolicyVersion: row.PolicyVersion, CreatedAt: row.CreatedAt, IdleExpiresAt: idle, ExpiresAt: row.AbsoluteExpiresAt,
		SudoUntil: sudoUntil, HasPassword: u.HasPassword,
	}}, nil
}

// Authenticate validates a session token of any state and extends its idle
// expiry (D7); the access matrix decides what the state reaches (D38). The
// result carries the session's ID, public ID, state and auth_version (D45).
// A session whose policy stamp differs from auth.policy is re-evaluated
// (D40): a compliant one is re-stamped; an authenticated session of a user
// who no longer complies — checked live on every authentication, also with
// a current stamp — drops to mfa_setup_required on a rotated ID
// (sudo cleared, the pending lifetime starts). Then the second result is
// the replacement cookie token, which the caller must set; otherwise it is
// zero.
func (s *Service) Authenticate(ctx context.Context, token secret.Secret) (Session, secret.Secret, error) {
	h, ok := hashPresented(token)
	if !ok {
		return Session{}, secret.Secret{}, ErrUnauthorized
	}
	now := s.clock.Now()
	row, err := store.New(s.pool).TouchSession(ctx, store.TouchSessionParams{
		Now: now, IdleUntil: now.Add(SessionIdle), RememberIdleUntil: now.Add(RememberIdle),
		FreshPublicID: ids.New(ids.Session), TokenSha256: h,
	})
	if db.IsNoRows(err) {
		return Session{}, secret.Secret{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, secret.Secret{}, fmt.Errorf("auth: session: %w", err)
	}
	// SPEC-0009 D51 (TASK-0155): the suspension deleted every session and
	// bumped auth_version; a session of a suspended user is refused anyway.
	if row.Suspended {
		return Session{}, secret.Secret{}, ErrAccountSuspended
	}
	sess := Session{
		ID: row.ID, AuthVersion: row.AuthVersion, PublicID: row.PublicID,
		User:  User{ID: row.UserID, Username: row.Username, Email: row.Email, RootAdmin: row.RootAdmin},
		State: row.State, Factors: row.AuthenticatedFactors, Method: row.AuthMethod, Remember: row.Remember,
		PolicyVersion: row.PolicyVersion, CreatedAt: row.CreatedAt, IdleExpiresAt: row.IdleExpiresAt,
		ExpiresAt: row.AbsoluteExpiresAt, HasPassword: row.HasPassword,
	}
	if row.SudoUntil.After(now) && sess.State == StateAuthenticated {
		sess.SudoUntil = row.SudoUntil
	}
	if row.PolicyVersion != row.CurrentPolicy {
		return s.reevaluate(ctx, sess, false)
	}
	if sess.State != StateAuthenticated {
		return sess, secret.Secret{}, nil
	}
	// D40 at every use, also without a policy bump: a covered user who has
	// no factor (the setting changed before BumpPolicy is wired, or the last
	// factor was removed) drops on this request.
	compliant, err := s.Compliant(ctx, nil, sess.User)
	if err != nil {
		return Session{}, secret.Secret{}, err
	}
	if compliant {
		return sess, secret.Secret{}, nil
	}
	return s.reevaluate(ctx, sess, true)
}

// reevaluate is D40's compliance check of a session with a stale policy
// stamp, or (force) of an authenticated session found non-compliant with a
// current stamp.
func (s *Service) reevaluate(ctx context.Context, sess Session, force bool) (Session, secret.Secret, error) {
	var rotated *LoginResult
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		if locked.Suspended {
			return ErrUnauthorized
		}
		row, err := q.LockSessionForUpdate(ctx, store.LockSessionForUpdateParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && row.AuthVersion != locked.AuthVersion) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		current, err := q.CurrentPolicy(ctx)
		if err != nil {
			return err
		}
		if row.PolicyVersion == current && !force {
			sess.PolicyVersion = current
			return nil
		}
		sess.User.RootAdmin = locked.RootAdmin
		compliant, err := s.Compliant(ctx, tx, sess.User)
		if err != nil {
			return err
		}
		if compliant || row.State != StateAuthenticated {
			if row.PolicyVersion == current {
				return nil
			}
			sess.PolicyVersion = current
			_, err := q.RestampSession(ctx, store.RestampSessionParams{PolicyVersion: current, ID: row.ID})
			return err
		}
		rotated, err = s.establish(ctx, tx, sessionRow{
			user: sess.User, hasPassword: sess.HasPassword, state: StateMfaSetupRequired, factors: row.AuthenticatedFactors,
			method: row.AuthMethod, remember: row.Remember, policyVersion: current, authVersion: locked.AuthVersion,
			createdAt: row.CreatedAt, absolute: row.AbsoluteExpiresAt, client: clientOf(row.Ip, row.UserAgent),
			publicID: publicIDOr(row.PublicID),
		}, row.ID)
		return err
	})
	switch {
	case errors.Is(err, ErrUnauthorized):
		return Session{}, secret.Secret{}, ErrUnauthorized
	case err != nil:
		return Session{}, secret.Secret{}, fmt.Errorf("auth: policy compliance: %w", err)
	case rotated != nil:
		s.logger.InfoContext(ctx, "session dropped to mfa_setup_required after an MFA policy change", "user_id", sess.User.ID)
		return rotated.Session, rotated.Token, nil
	}
	return sess, secret.Secret{}, nil
}

// addrText is the stored form of a session IP: "" for no address (a
// session whose IP the retention cleared keeps it cleared through a
// rotation or state transition, TASK-0148 FT-P2), never "invalid IP".
func addrText(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	return ip.String()
}

func clientOf(ip, ua string) Client {
	c := Client{UserAgent: ua}
	c.IP, _ = parseAddr(ip)
	return c
}

func publicIDOr(id string) string {
	if ids.Valid(ids.Session, id) {
		return id
	}
	return ids.New(ids.Session)
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

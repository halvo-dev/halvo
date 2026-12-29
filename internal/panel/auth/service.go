// Package auth owns users, password login, server-side sessions and the
// login lockout (P-AUTH-01, SPEC-0001 § Behavior 1–2, § Session, S-09,
// S-13). It is a security-critical path (S-16).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Session and lockout limits (SPEC-0001 § Limits).
const (
	SessionIdle     = 24 * time.Hour
	SessionAbsolute = 14 * 24 * time.Hour

	LockoutWindow       = 15 * time.Minute
	IdentifierThreshold = 5
	IPThreshold         = 50
	LockoutBaseDelay    = time.Second
	LockoutMaxDelay     = 15 * time.Minute

	sessionTokenBytes = 32
	// SessionTokenLen is the base64url length of a session token.
	SessionTokenLen = 43
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,31}$`)

	// ErrInvalidCredentials is the one answer for a wrong password and an
	// unknown identifier.
	ErrInvalidCredentials = problem.New(apierrors.InvalidCredentials, "The identifier or password is wrong.")
	// ErrGrantUnavailable refuses an SFTP grant whose credential was
	// correct but whose target cannot be used right now (SPEC-0014 D70,
	// D73: the server's node is in maintenance mode). The daemon gets the
	// same invalid_credentials after the same response floor, but the
	// attempt counts toward neither S-09 lockout counter and does not reset
	// them, so maintenance never locks a user out of the panel.
	ErrGrantUnavailable = errors.New("auth: grant target unavailable")
	// ErrUnauthorized is the answer for a missing, unknown or expired session.
	ErrUnauthorized = problem.New(apierrors.Unauthorized, "Authentication required.")
)

// User is a panel user.
type User struct {
	ID        string
	Username  string
	Email     string
	RootAdmin bool
}

// Session is a session row as the request authenticated it (SPEC-0001
// § Session, SPEC-0009 D1, D38).
type Session struct {
	// ID is the session row's ID and AuthVersion the auth_version stored
	// on that row (SPEC-0003 D43, D45). Data-path tokens issued for this
	// session carry AuthVersion as av. A zero ID marks a Session that did
	// not come from Authenticate (a login result).
	ID          int64
	AuthVersion int64
	// PublicID is the ses_… ID of the sessions overview (SPEC-0009 D85);
	// it stays with the session across rotations.
	PublicID string
	User     User
	// State decides access (D1): StateAuthenticated, StateMfaPending or
	// StateMfaSetupRequired.
	State string
	// Factors are the satisfied factors (authenticated_factors), Method
	// the first factor that created the session (auth:login method).
	Factors FactorSet
	Method  string
	// Remember selects the D55 lifetimes; PolicyVersion is the auth.policy
	// version the compliance was computed for (D40).
	Remember      bool
	PolicyVersion int64
	CreatedAt     time.Time
	IdleExpiresAt time.Time
	ExpiresAt     time.Time
	// SudoUntil is the end of the session's sudo ticket; zero without one
	// (D9).
	SudoUntil time.Time
	// HasPassword reports whether the user has a password (D88).
	HasPassword bool
}

// Pending reports whether the session is mfa_pending or
// mfa_setup_required (D38).
func (s Session) Pending() bool { return s.State != StateAuthenticated }

// Sudo reports whether the session is authenticated with a sudo ticket
// valid at now (D9).
func (s Session) Sudo(now time.Time) bool {
	return s.State == StateAuthenticated && s.SudoUntil.After(now)
}

type sessionKey struct{}

// WithSession returns ctx carrying the session that authenticated the
// request (RequireSession, D43 first part).
func WithSession(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

// SessionFrom returns the authenticated session of ctx. ok is false when
// the request did not pass RequireSession or the session lacks an ID or a
// valid auth_version, so a credential issuer fails closed.
func SessionFrom(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	if !ok || s.ID == 0 || s.AuthVersion < 1 {
		return Session{}, false
	}
	return s, true
}

// LoginResult is a successful login: the new session and its token. The
// token goes into the cookie and nowhere else.
type LoginResult struct {
	Session Session
	Token   secret.Secret
}

// Service is the auth module's public interface.
type Service struct {
	pool             *pgxpool.Pool
	clock            clock.Clock
	hasher           Hasher
	logger           *slog.Logger
	dummyHash        string
	passwordAttempts *passwordAttemptAdmission
	revoker          UserRevoker
	// factors answers which second factors a user has (SPEC-0003 D33,
	// SPEC-0009 D7); nil is the M3 default (none). policy is the MFA
	// enforcement and password-login policy (SPEC-0009 D8, D12); nil is
	// the product default (none, enabled). factorReset removes a user's
	// factors for the recovery CLI (D45); nil removes nothing.
	factors     atomic.Pointer[FactorSource]
	policy      atomic.Pointer[PolicySource]
	factorReset atomic.Pointer[FactorReset]
	// keys are the master key of the TOTP envelopes and the email-code
	// HMAC key (SPEC-0009 D2, D54; SetMasterKey, mfa.go); nil leaves the
	// factor services unavailable.
	keys atomic.Pointer[mfaKeys]
	// rp is the passkey relying party of the public URL (SetPublicURL,
	// passkeys.go); nil leaves passkeys unavailable. passkeyIP bounds the
	// usernameless challenges per client IP (S-09).
	rp        atomic.Pointer[relyingParty]
	passkeyIP *ratelimit.Limiter
	// publicURL is the public URL (SetPublicURL): the base of the IdP
	// redirect URI and the SPA pages (D13). idpProtection is the
	// protection snapshot of the IdP policy clients (SetIdPProtection,
	// D78); idpResolver replaces the system resolver of the private-network
	// exceptions and endpoints the fixed adapter endpoints (tests only,
	// export_test.go). oauthIP bounds the OAuth starts per client IP
	// (S-09).
	publicURL         atomic.Pointer[url.URL]
	publicURLSource   atomic.Pointer[publicURLSource]
	publicURLTxSource atomic.Pointer[publicURLTxSource]
	idpProtection     atomic.Pointer[IdPProtection]
	idpResolver       idpResolver
	endpoints         adapterEndpoints
	oauthIP           *ratelimit.Limiter
	// suffixSource replaces the random username suffix of passwordless
	// accounts (collision tests only, export_test.go).
	suffixSource func() string
	// Hooks are the pause points of the race tests (SPEC-0003 AC-36).
	Hooks hook.Hooks
	// recorder and mailer are the SPEC-0008 D57 hooks (activity.go).
	recorder activity.Recorder
	mailer   AuthMailer
	// limits are the per-email, per-IP and per-user limits of the token
	// flows (tokens.go, S-09); wait is the response-floor wait.
	limits flowLimits
	// recoveryIP is the redeem limit of POST /api/client/auth/recover
	// (SPEC-0009 D80, as SPEC-0008 D61).
	recoveryIP *ratelimit.Limiter
	wait       func(ctx context.Context, d time.Duration) error
	// observeFlow receives the work of each unauthenticated mail request
	// (mailflow.go, the T-B06 test seam).
	observeFlow func(FlowWork)
	// keyFields are the API-key limits and seams (apikeys.go, TASK-0084).
	keyFields
	// accountDefaults are the instance preference defaults
	// (SetAccountDefaults, account.go); removal is the server side of an
	// account deletion and emailConfirmIP the confirmation limit
	// (TASK-0085, deletion.go, emailchange.go).
	accountDefaults atomic.Pointer[AccountDefaultsSource]
	removal         AccountRemoval
	emailConfirmIP  *ratelimit.Limiter
	// admin are the role grants and the server-scope access of the
	// dominance rule (SetAdminRoles, SetServerAccess; TASK-0155,
	// dominance.go).
	admin adminSeams
	// captcha is the captcha configuration, the Turnstile client and the
	// issuance limits (captcha.go, TASK-0152).
	captcha captchaFields
	// exportUser bounds the account exports per user (export.go,
	// TASK-0148 FT-P1).
	exportUser *ratelimit.Limiter
}

// NewService returns the auth service. The dummy hash for unknown
// identifiers is computed with the same hasher, so both login paths cost one
// verification of the same parameters (T-B06).
func NewService(pool *pgxpool.Pool, clk clock.Clock, hasher Hasher, logger *slog.Logger) (*Service, error) {
	if hasher == nil {
		hasher = Argon2id{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	var b [24]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	dummy, err := passwordWork.startupHash(context.Background(), hasher, secret.New(base64.RawURLEncoding.EncodeToString(b[:])))
	if err != nil {
		return nil, fmt.Errorf("auth: dummy hash: %w", err)
	}
	limits, err := newFlowLimits(pool, clk)
	if err != nil {
		return nil, err
	}
	recoveryIP, err := ratelimit.New(pool, clk, "auth.recovery_redeem.ip", RedeemPerIP, flowWindow)
	if err != nil {
		return nil, err
	}
	passkeyIP, err := ratelimit.New(pool, clk, "auth.passkey_login.ip", PasskeyLoginBeginsPerIP, PasskeyLoginBeginWindow)
	if err != nil {
		return nil, err
	}
	oauthIP, err := ratelimit.New(pool, clk, "auth.oauth_start.ip", OAuthStartsPerIP, OAuthStartWindow)
	if err != nil {
		return nil, err
	}
	emailConfirmIP, err := ratelimit.New(pool, clk, "auth.email_change_confirm.ip", RedeemPerIP, flowWindow)
	if err != nil {
		return nil, err
	}
	captchaIP, err := ratelimit.New(pool, clk, "auth.captcha_issue.ip", CaptchaIssuesPerIP, CaptchaIssueIPWindow)
	if err != nil {
		return nil, err
	}
	captchaBrowser, err := ratelimit.New(pool, clk, "auth.captcha_issue.browser", CaptchaIssuesPerBrowser, CaptchaIssueBrowserWindow)
	if err != nil {
		return nil, err
	}
	exportUser, err := ratelimit.New(pool, clk, "auth.account_export.user", ExportsPerUser, ExportWindow)
	if err != nil {
		return nil, err
	}
	s := &Service{
		pool: pool, clock: clk, hasher: hasher, logger: logger, dummyHash: dummy, limits: limits, recoveryIP: recoveryIP,
		passwordAttempts: newPasswordAttempts(),
		passkeyIP:        passkeyIP, oauthIP: oauthIP, endpoints: fixedEndpoints, emailConfirmIP: emailConfirmIP, exportUser: exportUser,
	}
	s.captcha.captchaIP, s.captcha.captchaBrowser = captchaIP, captchaBrowser
	if err := newKeyFields(pool, s); err != nil {
		return nil, err
	}
	return s, nil
}

// NormalizeIdentifier trims and lowercases a username or email.
func NormalizeIdentifier(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// ValidateUsername checks the username pattern.
func ValidateUsername(u string) error {
	if !usernamePattern.MatchString(u) {
		return errors.New("auth: the username must match ^[a-z0-9][a-z0-9_.-]{2,31}$")
	}
	return nil
}

// ValidateEmail checks the email limits (≤ 254 bytes, one @, no spaces or
// control characters). The caller lowercases it first.
func ValidateEmail(e string) error {
	local, domain, ok := strings.Cut(e, "@")
	if !ok || len(e) > 254 || local == "" || domain == "" || strings.Contains(domain, "@") ||
		strings.IndexFunc(e, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("auth: invalid email address")
	}
	return nil
}

// CreateUser validates and stores a new user with an Argon2id hash
// (`halvo user create`, P-BASE-10) and records admin:user.create with
// source cli in the same transaction (SPEC-0008 AC-09).
func (s *Service) CreateUser(ctx context.Context, username, email string, password secret.Secret, rootAdmin bool) (User, error) {
	username = NormalizeIdentifier(username)
	email = NormalizeIdentifier(email)
	if err := ValidateUsername(username); err != nil {
		return User{}, err
	}
	if err := ValidateEmail(email); err != nil {
		return User{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return User{}, err
	}
	u := User{ID: ids.New(ids.User), Username: username, Email: email, RootAdmin: rootAdmin}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := store.New(tx).CreateUser(ctx, store.CreateUserParams{
			ID: u.ID, Username: username, Email: email, PasswordHash: &hash, RootAdmin: rootAdmin, CreatedAt: s.clock.Now(),
		}); err != nil {
			return err
		}
		return s.recordUserCreate(ctx, tx, u.ID, SourceCLI, activity.Actor{Kind: activity.SystemActor}, false)
	})
	if db.IsUniqueViolation(err) {
		return User{}, errors.New("auth: the username or email is already taken")
	}
	if err != nil {
		return User{}, fmt.Errorf("auth: create user: %w", err)
	}
	return u, nil
}

// LoginInput is one login attempt.
type LoginInput struct {
	Identifier string
	Password   secret.Secret
	ClientIP   netip.Addr
	UserAgent  string
	// Presented is a session token the client sent along, if any. It is
	// never reused; a valid one is deleted (no session fixation).
	Presented secret.Secret
	// Remember selects the remember-me lifetimes (SPEC-0009 D10, D55).
	Remember bool
	// Captcha is the request's captcha (zero: none sent), verified first
	// while auth.captcha is on (SPEC-0009 D15, D48; captcha.go).
	Captcha CaptchaSolution
}

// Login verifies the captcha first (before the lockout counters and the
// Argon2 verification, SPEC-0009 D48), then checks the lockout counters,
// then the password, and creates a new session on success (SPEC-0001
// § Behavior 2).
func (s *Service) Login(ctx context.Context, in LoginInput) (*LoginResult, error) {
	if err := s.VerifyCaptcha(ctx, PurposeLogin, in.Captcha, in.ClientIP); err != nil {
		return nil, err
	}
	ident := NormalizeIdentifier(in.Identifier)
	identKey := counterKey("identifier", ident)
	ipKey := counterKey("ip", ipSubject(in.ClientIP))
	q := store.New(s.pool)

	user, err := q.GetUserByIdentifier(ctx, ident)
	found := err == nil
	if err != nil && !db.IsNoRows(err) {
		return nil, fmt.Errorf("auth: look up user: %w", err)
	}
	exists := found
	// A passwordless account (setup_pending, SPEC-0005 D17) takes the path
	// of an unknown user: the same dummy verification, the same failure
	// counting and ErrInvalidCredentials (T-B06).
	hash := s.dummyHash
	if found && user.PasswordHash != nil {
		hash = *user.PasswordHash
	} else {
		found = false
	}
	ok, err := s.verifyPasswordAttempt(ctx, in.Password, hash, found, identKey, ipKey, user.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		// auth:login.failed: actor unknown, the account as subject only if
		// it exists (also a passwordless one); D5 keeps it out of the
		// subject's own activity.
		subject := ""
		if exists {
			subject = user.ID
		}
		if err := s.recordLoginFailed(ctx, subject, Client{IP: in.ClientIP, UserAgent: in.UserAgent}); err != nil {
			return nil, err
		}
		return nil, ErrInvalidCredentials
	}

	s.Hooks.Run(ctx, hook.LoginVerified)
	var res *LoginResult
	u := User{ID: user.ID, Username: user.Username, Email: user.Email, RootAdmin: user.RootAdmin}
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tq := store.New(tx)
		// SPEC-0009 D12: with password login switched off only root admins
		// with a second factor (break-glass) log in with a password; for
		// everyone else the right password answers as a wrong one. The
		// check runs under the user row lock EstablishSession takes again.
		locked, err := tq.LockUserForSignIn(ctx, user.ID)
		if db.IsNoRows(err) || (err == nil && locked.AuthVersion != user.AuthVersion) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return err
		}
		// SPEC-0009 D51, SPEC-0010 D9 (TASK-0155): a suspended account is
		// refused after the same password verification as a wrong
		// password, without counting a failure; the handler's response
		// floor (D34) makes both answers take the same time.
		if locked.Suspended {
			return errSuspended
		}
		pol, err := s.Policy(ctx, tx)
		if err != nil {
			return err
		}
		if !pol.PasswordLogin {
			has, err := s.HasSecondFactor(ctx, tx, user.ID)
			if err != nil {
				return err
			}
			if !locked.RootAdmin || !has {
				return errPasswordLoginDisabled
			}
		}
		if err := tq.ResetLoginCounter(ctx, identKey); err != nil {
			return err
		}
		// The session carries the auth_version read under the user row lock;
		// a password change that committed after the snapshot (taken before
		// the password check) fails the login as if the password were wrong
		// (SPEC-0003 D28, D43). That race is not counted as a failure.
		res, err = s.EstablishSession(ctx, tx, EstablishInput{
			User: u, Method: MethodPassword, Satisfied: FactorSet{SatisfiedPassword}, Remember: in.Remember,
			Client: Client{IP: in.ClientIP, UserAgent: in.UserAgent}, AuthVersion: user.AuthVersion, Replace: in.Presented,
		})
		if errors.Is(err, errVersionRace) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return err
		}
		props, err := activity.AuthLoginProperties{Method: MethodPassword}.Build()
		if err != nil {
			return err
		}
		ev := userEvent(activity.AuthLogin, user.ID, Client{IP: in.ClientIP, UserAgent: in.UserAgent}, props)
		ev.Actor.IsAdmin = locked.RootAdmin
		return s.record(ctx, tx, ev)
	})
	if errors.Is(err, errPasswordLoginDisabled) {
		if rerr := s.recordLoginFailed(ctx, user.ID, Client{IP: in.ClientIP, UserAgent: in.UserAgent}); rerr != nil {
			return nil, rerr
		}
		return nil, ErrInvalidCredentials
	}
	if errors.Is(err, errSuspended) || errors.Is(err, ErrAccountSuspended) {
		if rerr := s.recordLoginFailed(ctx, user.ID, Client{IP: in.ClientIP, UserAgent: in.UserAgent}); rerr != nil {
			return nil, rerr
		}
		return nil, ErrAccountSuspended
	}
	if errors.Is(err, ErrInvalidCredentials) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("auth: create session: %w", err)
	}
	return res, nil
}

// recordFailure counts a failure and, from the threshold on, locks the
// counter for a delay that doubles from 1 s up to 15 min.
func (s *Service) recordFailure(ctx context.Context, q *store.Queries, key []byte, kind string, threshold int32, now time.Time) error {
	n, err := q.RecordLoginFailure(ctx, store.RecordLoginFailureParams{
		Key: key, Kind: kind, Now: now, WindowStart: now.Add(-LockoutWindow),
	})
	if err != nil {
		return fmt.Errorf("auth: record failure: %w", err)
	}
	if n < threshold {
		return nil
	}
	if err := q.LockCounter(ctx, store.LockCounterParams{Key: key, LockedUntil: now.Add(LockoutDelay(int(n - threshold)))}); err != nil {
		return fmt.Errorf("auth: lock counter: %w", err)
	}
	return nil
}

// LockoutDelay is the delay after the threshold was exceeded by extra
// failures: 1 s, 2 s, 4 s, … up to 15 min.
func LockoutDelay(extra int) time.Duration {
	if extra < 0 {
		extra = 0
	}
	if extra >= 10 {
		return LockoutMaxDelay
	}
	return min(LockoutBaseDelay<<extra, LockoutMaxDelay)
}

// Logout deletes the session row of token and records auth:logout in the
// same transaction.
func (s *Service) Logout(ctx context.Context, token secret.Secret, c Client) error {
	h, ok := hashPresented(token)
	if !ok {
		return ErrUnauthorized
	}
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		userID, err := store.New(tx).DeleteSessionOfUser(ctx, h)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		return s.record(ctx, tx, userEvent(activity.AuthLogout, userID, c, noProps()))
	})
	if errors.Is(err, ErrUnauthorized) {
		return ErrUnauthorized
	}
	if err != nil {
		return fmt.Errorf("auth: logout: %w", err)
	}
	return nil
}

// UserExists reports whether a user exists, inside the caller's transaction.
func (s *Service) UserExists(ctx context.Context, dbtx db.DBTX, userID string) (bool, error) {
	return store.New(dbtx).UserExists(ctx, userID)
}

// Prune deletes expired sessions, stale lockout counters and expired
// one-time tokens.
func (s *Service) Prune(ctx context.Context) error {
	now := s.clock.Now()
	q := store.New(s.pool)
	if _, err := q.PruneSessions(ctx, now); err != nil {
		return err
	}
	if _, err := q.PruneOneTimeTokens(ctx, now); err != nil {
		return err
	}
	if _, err := q.PruneTickets(ctx, now); err != nil {
		return err
	}
	if _, err := q.PruneWebauthnChallenges(ctx, now); err != nil {
		return err
	}
	if _, err := q.PruneSteamNonces(ctx, now); err != nil {
		return err
	}
	if _, err := q.PrunePowRedeemed(ctx, now); err != nil {
		return err
	}
	if _, err := q.PruneAccountChanges(ctx, now.Add(-UsernameChangeWindow)); err != nil {
		return err
	}
	if err := q.PruneMfaState(ctx, store.PruneMfaStateParams{
		Now: now, SendsBefore: now.Add(-EmailCodeWindow), CountersBefore: now.Add(-MfaAccountReset),
	}); err != nil {
		return err
	}
	_, err := q.PruneLoginCounters(ctx, now.Add(-LockoutWindow))
	return err
}

func newSessionToken() (secret.Secret, []byte) {
	var b [sessionTokenBytes]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	t := secret.New(base64.RawURLEncoding.EncodeToString(b[:]))
	h := sha256.Sum256(t.RevealBytes())
	return t, h[:]
}

// hashPresented returns the SHA-256 of a well-formed session token.
func hashPresented(t secret.Secret) ([]byte, bool) {
	if t.Len() != SessionTokenLen {
		return nil, false
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(t.Reveal()); err != nil {
		return nil, false
	}
	h := sha256.Sum256(t.RevealBytes())
	return h[:], true
}

func counterKey(kind, value string) []byte {
	h := sha256.Sum256([]byte(kind + "\x00" + value))
	return h[:]
}

// ipSubject is the lockout subject of a client address: the address for
// IPv4, the /64 prefix for IPv6 (S-09).
func ipSubject(a netip.Addr) string {
	a = a.Unmap()
	if !a.IsValid() {
		return "invalid"
	}
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

// truncate returns valid UTF-8 of at most n bytes.
func truncate(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// External login, linking and IdP sudo (SPEC-0009 D13, D14, D34, D39,
// D43, D44, D63, D64, D69; TASK-0083; T-A01, T-B06, T-B12, S-09).
//
// A flow starts with a ticket of purpose oauth_login, oauth_link or
// oauth_sudo (auth.tickets, 5 min, single use) and its state row
// (auth.oauth_states): the ticket's token is the state parameter, the row
// binds the provider and its revision, the browser (the __Host-halvo_oauth
// cookie) and the OIDC nonce; a link ticket is also bound to the session,
// the user, the auth_version and the session's sudo ticket, a sudo ticket
// to the session, the user and the auth_version. The PKCE verifier (S256;
// all kinds but Steam, D69, D99) is derived from the browser cookie and the
// ticket ID, so the database never holds it.
//
// The shared callback consumes the ticket in its own statement before
// anything else (a replayed or refused callback never finds it again and
// never reaches the token endpoint), compares every binding, runs the
// adapter checks of D44 and then acts by purpose (D63):
//
//   - oauth_login: a linked identity logs its user in through
//     EstablishSession (first factor only, the IdP's amr is not trusted,
//     D39); otherwise link_by_email links only to a locally verified,
//     non-privileged account with the IdP-verified email (D14, D43), and
//     create_users creates a passwordless user with that email; anything
//     else fails.
//   - oauth_link: the starting session must still exist, be authenticated
//     and hold the same, still valid sudo ticket; the identity is linked
//     and the session is neither replaced nor rotated.
//   - oauth_sudo: only the user's own linked identity of this provider;
//     OIDC also needs auth_time at or after the start (prompt=login,
//     max_age=0); the session enters sudo (GrantSudo).
//
// Every failure answers the same neutral redirect after the response
// floor (D14, D34) and records nothing.

// OAuth limits (SPEC-0009 § Limits).
const (
	OAuthStateTTL = 5 * time.Minute
	// OAuthStartsPerIP bounds the OAuth starts a client IP (/64) may begin
	// per OAuthStartWindow (S-09: rows of unauthenticated callers are
	// bounded, never a global key).
	OAuthStartsPerIP = 30
	OAuthStartWindow = time.Minute
	// OAuthSkew is the clock skew allowed on exp, iat and nbf (D44).
	OAuthSkew = 60 * time.Second
)

// Pause points of the race tests (TASK-0083 review R1–R3).
const (
	// HookOAuthVerified: a callback passed every provider check (all
	// network calls done), before its commit transaction.
	HookOAuthVerified = "auth.oauth.verified"
	// HookOAuthLocked: inside the commit transaction of a login, link or
	// IdP sudo, after the provider row is locked FOR SHARE and its revision
	// compared, before commit.
	HookOAuthLocked = "auth.oauth.locked"
	// HookLoginMethodsChecked: inside a transition that removes a login
	// path (unlink, passkey deletion, provider disable or deletion), after
	// the login-method lock and the remaining-method check, before the
	// write.
	HookLoginMethodsChecked = "auth.login_methods.checked"
	// HookProviderUsersLocked: inside a provider update, after its user
	// rows are locked, before the provider row (review R5).
	HookProviderUsersLocked = "auth.provider.users_locked"
	// HookOAuthUserLocked: inside a link callback's transaction, after the
	// user row is locked, before the identity insert (review R5).
	HookOAuthUserLocked = "auth.oauth.user_locked"
)

// Errors of the flows.
var (
	// ErrOAuthFailed is the one failure of a callback (D14, D34) and the
	// refusal of an IdP sudo start without a linked identity (D64).
	ErrOAuthFailed = problem.New(apierrors.OauthFailed, "The sign-in with the external provider failed.")
	// ErrIdentityLimit: the user already has an identity of this provider
	// or IdentityLimit identities.
	ErrIdentityLimit = problem.New(apierrors.Conflict, "This account is already linked to this provider, or has reached the limit of 64 linked accounts.")
	// ErrIdentityNotFound: no identity of the user has this ID.
	ErrIdentityNotFound = problem.New(apierrors.NotFound, "This linked account does not exist.")
	// ErrOAuthUnreachable: a start whose provider cannot be reached
	// (discovery); the handler answers the neutral page.
	ErrOAuthUnreachable = errors.New("auth: identity provider unreachable at start")
	// errFlow is an internal reason of a failed callback; it is logged,
	// never shown.
	errFlow = errors.New("auth: oauth flow refused")
)

func flowErr(reason string) error { return fmt.Errorf("%w: %s", errFlow, reason) }

// The SPA pages a callback ends on (D63).
const (
	pageLogin    = "/login"
	pageMfa      = "/login/mfa"
	pageSetup    = "/login/setup"
	pageHome     = "/"
	pageSecurity = "/account/security"
	failFragment = "#error=oauth_failed"
)

// methodOf is the login method (auth:login, the session's auth_method) of
// a kind.
func methodOf(kind string) string {
	switch kind {
	case KindDiscord:
		return MethodDiscord
	case KindGitHub:
		return MethodGitHub
	case KindSteam:
		return MethodSteam
	case KindFacebook:
		return MethodFacebook
	case KindX:
		return MethodX
	case KindBitbucket:
		return MethodBitbucket
	default:
		return MethodOIDC
	}
}

// externalIdentity is what an adapter verified about the user.
type externalIdentity struct {
	issuer, subject string
	// email is the IdP's address of the user, emailVerified whether the
	// IdP asserts it verified (D14).
	email         string
	emailVerified bool
	// name is the display name (Identity.external_name) and username the
	// suggested local username.
	name, username string
	// authTime is the OIDC auth_time (zero elsewhere).
	authTime time.Time
}

// stateRow is a consumed state row.
type stateRow struct {
	ticketID, purpose, userID string
	sessionID, authVersion    int64
	createdAt, expiresAt      time.Time
	idpID                     string
	idpRevision               int64
	browser                   []byte
	nonce                     string
	sudoTicketID              string
}

// PublicPage is the SPA page path (with fragment) under the public URL.
func (s *Service) PublicPage(path string) string { return s.publicBase() + path }

// derive is a per-flow value derived from the browser cookie and the
// ticket ID (43 base64url characters).
func derive(browser secret.Secret, label, ticketID string) string {
	m := hmac.New(sha256.New, browser.RevealBytes())
	m.Write([]byte("halvo/oauth/" + label + "/v1\x00" + ticketID))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func newNonce() string {
	b := NewBrowserBinding()
	return b.Reveal()
}

// startFlow writes the ticket and state row of a flow in its own
// transaction (bind adds the purpose's checks under the user lock and
// returns the ticket binding and the sudo ticket) and returns the
// provider authorization URL. prep runs before the transaction (OIDC
// discovery; never a network call inside the transaction).
func (s *Service) startFlow(ctx context.Context, p providerRow, purpose string, browser secret.Secret, sudo bool,
	bind func(tx pgx.Tx) (TicketBinding, string, error),
) (string, error) {
	bh, ok := hashBrowser(browser)
	if !ok {
		return "", errors.New("auth: malformed browser binding")
	}
	a, err := s.adapterFor(p)
	if err != nil {
		return "", err
	}
	prep, err := a.prepare(ctx)
	if err != nil {
		return "", err
	}
	if c, ok := prep.(interface{ close() }); ok {
		defer c.close()
	}
	nonce := newNonce()
	var t Ticket
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		b := TicketBinding{Purpose: purpose}
		sudoTicket := ""
		if bind != nil {
			var err error
			if b, sudoTicket, err = bind(tx); err != nil {
				return err
			}
			b.Purpose = purpose
		}
		if t, err = s.IssueTicket(ctx, tx, b, OAuthStateTTL); err != nil {
			return err
		}
		return store.New(tx).InsertOAuthState(ctx, store.InsertOAuthStateParams{
			TicketID: t.ID, IdpID: p.id, IdpRevision: p.revision, BrowserSha256: bh, Nonce: nonce, SudoTicketID: optString(sudoTicket),
		})
	})
	if err != nil {
		return "", err
	}
	return a.authURL(prep, authRequest{
		state: t.Token.Reveal(), verifier: derive(browser, "pkce", t.ID), nonce: nonce, redirect: s.RedirectURI(p.id), sudo: sudo,
	})
}

// StartOAuthLogin begins an external login (GET
// /api/client/auth/oauth/{idp_id}/start): an oauth_login ticket bound to
// the browser only. A missing or disabled provider is ErrProviderNotFound;
// at most OAuthStartsPerIP per client IP and minute. A provider that
// cannot be reached (discovery) is ErrOAuthFailed (the neutral page).
func (s *Service) StartOAuthLogin(ctx context.Context, idpID string, browser secret.Secret, c Client) (string, error) {
	p, err := s.loadProvider(ctx, s.pool, idpID)
	if err != nil {
		return "", err
	}
	allowed, retry, err := s.oauthIP.Allow(ctx, ipSubject(c.IP))
	if err != nil {
		return "", fmt.Errorf("auth: oauth rate limit: %w", err)
	}
	if !allowed {
		return "", problem.RateLimited(retry)
	}
	loc, err := s.startFlow(ctx, p, PurposeOAuthLogin, browser, false, nil)
	return loc, s.startErr(ctx, idpID, err)
}

// StartIdentityLink begins linking (GET
// /api/client/account/identities/{idp_id}/link, sudo, D63): an oauth_link
// ticket bound to the session, the user, the auth_version and the
// session's sudo ticket. An identity of this provider already linked or
// IdentityLimit identities are ErrIdentityLimit.
func (s *Service) StartIdentityLink(ctx context.Context, sess Session, idpID string, browser secret.Secret, c Client) (string, error) {
	p, err := s.loadProvider(ctx, s.pool, idpID)
	if err != nil {
		return "", err
	}
	loc, err := s.startFlow(ctx, p, PurposeOAuthLink, browser, false, func(tx pgx.Tx) (TicketBinding, string, error) {
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return TicketBinding{}, "", err
		}
		q := store.New(tx)
		n, err := q.CountUserIdentities(ctx, u.ID)
		if err != nil {
			return TicketBinding{}, "", err
		}
		if n >= IdentityLimit {
			return TicketBinding{}, "", ErrIdentityLimit
		}
		if _, err := q.UserProviderIdentity(ctx, store.UserProviderIdentityParams{UserID: u.ID, IdpID: p.id}); err == nil {
			return TicketBinding{}, "", ErrIdentityLimit
		} else if !db.IsNoRows(err) {
			return TicketBinding{}, "", err
		}
		st, err := q.SessionSudoTicket(ctx, &sess.ID)
		if err != nil {
			return TicketBinding{}, "", ErrSudoRequired
		}
		// One open link flow per session: a new start replaces the older.
		if _, err := q.DeleteSessionTickets(ctx, store.DeleteSessionTicketsParams{SessionID: &sess.ID, Purpose: PurposeOAuthLink}); err != nil {
			return TicketBinding{}, "", err
		}
		return TicketBinding{UserID: u.ID, SessionID: sess.ID, AuthVersion: u.AuthVersion}, st.ID, nil
	})
	return loc, s.startErr(ctx, idpID, err)
}

// StartSudoOAuth begins sudo by IdP re-authentication (GET
// /api/client/auth/sudo/oauth/{idp_id}/start, D64): the user must have an
// identity of this provider (else ErrOAuthFailed); an oauth_sudo ticket
// bound to the session, the user and the auth_version. OIDC asks for
// prompt=login and max_age=0.
func (s *Service) StartSudoOAuth(ctx context.Context, sess Session, idpID string, browser secret.Secret, c Client) (string, error) {
	if sess.ID == 0 || sess.State != StateAuthenticated {
		return "", ErrMfaRequired
	}
	p, err := s.loadProvider(ctx, s.pool, idpID)
	if err != nil {
		return "", err
	}
	loc, err := s.startFlow(ctx, p, PurposeOAuthSudo, browser, true, func(tx pgx.Tx) (TicketBinding, string, error) {
		q := store.New(tx)
		locked, err := q.LockUserForShare(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return TicketBinding{}, "", ErrUnauthorized
		}
		if err != nil {
			return TicketBinding{}, "", err
		}
		sv, err := q.ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: s.clock.Now()})
		if db.IsNoRows(err) || (err == nil && sv != locked.AuthVersion) {
			return TicketBinding{}, "", ErrUnauthorized
		}
		if err != nil {
			return TicketBinding{}, "", err
		}
		if _, err := q.UserProviderIdentity(ctx, store.UserProviderIdentityParams{UserID: sess.User.ID, IdpID: p.id}); db.IsNoRows(err) {
			return TicketBinding{}, "", ErrOAuthFailed
		} else if err != nil {
			return TicketBinding{}, "", err
		}
		// One open IdP sudo flow per session: a new start replaces the older.
		if _, err := q.DeleteSessionTickets(ctx, store.DeleteSessionTicketsParams{SessionID: &sess.ID, Purpose: PurposeOAuthSudo}); err != nil {
			return TicketBinding{}, "", err
		}
		return TicketBinding{UserID: sess.User.ID, SessionID: sess.ID, AuthVersion: locked.AuthVersion}, "", nil
	})
	return loc, s.startErr(ctx, idpID, err)
}

// startErr passes problems through; a provider that could not be reached
// is logged and becomes ErrOAuthUnreachable (the handler's neutral page).
func (s *Service) startErr(ctx context.Context, idpID string, err error) error {
	if err == nil {
		return nil
	}
	var p *problem.Error
	if errors.As(err, &p) {
		return err
	}
	if errors.Is(err, errFlow) || errors.Is(err, errProviderUnreachable) {
		s.logger.InfoContext(ctx, "oauth start failed", "idp_id", idpID, "reason", err.Error())
		return ErrOAuthUnreachable
	}
	return fmt.Errorf("auth: oauth start: %w", err)
}

// CallbackInput is one callback (GET /api/client/auth/oauth/{idp_id}/callback).
type CallbackInput struct {
	IdpID string
	// Query is the callback's query, validated here (never by the router).
	Query url.Values
	// Browser is the __Host-halvo_oauth cookie.
	Browser secret.Secret
	// Session is the session of the request's cookie, if HasSession.
	Session    Session
	HasSession bool
	// Presented is the request's session cookie (an oauth_login callback
	// replaces that session).
	Presented secret.Secret
	Client    Client
}

// CallbackResult is a callback's outcome: Location is the SPA page (on a
// failure the neutral page of the purpose); Login the new session of an
// oauth_login, Sudo the rotated session of an oauth_sudo.
type CallbackResult struct {
	Purpose  string
	Location string
	Login    *LoginResult
	Sudo     *SudoGrant
}

// OAuthCallback runs the shared callback (D63). The error is nil on
// success; otherwise it is the logged reason and res.Location is the
// neutral page, the same for every reason (D14, D34).
func (s *Service) OAuthCallback(ctx context.Context, in CallbackInput) (CallbackResult, error) {
	start := s.clock.Now()
	res := CallbackResult{Purpose: PurposeOAuthLogin}
	st, p, ext, err := s.verifyCallback(ctx, in)
	if st.purpose != "" {
		res.Purpose = st.purpose
	}
	if err == nil {
		s.Hooks.Run(ctx, HookOAuthVerified)
		switch st.purpose {
		case PurposeOAuthLogin:
			res.Login, err = s.oauthLogin(ctx, st, p, ext, in)
		case PurposeOAuthLink:
			err = s.oauthLink(ctx, st, p, ext, in)
		case PurposeOAuthSudo:
			res.Sudo, err = s.oauthSudo(ctx, st, p, ext, in)
		default:
			err = flowErr("unknown purpose")
		}
	}
	base := s.publicBase()
	if err != nil {
		if !errors.Is(err, errFlow) && !errors.Is(err, errProviderUnreachable) && !errors.Is(err, context.Canceled) {
			s.logger.ErrorContext(ctx, "oauth callback failed", "idp_id", in.IdpID, "error", err.Error())
		}
		s.logger.InfoContext(ctx, "oauth callback refused", "idp_id", in.IdpID, "purpose", res.Purpose, "reason", err.Error())
		page := pageLogin
		if res.Purpose != PurposeOAuthLogin {
			page = pageSecurity
		}
		res.Location = base + page + failFragment
		res.Login, res.Sudo = nil, nil
		if werr := s.WaitFloor(ctx, start); werr != nil {
			return res, werr
		}
		return res, err
	}
	switch {
	case res.Login != nil && res.Login.Session.State == StateMfaPending:
		res.Location = base + pageMfa
	case res.Login != nil && res.Login.Session.State == StateMfaSetupRequired:
		res.Location = base + pageSetup
	case res.Login != nil:
		res.Location = base + pageHome
	default:
		res.Location = base + pageSecurity
	}
	return res, nil
}

// verifyCallback consumes the state and runs the provider's checks.
func (s *Service) verifyCallback(ctx context.Context, in CallbackInput) (stateRow, providerRow, externalIdentity, error) {
	state := in.Query.Get("state")
	if len(in.Query["state"]) != 1 {
		return stateRow{}, providerRow{}, externalIdentity{}, flowErr("state missing or repeated")
	}
	h, ok := hashTicket(secret.New(state))
	if !ok {
		return stateRow{}, providerRow{}, externalIdentity{}, flowErr("malformed state")
	}
	row, err := store.New(s.pool).ConsumeOAuthState(ctx, h)
	if db.IsNoRows(err) {
		return stateRow{}, providerRow{}, externalIdentity{}, flowErr("unknown, used or replayed state")
	}
	if err != nil {
		return stateRow{}, providerRow{}, externalIdentity{}, fmt.Errorf("auth: consume state: %w", err)
	}
	st := stateRow{
		ticketID: row.ID, purpose: row.Purpose, userID: deref(row.UserID), sessionID: derefInt(row.SessionID),
		authVersion: derefInt(row.AuthVersion), createdAt: row.CreatedAt, expiresAt: row.ExpiresAt, idpID: row.IdpID,
		idpRevision: row.IdpRevision, browser: row.BrowserSha256, nonce: row.Nonce, sudoTicketID: deref(row.SudoTicketID),
	}
	if !st.expiresAt.After(s.clock.Now()) {
		return st, providerRow{}, externalIdentity{}, flowErr("expired state")
	}
	if st.idpID != in.IdpID {
		return st, providerRow{}, externalIdentity{}, flowErr("state of another provider")
	}
	bh, ok := hashBrowser(in.Browser)
	if !ok || subtle.ConstantTimeCompare(bh, st.browser) != 1 {
		return st, providerRow{}, externalIdentity{}, flowErr("state of another browser")
	}
	p, err := s.loadProvider(ctx, s.pool, in.IdpID)
	if err != nil {
		return st, providerRow{}, externalIdentity{}, flowErr("provider missing or disabled")
	}
	if p.revision != st.idpRevision {
		return st, providerRow{}, externalIdentity{}, flowErr("provider changed during the flow")
	}
	if in.Query.Has("error") {
		return st, providerRow{}, externalIdentity{}, flowErr("provider answered an error")
	}
	a, err := s.adapterFor(p)
	if err != nil {
		return st, providerRow{}, externalIdentity{}, err
	}
	ext, err := a.exchange(ctx, callbackRequest{
		query: in.Query, state: state, verifier: derive(in.Browser, "pkce", st.ticketID), nonce: st.nonce,
		redirect: s.RedirectURI(p.id), started: st.createdAt, sudo: st.purpose == PurposeOAuthSudo,
	})
	if err != nil {
		return st, providerRow{}, externalIdentity{}, err
	}
	if ext.issuer == "" || ext.subject == "" || len(ext.issuer) > 512 || len(ext.subject) > 255 {
		return st, providerRow{}, externalIdentity{}, flowErr("identity without issuer or subject")
	}
	return st, p, ext, nil
}

// lockProviderRevision locks the state's provider FOR SHARE until commit
// and requires it enabled at exactly the state row's revision (review R3):
// a configuration update or disable that committed during the flow fails
// it, and one that comes later waits for this commit. Lock order (D70):
// after the user, session and ticket rows, before identities written
// later.
func (s *Service) lockProviderRevision(ctx context.Context, tx pgx.Tx, st stateRow) error {
	row, err := store.New(tx).LockIdentityProviderForShare(ctx, st.idpID)
	if db.IsNoRows(err) {
		return flowErr("provider deleted during the flow")
	}
	if err != nil {
		return err
	}
	if !row.Enabled || row.Revision != st.idpRevision {
		return flowErr("provider changed or disabled during the flow")
	}
	s.Hooks.Run(ctx, HookOAuthLocked)
	return nil
}

// privileged reports whether an account may never be auto-linked (D43):
// a root admin or the holder of any admin role (SPEC-0010 D6).
func privileged(rootAdmin, holdsRole bool) bool { return rootAdmin || holdsRole }

// oauthLogin is the oauth_login purpose (D14, D39, D43).
func (s *Service) oauthLogin(ctx context.Context, st stateRow, p providerRow, ext externalIdentity, in CallbackInput) (*LoginResult, error) {
	if st.userID != "" || st.sessionID != 0 {
		return nil, flowErr("login state bound to a session")
	}
	var res *LoginResult
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		userID := ""
		linked, err := q.FindIdentity(ctx, store.FindIdentityParams{IdpID: p.id, Issuer: ext.issuer, Subject: ext.subject})
		switch {
		case err == nil:
			if err := lockIdentity(ctx, q, p.id, ext, linked); err != nil {
				return err
			}
			userID = linked.UserID
		case !db.IsNoRows(err):
			return err
		case p.linkByEmail && ext.emailVerified && ext.email != "":
			// D14, D43: only a locally verified, non-privileged account
			// whose email equals the IdP-verified one.
			target, err := q.FindLinkTarget(ctx, NormalizeIdentifier(ext.email))
			if db.IsNoRows(err) {
				if !p.createUsers {
					return flowErr("no linked account")
				}
				if userID, err = s.createIdentityUser(ctx, tx, ext); err != nil {
					return err
				}
				break
			}
			if err != nil {
				return err
			}
			// FindLinkTarget's snapshot predates its wait for the user
			// row lock (READ COMMITTED): a role assignment that held the
			// lock and committed meanwhile is invisible to its holds_role.
			// This statement runs under the lock with a fresh snapshot.
			holdsRole := target.HoldsRole
			if !holdsRole {
				if holdsRole, err = q.HoldsAdminRole(ctx, target.ID); err != nil {
					return err
				}
			}
			if !target.EmailVerified || privileged(target.RootAdmin, holdsRole) {
				return flowErr("auto-link target not eligible")
			}
			if err := s.linkIdentity(ctx, tx, target.ID, target.RootAdmin, p, ext, in.Client); err != nil {
				return err
			}
			userID = target.ID
		case p.createUsers && ext.emailVerified && ext.email != "":
			if userID, err = s.createIdentityUser(ctx, tx, ext); err != nil {
				return err
			}
		default:
			return flowErr("no linked account")
		}
		u, err := q.GetUserState(ctx, userID)
		if err != nil {
			return err
		}
		if userID != linked.UserID {
			if err := s.linkIdentity(ctx, tx, userID, u.RootAdmin, p, ext, in.Client); err != nil && !errors.Is(err, errAlreadyLinked) {
				return err
			}
		}
		user := User{ID: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin}
		method := methodOf(p.kind)
		if res, err = s.EstablishSession(ctx, tx, EstablishInput{
			User: user, Method: method, Satisfied: FactorSet{SatisfiedIdentity}, Client: in.Client, Replace: in.Presented,
		}); err != nil {
			return err
		}
		if err := s.lockProviderRevision(ctx, tx, st); err != nil {
			return err
		}
		props, err := activity.AuthLoginProperties{Method: method}.Build()
		if err != nil {
			return err
		}
		ev := userEvent(activity.AuthLogin, userID, in.Client, props)
		ev.Actor.IsAdmin = u.RootAdmin
		return s.record(ctx, tx, ev)
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// lockIdentity locks the user row of the identity that a sign-in found and
// reads the identity again. The first read holds no lock: an unlink holds the
// user row, deletes every session and commits, and a sign-in that only waited
// for that row would create a session of the new auth_version with a login
// method that is gone (S-03).
func lockIdentity(ctx context.Context, q *store.Queries, idpID string, ext externalIdentity, found store.FindIdentityRow) error {
	if _, err := q.LockUserForSignIn(ctx, found.UserID); db.IsNoRows(err) {
		return flowErr("account deleted during the flow")
	} else if err != nil {
		return err
	}
	cur, err := q.FindIdentity(ctx, store.FindIdentityParams{IdpID: idpID, Issuer: ext.issuer, Subject: ext.subject})
	if db.IsNoRows(err) || (err == nil && cur != found) {
		return flowErr("identity unlinked during the flow")
	}
	return err
}

// errAlreadyLinked: linkIdentity found the identity already linked to the
// same user (the auto-link of this callback).
var errAlreadyLinked = errors.New("auth: identity already linked")

// linkIdentity inserts the identity for userID and records
// account:identity.link; a pair that is taken fails the flow.
func (s *Service) linkIdentity(ctx context.Context, tx pgx.Tx, userID string, isAdmin bool, p providerRow, ext externalIdentity, c Client) error {
	q := store.New(tx)
	if cur, err := q.FindIdentity(ctx, store.FindIdentityParams{IdpID: p.id, Issuer: ext.issuer, Subject: ext.subject}); err == nil {
		if cur.UserID == userID {
			return errAlreadyLinked
		}
		return flowErr("identity linked to another account")
	} else if !db.IsNoRows(err) {
		return err
	}
	n, err := q.CountUserIdentities(ctx, userID)
	if err != nil {
		return err
	}
	if n >= IdentityLimit {
		return flowErr("identity limit")
	}
	var name *string
	if ext.name != "" {
		v := truncate(ext.name, 191)
		name = &v
	}
	id := ids.New(ids.Identity)
	rows, err := q.InsertIdentity(ctx, store.InsertIdentityParams{
		ID: id, UserID: userID, IdpID: p.id, Issuer: ext.issuer, Subject: ext.subject, ExternalName: name, CreatedAt: s.clock.Now(),
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return flowErr("identity or provider already linked")
	}
	props, err := activity.AccountIdentityLinkProperties{Kind: p.kind}.Build()
	if err != nil {
		return err
	}
	ev := userEvent(activity.AccountIdentityLink, userID, c, props)
	ev.Actor.IsAdmin = isAdmin
	ev.Subjects = append(ev.Subjects, activity.Subject{Type: "identity", ID: id}, activity.Subject{Type: "identity_provider", ID: p.id})
	return s.record(ctx, tx, ev)
}

// createIdentityUser creates the passwordless user of create_users (D14):
// the IdP's verified email (taken → the flow fails), a username derived
// from the IdP's name and made unique, not setup_pending.
func (s *Service) createIdentityUser(ctx context.Context, tx pgx.Tx, ext externalIdentity) (string, error) {
	email := NormalizeIdentifier(ext.email)
	if ValidateEmail(email) != nil || len(email) < 3 {
		return "", flowErr("unusable email")
	}
	q := store.New(tx)
	if _, err := q.FindUserByEmailForKeyShare(ctx, email); err == nil {
		return "", flowErr("email taken")
	} else if !db.IsNoRows(err) {
		return "", err
	}
	hint := ext.username
	if hint == "" {
		hint = ext.name
	}
	if hint == "" {
		hint = email
	}
	base := UsernameBase(strings.ToLower(hint) + "@")
	for range usernameAttempts {
		id := ids.New(ids.User)
		n, err := q.InsertIdentityUser(ctx, store.InsertIdentityUserParams{
			ID: id, Username: base + "-" + s.suffix(), Email: email, CreatedAt: s.clock.Now(),
		})
		if err != nil {
			return "", err
		}
		if n == 1 {
			return id, nil
		}
		if _, err := q.FindUserByEmailForKeyShare(ctx, email); err == nil {
			return "", flowErr("email taken")
		}
	}
	return "", errors.New("auth: no free username for an identity account")
}

// callbackSession checks that the request's session is the one the state
// is bound to, still authenticated with the bound auth_version.
func callbackSession(st stateRow, in CallbackInput) error {
	if !in.HasSession || in.Session.ID != st.sessionID || in.Session.User.ID != st.userID || st.sessionID == 0 {
		return flowErr("callback outside the starting session")
	}
	if in.Session.State != StateAuthenticated || in.Session.AuthVersion != st.authVersion {
		return flowErr("session no longer authenticated")
	}
	return nil
}

// oauthLink is the oauth_link purpose (D63): it never replaces or rotates
// the session.
func (s *Service) oauthLink(ctx context.Context, st stateRow, p providerRow, ext externalIdentity, in CallbackInput) error {
	if err := callbackSession(st, in); err != nil {
		return err
	}
	return db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		u, err := s.lockForAccountChange(ctx, tx, in.Session)
		if err != nil {
			return flowErr("sudo or session gone")
		}
		if u.AuthVersion != st.authVersion {
			return flowErr("auth_version changed")
		}
		s.Hooks.Run(ctx, HookOAuthUserLocked)
		sudo, err := store.New(tx).SessionSudoTicket(ctx, &in.Session.ID)
		if err != nil || sudo.ID != st.sudoTicketID || !sudo.ExpiresAt.After(s.clock.Now()) {
			return flowErr("sudo ticket changed or expired")
		}
		err = s.linkIdentity(ctx, tx, u.ID, u.RootAdmin, p, ext, in.Client)
		if errors.Is(err, errAlreadyLinked) {
			return flowErr("identity already linked")
		}
		if err != nil {
			return err
		}
		return s.lockProviderRevision(ctx, tx, st)
	})
}

// oauthSudo is the oauth_sudo purpose (D64).
func (s *Service) oauthSudo(ctx context.Context, st stateRow, p providerRow, ext externalIdentity, in CallbackInput) (*SudoGrant, error) {
	if err := callbackSession(st, in); err != nil {
		return nil, err
	}
	var g *SudoGrant
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// The user row first: the user's own unlink holds it and changes no
		// auth_version, so GrantSudo would not notice that the identity is gone.
		if _, err := q.LockUserForShare(ctx, st.userID); db.IsNoRows(err) {
			return flowErr("account deleted during the flow")
		} else if err != nil {
			return err
		}
		own, err := q.UserProviderIdentity(ctx, store.UserProviderIdentityParams{UserID: st.userID, IdpID: in.IdpID})
		if db.IsNoRows(err) {
			return flowErr("no linked identity of this provider")
		}
		if err != nil {
			return err
		}
		if own.Issuer != ext.issuer || own.Subject != ext.subject {
			return flowErr("another identity than the linked one")
		}
		// The auth:sudo method is the provider kind (the catalog's values).
		g, err = s.GrantSudo(ctx, tx, in.Session, methodOf(p.kind), in.Client, st.authVersion)
		if errors.Is(err, errVersionRace) {
			return flowErr("auth_version changed")
		}
		if err != nil {
			return err
		}
		return s.lockProviderRevision(ctx, tx, st)
	})
	if err != nil {
		return nil, err
	}
	return g, nil
}

// Identity is a linked identity as the account API shows it (never a
// token or raw claims).
type Identity struct {
	ID, IdpID, IdpName, Kind string
	ExternalName             *string
	CreatedAt                time.Time
}

// ListIdentities lists the session user's identities (GET
// /api/client/account/identities).
func (s *Service) ListIdentities(ctx context.Context, sess Session) ([]Identity, error) {
	return s.listIdentities(ctx, sess.User.ID)
}

func (s *Service) listIdentities(ctx context.Context, userID string) ([]Identity, error) {
	rows, err := store.New(s.pool).ListUserIdentities(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("auth: identities: %w", err)
	}
	return identityList(rows), nil
}

func identityList(rows []store.ListUserIdentitiesRow) []Identity {
	out := make([]Identity, 0, len(rows))
	for _, r := range rows {
		out = append(out, Identity{ID: r.ID, IdpID: r.IdpID, IdpName: r.IdpName, Kind: r.Kind, ExternalName: r.ExternalName, CreatedAt: r.CreatedAt})
	}
	return out
}

// UnlinkIdentity removes an identity of the sudo session's user (DELETE
// /api/client/account/identities/{identity_id}, D9): refused when it
// would leave the user without any login method (ErrLastLoginMethod, D14:
// no password, no passkey and no identity of another enabled provider).
// Records account:identity.unlink.
func (s *Service) UnlinkIdentity(ctx context.Context, sess Session, identityID string, c Client) error {
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// TASK-0083 review R2: the shared login-method lock first (D70).
		if err := lockLoginMethods(ctx, tx); err != nil {
			return err
		}
		u, err := s.lockForAccountChange(ctx, tx, sess)
		if err != nil {
			return err
		}
		q := store.New(tx)
		rows, err := q.ListUserIdentities(ctx, u.ID)
		if err != nil {
			return err
		}
		kind := ""
		for _, r := range rows {
			if r.ID == identityID {
				kind = r.Kind
			}
		}
		if kind == "" {
			return ErrIdentityNotFound
		}
		idpID, err := s.removeIdentity(ctx, tx, u.ID, u.RootAdmin, identityID, ErrLastLoginMethod)
		if err != nil {
			return err
		}
		props, err := activity.AccountIdentityUnlinkProperties{Kind: kind}.Build()
		if err != nil {
			return err
		}
		ev := userEvent(activity.AccountIdentityUnlink, u.ID, c, props)
		ev.Actor.IsAdmin = u.RootAdmin
		ev.Subjects = append(ev.Subjects, activity.Subject{Type: "identity", ID: identityID}, activity.Subject{Type: "identity_provider", ID: idpID})
		return s.record(ctx, tx, ev)
	})
	return mfaErr(err)
}

// removeIdentity deletes the identity identityID of the user and returns its
// provider. It is the one last-method rule of D14 and D70, for the own account
// and for an admin: refusal answers a removal that would leave the user with no
// password, no passkey and no identity of another enabled provider, or the
// instance without a root admin who can sign in. The caller holds
// lockLoginMethods and the user row FOR UPDATE.
func (s *Service) removeIdentity(ctx context.Context, tx pgx.Tx, userID string, rootAdmin bool, identityID string, refusal error) (idpID string, err error) {
	q := store.New(tx)
	m, err := q.UserLoginMethods(ctx, store.UserLoginMethodsParams{UserID: userID, ExceptIdentity: identityID})
	if err != nil {
		return "", err
	}
	if !m.HasPassword && m.Passkeys == 0 && m.Identities == 0 {
		return "", refusal
	}
	s.Hooks.Run(ctx, HookLoginMethodsChecked)
	remove := func() error {
		var err error
		idpID, err = q.DeleteIdentity(ctx, store.DeleteIdentityParams{ID: identityID, UserID: userID})
		if db.IsNoRows(err) {
			return ErrIdentityNotFound
		}
		return err
	}
	if rootAdmin {
		err = s.RootGuard().keepUsableRoot(ctx, tx, refusal, remove)
	} else {
		err = remove()
	}
	return idpID, err
}

// hasEnabledIdentity reports whether a user has an identity of an enabled
// provider (a login method of D14 besides password and passkeys).
func hasEnabledIdentity(ctx context.Context, q *store.Queries, userID string) (bool, error) {
	m, err := q.UserLoginMethods(ctx, store.UserLoginMethodsParams{UserID: userID, ExceptIdentity: ""})
	if err != nil {
		return false, err
	}
	return m.Identities > 0, nil
}

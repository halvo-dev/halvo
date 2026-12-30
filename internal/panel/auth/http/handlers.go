// Package http holds the auth module's REST handlers (login, logout,
// session) and the session middleware.
package http

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"time"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/secret"
)

// CookieName is the session cookie (SPEC-0001 § Session).
const CookieName = "__Host-halvo_session"

// Handlers implements the auth operations of the generated ServerInterface.
type Handlers struct {
	svc    *auth.Service
	authz  *authz.Authorizer
	logger *slog.Logger
	// export are the module sections of the account export (export.go).
	export ExportSources
	// avatars fills the avatar fields of Account (SPEC-0009 D102).
	avatars Avatars
	// uploads reads the font of an account (account.go).
	uploads *upload.Reader
}

// New returns the auth handlers.
func New(svc *auth.Service, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, logger: logger}
}

// WithAuthorizer wires the authorizer of the admin operations
// (resendAdminAccountSetup, admin.users.setup). Without it they answer
// 403.
func (h *Handlers) WithAuthorizer(a *authz.Authorizer) *Handlers {
	h.authz = a
	return h
}

// Avatars is what an account shows about the own picture (avatars.Service).
type Avatars interface {
	Addresses(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error)
	Uploaded(ctx context.Context, userIDs ...string) (map[string]bool, error)
	UploadEnabled(ctx context.Context) (bool, error)
}

// WithAvatars wires the avatar fields of Account. Without it they are absent.
func (h *Handlers) WithAvatars(a Avatars) *Handlers {
	h.avatars = a
	return h
}

// client is the request's origin for activity events.
func client(r *http.Request) auth.Client {
	return auth.Client{IP: ClientIP(r), UserAgent: r.UserAgent()}
}

// SessionFrom returns the session the middleware authenticated.
func SessionFrom(ctx context.Context) (auth.Session, bool) { return auth.SessionFrom(ctx) }

func cookieToken(r *http.Request) secret.Secret {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return secret.Secret{}
	}
	return secret.New(c.Value)
}

// RequireSession authenticates the request by its session cookie, extends
// the idle expiry and stores the session (with its ID and auth_version,
// SPEC-0003 D43, D45) and the subject; without a valid session it answers
// 401 unauthorized. Then it applies the access matrix (SPEC-0009 D38,
// § Access matrix) to the route's class (x-halvo-access, found by the
// request's route pattern) and the session's state: a refused state is 403
// mfa_required, a sudo cell without a valid sudo ticket 403 sudo_required,
// a root_sudo cell without a root admin 403 root_session_required. A
// session that the D40 compliance check moved to a new ID gets its new
// cookie on this response. A request with a Bearer Authorization header
// is authenticated as an API key instead (serveKey, apikeys.go).
func (h *Handlers) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// SPEC-0009 D18 (TASK-0084): a Bearer request is an API key request;
		// the session cookie is ignored (both together are refused).
		if presented, ok, err := bearer(r); ok {
			h.serveKey(w, r, next, presented, err)
			return
		}
		sess, err := Authenticate(w, r, h.svc)
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		if err := h.admit(r, sess); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		ctx := auth.WithSession(r.Context(), sess)
		ctx = authz.WithSubject(ctx, authz.Subject{UserID: sess.User.ID, RootAdmin: sess.User.RootAdmin})
		ctx = authz.WithClient(ctx, authz.Client{IP: ClientIP(r), UserAgent: r.UserAgent()})
		h.svc.Hooks.Run(ctx, hook.SessionAuthenticated)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Authenticate returns the session of the request's cookie, of any state, and
// extends its idle expiry. A session that the D40 compliance check moved to a
// new ID gets its new cookie on this response, so the caller has not written
// it yet: a browser that never gets that cookie is signed out.
func Authenticate(w http.ResponseWriter, r *http.Request, svc *auth.Service) (auth.Session, error) {
	sess, rotated, err := svc.Authenticate(r.Context(), cookieToken(r))
	if err != nil {
		return auth.Session{}, err
	}
	if !rotated.IsZero() {
		setSessionCookie(w, rotated, sess, svc.Now())
	}
	return sess, nil
}

func user(u auth.User) openapi.User {
	return openapi.User{Id: u.ID, Username: u.Username, Email: u.Email, RootAdmin: u.RootAdmin}
}

// ClientIP is the request's client address: the one clientip.Middleware
// resolved for the request, else the socket peer (SPEC-0009 D66, D84:
// without an installed clientip.Config no proxy is trusted).
func ClientIP(r *http.Request) netip.Addr {
	if c, ok := clientip.FromContext(r.Context()); ok {
		return c.Client
	}
	return clientip.Peer(r)
}

// ParseLogin reads a LoginRequest strictly (also the fuzz target, AC-44).
func ParseLogin(obj jsonbody.Object) (identifier string, password secret.Secret, err error) {
	identifier, password, _, err = ParseLoginRequest(obj)
	return identifier, password, err
}

// ParseLoginRequest reads a LoginRequest strictly: identifier, password
// and the optional remember flag (SPEC-0009 D10, D55); ParseLoginBody also
// returns the captcha.
func ParseLoginRequest(obj jsonbody.Object) (identifier string, password secret.Secret, remember bool, err error) {
	b, err := ParseLoginBody(obj)
	return b.Identifier, b.Password, b.Remember, err
}

// LoginBody is a parsed LoginRequest.
type LoginBody struct {
	Identifier string
	Password   secret.Secret
	Remember   bool
	// Captcha is the optional captcha solution (TASK-0152, D15, D48),
	// verified by the service before anything else.
	Captcha auth.CaptchaSolution
}

// ParseLoginBody reads a LoginRequest strictly, the captcha member
// included (captchaField).
func ParseLoginBody(obj jsonbody.Object) (LoginBody, error) {
	var f jsonbody.Fields
	var b LoginBody
	f.Only("", obj, "identifier", "password", "remember", "captcha")
	if v, ok := obj["remember"]; ok {
		r, isBool := v.(bool)
		if !isBool {
			f.Add("/remember", apierrors.ValidationFailed)
		}
		b.Remember = r
	}
	b.Captcha = captchaField(&f, obj)
	id, ok := f.String("", obj, "identifier", true)
	if ok && (utf8.RuneCountInString(id) < 1 || utf8.RuneCountInString(id) > 254) {
		f.Add("/identifier", apierrors.ValidationFailed)
	}
	pw, ok := f.String("", obj, "password", true)
	if ok && (utf8.RuneCountInString(pw) < 1 || utf8.RuneCountInString(pw) > 1024) {
		f.Add("/password", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return LoginBody{}, err
	}
	b.Identifier, b.Password = id, secret.New(pw)
	return b, nil
}

// Login implements POST /api/client/auth/login (SPEC-0009 D1, D12, D55):
// the result names the session's state; the user only when authenticated,
// the factor kinds when mfa_pending, the pending expiry when pending.
// Every answer, a malformed body and a lockout included, waits for the
// 300 ms floor from the request start (D34, T-B06: an unknown identifier,
// a passwordless account, a wrong password and a refused password login
// answer the same 401 invalid_credentials after the same minimum time; a
// refused captcha answers 422 captcha_failed after the same floor, D15).
func (h *Handlers) Login(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	ctx := r.Context()
	start := h.svc.Now()
	res, err := h.login(r)
	_ = h.svc.WaitFloor(ctx, start)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeLoginResult(w, r, res)
}

func (h *Handlers) login(r *http.Request) (*auth.LoginResult, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return nil, err
	}
	b, err := ParseLoginBody(obj)
	if err != nil {
		return nil, err
	}
	return h.svc.Login(r.Context(), auth.LoginInput{
		Identifier: b.Identifier, Password: b.Password, ClientIP: ClientIP(r),
		UserAgent: r.UserAgent(), Presented: cookieToken(r), Remember: b.Remember, Captcha: b.Captcha,
	})
}

// writeLoginResult sets the session cookie and answers LoginResult.
func (h *Handlers) writeLoginResult(w http.ResponseWriter, r *http.Request, res *auth.LoginResult) {
	setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	out := openapi.LoginResult{State: openapi.LoginResultState(res.Session.State)}
	switch res.Session.State {
	case auth.StateAuthenticated:
		u := user(res.Session.User)
		out.User = &u
	case auth.StateMfaPending:
		kinds, err := h.svc.UserFactors(r.Context(), nil, res.Session.User.ID)
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		f := factorKinds(kinds)
		out.Factors = &f
		fallthrough
	default:
		exp := res.Session.ExpiresAt.UTC()
		out.PendingExpiresAt = &exp
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// setSessionCookie writes the session cookie of sess. A remember-me
// session's cookie persists with Max-Age equal to the session's remaining
// server-side lifetime (SPEC-0009 D10, D55, D91); every other session
// cookie is a browser-session cookie.
func setSessionCookie(w http.ResponseWriter, token secret.Secret, sess auth.Session, now time.Time) {
	c := &http.Cookie{
		Name: CookieName, Value: token.Reveal(), Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	}
	if sess.Remember {
		c.MaxAge = int(sess.ExpiresAt.Sub(now) / time.Second)
		if c.MaxAge < 1 {
			c.MaxAge = 1
		}
	}
	http.SetCookie(w, c)
}

func factorKinds(kinds []auth.FactorKind) []openapi.MfaFactorKind {
	out := make([]openapi.MfaFactorKind, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, openapi.MfaFactorKind(k))
	}
	return out
}

// Logout implements POST /api/client/auth/logout.
func (h *Handlers) Logout(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Logout(r.Context(), cookieToken(r), client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// GetSession implements GET /api/client/auth/session.
func (h *Handlers) GetSession(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	id := sess.PublicID
	state := openapi.SessionState(sess.State)
	method := openapi.LoginMethod(sess.Method)
	out := openapi.Session{
		User: user(sess.User), ExpiresAt: sess.ExpiresAt.UTC(), IdleExpiresAt: sess.IdleExpiresAt.UTC(),
		Id: &id, State: &state, AuthMethod: &method, PolicyVersion: &sess.PolicyVersion, Remember: &sess.Remember,
	}
	if !sess.SudoUntil.IsZero() {
		until := sess.SudoUntil.UTC()
		out.SudoUntil = &until
	}
	jsonbody.Write(w, http.StatusOK, out)
}

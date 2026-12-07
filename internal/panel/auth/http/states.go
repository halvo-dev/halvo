package http

import (
	"net/http"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The login states, sudo, the sessions overview and the recovery redeem
// (SPEC-0009 D1, D9, D11, D38, D41, D45, D63, D80; TASK-0081).

// MaxTicketChars bounds a presented ticket or token (D80).
const MaxTicketChars = 128

// routeClasses maps each generated route pattern ("METHOD /path") to its
// access-matrix class (x-halvo-access).
var routeClasses = func() map[string]permissions.RouteClass {
	m := map[string]permissions.RouteClass{}
	for _, r := range permissions.Rules() {
		if c, ok := permissions.OperationClass(r.OperationID); ok {
			m[r.Method+" "+r.Path] = c
		}
	}
	return m
}()

// RouteClass returns the access-matrix class of the route r was matched
// to. A route outside the generated table falls into the strictest class,
// auth_trust (a human root admin's session in sudo mode, every key and
// pending state refused): fail closed (SPEC-0009 D91).
func RouteClass(r *http.Request) permissions.RouteClass {
	if c, ok := routeClasses[r.Pattern]; ok {
		return c
	}
	return permissions.ClassAuthTrust
}

// admit applies the access matrix to an authenticated request (D38).
func (h *Handlers) admit(r *http.Request, sess auth.Session) error {
	class := RouteClass(r)
	if err := auth.Admit(class, sess, h.svc.Now()); err != nil {
		return err
	}
	if class == permissions.ClassFirstFactorSetup {
		// D38: first-factor enrollment only while the user has no factor.
		has, err := h.svc.HasSecondFactor(r.Context(), nil, sess.User.ID)
		if err != nil {
			return err
		}
		if has {
			return auth.ErrMfaRequired
		}
	}
	return nil
}

// GetAuthState implements GET /api/client/auth/state (D63): without a
// session 401 with {state: none}, never a problem.
func (h *Handlers) GetAuthState(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	sess, rotated, err := h.svc.Authenticate(r.Context(), cookieToken(r))
	if err != nil {
		if problem.CodeOf(err) == apierrors.Unauthorized {
			jsonbody.Write(w, http.StatusUnauthorized, openapi.AuthStateNone{State: "none"})
			return
		}
		problem.Write(w, r, h.logger, err)
		return
	}
	if !rotated.IsZero() {
		setSessionCookie(w, rotated, sess, h.svc.Now())
	}
	kinds, err := h.svc.UserFactors(r.Context(), nil, sess.User.ID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AuthState{State: openapi.SessionState(sess.State), Factors: factorKinds(kinds)}
	if sess.Pending() {
		exp := sess.ExpiresAt.UTC()
		out.PendingExpiresAt = &exp
	}
	if !sess.SudoUntil.IsZero() {
		until := sess.SudoUntil.UTC()
		out.SudoUntil = &until
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ParseSudo reads a SudoRequest strictly: the method and the members its
// method needs (password: password, 1–1024 characters; totp: a 6-digit
// code; recovery_code: a recovery code; passkey: challenge_id and the
// assertion, read with ParseSudoPasskey); value is the password or the
// code.
func ParseSudo(obj jsonbody.Object) (method string, value secret.Secret, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "method", "password", "code", "challenge_id", "credential")
	method, ok := f.String("", obj, "method", true)
	if ok {
		switch openapi.SudoRequestMethod(method) {
		case openapi.SudoRequestMethodPassword:
			pw, ok := f.String("", obj, "password", true)
			if ok && (len(pw) > MaxPasswordFieldBytes || utf8.RuneCountInString(pw) < 1) {
				f.Add("/password", apierrors.ValidationFailed)
			}
			value = secret.New(pw)
		case openapi.SudoRequestMethodTotp, openapi.SudoRequestMethodRecoveryCode:
			pattern := totpCodePattern
			if method == string(openapi.SudoRequestMethodRecoveryCode) {
				pattern = recoveryCodePattern
			}
			c, ok := f.String("", obj, "code", true)
			if ok && (len(c) > maxCodeBytes || !sudoCodePattern.MatchString(c) || !pattern.MatchString(c)) {
				f.Add("/code", apierrors.ValidationFailed)
			}
			value = secret.New(c)
		case openapi.SudoRequestMethodPasskey:
			parseSudoPasskey(&f, obj)
		default:
			f.Add("/method", apierrors.ValidationFailed)
		}
	}
	if err := f.Err(); err != nil {
		return "", secret.Secret{}, err
	}
	return method, value, nil
}

// ParseSudoPasskey reads the members of a SudoRequest of method passkey:
// the challenge ID of POST /api/client/auth/sudo/passkey/options and the
// AuthenticationResponseJSON (D9, D64).
func ParseSudoPasskey(obj jsonbody.Object) (challengeID string, credential []byte, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "method", "challenge_id", "credential")
	challengeID, credential = parseSudoPasskey(&f, obj)
	if err := f.Err(); err != nil {
		return "", nil, err
	}
	return challengeID, credential, nil
}

// EnterSudo implements POST /api/client/auth/sudo (D9, D62): password
// (TASK-0081), TOTP and recovery codes (TASK-0150, auth.Service.
// EnterSudoCode) and a user-verified passkey assertion (TASK-0082,
// auth.Service.EnterSudoPasskey; D64, D92).
func (h *Handlers) EnterSudo(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	method, value, err := ParseSudo(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var g *auth.SudoGrant
	switch method {
	case auth.SudoMethodPassword:
		g, err = h.svc.EnterSudoPassword(r.Context(), sess, value, client(r))
	case auth.SudoMethodTOTP, auth.SudoMethodRecoveryCode:
		g, err = h.svc.EnterSudoCode(r.Context(), sess, method, value, client(r))
	case auth.SudoMethodPasskey:
		var id string
		var cred []byte
		if id, cred, err = ParseSudoPasskey(obj); err == nil {
			g, err = h.svc.EnterSudoPasskey(r.Context(), sess, id, cred, presentedBrowser(r), client(r))
		}
	default:
		err = problem.New(apierrors.MfaInvalid, "This confirmation method is not available.")
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSudo(w, g)
}

// ListAccountSessions implements GET /api/client/account/sessions (D11).
func (h *Handlers) ListAccountSessions(w http.ResponseWriter, r *http.Request, params openapi.ListAccountSessionsParams) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Session)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, err := h.svc.ListSessions(r.Context(), sess, after, limit)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AccountSessionList{Data: make([]openapi.AccountSession, 0, len(list))}
	for _, s := range list {
		out.Data = append(out.Data, openapi.AccountSession{
			Id: s.PublicID, State: openapi.SessionState(s.State), AuthMethod: openapi.LoginMethod(s.Method),
			Remember: s.Remember, CreatedAt: s.CreatedAt.UTC(), LastSeenAt: s.LastSeenAt.UTC(),
			// null once the retention cleared it (TASK-0148 FT-P2).
			Ip: nonEmpty(s.IP), DeviceLabel: s.DeviceLabel, Current: s.Current,
		})
	}
	if len(list) == limit {
		out.NextCursor = page.Cursor(list[len(list)-1].PublicID)
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// DeleteAccountSession implements DELETE
// /api/client/account/sessions/{session_id} (sudo, D41, D72).
func (h *Handlers) DeleteAccountSession(w http.ResponseWriter, r *http.Request, sessionID openapi.SessionID) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if !ids.Valid(ids.Session, sessionID) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/session_id", apierrors.ValidationFailed)))
		return
	}
	res, err := h.svc.RevokeSession(r.Context(), sess, sessionID, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// RevokeOtherSessions implements POST
// /api/client/account/sessions/revoke-others (sudo, D41, D72).
func (h *Handlers) RevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	res, n, err := h.svc.RevokeOtherSessions(r.Context(), sess, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.SessionsRevoked{Revoked: n})
}

// ParseRecoveryRedeem reads a RecoveryTicketRedeem strictly: the ticket
// (at most MaxTicketChars, D80) and the new password (1–1024 characters,
// at most 1024 bytes; the policy is the service's).
func ParseRecoveryRedeem(obj jsonbody.Object) (ticket, password secret.Secret, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "ticket", "new_password")
	t, ok := f.String("", obj, "ticket", true)
	if ok && (utf8.RuneCountInString(t) < 1 || utf8.RuneCountInString(t) > MaxTicketChars) {
		f.Add("/ticket", apierrors.ValidationFailed)
	}
	pw, ok := f.String("", obj, "new_password", true)
	if ok && (len(pw) > MaxPasswordFieldBytes || utf8.RuneCountInString(pw) < 1) {
		f.Add("/new_password", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return secret.Secret{}, secret.Secret{}, err
	}
	return secret.New(t), secret.New(pw), nil
}

// RedeemRecoveryTicket implements POST /api/client/auth/recover (D45,
// D80): a ticket in the query string is refused (the link carries it in
// the fragment only).
func (h *Handlers) RedeemRecoveryTicket(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	q := r.URL.Query()
	if q.Has("token") || q.Has("ticket") {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	ticket, password, err := ParseRecoveryRedeem(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.RedeemRecoveryTicket(r.Context(), auth.RedeemInput{
		Ticket: ticket, NewPassword: password, Client: client(r), Presented: cookieToken(r),
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeLoginResult(w, r, res)
}

// nonEmpty is nil for "" (a value the retention cleared, FT-P2).
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

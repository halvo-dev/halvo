package http

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Password reset and account setup (SPEC-0008 D15, D16, D47). The two
// unauthenticated mail requests answer 202 with an empty body after the
// 300 ms floor for every outcome except a malformed body (400/422), a
// refused captcha (422 captcha_failed, SPEC-0009 D15) and a spent limit
// (429), all independent of whether the account exists (T-B06); those
// answers wait for the floor too. Token values and passwords are secret.Secret from the parser
// on and never reach a log line or an error (S-13).

// Field bounds of the contract schemas.
const (
	maxEmailBytes = 254
	maxTokenBytes = 128
	minPassword   = 15
)

// ParseEmailRequest reads a PasswordResetRequest or an
// AccountSetupResendRequest strictly: email, a string of at most 254
// characters without U+0000, and the optional captcha (SPEC-0009 D15,
// TASK-0152; captchaField). The address rules are the service's.
func ParseEmailRequest(obj jsonbody.Object) (string, error) {
	email, _, err := ParseEmailBody(obj)
	return email, err
}

// ParseEmailBody is ParseEmailRequest that also returns the captcha.
func ParseEmailBody(obj jsonbody.Object) (string, auth.CaptchaSolution, error) {
	var f jsonbody.Fields
	f.Only("", obj, "email", "captcha")
	captcha := captchaField(&f, obj)
	email, ok := f.String("", obj, "email", true)
	if ok && (utf8.RuneCountInString(email) > maxEmailBytes || strings.ContainsRune(email, 0)) {
		f.Add("/email", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return "", auth.CaptchaSolution{}, err
	}
	return email, captcha, nil
}

// ParseTokenRequest reads a PasswordResetConfirm or an AccountSetupRequest
// strictly: exactly token (1–128 characters) and password (15–1024
// characters, at most 1024 bytes), neither with U+0000.
func ParseTokenRequest(obj jsonbody.Object) (token, password secret.Secret, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "token", "password")
	tok, ok := f.String("", obj, "token", true)
	if ok && (utf8.RuneCountInString(tok) < 1 || utf8.RuneCountInString(tok) > maxTokenBytes || strings.ContainsRune(tok, 0)) {
		f.Add("/token", apierrors.ValidationFailed)
	}
	pw, ok := f.String("", obj, "password", true)
	if ok && (len(pw) > MaxPasswordFieldBytes || utf8.RuneCountInString(pw) < minPassword || strings.ContainsRune(pw, 0)) {
		f.Add("/password", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return secret.Secret{}, secret.Secret{}, err
	}
	return secret.New(tok), secret.New(pw), nil
}

// emailRequest runs one floor-guarded mail request: every answer, also a
// parse error or a spent limit, waits for the floor from the request start.
func (h *Handlers) emailRequest(w http.ResponseWriter, r *http.Request, run func(email string, captcha auth.CaptchaSolution, c auth.Client) error) {
	ctx := r.Context()
	start := h.svc.Now()
	floor := func() { _ = h.svc.WaitFloor(ctx, start) }
	obj, err := jsonbody.Read(r)
	if err == nil {
		var email string
		var captcha auth.CaptchaSolution
		if email, captcha, err = ParseEmailBody(obj); err == nil {
			err = run(email, captcha, client(r))
		}
	}
	floor()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}

// RequestPasswordReset implements POST /api/client/auth/password-reset.
func (h *Handlers) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	h.emailRequest(w, r, func(email string, captcha auth.CaptchaSolution, c auth.Client) error {
		return h.svc.RequestPasswordReset(r.Context(), email, captcha, c)
	})
}

// ResendAccountSetup implements POST /api/client/auth/account-setup/resend.
func (h *Handlers) ResendAccountSetup(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	h.emailRequest(w, r, func(email string, captcha auth.CaptchaSolution, c auth.Client) error {
		return h.svc.ResendAccountSetup(r.Context(), email, captcha, c)
	})
}

// tokenRequest reads a token request and runs redeem; 204 on success.
func (h *Handlers) tokenRequest(w http.ResponseWriter, r *http.Request, redeem func(token, password secret.Secret, c auth.Client) error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	token, password, err := ParseTokenRequest(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := redeem(token, password, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ConfirmPasswordReset implements POST /api/client/auth/password-reset/confirm.
func (h *Handlers) ConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	h.tokenRequest(w, r, func(token, password secret.Secret, c auth.Client) error {
		return h.svc.ConfirmPasswordReset(r.Context(), token, password, c)
	})
}

// SetupAccount implements POST /api/client/auth/account-setup.
func (h *Handlers) SetupAccount(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	h.tokenRequest(w, r, func(token, password secret.Secret, c auth.Client) error {
		return h.svc.SetupAccount(r.Context(), token, password, c)
	})
}

// ResendAdminAccountSetup implements POST
// /api/application/users/{user_id}/account-setup/resend (D47): the
// admin.users.setup check first, then auth.Admin.ResendSetup, which
// re-checks the permission and applies the dominance rule (SPEC-0010 D40,
// TASK-0155).
func (h *Handlers) ResendAdminAccountSetup(w http.ResponseWriter, r *http.Request, userID openapi.UserID) {
	ctx := r.Context()
	subj := authz.SubjectFrom(ctx)
	if h.authz == nil {
		problem.Write(w, r, h.logger, problem.New(apierrors.Forbidden, "You lack the permission for this action."))
		return
	}
	if err := h.authz.Check(ctx, subj, permissions.AdminUsersSetup, authz.Admin()); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
		}
		problem.Write(w, r, h.logger, err)
		return
	}
	actor, ok := auth.AdminActorFrom(ctx, client(r))
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if err := h.svc.Admin().ResendSetup(ctx, actor, userID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusAccepted, openapi.AccountSetupResendResult{})
}

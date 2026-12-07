package http

import (
	"net/http"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// MaxPasswordFieldBytes bounds both password fields in bytes; the contract
// bounds them to 1024 characters (SPEC-0003 § Contract delta).
const MaxPasswordFieldBytes = 1024

// ParsePasswordChange reads a PasswordChangeRequest strictly: new_password
// and the optional current_password (required exactly when the account has
// a password, SPEC-0009 D88; the service decides), each 1–1024 characters
// and at most 1024 bytes. The password policy of new_password is the
// service's.
func ParsePasswordChange(obj jsonbody.Object) (current secret.Secret, hasCurrent bool, next secret.Secret, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "current_password", "new_password")
	for _, name := range []string{"current_password", "new_password"} {
		v, ok := f.String("", obj, name, name == "new_password")
		if ok && (len(v) > MaxPasswordFieldBytes || utf8.RuneCountInString(v) < 1) {
			f.Add("/"+name, apierrors.ValidationFailed)
		}
		if name == "current_password" {
			current, hasCurrent = secret.New(v), ok
		} else {
			next = secret.New(v)
		}
	}
	if err := f.Err(); err != nil {
		return secret.Secret{}, false, secret.Secret{}, err
	}
	return current, hasCurrent, next, nil
}

// ChangePassword implements POST /api/client/account/password (SPEC-0003
// § Behavior 6.1, SPEC-0009 D9, D62, D88; sudo by the access matrix): 204
// with the caller's session on a rotated ID (state, factors and sudo ticket
// kept); every other session and every file, SFTP and console credential
// of the user is revoked.
func (h *Handlers) ChangePassword(w http.ResponseWriter, r *http.Request) {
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
	current, hasCurrent, next, err := ParsePasswordChange(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.ChangePassword(r.Context(), auth.ChangePasswordInput{
		Session: sess, Current: current, HasCurrent: hasCurrent, New: next, ClientIP: ClientIP(r), UserAgent: r.UserAgent(),
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

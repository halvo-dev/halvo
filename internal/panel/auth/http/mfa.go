package http

import (
	"net/http"
	"regexp"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TOTP, recovery codes and email MFA (SPEC-0009 D2–D5, D38, D64; TASK-0150).
// The access matrix (RequireSession) admits each route's session state;
// the services re-check state, factor kind and sudo in their transaction.

var (
	totpCodePattern     = regexp.MustCompile(`^[0-9]{6}$`)
	recoveryCodePattern = regexp.MustCompile(`^[A-Za-z2-7]{5}-?[A-Za-z2-7]{5}$`)
	emailCodePattern    = regexp.MustCompile(`^[0-9]{8}$`)
	sudoCodePattern     = regexp.MustCompile(`^([0-9]{6}|[A-Za-z2-7]{5}-?[A-Za-z2-7]{5})$`)
)

// maxCodeBytes bounds a code before the pattern looks at it (S-07).
const maxCodeBytes = 16

// ParseCode reads a body {code} strictly: exactly the member code, a
// string matching pattern (MfaCodeVerify, RecoveryCodeVerify,
// EmailCodeVerify).
func ParseCode(obj jsonbody.Object, pattern *regexp.Regexp) (secret.Secret, error) {
	var f jsonbody.Fields
	f.Only("", obj, "code")
	c, ok := f.String("", obj, "code", true)
	if ok && (len(c) > maxCodeBytes || !pattern.MatchString(c)) {
		f.Add("/code", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return secret.Secret{}, err
	}
	return secret.New(c), nil
}

// readCode reads and parses the request body's code.
func readCode(r *http.Request, pattern *regexp.Regexp) (secret.Secret, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return secret.Secret{}, err
	}
	return ParseCode(obj, pattern)
}

// mfaSession is the request's session or a 401 written.
func (h *Handlers) mfaSession(w http.ResponseWriter, r *http.Request) (auth.Session, bool) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
	}
	return sess, ok
}

// verifyStep answers an MFA challenge route.
func (h *Handlers) verifyStep(w http.ResponseWriter, r *http.Request, pattern *regexp.Regexp,
	verify func(auth.Session, secret.Secret, auth.Client) (*auth.LoginResult, error),
) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	code, err := readCode(r, pattern)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := verify(sess, code, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeLoginResult(w, r, res)
}

// VerifyMfaTotp implements POST /api/client/auth/mfa/totp.
func (h *Handlers) VerifyMfaTotp(w http.ResponseWriter, r *http.Request) {
	h.verifyStep(w, r, totpCodePattern, func(s auth.Session, c secret.Secret, cl auth.Client) (*auth.LoginResult, error) {
		return h.svc.VerifyMfaTotp(r.Context(), s, c, cl)
	})
}

// VerifyMfaRecoveryCode implements POST /api/client/auth/mfa/recovery.
func (h *Handlers) VerifyMfaRecoveryCode(w http.ResponseWriter, r *http.Request) {
	h.verifyStep(w, r, recoveryCodePattern, func(s auth.Session, c secret.Secret, cl auth.Client) (*auth.LoginResult, error) {
		return h.svc.VerifyMfaRecoveryCode(r.Context(), s, c, cl)
	})
}

// VerifyMfaEmailCode implements POST /api/client/auth/mfa/email/verify.
func (h *Handlers) VerifyMfaEmailCode(w http.ResponseWriter, r *http.Request) {
	h.verifyStep(w, r, emailCodePattern, func(s auth.Session, c secret.Secret, cl auth.Client) (*auth.LoginResult, error) {
		return h.svc.VerifyMfaEmailCode(r.Context(), s, c, cl)
	})
}

// accepted answers 202 without a body.
func accepted(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}

// RequestMfaEmailCode implements POST /api/client/auth/mfa/email/request.
// Every answer of an authenticated request waits for the 300 ms floor
// from the request start (D34): a sent code and an unsent one (an
// unverified address) answer the same 202 after the same minimum time.
func (h *Handlers) RequestMfaEmailCode(w http.ResponseWriter, r *http.Request) {
	start := h.svc.Now()
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	err := h.svc.RequestMfaEmailCode(r.Context(), sess, client(r))
	_ = h.svc.WaitFloor(r.Context(), start)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	accepted(w)
}

// RequestSudoEmailCode implements POST /api/client/auth/sudo/email/request.
func (h *Handlers) RequestSudoEmailCode(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	if err := h.svc.RequestSudoEmailCode(r.Context(), sess, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	accepted(w)
}

// writeSudo answers an entered sudo mode with the rotated cookie.
func (h *Handlers) writeSudo(w http.ResponseWriter, g *auth.SudoGrant) {
	setSessionCookie(w, g.Token, g.Session, h.svc.Now())
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.SudoResult{SudoUntil: g.SudoUntil.UTC()})
}

// VerifySudoEmailCode implements POST /api/client/auth/sudo/email/verify.
func (h *Handlers) VerifySudoEmailCode(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	code, err := readCode(r, emailCodePattern)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	g, err := h.svc.VerifySudoEmailCode(r.Context(), sess, code, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSudo(w, g)
}

// writeTotpSetup answers a begun TOTP enrollment (shown once).
func writeTotpSetup(w http.ResponseWriter, s *auth.TotpSetup) {
	uri, sec := s.URI.Reveal(), s.Secret.Reveal()
	var png openapi_types.File
	png.InitFromBytes(s.QRPNG, "totp.png")
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.TotpSetup{OtpauthUri: &uri, Secret: &sec, QrPng: &png})
}

// BeginSetupTotp implements POST /api/client/auth/setup/totp.
func (h *Handlers) BeginSetupTotp(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	s, err := h.svc.BeginSetupTotp(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeTotpSetup(w, s)
}

// BeginTotpSetup implements POST /api/client/account/mfa/totp/setup.
func (h *Handlers) BeginTotpSetup(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	s, err := h.svc.BeginTotpSetup(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeTotpSetup(w, s)
}

func recoveryCodes(codes []secret.Secret) *openapi.RecoveryCodes {
	if len(codes) == 0 {
		return nil
	}
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = c.Reveal()
	}
	return &openapi.RecoveryCodes{Codes: &out}
}

// writeSetupCompleted answers a completed first-factor enrollment.
func (h *Handlers) writeSetupCompleted(w http.ResponseWriter, res *auth.SetupResult) {
	setSessionCookie(w, res.Token, res.Session, h.svc.Now())
	w.Header().Set("Cache-Control", "no-store")
	codes := recoveryCodes(res.RecoveryCodes)
	if codes == nil {
		codes = &openapi.RecoveryCodes{Codes: &[]string{}}
	}
	jsonbody.Write(w, http.StatusOK, openapi.SetupCompleted{
		RecoveryCodes: *codes, State: openapi.SetupCompletedState(res.Session.State), User: user(res.Session.User),
	})
}

// ConfirmSetupTotp implements POST /api/client/auth/setup/totp/confirm.
func (h *Handlers) ConfirmSetupTotp(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	code, err := readCode(r, totpCodePattern)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.ConfirmSetupTotp(r.Context(), sess, code, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSetupCompleted(w, res)
}

// BeginSetupEmail implements POST /api/client/auth/setup/email.
func (h *Handlers) BeginSetupEmail(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	if err := h.svc.BeginSetupEmail(r.Context(), sess, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	accepted(w)
}

// ConfirmSetupEmail implements POST /api/client/auth/setup/email/confirm.
func (h *Handlers) ConfirmSetupEmail(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	code, err := readCode(r, emailCodePattern)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.ConfirmSetupEmail(r.Context(), sess, code, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeSetupCompleted(w, res)
}

// writeFactorEnrolled answers an enrolled factor: the recovery codes once
// when the user had none, else null.
func writeFactorEnrolled(w http.ResponseWriter, codes []secret.Secret) {
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.FactorEnrolled{RecoveryCodes: recoveryCodes(codes)})
}

// ConfirmTotpSetup implements POST /api/client/account/mfa/totp/confirm.
func (h *Handlers) ConfirmTotpSetup(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	code, err := readCode(r, totpCodePattern)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	codes, err := h.svc.ConfirmTotpSetup(r.Context(), sess, code, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeFactorEnrolled(w, codes)
}

// EnableEmailMfa implements POST /api/client/account/mfa/email.
func (h *Handlers) EnableEmailMfa(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	codes, err := h.svc.EnableEmailMfa(r.Context(), sess, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeFactorEnrolled(w, codes)
}

// DisableTotp implements DELETE /api/client/account/mfa/totp.
func (h *Handlers) DisableTotp(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	if err := h.svc.DisableTotp(r.Context(), sess, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DisableEmailMfa implements DELETE /api/client/account/mfa/email.
func (h *Handlers) DisableEmailMfa(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	if err := h.svc.DisableEmailMfa(r.Context(), sess, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RegenerateRecoveryCodes implements POST
// /api/client/account/mfa/recovery-codes.
func (h *Handlers) RegenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	codes, err := h.svc.RegenerateRecoveryCodes(r.Context(), sess, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, recoveryCodes(codes))
}

// GetMfaStatus implements GET /api/client/account/mfa.
func (h *Handlers) GetMfaStatus(w http.ResponseWriter, r *http.Request) {
	sess, ok := h.mfaSession(w, r)
	if !ok {
		return
	}
	st, err := h.svc.MfaStatus(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, openapi.MfaStatus{
		Factors: factorKinds(st.Factors), Passkeys: st.Passkeys, RecoveryCodesRemaining: st.RecoveryCodesRemaining,
		Required: st.Required, EmailVerified: st.EmailVerified,
	})
}

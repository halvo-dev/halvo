package http

import (
	"net/http"
	"regexp"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The captcha routes and the captcha member of the login, reset and setup
// requests (SPEC-0009 D15, D48, D59, D94; TASK-0152; auth/captcha.go).

// CaptchaCookieName is the browser cookie the proof-of-work issuance limit
// is counted by (D48: ≤ 30 per hour per browser): a random value per
// browser of which only the SHA-256 is a rate-limit subject.
const CaptchaCookieName = "__Host-halvo_captcha"

// captchaCookieMaxAge keeps the browser identity at least as long as the
// hourly issuance window.
const captchaCookieMaxAge = 24 * 60 * 60

var (
	powChallengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{94}$`)
	powNoncePattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	captchaTokenPattern = regexp.MustCompile(`^[!-~]+$`)
)

// captchaBrowser returns the request's __Host-halvo_captcha value; a
// request without a well-formed one gets a new cookie.
func captchaBrowser(w http.ResponseWriter, r *http.Request) secret.Secret {
	if c, err := r.Cookie(CaptchaCookieName); err == nil {
		if b := secret.New(c.Value); auth.ValidBrowserBinding(b) {
			return b
		}
	}
	b := auth.NewBrowserBinding()
	http.SetCookie(w, &http.Cookie{
		Name: CaptchaCookieName, Value: b.Reveal(), Path: "/", MaxAge: captchaCookieMaxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	return b
}

// GetCaptchaChallenge implements GET /api/client/auth/captcha: kind off,
// a proof-of-work challenge bound to purpose (issuance limits per IP and
// browser) or the site key of Turnstile or reCAPTCHA (never the secret key).
func (h *Handlers) GetCaptchaChallenge(w http.ResponseWriter, r *http.Request, params openapi.GetCaptchaChallengeParams) {
	if h.refuseKey(w, r) {
		return
	}
	purpose, ok := auth.ParseCaptchaPurpose(string(params.Purpose))
	if !ok {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/purpose", apierrors.ValidationFailed)))
		return
	}
	c, err := h.svc.IssueCaptcha(r.Context(), purpose, ClientIP(r), func() secret.Secret { return captchaBrowser(w, r) })
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.CaptchaChallenge{Kind: openapi.CaptchaChallengeKind(c.Kind)}
	switch c.Kind {
	case auth.CaptchaPow:
		ch, d, exp := c.Challenge, c.Difficulty, c.ExpiresAt
		out.Challenge, out.Difficulty, out.ExpiresAt = &ch, &d, &exp
	case auth.CaptchaTurnstile, auth.CaptchaRecaptcha:
		sk := c.SiteKey
		out.SiteKey = &sk
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// captchaField reads the optional captcha member of obj strictly
// (CaptchaSolution): only kind (pow, turnstile or recaptcha), challenge (94
// base64url characters), nonce (11) and token (printable ASCII, at most 2048
// characters, for recaptcha 4096).
// Whether a captcha is required, and whether it fits, is the service's.
func captchaField(f *jsonbody.Fields, obj jsonbody.Object) auth.CaptchaSolution {
	if _, ok := obj["captcha"]; !ok {
		return auth.CaptchaSolution{}
	}
	o, ok := f.Object("", obj, "captcha")
	if !ok {
		return auth.CaptchaSolution{}
	}
	const p = "/captcha"
	f.Only(p, o, "kind", "challenge", "nonce", "token")
	var sol auth.CaptchaSolution
	if kind, ok := f.String(p, o, "kind", true); ok {
		switch auth.CaptchaKind(kind) {
		case auth.CaptchaPow, auth.CaptchaTurnstile, auth.CaptchaRecaptcha:
			sol.Kind = auth.CaptchaKind(kind)
		default:
			f.Add(p+"/kind", apierrors.ValidationFailed)
		}
	}
	if s, ok := f.String(p, o, "challenge", false); ok {
		if !powChallengePattern.MatchString(s) {
			f.Add(p+"/challenge", apierrors.ValidationFailed)
		}
		sol.Challenge = s
	}
	if s, ok := f.String(p, o, "nonce", false); ok {
		if !powNoncePattern.MatchString(s) {
			f.Add(p+"/nonce", apierrors.ValidationFailed)
		}
		sol.Nonce = s
	}
	if s, ok := f.String(p, o, "token", false); ok {
		limit := auth.TurnstileMaxToken
		if sol.Kind == auth.CaptchaRecaptcha {
			limit = auth.RecaptchaMaxToken
		}
		if len(s) > limit || !captchaTokenPattern.MatchString(s) {
			f.Add(p+"/token", apierrors.ValidationFailed)
		}
		sol.Token = secret.New(s)
	}
	return sol
}

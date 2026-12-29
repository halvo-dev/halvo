package http

import (
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/secret"
)

// task0116 holds the services of the TASK-0116 operations: the setup
// wizard (D19, D20, D35, D45, D49(3)), the egg index (D24) and the mail
// delivery status (D45(10)).
type task0116 struct {
	setup    *setup.Service
	eggIndex *eggindex.Service
	delivery *mail.Delivery
	authz    *authz.Authorizer
	// secureOnly, if set, decides whether a request arrived over TLS; nil
	// is RequestTLS. Tests of the wiring use a plain HTTP panel.
	secureOnly func(*http.Request) bool
}

// WithSetup binds the setup service.
func (h *Handlers) WithSetup(s *setup.Service) *Handlers {
	h.setup = s
	return h
}

// WithEggIndex binds the egg index service.
func (h *Handlers) WithEggIndex(s *eggindex.Service) *Handlers {
	h.eggIndex = s
	return h
}

// WithMailStatus binds the mail delivery and the authorizer of
// getMailDeliveryStatus.
func (h *Handlers) WithMailStatus(d *mail.Delivery, az *authz.Authorizer) *Handlers {
	h.delivery, h.authz = d, az
	return h
}

// WithTLSCheck replaces RequestTLS (tests).
func (h *Handlers) WithTLSCheck(fn func(*http.Request) bool) *Handlers {
	h.secureOnly = fn
	return h
}

// RequestTLS reports whether r arrived over TLS: on a TLS connection of the
// panel, or from a proxy the client-IP resolver trusts (it resolved a
// forwarded client) that reports X-Forwarded-Proto https (D35: setup only
// over TLS, a self-signed certificate allowed).
func RequestTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	c, ok := clientip.FromContext(r.Context())
	return ok && c.Client != c.Peer && len(c.Chain) > 0 && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (h *Handlers) tls(r *http.Request) bool {
	if h.secureOnly != nil {
		return h.secureOnly(r)
	}
	return RequestTLS(r)
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}

var errPlainHTTP = problem.New(apierrors.Forbidden, "Setup is only available over HTTPS.")

// setupGate answers 404 after completion and 403 over plain HTTP; it
// reports whether the request may continue.
func (h *Handlers) setupGate(w http.ResponseWriter, r *http.Request) bool {
	if h.setup == nil {
		h.spec0012Unavailable(w, r)
		return false
	}
	done, err := h.setup.Completed(r.Context())
	if h.fail(w, r, err) {
		return false
	}
	if done {
		h.fail(w, r, setup.ErrCompleted)
		return false
	}
	if !h.tls(r) {
		h.fail(w, r, errPlainHTTP)
		return false
	}
	return true
}

func setupCookie(r *http.Request) string {
	c, err := r.Cookie(setup.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func setCookie(w http.ResponseWriter, token secret.Secret, expires time.Time) {
	http.SetCookie(w, &http.Cookie{Name: setup.CookieName, Value: token.Reveal(), Path: "/", Expires: expires.UTC(),
		MaxAge: int(setup.SessionValidity / time.Second), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: setup.CookieName, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func clientAddr(r *http.Request) netip.Addr {
	if c, ok := clientip.FromContext(r.Context()); ok {
		return c.Client
	}
	return clientip.Peer(r)
}

func stateJSON(st setup.State, handover secret.Secret) openapi.SetupState {
	out := openapi.SetupState{Initialized: st.Initialized, Session: st.Session != nil, Steps: []openapi.SetupStepState{}}
	if st.Session != nil {
		exp := st.Session.ExpiresAt.UTC()
		out.SessionExpiresAt = &exp
	}
	for _, s := range st.Steps {
		out.Steps = append(out.Steps, openapi.SetupStepState{Step: openapi.SetupStep(s.Step), State: openapi.SetupStepStateState(s.State), Required: s.Required})
	}
	if st.Current != nil {
		c := openapi.SetupStep(*st.Current)
		out.CurrentStep = &c
	}
	if !handover.IsZero() {
		u := handover.Reveal()
		out.HandoverUrl = &u
	}
	return out
}

// GetSetupState implements GET /api/setup/state (D19, D20, D35).
func (h *Handlers) GetSetupState(w http.ResponseWriter, r *http.Request) {
	if !h.setupGate(w, r) {
		return
	}
	st, err := h.setup.GetState(r.Context(), setupCookie(r))
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, http.StatusOK, stateJSON(st, secret.Secret{}))
}

var (
	codePattern     = regexp.MustCompile(`^[A-Za-z2-7 -]{12,32}$`)
	handoverPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)
	domainPattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`)
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,31}$`)
)

// CreateSetupSession implements POST /api/setup/session (D19, D20(1), D35).
func (h *Handlers) CreateSetupSession(w http.ResponseWriter, r *http.Request) {
	if !h.setupGate(w, r) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "code")
	code, ok := f.String("", obj, "code", true)
	if ok && !codePattern.MatchString(code) {
		f.Add("/code", apierrors.ValidationFailed)
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	tok, st, err := h.setup.CreateSession(r.Context(), secret.New(code), clientAddr(r))
	if h.fail(w, r, err) {
		return
	}
	setCookie(w, tok, st.Session.ExpiresAt)
	jsonbody.Write(w, http.StatusCreated, stateJSON(st, secret.Secret{}))
}

// HandoverSetupSession implements POST /api/setup/handover (D35, D45(7)):
// the token comes from the URL fragment through the body, never a query.
func (h *Handlers) HandoverSetupSession(w http.ResponseWriter, r *http.Request) {
	if !h.setupGate(w, r) {
		return
	}
	if r.URL.Query().Has("token") {
		h.fail(w, r, problem.New(apierrors.BadRequest, "The handover token travels only in the request body."))
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "token")
	token, ok := f.String("", obj, "token", true)
	if ok && !handoverPattern.MatchString(token) {
		f.Add("/token", apierrors.ValidationFailed)
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	tok, st, err := h.setup.Handover(r.Context(), secret.New(token))
	if h.fail(w, r, err) {
		return
	}
	setCookie(w, tok, st.Session.ExpiresAt)
	jsonbody.Write(w, http.StatusOK, stateJSON(st, secret.Secret{}))
}

// stepFields are the members each step takes besides action.
var stepFields = map[setup.Step][]string{
	setup.StepLanguage: {"language"},
	setup.StepInstance: {"name", "domain"},
	setup.StepAdmin:    {"username", "email", "password"},
}

// parseStep reads a SetupStepUpdate for step strictly.
func parseStep(step setup.Step, obj jsonbody.Object) (setup.StepInput, error) {
	var f jsonbody.Fields
	var in setup.StepInput
	f.Only("", obj, append([]string{"action"}, stepFields[step]...)...)
	action, ok := f.String("", obj, "action", true)
	if ok && action != "complete" && action != "skip" {
		f.Add("/action", apierrors.ValidationFailed)
	}
	in.Skip = action == "skip"
	need := !in.Skip
	switch step {
	case setup.StepLanguage:
		if v, ok := f.String("", obj, "language", need); ok && !slices.Contains(i18n.Locales, v) {
			f.Add("/language", apierrors.ValidationFailed)
		} else {
			in.Language = v
		}
	case setup.StepInstance:
		if v, ok := f.String("", obj, "name", need); ok {
			if n := len([]rune(v)); n < 1 || n > 64 || strings.ContainsRune(v, 0) {
				f.Add("/name", apierrors.ValidationFailed)
			}
			in.Name = v
		}
		if raw, present := obj["domain"]; present && raw != nil {
			v, isString := raw.(string)
			if !isString || len(v) > 253 || !domainPattern.MatchString(v) {
				f.Add("/domain", apierrors.ValidationFailed)
			}
			in.Domain = v
		}
	case setup.StepAdmin:
		if v, ok := f.String("", obj, "username", need); ok {
			if !usernamePattern.MatchString(v) {
				f.Add("/username", apierrors.ValidationFailed)
			}
			in.Username = v
		}
		if v, ok := f.String("", obj, "email", need); ok {
			if len(v) < 3 || len(v) > 254 {
				f.Add("/email", apierrors.ValidationFailed)
			}
			in.Email = v
		}
		if v, ok := f.String("", obj, "password", need); ok {
			if len(v) > 1024 {
				f.Add("/password", apierrors.ValidationFailed)
			}
			in.Password = secret.New(v)
		}
	}
	return in, f.Err()
}

// UpdateSetupStep implements PUT /api/setup/steps/{step} (D20, D33, D45,
// D49(3)).
func (h *Handlers) UpdateSetupStep(w http.ResponseWriter, r *http.Request, step openapi.SetupStepName) {
	if !h.setupGate(w, r) {
		return
	}
	s, ok := setup.ParseStep(string(step))
	if !ok {
		h.fail(w, r, problem.Validation(problem.Field("/step", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	in, err := parseStep(s, obj)
	if h.fail(w, r, err) {
		return
	}
	res, err := h.setup.UpdateStep(r.Context(), setupCookie(r), s, in)
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, http.StatusOK, stateJSON(res.State, res.Handover))
}

// CompleteSetup implements POST /api/setup/complete (D19, D20(10), D49(3)).
func (h *Handlers) CompleteSetup(w http.ResponseWriter, r *http.Request) {
	if !h.setupGate(w, r) {
		return
	}
	err := h.setup.Complete(r.Context(), setupCookie(r), clientAddr(r), r.UserAgent())
	if h.fail(w, r, err) {
		return
	}
	clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// GetMailDeliveryStatus implements GET /api/application/settings/mail/status
// (D45(10), SPEC-0008 D63) from mail.Delivery.Status (admin.settings.read).
func (h *Handlers) GetMailDeliveryStatus(w http.ResponseWriter, r *http.Request) {
	if h.delivery == nil || h.authz == nil {
		h.spec0012Unavailable(w, r)
		return
	}
	ctx := r.Context()
	err := h.authz.Check(ctx, authz.SubjectFrom(ctx), permissions.AdminSettingsRead, authz.Admin())
	if errors.Is(err, authz.ErrDenied) {
		err = problem.New(apierrors.Forbidden, "")
	}
	if h.fail(w, r, err) {
		return
	}
	st, err := h.delivery.Status(ctx)
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, http.StatusOK, MailStatusJSON(st))
}

// MailStatusJSON renders a mail.Status as MailDeliveryStatus.
func MailStatusJSON(st mail.Status) openapi.MailDeliveryStatus {
	out := openapi.MailDeliveryStatus{Failures: st.Failures}
	if st.PausedUntil != nil {
		t := st.PausedUntil.UTC()
		out.PausedUntil = &t
	}
	if st.FailedAt != nil {
		t := st.FailedAt.UTC()
		out.FailedAt = &t
	}
	if st.ErrorType != "" {
		t := st.ErrorType
		out.ErrorType = &t
	}
	if st.Stage != "" {
		stage := openapi.MailStage(st.Stage)
		out.Stage = &stage
	}
	if st.Code >= 100 && st.Code <= 599 {
		c := st.Code
		out.Code = &c
	}
	if st.Detail != "" {
		d := st.Detail
		if len(d) > 512 {
			// Cut on a rune boundary (N1).
			cut := 512
			for cut > 0 && !utf8.RuneStart(d[cut]) {
				cut--
			}
			d = d[:cut]
		}
		out.Detail = &d
	}
	return out
}

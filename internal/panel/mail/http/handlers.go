// Package http implements the mail REST contract of SPEC-0008: the
// synchronous test mail (D19).
package http

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
)

// TestMailLimit is the test mail limit per admin and hour (contract:
// "five per admin per hour").
const TestMailLimit = 5

// Handlers adapts validated HTTP requests to the mail delivery.
type Handlers struct {
	logger        *slog.Logger
	delivery      *mail.Delivery
	authz         *authz.Authorizer
	db            db.DBTX
	clock         clock.Clock
	notifications *mail.Notifications
}

// New returns the handler group. WithService binds its domain
// implementation.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the delivery, the authorizer and the rate-limit store
// at startup.
func (h *Handlers) WithService(d *mail.Delivery, az *authz.Authorizer, dbtx db.DBTX, clk clock.Clock) *Handlers {
	if clk == nil {
		clk = clock.System{}
	}
	h.delivery, h.authz, h.db, h.clock = d, az, dbtx, clk
	return h
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}

// TestMail sends the test template synchronously through the configured
// SMTP within 15 s (D19, admin.settings.manage). A failed send is 200 with
// ok = false and the mail_send_failed problem type; detail is the SMTP
// reply code and text or a fixed failure class, never credentials (S-13).
// Without an SMTP host and sender it answers 409 mail_not_configured.
func (h *Handlers) TestMail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sub := authz.SubjectFrom(ctx)
	err := h.authz.Check(ctx, sub, permissions.AdminSettingsManage, authz.Admin())
	if errors.Is(err, authz.ErrDenied) {
		err = problem.New(apierrors.Forbidden, "")
	}
	if h.fail(w, r, err) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "to")
	to, ok := f.String("", obj, "to", true)
	if ok && !mail.ValidAddress(to) {
		f.Add("/to", apierrors.ValidationFailed)
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	configured, err := h.delivery.Configured(ctx)
	if h.fail(w, r, err) {
		return
	}
	if !configured {
		h.fail(w, r, problem.New(apierrors.MailNotConfigured, ""))
		return
	}
	limiter, err := ratelimit.New(h.db, h.clock, "mail.test", TestMailLimit, time.Hour)
	if h.fail(w, r, err) {
		return
	}
	allowed, retry, err := limiter.Allow(ctx, sub.UserID)
	if h.fail(w, r, err) {
		return
	}
	if !allowed {
		h.fail(w, r, problem.RateLimited(retry))
		return
	}
	// SPEC-0013 D16: the test mail goes to the caller's chosen address,
	// so it is in the caller's language (account, Accept-Language, then
	// app.default_locale).
	locale, err := mail.RecipientLocale(ctx, h.db, h.delivery.Outbox.Prefs, h.delivery.Settings, sub.UserID, r.Header.Get("Accept-Language"))
	if h.fail(w, r, err) {
		return
	}
	res, err := h.delivery.SendTest(ctx, to, locale)
	if errors.Is(err, mail.ErrNotConfigured) {
		err = problem.New(apierrors.MailNotConfigured, "")
	}
	if h.fail(w, r, err) {
		return
	}
	out := openapi.MailTestResult{Ok: res.OK, Detail: res.Detail}
	if res.ErrorType != "" {
		t := res.ErrorType
		out.ErrorType = &t
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// WithNotifications binds the per-user server notification settings
// (SPEC-0008 D14, TASK-0072) at startup.
func (h *Handlers) WithNotifications(n *mail.Notifications) *Handlers {
	h.notifications = n
	return h
}

// GetNotificationSettings returns the caller's backup_finished toggles for
// the server (server.details.read; both off until set).
func (h *Handlers) GetNotificationSettings(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	out, err := h.notifications.Get(r.Context(), authz.SubjectFrom(r.Context()), server)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

// UpdateNotificationSettings replaces the caller's toggles for the server.
// Both fields are required booleans; the change records no activity event
// (SPEC-0008 D59, not_recorded).
func (h *Handlers) UpdateNotificationSettings(w http.ResponseWriter, r *http.Request, server openapi.ServerID) {
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "backup_finished_manual", "backup_finished_scheduled")
	var in openapi.NotificationSettings
	for _, field := range []struct {
		name string
		dst  *bool
	}{{"backup_finished_manual", &in.BackupFinishedManual}, {"backup_finished_scheduled", &in.BackupFinishedScheduled}} {
		v, ok := obj[field.name].(bool)
		if !ok {
			f.Add("/"+field.name, apierrors.ValidationFailed)
			continue
		}
		*field.dst = v
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	out, err := h.notifications.Update(r.Context(), authz.SubjectFrom(r.Context()), server, in)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

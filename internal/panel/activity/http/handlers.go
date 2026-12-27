// Package http implements the activity and settings REST contract of
// SPEC-0008 (D4, D20): server, account and admin activity and the instance
// settings store.
package http

import (
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
)

// Handlers adapts validated HTTP requests to the activity reader and the
// settings store.
type Handlers struct {
	logger   *slog.Logger
	reader   *activity.Reader
	settings *settings.Service
	authz    *authz.Authorizer
	now      func() time.Time
}

// New returns the handler group. WithService binds its domain implementation.
func New(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{logger: logger}
}

// WithService binds the activity reader, the settings store and the
// authorizer at startup.
func (h *Handlers) WithService(reader *activity.Reader, s *settings.Service, az *authz.Authorizer) *Handlers {
	h.reader, h.settings, h.authz = reader, s, az
	return h
}

// WithClock sets the clock of the sudo check of root_only settings (the
// auth service clock); nil is the wall clock.
func (h *Handlers) WithClock(now func() time.Time) *Handlers {
	h.now = now
	return h
}

func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	problem.Write(w, r, h.logger, err)
	return true
}

// ListServerActivity lists a server's activity in the D4 server projection.
func (h *Handlers) ListServerActivity(w http.ResponseWriter, r *http.Request, server openapi.ServerID, params openapi.ListServerActivityParams) {
	out, err := h.reader.Server(r.Context(), authz.SubjectFrom(r.Context()), server, activity.Query{Event: params.Event, Cursor: params.Cursor, Limit: params.Limit})
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

// ListAccountActivity lists the caller's own activity, filtered by event and,
// with admin.activity.ips, by IP.
func (h *Handlers) ListAccountActivity(w http.ResponseWriter, r *http.Request, params openapi.ListAccountActivityParams) {
	out, err := h.reader.Account(r.Context(), authz.SubjectFrom(r.Context()), activity.AccountQuery{
		Query: activity.Query{Event: params.Event, Cursor: params.Cursor, Limit: params.Limit}, IP: params.Ip,
	})
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

// ListAdminActivity is the audit log with filters (admin.audit.read).
func (h *Handlers) ListAdminActivity(w http.ResponseWriter, r *http.Request, params openapi.ListAdminActivityParams) {
	in := activity.AdminQuery{
		Query:   activity.Query{Event: params.Event, Cursor: params.Cursor, Limit: params.Limit},
		ActorID: params.ActorId, SubjectID: params.SubjectId, ServerID: params.ServerId, Since: params.Since, Until: params.Until,
	}
	if params.Scope != nil {
		s := string(*params.Scope)
		in.Scope = &s
	}
	if params.SubjectType != nil {
		s := string(*params.SubjectType)
		in.SubjectType = &s
	}
	out, err := h.reader.Admin(r.Context(), authz.SubjectFrom(r.Context()), in)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, out)
	}
}

func (h *Handlers) checkSettings(w http.ResponseWriter, r *http.Request) bool {
	return h.checkSettingsKey(w, r, permissions.AdminSettingsManage)
}

// checkSettingsKey checks p on the node-independent settings (getSettings
// reads with admin.settings.read, SPEC-0010 D2; TASK-0092).
func (h *Handlers) checkSettingsKey(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	err := h.authz.Check(r.Context(), authz.SubjectFrom(r.Context()), p, authz.Admin())
	if errors.Is(err, authz.ErrDenied) {
		err = problem.New(apierrors.Forbidden, "")
	}
	return !h.fail(w, r, err)
}

// setting is the wire form of Setting (PublicSetting or SecretSetting).
type setting struct {
	Key      string `json:"key"`
	Value    any    `json:"value"`
	HasValue bool   `json:"has_value"`
	Source   string `json:"source"`
	Locked   bool   `json:"locked"`
	Type     string `json:"type"`
	RootOnly bool   `json:"root_only,omitempty"`
}

type settingsList struct {
	Data []setting `json:"data"`
}

func render(list []settings.Value) settingsList {
	out := settingsList{Data: make([]setting, 0, len(list))}
	for _, v := range list {
		s := setting{Key: string(v.Key), HasValue: v.HasValue, Source: v.Source, Locked: v.Locked, Type: v.Definition.Type, RootOnly: v.Definition.RootOnly}
		if !v.Definition.Secret {
			s.Value = v.Value
		}
		out.Data = append(out.Data, s)
	}
	return out
}

// GetSettings returns every catalog key with its source and lock state;
// secret values are never returned (D20, S-13).
func (h *Handlers) GetSettings(w http.ResponseWriter, r *http.Request) {
	if !h.checkSettingsKey(w, r, permissions.AdminSettingsRead) {
		return
	}
	list, err := h.settings.List(r.Context(), nil)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, render(list))
	}
}

// ParseSettingsUpdate reads SettingsUpdate strictly: only "values", an
// object whose members are a value or null (clear the database override).
func ParseSettingsUpdate(obj jsonbody.Object) (map[string]settings.Change, error) {
	var f jsonbody.Fields
	f.Only("", obj, "values")
	values, ok := f.Object("", obj, "values")
	if err := f.Err(); err != nil {
		return nil, err
	}
	if !ok {
		return nil, problem.Validation(problem.Field("/values", apierrors.ValidationFailed))
	}
	changes := make(map[string]settings.Change, len(values))
	for k, v := range values {
		if v == nil {
			changes[k] = settings.Change{Clear: true}
			continue
		}
		changes[k] = settings.Change{Value: v}
	}
	return changes, nil
}

// checkRootOnly applies SPEC-0009 D49, D84, D87: a change of a key whose
// catalog entry is root_only (the auth trust settings, the SMTP connection)
// needs a human root admin's session in sudo mode, whatever the caller's
// admin.settings.manage. An API key (application keys included) is
// refused with root_session_required, a session of a non-root user too,
// and a root admin's session without a sudo ticket with sudo_required
// (the auth access matrix's auth_trust cell, auth.Admit). Unknown keys are
// left to the catalog validation.
func (h *Handlers) checkRootOnly(r *http.Request, changes map[string]settings.Change) error {
	rootOnly := false
	for k := range changes {
		if d, ok := gensettings.Describe(gensettings.Key(k)); ok && d.RootOnly {
			rootOnly = true
			break
		}
	}
	if !rootOnly {
		return nil
	}
	if _, key := auth.APIKeyFrom(r.Context()); key {
		return auth.ErrRootSessionRequired
	}
	sess, ok := auth.SessionFrom(r.Context())
	if !ok {
		return auth.ErrRootSessionRequired
	}
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	return auth.Admit(permissions.ClassAuthTrust, sess, now)
}

// checkIntegrations refuses every value the panel cannot act on yet, with one
// field error per key: settings.NotImplemented, and every integrations.* key
// (SPEC-0010 D56 to D60). Nothing checks the target URLs before TASK-0543
// implements the integrations, so no value may be stored earlier. Clearing a
// key is always possible: a secret that a newer version stored must not stay
// behind after a rollback. Only integrations.telemetry.enabled is refused with
// null too, also after TASK-0543 (D59): only enableTelemetry turns telemetry
// on, with the SHA-256 of the payload preview the admin saw, and only
// disableTelemetry turns it off.
func checkIntegrations(changes map[string]settings.Change) error {
	var refused []problem.FieldError
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		change, k := changes[key], gensettings.Key(key)
		notYet := strings.HasPrefix(key, "integrations.") || settings.NotImplemented(k, change.Value)
		if notYet && (!change.Clear || k == gensettings.IntegrationsTelemetryEnabled) {
			refused = append(refused, problem.Field("/values/"+key, apierrors.ValidationFailed))
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return problem.Validation(refused...)
}

// UpdateSettings updates unlocked keys, validated against the catalog, and
// records admin:settings.update with the changed key names only (D20).
func (h *Handlers) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	if !h.checkSettings(w, r) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	changes, err := ParseSettingsUpdate(obj)
	if h.fail(w, r, err) {
		return
	}
	if h.fail(w, r, h.checkRootOnly(r, changes)) {
		return
	}
	if h.fail(w, r, checkIntegrations(changes)) {
		return
	}
	sub := authz.SubjectFrom(r.Context())
	// SPEC-0009 D18: an API-key request records the key as the actor;
	// updated_by stays the key's user.
	base := genactivity.Event{
		Actor: activity.ActorOf(sub, false),
		IP:    authhttp.ClientIP(r), UserAgent: activity.UserAgent(r.UserAgent()),
	}
	list, err := h.settings.UpdateBy(r.Context(), base, sub.UserID, changes)
	if !h.fail(w, r, err) {
		jsonbody.Write(w, http.StatusOK, render(list))
	}
}

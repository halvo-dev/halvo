// Package http holds the REST handlers of the in-app notifications and
// banners (SPEC-0013 D13, D14, D31(2); TASK-0123). The generated router
// reaches them through servershttp.Handlers, which delegates here.
package http

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/notifications"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Handlers serves the seven SPEC-0013 operations of TASK-0123.
type Handlers struct {
	svc      *notifications.Service
	authz    *authz.Authorizer
	recorder genactivity.Recorder
	logger   *slog.Logger
}

// New returns the handlers.
func New(svc *notifications.Service, az *authz.Authorizer, rec genactivity.Recorder, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, authz: az, recorder: rec, logger: logger}
}

func (h *Handlers) write(w http.ResponseWriter, r *http.Request, err error) {
	problem.Write(w, r, h.logger, err)
}

// caller is the session's user; the access classes account_read and
// account_settings admit sessions only (no API key, D31(2)).
func (h *Handlers) caller(w http.ResponseWriter, r *http.Request) (authz.Subject, bool) {
	subj := authz.SubjectFrom(r.Context())
	if !subj.Authenticated() {
		h.write(w, r, problem.New(apierrors.Unauthorized, ""))
		return subj, false
	}
	if subj.Key != nil {
		h.write(w, r, problem.New(apierrors.ApiKeyNotAllowed, ""))
		return subj, false
	}
	return subj, true
}

func toTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func notificationJSON(n notifications.Notification) openapi.Notification {
	params := openapi.NotificationParams(n.Params)
	if params == nil {
		params = openapi.NotificationParams{}
	}
	return openapi.Notification{Id: n.ID, Kind: openapi.NotificationKind(n.Kind), Params: params, Link: n.Link,
		CreatedAt: n.CreatedAt.UTC(), ReadAt: toTime(n.ReadAt)}
}

// ListNotifications implements GET /api/client/notifications.
func (h *Handlers) ListNotifications(w http.ResponseWriter, r *http.Request, params openapi.ListNotificationsParams) {
	subj, ok := h.caller(w, r)
	if !ok {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Notification)
	if err != nil {
		h.write(w, r, err)
		return
	}
	unread := params.Unread != nil && *params.Unread
	p, err := h.svc.List(r.Context(), subj, after, limit, unread)
	if err != nil {
		h.write(w, r, err)
		return
	}
	out := openapi.NotificationList{Data: make([]openapi.Notification, 0, len(p.Items)), UnreadCount: p.UnreadCount}
	for _, n := range p.Items {
		out.Data = append(out.Data, notificationJSON(n))
	}
	if p.NextCursor != "" {
		out.NextCursor = page.Cursor(p.NextCursor)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ParseReadRequest reads a NotificationReadRequest strictly: 1–100 unique
// notification IDs.
func ParseReadRequest(obj jsonbody.Object) ([]string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "ids")
	raw, present := obj["ids"]
	list, isList := raw.([]any)
	if !present || !isList || len(list) < 1 || len(list) > notifications.MaxReadIDs {
		f.Add("/ids", apierrors.ValidationFailed)
		return nil, f.Err()
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for i, v := range list {
		id, isString := v.(string)
		if !isString || !ids.Valid(ids.Notification, id) || seen[id] {
			f.Add("/ids/"+itoa(i), apierrors.ValidationFailed)
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, f.Err()
}

// MarkNotificationsRead implements POST /api/client/notifications/read
// (body limit 8 KiB; not recorded).
func (h *Handlers) MarkNotificationsRead(w http.ResponseWriter, r *http.Request) {
	subj, ok := h.caller(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, notifications.ReadBodyLimit)
	obj, err := jsonbody.Read(r)
	if err != nil {
		h.write(w, r, err)
		return
	}
	list, err := ParseReadRequest(obj)
	if err != nil {
		h.write(w, r, err)
		return
	}
	if err := h.svc.MarkRead(r.Context(), subj.UserID, list); err != nil {
		h.write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// MarkAllNotificationsRead implements POST /api/client/notifications/read-all
// (not recorded).
func (h *Handlers) MarkAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	subj, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.svc.MarkAllRead(r.Context(), subj.UserID); err != nil {
		h.write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func bannerJSON(b notifications.Banner) openapi.Banner {
	out := openapi.Banner{Id: b.ID, Source: openapi.BannerSource(b.Source), Severity: openapi.BannerSeverity(b.Severity),
		Params: openapi.NotificationParams(b.Params), Link: b.Link, Dismissible: b.Dismissible, StartsAt: toTime(b.StartsAt), EndsAt: toTime(b.EndsAt)}
	if out.Params == nil {
		out.Params = openapi.NotificationParams{}
	}
	if b.Kind != nil {
		k := openapi.SystemBannerKind(*b.Kind)
		out.Kind = &k
	}
	if b.Text != nil {
		out.Text = &openapi.BannerTexts{En: b.Text.EN, De: b.Text.DE}
	}
	return out
}

// ListBanners implements GET /api/client/banners.
func (h *Handlers) ListBanners(w http.ResponseWriter, r *http.Request) {
	subj, ok := h.caller(w, r)
	if !ok {
		return
	}
	list, err := h.svc.Banners(r.Context(), subj)
	if err != nil {
		h.write(w, r, err)
		return
	}
	out := openapi.BannerList{Data: make([]openapi.Banner, 0, len(list))}
	for _, b := range list {
		out.Data = append(out.Data, bannerJSON(b))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

var bannerID = regexp.MustCompile(`^(bnr_[0-9a-z]{26}|system-[a-z_]{1,32}(-[a-z]{2,5}_[0-9a-z]{26})?)$`)

// DismissBanner implements POST /api/client/banners/{banner_id}/dismiss
// (not recorded).
func (h *Handlers) DismissBanner(w http.ResponseWriter, r *http.Request, id openapi.BannerID) {
	subj, ok := h.caller(w, r)
	if !ok {
		return
	}
	if len(id) < 8 || len(id) > notifications.MaxDismissalBytes || !bannerID.MatchString(id) {
		h.write(w, r, problem.Validation(problem.Field("/banner_id", apierrors.ValidationFailed)))
		return
	}
	if err := h.svc.Dismiss(r.Context(), subj, id); err != nil {
		h.write(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkAdmin decides a node-independent admin permission (403 otherwise).
func (h *Handlers) checkAdmin(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	err := h.authz.CheckAdminNode(r.Context(), authz.SubjectFrom(r.Context()), p, "")
	if errors.Is(err, authz.ErrDenied) || errors.Is(err, authz.ErrOtherNode) {
		err = problem.New(apierrors.Forbidden, "")
	}
	if err != nil {
		h.write(w, r, err)
		return false
	}
	return true
}

func adminBannerListJSON(list []notifications.AdminBanner) openapi.AdminBannerList {
	out := openapi.AdminBannerList{Data: make([]openapi.AdminBanner, 0, len(list))}
	for _, b := range list {
		out.Data = append(out.Data, openapi.AdminBanner{Id: b.ID, Text: openapi.BannerTexts{En: b.Text.EN, De: b.Text.DE},
			Severity: openapi.BannerSeverity(b.Severity), Audience: openapi.BannerAudience(b.Audience),
			StartsAt: toTime(b.StartsAt), EndsAt: toTime(b.EndsAt), UpdatedAt: b.UpdatedAt.UTC()})
	}
	return out
}

// GetAdminBanners implements GET /api/application/settings/banners
// (admin.settings.read).
func (h *Handlers) GetAdminBanners(w http.ResponseWriter, r *http.Request) {
	if !h.checkAdmin(w, r, permissions.AdminSettingsRead) {
		return
	}
	list, err := h.svc.AdminBanners(r.Context(), nil)
	if err != nil {
		h.write(w, r, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminBannerListJSON(list))
}

// nullableTime reads a required member that is an RFC 3339 date-time or
// null.
func nullableTime(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *time.Time {
	v, present := obj[name]
	if !present {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
		return nil
	}
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if !ok || err != nil {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
		return nil
	}
	// timestamptz keeps microseconds (review F5): a repeated list compares
	// equal and the response matches what a later read returns.
	t = t.UTC().Truncate(time.Microsecond)
	return &t
}

// ParseAdminBanners reads an AdminBannersUpdate strictly.
func ParseAdminBanners(obj jsonbody.Object) ([]notifications.AdminBannerInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "banners")
	raw, present := obj["banners"]
	list, isList := raw.([]any)
	if !present || !isList || len(list) > notifications.MaxAdminBanners {
		f.Add("/banners", apierrors.ValidationFailed)
		return nil, f.Err()
	}
	out := make([]notifications.AdminBannerInput, 0, len(list))
	for i, v := range list {
		p := "/banners/" + itoa(i)
		o, isObject := v.(jsonbody.Object)
		if !isObject {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		f.Only(p, o, "id", "text", "severity", "audience", "starts_at", "ends_at")
		var in notifications.AdminBannerInput
		if _, has := o["id"]; has {
			if id, ok := f.String(p, o, "id", true); ok {
				in.ID = id
				if !ids.Valid(ids.Banner, id) {
					f.Add(p+"/id", apierrors.ValidationFailed)
				}
			}
		}
		if t, ok := f.Object(p, o, "text"); ok {
			f.Only(p+"/text", t, "en", "de")
			in.Text.EN, _ = f.String(p+"/text", t, "en", true)
			in.Text.DE, _ = f.String(p+"/text", t, "de", true)
		}
		in.Severity, _ = f.String(p, o, "severity", true)
		in.Audience, _ = f.String(p, o, "audience", true)
		in.StartsAt = nullableTime(&f, p, o, "starts_at")
		in.EndsAt = nullableTime(&f, p, o, "ends_at")
		out = append(out, in)
	}
	return out, f.Err()
}

// UpdateAdminBanners implements PUT /api/application/settings/banners
// (admin.settings.manage; records admin:settings.update with changed
// [banners], D30(1)).
func (h *Handlers) UpdateAdminBanners(w http.ResponseWriter, r *http.Request) {
	if !h.checkAdmin(w, r, permissions.AdminSettingsManage) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, notifications.BannersBodyLimit)
	obj, err := jsonbody.Read(r)
	if err != nil {
		h.write(w, r, err)
		return
	}
	in, err := ParseAdminBanners(obj)
	if err != nil {
		h.write(w, r, err)
		return
	}
	list, err := h.svc.ReplaceAdminBanners(r.Context(), h.recorder, h.event(r), in)
	if err != nil {
		h.write(w, r, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, adminBannerListJSON(list))
}

// event is the base of the admin:settings.update event: the request's
// actor (its key or user), IP and user agent.
func (h *Handlers) event(r *http.Request) genactivity.Event {
	sub := authz.SubjectFrom(r.Context())
	actor := genactivity.Actor{Kind: genactivity.UserActor, ID: sub.UserID}
	if sub.Key != nil {
		actor = genactivity.Actor{Kind: genactivity.APIKeyActor, ID: sub.Key.ID()}
	}
	return genactivity.Event{Actor: actor, IP: authhttp.ClientIP(r), UserAgent: activity.UserAgent(r.UserAgent())}
}

func itoa(i int) string {
	const digits = "0123456789"
	if i < 10 {
		return digits[i : i+1]
	}
	return itoa(i/10) + digits[i%10:i%10+1]
}

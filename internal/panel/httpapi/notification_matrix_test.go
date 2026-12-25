package httpapi_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	servershttp "github.com/halvo/halvo/internal/panel/servers/http"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0013 (TASK-0123): the matrix requests of the notification and
// banner operations. A dismissible admin banner for everyone is seeded
// once per world, so dismissBanner succeeds for every caller (again is a
// no-op); every updateAdminBanners call keeps it and replaces a second
// banner with a fresh one, so each call changes the list and records
// admin:settings.update (SPEC-0008 D56).

// task0123Operations are the SPEC-0013 operations TASK-0123 implements
// (removed from spec0013StubbedOperations).
var task0123Operations = []string{"dismissBanner", "getAdminBanners", "listBanners", "listNotifications",
	"markAllNotificationsRead", "markNotificationsRead", "updateAdminBanners"}

var (
	task0123Mu      sync.Mutex
	task0123Banner  = map[*world]string{}
	task0123Counter = map[*world]int{}
)

func (w *world) task0123Banner() string {
	task0123Mu.Lock()
	defer task0123Mu.Unlock()
	if id, ok := task0123Banner[w]; ok {
		return id
	}
	id := ids.New(ids.Banner)
	w.exec(`INSERT INTO notifications.banners (id, position, text_en, text_de, severity, audience, updated_at)
		VALUES ($1, 0, 'Matrix banner', 'Matrix-Banner', 'info', 'all', now())`, id)
	task0123Banner[w] = id
	return id
}

func (w *world) task0123Next() int {
	task0123Mu.Lock()
	defer task0123Mu.Unlock()
	task0123Counter[w]++
	return task0123Counter[w]
}

func (w *world) notificationRequests() map[string]func(string, paneltest.User) paneltest.Request {
	banner := w.task0123Banner()
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listNotifications": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/notifications?unread=true", Cookie: c}
		},
		"markNotificationsRead": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read", Cookie: c,
				Body: map[string]any{"ids": []string{ids.New(ids.Notification)}}}
		},
		"markAllNotificationsRead": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/notifications/read-all", Cookie: c}
		},
		"listBanners": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/banners", Cookie: c}
		},
		"dismissBanner": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/client/banners/" + banner + "/dismiss", Cookie: c}
		},
		"getAdminBanners": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings/banners", Cookie: c}
		},
		"updateAdminBanners": func(c string, _ paneltest.User) paneltest.Request {
			n := w.task0123Next()
			keep := map[string]any{"id": banner, "text": map[string]any{"en": "Matrix banner", "de": "Matrix-Banner"},
				"severity": "info", "audience": "all", "starts_at": nil, "ends_at": nil}
			fresh := map[string]any{"text": map[string]any{"en": fmt.Sprintf("Maintenance %d", n), "de": fmt.Sprintf("Wartung %d", n)},
				"severity": "warning", "audience": "admins", "starts_at": nil, "ends_at": nil}
			return paneltest.Request{Method: http.MethodPut, Path: "/api/application/settings/banners", Cookie: c,
				Body: map[string]any{"banners": []any{keep, fresh}}}
		},
	}
}

// SPEC-0013 AC-01 (TASK-0120, TASK-0123): the seven stubs are replaced by
// methods of servershttp.Handlers that delegate to the notification
// handlers.
// AC: SPEC-0013 AC-01
func TestTask0123OperationsAreMethods(t *testing.T) {
	t.Parallel()
	h := reflect.ValueOf(servershttp.New(nil, nil, nil))
	for _, id := range task0123Operations {
		if !h.MethodByName(strings.ToUpper(id[:1]) + id[1:]).IsValid() {
			t.Errorf("%s: implemented by TASK-0123, but no method", id)
		}
	}
}

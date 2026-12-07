package httpapi_test

import (
	"net/http"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// activityRequests are the SPEC-0008 activity and settings operations of
// TASK-0068 (D4, D20) in the permission matrix.
func (w *world) activityRequests() map[string]func(string, paneltest.User) paneltest.Request {
	return map[string]func(string, paneltest.User) paneltest.Request{
		"listServerActivity": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.serverID + "/activity?limit=5", Cookie: c}
		},
		"listAccountActivity": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/client/account/activity", Cookie: c}
		},
		"listAdminActivity": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/activity?scope=admin", Cookie: c}
		},
		"getSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/settings", Cookie: c}
		},
		"updateSettings": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: c,
				Body: map[string]any{"values": map[string]any{"activity.retention_days": 120}}}
		},
	}
}

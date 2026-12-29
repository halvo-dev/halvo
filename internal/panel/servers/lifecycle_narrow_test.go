package servers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// withoutRead is the M1 grant model without admin.servers.read: a
// principal that holds the admin write keys only (SPEC-0005 AC-51).
type withoutRead struct{}

func (withoutRead) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	return slices.DeleteFunc(held, func(p permissions.Permission) bool { return p == permissions.AdminServersRead }), err
}

// SPEC-0005 AC-51 (D53, D56): every lifecycle mutation answers its narrow
// schema; a principal with the write key but without admin.servers.read
// gets the narrow result and nothing more (getAdminServer is 403); no
// mutation response carries a hidden variable value.
// AC: SPEC-0005 AC-51
func TestNarrowResults(t *testing.T) {
	t.Parallel()
	w := &lw{aw: &aw{rw: newRW(t, paneltest.System(), paneltest.Options{Grants: withoutRead{}})}}
	w.owner, w.ownerSession = w.user("owner")
	egg := w.p.CreateEgg(w.root, startupEgg()).ID
	w.mustAllocs("203.0.113.9", "25565")
	a := w.alloc("203.0.113.9", 25565)
	srv := w.mustCreateWith(explicit(a), map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "skip_install": true,
		"variables": []map[string]any{{"env_name": "SECRET_TOKEN", "value": hiddenMarker}}})
	wantStatus(t, "getAdminServer without admin.servers.read", w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil), http.StatusForbidden, "forbidden")

	type call struct {
		name, cookie, method, path string
		body                       any
		status                     int
		keys                       []string
	}
	calls := []call{
		{"details", w.admin, http.MethodPatch, w.adminPath(srv, "/details"), map[string]any{"name": "n", "description": "d"}, http.StatusOK,
			[]string{"id", "name", "description", "external_id", "owner_id", "crash_policy", "crash_policy_sources", "oom_killer", "timezone", "autostart"}},
		{"admin startup", w.admin, http.MethodPatch, w.adminPath(srv, "/startup"), nil, http.StatusOK,
			// SPEC-0013 D1 (TASK-0123): the result names the network mode.
			[]string{"generation", "egg_id", "image_label", "custom_image", "startup_label", "startup_command", "skip_install", "reinstall_command_id", "network_mode", "network_name"}},
		{"admin build", w.admin, http.MethodPatch, w.adminPath(srv, "/allocations"), nil, http.StatusOK,
			[]string{"generation", "allocations", "allocation_limit", "force_outgoing_ip"}},
		{"client startup", w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"), map[string]any{"variables": map[string]string{"MOTD": "m"}}, http.StatusOK,
			[]string{"generation", "image_label"}},
		{"client settings", w.ownerSession, http.MethodPatch, w.clientPath(srv, "/settings"), map[string]any{"name": "c"}, http.StatusOK,
			[]string{"name", "description"}},
		{"client reinstall", w.ownerSession, http.MethodPost, w.clientPath(srv, "/reinstall"), nil, http.StatusAccepted, []string{"command_id"}},
		{"install state", w.admin, http.MethodPost, w.adminPath(srv, "/install-state"), map[string]any{"installed": true}, http.StatusOK,
			[]string{"install_state", "install_error_type"}},
		{"restart", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "restart"}, http.StatusAccepted, []string{"command_id"}},
		{"kill", w.ownerSession, http.MethodPost, w.clientPath(srv, "/power"), map[string]string{"action": "kill"}, http.StatusAccepted, []string{"command_id"}},
		{"suspend", w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": true}, http.StatusOK,
			[]string{"suspended", "generation", "stop_command_id"}},
		{"unsuspend", w.admin, http.MethodPost, w.adminPath(srv, "/suspension"), map[string]any{"suspended": false}, http.StatusOK,
			[]string{"suspended", "generation", "stop_command_id"}},
		{"delete", w.admin, http.MethodDelete, w.adminPath(srv, "?force=false"), nil, http.StatusAccepted, []string{"command_id"}},
	}
	for _, c := range calls {
		body := c.body
		switch c.name {
		case "admin startup":
			body = map[string]any{"expected_generation": w.config(srv), "variables": map[string]string{"SECRET_TOKEN": "rotated-" + hiddenMarker}}
		case "admin build":
			body = map[string]any{"expected_generation": w.config(srv), "add_ids": []string{}, "remove_ids": []string{}}
		case "client reinstall", "restart", "install state":
			w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", srv)
		}
		res := w.do(c.cookie, c.method, c.path, body)
		okStatus(t, c.name, res, c.status)
		wantJSONKeys(t, c.name, res, c.keys...)
		noHidden(t, c.name, res, hiddenMarker)
	}
}

// SPEC-0005 D24 at create: description and external ID are stored and the
// external ID stays unique (409 /external_id).
func TestCreateWithDetails(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(map[string]any{"description": "Main network", "external_id": "whmcs-1"})
	if s := w.server(srv); s["description"] != "Main network" {
		t.Fatalf("description at create: %v", s["description"])
	}
	var admin struct {
		ExternalID *string `json:"external_id"`
	}
	w.do(w.admin, http.MethodGet, w.adminPath(srv, ""), nil).JSON(t, &admin)
	if str(admin.ExternalID) != "whmcs-1" {
		t.Fatalf("external_id at create: %v", admin.ExternalID)
	}
	res := w.createWith(nil, map[string]any{"owner_id": w.owner.ID, "external_id": "whmcs-1"})
	wantStatus(t, "taken at create", res, http.StatusConflict, "conflict")
	wantPointer(t, res, "/external_id")
	wantPointer(t, w.createWith(nil, map[string]any{"external_id": "white space"}), "/external_id")
}

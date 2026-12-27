package httpapi_test

import (
	"context"
	"net/http"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0545Requests are the matrix requests of the admin actions on another
// user's preferences, keys, identities, reset mail and servers (TASK-0545,
// TASK-0666).
// They act on a user of their own with one offline server, so that a suspension
// of all its servers leaves the matrix server alone. Every request that can
// change something does, and the ones that need it run on a session in sudo mode.
//
// Task: TASK-0545 AC-01, TASK-0666 AC-02
func (w *world) task0545Requests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	target := w.p.CreateUser("accesstarget", false)
	serverID, _ := w.p.CreateServer(w.p.Login(w.root), w.nodeID, target.ID)
	w.exec("UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1", serverID)
	base := "/api/application/users/" + target.ID
	sudo := func(u paneltest.User) string {
		w.resetRates() // The limits of the reset mail have their own tests.
		return w.mfaSudo(u)
	}
	timezones, n := []string{"Europe/Berlin", "America/New_York"}, 0
	return map[string]func(string, paneltest.User) paneltest.Request{
		"updateAdminUserPreferences": func(c string, _ paneltest.User) paneltest.Request {
			n++
			return paneltest.Request{Method: http.MethodPatch, Path: base + "/preferences", Cookie: c,
				Body: map[string]any{"timezone": timezones[n%len(timezones)]}}
		},
		"listAdminUserApiKeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base + "/api-keys", Cookie: c}
		},
		"deleteAdminUserApiKey": func(_ string, u paneltest.User) paneltest.Request {
			id := ids.New(ids.Key)
			w.exec(`INSERT INTO auth.api_keys (id, kind, user_id, prefix, key_sha256, description, created_at)
				VALUES ($1, 'account', $2, translate(substr(md5($1), 1, 8), '0189', 'wxyz'), sha256(convert_to($1, 'UTF8')), 'matrix', now())`, id, target.ID)
			return paneltest.Request{Method: http.MethodDelete, Path: base + "/api-keys/" + id, Cookie: sudo(u)}
		},
		"listAdminUserSshKeys": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base + "/ssh-keys", Cookie: c}
		},
		"deleteAdminUserSshKey": func(_ string, u paneltest.User) paneltest.Request {
			id := ids.New(ids.SSHKey)
			w.exec(`INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
				VALUES ($1, $2, 'matrix', 'ssh-ed25519', convert_to($1, 'UTF8'), 'SHA256:' || rtrim(encode(sha256(convert_to($1, 'UTF8')), 'base64'), '='), now())`,
				id, target.ID)
			return paneltest.Request{Method: http.MethodDelete, Path: base + "/ssh-keys/" + id, Cookie: sudo(u)}
		},
		"listAdminUserIdentities": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base + "/identities", Cookie: c}
		},
		"unlinkAdminUserIdentity": func(_ string, u paneltest.User) paneltest.Request {
			w.exec("DELETE FROM auth.identities WHERE user_id = $1", target.ID)
			w.linkIdentity(target.ID, w.idpLogin)
			return paneltest.Request{Method: http.MethodDelete, Path: base + "/identities/" + w.idpLogin, Cookie: sudo(u)}
		},
		"sendAdminUserPasswordReset": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: base + "/password-reset", Cookie: sudo(u)}
		},
		"setAdminUserServersSuspension": func(_ string, u paneltest.User) paneltest.Request {
			var suspended bool
			if err := w.p.Pool.QueryRow(ctx, "SELECT suspended_at IS NOT NULL FROM servers.servers WHERE id = $1", serverID).Scan(&suspended); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPut, Path: base + "/servers/suspension", Cookie: sudo(u),
				Body: map[string]any{"suspended": !suspended}}
		},
	}
}

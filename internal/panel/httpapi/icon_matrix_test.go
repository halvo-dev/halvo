package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/icon/icontest"
)

// matrixWeb is what the matrix fetches: a picture at /icon.png, an egg
// everywhere else.
func matrixWeb(t *testing.T) http.Handler {
	t.Helper()
	pic := icontest.PNG(t, icontest.Solid(32, 32, icontest.Red))
	canon, _ := format.Canonical(format.TestServer())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/icon.png" {
			_, _ = w.Write(pic)
			return
		}
		if r.URL.Path == "/paste" {
			_, _ = w.Write([]byte(`{"url":"https://example.com/p/1"}`))
			return
		}
		_, _ = w.Write(canon)
	})
}

// iconRequests are the server and egg icon operations (TASK-0571). Each row
// starts with both icons set, so that the reads find one and every delete
// removes one.
func (w *world) iconRequests() map[string]func(string, paneltest.User) paneltest.Request {
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	add := func(id, method, path string, body any) {
		requests[id] = func(cookie string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			w.exec(`INSERT INTO eggs.egg_icons (egg_id, png, sha256, width, height, updated_at)
				VALUES ($1, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, now()) ON CONFLICT DO NOTHING`, w.eggID)
			w.exec(`INSERT INTO servers.server_icons (server_id, png, sha256, width, height, updated_at)
				VALUES ($1, '\x0102030405060708', decode(repeat('00', 32), 'hex'), 1, 1, now()) ON CONFLICT DO NOTHING`, w.serverID)
			return paneltest.Request{Method: method, Path: path, Cookie: cookie, Body: body}
		}
	}
	for name, path := range map[string]string{"EggIcon": "/api/application/eggs/" + w.eggID + "/icon", "ServerIcon": "/api/client/servers/" + w.serverID + "/icon"} {
		add("get"+name, http.MethodGet, path+"?v=1", nil)
		add("upload"+name, http.MethodPut, path, icontest.WebP(32, 32))
		add("delete"+name, http.MethodDelete, path, nil)
		add("fetch"+name, http.MethodPost, path+"/fetch", map[string]any{"url": "https://example.com/icon.png"})
	}
	return requests
}

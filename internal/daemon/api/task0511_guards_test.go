package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// No backup download session exists yet, and a file session never opens the
// backup route: every request gets the uniform refusal (SPEC-0014 D61).
//
// Task: TASK-0511 AC-03 AC-05
func TestTASK0511BackupSessionRouteRefusesEverySession(t *testing.T) {
	h := newFilesHarness(t)
	h.write("a.txt", "aaaa")
	location, cookie := h.exchange(t, "a.txt")
	sessionID := location[strings.LastIndex(location, "/")+1:]
	route := "/api/servers/" + h.serverID + "/backups/" + ids.New(ids.Backup) + "/download-sessions/"
	for name, c := range map[string]struct {
		session string
		cookie  *http.Cookie
	}{
		"no cookie":        {ids.New(ids.DownloadSession), nil},
		"foreign cookie":   {ids.New(ids.DownloadSession), cookie},
		"own file session": {sessionID, cookie},
	} {
		res, body := h.session(t, http.MethodGet, route+c.session, c.cookie)
		invalidSession(t, name, res, body)
		if res, _ := h.session(t, http.MethodHead, route+c.session, c.cookie); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: HEAD %d, want 404", name, res.StatusCode)
		}
	}
	if res, body := h.session(t, http.MethodGet, location, cookie); res.StatusCode != http.StatusOK || string(body) != "aaaa" {
		t.Errorf("the file session broke: %d %s", res.StatusCode, body)
	}
}

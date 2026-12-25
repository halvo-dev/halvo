package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// The shapes TASK-0511 adds to the File API are refused, never run as
// something else, until TASK-0576 implements them (SPEC-0003 D57, D58).
//
// Task: TASK-0511 AC-03
func TestTASK0511ArchiveShapesFailClosed(t *testing.T) {
	h := newFilesHarness(t)
	h.write("z.zip", string(zipBytes(t)))
	h.write("a.txt", "aaaa")
	h.reconcile()
	for _, c := range []struct{ name, path, body, pointer string }{
		{"merge", "/extractions", `{"path":"z.zip","destination":"out","mode":"merge"}`, "/mode"},
		{"unknown mode", "/extractions", `{"path":"z.zip","destination":"out","mode":"replace"}`, "/mode"},
		{"tar.bz2", "/archives", `{"paths":["a.txt"],"destination":"a.tar.bz2","format":"tar.bz2"}`, "/format"},
		{"tar.xz", "/archives", `{"paths":["a.txt"],"destination":"a.tar.xz","format":"tar.xz"}`, "/format"},
	} {
		res, body := h.do(http.MethodPost, c.path, writeToken(h), strings.NewReader(c.body))
		if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), `"`+c.pointer+`"`) {
			t.Errorf("%s: %d %s, want 422 for %s", c.name, res.StatusCode, body, c.pointer)
		}
	}
	if res, body := h.do(http.MethodPost, "/extractions", writeToken(h), strings.NewReader(`{"path":"z.zip","destination":"out","mode":"new"}`)); res.StatusCode != http.StatusAccepted {
		t.Errorf("mode new: %d %s, want 202 as without a mode", res.StatusCode, body)
	}
}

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

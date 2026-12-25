package httpapi_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/permissions"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// SPEC-0012 (TASK-0114): the matrix requests of the five update operations.
// The world gets a stored, fresh channel index and manifest of 1.2.0 signed
// with paneltest.ReleaseKey (the test panels run 1.1.0), and one finished
// panel run to read. startPanelUpdate and startNodeUpdates run in a fresh
// sudo session of the caller and record their event; their after hooks
// finish the open runs (and remove request.json), so every call starts
// anew. checkForUpdates clears the per-instance limit first (one per
// minute on the manual clock).

func (w *world) seedUpdates() string {
	ctx := context.Background()
	now := w.p.Clock.Now()
	m := releasetest.Marshal(releasetest.Manifest("1.2.0", "stable", []byte("matrix deb")))
	idx := releasetest.Marshal(releasetest.Index("stable", "1.2.0", now.Add(-time.Hour), 30*24*time.Hour, map[string][]byte{"1.2.0": m}))
	w.exec(`INSERT INTO updates.index_state (channel, state, checked_at, issued_at, expires_at, index_json, index_sigs, manifest_json, manifest_sigs)
		VALUES ('stable', 'fresh', $1, $2, $3, $4, $5, $6, $7) ON CONFLICT (singleton) DO NOTHING`,
		now, now.Add(-time.Hour), now.Add(30*24*time.Hour-time.Hour), idx, paneltest.ReleaseKey.Sign(idx), m, paneltest.ReleaseKey.Sign(m))
	run := ids.New(ids.UpdateRun)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO updates.runs (id, target, from_version, to_version, channel, state, created_at, updated_at, finished_at)
		VALUES ($1, 'panel', '1.0.0', '1.1.0', 'stable', 'succeeded', $2, $2, $2)`, run, now); err != nil {
		w.p.T.Fatal(err)
	}
	return run
}

// finishUpdateRuns ends every open run and removes the request, as the
// helper and the panel's import would.
func (w *world) finishUpdateRuns(paneltest.User) {
	w.exec(`UPDATE updates.runs SET state = 'failed', error_code = 'internal', finished_at = updated_at WHERE state IN ('requested', 'running')`)
	_ = os.Remove(filepath.Join(w.p.App.Updates.Paths.RequestDir, updates.RequestFile))
}

func (w *world) updateRequests() map[string]func(string, paneltest.User) paneltest.Request {
	run := w.seedUpdates()
	if w.after == nil {
		w.after = map[string]func(paneltest.User){}
	}
	w.after["startPanelUpdate"] = w.finishUpdateRuns
	w.after["startNodeUpdates"] = w.finishUpdateRuns
	sudo := func(u paneltest.User) string {
		w.resetRates()
		return w.mfaSudo(u)
	}
	base := "/api/application/updates"
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getUpdates": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base, Cookie: c}
		},
		"checkForUpdates": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: base + "/check", Cookie: c}
		},
		"startPanelUpdate": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: base + "/panel", Cookie: sudo(u), Body: map[string]any{"version": "1.2.0"}}
		},
		"startNodeUpdates": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: base + "/nodes", Cookie: sudo(u),
				Body: map[string]any{"node_ids": []string{w.nodeID}, "version": "1.2.0"}}
		},
		"getUpdateRun": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: base + "/runs/" + run, Cookie: c}
		},
	}
}

// Review F12(1): the maintenance gate applies to every classed operation,
// so every generated operation must have a class (an unclassed one would
// stay up during maintenance).
func TestEveryOperationHasAnAccessClass(t *testing.T) {
	t.Parallel()
	for _, r := range permissions.Rules() {
		if _, ok := permissions.OperationClass(r.OperationID); !ok {
			t.Errorf("%s has no access class", r.OperationID)
		}
	}
}

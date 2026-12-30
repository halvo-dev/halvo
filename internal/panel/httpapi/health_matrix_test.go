package httpapi_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/admin/health"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// logDay writes the panel log of a day unless there is one.
func (w *world) logDay(date string) {
	path := filepath.Join(w.p.LogFiles.Dir(), "panel-"+date+".jsonl")
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.WriteFile(path, []byte(`{"level":"INFO","msg":"matrix"}`+"\n"), 0o600); err != nil {
		w.p.T.Fatal(err)
	}
}

// healthLogRequests are the SPEC-0010 health, log and dashboard operations
// (TASK-0093): the probe carries a freshly rotated token over fresh ok
// results (so every caller gets 200), the log reads use a past day's file
// and the delete a day written right before it; the rate counters are
// cleared before the limited operations (their limits have their own tests
// in internal/panel/admin/http). The token rotation runs on a sudo session
// of the caller (auth_trust: only the root admin passes).
func (w *world) healthLogRequests() map[string]func(string, paneltest.User) paneltest.Request {
	day := func(back int) string { return w.p.Clock.Now().UTC().AddDate(0, 0, -back).Format("2006-01-02") }
	ensure := w.logDay
	get := func(path string) func(string, paneltest.User) paneltest.Request {
		return func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: path, Cookie: c}
		}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getAdminHealth":     get("/api/application/health"),
		"getHealthLive":      get("/health/live"),
		"listPanelLogs":      get("/api/application/logs"),
		"getAdminDashboard":  get("/api/application/dashboard"),
		"getClientDashboard": get("/api/client/dashboard"),
		"refreshAdminHealth": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/refresh", Cookie: c}
		},
		"rotateHealthToken": func(_ string, u paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/health/token", Cookie: w.mfaSudo(u)}
		},
		"getHealthProbe": func(c string, _ paneltest.User) paneltest.Request {
			w.resetRates()
			ctx := context.Background()
			var token string
			if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `DELETE FROM platform.health_results`); err != nil {
					return err
				}
				for _, id := range health.Order {
					if _, err := tx.Exec(ctx, `INSERT INTO platform.health_results (check_id, status, message_key, checked_at) VALUES ($1, 'ok', $2, $3)`,
						id, "health."+id+".ok", w.p.Clock.Now().Add(-time.Second)); err != nil {
						return err
					}
				}
				tok, err := health.RotateTokenTx(ctx, tx, w.p.Clock.Now())
				token = tok.Reveal()
				return err
			}); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodGet, Path: "/health", Cookie: c, Headers: map[string]string{"X-Halvo-Health-Token": token}}
		},
		"getPanelLogPage": func(c string, _ paneltest.User) paneltest.Request {
			ensure(day(1))
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/logs/" + day(1) + "?level=info", Cookie: c}
		},
		"downloadPanelLog": func(c string, _ paneltest.User) paneltest.Request {
			ensure(day(1))
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/logs/" + day(1) + "/download", Cookie: c}
		},
		"deletePanelLog": func(c string, _ paneltest.User) paneltest.Request {
			ensure(day(2))
			return paneltest.Request{Method: http.MethodDelete, Path: "/api/application/logs/" + day(2), Cookie: c}
		},
	}
}

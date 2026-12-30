package httpapi_test

import (
	"context"
	"net/http"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

func init() {
	// The matrix node has no diagnostics bundle.
	admittedNodeOperations["getNodeDiagnosticsUploadPreview"] = "404"
	admittedNodeOperations["uploadNodeDiagnostics"] = "404"
	matrixNoOp["uploadNodeDiagnostics"] = "the matrix node has no bundle"
}

// integrationRequests are the operations of TASK-0543 on a panel whose paste
// target and telemetry address are the matrix web server, so an admitted
// caller really uploads a log and really switches telemetry.
func (w *world) integrationRequests() map[string]func(string, paneltest.User) paneltest.Request {
	ctx := context.Background()
	configured := func() {
		if _, err := w.p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
			"integrations.paste.enabled": {Value: true}, "integrations.paste.url": {Value: "https://example.com/paste"},
			"integrations.telemetry.url": {Value: "https://example.com/telemetry"},
		}); err != nil {
			w.p.T.Fatal(err)
		}
	}
	day := w.p.Clock.Now().UTC().AddDate(0, 0, -3).Format(logs.DateLayout)
	path := "/api/application/logs/" + day
	written := func() logs.Date {
		w.logDay(day)
		date, err := logs.ParseDate(day)
		if err != nil {
			w.p.T.Fatal(err)
		}
		return date
	}
	switchRequest := func(op string, body func() any) func(string, paneltest.User) paneltest.Request {
		rule := permissions.OperationRules(op)[0]
		return func(c string, u paneltest.User) paneltest.Request {
			if c != "" {
				c = w.mfaSudo(u)
			}
			return paneltest.Request{Method: rule.Method, Path: rule.Path, Cookie: c, Body: body()}
		}
	}
	enable := func() any {
		configured()
		preview, err := w.p.App.Telemetry.Preview(ctx)
		if err != nil {
			w.p.T.Fatal(err)
		}
		return map[string]string{"preview_sha256": preview.Sha256}
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"getPanelLogUploadPreview": func(c string, _ paneltest.User) paneltest.Request {
			written()
			return paneltest.Request{Method: http.MethodGet, Path: path + "/upload-preview?level=info", Cookie: c}
		},
		"uploadPanelLog": func(c string, u paneltest.User) paneltest.Request {
			if w.resetRates(); c != "" {
				c = w.mfaSudo(u)
			}
			configured()
			text, err := w.p.App.Uploads.Log(ctx, written(), logs.LevelDebug)
			if err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: path + "/upload", Cookie: c, Body: map[string]string{"content_sha256": text.SHA256}}
		},
		"getTelemetryPreview": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: "/api/application/telemetry/preview", Cookie: c}
		},
		"enableTelemetry": switchRequest("enableTelemetry", enable),
		"disableTelemetry": switchRequest("disableTelemetry", func() any {
			// On, so that turning it off records its event.
			if _, err := w.p.Pool.Exec(ctx, `INSERT INTO platform.telemetry (instance_id, send_minute, enabled_at) VALUES (gen_random_uuid(), 0, now())
ON CONFLICT (singleton) DO UPDATE SET instance_id = gen_random_uuid(), send_minute = 0, enabled_at = now()`); err != nil {
				w.p.T.Fatal(err)
			}
			return nil
		}),
	}
}

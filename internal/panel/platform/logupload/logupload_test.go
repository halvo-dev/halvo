package logupload_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/logredact"
)

const (
	share      = "https://paste.example.com/p/planted-share-id"
	pasteToken = "planted-paste-token"
	logBody    = `{"level":"INFO","msg":"one"}` + "\n" + `{"level":"ERROR","msg":"two – ü"}` + "\n"
)

// sent is one request the paste target got.
type sent struct {
	method, path, auth, agent, contentType string
	fields                                 map[string]string
}

// pasteWorld is a panel with a paste target, which is off at first.
type pasteWorld struct {
	t     *testing.T
	p     *paneltest.Panel
	web   *paneltest.FakeWeb
	root  paneltest.User
	admin string // root with sudo
	day   string

	mu     sync.Mutex
	got    []sent
	answer http.HandlerFunc
}

func newPasteWorld(t *testing.T) *pasteWorld {
	t.Helper()
	w := &pasteWorld{t: t, answer: func(rw http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintf(rw, `{"url":%q}`, share) }}
	w.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		s := sent{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), agent: r.UserAgent(), contentType: r.Header.Get("Content-Type"), fields: map[string]string{}}
		if m, err := r.MultipartReader(); err == nil {
			for part, err := m.NextPart(); err == nil; part, err = m.NextPart() {
				value, _ := io.ReadAll(part)
				s.fields[part.FormName()] = string(value)
			}
		}
		w.mu.Lock()
		w.got = append(w.got, s)
		answer := w.answer
		w.mu.Unlock()
		answer(rw, r)
	}))
	w.p = paneltest.New(t, paneltest.Options{Integrations: w.web.Config})
	w.root = w.p.CreateUser("root", true)
	w.admin = w.p.SudoLogin(w.root)
	w.day = w.p.Clock.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)
	w.log(logBody)
	return w
}

func (w *pasteWorld) set(values map[string]any) {
	w.t.Helper()
	changes := map[string]settings.Change{}
	for k, v := range values {
		changes[k] = settings.Change{Value: v}
	}
	if _, err := w.p.App.Settings.Update(w.t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pasteWorld) on() {
	w.t.Helper()
	w.set(map[string]any{"integrations.paste.enabled": true, "integrations.paste.url": "https://" + w.web.PublicHost() + "/new"})
}

func (w *pasteWorld) log(content string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.p.LogFiles.Dir(), "panel-"+w.day+".jsonl"), []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pasteWorld) sent() []sent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.got)
}

func (w *pasteWorld) answers(h http.HandlerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answer = h
}

func (w *pasteWorld) logPath() string    { return "/api/application/logs/" + w.day }
func diagnosticsPath(node string) string { return "/api/application/nodes/" + node + "/diagnostics" }
func (w *pasteWorld) get(path string) paneltest.Response {
	w.t.Helper()
	return w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.admin})
}

func (w *pasteWorld) post(path string, body any) paneltest.Response {
	w.t.Helper()
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.admin, Body: body})
}

type previewed struct {
	Content string `json:"content"`
	Lines   int    `json:"lines"`
	Bytes   int    `json:"bytes"`
	SHA256  string `json:"sha256"`
}

func (w *pasteWorld) preview(path string) previewed {
	w.t.Helper()
	res := w.get(path)
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("preview: %d %s %v", res.Status, res.Body, res.Header)
	}
	var out previewed
	res.JSON(w.t, &out)
	sum := sha256.Sum256([]byte(out.Content))
	if out.Bytes != len(out.Content) || out.Lines != strings.Count(out.Content, "\n") || out.SHA256 != hex.EncodeToString(sum[:]) {
		w.t.Errorf("the numbers of the preview do not match its text: %+v", out)
	}
	return out
}

func refused(t *testing.T, what string, res paneltest.Response, status int, code apierrors.Code) {
	t.Helper()
	if res.Status != status || res.Code() != string(code) {
		t.Errorf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

func digest(p previewed) map[string]string { return map[string]string{"content_sha256": p.SHA256} }

// bundles stands in for the bundles of the nodes, which internal/panel/infra
// holds.
type bundles map[string]string

func (b bundles) DiagnosticsText(_ context.Context, nodeID string) (string, error) {
	if text, ok := b[nodeID]; ok {
		return text, nil
	}
	return "", problem.New(apierrors.NotFound, "")
}

// While uploads are off, and that is the default, no upload connects anywhere,
// whatever address is stored. The preview works without a target.
//
// Task: TASK-0543 AC-01
func TestUploadsAreOffByDefault(t *testing.T) {
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	w.p.App.Uploads.Bundles = bundles{node: "bundle\n"}
	w.set(map[string]any{"integrations.paste.url": "https://" + w.web.PublicHost() + "/new"})
	for _, path := range []string{w.logPath(), diagnosticsPath(node)} {
		body := digest(w.preview(path + "/upload-preview"))
		refused(t, path, w.post(path+"/upload", body), http.StatusForbidden, apierrors.IntegrationDisabled)
	}
	if d := w.web.Dials(); len(d) != 0 || len(w.sent()) != 0 {
		t.Errorf("connections while off: %v", d)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminLogsUpload)
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminNodeDiagnosticsUpload)

	// A stored switch without an address, which the settings refuse, sends
	// nothing either.
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO platform.settings (key, value, updated_at) VALUES ('integrations.paste.enabled', 'true', now());
UPDATE platform.settings SET value = '""' WHERE key = 'integrations.paste.url'`); err != nil {
		t.Fatal(err)
	}
	w.p.App.Settings.Committed([]string{"integrations.paste.enabled", "integrations.paste.url"})
	refused(t, "no address", w.post(w.logPath()+"/upload", digest(w.preview(w.logPath()+"/upload-preview"))), http.StatusUnprocessableEntity, apierrors.IntegrationNotConfigured)
	if d := w.web.Dials(); len(d) != 0 {
		t.Errorf("connections without an address: %v", d)
	}
}

// Uploads that are turned off while one is on its way to the target: it answers
// like any upload while they are off, and leaves no event.
//
// Task: TASK-0543 AC-01
func TestUploadTurnedOffDuringTheLookup(t *testing.T) {
	w := newPasteWorld(t)
	w.on()
	body := digest(w.preview(w.logPath() + "/upload-preview"))
	cfg := w.web.Config
	cfg.Resolver = resolverFunc(func() ([]netip.Addr, error) {
		w.set(map[string]any{"integrations.paste.enabled": false})
		return w.web.Config.Resolver.LookupNetIP(t.Context(), "ip", w.web.PublicHost())
	})
	client, err := logupload.NewClient(cfg, protected())
	if err != nil {
		t.Fatal(err)
	}
	w.p.App.Uploads.Client = client
	refused(t, "turned off", w.post(w.logPath()+"/upload", body), http.StatusForbidden, apierrors.IntegrationDisabled)
	if d := w.web.Dials(); len(d) != 0 || len(w.sent()) != 0 {
		t.Errorf("connections %v", d)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminLogsUpload)
}

// The target gets byte for byte what the preview showed, in the fields of the
// paste protocol, and the admin gets the share URL. The URL and the text are
// kept nowhere.
//
// Task: TASK-0543 AC-02
func TestUploadSendsThePreview(t *testing.T) {
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	w.p.App.Uploads.Bundles = bundles{node: "== Versions ==\ndaemon: 1.0.0"}
	w.on()
	for _, c := range []struct {
		name, path, query, expires, text string
		token                            string
		event                            genactivity.Name
		want                             []activitytest.Want
	}{
		{"log", w.logPath(), "", "", logBody, "", genactivity.AdminLogsUpload,
			[]activitytest.Want{activitytest.Props(map[string]any{"date": w.day, "lines": 2, "bytes": len(logBody), "target_host": "example.com", "expires": "14d"})}},
		{"log with a level and a token", w.logPath(), "?level=error", "1h", logBody[strings.Index(logBody, "\n")+1:], pasteToken, genactivity.AdminLogsUpload,
			[]activitytest.Want{activitytest.Prop("lines", 1), activitytest.Prop("expires", "1h")}},
		{"diagnostics", diagnosticsPath(node), "", "1d", "== Versions ==\ndaemon: 1.0.0\n", pasteToken, genactivity.AdminNodeDiagnosticsUpload,
			[]activitytest.Want{activitytest.HasSubject("node", node), activitytest.Props(map[string]any{"node_id": node, "bytes": 29, "target_host": "example.com", "expires": "1d"})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bearer := ""
			if c.token != "" {
				w.set(map[string]any{"integrations.paste.token": c.token})
				bearer = "Bearer " + c.token
			}
			p := w.preview(c.path + "/upload-preview" + c.query)
			if p.Content != c.text {
				t.Fatalf("the preview: %q, want %q", p.Content, c.text)
			}
			body, expires := digest(p), "14d"
			if c.expires != "" {
				body["expires"], expires = c.expires, c.expires
			}
			before := len(w.sent())
			res := w.post(c.path+"/upload"+c.query, body)
			var out map[string]string
			if res.JSON(t, &out); res.Status != http.StatusOK || out["url"] != share || len(out) != 1 || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("the upload: %d %s", res.Status, res.Body)
			}
			got := w.sent()[before:]
			if len(got) != 1 {
				t.Fatalf("%d requests, want one", len(got))
			}
			if s := got[0]; s.method != http.MethodPost || s.path != "/new" || s.auth != bearer || s.agent != "Halvo" || !strings.HasPrefix(s.contentType, "multipart/form-data; boundary=") ||
				len(s.fields) != 2 || s.fields["c"] != p.Content || s.fields["e"] != expires {
				t.Errorf("the target got %+v", s)
			}
			activitytest.AssertOne(t, w.p.Pool, c.event, append(c.want, activitytest.Actor(genactivity.UserActor, w.root.ID))...)
		})
	}
	activitytest.AssertRecorded(t, w.p.Pool, genactivity.AdminLogsUpload)
	activitytest.AssertRecorded(t, w.p.Pool, genactivity.AdminNodeDiagnosticsUpload)
	w.keptNowhere("planted-share-id", pasteToken, "daemon: 1.0.0")
}

// keptNowhere fails when a table or a log of the panel holds one of texts.
func (w *pasteWorld) keptNowhere(texts ...string) {
	w.t.Helper()
	rows, err := w.p.Pool.Query(w.t.Context(), `SELECT format('%I.%I', schemaname, tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		w.t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			w.t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if rows.Err() != nil || len(tables) < 20 {
		w.t.Fatalf("%d tables: %v", len(tables), rows.Err())
	}
	for _, text := range texts {
		for _, table := range tables {
			var found bool
			if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT EXISTS (SELECT FROM `+table+` x WHERE position($1 in x::text) > 0)`, text).Scan(&found); err != nil {
				w.t.Fatal(err)
			}
			if found {
				w.t.Errorf("%s holds %q", table, text)
			}
		}
		if strings.Contains(w.p.Logs.String(), text) {
			w.t.Errorf("the log holds %q", text)
		}
	}
}

// An upload is refused, and nothing is sent, when the text has changed since
// the preview, for a day without a log, for a malformed request and after ten
// uploads in an hour.
//
// Task: TASK-0543 AC-02
func TestUploadRefusals(t *testing.T) {
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	held := bundles{node: "first\n"}
	w.p.App.Uploads.Bundles = held
	w.on()
	logUpload, nodeUpload := w.logPath()+"/upload", diagnosticsPath(node)+"/upload"

	p := w.preview(w.logPath() + "/upload-preview")
	w.log(logBody + `{"level":"INFO","msg":"three"}` + "\n")
	refused(t, "a changed log", w.post(logUpload, digest(p)), http.StatusConflict, apierrors.PreviewStale)
	refused(t, "another level", w.post(logUpload+"?level=error", digest(w.preview(w.logPath()+"/upload-preview"))), http.StatusConflict, apierrors.PreviewStale)
	d := w.preview(diagnosticsPath(node) + "/upload-preview")
	held[node] = "second\n"
	refused(t, "a changed bundle", w.post(nodeUpload, digest(d)), http.StatusConflict, apierrors.PreviewStale)
	delete(held, node)
	refused(t, "no bundle", w.post(nodeUpload, digest(d)), http.StatusNotFound, apierrors.NotFound)
	refused(t, "no bundle to show", w.get(diagnosticsPath(node)+"/upload-preview"), http.StatusNotFound, apierrors.NotFound)
	refused(t, "a day without a log", w.post("/api/application/logs/2020-01-01/upload", digest(p)), http.StatusNotFound, apierrors.LogsNotFound)
	refused(t, "no day", w.get("/api/application/logs/2020-13-01/upload-preview"), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	refused(t, "an unknown level", w.get(w.logPath()+"/upload-preview?level=loud"), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	for _, body := range []map[string]any{{}, {"content_sha256": strings.ToUpper(p.SHA256) + "x"}, {"content_sha256": 1}, {"content_sha256": p.SHA256, "expires": "2d"},
		{"content_sha256": p.SHA256, "expires": nil}, {"content_sha256": p.SHA256, "url": "https://evil.example.com"}} {
		refused(t, fmt.Sprint(body), w.post(logUpload, body), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	}
	if len(w.sent()) != 0 || len(w.web.Dials()) != 0 {
		t.Fatalf("a refused upload sent %+v", w.sent())
	}

	// Both kinds count together, per admin.
	held[node] = "third\n"
	log, bundle := digest(w.preview(w.logPath()+"/upload-preview")), digest(w.preview(diagnosticsPath(node)+"/upload-preview"))
	for i := range logupload.UploadsPerHour {
		path, body := logUpload, log
		if i%2 == 1 {
			path, body = nodeUpload, bundle
		}
		if res := w.post(path, body); res.Status != http.StatusOK {
			t.Fatalf("upload %d: %d %s", i+1, res.Status, res.Body)
		}
	}
	res := w.post(logUpload, log)
	if refused(t, "too many", res, http.StatusTooManyRequests, apierrors.RateLimited); res.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	if n := len(w.sent()); n != logupload.UploadsPerHour {
		t.Errorf("%d requests, want %d", n, logupload.UploadsPerHour)
	}
	other := w.p.SudoLogin(w.p.CreateUser("other", true))
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: logUpload, Cookie: other, Body: log}); res.Status != http.StatusOK {
		t.Errorf("another admin: %d %s", res.Status, res.Body)
	}
	w.p.Clock.Advance(2 * time.Hour)
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: logUpload, Cookie: w.p.SudoLogin(w.root), Body: log}); res.Status != http.StatusOK {
		t.Errorf("after the hour: %d %s", res.Status, res.Body)
	}
}

// Only an admin with the permission sees the text, only for the nodes of the
// role, and it leaves only from a session with a sudo ticket.
//
// Task: TASK-0543 AC-02
func TestUploadPermissions(t *testing.T) {
	w := newPasteWorld(t)
	mine, theirs := w.p.EnrollNode("mine").NodeID, w.p.EnrollNode("theirs").NodeID
	w.p.App.Uploads.Bundles = bundles{mine: "mine\n", theirs: "theirs\n"}
	w.on()
	holder := func(name string, nodes []string, p ...permissions.Permission) string {
		u := w.p.CreateUser(name, false)
		role := ids.New(ids.Role)
		if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO authz.roles (id, name, permissions, node_ids, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`, role, name, p, nodes); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return w.p.SudoLogin(u)
	}
	log, node, other := w.logPath()+"/upload", diagnosticsPath(mine)+"/upload", diagnosticsPath(theirs)+"/upload"
	logDigest, nodeDigest := digest(w.preview(log+"-preview")), digest(w.preview(node+"-preview"))
	as := func(cookie, path string) (preview, upload paneltest.Response) {
		body := nodeDigest
		if path == log {
			body = logDigest
		}
		return w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path + "-preview", Cookie: cookie}),
			w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: cookie, Body: body})
	}
	for _, c := range []struct {
		name, cookie, path string
		preview, upload    int
		code               apierrors.Code
	}{
		{"node admin, own node", holder("nodes", []string{mine}, permissions.AdminNodesManage), node, 200, 200, ""},
		{"node admin, other node", holder("nodes2", []string{mine}, permissions.AdminNodesManage), other, 404, 404, apierrors.NotFound},
		{"node admin, log", holder("nodes3", []string{mine}, permissions.AdminNodesManage), log, 403, 403, apierrors.Forbidden},
		{"log reader", holder("logs", nil, permissions.AdminLogsRead), log, 200, 200, ""},
		{"log reader, node", holder("logs2", nil, permissions.AdminLogsRead), node, 403, 403, apierrors.Forbidden},
		{"root without sudo, log", w.p.Login(w.root), log, 200, 403, apierrors.SudoRequired},
		{"root without sudo, node", w.p.Login(w.root), node, 200, 403, apierrors.SudoRequired},
	} {
		preview, upload := as(c.cookie, c.path)
		if preview.Status != c.preview || upload.Status != c.upload || upload.Code() != string(c.code) {
			t.Errorf("%s: preview %d, upload %d %s; want %d and %d %s", c.name, preview.Status, upload.Status, upload.Body, c.preview, c.upload, c.code)
		}
	}
	if n := len(w.sent()); n != 2 {
		t.Errorf("%d requests, want the two admitted ones", n)
	}

	key := w.post("/api/application/api-keys", map[string]any{"description": "logs", "scopes": []string{string(permissions.AdminLogsRead), string(permissions.AdminNodesManage)}})
	var created struct {
		Key string `json:"key"`
	}
	if key.JSON(t, &created); created.Key == "" {
		t.Fatalf("key: %d %s", key.Status, key.Body)
	}
	for _, path := range []string{log, node} {
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Headers: map[string]string{"Authorization": "Bearer " + created.Key}, Body: logDigest})
		if res.Status != http.StatusForbidden {
			t.Errorf("an application key on %s: %d %s, want 403", path, res.Status, res.Body)
		}
	}
	if n := len(w.sent()); n != 2 {
		t.Errorf("a key sent something")
	}
}

// A credential that the log or a bundle holds, for example from before the
// panel knew it, is in neither the preview nor the upload.
//
// Task: TASK-0543 AC-02
func TestUploadRedactsSecrets(t *testing.T) {
	const setting = "planted-setting-value"
	planted := []string{"planted-dsn-password", "cGxhbnRlZC1zbXRwLWVjaG8=", "planted-oauth-code", "planted-url-token", setting, "planted-bearer-token", pasteToken}
	lines := `{"msg":"dial postgres://halvo:` + planted[0] + `@db:5432/halvo"}
{"msg":"535 AUTH PLAIN cGxhbnRlZC1zbXRwLWVjaG8= rejected"}
{"msg":"GET /callback?code=planted-oauth-code&state=ok"}
{"msg":"GET https://example.com/x?access_token=planted-url-token"}
{"msg":"the mail server said planted-setting-value"}
{"msg":"Authorization: Bearer planted-bearer-token"}
{"msg":"the target said planted-paste-token"}
`
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	w.p.App.Uploads.Bundles = bundles{node: lines}
	w.on()
	w.set(map[string]any{"mail.password": setting, "integrations.paste.token": pasteToken})
	w.log(lines)
	for _, path := range []string{w.logPath(), diagnosticsPath(node)} {
		p := w.preview(path + "/upload-preview")
		if res := w.post(path+"/upload", digest(p)); res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
		got := w.sent()
		body := got[len(got)-1].fields["c"]
		if body != p.Content || strings.Count(body, "\n") != 7 || strings.Count(body, "[redacted]") < 7 || !strings.Contains(body, "the mail server said") {
			t.Errorf("%s: sent %q", path, body)
		}
		for _, s := range planted {
			if strings.Contains(p.Content, s) || strings.Contains(body, s) {
				t.Errorf("%s: %s leaves the panel", path, s)
			}
		}
	}
}

// A panel that has just started has read no secret yet. The first preview still
// blacks out the values of the secret settings.
//
// Task: TASK-0543 AC-02
func TestUploadRedactsSecretsAfterARestart(t *testing.T) {
	w := newPasteWorld(t)
	w.set(map[string]any{"mail.password": "planted-setting-value"})
	master, err := keys.LoadMasterKey(w.p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	started := *w.p.App.Uploads
	if started.Settings, err = settings.New(w.p.Pool, w.p.Clock, master, func(string) string { return "" }, w.p.App.Recorder); err != nil {
		t.Fatal(err)
	}
	started.Redactor = logredact.New()
	started.Settings.ObserveSecrets(nil, started.Redactor.Add)
	started.Bundles = bundles{"node": "the mail server said planted-setting-value\n"}
	if text, err := started.Diagnostics(t.Context(), "node"); err != nil || !strings.HasPrefix(text.Content, "the mail server said") || strings.Contains(text.Content, "planted") {
		t.Errorf("%q, %v", text.Content, err)
	}
}

// The panel learns a secret after it wrote the line, and the log file holds the
// line as JSON: the preview finds the value in its escaped form too.
//
// Task: TASK-0543 AC-02
func TestUploadRedactsASecretThatJSONEscapes(t *testing.T) {
	w := newPasteWorld(t)
	for _, value := range []string{`planted"quote-value`, `planted\backslash-value`} {
		var line bytes.Buffer
		slog.New(logredact.NewJSONHandler(&line, nil, logredact.New())).Error("Mail failed", "error", "the server said "+value)
		w.log(line.String())
		if before := w.preview(w.logPath() + "/upload-preview"); !strings.Contains(before.Content, "planted") {
			t.Fatalf("the line does not hold the value: %s", before.Content)
		}
		w.set(map[string]any{"mail.password": value})
		if p := w.preview(w.logPath() + "/upload-preview"); strings.Contains(p.Content, "planted") || !strings.Contains(p.Content, "the server said [redacted]") {
			t.Errorf("%s: %s", value, p.Content)
		}
	}
}

// A private key goes over several lines of a bundle, and the redaction looks at
// one line at a time: the whole key is gone nevertheless.
//
// Task: TASK-0543 AC-02
func TestUploadRedactsAPrivateKeyOverLines(t *testing.T) {
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	w.p.App.Uploads.Bundles = bundles{node: "== Log ==\nbad key -----BEGIN PRIVATE KEY-----\n" + strings.Repeat("planted"+strings.Repeat("A", 57)+"\n", 3) + "planted=\n-----END PRIVATE KEY-----\nlast\n"}
	if p := w.preview(diagnosticsPath(node) + "/upload-preview"); p.Content != "== Log ==\nbad key [redacted]\nlast\n" {
		t.Errorf("%q", p.Content)
	}
}

// The redaction can make a text longer than what was read. The oldest lines go
// then, so that at most 1 MiB leaves, and only whole lines.
//
// Task: TASK-0543 AC-02
func TestUploadBound(t *testing.T) {
	w := newPasteWorld(t)
	node := w.p.EnrollNode("node").NodeID
	line := strings.Repeat("token=a ", 1000) // grows by the replacement
	w.p.App.Uploads.Bundles = bundles{node: "first\n" + strings.Repeat(line+"\n", 100) + "last\n"}
	p := w.preview(diagnosticsPath(node) + "/upload-preview")
	redacted := strings.Repeat("token=[redacted] ", 1000)
	if p.Bytes > logupload.MaxBytes || p.Bytes < logupload.MaxBytes-len(redacted)-1 || !strings.HasPrefix(p.Content, redacted+"\n") || !strings.HasSuffix(p.Content, "\nlast\n") {
		t.Errorf("%d bytes in %d lines", p.Bytes, p.Lines)
	}
	w.p.App.Uploads.Bundles = bundles{node: "a\xffb\n"}
	if p := w.preview(diagnosticsPath(node) + "/upload-preview"); p.Content != "a\uFFFDb\n" {
		t.Errorf("invalid UTF-8: %q", p.Content)
	}
}

// Whatever else the target answers is a failure with its status code: never its
// text, and no redirect is followed. The event stands, because the text may
// have left.
//
// Task: TASK-0543 AC-02
func TestUploadFailures(t *testing.T) {
	w := newPasteWorld(t)
	w.on()
	body := digest(w.preview(w.logPath() + "/upload-preview"))
	reply := func(status int, text string) http.HandlerFunc {
		return func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Location", "https://example.com/elsewhere")
			rw.WriteHeader(status)
			_, _ = io.WriteString(rw, text)
		}
	}
	long := `{"url":"https://example.com/` + strings.Repeat("a", 2048) + `"}`
	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		status int
	}{
		{"an error", reply(500, "planted-answer"), 500},
		{"unauthorized", reply(401, "planted-answer"), 401},
		{"another success", reply(201, `{"url":"`+share+`"}`), 201},
		{"a redirect", reply(307, "planted-answer"), 307},
		{"no JSON", reply(200, "planted-answer"), 200},
		{"no url", reply(200, `{}`), 200},
		{"an http url", reply(200, `{"url":"http://paste.example.com/planted-share-id"}`), 200},
		{"a script", reply(200, `{"url":"javascript:alert('planted-share-id')"}`), 200},
		{"an url with a user", reply(200, `{"url":"https://user@paste.example.com/planted-share-id"}`), 200},
		{"an url with a line break", reply(200, `{"url":"https://paste.example.com/planted-share-id\n"}`), 200},
		{"an url without a host", reply(200, `{"url":"https:///planted-share-id"}`), 200},
		{"a long url", reply(200, long), 200},
		{"a long answer", reply(200, `{"url":"`+share+`"}`+strings.Repeat(" ", logupload.MaxResponseBytes)), 200},
	} {
		if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM platform.rate_counters`); err != nil {
			t.Fatal(err)
		}
		before, events := len(w.sent()), activitytest.Count(t, w.p.Pool, genactivity.AdminLogsUpload)
		w.answers(c.answer)
		res := w.post(w.logPath()+"/upload", body)
		refused(t, c.name, res, http.StatusBadGateway, apierrors.IntegrationFailed)
		if !bytes.Contains(res.Body, fmt.Appendf(nil, "status %d.", c.status)) || bytes.Contains(res.Body, []byte("planted")) {
			t.Errorf("%s: %s, want only the status code", c.name, res.Body)
		}
		if n := len(w.sent()) - before; n != 1 {
			t.Errorf("%s: %d requests, want one", c.name, n)
		}
		if n := activitytest.Count(t, w.p.Pool, genactivity.AdminLogsUpload) - events; n != 1 {
			t.Errorf("%s: %d events, want one", c.name, n)
		}
	}
	w.keptNowhere("planted-share-id", "planted-answer")

	// Nothing left the panel: no event.
	w.set(map[string]any{"integrations.paste.url": "https://unknown.example.com/planted-path"})
	events := activitytest.Count(t, w.p.Pool, genactivity.AdminLogsUpload)
	res := w.post(w.logPath()+"/upload", body)
	refused(t, "no such host", res, http.StatusBadGateway, apierrors.IntegrationFailed)
	if bytes.Contains(res.Body, []byte("status")) && !bytes.Contains(res.Body, []byte("did not answer")) {
		t.Errorf("no such host: %s", res.Body)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminLogsUpload); n != events {
		t.Error("an upload that never left the panel was recorded")
	}
	if strings.Contains(w.p.Logs.String(), "planted-path") {
		t.Error("the log names the address of the target")
	}
}

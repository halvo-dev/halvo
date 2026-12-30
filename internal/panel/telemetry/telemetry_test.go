package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/logupload"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/panel/telemetry"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

const base = "/api/application/telemetry"

// world is a panel with an address for telemetry, which is off at first.
type world struct {
	t     *testing.T
	p     *paneltest.Panel
	web   *paneltest.FakeWeb
	root  paneltest.User
	admin string // root with sudo

	mu     sync.Mutex
	bodies [][]byte
	status int
	during func() // runs while the target handles a request
}

func newWorld(t *testing.T) *world { return newWorldWith(t, paneltest.Options{}) }

func newWorldWith(t *testing.T, o paneltest.Options) *world {
	t.Helper()
	w := &world{t: t, status: http.StatusNoContent}
	w.web = paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/report" || r.Header.Get("Content-Type") != "application/json" || r.UserAgent() != "Halvo" || r.Header.Get("Authorization") != "" {
			t.Errorf("the target got %s %s %v", r.Method, r.URL, r.Header)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.bodies = append(w.bodies, body); w.during != nil {
			w.during()
		}
		rw.Header().Set("Location", "/elsewhere")
		rw.WriteHeader(w.status)
	}))
	o.Integrations = w.web.Config
	w.p = paneltest.New(t, o)
	w.root = w.p.CreateUser("root", true)
	w.admin = w.p.SudoLogin(w.root)
	w.set(map[string]any{"integrations.telemetry.url": "https://" + w.web.PublicHost() + "/report"})
	return w
}

func system() genactivity.Event {
	return genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
}

func (w *world) set(values map[string]any) {
	w.t.Helper()
	changes := map[string]settings.Change{}
	for k, v := range values {
		changes[k] = settings.Change{Value: v}
	}
	if _, err := w.p.App.Settings.Update(w.t.Context(), system(), changes); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) sent() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.bodies)
}

func (w *world) answers(status int, during func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status, w.during = status, during
}

func (w *world) post(cookie, path string, body any) paneltest.Response {
	w.t.Helper()
	return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: base + path, Cookie: cookie, Body: body})
}

func (w *world) preview() (openapi.TelemetryPreview, []byte) {
	w.t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "/preview", Cookie: w.admin})
	if res.Status != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		w.t.Fatalf("preview: %d %s", res.Status, res.Body)
	}
	var raw struct {
		Payload json.RawMessage `json:"payload"`
	}
	var p openapi.TelemetryPreview
	res.JSON(w.t, &raw)
	res.JSON(w.t, &p)
	return p, raw.Payload
}

func (w *world) enable() {
	w.t.Helper()
	p, _ := w.preview()
	if res := w.post(w.admin, "/enable", map[string]string{"preview_sha256": p.Sha256}); res.Status != http.StatusNoContent {
		w.t.Fatalf("enable: %d %s", res.Status, res.Body)
	}
}

// state is the stored state; id is empty while telemetry is off.
func (w *world) state() (id string, minute int, status string) {
	w.t.Helper()
	err := w.p.Pool.QueryRow(w.t.Context(), `SELECT coalesce(instance_id::text, ''), coalesce(send_minute, -1), coalesce(last_status, '') FROM platform.telemetry`).Scan(&id, &minute, &status)
	if err != nil && !db.IsNoRows(err) {
		w.t.Fatal(err)
	}
	return id, minute, status
}

func (w *world) consentFile() string {
	return filepath.Join(w.p.App.Telemetry.StateDir, "telemetry-consent")
}

func (w *world) consent(id string) {
	w.t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(w.consentFile()), 0o700), os.WriteFile(w.consentFile(), []byte(id+"\n"), 0o600)); err != nil {
		w.t.Fatal(err)
	}
}

// at sets the minute of the sending and moves the clock to it, day days later.
func (w *world) at(day, hour, minute int) {
	w.t.Helper()
	w.exec(`UPDATE platform.telemetry SET send_minute = $1`, hour*60+minute)
	now := w.p.Clock.Now().UTC()
	w.p.Clock.Advance(time.Date(now.Year(), now.Month(), now.Day()+day, hour, minute, 0, 0, time.UTC).Sub(now))
}

func (w *world) look() {
	w.t.Helper()
	if err := w.p.App.Telemetry.Send(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

func refused(t *testing.T, what string, res paneltest.Response, status int, code apierrors.Code) {
	t.Helper()
	if res.Status != status || res.Code() != string(code) {
		t.Errorf("%s: %d %s, want %d %s", what, res.Status, res.Body, status, code)
	}
}

// Telemetry that nobody turned on through the switch sends nothing, whatever
// the settings table or the environment says.
//
// Task: TASK-0543 AC-01
func TestTelemetryIsOffByDefault(t *testing.T) {
	w := newWorld(t)
	days := func(what string, s *telemetry.Service) {
		t.Helper()
		for range 3 {
			w.p.Clock.Advance(24 * time.Hour)
			if err := s.Send(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if d := w.web.Dials(); len(d) != 0 {
			t.Errorf("%s: connections %v", what, d)
		}
	}
	w.preview()
	days("the default", w.p.App.Telemetry)

	env := map[string]string{"HALVO_INTEGRATIONS_TELEMETRY_ENABLED": "true"}
	st, err := settings.New(w.p.Pool, w.p.Clock, secret.Secret{}, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.IgnoredEnvironment(); !slices.Equal(got, []string{"HALVO_INTEGRATIONS_TELEMETRY_ENABLED"}) {
		t.Errorf("ignored variables %v", got)
	}
	preset := *w.p.App.Telemetry
	preset.Settings = st
	days("a preset in the environment", &preset)

	w.exec(`INSERT INTO platform.settings (key, value, updated_at) VALUES ('integrations.telemetry.enabled', 'true', now())`)
	w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
	days("a stored switch without its state", w.p.App.Telemetry)

	// The state alone is not enough either, for example while the environment
	// forces telemetry off.
	w.exec(`INSERT INTO platform.telemetry (instance_id, send_minute, enabled_at) VALUES (gen_random_uuid(), 0, $1)`, w.p.Clock.Now())
	id, _, _ := w.state()
	w.consent(id)
	env["HALVO_INTEGRATIONS_TELEMETRY_ENABLED"] = "false"
	if st, err = settings.New(w.p.Pool, w.p.Clock, secret.Secret{}, func(k string) string { return env[k] }, nil); err != nil {
		t.Fatal(err)
	}
	preset.Settings = st
	days("forced off by the environment", &preset)
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminTelemetrySend)
}

// fleet fills the panel with data whose names must never be in a payload, and
// returns them.
func (w *world) fleet() []string {
	w.t.Helper()
	w.p.CreateUser("canary-user", false)
	node := w.p.EnrollNode("canary-node")
	node.MustHello(w.t)
	bad := w.p.EnrollNode("canary-other")
	w.p.CreateNode("canary-not-enrolled")
	gone := w.p.EnrollNode("canary-gone")
	server, _ := w.p.CreateServer(w.admin, node.NodeID, "")
	suspended, _ := w.p.CreateServer(w.admin, node.NodeID, "")
	w.exec(`UPDATE servers.servers SET name = 'canary-server'`)
	w.exec(`UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, suspended)
	w.exec(`UPDATE infra.nodes SET public_url = 'https://canary-host.example.test', sftp_alias = 'canary-alias.example.test'`)
	w.exec(`UPDATE infra.nodes SET decommissioned_at = now() WHERE id = $1`, gone.NodeID)
	w.exec(`UPDATE infra.nodes SET daemon_version = '1.2.3', contract_version = 'v1.13', docker_version = '29.1.0', runtime_versions = '{"runc": "1.3.3"}',
system_kernel = '6.8.0-canary-kernel', system_arch = 'arm64', system_os = 'linux', cpu_count = 8, memory_bytes = 33 * 1024::bigint ^ 3 WHERE id = $1`, node.NodeID)
	// A node is not trusted: text that is no version stays out.
	w.exec(`UPDATE infra.nodes SET daemon_version = 'db1.canary.example', contract_version = 'v1.12', docker_version = '192.0.2.77', runtime_versions = '{"runc": "halvo_canaryAbCdEfGhIjKlMnOp"}',
system_kernel = '192.0.2.77', system_arch = 'canary', system_os = 'canary-os', cpu_count = 2, memory_bytes = 1 WHERE id = $1`, bad.NodeID)
	w.exec(`INSERT INTO auth.identity_providers (id, kind, name, enabled, created_at, updated_at) VALUES ($1, 'oidc', 'canary-idp', true, now(), now()), ($2, 'github', 'canary-idp-2', true, now(), now()),
($3, 'oidc', 'canary-idp-3', true, now(), now()), ($4, 'discord', 'canary-idp-off', false, now(), now())`, "idp_"+ids.New(ids.Node)[5:], "idp_"+ids.New(ids.Node)[5:], "idp_"+ids.New(ids.Node)[5:], "idp_"+ids.New(ids.Node)[5:])
	w.exec(`INSERT INTO infra.mounts (id, name, source_path, target_path, created_at) VALUES ($1, 'canary-mount', '/canary/source', '/mnt/canary', now())`, "mnt_"+ids.New(ids.Node)[5:])
	if err := db.InTx(w.t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		// Rows that count, without the rows they refer to.
		_, err := tx.Exec(w.t.Context(), `SET LOCAL session_replication_role = replica`)
		if err == nil {
			_, err = tx.Exec(w.t.Context(), `INSERT INTO backups.backups (id, repository_id, name, state, created_at, total_bytes, deleted_at) VALUES
('canary-backup-1', 'canary-repo', 'canary-backup', 'succeeded', now(), 5 * 1024::bigint ^ 3, NULL), ('canary-backup-2', 'canary-repo', 'canary-backup', 'succeeded', now(), 1, NULL),
('canary-backup-3', 'canary-repo', 'canary-backup', 'failed', now(), 1024::bigint ^ 4, NULL), ('canary-backup-4', 'canary-repo', 'canary-backup', 'succeeded', now(), 1024::bigint ^ 4, now())`)
		}
		if err == nil {
			_, err = tx.Exec(w.t.Context(), `INSERT INTO databases.hosts (id, name, host, port, display_address, admin_user, credential_version, tls_mode, engine, version, grant_escape, created_at)
VALUES ('canary-dbhost', 'canary-dbhost', '192.0.2.78', 3306, 'canary-db.example.test', 'canary-admin', 1, 'required', 'mariadb', '11.4', 'escaped', now())`)
		}
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return []string{"canary", "192.0.2.", "example.test", "halvo-test-server", "127.0.0.1", server, suspended, node.NodeID, bad.NodeID, w.root.ID, w.p.PublicURL.Host, w.web.PublicHost()}
}

// The payload holds counts, versions and enums of the schema, and nothing that
// names a person, a machine or a row. The same data gives the same bytes.
//
// Task: TASK-0543 AC-03
func TestTelemetryPayload(t *testing.T) {
	w := newWorld(t)
	canaries := w.fleet()
	w.set(map[string]any{"auth.captcha": "turnstile"})
	var eggs, allocations, used int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM eggs.eggs), count(*), count(server_id) FROM infra.allocations`).Scan(&eggs, &allocations, &used); err != nil {
		t.Fatal(err)
	}
	p, raw := w.preview()
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	if err := strict.Decode(new(openapi.TelemetryPayloadV1)); err != nil {
		t.Error(err)
	}
	panel := p.Payload.Panel
	if panel.Version == "" || panel.Arch == "" || panel.PostgresMajor < 16 {
		t.Errorf("the panel: %+v", panel)
	}
	want := openapi.TelemetryPayloadV1{Schema: "halvo-telemetry-v1", Panel: panel,
		Counts: openapi.TelemetryCounts{Nodes: 2, Servers: 2, ServersSuspended: 1, Users: 2, RootAdmins: 1, Eggs: eggs, Allocations: allocations, AllocationsUsed: used,
			Backups: 2, BackupBytesBucket: 8, Mounts: 1, DatabaseHosts: 1},
		Features: openapi.TelemetryFeatures{Captcha: "turnstile", MfaRequired: "none", AvatarProvider: "initials", IdpKinds: []openapi.IdentityProviderKind{"github", "oidc"}},
		Nodes: []openapi.TelemetryNode{
			{ContractVersion: "v1.12", CpuCount: 2, MemoryGibBucket: 1},
			{DaemonVersion: "1.2.3", ContractVersion: "v1.13", DockerVersion: "29.1.0", RuncVersion: "1.3.3", KernelMajorMinor: "6.8", Arch: "arm64", OsFamily: "linux", CpuCount: 8, MemoryGibBucket: 64},
		},
	}
	slices.SortFunc(want.Nodes, func(a, b openapi.TelemetryNode) int { return strings.Compare(a.Arch, b.Arch) })
	if !reflect.DeepEqual(p.Payload, want) {
		t.Errorf("payload\n got %+v\nwant %+v", p.Payload, want)
	}
	for _, c := range canaries {
		if bytes.Contains(raw, []byte(c)) {
			t.Errorf("the payload holds %q:\n%s", c, raw)
		}
	}
	if again, _ := w.preview(); again.Sha256 != p.Sha256 {
		t.Error("the same data gives another hash")
	}

	// What the target gets differs from the preview only in the two values that
	// are set when it is sent.
	w.enable()
	w.at(1, 3, 7)
	w.p.Clock.Advance(20 * time.Second)
	before, err := w.p.App.Telemetry.Preview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w.look()
	id, _, _ := w.state()
	sent := w.sent()
	hour := w.p.Clock.Now().UTC().Format("2006-01-02T") + "03:00:00Z"
	full := strings.Replace(strings.Replace(string(before.JSON), `"instance_id":""`, `"instance_id":"`+id+`"`, 1), `"sent_at":""`, `"sent_at":"`+hour+`"`, 1)
	if len(sent) != 1 || string(sent[0]) != full || before.Sha256 != p.Sha256 {
		t.Errorf("sent\n%s\nwant\n%s", sent, full)
	}
}

// Only a root admin with a sudo ticket turns telemetry on, with the payload
// they saw, and it is recorded. Every time gets a new instance ID, and turning
// it off forgets it.
//
// Task: TASK-0543 AC-03
func TestTelemetrySwitch(t *testing.T) {
	w := newWorld(t)
	p, _ := w.preview()
	body := map[string]string{"preview_sha256": p.Sha256}
	holder := w.p.CreateUser("holder", false)
	role := ids.New(ids.Role)
	w.exec(`INSERT INTO authz.roles (id, name, permissions, created_at, updated_at) VALUES ($1, 'settings', $2, now(), now())`, role,
		[]permissions.Permission{permissions.AdminSettingsManage, permissions.AdminSettingsRead})
	w.exec(`INSERT INTO authz.user_roles (user_id, role_id, created_at) VALUES ($1, $2, now())`, holder.ID, role)
	created := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: w.admin,
		Body: map[string]any{"description": "settings", "scopes": []string{string(permissions.AdminSettingsManage), string(permissions.AdminSettingsRead)}}})
	var key struct {
		Key string `json:"key"`
	}
	created.JSON(t, &key)
	p, _ = w.preview() // the users count
	body["preview_sha256"] = p.Sha256
	holderCookie := w.p.SudoLogin(holder)
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "/preview", Cookie: holderCookie}); res.Status != http.StatusOK {
		t.Errorf("a reader of the settings: %d %s", res.Status, res.Body)
	}
	refused(t, "a plain user", w.p.Do(paneltest.Request{Method: http.MethodGet, Path: base + "/preview", Cookie: func() string {
		c := w.p.Login(w.p.CreateUser("plain", false))
		return c
	}()}), http.StatusForbidden, apierrors.Forbidden)
	p, _ = w.preview()
	body["preview_sha256"] = p.Sha256
	for _, path := range []string{"/enable", "/disable"} {
		refused(t, "without sudo "+path, w.post(w.p.Login(w.root), path, body), http.StatusForbidden, apierrors.SudoRequired)
		refused(t, "a role holder "+path, w.post(holderCookie, path, body), http.StatusForbidden, apierrors.RootSessionRequired)
		refused(t, "an application key "+path, w.p.Do(paneltest.Request{Method: http.MethodPost, Path: base + path, Headers: map[string]string{"Authorization": "Bearer " + key.Key}, Body: body}),
			http.StatusForbidden, apierrors.ApiKeyNotAllowed)
	}
	for _, bad := range []any{map[string]string{}, map[string]string{"preview_sha256": "x"}, map[string]any{"preview_sha256": p.Sha256, "url": "https://evil.example.com"}} {
		refused(t, "a malformed body", w.post(w.admin, "/enable", bad), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	}
	for _, v := range []any{true, false, nil} {
		refused(t, "PATCH of the switch", w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: w.admin,
			Body: map[string]any{"values": map[string]any{"integrations.telemetry.enabled": v}}}), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	}
	w.p.CreateUser("newcomer", false)
	refused(t, "a payload that has changed", w.post(w.admin, "/enable", body), http.StatusConflict, apierrors.PreviewStale)
	w.exec(`DELETE FROM platform.settings WHERE key = 'integrations.telemetry.url'`)
	w.p.App.Settings.Committed([]string{"integrations.telemetry.url"})
	p, _ = w.preview()
	refused(t, "no address", w.post(w.admin, "/enable", map[string]string{"preview_sha256": p.Sha256}), http.StatusUnprocessableEntity, apierrors.IntegrationNotConfigured)
	if id, _, _ := w.state(); id != "" {
		t.Fatal("a refused enable left a state")
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminIntegrationEnable)

	w.set(map[string]any{"integrations.telemetry.url": "https://" + w.web.PublicHost() + "/report"})
	seen := map[string]bool{}
	for range 3 {
		last := activitytest.LastID(t, w.p.Pool)
		w.enable()
		id, minute, _ := w.state()
		if seen[id] || id == "" || minute < 0 {
			t.Errorf("the instance ID %q at the minute %d, want a new one", id, minute)
		}
		seen[id] = true
		who := []activitytest.Want{activitytest.After(last), activitytest.Actor(genactivity.UserActor, w.root.ID)}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminIntegrationEnable, append(who, activitytest.Props(map[string]any{"integration": "telemetry"}))...)
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminSettingsUpdate, append(who, activitytest.Props(map[string]any{"changed": []string{"integrations.telemetry.enabled"}}))...)
		if on, err := w.p.App.Settings.Bool(t.Context(), nil, "integrations.telemetry.enabled"); err != nil || !on {
			t.Errorf("the setting is %v: %v", on, err)
		}

		last = activitytest.LastID(t, w.p.Pool)
		for range 2 { // the second one has nothing to do
			if res := w.post(w.admin, "/disable", nil); res.Status != http.StatusNoContent {
				t.Fatalf("disable: %d %s", res.Status, res.Body)
			}
		}
		if id, minute, _ := w.state(); id != "" || minute != -1 {
			t.Errorf("the state after disable: %q, %d", id, minute)
		}
		if _, err := os.Stat(w.consentFile()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the consent after disable: %v", err)
		}
		if on, err := w.p.App.Settings.Bool(t.Context(), nil, "integrations.telemetry.enabled"); err != nil || on {
			t.Errorf("the setting after disable is %v: %v", on, err)
		}
		activitytest.AssertOne(t, w.p.Pool, genactivity.AdminIntegrationDisable, activitytest.After(last), activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"integration": "telemetry"}))
	}

	// An environment that forces telemetry off refuses the switch, but not
	// turning it off. Before that: a second enable draws a new ID as well.
	w.enable()
	first, _, _ := w.state()
	w.enable()
	if id, _, _ := w.state(); id == "" || id == first {
		t.Errorf("enabled twice: the instance ID %q after %q, want a new one", id, first)
	}
	forced := *w.p.App.Telemetry
	st, err := settings.New(w.p.Pool, w.p.Clock, secret.Secret{}, func(k string) string {
		return map[string]string{"HALVO_INTEGRATIONS_TELEMETRY_ENABLED": "false"}[k]
	}, w.p.App.Recorder)
	if err != nil {
		t.Fatal(err)
	}
	forced.Settings = st
	now, err := forced.Preview(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := forced.Enable(t.Context(), paneltest.Subject(w.root), now.Sha256); code(err) != apierrors.SettingLocked {
		t.Errorf("enable against the environment: %v", err)
	}
	if err := forced.Disable(t.Context(), paneltest.Subject(w.root)); err != nil {
		t.Error(err)
	}
	if id, _, _ := w.state(); id != "" {
		t.Error("disable left the instance ID")
	}
}

// dump saves what the database holds of telemetry; restore puts it back, as the
// restore of an older dump does.
func (w *world) dump() (restore func()) {
	w.t.Helper()
	w.exec(`DROP TABLE IF EXISTS public.dump_settings, public.dump_telemetry`)
	w.exec(`CREATE TABLE public.dump_settings AS SELECT * FROM platform.settings`)
	w.exec(`CREATE TABLE public.dump_telemetry AS SELECT * FROM platform.telemetry`)
	return func() {
		w.t.Helper()
		w.exec(`TRUNCATE platform.settings, platform.telemetry`)
		w.exec(`INSERT INTO platform.settings SELECT * FROM public.dump_settings`)
		w.exec(`INSERT INTO platform.telemetry SELECT * FROM public.dump_telemetry`)
	}
}

// A dump from a time when telemetry was on does not turn it on again: neither
// after it was turned off, nor after it was turned on anew, nor on another
// host. It is shown as off, recorded and logged once.
//
// Task: TASK-0543 AC-01
func TestTelemetryStaysOffAfterARestore(t *testing.T) {
	const warning = "Telemetry was on in the database"
	for _, c := range []struct {
		name   string
		before func(w *world) // between the dump and its restore
		on     bool
	}{
		{"turned off since the dump", func(w *world) {
			if res := w.post(w.admin, "/disable", nil); res.Status != http.StatusNoContent {
				w.t.Fatal(res.Status)
			}
		}, false},
		{"turned on anew since the dump", func(w *world) { w.enable() }, false},
		{"another host", func(w *world) { w.p.App.Telemetry.StateDir = filepath.Join(w.t.TempDir(), "none") }, false},
		{"a consent that cannot be read", func(w *world) {
			if err := errors.Join(os.Remove(w.consentFile()), os.Mkdir(w.consentFile(), 0o700)); err != nil {
				w.t.Fatal(err)
			}
		}, false},
		{"still on, as in the dump", func(*world) {}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.enable()
			restore := w.dump()
			c.before(w)
			restore()
			w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
			last := activitytest.LastID(t, w.p.Pool)
			for range 2 { // a start and the first look
				if err := w.p.App.Telemetry.Settle(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if on, err := w.p.App.Settings.Bool(t.Context(), nil, "integrations.telemetry.enabled"); err != nil || on != c.on {
				t.Errorf("shown as on: %v, %v; want %v", on, err, c.on)
			}
			for range 2 {
				w.p.Clock.Advance(24 * time.Hour)
				w.look()
			}
			if n := len(w.sent()); (n != 0) != c.on {
				t.Errorf("%d sendings", n)
			}
			id, _, _ := w.state()
			if got := strings.Count(w.p.Logs.String(), warning); (id != "") != c.on || got != 1 && !c.on || got != 0 && c.on {
				t.Errorf("the state %q, %d warnings", id, got)
			}
			if c.on {
				activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminIntegrationDisable)
				return
			}
			activitytest.AssertOne(t, w.p.Pool, genactivity.AdminIntegrationDisable, activitytest.After(last), activitytest.Actor(genactivity.SystemActor, ""),
				activitytest.Props(map[string]any{"integration": "telemetry"}))
			if c.name == "turned on anew since the dump" {
				if _, err := os.Stat(w.consentFile()); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the consent of the later time: %v", err)
				}
			}
		})
	}
}

// A database that is restored below a running panel is turned off by the next
// look, not only by the next start.
//
// Task: TASK-0543 AC-01
func TestTelemetryIsTurnedOffWhileThePanelRuns(t *testing.T) {
	w := newWorld(t)
	w.enable()
	restore := w.dump()
	if res := w.post(w.admin, "/disable", nil); res.Status != http.StatusNoContent {
		t.Fatal(res.Status)
	}
	restore()
	w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
	w.look()
	on, err := w.p.App.Settings.Bool(t.Context(), nil, "integrations.telemetry.enabled")
	if id, _, _ := w.state(); on || err != nil || id != "" || len(w.sent()) != 0 {
		t.Errorf("on %v, %v, the state %q, %d sendings", on, err, id, len(w.sent()))
	}
}

func (w *world) isOn() bool {
	w.t.Helper()
	on, err := w.p.App.Settings.Bool(w.t.Context(), nil, "integrations.telemetry.enabled")
	if err != nil {
		w.t.Fatal(err)
	}
	return on
}

// A setting that is on without an instance ID, which no switch leaves behind,
// is turned off as well, once.
//
// Task: TASK-0543 AC-01
func TestTelemetrySettingWithoutItsState(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO platform.settings (key, value, updated_at) VALUES ('integrations.telemetry.enabled', 'true', now())`)
	w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
	for range 2 {
		if err := w.p.App.Telemetry.Settle(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(w.p.Logs.String(), "Telemetry was on in the database"); w.isOn() || n != 1 {
		t.Errorf("on %v, %d warnings", w.isOn(), n)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminIntegrationDisable, activitytest.Actor(genactivity.SystemActor, ""))
}

// A state directory that cannot be written stops nobody from turning telemetry
// off, and the log names it. The consent that is left there goes with the next
// look that can remove it, so an older dump does not turn telemetry on again.
//
// Task: TASK-0543 AC-01
func TestTelemetryStateDirectoryCannotBeWritten(t *testing.T) {
	const message = "The panel cannot write the consent to telemetry"
	w := newWorld(t)
	w.enable()
	dir := w.p.App.Telemetry.StateDir
	// A directory in the place of the file can neither be removed nor replaced,
	// also by root; the file comes back with the end of the fault.
	kept := w.consentFile() + ".kept"
	do := func(errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	restore := w.dump()
	do(os.Rename(w.consentFile(), kept), os.MkdirAll(filepath.Join(w.consentFile(), "fault"), 0o700))
	refused(t, "disable", w.post(w.admin, "/disable", nil), http.StatusInternalServerError, apierrors.Internal)
	if id, _, _ := w.state(); w.isOn() || id != "" {
		t.Errorf("on %v, the state %q after a disable that could not remove the consent", w.isOn(), id)
	}
	p, _ := w.preview()
	refused(t, "enable", w.post(w.admin, "/enable", map[string]string{"preview_sha256": p.Sha256}), http.StatusInternalServerError, apierrors.Internal)
	if id, _, _ := w.state(); w.isOn() || id != "" {
		t.Errorf("on %v, the state %q after an enable that could not store the consent", w.isOn(), id)
	}
	// What an operator sees; every look also says it for debugging.
	shown := func() (n int) {
		for line := range strings.Lines(w.p.Logs.String()) {
			if strings.Contains(line, message) && !strings.Contains(line, `"level":"DEBUG"`) {
				n++
			}
		}
		return n
	}
	logs := w.p.Logs.String()
	if n := shown(); n != 2 || !strings.Contains(logs, `"directory":"`+dir+`"`) {
		t.Errorf("%d messages: %s", n, logs)
	}
	if err := w.p.App.Telemetry.Settle(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.look()
	}
	if n := shown(); n != 3 { // the start says it once more, a look does not
		t.Errorf("%d messages after a start and three looks", n)
	}

	do(os.RemoveAll(w.consentFile()), os.Rename(kept, w.consentFile()))
	w.look()
	if _, err := os.Stat(w.consentFile()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the consent that was left: %v", err)
	}
	restore()
	w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
	w.p.Clock.Advance(48 * time.Hour)
	w.look()
	if w.isOn() || len(w.sent()) != 0 {
		t.Errorf("after the restore: on %v, %d sendings", w.isOn(), len(w.sent()))
	}
}

// Each part of the state counts by itself, also when it changes after Send has
// settled the state: for the payload of the day and for the last look before it
// goes out.
//
// Task: TASK-0543 AC-01
func TestTelemetryNeedsEveryPartUntilItIsSent(t *testing.T) {
	const other = "6f1c2f0e-6f0a-4c5e-9d56-0b8f6a3c1d2e"
	w := newWorld(t)
	svc := w.p.App.Telemetry
	w.enable()
	w.at(1, 3, 0)
	id, _, _ := w.state()
	if err := svc.Still(t.Context(), id); err != nil {
		t.Fatalf("while it is on: %v", err)
	}

	for name, spoil := range map[string]func(){
		"no consent":      func() { _ = os.Remove(w.consentFile()) },
		"another consent": func() { w.consent(other) },
	} {
		spoil()
		if due, err := svc.Claim(t.Context()); due || err != nil {
			t.Errorf("%s: a payload to send: %v, %v", name, due, err)
		}
		if err := svc.Still(t.Context(), id); !errors.Is(err, telemetry.ErrOff) {
			t.Errorf("%s: still on: %v", name, err)
		}
		w.consent(id)
	}
	if _, _, status := w.state(); status != "" {
		t.Errorf("the last sending is %q", status)
	}

	w.exec(`UPDATE platform.telemetry SET instance_id = $1`, other)
	if err := svc.Still(t.Context(), id); !errors.Is(err, telemetry.ErrOff) {
		t.Errorf("another instance ID in the database: still on: %v", err)
	}
	w.exec(`UPDATE platform.telemetry SET instance_id = $1`, id)
	w.exec(`DELETE FROM platform.settings WHERE key = 'integrations.telemetry.enabled'`)
	w.p.App.Settings.Committed([]string{"integrations.telemetry.enabled"})
	if err := svc.Still(t.Context(), id); !errors.Is(err, telemetry.ErrOff) {
		t.Errorf("the setting is off: still on: %v", err)
	}
	if due, err := svc.Claim(t.Context()); due || err != nil {
		t.Errorf("the setting is off: a payload to send: %v, %v", due, err)
	}
}

// Settle looks again under the lock: an Enable that finishes after the first
// look keeps telemetry on and its consent on the disk.
//
// Task: TASK-0543 AC-01
func TestTelemetrySettleLeavesALaterEnable(t *testing.T) {
	const key = "integrations.telemetry.enabled"
	for name, before := range map[string]func(w *world){
		"on without its consent": func(w *world) {
			if err := os.Remove(w.consentFile()); err != nil {
				w.t.Fatal(err)
			}
		},
		"off with a consent that is left": func(w *world) {
			w.exec(`DELETE FROM platform.settings WHERE key = $1`, key)
			w.exec(`UPDATE platform.telemetry SET instance_id = NULL, send_minute = NULL, enabled_at = NULL`)
			w.p.App.Settings.Committed([]string{key})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.enable()
			id, _, _ := w.state()
			before(w)

			tx, err := w.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			do := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			do(`SELECT pg_advisory_xact_lock(hashtextextended('telemetry.state', 0))`)
			settled := make(chan error, 1)
			go func() { settled <- w.p.App.Telemetry.Settle(t.Context()) }()
			w.p.WaitReadyOrBlocked(t, nil)
			// What Enable leaves behind.
			do(`INSERT INTO platform.settings (key, value, updated_at) VALUES ($1, 'true', now()) ON CONFLICT DO NOTHING`, key)
			do(`UPDATE platform.telemetry SET instance_id = $1, send_minute = 0, enabled_at = now()`, id)
			w.consent(id)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.p.App.Settings.Committed([]string{key})
			if err := <-settled; err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(w.consentFile())
			if got, _, _ := w.state(); !w.isOn() || got != id || err != nil || string(raw) != id+"\n" {
				t.Errorf("on %v, the state %q, the consent %q, %v", w.isOn(), got, raw, err)
			}
		})
	}
}

// Telemetry is on only with its consent on disk: a panel that cannot store it
// refuses to turn telemetry on and leaves everything as it was.
//
// Task: TASK-0543 AC-01
func TestTelemetryNeedsItsConsentToTurnOn(t *testing.T) {
	w := newWorld(t)
	p, _ := w.preview()
	good := w.p.App.Telemetry.StateDir
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", blocked} {
		w.p.App.Telemetry.StateDir = dir
		if err := w.p.App.Telemetry.Enable(t.Context(), paneltest.Subject(w.root), p.Sha256); err == nil {
			t.Errorf("enabled without a place for the consent (%q)", dir)
		}
		if id, _, _ := w.state(); id != "" {
			t.Errorf("%q: a refused enable left the state %q", dir, id)
		}
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminIntegrationEnable)
	w.p.App.Telemetry.StateDir = good
	w.enable()
	id, _, _ := w.state()
	if raw, err := os.ReadFile(w.consentFile()); err != nil || string(raw) != id+"\n" {
		t.Errorf("the consent %q, %v; want the instance ID %s", raw, err, id)
	}
	if info, err := os.Stat(w.consentFile()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the consent: %v, %v", info, err)
	}
}

// Telemetry goes out once a day at its minute. A failure waits for the next
// day, a minute that passed while the panel was down is made up for, and
// nothing goes out after disable.
//
// Task: TASK-0543 AC-03
func TestTelemetrySchedule(t *testing.T) {
	w := newWorld(t)
	w.enable()
	want := func(what string, n int, status string) {
		t.Helper()
		if _, _, got := w.state(); len(w.sent()) != n || got != status {
			t.Fatalf("%s: %d sendings, the last one %q; want %d, %q", what, len(w.sent()), got, n, status)
		}
	}
	w.look()
	want("right after enable", 0, "")
	w.at(0, 14, 30)
	w.p.Clock.Advance(-time.Second)
	w.look()
	want("a second early", 0, "")
	w.p.Clock.Advance(time.Second)
	w.answers(http.StatusNoContent, func() {
		// Until the answer the sending counts as failed, and no transaction is
		// open.
		if _, _, status := w.state(); status != "failed" {
			t.Errorf("during the request the status is %q", status)
		}
		if open, err := paneltest.OpenTransactions(context.Background(), w.p.Pool); err != nil || len(open) != 0 {
			t.Errorf("open transactions during the request: %v, %v", open, err)
		}
	})
	w.look()
	want("at the minute", 1, "succeeded")
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminTelemetrySend, activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"bytes": len(w.sent()[0]), "status": "succeeded"}))
	if p, _ := w.preview(); p.LastSentAt == nil || !p.LastSentAt.Equal(w.p.Clock.Now()) || p.LastStatus == nil || *p.LastStatus != openapi.TelemetrySendSucceeded {
		t.Errorf("the preview after a sending: %v %v", p.LastSentAt, p.LastStatus)
	}
	w.p.Clock.Advance(time.Minute)
	w.look()
	w.p.Clock.Advance(23*time.Hour + 58*time.Minute)
	w.look()
	want("the rest of the day", 1, "succeeded")

	sent := 1
	for _, status := range []int{http.StatusInternalServerError, http.StatusTemporaryRedirect, http.StatusNotModified} {
		w.answers(status, nil)
		w.at(1, 14, 30)
		w.look()
		sent++
		want("a failure", sent, "failed")
		for range 5 {
			w.p.Clock.Advance(time.Hour)
			w.look()
		}
		want("no retry", sent, "failed")
	}
	activitytest.AssertRecorded(t, w.p.Pool, genactivity.AdminTelemetrySend, activitytest.Prop("status", "failed"))

	w.answers(http.StatusOK, nil)
	w.at(3, 14, 30)
	w.p.Clock.Advance(5 * time.Hour) // the panel was down for days
	w.look()
	w.look()
	want("a late start", sent+1, "succeeded")

	if res := w.post(w.p.SudoLogin(w.root), "/disable", nil); res.Status != http.StatusNoContent {
		t.Fatalf("disable: %d %s", res.Status, res.Body)
	}
	for range 3 {
		w.p.Clock.Advance(24 * time.Hour)
		w.look()
	}
	want("after disable", sent+1, "succeeded")
}

type hookResolver struct {
	next safehttp.Resolver
	hook func()
}

func (r *hookResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if r.hook != nil {
		r.hook()
	}
	return r.next.LookupNetIP(ctx, network, host)
}

// Telemetry that is turned off while the panel looks the target up is not sent
// and not recorded as sent.
//
// Task: TASK-0543 AC-01
func TestTelemetryTurnedOffDuringTheLookup(t *testing.T) {
	w := newWorld(t)
	r := &hookResolver{next: w.web.Config.Resolver}
	cfg := w.web.Config
	cfg.Resolver = r
	client, err := logupload.NewClient(cfg, func(context.Context) ([]netip.AddrPort, []netip.Addr, error) { return nil, nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	w.p.App.Telemetry.Client = client
	for name, off := range map[string]func(){
		"turned off": func() {
			if err := w.p.App.Telemetry.Disable(t.Context(), paneltest.Subject(w.root)); err != nil {
				t.Error(err)
			}
		},
		"turned on anew": func() {
			p, err := w.p.App.Telemetry.Preview(t.Context())
			if err != nil {
				t.Error(err)
			}
			if err := w.p.App.Telemetry.Enable(t.Context(), paneltest.Subject(w.root), p.Sha256); err != nil {
				t.Error(err)
			}
		},
	} {
		w.admin = w.p.SudoLogin(w.root)
		w.enable()
		w.at(1, 3, 0)
		looked := false
		r.hook = func() {
			r.hook, looked = nil, true
			off()
		}
		w.look()
		if d := w.web.Dials(); !looked || len(d) != 0 || len(w.sent()) != 0 {
			t.Errorf("%s: %d sendings, connections %v (looked up: %v)", name, len(w.sent()), d, looked)
		}
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminTelemetrySend)
}

// A private address needs the exception of telemetry; the one of the paste
// target does not count.
//
// Task: TASK-0543 AC-03
func TestTelemetryToAPrivateTarget(t *testing.T) {
	w := newWorld(t)
	w.set(map[string]any{"integrations.telemetry.url": "https://" + w.web.Server.Listener.Addr().String() + "/report", "integrations.paste.allow_private_network": true})
	w.enable()
	w.at(1, 0, 0)
	w.look()
	if _, _, status := w.state(); len(w.sent()) != 0 || status != "failed" {
		t.Errorf("%d sendings, %q; want none", len(w.sent()), status)
	}
	w.set(map[string]any{"integrations.telemetry.allow_private_network": true})
	w.at(1, 0, 0)
	w.look()
	if _, _, status := w.state(); len(w.sent()) != 1 || status != "succeeded" {
		t.Errorf("%d sendings, %q; want one", len(w.sent()), status)
	}
	if strings.Contains(w.p.Logs.String(), w.web.Server.Listener.Addr().String()) {
		t.Error("the log names the address of the target")
	}
}

// The panel looks every minute by itself, and a look that fails is not repeated.
//
// Task: TASK-0543 AC-03
func TestTelemetryJob(t *testing.T) {
	jobs := telemetry.Periodic()
	if len(jobs) != 1 || telemetry.SendEvery != time.Minute {
		t.Fatalf("%d jobs, every %s", len(jobs), telemetry.SendEvery)
	}
	w := newWorldWith(t, paneltest.Options{Workers: 1})
	w.enable()
	w.at(1, 0, 0)
	if _, err := w.p.App.River.Insert(t.Context(), telemetry.SendArgs{}, nil); err != nil {
		t.Fatal(err)
	}
	paneltest.Eventually(t, 20*time.Second, "the job has sent the payload", func() bool { return len(w.sent()) == 1 })
}

func code(err error) apierrors.Code {
	if p, ok := errors.AsType[*problem.Error](err); ok {
		return p.Code
	}
	return ""
}

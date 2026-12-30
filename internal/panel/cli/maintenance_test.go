package cli_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// cliRunner runs the halvo CLI against p's database in dev mode; the flag
// parser stops at the first positional argument, so --dev goes before
// the last argument when last is true.
func cliRunner(t *testing.T, p *paneltest.Panel) func(last bool, args ...string) (int, string, string) {
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: p.PublicURL.String()}
	return func(last bool, args ...string) (int, string, string) {
		t.Helper()
		if last {
			n := len(args) - 1
			args = append(append(args[:n:n], "--dev"), args[n])
		} else {
			args = append(args, "--dev")
		}
		var out, errOut bytes.Buffer
		code := cli.Main(context.Background(), args, cli.IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
			Env: func(k string) string { return env[k] }, Clock: p.Clock})
		return code, out.String(), errOut.String()
	}
}

// SPEC-0014 AC-08, D24, D64 (P-BASE-10): `halvo node update` renames a
// node and changes its public URL through infra.UpdateNodeIdentity,
// recording admin:node.update with the changed fields and the system
// actor; an unchanged value records nothing; an unknown node and an empty
// change are refused.
// AC: SPEC-0014 AC-08
func TestNodeUpdate(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := cliRunner(t, p)
	nodeID, _ := p.CreateNode("before")
	taken, _ := p.CreateNode("taken")
	other, err := p.App.Infra.GetNode(context.Background(), nil, taken)
	if err != nil {
		t.Fatal(err)
	}

	before := activitytest.LastID(t, p.Pool)
	code, out, errOut := run(true, "node", "update", "--name", "after", nodeID)
	if code != 0 || !strings.Contains(out, "updated: name") {
		t.Fatalf("rename: %d %s %s", code, out, errOut)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before), activitytest.HasSubject("node", nodeID),
		activitytest.Actor(genactivity.SystemActor, ""), activitytest.Props(map[string]any{"changed": []string{"name"}}))
	if !strings.Contains(errOut, "os_user") {
		t.Fatalf("the change does not log the OS user: %s", errOut)
	}
	before = activitytest.LastID(t, p.Pool)
	if code, out, errOut = run(true, "node", "update", "--name", "after", "--public-url", "https://NODE.Example.test/", nodeID); code != 0 || !strings.Contains(out, "public_url: https://node.example.test") {
		t.Fatalf("public URL: %d %s %s", code, out, errOut)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before), activitytest.Props(map[string]any{"changed": []string{"public_url"}}))
	n, err := p.App.Infra.GetNode(context.Background(), nil, nodeID)
	if err != nil || n.Name != "after" || n.PublicURL != "https://node.example.test" {
		t.Fatalf("stored %+v %v", n, err)
	}
	before = activitytest.LastID(t, p.Pool)
	if code, out, _ = run(true, "node", "update", "--name", "after", nodeID); code != 0 || !strings.Contains(out, "unchanged") {
		t.Fatalf("unchanged: %d %s", code, out)
	}
	activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before))
	for name, args := range map[string][]string{
		"no field":     {"node", "update", nodeID},
		"unknown node": {"node", "update", "--name", "x", "nod_00000000000000000000000000"},
		"name taken":   {"node", "update", "--name", "taken", nodeID},
		"address used": {"node", "update", "--public-url", other.PublicURL, nodeID},
		"no node ID":   {"node", "update", "--name", "x", "--dev"},
	} {
		if code, _, _ := run(name != "no node ID", args...); code == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

// SPEC-0014 AC-08, D27 (task AC 2): the CLI's node update and the HTTP
// createNode share the domain validation infra.ValidateNodeInput: every
// refused input is validation_failed on both, and both store the same
// normalized URL.
// AC: SPEC-0014 AC-08
func TestNodeInputValidationShared(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := cliRunner(t, p)
	nodeID, _ := p.CreateNode("shared")
	cookie := p.SudoLogin(p.CreateUser("rootadmin", true))
	for name, in := range map[string]struct{ name, url string }{
		"ftp URL":           {"ok-name", "ftp://node.example.test"},
		"URL with path":     {"ok-name", "https://node.example.test/panel"},
		"URL with userinfo": {"ok-name", "https://u:p@node.example.test"},
		"URL with query":    {"ok-name", "https://node.example.test?x=1"},
		"blank name":        {"   ", "https://node.example.test"},
		"control in name":   {"a\x01b", "https://node.example.test"},
		"long name":         {strings.Repeat("n", 65), "https://node.example.test"},
	} {
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: cookie,
			Body: map[string]any{"name": in.name, "public_url": in.url}})
		code, _, errOut := run(true, "node", "update", "--name", in.name, "--public-url", in.url, nodeID)
		if res.Code() != "validation_failed" || code != 1 || !strings.Contains(errOut, "validation_failed") {
			t.Errorf("%s: HTTP %d %s, CLI %d %s", name, res.Status, res.Code(), code, errOut)
		}
	}
	// The CLI first: createNode takes the address of another node, an update
	// does not (TASK-0704).
	if code, _, errOut := run(true, "node", "update", "--public-url", "https://Mixed.Example.test/", nodeID); code != 0 {
		t.Fatalf("CLI: %d %s", code, errOut)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes", Cookie: cookie,
		Body: map[string]any{"name": "via-http", "public_url": "https://Mixed.Example.test/"}})
	var created struct {
		Node struct {
			PublicURL string `json:"public_url"`
		} `json:"node"`
	}
	res.JSON(t, &created)
	httpURL := created.Node.PublicURL
	n, err := p.App.Infra.GetNode(context.Background(), nil, nodeID)
	if err != nil || httpURL != "https://mixed.example.test" || n.PublicURL != httpURL {
		t.Fatalf("normalized: HTTP %q, CLI %q (%v)", httpURL, n.PublicURL, err)
	}
}

// SPEC-0014 AC-08, D24, D64 (P-BASE-09/10): `halvo maintenance cleanup`
// runs every prune job once, reports the deleted rows and records
// admin:maintenance.cleanup (jobs, deleted_rows) with the system actor.
// AC: SPEC-0014 AC-08
func TestMaintenanceCleanup(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := cliRunner(t, p)
	u := p.CreateUser("notified", false)
	old := p.Clock.Now().AddDate(0, 0, -120)
	for _, id := range []string{"ntf_00000000000000000000000001", "ntf_00000000000000000000000002"} {
		if _, err := p.Pool.Exec(context.Background(), `INSERT INTO notifications.notifications (id, user_id, kind, params, created_at) VALUES ($1, $2, 'node_offline', '{}', $3)`,
			id, u.ID, old); err != nil {
			t.Fatal(err)
		}
	}
	before := activitytest.LastID(t, p.Pool)
	code, out, errOut := run(false, "maintenance", "cleanup")
	if code != 0 || !strings.Contains(out, "deleted_rows: 2") || !strings.Contains(out, "notifications") {
		t.Fatalf("cleanup: %d %s %s", code, out, errOut)
	}
	jobs := []string{app.CleanupJobPlatform, app.CleanupJobPartitions, "schedule_runs", "webhook_deliveries", "mail_outbox", "auth_client_data", "notifications"}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMaintenanceCleanup, activitytest.After(before), activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"jobs": jobs, "deleted_rows": 2}))
	var left int
	if err := p.Pool.QueryRow(context.Background(), `SELECT count(*) FROM notifications.notifications WHERE user_id = $1`, u.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d notifications left (%v)", left, err)
	}
	// A second run deletes nothing and still records the run.
	before = activitytest.LastID(t, p.Pool)
	if code, out, _ = run(false, "maintenance", "cleanup"); code != 0 || !strings.Contains(out, "deleted_rows: 0") {
		t.Fatalf("second cleanup: %d %s", code, out)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminMaintenanceCleanup, activitytest.After(before), activitytest.Prop("deleted_rows", 0))
	if code, _, _ = run(false, "maintenance", "cleanup", "extra"); code == 0 {
		t.Fatal("an extra argument was accepted")
	}
}

// SPEC-0014 D70, AC-02 (TASK-0183): `halvo node update --maintenance on|off`
// switches the maintenance mode through infra.SetNodeMaintenance, records
// admin:node.update with changed [maintenance_mode] and the system actor,
// records nothing for an unchanged mode, combines with --name, and refuses
// a value other than on or off.
// AC: SPEC-0014 AC-02
func TestNodeUpdateMaintenance(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	run := cliRunner(t, p)
	nodeID, _ := p.CreateNode("maint")
	mode := func() bool {
		var on bool
		if err := p.Pool.QueryRow(context.Background(), `SELECT maintenance_mode FROM infra.nodes WHERE id = $1`, nodeID).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	before := activitytest.LastID(t, p.Pool)
	if code, out, errOut := run(true, "node", "update", "--maintenance", "on", nodeID); code != 0 || !strings.Contains(out, "updated: maintenance_mode") || !mode() {
		t.Fatalf("on: %d %s %s", code, out, errOut)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before), activitytest.HasSubject("node", nodeID),
		activitytest.Actor(genactivity.SystemActor, ""), activitytest.Props(map[string]any{"changed": []string{"maintenance_mode"}}))

	before = activitytest.LastID(t, p.Pool)
	if code, out, _ := run(true, "node", "update", "--maintenance", "on", nodeID); code != 0 || !strings.Contains(out, "unchanged") {
		t.Fatalf("on again: %d %s", code, out)
	}
	activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before))

	if code, out, errOut := run(true, "node", "update", "--name", "maint-2", "--maintenance", "off", nodeID); code != 0 ||
		!strings.Contains(out, "updated: name, maintenance_mode") || mode() {
		t.Fatalf("rename and off: %d %s %s", code, out, errOut)
	}
	for _, value := range []string{"true", "ON", ""} {
		if code, _, _ := run(true, "node", "update", "--maintenance", value, nodeID); code == 0 {
			t.Errorf("--maintenance %q accepted", value)
		}
	}
	if code, _, _ := run(true, "node", "update", "--maintenance", "on", "nod_00000000000000000000000000"); code == 0 {
		t.Error("unknown node accepted")
	}
	if mode() {
		t.Fatal("a refused call switched the mode")
	}
}

package cli_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// SPEC-0010 AC-03, D15, D38, D41 (P-BASE-10): the admin CLI on a running
// panel's database. user list shows the directory; set-root and delete
// act as the system actor through auth.Admin and stop at the root guard
// (409 last_root_admin); node create and token print the enrollment once;
// server power queues the normal commands per server (with their port
// holds) and prints every result; info shows versions, the database and
// the queue.
// AC: SPEC-0010 AC-03
func TestAdminCommands(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: p.PublicURL.String()}
	run := func(stdin string, args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := cli.Main(ctx, append(args, "--dev"), cli.IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut,
			Env: func(k string) string { return env[k] }, Clock: p.Clock})
		return code, out.String(), errOut.String()
	}
	// The flag parser stops at the first positional argument, so --dev
	// goes before it for the commands that take one.
	runPos := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		n := len(args) - 1
		code := cli.Main(ctx, append(append(args[:n:n], "--dev"), args[n]), cli.IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
			Env: func(k string) string { return env[k] }, Clock: p.Clock})
		return code, out.String(), errOut.String()
	}
	root := p.CreateUser("rootone", true)
	other := p.CreateUser("othertwo", false)

	code, out, errOut := run("", "user", "list")
	if code != 0 || !strings.Contains(out, "rootone") || !strings.Contains(out, "othertwo") || !strings.Contains(out, "USERNAME") {
		t.Fatalf("user list: %d %s %s", code, out, errOut)
	}
	if code, out, _ = run("", "user", "list", "--root-admin"); code != 0 || strings.Contains(out, "othertwo") {
		t.Fatalf("user list --root-admin: %d %s", code, out)
	}

	before := activitytest.LastID(t, p.Pool)
	if code, out, errOut = runPos("user", "set-root", other.Email); code != 0 || !strings.Contains(out, "now root admin") {
		t.Fatalf("set-root: %d %s %s", code, out, errOut)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserRootGrant, activitytest.After(before), activitytest.HasSubject("user", other.ID),
		activitytest.Actor(genactivity.SystemActor, ""))
	if !strings.Contains(errOut, "os_user") {
		t.Fatalf("the change does not log the OS user: %s", errOut)
	}
	if code, out, _ = runPos("user", "set-root", other.Username); code != 0 || !strings.Contains(out, "unchanged") {
		t.Fatalf("set-root again: %d %s", code, out)
	}
	if code, _, errOut = runPos("user", "set-root", "--off", other.Username); code != 0 {
		t.Fatalf("set-root --off: %d %s", code, errOut)
	}
	// The root guard: the last root admin keeps the flag and the account.
	if code, _, errOut = runPos("user", "set-root", "--off", root.Username); code != 1 || !strings.Contains(errOut, "last_root_admin") {
		t.Fatalf("revoke the last root: %d %s", code, errOut)
	}
	if code, _, errOut = runPos("user", "delete", root.Email); code != 1 || !strings.Contains(errOut, "last_root_admin") {
		t.Fatalf("delete the last root: %d %s", code, errOut)
	}
	before = activitytest.LastID(t, p.Pool)
	if code, _, errOut = runPos("user", "delete", other.Email); code != 0 {
		t.Fatalf("delete: %d %s", code, errOut)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminUserDelete, activitytest.After(before), activitytest.Actor(genactivity.SystemActor, ""))
	if code, _, _ = runPos("user", "delete", "nobody@example.test"); code != 1 {
		t.Fatal("deleted an unknown user")
	}

	// Nodes: create (system actor), list, a new token.
	before = activitytest.LastID(t, p.Pool)
	code, out, errOut = run("", "node", "create", "--name", "cli-node", "--public-url", "https://cli-node.example.test")
	if code != 0 || !strings.Contains(out, "enrollment_token: ") || !strings.Contains(out, "command: ") {
		t.Fatalf("node create: %d %s %s", code, out, errOut)
	}
	nodeID := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(out, "node_id: "), "\n", 2)[0])
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeCreate, activitytest.After(before), activitytest.HasSubject("node", nodeID),
		activitytest.Actor(genactivity.SystemActor, ""))
	if code, out, _ = run("", "node", "list"); code != 0 || !strings.Contains(out, nodeID) || !strings.Contains(out, "cli-node") {
		t.Fatalf("node list: %d %s", code, out)
	}
	if code, out, _ = runPos("node", "token", nodeID); code != 0 || !strings.Contains(out, "enrollment_token: ") {
		t.Fatalf("node token: %d %s", code, out)
	}
	delete(env, config.EnvPublicURL)
	if code, _, errOut = runPos("node", "token", nodeID); code != 1 || !strings.Contains(errOut, config.EnvPublicURL) {
		t.Fatalf("node token without the public URL: %d %s", code, errOut)
	}
	env[config.EnvPublicURL] = p.PublicURL.String()

	// server power on an online node with two ready servers and one
	// suspended: two queued commands with their start holds, one refusal.
	d := p.EnrollNode("power-node")
	d.MustHello(t)
	rootCookie := p.Login(root)
	var srv []string
	for range 3 {
		id, _ := p.CreateServer(rootCookie, d.NodeID, root.ID)
		srv = append(srv, id)
	}
	for _, id := range srv {
		if _, err := p.Pool.Exec(ctx, `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + srv[2] + "/suspension", Cookie: rootCookie,
		Body: map[string]any{"suspended": true}}); res.Status != http.StatusOK {
		t.Fatalf("suspend: %d %s", res.Status, res.Body)
	}
	d.MustHello(t)
	before = activitytest.LastID(t, p.Pool)
	code, out, errOut = run("", "server", "power", "--node", d.NodeID, "--action", "start", "--all")
	if code != 1 || strings.Count(out, "\tqueued\t") != 2 || !strings.Contains(out, srv[2]+"\trefused\tserver_suspended") {
		t.Fatalf("server power --all: %d %s %s", code, out, errOut)
	}
	if n := activitytest.Count(t, p.Pool, genactivity.ServerPowerStart, activitytest.After(before), activitytest.Actor(genactivity.SystemActor, "")); n != 2 {
		t.Fatalf("%d server:power.start events by system, want 2", n)
	}
	var cmds int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM servers.commands WHERE server_id = ANY($1) AND action = 'start' AND status = 'pending'`, srv[:2]).Scan(&cmds); err != nil || cmds != 2 {
		t.Fatalf("%d pending start commands (%v), want 2", cmds, err)
	}
	for _, bad := range [][]string{
		{"server", "power", "--node", d.NodeID, "--action", "explode", "--all"},
		{"server", "power", "--node", d.NodeID, "--action", "stop"},
		{"server", "power", "--node", "nope", "--action", "stop", "--all"},
	} {
		if code, _, _ := run("", bad...); code == 0 {
			t.Errorf("%v accepted", bad)
		}
	}
	if code, _, _ := runPos("server", "power", "--node", d.NodeID, "--action", "stop", "srv_00000000000000000000000000"); code == 0 {
		t.Error("a server of another node accepted")
	}

	code, out, errOut = run("", "info")
	if code != 0 || !strings.Contains(out, "panel: halvo") || !strings.Contains(out, "database: PostgreSQL") || !strings.Contains(out, "job queue: ") ||
		!strings.Contains(out, "health: ") {
		t.Fatalf("info: %d %s %s", code, out, errOut)
	}
}

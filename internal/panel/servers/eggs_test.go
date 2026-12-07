package servers_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

const (
	hiddenCanary = "HIDDEN-CANARY-7f3a"
	logCanary    = "LOGLINE-CANARY-91c2"
)

// eggFixture is a node with a connected stream, an egg with an install
// script and a server of it.
type eggFixture struct {
	*fixture
	eggID string
}

func newEggFixture(t *testing.T) *eggFixture {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	adminUser := p.CreateUser("admin", true)
	ownerUser := p.CreateUser("owner", false)
	f := &fixture{t: t, p: p, admin: p.Login(adminUser), owner: p.Login(ownerUser), adminUser: adminUser}
	f.d = p.EnrollNode("eggs")
	f.d.MustHello(t)
	e := p.CreateEgg(adminUser, paneltest.EggDefinition())
	ef := &eggFixture{fixture: f, eggID: e.ID}
	res := ef.newServer(map[string]any{"owner_id": ownerUser.ID, "variables": []any{
		map[string]any{"env_name": "SECRET_TOKEN", "value": hiddenCanary},
	}})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var s struct {
		ID          string `json:"id"`
		LastCommand struct {
			ID string `json:"id"`
		} `json:"last_command"`
	}
	res.JSON(t, &s)
	f.srv, f.create = s.ID, s.LastCommand.ID
	f.connect()
	return ef
}

func (f *eggFixture) newServer(extra map[string]any) paneltest.Response {
	f.t.Helper()
	body := map[string]any{"name": "egg server", "node_id": f.d.NodeID, "egg": "egg_id", "egg_id": f.eggID,
		"limits": map[string]int{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 2048}}
	for k, v := range extra {
		if v == nil {
			delete(body, k)
			continue
		}
		body[k] = v
	}
	return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: f.admin, Body: body})
}

type installRow struct {
	State, Command, Error *string
	Exit                  *int32
	Tail                  []byte
	Truncated             bool
	Runtime               string
}

func (f *eggFixture) install() installRow {
	f.t.Helper()
	var r installRow
	if err := f.p.Pool.QueryRow(context.Background(), `SELECT install_state, install_command_id, install_error_code, install_exit_code,
		install_log_tail, install_log_truncated, runtime_state FROM servers.servers WHERE id = $1`, f.srv).
		Scan(&r.State, &r.Command, &r.Error, &r.Exit, &r.Tail, &r.Truncated, &r.Runtime); err != nil {
		f.t.Fatal(err)
	}
	return r
}

func installResult(cmdID, code string, exit *int32, tail ...string) *daemonv1.ConnectRequest {
	res := paneltest.ResultMsg(cmdID, code)
	res.Install = &daemonv1.InstallOutcome{ExitCode: exit, LogTail: tail}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}
}

// provision delivers the create command and reports it succeeded; it
// returns the InstallServer command queued in the same transaction.
func (f *eggFixture) provision() string {
	f.t.Helper()
	f.deliver(f.create)
	f.expectCommand(f.create)
	f.send(paneltest.Accepted(f.create, f.p.Clock.Now().Add(10*time.Minute)), paneltest.Result(f.create, ""))
	r := f.install()
	if r.Command == nil || *r.State != "pending" {
		f.t.Fatalf("no install attempt after the create result: %+v", r)
	}
	return *r.Command
}

// AC-16: server create from an egg: D30 combinations, variables with
// pointers, labels and container_port defaulted and validated, skip_install,
// and the optional Server properties always present.
// AC: SPEC-0002 AC-16
func TestCreateFromEgg(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	other := f.p.CreateEgg(f.adminUser, paneltest.EggDefinition())
	cases := []struct {
		name    string
		extra   map[string]any
		status  int
		pointer string
	}{
		{"egg_id without egg_id", map[string]any{"egg_id": nil}, 422, "/egg_id"},
		{"test egg with egg_id", map[string]any{"egg": "halvo-test-server"}, 422, "/egg_id"},
		{"unknown egg value", map[string]any{"egg": "minecraft"}, 422, "/egg"},
		{"malformed egg_id", map[string]any{"egg_id": "egg_x"}, 422, "/egg_id"},
		{"egg missing", map[string]any{"egg_id": "egg_01m834d12we2e8b2v8d8353hcz"}, 404, ""},
		{"unknown variable", map[string]any{"variables": []any{map[string]any{"env_name": "NOPE", "value": "x"}}}, 422, "/variables/0/env_name"},
		{"duplicate variable", map[string]any{"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": "a"},
			map[string]any{"env_name": "SECRET_TOKEN", "value": "b"}}}, 422, "/variables/1/env_name"},
		{"invalid value", map[string]any{"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": "a\nb"}}}, 422, "/variables/0/value"},
		{"required empty", map[string]any{"variables": []any{map[string]any{"env_name": "HALVO_TEST_GREETING", "value": ""}}}, 422, "/variables/0/value"},
		{"value over 4 KiB", map[string]any{"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": strings.Repeat("v", 4097)}}}, 422, "/variables/0/value"},
		{"unknown member", map[string]any{"variables": []any{map[string]any{"env_name": "SECRET_TOKEN", "value": "a", "x": 1}}}, 422, "/variables/0/x"},
		{"unknown image label", map[string]any{"image_label": "Nope"}, 422, "/image_label"},
		{"unknown startup label", map[string]any{"startup_label": "Nope"}, 422, "/startup_label"},
		{"port too low", map[string]any{"container_port": 1023}, 422, "/container_port"},
		{"port too high", map[string]any{"container_port": 65536}, 422, "/container_port"},
		{"skip_install not a boolean", map[string]any{"skip_install": "yes"}, 422, "/skip_install"},
	}
	count := func() string {
		var s string
		_ = f.p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.servers) || '/' || (SELECT count(*) FROM servers.server_variables) || '/' ||
			(SELECT count(*) FROM servers.commands) || '/' || (SELECT count(*) FROM river_job)`).Scan(&s)
		return s
	}
	before := count()
	for _, c := range cases {
		res := f.newServer(c.extra)
		if res.Status != c.status {
			t.Errorf("%s: %d %s", c.name, res.Status, res.Body)
		}
		if c.pointer != "" && !strings.Contains(string(res.Body), `"pointer":"`+c.pointer+`"`) {
			t.Errorf("%s: no field error at %s: %s", c.name, c.pointer, res.Body)
		}
		if strings.Contains(string(res.Body), "b\"") && strings.Contains(c.name, "invalid") {
			t.Errorf("%s: value echoed", c.name)
		}
	}
	if after := count(); after != before {
		t.Fatalf("rejected creates had side effects: %s → %s", before, after)
	}
	// Defaults: first labels, default_port; explicit values are kept.
	res := f.newServer(map[string]any{"egg_id": other.ID})
	if res.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Status, res.Body)
	}
	var raw map[string]any
	res.JSON(t, &raw)
	for _, k := range []string{"egg_id", "image_label", "startup_label", "container_port", "install_state", "install_error_type"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("response lacks %s: %s", k, res.Body)
		}
	}
	if raw["egg"] != "egg_id" || raw["egg_id"] != other.ID || raw["image_label"] != "Test server" || raw["startup_label"] != "Default" ||
		raw["container_port"] != float64(25565) || raw["install_state"] != "pending" || raw["install_error_type"] != nil {
		t.Errorf("defaults: %s", res.Body)
	}
	res = f.newServer(map[string]any{"container_port": 30000, "image_label": "Test server", "startup_label": "Default", "skip_install": true})
	res.JSON(t, &raw)
	if res.Status != http.StatusCreated || raw["container_port"] != float64(30000) || raw["install_state"] != "skipped" {
		t.Errorf("explicit values: %d %s", res.Status, res.Body)
	}
	// The test-server egg (D30): no egg_id, no install script → skipped.
	res = f.newServer(map[string]any{"egg": "halvo-test-server", "egg_id": nil})
	res.JSON(t, &raw)
	if res.Status != http.StatusCreated || raw["egg"] != "halvo-test-server" || raw["install_state"] != "skipped" {
		t.Errorf("test egg: %d %s", res.Status, res.Body)
	}
	// The stored values: given ones and defaults.
	var vals []string
	rows, err := f.p.Pool.Query(ctx, "SELECT env_name || '=' || value FROM servers.server_variables WHERE server_id = $1 ORDER BY env_name", f.srv)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var v string
		_ = rows.Scan(&v)
		vals = append(vals, v)
	}
	if !slices.Equal(vals, []string{"HALVO_TEST_GREETING=Halvo test server", "SECRET_TOKEN=" + hiddenCanary}) {
		t.Errorf("stored values %q", vals)
	}
}

// AC-16: server, variables, command and job are one transaction; a forced
// rollback leaves none of them.
// AC: SPEC-0002 AC-16
func TestCreateFromEggRollback(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	count := func() string {
		var s string
		_ = f.p.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM servers.servers) || '/' || (SELECT count(*) FROM servers.server_variables) || '/' ||
			(SELECT count(*) FROM servers.commands) || '/' || (SELECT count(*) FROM river_job)`).Scan(&s)
		return s
	}
	before := count()
	f.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error { return errors.New("forced rollback") })
	if res := f.newServer(nil); res.Status != http.StatusInternalServerError {
		t.Fatalf("forced rollback: %d %s", res.Status, res.Body)
	}
	f.p.App.Servers.SetBeforeCommit(nil)
	if after := count(); after != before {
		t.Fatalf("rollback left rows: %s → %s", before, after)
	}
}

// AC-17: a successful CreateServer result queues InstallServer in the same
// transaction as the current attempt; accepted → running; the result sets
// succeeded/failed with exit code and tail; lost results become
// command_lost and are replaced by late ones; runtime_state never changes.
// AC: SPEC-0002 AC-17
// AC: SPEC-0002 AC-21
func TestInstallLifecycle(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	// CreateServer fails → install stays pending, nothing queued.
	install := f.provision()
	var action, status string
	if err := f.p.Pool.QueryRow(ctx, "SELECT action, status FROM servers.commands WHERE id = $1", install).Scan(&action, &status); err != nil {
		t.Fatal(err)
	}
	if action != "install" || status != "pending" {
		t.Fatalf("install command: %s %s", action, status)
	}
	// Delivery sends InstallServer{reinstall: false}.
	f.deliver(install)
	cmd := f.expectCommand(install)
	if is := cmd.GetInstallServer(); is == nil || is.GetReinstall() || is.GetServerId() != f.srv || is.GetGeneration() != 1 {
		t.Fatalf("delivered %v", cmd)
	}
	before := f.install().Runtime
	f.send(paneltest.Accepted(install, f.p.Clock.Now().Add(31*time.Minute)))
	if r := f.install(); *r.State != "running" {
		t.Fatalf("after accepted: %+v", r)
	}
	// Lost: 60 s after the execution deadline without a result.
	f.p.Clock.Advance(32 * time.Minute)
	f.send(paneltest.Heartbeat())
	if err := f.p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if r := f.install(); *r.State != "failed" || *r.Error != "command_lost" {
		t.Fatalf("after lost: %+v", r)
	}
	// SPEC-0008 D5: the panel settles the attempt; no installer exit code.
	activitytest.AssertOne(t, f.p.Pool, genactivity.ServerInstallFinish, activitytest.Server(f.srv), activitytest.Actor(genactivity.SystemActor, ""),
		activitytest.Props(map[string]any{"succeeded": false, "exit_code": -1}))
	// The late result replaces command_lost: failed with exit code and tail.
	three := int32(3)
	f.send(installResult(install, "install_failed", &three, "line 1", logCanary))
	r := f.install()
	if *r.State != "failed" || *r.Error != "install_failed" || r.Exit == nil || *r.Exit != 3 || !strings.Contains(string(r.Tail), logCanary) {
		t.Fatalf("after failed result: %+v %s", r, r.Tail)
	}
	if r.Runtime != before {
		t.Fatalf("an install result changed runtime_state: %s → %s", before, r.Runtime)
	}
	activitytest.AssertOne(t, f.p.Pool, genactivity.ServerInstallFinish, activitytest.Server(f.srv), activitytest.Props(map[string]any{"succeeded": false, "exit_code": 3}))
	// AC-21: no client response shows the log line or a variable value.
	f.clientLeakCheck()
	// Start after a failed install → server_not_ready; reinstall → succeeded.
	if st, code, _ := f.power("start"); st != http.StatusConflict || code != "server_not_ready" {
		t.Fatalf("start after failed install: %d %s", st, code)
	}
	re := f.reinstall()
	if re.Status != http.StatusAccepted {
		t.Fatalf("reinstall: %d %s", re.Status, re.Body)
	}
	var q struct {
		CommandID string `json:"command_id"`
	}
	re.JSON(t, &q)
	f.deliver(q.CommandID)
	if c := f.expectCommand(q.CommandID); !c.GetInstallServer().GetReinstall() {
		t.Fatalf("reinstall delivered %v", c)
	}
	zero := int32(0)
	f.send(paneltest.Accepted(q.CommandID, f.p.Clock.Now().Add(31*time.Minute)), installResult(q.CommandID, "", &zero, "done"))
	if r := f.install(); *r.State != "succeeded" || r.Error != nil || *r.Exit != 0 {
		t.Fatalf("after reinstall: %+v", r)
	}
	activitytest.AssertOne(t, f.p.Pool, genactivity.ServerReinstallFinish, activitytest.Server(f.srv), activitytest.Props(map[string]any{"succeeded": true, "exit_code": 0}))
	// D56: the admin reinstall (admin outside the server) is server:reinstall with actor_is_admin.
	activitytest.AssertOne(t, f.p.Pool, genactivity.ServerReinstall, activitytest.Server(f.srv), activitytest.Actor(genactivity.UserActor, f.adminUser.ID), activitytest.Admin(true))
	if st, _, _ := f.power("start"); st != http.StatusAccepted {
		t.Fatalf("start after succeeded install: %d", st)
	}
}

// AC-17 (D43): results of two attempts arriving in reverse order leave the
// newer attempt's state and record the older one as history only.
// AC: SPEC-0002 AC-17
func TestInstallAttemptsReverseOrder(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	first := f.provision()
	f.deliver(first)
	f.expectCommand(first)
	f.send(paneltest.Accepted(first, f.p.Clock.Now().Add(31*time.Minute)))
	// The first attempt is stuck; an admin marks it failed by expiry of a
	// later reinstall path: here the stored state is set as if it failed.
	if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET install_state = 'failed', install_error_code = 'install_timeout' WHERE id = $1", f.srv); err != nil {
		t.Fatal(err)
	}
	second := f.reinstallID()
	f.deliver(second)
	f.expectCommand(second)
	one := int32(1)
	zero := int32(0)
	// The newer attempt's result arrives first, the older one afterwards.
	f.send(paneltest.Accepted(second, f.p.Clock.Now().Add(31*time.Minute)), installResult(second, "", &zero, "new attempt"))
	f.send(installResult(first, "install_failed", &one, "old attempt"))
	r := f.install()
	if *r.Command != second || *r.State != "succeeded" || *r.Exit != 0 || !strings.Contains(string(r.Tail), "new attempt") {
		t.Fatalf("state of the newer attempt not kept: %+v %s", r, r.Tail)
	}
	var st string
	var code *string
	var exit *int32
	var tail []byte
	if err := f.p.Pool.QueryRow(ctx, "SELECT status, error_code, install_exit_code, install_log_tail FROM servers.commands WHERE id = $1", first).
		Scan(&st, &code, &exit, &tail); err != nil {
		t.Fatal(err)
	}
	if st != "failed" || *code != "install_failed" || *exit != 1 || !strings.Contains(string(tail), "old attempt") {
		t.Fatalf("older attempt history: %s %v %v %s", st, code, exit, tail)
	}
	// D43: only the current attempt's result finishes an install.
	activitytest.AssertNotRecorded(t, f.p.Pool, genactivity.ServerInstallFinish)
	activitytest.AssertOne(t, f.p.Pool, genactivity.ServerReinstallFinish, activitytest.Prop("succeeded", true))
}

// AC-17: S-04 / SPEC-0001 D27: install results of another node are dropped.
// AC: SPEC-0002 AC-17
func TestInstallResultOtherNode(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	install := f.provision()
	other := f.p.EnrollNode("other")
	other.MustHello(t)
	s := other.Connect(t)
	defer s.Close()
	zero := int32(0)
	if err := s.Send(installResult(install, "", &zero, "x")); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(paneltest.Event(other.Epoch, 1, f.srv, daemonv1.ServerState_SERVER_STATE_RUNNING)); err != nil {
		t.Fatal(err)
	}
	for {
		m, err := s.Next(t)
		if err != nil {
			t.Fatal(err)
		}
		if m.GetEventAck() != nil {
			break
		}
	}
	if r := f.install(); *r.State != "pending" {
		t.Fatalf("a foreign node changed the install: %+v", r)
	}
}

// AC-18: the power gate and reinstall checks; an InstallServer that expires
// unaccepted fails the install with command_expired.
// AC: SPEC-0002 AC-18
func TestPowerGateAndReinstall(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	// provisioning pending: reinstall and start are not ready.
	if re := f.reinstall(); re.Status != http.StatusConflict || re.Code() != "server_not_ready" {
		t.Fatalf("reinstall before provisioning: %d %s", re.Status, re.Body)
	}
	install := f.provision()
	for _, state := range []string{"pending", "running"} {
		if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET install_state = $2 WHERE id = $1", f.srv, state); err != nil {
			t.Fatal(err)
		}
		if st, code, _ := f.power("start"); st != http.StatusConflict || code != "server_installing" {
			t.Errorf("start while %s: %d %s", state, st, code)
		}
		if re := f.reinstall(); re.Status != http.StatusConflict || re.Code() != "server_installing" {
			t.Errorf("reinstall while %s: %d %s", state, re.Status, re.Body)
		}
		if st, _, _ := f.power("stop"); st != http.StatusAccepted {
			t.Errorf("stop while %s: %d (stop is not gated)", state, st)
		}
	}
	for _, state := range []string{"succeeded", "skipped"} {
		if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET install_state = $2 WHERE id = $1", f.srv, state); err != nil {
			t.Fatal(err)
		}
		st, code, cmd := f.power("start")
		if st != http.StatusAccepted {
			t.Errorf("start while %s: %d %s", state, st, code)
		}
		// Resolve it: one unresolved start at a time (SPEC-0005 D59, D66).
		if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.commands SET status = 'failed', error_code = 'start_canceled' WHERE id = $1", cmd); err != nil {
			t.Fatal(err)
		}
	}
	// Expiry of an unaccepted InstallServer (here the first attempt, made
	// current again).
	if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET install_state = 'pending', install_command_id = $2 WHERE id = $1", f.srv, install); err != nil {
		t.Fatal(err)
	}
	f.p.Clock.Advance(servers.InstallExpiry + time.Second)
	if err := f.p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if r := f.install(); *r.State != "failed" || *r.Error != "command_expired" {
		t.Fatalf("after expiry: %+v", r)
	}
	// Node offline (the sessions expired with the clock: log in again).
	f.admin = f.p.Login(f.adminUser)
	if re := f.reinstall(); re.Status != http.StatusConflict || re.Code() != "node_offline" {
		t.Fatalf("reinstall offline: %d %s", re.Status, re.Body)
	}
	f.send(paneltest.Heartbeat())
	if re := f.reinstall(); re.Status != http.StatusAccepted {
		t.Fatalf("reinstall: %d %s", re.Status, re.Body)
	}
	// Only admins reinstall.
	other := f.p.Login(f.p.CreateUser("someone", false))
	res := f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + f.srv + "/reinstall", Cookie: other})
	if res.Status != http.StatusForbidden {
		t.Fatalf("owner reinstall: %d", res.Status)
	}
}

// AC-18: a start and a reinstall sent in parallel are serialized by the
// server row lock: the start waits for the reinstall and then sees the
// pending install.
// AC: SPEC-0002 AC-18
func TestStartReinstallRace(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	f.provision()
	if _, err := f.p.Pool.Exec(ctx, "UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", f.srv); err != nil {
		t.Fatal(err)
	}
	locked, release := make(chan struct{}), make(chan struct{})
	f.p.App.Servers.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		close(locked)
		<-release
		return nil
	})
	reDone := make(chan paneltest.Response, 1)
	go func() { reDone <- f.reinstall() }()
	paneltest.Wait(t, locked)
	f.p.App.Servers.SetBeforeCommit(nil)
	startDone := make(chan int, 1)
	go func() {
		st, _, _ := f.power("start")
		startDone <- st
	}()
	f.p.WaitReadyOrBlocked(t, make(chan struct{}))
	select {
	case st := <-startDone:
		t.Fatalf("start finished while the reinstall held the row lock: %d", st)
	default:
	}
	close(release)
	if re := <-reDone; re.Status != http.StatusAccepted {
		t.Fatalf("reinstall: %d %s", re.Status, re.Body)
	}
	if st := <-startDone; st != http.StatusConflict {
		t.Fatalf("start after the reinstall: %d, want 409 server_installing", st)
	}
}

func (f *eggFixture) reinstall() paneltest.Response {
	f.t.Helper()
	return f.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + f.srv + "/reinstall", Cookie: f.admin})
}

func (f *eggFixture) reinstallID() string {
	f.t.Helper()
	res := f.reinstall()
	if res.Status != http.StatusAccepted {
		f.t.Fatalf("reinstall: %d %s", res.Status, res.Body)
	}
	var q struct {
		CommandID string `json:"command_id"`
	}
	res.JSON(f.t, &q)
	return q.CommandID
}

// clientLeakCheck is AC-21: no client response (list, server, power,
// console token) contains a variable value or an install log line.
func (f *eggFixture) clientLeakCheck() {
	f.t.Helper()
	for _, req := range []paneltest.Request{
		{Method: http.MethodGet, Path: "/api/client/servers", Cookie: f.owner},
		{Method: http.MethodGet, Path: "/api/client/servers/" + f.srv, Cookie: f.owner},
		{Method: http.MethodPost, Path: "/api/client/servers/" + f.srv + "/power", Cookie: f.owner, Body: map[string]string{"action": "stop"}},
		{Method: http.MethodPost, Path: "/api/client/servers/" + f.srv + "/console-token", Cookie: f.owner},
		{Method: http.MethodGet, Path: "/api/client/servers", Cookie: f.admin},
	} {
		res := f.p.Do(req)
		if strings.Contains(string(res.Body), hiddenCanary) || strings.Contains(string(res.Body), logCanary) || strings.Contains(string(res.Body), "Halvo test server\"") {
			f.t.Errorf("%s %s leaks a value or log line: %s", req.Method, req.Path, res.Body)
		}
	}
	if logs := f.p.Logs.String(); strings.Contains(logs, hiddenCanary) {
		f.t.Errorf("the hidden value is in the logs")
	}
}

// AC-21: AdminServer shows variables (also hidden), install status and
// tail to admin.servers.read only; captured logs never contain a hidden
// value.
// AC: SPEC-0002 AC-21
func TestAdminServer(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	install := f.provision()
	f.deliver(install)
	f.expectCommand(install)
	two := int32(2)
	f.send(paneltest.Accepted(install, f.p.Clock.Now().Add(31*time.Minute)), installResult(install, "install_failed", &two, "a", logCanary))
	res := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + f.srv, Cookie: f.admin})
	if res.Status != http.StatusOK {
		t.Fatalf("admin server: %d %s", res.Status, res.Body)
	}
	var v struct {
		Server struct {
			ID           string `json:"id"`
			InstallState string `json:"install_state"`
		} `json:"server"`
		Variables []struct {
			EnvName    string `json:"env_name"`
			Name       string `json:"name"`
			Value      string `json:"value"`
			UserAccess string `json:"user_access"`
		} `json:"variables"`
		Install struct {
			State            string   `json:"state"`
			AttemptCommandID *string  `json:"attempt_command_id"`
			ErrorType        *string  `json:"error_type"`
			ExitCode         *int     `json:"exit_code"`
			LogTail          []string `json:"log_tail"`
			LogTruncated     bool     `json:"log_truncated"`
			FinishedAt       *string  `json:"finished_at"`
		} `json:"install"`
	}
	res.JSON(t, &v)
	if v.Server.ID != f.srv || v.Install.State != "failed" || *v.Install.AttemptCommandID != install || *v.Install.ExitCode != 2 ||
		!slices.Equal(v.Install.LogTail, []string{"a", logCanary}) || v.Install.ErrorType == nil || v.Install.FinishedAt == nil {
		t.Fatalf("admin server: %s", res.Body)
	}
	var hidden bool
	for _, x := range v.Variables {
		if x.EnvName == "SECRET_TOKEN" && x.Value == hiddenCanary && x.UserAccess == "hidden" {
			hidden = true
		}
	}
	if !hidden {
		t.Fatalf("hidden variable not shown to the admin: %s", res.Body)
	}
	if r := f.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + f.srv, Cookie: f.owner}); r.Status != http.StatusForbidden {
		t.Fatalf("owner: %d", r.Status)
	}
	f.clientLeakCheck()
}

// AC-19: GetServer builds the full spec from the egg; another node's
// server is not_found.
// AC: SPEC-0002 AC-19
func TestGetServerSpecFromEgg(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	res, err := f.d.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: f.srv})
	if err != nil {
		t.Fatal(err)
	}
	s := res.GetServer()
	def := paneltest.EggDefinition()
	if s.GetImage() != def.Images[0].Ref || !slices.Equal(s.GetStartupArgv(), def.Startup[0].Argv) ||
		s.GetEnvironment()["SECRET_TOKEN"] != hiddenCanary || s.GetEnvironment()["HALVO_TEST_GREETING"] != "Halvo test server" ||
		!slices.Equal(s.GetRedactedVariables(), []string{"SECRET_TOKEN"}) || s.GetContainerPort() != 25565 ||
		s.GetInstall().GetImage() != def.Install.Image || s.GetInstall().GetShell() != daemonv1.InstallShell_INSTALL_SHELL_SH ||
		s.GetInstall().GetTimeoutSeconds() != 600 || s.GetStarted().GetSubstrings()[0] != "Halvo test server ready" ||
		s.GetStartedPattern() != "" || s.GetStop().GetStdinCommand() != "stop" || s.GetGeneration() != 1 {
		t.Fatalf("spec: %v", s)
	}
	// Argv elements are templates, never rendered by the panel (D2).
	if !slices.Contains(s.GetStartupArgv(), "{{var.HALVO_TEST_GREETING}}") {
		t.Fatal("argv was rendered")
	}
	other := f.p.EnrollNode("foreign")
	other.MustHello(t)
	_, err = other.Client().GetServer(context.Background(), &daemonv1.GetServerRequest{ServerId: f.srv})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("another node's server: %v", err)
	}
}

// AC-19: a maximum-size egg with 64 maximum-size values stays ≤ 1 MiB.
// AC: SPEC-0002 AC-19
func TestSpecSizeAtTheLimits(t *testing.T) {
	t.Parallel()
	def := paneltest.EggDefinition()
	def.Variables = nil
	values := map[string]string{}
	for i := range 64 {
		env := "V" + strings.Repeat("X", 10) + string(rune('A'+i%26)) + string(rune('A'+i/26))
		def.Variables = append(def.Variables, format.Variable{EnvName: env, Name: env, Default: "", UserAccess: "hidden",
			Description: strings.Repeat("d", 1024), Rules: format.Rules{Type: "string"}})
		values[env] = strings.Repeat("v", 4096)
	}
	def.Install.Script = strings.Repeat("s", 256<<10)
	def.Startup[0].Argv = []string{"java"}
	// Pad config files up to the 512 KiB canonical limit.
	for len(def.ConfigFiles) < 32 {
		f := format.ConfigFile{Path: "f" + strconv.Itoa(len(def.ConfigFiles)) + ".properties", Parser: "properties", Create: true}
		for j := range 16 {
			f.Edits = append(f.Edits, format.ConfigEdit{Key: "k" + strings.Repeat("x", 3) + string(rune('a'+j)), Value: strings.Repeat("v", 250), Type: "string"})
		}
		def.ConfigFiles = append(def.ConfigFiles, f)
	}
	canon, _ := format.Canonical(def)
	if errs := format.Validate(def); len(errs) > 0 || len(canon) < 400<<10 {
		t.Fatalf("not a near-maximum definition: %d bytes, %v", len(canon), errs)
	}
	srv := servers.Server{ID: "srv_01m834d12we2e8b2v8d8353hcz", Generation: 1, ContainerPort: 25565,
		ImageLabel: def.Images[0].Label, StartupLabel: def.Startup[0].Label,
		Limits: servers.Limits{MemoryMiB: 65536, CPUPercent: 1600, DiskMiB: 1048576}}
	spec, err := servers.BuildSpec(srv, def, values)
	if err != nil {
		t.Fatal(err)
	}
	if n := proto.Size(&daemonv1.GetServerResponse{Server: spec}); n > servers.MaxSpecBytes {
		t.Fatalf("spec of %d bytes", n)
	}
	if len(spec.GetRedactedVariables()) != 64 {
		t.Fatal("redacted variables")
	}
}

// AC-19 (D28, D29): Hello stores userns_remap as Node.userns_remap; a
// v1.0 Hello fails with failed_precondition and conflict (since SPEC-0003
// also v1.1: the panel requires v1.2, TestHelloRefusesV11).
// AC: SPEC-0002 AC-19
func TestHelloUsernsAndContractVersion(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("userns")
	node := func() map[string]any {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin})
		var n map[string]any
		res.JSON(t, &n)
		return n
	}
	if v, ok := node()["userns_remap"]; ok && v != nil {
		t.Fatalf("userns_remap before the first Hello: %v", v)
	}
	if _, err := d.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: paneltest.ContractVersion,
		EnrollmentEpoch: d.Epoch, System: withUserns(paneltest.System())}); err != nil {
		t.Fatal(err)
	}
	if node()["userns_remap"] != true {
		t.Fatalf("userns_remap: %v", node())
	}
	_, err := d.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: "v1.0", EnrollmentEpoch: d.Epoch})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("v1.0 Hello: %v (%s)", err, paneltest.ErrorCode(err))
	}
}

// hookTx runs before on the second statement of the transaction (after the
// first read of the server), e.g. to commit an egg update in between.
type hookTx struct {
	pgx.Tx
	n      int
	before func()
}

func (h *hookTx) step() {
	h.n++
	if h.n == 2 && h.before != nil {
		h.before()
	}
}

func (h *hookTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	h.step()
	return h.Tx.QueryRow(ctx, sql, args...)
}

func (h *hookTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	h.step()
	return h.Tx.Query(ctx, sql, args...)
}

// TASK-0017 review, blocker 3: GetServer returns one coherent state. An egg
// update that commits after the first read of the server never yields the
// old generation with the new definition (or values).
func TestGetServerSpecSnapshot(t *testing.T) {
	t.Parallel()
	f := newEggFixture(t)
	ctx := context.Background()
	updated := paneltest.EggDefinition()
	updated.Startup[0].Argv = append(updated.Startup[0].Argv, "--new-definition")
	updated.Variables[0].Default = "New default"
	tx, err := f.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	h := &hookTx{Tx: tx, before: func() {
		if _, err := f.p.App.Eggs.Update(ctx, paneltest.Subject(f.adminUser), f.eggID, 1, updated); err != nil {
			t.Errorf("egg update: %v", err)
		}
	}}
	spec, err := f.p.App.Servers.ServerSpec(ctx, h, f.d.NodeID, f.srv)
	if err != nil {
		t.Fatal(err)
	}
	var gen int64
	if err := f.p.Pool.QueryRow(ctx, "SELECT generation FROM servers.servers WHERE id = $1", f.srv).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	newArgv := slices.Contains(spec.GetStartupArgv(), "--new-definition")
	if gen != 2 || int64(spec.GetGeneration()) != gen || !newArgv { //nolint:gosec // test
		t.Fatalf("incoherent spec: response generation %d, database generation %d, new argv %v", spec.GetGeneration(), gen, newArgv)
	}
}

func withUserns(s *daemonv1.SystemInfo) *daemonv1.SystemInfo {
	s.UsernsRemap = true
	return s
}

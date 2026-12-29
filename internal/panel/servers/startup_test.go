package servers_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

const hiddenValue = "hidden-value-must-not-leak-7f3a"

// SPEC-0004 AC-32, S-13: the StartOutcome becomes effective_startup (the
// latest only, stored as received); exit_reason becomes last_exit with
// out_of_memory for OOM_KILLED; no hidden variable value appears in a
// client response or a log line.
// AC: SPEC-0004 AC-32
func TestEffectiveStartupAndLastExit(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	egg := w.p.CreateEgg(w.root, paneltest.EggDefinition()).ID
	id := w.mustCreate(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true, "limits": limits(1024, 100, 1024),
		"variables": []map[string]any{{"env_name": "SECRET_TOKEN", "value": hiddenValue}}})
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", id)
	start := func(argv ...string) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/power", Cookie: w.admin, Body: map[string]string{"action": "start"}})
		wantStatus(t, "start", res, http.StatusAccepted, "")
		r := paneltest.ResultMsg(commandID(t, res), "")
		r.Start = &daemonv1.StartOutcome{EffectiveArgv: argv, Cpuset: []uint32{0, 1},
			Jvm:     &daemonv1.JvmPlan{Profile: "g1-aikar", HeapMib: 256, ActiveProcessorCount: 1, JavaMajor: 21, ProfilesVersion: 1},
			Applied: running(id, 1024, 100, daemonv1.CpuMode_CPU_MODE_SHARED, 0, 1)}
		if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}); err != nil {
			t.Fatal(err)
		}
	}
	start("/halvo-test-server", "--token", "[redacted]", "first")
	start("/halvo-test-server", "--token", "[redacted]", "second")
	srv := w.server(id)
	es, _ := srv["effective_startup"].(map[string]any)
	if es == nil || es["argv"].([]any)[3] != "second" || es["jvm"].(map[string]any)["profile"] != "g1-aikar" || len(es["cpuset"].([]any)) != 2 {
		t.Fatalf("effective_startup: %v", srv["effective_startup"])
	}
	if c, _ := srv["applied_resources"].(map[string]any)["container"].(map[string]any); c == nil {
		t.Fatalf("applied_resources after the start: %v", srv["applied_resources"])
	}
	oom := daemonv1.ExitReason_EXIT_REASON_OOM_KILLED
	if err := w.process(stopped(w.d.Epoch, 1, id, &oom)); err != nil {
		t.Fatal(err)
	}
	srv = w.server(id)
	if le, _ := srv["last_exit"].(map[string]any); le == nil || le["reason"] != "out_of_memory" || le["exit_code"] != float64(137) {
		t.Fatalf("last_exit: %v", srv["last_exit"])
	}
	if srv["applied_resources"].(map[string]any)["container"] != nil {
		t.Fatalf("container still applied after the stop: %v", srv["applied_resources"])
	}
	// An unspecified exit reason is rejected; a StartOutcome over its bounds too.
	bad := daemonv1.ExitReason_EXIT_REASON_UNSPECIFIED
	if err := w.process(stopped(w.d.Epoch, 2, id, &bad)); err == nil {
		t.Fatal("UNSPECIFIED exit reason accepted")
	}
	big := paneltest.ResultMsg("cmd_01m834d12we2e8b2v8d8353hcz", "")
	big.Start = &daemonv1.StartOutcome{EffectiveArgv: make([]string, 129)}
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: big}}); err == nil {
		t.Fatal("start outcome with 129 elements accepted")
	}
	// No hidden value in any client response or log line.
	owner := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers", Cookie: w.admin})
	for _, body := range []string{string(owner.Body), mustBody(t, w, "/api/client/servers/"+id), mustBody(t, w, "/api/application/nodes/"+w.d.NodeID)} {
		if strings.Contains(body, hiddenValue) {
			t.Fatalf("hidden value in a client response: %s", body)
		}
	}
	if strings.Contains(w.p.Logs.String(), hiddenValue) {
		t.Fatal("hidden value in the log")
	}
}

// SPEC-0013 D6, D32(1) (TASK-0121): ExitReason 7 of a guard quarantine is
// stored and shown as last_exit network_guard_failed, not refused.
func TestNetworkGuardFailedExit(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	reason := daemonv1.ExitReason_EXIT_REASON_NETWORK_GUARD_FAILED
	if err := w.process(stopped(w.d.Epoch, 1, id, &reason)); err != nil {
		t.Fatal(err)
	}
	srv := w.server(id)
	if le, _ := srv["last_exit"].(map[string]any); le == nil || le["reason"] != "network_guard_failed" || le["exit_code"] != float64(137) {
		t.Fatalf("last_exit: %v", srv["last_exit"])
	}
}

// Every exit reason of the contract is stored and shown under its own name.
//
// Task: TASK-0535 AC-02
func TestEveryExitReasonIsShown(t *testing.T) {
	w := newLifecycleWorld(t)
	srv := w.ownedServer(nil)
	seq := uint64(0)
	for _, n := range slices.Sorted(maps.Keys(daemonv1.ExitReason_name)) {
		reason := daemonv1.ExitReason(n)
		if reason == daemonv1.ExitReason_EXIT_REASON_UNSPECIFIED {
			continue
		}
		want := strings.ToLower(strings.TrimPrefix(reason.String(), "EXIT_REASON_"))
		if reason == daemonv1.ExitReason_EXIT_REASON_OOM_KILLED {
			want = "out_of_memory"
		}
		seq++
		if err := w.process(stopped(w.d.Epoch, seq, srv, &reason)); err != nil {
			t.Errorf("%s: %v", reason, err)
			continue
		}
		if exit, _ := w.server(srv)["last_exit"].(map[string]any); exit["reason"] != want {
			t.Errorf("%s is shown as %v, want %s", reason, exit["reason"], want)
		}
	}
}

func mustBody(t *testing.T, w *rw, path string) string {
	t.Helper()
	return string(w.p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.admin}).Body)
}

// SPEC-0004 AC-33: every server has bridge_address = srv-<26 chars>:<port>;
// the default Velocity egg's BACKEND_ADDRESS accepts it.
// AC: SPEC-0004 AC-33
func TestBridgeAddress(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	backend := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	addr, _ := w.server(backend)["bridge_address"].(string)
	if want := "srv-" + strings.TrimPrefix(backend, "srv_") + ":25565"; addr != want {
		t.Fatalf("bridge_address %q, want %q", addr, want)
	}
	def, err := defaults.Definition("velocity.json")
	if err != nil {
		t.Fatal(err)
	}
	egg := w.p.CreateEgg(w.root, def).ID
	res := w.create(map[string]any{"egg": "egg_id", "egg_id": egg, "skip_install": true, "limits": limits(1024, 100, 1024),
		"variables": []map[string]any{{"env_name": "BACKEND_ADDRESS", "value": addr}}})
	wantStatus(t, "velocity with the bridge address", res, http.StatusCreated, "")
}

// SPEC-0004 S-04: exit reasons and start outcomes about another node's
// servers change nothing.
func TestExitAndStartOfOtherNodes(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{})
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	foreign := w.mustCreateOn(other.NodeID)
	oom := daemonv1.ExitReason_EXIT_REASON_OOM_KILLED
	if err := w.process(stopped(w.d.Epoch, 1, foreign, &oom)); err != nil {
		t.Fatal(err)
	}
	start := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + foreign + "/power", Cookie: w.admin, Body: map[string]string{"action": "stop"}})
	wantStatus(t, "stop", start, http.StatusAccepted, "")
	r := paneltest.ResultMsg(commandID(t, start), "")
	r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"x"}, Applied: running(foreign, 1024, 100, daemonv1.CpuMode_CPU_MODE_SHARED)}
	if err := w.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: r}}); err != nil {
		t.Fatal(err)
	}
	srv := w.server(foreign)
	if srv["last_exit"] != nil || srv["effective_startup"] != nil || srv["applied_resources"].(map[string]any)["container"] != nil {
		t.Fatalf("another node changed the server: %v", srv)
	}
}

package servers_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// loaded is what the node gets for srv with its next spec: the memory, the ports
// with the primary one first, and the mounts.
func (w *lw) loaded(srv string) string {
	w.t.Helper()
	s := w.spec(srv)
	out := []string{fmt.Sprintf("%d MiB", s.GetLimits().GetMemoryBytes()>>20)}
	for _, p := range s.GetPorts() {
		out = append(out, fmt.Sprint(p.GetHostPort()))
	}
	for _, m := range s.GetMounts() {
		out = append(out, m.GetSourcePath())
	}
	return strings.Join(out, " ")
}

// raise asks for 600 MiB instead of the 512 MiB of a new server and returns the
// command, which the node has not answered yet.
func (w *lw) raise(srv string) string {
	w.t.Helper()
	res := w.update(srv, map[string]any{"limits": limits(600, 50, 1024)})
	wantStatus(w.t, "limits", res, http.StatusAccepted, "")
	return commandID(w.t, res)
}

// Ports and mounts change while the node works on new limits. Afterwards the
// server has both, in the panel and in the spec that the node loads with the
// next start. If the node refuses the limits, the other change stays.
//
// Task: TASK-0719 AC-01
func TestChangeDuringAnOpenUpdate(t *testing.T) {
	t.Parallel()
	w := &mw{lw: newLW(t)}
	okStatus(t, "automatic ports", w.settings(map[string]any{"auto_allocation": map[string]any{"enabled": true, "port_start": 25565, "port_end": 25567}}), http.StatusOK)
	ip := ""
	port := func(n int) string { return w.alloc(ip, n) }
	mount := ""
	assigned := func(srv string) { okStatus(t, "mount", w.setMounts(srv, mount), http.StatusOK) }
	for i, c := range []struct {
		what   string
		before func(srv string)
		do     func(srv string) paneltest.Response
		want   string
	}{
		{"port added by an admin", nil, func(srv string) paneltest.Response {
			return w.build(srv, map[string]any{"add_ids": []string{port(25567)}})
		}, "25565 25566 25567"},
		{"port removed by an admin", nil, func(srv string) paneltest.Response {
			return w.build(srv, map[string]any{"remove_ids": []string{port(25566)}})
		}, "25565"},
		{"primary port of an admin", nil, func(srv string) paneltest.Response {
			return w.build(srv, map[string]any{"primary_id": port(25566)})
		}, "25566 25565"},
		{"port added by the owner", nil, func(srv string) paneltest.Response {
			return w.client(w.ownerSession, http.MethodPost, srv, "", nil)
		}, "25565 25566 25567"},
		{"port removed by the owner", nil, func(srv string) paneltest.Response {
			return w.client(w.ownerSession, http.MethodDelete, srv, "/"+port(25566), nil)
		}, "25565"},
		{"primary port of the owner", nil, func(srv string) paneltest.Response {
			return w.client(w.ownerSession, http.MethodPost, srv, "/"+port(25566)+"/primary", nil)
		}, "25566 25565"},
		{"mount assigned", nil, func(srv string) paneltest.Response { return w.setMounts(srv, mount) }, "25565 25566 /srv/halvo/mounts/m"},
		{"mount of the owner", nil, func(srv string) paneltest.Response {
			return w.toggle(w.ownerSession, srv, mount, true)
		}, "25565 25566 /srv/halvo/mounts/m"},
		{"mount changed", assigned, func(string) paneltest.Response {
			return w.do(w.admin, http.MethodPatch, "/api/application/mounts/"+mount, map[string]any{"source_path": "/srv/halvo/mounts/other"})
		}, "25565 25566 /srv/halvo/mounts/other"},
		{"mount deleted", assigned, func(string) paneltest.Response {
			return w.do(w.admin, http.MethodDelete, "/api/application/mounts/"+mount, nil)
		}, "25565 25566"},
	} {
		for j, code := range []string{"", "internal"} {
			what := fmt.Sprintf("%s, the node answers %q", c.what, code)
			w.exec("DELETE FROM platform.rate_counters")
			ip = fmt.Sprintf("10.0.%d.%d", i, j+1)
			w.mustAllocs(ip, "25565-25567")
			srv := w.ownedServer(map[string]any{"allocations": explicit(port(25565), port(25566)), "allocation_limit": 3})
			mount = w.mount(map[string]any{"name": what, "source_path": "/srv/halvo/mounts/m", "target_path": "/mnt/m", "user_mountable": true})
			if c.before != nil {
				c.before(srv)
			}
			w.runs(srv)
			held, shown := w.held(srv), w.shown(srv)
			cmd := w.raise(srv)
			if res := c.do(srv); res.Status >= http.StatusMultipleChoices {
				t.Fatalf("%s: %d %s", what, res.Status, res.Body)
			}
			if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
				t.Fatal(err)
			}
			if err := w.process(outcome(cmd, code, nil)); err != nil {
				t.Fatal(err)
			}
			memory, update := 600, "applied"
			if code != "" {
				memory, update = 512, "failed"
			} else {
				shown++
			}
			if c.what != "mount changed" && c.what != "mount deleted" { // these are no change of the server itself
				shown++
			}
			w.wantMemory(what, srv, float64(memory))
			if got, want := w.loaded(srv), fmt.Sprintf("%d MiB %s", memory, c.want); got != want {
				t.Errorf("%s: the node loads %q, want %q", what, got, want)
			}
			if got := *w.text(`SELECT state FROM servers.resource_updates WHERE command_id = $1 AND NOT outdated`, cmd); got != update {
				t.Errorf("%s: the update is %s, want %s", what, got, update)
			}
			if s := w.server(srv); s["config_pending_restart"] != true {
				t.Errorf("%s: no hint that the change needs a restart", what)
			}
			if got := w.shown(srv); got != shown {
				t.Errorf("%s: the shown generation is %d, want %d", what, got, shown)
			}
			// The next start asks for a spec that the node does not have.
			res := w.power(w.ownerSession, srv, "restart")
			wantStatus(t, what+": restart", res, http.StatusAccepted, "")
			if n := w.count(`SELECT count(*) FROM servers.commands WHERE id = $1 AND generation = $2 AND generation > $3`, commandID(t, res), w.gen(srv), held); n != 1 {
				t.Errorf("%s: the node keeps the spec of generation %d at the restart", what, held)
			}
		}
	}
}

// What the limits are checked against waits for the answer of the node, and says
// so.
//
// Task: TASK-0719 AC-01
func TestStartupWaitsForAnOpenUpdate(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": w.p.CreateEgg(w.root, startupEgg()).ID, "skip_install": true})
	admin := func() paneltest.Response {
		return w.patchStartup(srv, map[string]any{"variables": map[string]string{"MOTD": "admin"}})
	}
	owner := func() paneltest.Response {
		return w.do(w.ownerSession, http.MethodPatch, w.clientPath(srv, "/startup"), map[string]any{"variables": map[string]string{"MOTD": "owner"}})
	}
	cmd := w.raise(srv)
	wantStatus(t, "admin", admin(), http.StatusConflict, "server_busy")
	wantStatus(t, "owner", owner(), http.StatusConflict, "server_busy")
	w.settle(cmd, "")
	okStatus(t, "admin after the answer", admin(), http.StatusOK)
	okStatus(t, "owner after the answer", owner(), http.StatusOK)
	w.wantMemory("after both", srv, 600)
}

// A start or restart that was asked for before the answer of the node uses the
// port, and may have used the limits of before, so the hint that they need a
// restart stays. The next restart ends it.
//
// Task: TASK-0719 AC-01
func TestStartBetweenAPortAndTheAnswer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		action string
		state  daemonv1.ServerState
	}{
		{"restart", daemonv1.ServerState_SERVER_STATE_RUNNING},
		{"start", daemonv1.ServerState_SERVER_STATE_OFFLINE},
	} {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			w.mustAllocs("10.0.0.1", "25565-25566")
			srv := w.ownedServer(map[string]any{"allocations": explicit(w.alloc("10.0.0.1", 25565))})
			if err := w.process(paneltest.Result(*w.text(`SELECT last_command_id FROM servers.servers WHERE id = $1`, srv), "")); err != nil { // the node has the server
				t.Fatal(err)
			}
			w.reports(srv, 1, tt.state)
			power := func(action string) string {
				t.Helper()
				res := w.power(w.ownerSession, srv, action)
				wantStatus(t, action, res, http.StatusAccepted, "")
				return commandID(t, res)
			}
			// started is the node's answer to cmd, which loaded the spec gen.
			started := func(cmd string, gen uint64) {
				t.Helper()
				if err := w.process(paneltest.Result(cmd, "")); err != nil {
					t.Fatal(err)
				}
				w.reports(srv, gen, daemonv1.ServerState_SERVER_STATE_RUNNING)
			}
			hints := func(what string, want bool) {
				t.Helper()
				s := w.server(srv)
				for _, k := range []string{"restart_required", "config_pending_restart"} {
					if s[k] != want {
						t.Errorf("%s: %s is %v, want %v", what, k, s[k], want)
					}
				}
			}
			cmd := w.raise(srv)
			okStatus(t, "port", w.build(srv, map[string]any{"add_ids": []string{w.alloc("10.0.0.1", 25566)}}), http.StatusOK)
			first := power(tt.action)
			// The node still has the spec of before, so the command makes it load
			// this one.
			between := w.spec(srv).GetGeneration()
			if n := w.count(`SELECT count(*) FROM servers.commands WHERE id = $1 AND generation = $2 AND generation > $3`, first, between, w.held(srv)); n != 1 {
				t.Errorf("the %s does not ask for generation %d, the node has %d", tt.action, between, w.held(srv))
			}
			if got := w.loaded(srv); got != "512 MiB 25565 25566" {
				t.Errorf("the node loads %q before its answer", got)
			}
			if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
				t.Fatal(err)
			}
			if err := w.process(outcome(cmd, "", &daemonv1.ResourceUpdateOutcome{OnRestart: []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_MEMORY}})); err != nil {
				t.Fatal(err)
			}
			started(first, between)
			hints("after the "+tt.action+" of before the answer", true)
			if got := w.loaded(srv); got != "600 MiB 25565 25566" {
				t.Errorf("the node loads %q after its answer", got)
			}
			started(power("restart"), w.spec(srv).GetGeneration())
			hints("after the next restart", false)
		})
	}
}

// The node goes away with the answer. Ports stay changeable for as long as that
// lasts, and when the node is back, nothing is left open: with its answer the
// server has both changes, and without one the limits are refused visibly and
// can be changed again.
//
// Task: TASK-0719 AC-02
func TestOfflineNodeDuringAnOpenUpdate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		what              string
		accepted, answers bool
		memory            float64
		code              any
	}{
		{"the node has the answer", true, true, 600, nil},
		{"the node knows nothing of it", true, false, 512, "urn:halvo:problem:command_lost"},
		{"the node never got it", false, false, 512, "urn:halvo:problem:command_expired"},
	} {
		t.Run(tt.what, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			w.mustAllocs("10.0.0.1", "25565-25568")
			srv := w.ownedServer(map[string]any{"allocations": explicit(w.alloc("10.0.0.1", 25565))})
			if err := w.process(paneltest.Result(*w.text(`SELECT last_command_id FROM servers.servers WHERE id = $1`, srv), "")); err != nil { // the node has the server
				t.Fatal(err)
			}
			cmd := w.raise(srv)
			if tt.accepted {
				if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second))); err != nil {
					t.Fatal(err)
				}
			}
			want := "25565"
			for _, port := range []int{25566, 25567, 25568} {
				w.p.Clock.Advance(24 * time.Hour)
				w.admin = w.p.Login(w.root)
				w.sweep()
				okStatus(t, "port on an offline node", w.build(srv, map[string]any{"add_ids": []string{w.alloc("10.0.0.1", port)}}), http.StatusOK)
				want += fmt.Sprint(" ", port)
			}
			w.mustHello(func(r *daemonv1.HelloRequest) {
				r.Servers = []*daemonv1.ServerObservation{{ServerId: srv, ObservedGeneration: 1, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}}
				if tt.answers {
					r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: outcome(cmd, "", nil).GetCommandResult()}}
				}
			})
			w.wantMemory("the node is back", srv, tt.memory)
			if got, want := w.loaded(srv), fmt.Sprintf("%v MiB %s", tt.memory, want); got != want {
				t.Errorf("the node loads %q, want %q", got, want)
			}
			if _, code := updState(w.server(srv)); code != tt.code {
				t.Errorf("the update ended with %v, want %v", code, tt.code)
			}
			res := w.update(srv, map[string]any{"limits": limits(700, 50, 1024)})
			wantStatus(t, "the next change of the limits", res, http.StatusAccepted, "")
			w.succeed(res, nil)
			w.wantMemory("after the next change", srv, 700)
		})
	}
}

// The room for new limits is taken from the request to the answer of the node,
// also when the ports change meanwhile. A create at the same time never gets it,
// and the limits are never above what the node has (S-11).
//
// Task: TASK-0719 AC-03
func TestAttackRoomOfAnOpenUpdate(t *testing.T) {
	t.Parallel()
	const rounds = 6
	for _, tt := range []struct {
		what       string
		memory     uint64 // of the node
		small, big map[string]any
		other      map[string]any
		refused    string
		used, want string
	}{
		{
			"memory", 4096, // 3072 are left without the reserve
			map[string]any{"limits": limits(1024, 50, 1024)}, map[string]any{"limits": limits(2048, 50, 1024)},
			map[string]any{"limits": limits(1536, 50, 1024)}, "node_capacity_exceeded",
			`SELECT sum(memory_mib) FROM servers.servers WHERE node_id = $1`, "2048",
		},
		{
			"dedicated cores", 65536,
			dedicatedBody(1), map[string]any{"limits": limits(1024, 300, 1024), "cpu": dedicated(3)},
			dedicatedBody(2), "cpu_cores_unavailable",
			`SELECT count(*) FROM servers.dedicated_cores WHERE node_id = $1 AND desired AND pending_command_id IS NULL`, "3",
		},
	} {
		t.Run(tt.what, func(t *testing.T) {
			t.Parallel()
			w := &aw{rw: newRW(t, system(tt.memory, 4, 1), paneltest.Options{})}
			w.mustAllocs("10.0.0.1", fmt.Sprintf("25565-%d", 25565+rounds))
			srv := w.mustCreateWith(explicit(w.alloc("10.0.0.1", 25565)), tt.small)
			for i := range rounds {
				res := w.update(srv, tt.big)
				wantStatus(t, "limits", res, http.StatusAccepted, "")
				cmd, port := commandID(t, res), w.alloc("10.0.0.1", 25566+i)
				if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				var ports, created paneltest.Response
				var answer error
				wg.Go(func() { ports = w.build(srv, map[string]any{"add_ids": []string{port}}) })
				wg.Go(func() { created = w.create(with(tt.other, nil)) })
				wg.Go(func() { answer = w.process(outcome(cmd, "", nil)) })
				wg.Wait()
				if answer != nil {
					t.Fatal(answer)
				}
				// The answer can raise the shown generation between the read and the
				// change; then the change says so.
				if ports.Status == http.StatusConflict && ports.Code() == "conflict" {
					ports = w.build(srv, map[string]any{"add_ids": []string{port}})
				}
				wantStatus(t, "port", ports, http.StatusOK, "")
				wantStatus(t, "create", created, http.StatusConflict, tt.refused)
				wantStatus(t, "create after the answer", w.create(with(tt.other, nil)), http.StatusConflict, tt.refused)
				var used string
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT (`+tt.used+`)::text`, w.d.NodeID).Scan(&used); err != nil {
					t.Fatal(err)
				}
				if used != tt.want {
					t.Fatalf("round %d: %s in use, want %s", i, used, tt.want)
				}
				back := w.update(srv, with(tt.small, map[string]any{"cpu": tt.small["cpu"]}))
				wantStatus(t, "limits of before", back, http.StatusAccepted, "")
				w.succeed(back, nil)
			}
			if n := len(w.spec(srv).GetPorts()); n != rounds+1 {
				t.Errorf("the server has %d ports, want %d", n, rounds+1)
			}
		})
	}
}

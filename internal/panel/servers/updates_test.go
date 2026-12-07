package servers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func updState(srv map[string]any) (string, any) {
	u, _ := srv["pending_resource_update"].(map[string]any)
	if u == nil {
		return "", nil
	}
	return u["state"].(string), u["error_type"]
}

// SPEC-0004 AC-51: generation check, one open update, node offline,
// success with restart_required set and cleared, failure.
// AC: SPEC-0004 AC-51
func TestResourceUpdateLifecycle(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	stale := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + id + "/resources", Cookie: w.admin,
		Body: map[string]any{"expected_generation": 7, "limits": limits(2048, 100, 1024), "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false}})
	wantStatus(t, "stale generation", stale, http.StatusConflict, "conflict")
	wantStatus(t, "nothing to change", w.update(id, nil), http.StatusUnprocessableEntity, "validation_failed")
	res := w.update(id, map[string]any{"limits": limits(2048, 200, 1024)})
	wantStatus(t, "update", res, http.StatusAccepted, "")
	if st, _ := updState(w.server(id)); st != "pending" {
		t.Fatalf("state %q, want pending", st)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminServerResources, activitytest.Server(id), activitytest.HasSubject("server", id),
		activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(map[string]any{"changed": []string{"memory_mib", "cpu_percent"}, "command_id": commandID(t, res)}))
	wantStatus(t, "second update", w.update(id, map[string]any{"limits": limits(4096, 100, 1024)}), http.StatusConflict, "server_busy")
	// The daemon gets UpdateResources with the node settings.
	stream := w.d.Connect(t)
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	paneltest.Eventually(t, 10*time.Second, "stream registration", func() bool {
		return w.p.App.Registry.(*nodelink.MemRegistry).Connected(w.d.NodeID) //nolint:forcetypeassert // the default registry
	})
	cmd := commandID(t, res)
	if _, err := w.p.App.Servers.Deliver(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Next(t)
	if err != nil {
		t.Fatal(err)
	}
	up := msg.GetCommand().GetUpdateResources()
	if up == nil || up.GetBaseGeneration() != 1 || up.GetNewGeneration() != 2 || up.GetLimits().GetMemoryBytes() != 2048<<20 ||
		up.GetNodeSettings().GetMemoryReserveMib() != 1024 || up.GetCpu().GetMode() != daemonv1.CpuMode_CPU_MODE_SHARED {
		t.Fatalf("UpdateResources: %v", msg)
	}
	stream.Close()
	w.succeed(res, &daemonv1.ResourceUpdateOutcome{AppliedLive: []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_MEMORY},
		OnRestart: []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_CPU}})
	srv := w.server(id)
	if srv["generation"] != float64(2) || srv["limits"].(map[string]any)["memory_mib"] != float64(2048) || srv["pending_resource_update"] != nil ||
		srv["restart_required"] != true || !slices.Equal(srv["restart_required_fields"].([]any), []any{"cpu"}) {
		t.Fatalf("after success: %v", srv)
	}
	// The next successful start of generation 2 clears restart_required.
	w.exec("UPDATE servers.servers SET install_state = 'succeeded' WHERE id = $1", id)
	start := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/power", Cookie: w.admin, Body: map[string]string{"action": "start"}})
	wantStatus(t, "start", start, http.StatusAccepted, "")
	if err := w.process(paneltest.Result(commandID(t, start), "")); err != nil {
		t.Fatal(err)
	}
	if srv := w.server(id); srv["restart_required"] != false || len(srv["restart_required_fields"].([]any)) != 0 {
		t.Fatalf("restart_required not cleared: %v", srv)
	}
	// Failure: nothing applied, the error visible.
	res = w.update(id, map[string]any{"limits": limits(2048, 200, 256)})
	wantStatus(t, "shrink", res, http.StatusAccepted, "")
	fail := commandID(t, res)
	_ = w.process(paneltest.Accepted(fail, w.p.Clock.Now().Add(time.Minute)))
	if err := w.process(outcome(fail, "disk_usage_above_limit", nil)); err != nil {
		t.Fatal(err)
	}
	srv = w.server(id)
	if st, et := updState(srv); st != "failed" || et != "urn:halvo:problem:disk_usage_above_limit" {
		t.Fatalf("failed update: %v %v", st, et)
	}
	if srv["generation"] != float64(2) || srv["limits"].(map[string]any)["disk_mib"] != float64(1024) {
		t.Fatalf("failure changed values: %v", srv)
	}
	// Node offline.
	w.p.Clock.Advance(time.Minute)
	wantStatus(t, "node offline", w.update(id, map[string]any{"limits": limits(1024, 100, 1024)}), http.StatusConflict, "node_offline")
}

// SPEC-0004 AC-51, D55, D74: a lost result makes the update uncertain: the
// reservation and the fence stay; the Hello's durable outcome settles it as
// applied; a Hello that does not know the command settles it as failed
// (command_lost), never as applied by generations; a late success for an
// outdated base generation is only recorded.
// AC: SPEC-0004 AC-51
func TestResourceUpdateUncertain(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(4096, 4, 1), paneltest.Options{})
	// 4096 MiB RAM − 1024 reserve = 3072 MiB allowed.
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	lose := func(res paneltest.Response) string {
		t.Helper()
		cmd := commandID(t, res)
		if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second))); err != nil {
			t.Fatal(err)
		}
		w.p.Clock.Advance(2 * time.Minute)
		w.d.MustHello(t) // online again, the command not listed …
		w.exec("UPDATE servers.resource_updates SET state = 'pending' WHERE command_id = $1", cmd)
		// … then the sweep (the Hello above settled nothing: it was pending).
		w.exec("UPDATE servers.commands SET open_hello_session = NULL WHERE id = $1", cmd)
		if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	res := w.update(id, map[string]any{"limits": limits(2048, 100, 1024)})
	wantStatus(t, "update", res, http.StatusAccepted, "")
	cmd := lose(res)
	if st, _ := updState(w.server(id)); st != "uncertain" {
		t.Fatalf("state %q, want uncertain", st)
	}
	wantStatus(t, "fenced", w.update(id, map[string]any{"limits": limits(1024, 100, 1024)}), http.StatusConflict, "server_busy")
	// The reservation stays: 2048 + 1536 > 3072.
	wantStatus(t, "create racing the uncertain update", w.create(map[string]any{"limits": limits(1536, 100, 1024)}), http.StatusConflict, "node_capacity_exceeded")
	// The durable outcome in Hello settles it as applied.
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.Commands = []*daemonv1.CommandStatus{{CommandId: cmd, Result: outcome(cmd, "", nil).GetCommandResult()}}
	})
	if srv := w.server(id); srv["pending_resource_update"] != nil || srv["limits"].(map[string]any)["memory_mib"] != float64(2048) {
		t.Fatalf("not applied by the Hello outcome: %v", srv)
	}
	// A Hello whose generations match but that lacks the outcome: failed.
	res = w.update(id, map[string]any{"limits": limits(1024, 100, 1024)})
	cmd = lose(res)
	w.mustHello(func(r *daemonv1.HelloRequest) {
		a := running(id, 1024, 100, daemonv1.CpuMode_CPU_MODE_SHARED)
		a.Generation, a.MemoryGeneration = 4, 4
		r.AppliedResources = []*daemonv1.AppliedResources{a}
	})
	srv := w.server(id)
	if st, et := updState(srv); st != "failed" || et != "urn:halvo:problem:command_lost" || srv["limits"].(map[string]any)["memory_mib"] != float64(2048) {
		t.Fatalf("missing outcome: %v %v %v", st, et, srv["limits"])
	}
}

// lost drives an update into failed (command_lost): accepted, lost by
// the sweep (uncertain), then a Hello that no longer knows the command.
func (w *rw) lost(res paneltest.Response) string {
	w.t.Helper()
	cmd := commandID(w.t, res)
	if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Second))); err != nil {
		w.t.Fatal(err)
	}
	w.p.Clock.Advance(2 * time.Minute)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		w.t.Fatal(err)
	}
	w.d.MustHello(w.t)
	return cmd
}

// Review M1 (S-11): a late success of an update that already failed with
// command_lost passes admission and core allocation again: it applies when
// it fits (with its core rows), it is recorded as drift when a create took
// the room meanwhile (the desired values stay, nothing is overallocated, a
// new update is not fenced), and it is only recorded when an egg update
// bumped the generation meanwhile.
func TestLateUpdateResults(t *testing.T) {
	t.Parallel()
	t.Run("fits: applied with re-allocated cores", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 8, 1), paneltest.Options{})
		id := w.mustCreate(dedicatedBody(2))
		res := w.update(id, map[string]any{"limits": limits(1024, 400, 1024), "cpu": dedicated(4)})
		wantStatus(t, "grow", res, http.StatusAccepted, "")
		cmd := w.lost(res)
		if st, et := updState(w.server(id)); st != "failed" || et != "urn:halvo:problem:command_lost" || len(w.cores()) != 2 {
			t.Fatalf("after the loss: %v %v, %d core rows", st, et, len(w.cores()))
		}
		if err := w.process(outcome(cmd, "", nil)); err != nil {
			t.Fatal(err)
		}
		srv := w.server(id)
		if srv["generation"] != float64(2) || !slices.Equal(coreIndexes(srv), []int{0, 1, 2, 3}) || len(w.cores()) != 4 || srv["pending_resource_update"] != nil {
			t.Fatalf("late success: generation %v cores %v rows %v update %v", srv["generation"], coreIndexes(srv), w.cores(), srv["pending_resource_update"])
		}
	})
	t.Run("does not fit: drift", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(4096, 4, 1), paneltest.Options{}) // allowed 3072
		id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
		res := w.update(id, map[string]any{"limits": limits(2048, 100, 1024)})
		wantStatus(t, "raise", res, http.StatusAccepted, "")
		cmd := w.lost(res)
		// The reservation is gone: a create takes the room.
		wantStatus(t, "create after the loss", w.create(map[string]any{"limits": limits(1536, 100, 1024)}), http.StatusCreated, "")
		if err := w.process(outcome(cmd, "", nil)); err != nil {
			t.Fatal(err, w.p.Logs.String())
		}
		srv := w.server(id)
		st, et := updState(srv)
		if st != "drift" || et != "urn:halvo:problem:node_capacity_exceeded" || srv["limits"].(map[string]any)["memory_mib"] != float64(1024) || srv["generation"] != float64(1) {
			t.Fatalf("drift: %v %v limits %v generation %v", st, et, srv["limits"], srv["generation"])
		}
		if a := w.node()["allocation"].(map[string]any); a["memory_allocated_mib"] != float64(2560) {
			t.Fatalf("allocation after the drift: %v", a)
		}
		// The operator resolves it with a new update; nothing is fenced.
		wantStatus(t, "new update", w.update(id, map[string]any{"limits": limits(1536, 100, 1024)}), http.StatusAccepted, "")
	})
	t.Run("dedicated cores taken meanwhile: drift", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 1), paneltest.Options{})
		id := w.mustCreate(dedicatedBody(1))
		res := w.update(id, map[string]any{"limits": limits(1024, 300, 1024), "cpu": dedicated(3)})
		cmd := w.lost(res)
		w.mustCreate(dedicatedBody(2))
		if err := w.process(outcome(cmd, "", nil)); err != nil {
			t.Fatal(err)
		}
		srv := w.server(id)
		if st, et := updState(srv); st != "drift" || et != "urn:halvo:problem:cpu_cores_unavailable" || len(coreIndexes(srv)) != 1 {
			t.Fatalf("cores drift: %v %v %v", st, et, coreIndexes(srv))
		}
		if n := len(w.cores()); n != 3 {
			t.Fatalf("%d core rows, want 3 (no row without a holder's dedicated_cores)", n)
		}
	})
	t.Run("egg update meanwhile: only recorded", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 1), paneltest.Options{})
		egg := w.p.CreateEgg(w.root, paneltest.EggDefinition())
		id := w.mustCreate(map[string]any{"egg": "egg_id", "egg_id": egg.ID, "skip_install": true, "limits": limits(1024, 100, 1024)})
		res := w.update(id, map[string]any{"limits": limits(2048, 100, 1024)})
		def := paneltest.EggDefinition()
		def.Description = "changed"
		put := func() paneltest.Response {
			var cur struct {
				Version int64 `json:"version"`
			}
			w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + egg.ID, Cookie: w.admin}).JSON(t, &cur)
			canon, _ := format.Canonical(def)
			var body map[string]any
			_ = json.Unmarshal(canon, &body)
			return w.p.Do(paneltest.Request{Method: http.MethodPut, Path: "/api/application/eggs/" + egg.ID, Cookie: w.admin,
				Body: map[string]any{"expected_version": cur.Version, "definition": body}})
		}
		// Review M2: an egg update is fenced while the update is open
		// (SPEC-0004 D88: server_busy).
		wantStatus(t, "egg update during the open update", put(), http.StatusConflict, "server_busy")
		cmd := w.lost(res)
		wantStatus(t, "egg update after the failure", put(), http.StatusOK, "")
		if err := w.process(outcome(cmd, "", nil)); err != nil {
			t.Fatal(err)
		}
		srv := w.server(id)
		if srv["limits"].(map[string]any)["memory_mib"] != float64(1024) || srv["generation"] != float64(2) {
			t.Fatalf("outdated success applied: %v %v", srv["limits"], srv["generation"])
		}
		var outdated bool
		_ = w.p.Pool.QueryRow(context.Background(), "SELECT outdated FROM servers.resource_updates WHERE command_id = $1", cmd).Scan(&outdated)
		if !outdated {
			t.Fatal("outdated success not recorded")
		}
	})
}

// Review minor 3: an update result stores AppliedResources only for the
// update's own server.
func TestUpdateResultAppliedOtherServer(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	a := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	b := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	res := w.update(a, map[string]any{"limits": limits(2048, 100, 1024)})
	w.succeed(res, &daemonv1.ResourceUpdateOutcome{Applied: running(b, 4096, 400, daemonv1.CpuMode_CPU_MODE_SHARED)})
	if c := w.server(b)["applied_resources"].(map[string]any)["container"]; c != nil {
		t.Fatalf("another server's applied resources stored: %v", c)
	}
}

// SPEC-0004 AC-51, S-11: concurrency of updates with creates, other
// updates and node settings; admission counts max(old, new) while pending.
// AC: SPEC-0004 AC-51
func TestResourceUpdateConcurrency(t *testing.T) {
	t.Parallel()
	t.Run("update vs create for the last cores", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 1), paneltest.Options{})
		id := w.mustCreate(dedicatedBody(1))
		var wg sync.WaitGroup
		var up, cr int
		wg.Go(func() {
			up = w.update(id, map[string]any{"limits": limits(1024, 300, 1024), "cpu": dedicated(3)}).Status
		})
		wg.Go(func() { cr = w.create(dedicatedBody(2)).Status })
		wg.Wait()
		if (up == http.StatusAccepted) == (cr == http.StatusCreated) {
			t.Fatalf("update %d, create %d: exactly one must win", up, cr)
		}
		if n := len(w.cores()); n != 3 {
			t.Fatalf("%d core rows, want 3", n)
		}
	})
	t.Run("two updates for the last memory", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(6144, 4, 1), paneltest.Options{}) // allowed 5120
		a := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
		b := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
		var wg sync.WaitGroup
		got := make([]int, 2)
		for i, id := range []string{a, b} {
			wg.Go(func() { got[i] = w.update(id, map[string]any{"limits": limits(3072, 100, 1024)}).Status })
		}
		wg.Wait()
		slices.Sort(got)
		if !slices.Equal(got, []int{http.StatusAccepted, http.StatusConflict}) {
			t.Fatalf("statuses %v", got)
		}
		// While pending the winner counts max(old, new): 3072 + 1024 + 1536 > 5120.
		wantStatus(t, "create beside the pending update", w.create(map[string]any{"limits": limits(1536, 100, 1024)}), http.StatusConflict, "node_capacity_exceeded")
	})
	t.Run("update vs node settings", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 1), paneltest.Options{})
		id := w.mustCreate(dedicatedBody(1))
		var wg sync.WaitGroup
		var up, st int
		wg.Go(func() {
			up = w.update(id, map[string]any{"limits": limits(1024, 200, 1024), "cpu": dedicated(2)}).Status
		})
		wg.Go(func() { st = w.settings(map[string]any{"reserved_shared_cores": 3}).Status })
		wg.Wait()
		if (up == http.StatusAccepted) == (st == http.StatusOK) {
			t.Fatalf("update %d, settings %d: exactly one must win", up, st)
		}
	})
}

// SPEC-0004 AC-56, AC-12 (D54, D74): desired vs running. A memory decrease
// of a running server keeps its running value counted until it stopped; a
// dedicated→shared update keeps its cores running until the stop event, a
// dedicated create for them is refused meanwhile and succeeds afterwards.
// AC: SPEC-0004 AC-56
func TestDesiredVersusRunning(t *testing.T) {
	t.Parallel()
	t.Run("memory decrease", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(4096, 4, 1), paneltest.Options{}) // allowed 3072
		id := w.mustCreate(map[string]any{"limits": limits(2048, 100, 1024)})
		w.mustHello(func(r *daemonv1.HelloRequest) {
			r.Servers = []*daemonv1.ServerObservation{{ServerId: id, ObservedGeneration: 1, State: daemonv1.ServerState_SERVER_STATE_RUNNING}}
			r.AppliedResources = []*daemonv1.AppliedResources{running(id, 2048, 100, daemonv1.CpuMode_CPU_MODE_SHARED)}
		})
		var wg sync.WaitGroup
		var up, cr int
		wg.Go(func() {
			res := w.update(id, map[string]any{"limits": limits(1024, 100, 1024)})
			up = res.Status
			if up == http.StatusAccepted {
				w.succeed(res, &daemonv1.ResourceUpdateOutcome{OnRestart: []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_MEMORY}})
			}
		})
		wg.Go(func() { cr = w.create(map[string]any{"limits": limits(2048, 100, 1024)}).Status })
		wg.Wait()
		if up != http.StatusAccepted || cr != http.StatusConflict {
			t.Fatalf("update %d, create %d: the running 2048 MiB must still count", up, cr)
		}
		wantStatus(t, "create while running", w.create(map[string]any{"limits": limits(2048, 100, 1024)}), http.StatusConflict, "node_capacity_exceeded")
		if err := w.process(stopped(w.d.Epoch, 1, id, nil)); err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create after the stop", w.create(map[string]any{"limits": limits(2048, 100, 1024)}), http.StatusCreated, "")
	})
	t.Run("dedicated to shared", func(t *testing.T) {
		t.Parallel()
		w := newRW(t, system(65536, 4, 1), paneltest.Options{})
		id := w.mustCreate(dedicatedBody(3))
		w.mustHello(func(r *daemonv1.HelloRequest) {
			r.AppliedResources = []*daemonv1.AppliedResources{running(id, 1024, 300, daemonv1.CpuMode_CPU_MODE_DEDICATED, 0, 1, 2)}
		})
		if c := w.cores(); c[0][2] != "true" || c[2][2] != "true" {
			t.Fatalf("running flags: %v", c)
		}
		res := w.update(id, map[string]any{"limits": limits(1024, 100, 1024), "cpu": shared()})
		wantStatus(t, "to shared", res, http.StatusAccepted, "")
		var wg sync.WaitGroup
		var cr int
		wg.Go(func() { w.succeed(res, nil) })
		wg.Go(func() { cr = w.create(dedicatedBody(3)).Status })
		wg.Wait()
		if cr != http.StatusConflict {
			t.Fatalf("dedicated create beside the running cores: %d", cr)
		}
		c := w.cores()
		if len(c) != 3 || c[0][1] != "false" || c[0][2] != "true" {
			t.Fatalf("rows after the update: %v", c)
		}
		if err := w.process(stopped(w.d.Epoch, 1, id, nil)); err != nil {
			t.Fatal(err)
		}
		if c := w.cores(); len(c) != 0 {
			t.Fatalf("rows after the stop: %v", c)
		}
		wantStatus(t, "dedicated create after the stop", w.create(dedicatedBody(3)), http.StatusCreated, "")
	})
}

func stopped(epoch, seq uint64, serverID string, reason *daemonv1.ExitReason) *daemonv1.ConnectRequest {
	code := int32(137)
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_StateChanged{StateChanged: &daemonv1.ServerStateChanged{
		Epoch: epoch, Seq: seq, ServerId: serverID, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, ObservedGeneration: 1,
		OccurredAt: timestamppb.Now(), ExitCode: &code, ExitReason: reason,
	}}}
}

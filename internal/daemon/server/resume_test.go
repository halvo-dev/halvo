package server

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

func TestEveryResumeTableRow(t *testing.T) {
	cases := []struct {
		name, action, phase, observation string
		expired                          bool
		wantPhase, wantError             string
		starts                           int
	}{
		{"create accepted missing", "create", "accepted", "missing", false, "done", "", 0},
		{"create applying missing", "create", "applying_create", "missing", false, "done", "", 0},
		{"create accepted exists", "create", "accepted", "stopped", false, "done", "", 0},
		{"create applying exists", "create", "applying_create", "stopped", false, "done", "", 0},
		{"start accepted stopped", "start", "accepted", "stopped", false, "waiting_ready", "", 1},
		{"start accepted missing", "start", "accepted", "missing", false, "waiting_ready", "", 1},
		{"start accepted expired", "start", "accepted", "stopped", true, "done", "start_timeout", 0},
		{"start accepted ready", "start", "accepted", "ready", false, "done", "", 0},
		{"start accepted unready", "start", "accepted", "running", false, "waiting_ready", "", 0},
		{"start applying running", "start", "applying_start", "running", false, "waiting_ready", "", 0},
		{"start applying stopped", "start", "applying_start", "stopped", false, "waiting_ready", "", 1},
		{"start applying expired", "start", "applying_start", "stopped", true, "done", "start_timeout", 0},
		{"start waiting running", "start", "waiting_ready", "running", false, "waiting_ready", "", 0},
		{"start waiting historical ready", "start", "waiting_ready", "historical_ready", false, "done", "", 0},
		{"start waiting exited", "start", "waiting_ready", "stopped", false, "done", "process_exited", 0},
		{"start waiting missing", "start", "waiting_ready", "missing", false, "done", "process_exited", 0},
		{"stop accepted running", "stop", "accepted", "running", false, "stopping", "", 0},
		{"stop applying running", "stop", "applying_stop", "running", false, "stopping", "", 0},
		{"stop stopping running", "stop", "stopping", "running", false, "stopping", "", 0},
		{"stop applying past kill deadline", "stop", "applying_stop", "running", true, "done", "", 0},
		{"stop stopping past kill deadline", "stop", "stopping", "running", true, "done", "", 0},
		{"stop accepted stopped", "stop", "accepted", "stopped", false, "done", "", 0},
		{"stop applying stopped", "stop", "applying_stop", "stopped", false, "done", "", 0},
		{"stop stopping stopped", "stop", "stopping", "stopped", false, "done", "", 0},
		{"stop accepted missing", "stop", "accepted", "missing", false, "done", "", 0},
		{"stop applying missing", "stop", "applying_stop", "missing", false, "done", "", 0},
		{"stop stopping missing", "stop", "stopping", "missing", false, "done", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, false)
				defer h.close()
				h.m.Close()
				record := &store.Server{ID: h.spec.GetServerId(), State: daemonv1.ServerState_SERVER_STATE_OFFLINE}
				b, err := proto.Marshal(h.spec)
				if err != nil {
					t.Fatal(err)
				}
				record.Spec = b
				if tc.observation != "missing" {
					c, e := h.rt.Create(context.Background(), h.spec, runtime.Launch{Command: "original"})
					if e != nil {
						t.Fatal(e)
					}
					record.ContainerID = c.ID
					if tc.observation != "stopped" {
						if e = h.rt.Start(context.Background(), c.ID); e != nil {
							t.Fatal(e)
						}
						h.rt.mu.Lock()
						h.rt.process.ignore = true
						record.StartedAt = h.rt.process.container.StartedAt
						h.rt.mu.Unlock()
						if tc.observation == "ready" {
							record.ReadyAt = time.Now()
							record.State = daemonv1.ServerState_SERVER_STATE_RUNNING
						}
						if tc.observation == "historical_ready" {
							h.rt.emit("Halvo test server ready")
						}
					}
				}
				c := &store.Command{ID: ids.New(ids.Command), ServerID: record.ID, Action: tc.action, Generation: 1, Phase: tc.phase, ReceivedAt: time.Now().Add(-time.Second), StartDeadline: time.Now().Add(10 * time.Second), ExecutionDeadline: time.Now().Add(20 * time.Second)}
				if tc.expired {
					c.StartDeadline = time.Now().Add(-time.Second)
				}
				if tc.phase == "applying_stop" || tc.phase == "stopping" {
					c.KillDeadline = time.Now().Add(10 * time.Second)
					if tc.expired {
						c.KillDeadline = time.Now().Add(-time.Second)
					}
				}
				originalStart, originalKill := c.StartDeadline, c.KillDeadline
				if err = h.s.Commit(context.Background(), record, []*store.Command{c}, nil); err != nil {
					t.Fatal(err)
				}
				beforeStarts := h.rt.starts
				m, err := New(context.Background(), h.o)
				if err != nil {
					t.Fatal(err)
				}
				h.m = m
				synctest.Wait()
				got, err := h.s.Command(context.Background(), c.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Phase != tc.wantPhase || got.ErrorCode != tc.wantError || h.rt.starts-beforeStarts != tc.starts {
					t.Fatalf("resume: phase=%s error=%s starts=%d; want %s/%s/%d", got.Phase, got.ErrorCode, h.rt.starts-beforeStarts, tc.wantPhase, tc.wantError, tc.starts)
				}
				if !got.StartDeadline.Equal(originalStart) {
					t.Fatal("startup deadline moved")
				}
				if !originalKill.IsZero() && !got.KillDeadline.Equal(originalKill) {
					t.Fatal("kill deadline moved")
				}
				if tc.action == "stop" && tc.observation == "running" {
					if tc.expired && h.rt.kills != 1 {
						t.Fatal("expired kill deadline was not applied immediately")
					}
					if !tc.expired {
						wantStops := 1
						if tc.phase == "stopping" {
							wantStops = 0
						}
						if h.rt.stops != wantStops {
							t.Fatal("graceful method was not applied exactly as journaled", h.rt.stops, wantStops)
						}
					}
				}
				if tc.wantPhase == "stopping" {
					deadline := got.KillDeadline
					synctest.Sleep(time.Until(deadline) + time.Second)
					if h.rt.kills != 1 || h.state(t) != daemonv1.ServerState_SERVER_STATE_OFFLINE {
						t.Fatal("original kill deadline not honored")
					}
				}
			})
		})
	}
}

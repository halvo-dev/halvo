package nodelink_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Audit follow-up of TASK-0033 (F11, D49): a late success of a resource
// update that already failed with command_lost needs the node row
// exclusively. It used to take it FOR SHARE, lock the command and then
// upgrade, so a duplicate result of the same command (node FOR SHARE,
// waiting for the command) deadlocked with it. Now the exclusive node lock
// comes first: the duplicate waits on the node row, the late success
// commits, and the duplicate is dropped idempotently.
func TestLateSuccessVersusDuplicateResultLockOrder(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("late")
	d.MustHello(t)
	srvID, _ := p.CreateServer(admin, d.NodeID, "")
	ctx := context.Background()
	if _, err := p.Pool.Exec(ctx, "UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", srvID); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + srvID + "/resources", Cookie: admin,
		Body: map[string]any{"expected_generation": 1, "cpu": nil, "jvm": nil, "confirm_unlimited_cpu_contention": false,
			"limits": map[string]int{"memory_mib": 1536, "cpu_percent": 100, "disk_mib": 2048}}})
	if res.Status != http.StatusAccepted {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	var c struct {
		ID string `json:"command_id"`
	}
	res.JSON(t, &c)
	if _, err := p.App.NodeLink.Process(ctx, d.NodeID, int64(d.Epoch), paneltest.Accepted(c.ID, p.Clock.Now().Add(time.Second))); err != nil { //nolint:gosec // epoch ≥ 1
		t.Fatal(err)
	}
	p.Clock.Advance(2 * time.Minute)
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	d.MustHello(t)
	if st, code := p.Command(c.ID); st != "failed" || code == nil || *code != "command_lost" {
		t.Fatalf("update after the loss: %s %v", st, code)
	}

	// The late success pauses right after it locked the command.
	ready, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var order []string
	pool := p.TracedPool(func(sql string) {
		mu.Lock()
		for _, n := range []string{"LockNode", "NodeEpochForShare", "LockCommand"} {
			if strings.Contains(sql, "-- name: "+n+" ") {
				order = append(order, n)
			}
		}
		mu.Unlock()
		if strings.Contains(sql, "-- name: LockCommand ") {
			once.Do(func() { close(ready); <-release })
		}
	})
	deps := p.App.Servers.Deps
	deps.Pool = pool
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	h, err := nodelink.New(nodelink.Deps{Pool: pool, Clock: p.Clock, Logger: p.Logs.Logger(), Infra: p.App.Infra, Servers: svc,
		Revocations: p.App.Revoker, Signing: nodelink.SigningKeyInfo{KID: p.Signing.KID, Public: p.Signing.Public}, Registry: p.App.Registry})
	if err != nil {
		t.Fatal(err)
	}
	lateDone, dupDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := h.Process(ctx, d.NodeID, int64(d.Epoch), paneltest.Result(c.ID, "")) //nolint:gosec // epoch ≥ 1
		lateDone <- err
	}()
	paneltest.Wait(t, ready)
	go func() {
		_, err := h.Process(ctx, d.NodeID, int64(d.Epoch), paneltest.Result(c.ID, "")) //nolint:gosec // epoch ≥ 1
		dupDone <- err
	}()
	p.WaitReadyOrBlocked(t, make(chan struct{})) // the duplicate waits on the node row
	close(release)
	if err := paneltest.Outcome(t, lateDone); err != nil {
		t.Fatalf("late success: %v (deadlock logged: %t)", err, strings.Contains(p.Logs.String(), "deadlock detected"))
	}
	if err := paneltest.Outcome(t, dupDone); err != nil {
		t.Fatalf("duplicate result: %v (deadlock logged: %t)", err, strings.Contains(p.Logs.String(), "deadlock detected"))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != "LockNode" {
		t.Fatalf("the late success did not take the node row exclusively first: %v", order)
	}
	if st, _ := p.Command(c.ID); st != "succeeded" {
		t.Fatalf("late success not applied: %s", st)
	}
}

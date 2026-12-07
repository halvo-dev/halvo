package nodelink_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Review finding 3a: the lost-command sweep and Hello take the node before
// the command; they no longer deadlock.
func TestSweepLostAndHelloLockOrder(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("sweep")
	d.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	_, cmd := p.CreateServer(admin, d.NodeID, "")
	if _, err := p.App.NodeLink.Process(context.Background(), d.NodeID, 1, paneltest.Accepted(cmd, p.Clock.Now())); err != nil {
		t.Fatal(err)
	}
	p.Clock.Advance(servers.LostGrace + time.Second)

	sweepReady, helloReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var helloOnce sync.Once
	sweepHook := pauseAt("NodeEpochForShare", sweepReady, release)
	tp := tracedLink(t, p, func(sql string) {
		sweepHook(sql)
		if strings.Contains(sql, "-- name: LockCommand ") {
			select {
			case <-sweepReady:
				helloOnce.Do(func() { close(helloReady); <-release })
			default:
			}
		}
	})
	dc := *d
	dc.P = tp
	sweepDone, helloDone := make(chan error, 1), make(chan error, 1)
	go func() { sweepDone <- tp.TracedServices.Sweep(context.Background()) }()
	paneltest.Wait(t, sweepReady)
	go func() {
		_, err := dc.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd, Open: true}})
		helloDone <- err
	}()
	p.WaitReadyOrBlocked(t, helloReady)
	close(release)
	if err := paneltest.Outcome(t, sweepDone); err != nil {
		t.Errorf("sweep: %v", err)
	}
	if err := paneltest.Outcome(t, helloDone); err != nil {
		t.Errorf("Hello: %v (deadlock logged: %t)", err, strings.Contains(p.Logs.String(), "deadlock detected"))
	}
}

// Review finding 3b: the expiry sweep (command, then server) and the Hello
// snapshot (server, then command) are serialized on the node.
func TestSweepExpiryAndHelloLockOrder(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("expiry")
	d.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	_, cmd := p.CreateServer(admin, d.NodeID, "")
	p.Clock.Advance(servers.CreateExpiry)

	expiryReady, helloReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var helloOnce sync.Once
	expiryHook := pauseAt("SetProvisioning", expiryReady, release)
	tp := tracedLink(t, p, func(sql string) {
		expiryHook(sql)
		if strings.Contains(sql, "-- name: LockCommand ") {
			select {
			case <-expiryReady:
				helloOnce.Do(func() { close(helloReady); <-release })
			default:
			}
		}
	})
	dc := *d
	dc.P = tp
	sweepDone, helloDone := make(chan error, 1), make(chan error, 1)
	go func() { sweepDone <- tp.TracedServices.Sweep(context.Background()) }()
	paneltest.Wait(t, expiryReady)
	go func() {
		_, err := dc.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd, Open: true}})
		helloDone <- err
	}()
	p.WaitReadyOrBlocked(t, helloReady)
	close(release)
	if err := paneltest.Outcome(t, sweepDone); err != nil {
		t.Errorf("sweep: %v", err)
	}
	if err := paneltest.Outcome(t, helloDone); err != nil {
		t.Errorf("Hello: %v (deadlock logged: %t)", err, strings.Contains(p.Logs.String(), "deadlock detected"))
	}
	if st, _ := p.Command(cmd); st != "expired" {
		t.Fatalf("command %s, want expired", st)
	}
}

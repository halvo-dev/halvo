package nodelink_test

import (
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Regression tests for the TASK-0008 re-review (2026-11-23).

// Re-review finding 1: a Hello that lists another node's command never
// row-locks it, so Hellos of two different nodes that each list the other's
// command first cannot deadlock (the node locks do not serialize them).
func TestReReviewForeignHelloLocks(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	a := p.EnrollNode("foreigna")
	b := p.EnrollNode("foreignb")
	a.MustHello(t)
	b.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	_, ca := p.CreateServer(admin, a.NodeID, "")
	_, cb := p.CreateServer(admin, b.NodeID, "")

	aReady, bReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	// Pause each Hello at its second command lock: after the foreign entry,
	// before its own command.
	secondLock := func(ready chan struct{}) func(string) {
		n := 0
		return func(sql string) {
			if strings.Contains(sql, "-- name: LockCommand ") {
				n++
				if n == 2 {
					close(ready)
					<-release
				}
			}
		}
	}
	ac, bc := *a, *b
	ac.P = tracedLink(t, p, secondLock(aReady))
	bc.P = tracedLink(t, p, secondLock(bReady))
	aDone, bDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := ac.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cb, Open: true}, {CommandId: ca, Open: true}})
		aDone <- err
	}()
	go func() {
		_, err := bc.Hello(nil, []*daemonv1.CommandStatus{{CommandId: ca, Open: true}, {CommandId: cb, Open: true}})
		bDone <- err
	}()
	paneltest.Wait(t, aReady)
	paneltest.Wait(t, bReady)
	close(release)
	for _, err := range []error{paneltest.Outcome(t, aDone), paneltest.Outcome(t, bDone)} {
		if err != nil {
			t.Errorf("Hellos with foreign entries: %v (deadlock logged: %t)", err, strings.Contains(p.Logs.String(), "deadlock detected"))
		}
	}
	// Each own command was accepted; the foreign entries changed nothing
	// else.
	for _, id := range []string{ca, cb} {
		if st, _ := p.Command(id); st != "accepted" {
			t.Errorf("command %s: %s, want accepted", id, st)
		}
	}
}

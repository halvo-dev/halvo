package link

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// SPEC-0014 D37, D59: the NodeRuntimeReport is sent after every connect
// and on every change, within its bounds (≤ 100 orphans, ≤ 16 locked
// fields, ≤ 64 interface addresses); without a builder nothing is sent (a
// v1.9 daemon).
func TestNodeRuntimeReportAfterConnectAndOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		changed := make(chan struct{}, 1)
		calls := 0
		h.client.NodeRuntimeChanged = changed
		h.client.NodeRuntime = func(context.Context) *daemonv1.NodeRuntimeReport {
			calls++
			r := &daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: calls == 1}
			for i := range 20 {
				r.LockedFields = append(r.LockedFields, "field_"+strconv.Itoa(i))
			}
			for range 150 {
				r.Orphans = append(r.Orphans, &daemonv1.OrphanContainer{ContainerId: "c"})
				r.InterfaceAddresses = append(r.InterfaceAddresses, &daemonv1.InterfaceAddress{Interface: "eth0"})
			}
			return r
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		first := (<-p.outgoing).GetNodeRuntime()
		if first == nil || !first.GetRemoteSettingsDisabled() || len(first.GetLockedFields()) != 16 || len(first.GetOrphans()) != 100 || len(first.GetInterfaceAddresses()) != 64 {
			t.Fatalf("first report %v", first)
		}
		changed <- struct{}{}
		synctest.Wait()
		second := (<-p.outgoing).GetNodeRuntime()
		if second == nil || second.GetRemoteSettingsDisabled() {
			t.Fatalf("change report %v", second)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestNoNodeRuntimeReportWithoutBuilder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		synctest.Wait()
		select {
		case m := <-p.outgoing:
			t.Fatalf("unexpected frame %v", m)
		default:
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// SPEC-0014 D37: every known server's ServerRuntimeReport after the
// connect, then only the changed ones whenever ServerRuntimeChanged
// receives.
func TestServerRuntimeReportsAfterConnectAndOnChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		changed := make(chan struct{}, 1)
		var asked []bool
		h.client.ServerRuntimeChanged = changed
		h.client.ServerRuntime = func(all bool) []*daemonv1.ServerRuntimeReport {
			asked = append(asked, all)
			if all {
				return []*daemonv1.ServerRuntimeReport{{ServerId: "srv_a"}, {ServerId: "srv_b"}, {ServerId: strings.Repeat("x", 31)}}
			}
			return []*daemonv1.ServerRuntimeReport{{ServerId: "srv_b", CrashLocked: true}}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- h.client.session(ctx) }()
		p := <-h.peers
		for _, want := range []string{"srv_a", "srv_b"} {
			if r := (<-p.outgoing).GetServerRuntime(); r == nil || r.GetServerId() != want {
				t.Fatalf("after connect: %v, want %s", r, want)
			}
		}
		changed <- struct{}{}
		synctest.Wait()
		if r := (<-p.outgoing).GetServerRuntime(); r == nil || r.GetServerId() != "srv_b" || !r.GetCrashLocked() {
			t.Fatalf("on change: %v", r)
		}
		select {
		case m := <-p.outgoing:
			t.Fatalf("unexpected frame %v", m)
		default:
		}
		if len(asked) != 2 || !asked[0] || asked[1] {
			t.Fatalf("calls %v", asked)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

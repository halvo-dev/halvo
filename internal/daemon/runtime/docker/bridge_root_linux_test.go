//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/network"
)

// followSettings runs the checks of the guard as halvod does until the test ends.
func (n *portNode) followSettings() {
	ctx, cancel := context.WithCancel(n.t.Context())
	var running sync.WaitGroup
	running.Go(func() { n.guard.Run(ctx) })
	n.t.Cleanup(func() { cancel(); running.Wait() })
}

func (n *portNode) wantBridge(t *testing.T, want network.BridgeStatus) {
	t.Helper()
	waitUntil(t, func() bool { got, ok := n.guard.Bridge(); return ok && got == want })
}

// wantMTU waits until the network has the MTU of the settings.
func (n *portNode) wantMTU(t *testing.T, mtu uint32) *network.NetworkInfo {
	t.Helper()
	n.wantBridge(t, network.BridgeStatus{MTU: mtu, Want: mtu})
	info, err := n.r.Network(t.Context(), network.NetworkName)
	if err != nil || info == nil || info.MTU != mtu || !info.Own {
		t.Fatalf("network %+v, %v; want the MTU %d", info, err, mtu)
	}
	return info
}

// linkMTU is the MTU of eth0 inside the container.
func (n *portNode) linkMTU(t *testing.T, s *portServer) string {
	t.Helper()
	actual, err := n.r.inspect(t.Context(), s.id)
	if err != nil || actual == nil || actual.Pid == 0 {
		t.Fatalf("inspect %s: %+v, %v", s.id, actual, err)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/root/sys/class/net/eth0/mtu", actual.Pid))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// watchTable reads the table every few milliseconds until the test ends, and
// reports it when it was not there or not the same.
func watchTable(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	list := func() (string, error) {
		b, err := network.ExecNFT{}.List(context.WithoutCancel(ctx))
		if err != nil {
			return "", err
		}
		return network.Canonical(b)
	}
	want, err := list()
	if err != nil || want == "" {
		t.Fatalf("table: %q, %v", want, err)
	}
	var watching sync.WaitGroup
	watching.Go(func() {
		pause := time.NewTicker(5 * time.Millisecond)
		defer pause.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-pause.C:
			}
			if got, err := list(); err != nil || got != want {
				t.Errorf("the table changed: %v\n%s", err, got)
				return
			}
		}
	})
	t.Cleanup(func() { cancel(); watching.Wait() })
}

// The MTU of the node settings reaches the servers after the bridge was
// recreated, and 0 goes back to Docker's default. Servers that run keep their
// network and others start next to them; the rules of S-15 hold all the time.
//
// Task: TASK-0675 AC-01, AC-02, AC-03
func TestRootTheBridgeFollowsTheMTU(t *testing.T) {
	n := newPortNode(t)
	probe := newHostProbe(t)
	watchTable(t)
	start := func(label, mtu string) *portServer {
		t.Helper()
		s, err := n.start(portSpec())
		if err != nil {
			t.Fatalf("%s: start: %v", label, err)
		}
		if got := n.linkMTU(t, s); got != mtu {
			t.Errorf("%s: MTU %s in the container, want %s", label, got, mtu)
		}
		return s
	}
	remove := func(servers ...*portServer) {
		t.Helper()
		for _, s := range servers {
			if err := errors.Join(n.r.Kill(t.Context(), s.id), n.r.Remove(t.Context(), s.id)); err != nil {
				t.Fatal(err)
			}
		}
	}
	first := n.wantMTU(t, 0)
	n.followSettings()
	running := start("before", "1500")

	n.guard.SetBridgeMTU(1400)
	n.wantBridge(t, network.BridgeStatus{State: network.BridgeWaiting, Want: 1400})
	next := start("while the MTU waits", "1500")
	if info, err := n.r.Network(t.Context(), network.NetworkName); err != nil || info == nil || info.ID != first.ID || info.Containers != 2 {
		t.Fatalf("the network of running servers: %+v, %v", info, err)
	}
	if err := n.guard.Require(); err != nil {
		t.Fatalf("starts while the MTU waits: %v", err)
	}

	// This one is created before the recreation and starts after it.
	between, err := n.create(portSpec())
	if err != nil {
		t.Fatal(err)
	}
	remove(running, next)
	second := n.wantMTU(t, 1400)
	if second.ID == first.ID {
		t.Fatal("the network was not recreated")
	}
	last, err := n.run(portSpec(), between.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := n.linkMTU(t, last); got != "1400" {
		t.Errorf("a container from before the recreation has the MTU %s", got)
	}
	after := start("after", "1400")
	n.assertS15(t, after, probe, "after")
	remove(last, after)

	n.guard.SetBridgeMTU(0)
	n.wantMTU(t, 0)
	start("back at the default", "1500")
	if calls := n.q.count(); calls != 0 {
		t.Errorf("servers were stopped %d times", calls)
	}
}

// Containers that start while the network is recreated find a network, the former
// or the new one, and the rules of S-15 hold for them.
//
// Task: TASK-0675 AC-02, AC-03
func TestRootStartsDuringTheRecreation(t *testing.T) {
	n := newPortNode(t)
	probe := newHostProbe(t)
	recreated := 0
	for i := range 8 {
		spec := portSpec()
		c, err := n.create(spec)
		if err != nil {
			t.Fatal(err)
		}
		before, err := n.r.Network(t.Context(), network.NetworkName)
		if err != nil || before == nil {
			t.Fatalf("network %+v, %v", before, err)
		}
		n.guard.SetBridgeMTU(uint32(1400 - i))
		checked := make(chan error, 1)
		go func() {
			_, _, err := n.guard.Start(t.Context(), n.guard.State()) // recreates a free network
			checked <- err
		}()
		if i%2 == 1 { // while the check looks at the network or already recreates it
			waitUntil(t, func() bool {
				now, err := n.r.Network(t.Context(), network.NetworkName)
				return err == nil && (now == nil || now.ID != before.ID)
			})
		}
		end, err := n.guard.BeginStart(t.Context())
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		s, err := n.run(spec, c.ID)
		end()
		if err != nil {
			t.Fatalf("%d: start: %v", i, err)
		}
		if err = <-checked; err != nil {
			t.Fatalf("%d: check: %v", i, err)
		}
		if after, err := n.r.Network(t.Context(), network.NetworkName); err == nil && after != nil && after.ID != before.ID {
			recreated++
		}
		if i == 7 {
			n.assertS15(t, s, probe, "last")
		}
		if err = errors.Join(n.r.Kill(t.Context(), s.id), n.r.Remove(t.Context(), s.id)); err != nil {
			t.Fatal(err)
		}
	}
	if recreated < 4 || n.q.count() != 0 {
		t.Errorf("recreated %d times, servers were stopped %d times", recreated, n.q.count())
	}
}

// halvod leaves a network with its name alone that it did not create.
//
// Task: TASK-0675 AC-03
func TestRootAForeignBridgeIsLeftAlone(t *testing.T) {
	n := newPortNode(t)
	sh(t, "docker", "network", "rm", network.NetworkName)
	id := strings.TrimSpace(sh(t, "docker", "network", "create", "--driver", "bridge", "--ipv6",
		"--subnet", bridgeV4.String(), "--gateway", bridgeV4.Addr().Next().String(), "--subnet", bridgeV6.String(),
		"--opt", "com.docker.network.bridge.name="+network.BridgeName, network.NetworkName))
	n.guard.SetBridgeMTU(1400)
	if _, _, err := n.guard.Start(t.Context(), n.guard.State()); err != nil {
		t.Fatal(err)
	}
	n.wantBridge(t, network.BridgeStatus{State: network.BridgeForeign, Want: 1400})
	if info, err := n.r.Network(t.Context(), network.NetworkName); err != nil || info == nil || info.ID != id || info.Own {
		t.Errorf("network %+v, %v; want %s untouched", info, err, id)
	}
	if _, err := n.start(portSpec()); err != nil {
		t.Errorf("start: %v", err)
	}
}

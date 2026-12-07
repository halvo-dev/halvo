//go:build linux && halvo_root

package docker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/moby/moby/client"
	"google.golang.org/protobuf/proto"
)

// Test-only, never shipped: SPEC-0007 D57 permits the MariaDB 10.11 fixture.
// Official image index pins were verified with docker buildx imagetools inspect.
const accessMariaDB = "mariadb:10.11.14@sha256:dbe56e20372fc6d6b8e0e396866ba89c4c7f128c38c4f59aaa54d957db95790c"
const accessPostgres = "postgres:18.6-alpine@sha256:9ba53c7d41ea093baf5c1ba635ba5434c4f979880527d49bb7d9237d3193085b"

func accessDB(t *testing.T, r *Runtime, image string, env, args []string, port uint16) {
	t.Helper()
	name := "halvo-t0064-" + ids.New(ids.Command)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := r.client.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			t.Errorf("fixture cleanup: %v", err)
		}
	})
	// These are host database fixtures. Tenant containers still use the runtime's
	// remapped namespace; only the host-network service needs the host userns.
	run := []string{"docker", "run", "-d", "--name", name, "--userns", "host", "--network", "host"}
	for _, value := range env {
		run = append(run, "-e", value)
	}
	run = append(run, image)
	run = append(run, args...)
	sh(t, run...)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		ready := true
		for _, addr := range []netip.Addr{hostV4, hostV6} {
			conn, err := (&net.Dialer{Timeout: 200 * time.Millisecond}).DialContext(ctx, "tcp", netip.AddrPortFrom(addr, port).String())
			if err != nil {
				ready = false
			} else {
				_ = conn.Close()
			}
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			t.Log(sh(t, "docker", "logs", name))
			t.Fatal("database fixture not ready")
		case <-tick.C:
		}
	}
}

// AC-14/25: real MariaDB and PostgreSQL share the node's host network.
// IPv4/IPv6 host checks prove the listeners exist before container negatives.
// AC: SPEC-0007 AC-14
// AC: SPEC-0007 AC-25
func TestRootContainerDatabaseAccess(t *testing.T) {
	n := newPortNode(t)
	accessDB(t, n.r, accessMariaDB, []string{"MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1"}, []string{"--bind-address=0.0.0.0,::"}, 3306)
	accessDB(t, n.r, accessPostgres, []string{"POSTGRES_HOST_AUTH_METHOD=trust"}, []string{"-p", "15432", "-c", "listen_addresses=*"}, 15432)
	panel, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = panel.Close() }()
	panelListenPort := panel.Addr().(*net.TCPAddr).Port
	if panelListenPort < 1 || panelListenPort > 65535 {
		t.Fatal("invalid panel listener port")
		return
	}
	panelPort := uint32(panelListenPort)
	protected := []*daemonv1.ProtectedTuple{{Port: 15432}, {Port: panelPort}}
	s := &daemonv1.NodeSettings{SettingsRevision: 1, ProtectedTuples: protected, ContainerAccess: []*daemonv1.ContainerAccess{{Address: hostV4.String(), Port: 3306}, {Address: hostV6.String(), Port: 3306}}}
	for _, addr := range []netip.Addr{hostV4, hostV6, egressV4, egressV6} {
		for _, port := range []uint32{15432, panelPort, 8443, 2022, 2375, 2376} {
			bad := proto.Clone(s).(*daemonv1.NodeSettings)
			bad.ContainerAccess = []*daemonv1.ContainerAccess{{Address: addr.String(), Port: port}}
			if err := n.guard.SetContainerAccess(t.Context(), bad, []uint16{8443, 2022}); !errors.Is(err, network.ErrAccessProtected) {
				t.Fatalf("protected %s:%d: %v", addr, port, err)
			}
		}
	}
	if err := n.guard.SetContainerAccess(t.Context(), s, []uint16{8443, 2022}); err != nil {
		t.Fatal(err)
	}
	a, err := n.start(portSpec())
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []netip.Addr{hostV4, hostV6} {
		for _, port := range []uint16{3306, 15432, uint16(panelListenPort)} {
			ap := netip.AddrPortFrom(addr, port)
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", ap.String())
			if err != nil {
				t.Fatalf("host listener %s absent: %v", ap, err)
			}
			_ = conn.Close()
			want := "dial failed"
			if port == 3306 {
				want = "dial ok"
			}
			got := a.do(t, "dial "+ap.String(), "dial ")
			if !strings.HasPrefix(got, want) {
				t.Fatalf("%s: %s", ap, got)
			}
		}
		// MariaDB listens on every host address, but only the exact declared
		// destination is reachable. An undeclared second local address is not.
		other := egressV4
		if addr.Is6() {
			other = egressV6
		}
		if got := a.do(t, "dial "+netip.AddrPortFrom(other, 3306).String(), "dial "); !strings.HasPrefix(got, "dial failed") {
			t.Fatal("widened exception", got)
		}
	}
	// Revoke an already established flow too: ct state established alone
	// would keep this container-originated connection open indefinitely.
	echo, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(hostV4.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = echo.Close() }()
	go func() {
		conn, err := echo.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		stop := context.AfterFunc(t.Context(), func() { _ = conn.Close() })
		defer stop()
		_, _ = io.Copy(conn, conn)
	}()
	endpoint := echo.Addr().(*net.TCPAddr).AddrPort()
	probe := proto.Clone(s).(*daemonv1.NodeSettings)
	probe.SettingsRevision = 2
	probe.ContainerAccess = append(probe.ContainerAccess, &daemonv1.ContainerAccess{Address: endpoint.Addr().String(), Port: uint32(endpoint.Port())})
	if err := n.guard.SetContainerAccess(t.Context(), probe, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.do(t, "probe-revocation "+endpoint.String(), "probe "); got != "probe ready" {
		t.Fatal(got)
	}
	revokedAt := time.Now()
	if err := n.guard.SetContainerAccess(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	if got := a.expect(t, "probe "); got != "probe blocked" || time.Since(revokedAt) >= 60*time.Second {
		t.Fatal("established connection not revoked within bound", got)
	}
	if err := n.guard.SetContainerAccess(t.Context(), &daemonv1.NodeSettings{ContainerAccess: s.ContainerAccess}, nil); !errors.Is(err, network.ErrAccessProtected) {
		t.Fatal("missing protection did not revoke", err)
	}
	if got := a.do(t, "dial "+net.JoinHostPort(hostV4.String(), strconv.Itoa(3306)), "dial "); !strings.HasPrefix(got, "dial failed") {
		t.Fatal("revoked exception reachable", got)
	}
	if err := n.guard.SetContainerAccess(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	// Alter the exception itself: the full canonical table check quarantines.
	sh(t, "nft", "flush", "chain", "inet", "halvo", "database_access")
	n.guard.Tick(t.Context(), false)
	if n.q.count() != 1 || !n.guard.Verified() {
		t.Fatal("exception deviation not quarantined/repaired")
	}
}

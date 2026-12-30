package platform

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
)

func quietLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// While the daemon was down, a server in the network of the host took a port of
// the daemon. It is stopped, and the listener opens as soon as the port is free
// (SPEC-0017 D3).
// Task: TASK-0559 AC-02
func TestListenOwnStopsTheServerOnThePort(t *testing.T) {
	squatter, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test listener
	if err != nil {
		t.Fatal(err)
	}
	address := squatter.Addr().String()
	var asked netip.AddrPort
	var stopped []string
	holders := portHolders{
		logger: quietLog(),
		find: func(_ context.Context, ap netip.AddrPort) ([]string, error) {
			asked = ap
			if len(stopped) > 0 {
				return nil, nil
			}
			return []string{"srv_a"}, nil
		},
		stop: func(_ context.Context, id string) error {
			stopped = append(stopped, id)
			return squatter.Close()
		},
	}
	l, err := holders.listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if l.Addr().String() != address || asked.String() != address || !slices.Equal(stopped, []string{"srv_a"}) {
		t.Fatalf("listener %v, asked for %v, stopped %v", l.Addr(), asked, stopped)
	}
}

// A port that no server holds ends the start at once, with the error of the
// listener. A free port asks for nobody.
// Task: TASK-0559 AC-02
func TestListenOwnForeignPort(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test listener
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	holders := portHolders{
		logger: quietLog(),
		find:   func(context.Context, netip.AddrPort) ([]string, error) { asked++; return nil, errors.New("no cgroups") },
		stop:   func(context.Context, string) error { t.Error("something was stopped"); return nil },
	}
	if _, err = holders.listen(t.Context(), "tcp", other.Addr().String()); !errors.Is(err, syscall.EADDRINUSE) || asked != 1 {
		t.Fatalf("error %v after %d searches", err, asked)
	}
	_ = other.Close()
	l, err := holders.listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil || asked != 1 {
		t.Fatalf("a free port: %v, %d searches", err, asked)
	}
	_ = l.Close()
}

// The listener for certificate orders is open only for a moment and may share
// its port with nobody. A server that has the port as its allocation is not
// stopped for it, one that just took it is.
// Task: TASK-0559 AC-02
func TestListenSparesAnAllocation(t *testing.T) {
	for _, c := range []struct {
		name      string
		allocated bool
		err       error
		stopped   bool
	}{
		{"allocated", true, nil, false},
		{"taken", false, nil, true},
		{"unknown", false, errors.New("store closed"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test listener
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = server.Close() }()
			port := netip.MustParseAddrPort(server.Addr().String()).Port()
			if !c.allocated {
				port++
			}
			stopped := false
			holders := portHolders{
				logger: quietLog(),
				find:   func(context.Context, netip.AddrPort) ([]string, error) { return []string{"srv_a"}, nil },
				stop:   func(context.Context, string) error { stopped = true; return server.Close() },
				allocated: func(context.Context) ([]netip.AddrPort, error) {
					return []netip.AddrPort{netip.AddrPortFrom(netip.IPv4Unspecified(), port)}, c.err
				},
			}
			l, err := holders.listen(t.Context(), "tcp", server.Addr().String())
			if stopped != c.stopped || c.stopped != (err == nil) || err != nil && !errors.Is(err, syscall.EADDRINUSE) {
				t.Fatalf("stopped %v, error %v", stopped, err)
			}
			if l != nil {
				_ = l.Close()
			}
		})
	}
}

// The ports of the daemon and of Docker and the protected tuples of the panel
// are never opened for a server in host mode, whatever its allocation says.
// Without readable settings nothing is known, so nothing is opened.
// Task: TASK-0559 AC-02
func TestAttackProtectedPorts(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "203.0.113.9", Port: 5432}, {Port: 9000}}}); err != nil {
		t.Fatal(err)
	}
	own := []uint16{8443, 2022}
	ports := protectedPorts(db, func() []uint16 { return own })
	protected, err := ports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{
		"203.0.113.9:8443": true, "127.0.0.1:2022": true, "[2001:db8::9]:8443": true, "203.0.113.9:2375": true, "203.0.113.9:2376": true,
		"203.0.113.9:5432": true, "[::ffff:203.0.113.9]:5432": true, "192.0.2.1:9000": true,
		"203.0.113.10:5432": false, "203.0.113.9:25565": false,
	} {
		if got := protected(netip.MustParseAddrPort(text)); got != want {
			t.Errorf("%s: protected %v, want %v", text, got, want)
		}
	}
	own = []uint16{9443} // the panel moved the daemon
	if protected, err = ports(t.Context()); err != nil || !protected(netip.MustParseAddrPort("203.0.113.9:9443")) {
		t.Fatalf("the new port of the daemon is not protected (%v)", err)
	}
	_ = db.Close()
	if _, err = protectedPorts(db, func() []uint16 { return nil })(t.Context()); err == nil {
		t.Fatal("no error without the settings")
	}
}

// Servers in host mode ask the DNS servers of the node settings, else those of
// the node itself, but never a resolver on the node.
// Task: TASK-0559 AC-02
func TestHostResolvers(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	file := filepath.Join(t.TempDir(), "resolv.conf")
	if err = os.WriteFile(file, []byte("nameserver 127.0.0.53\nnameserver 192.0.2.1\nnameserver 192.0.2.53\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := func(a netip.Addr) (bool, error) { return a == netip.MustParseAddr("192.0.2.1"), nil }
	resolvers := hostResolvers(db, []string{file}, local)
	check := func(want ...string) {
		t.Helper()
		got, err := resolvers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var text []string
		for _, a := range got {
			text = append(text, a.String())
		}
		if !slices.Equal(text, want) {
			t.Fatalf("resolvers %v, want %v", text, want)
		}
	}
	check("192.0.2.53")
	if err = db.SetNodeSettings(t.Context(), &daemonv1.NodeSettings{DnsServers: []string{"198.51.100.53"}}); err != nil {
		t.Fatal(err)
	}
	check("198.51.100.53")
}

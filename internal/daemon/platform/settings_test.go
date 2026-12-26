package platform

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

func settingsAddress(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range addrs {
		prefix, err := netip.ParsePrefix(entry.String())
		if err == nil && prefix.Addr().IsGlobalUnicast() && !prefix.Addr().IsLoopback() {
			return prefix.Addr().String()
		}
	}
	t.Fatal("test needs a configured non-loopback node address")
	return ""
}

func TestSettingsMissingProtectionDurablyRevokesAccess(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	g := &network.Guard{}
	apply := nodeSettingsHandler(db, g, []uint16{8443, 2022}, "")
	s := &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}}}
	if err := apply(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []*daemonv1.NodeSettings{nil, {}, {ReservedSharedCores: 1, MemoryReserveMib: 512, ContainerAccess: s.ContainerAccess}} {
		_ = apply(t.Context(), missing)
		stored, err := db.NodeSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := network.ValidateContainerAccess(stored, []uint16{8443, 2022}); len(stored.GetContainerAccess()) > 0 && err == nil {
			t.Fatal("revoked protection restored from durable settings")
		}
	}
}

func TestNodeSettingsPersistOnlyValidatedEntries(t *testing.T) {
	c, _, db := settingsHarness(t)
	g := c.guard
	apply := c.Snapshot
	s := &daemonv1.NodeSettings{ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}}, ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}, {Address: "127.0.0.1", Port: 3306}}}
	if err := apply(t.Context(), s); err != nil {
		t.Fatal("node refusal escaped into server path", err)
	}
	stored, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.GetContainerAccess()) != 1 || !errors.Is(g.AccessStatus(), network.ErrAccessProtected) {
		t.Fatal("unvalidated settings persisted or warning lost", stored, g.AccessStatus())
	}
}

func TestNodeContainerKnobSettings(t *testing.T) {
	want := []string{"console_lines_per_second", "console_backlog_lines"}
	for _, locked := range []bool{false, true} {
		if got := nodeRuntimeReport(locked).GetUnsupportedNodeSettings(); !slices.Equal(got, want) {
			t.Fatalf("unsupported_node_settings (locked %t) = %v", locked, got)
		}
	}
	c, _, db := settingsHarness(t)
	ctx := t.Context()
	base := &daemonv1.NodeSettings{
		SettingsRevision: 1, ReservedSharedCores: 1, MemoryReserveMib: 512,
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 15432}},
		ContainerAccess: []*daemonv1.ContainerAccess{{Address: settingsAddress(t), Port: 3306}},
	}
	if revision, err := c.Apply(ctx, base); err != nil || revision != 1 {
		t.Fatalf("apply defaults = %d, %v", revision, err)
	}
	for _, tc := range []struct {
		name        string
		set         func(*daemonv1.NodeSettings)
		unsupported bool
	}{
		{"tmpfs size", func(s *daemonv1.NodeSettings) { s.TmpfsSizeMib = 200 }, false},
		{"tmpfs exec", func(s *daemonv1.NodeSettings) { s.TmpfsExec = true }, false},
		{"pids", func(s *daemonv1.NodeSettings) { s.Pids = 1024 }, false},
		{"DNS", func(s *daemonv1.NodeSettings) { s.DnsServers = []string{"192.0.2.53"} }, false},
		{"chown", func(s *daemonv1.NodeSettings) { s.ChownOnStart = true }, false},
		{"throttle", func(s *daemonv1.NodeSettings) { s.ConsoleLinesPerSecond = 1000 }, true},
		{"backlog", func(s *daemonv1.NodeSettings) { s.ConsoleBacklogLines = 1000 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base.SettingsRevision++
			base.PullDisabled = !base.PullDisabled
			settings := proto.CloneOf(base)
			tc.set(settings)
			if revision, err := c.Apply(ctx, settings); revision != base.SettingsRevision || err != nil {
				t.Fatalf("apply = %d, %v", revision, err)
			}
			expected := settings
			if tc.unsupported {
				expected = base
			}
			if stored, err := db.NodeSettings(ctx); err != nil || !proto.Equal(stored, expected) || c.applied != base.SettingsRevision || c.guard.Require() != nil {
				t.Fatalf("applied = %d, stored = %v, want %v, err = %v", c.applied, stored, expected, err)
			}
		})
	}
	// A DNS server on this host is dropped; the rest of the snapshot applies.
	base.SettingsRevision++
	base.PullDisabled = !base.PullDisabled
	local := proto.CloneOf(base)
	local.DnsServers = []string{"192.0.2.53", settingsAddress(t)}
	if revision, err := c.Apply(ctx, local); revision != base.SettingsRevision || err != nil || c.guard.Require() != nil {
		t.Fatalf("apply with a local DNS server = %d, %v (%v)", revision, err, c.guard.Require())
	}
	if stored, err := db.NodeSettings(ctx); err != nil || !proto.Equal(stored, base) || !errors.Is(c.guard.AccessStatus(), network.ErrAccessProtected) {
		t.Fatalf("stored = %v, want %v, status %v, err = %v", stored, base, c.guard.AccessStatus(), err)
	}
	mtu := proto.CloneOf(base)
	mtu.SettingsRevision++
	mtu.BridgeMtu = 1400
	if revision, err := c.Apply(ctx, mtu); revision != 0 || !errors.Is(err, network.ErrUnavailable) || c.guard.Require() == nil {
		t.Fatalf("applied MTU to an incompatible bridge: %d, %v", revision, err)
	}
	if stored, err := db.NodeSettings(ctx); err != nil || stored.GetBridgeMtu() != 1400 {
		t.Fatalf("desired MTU was not persisted: %v, %v", stored, err)
	}
}

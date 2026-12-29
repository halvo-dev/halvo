package platform

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/runtime"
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
	for _, locked := range []bool{false, true} {
		if got := nodeRuntimeReport(locked).GetUnsupportedNodeSettings(); !slices.Equal(got, runtime.UnsupportedNodeSettings()) || len(got) != 0 {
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
		name string
		set  func(*daemonv1.NodeSettings)
	}{
		{"tmpfs size", func(s *daemonv1.NodeSettings) { s.TmpfsSizeMib = 200 }},
		{"tmpfs exec", func(s *daemonv1.NodeSettings) { s.TmpfsExec = true }},
		{"pids", func(s *daemonv1.NodeSettings) { s.Pids = 1024 }},
		{"DNS", func(s *daemonv1.NodeSettings) { s.DnsServers = []string{"192.0.2.53"} }},
		{"chown", func(s *daemonv1.NodeSettings) { s.ChownOnStart = true }},
		{"throttle", func(s *daemonv1.NodeSettings) { s.ConsoleLinesPerSecond = 1000 }},
		{"backlog", func(s *daemonv1.NodeSettings) { s.ConsoleBacklogLines = 1000 }},
		{"editor limit", func(s *daemonv1.NodeSettings) { s.EditorMaxBytes = proto.Uint32(8 << 20) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base.SettingsRevision++
			base.PullDisabled = !base.PullDisabled
			settings := proto.CloneOf(base)
			tc.set(settings)
			if revision, err := c.Apply(ctx, settings); revision != base.SettingsRevision || err != nil {
				t.Fatalf("apply = %d, %v", revision, err)
			}
			if stored, err := db.NodeSettings(ctx); err != nil || !proto.Equal(stored, settings) || c.applied != base.SettingsRevision || c.guard.Require() != nil {
				t.Fatalf("applied = %d, stored = %v, want %v, err = %v", c.applied, stored, settings, err)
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
	// Task: TASK-0675 AC-02. An MTU that the bridge does not have yet holds back
	// neither the settings nor a start, and neither does the way back.
	apply := func(what string, want network.BridgeStatus) {
		t.Helper()
		revision, err := c.Apply(ctx, mtu)
		if got, _ := c.guard.Bridge(); revision != mtu.SettingsRevision || err != nil || c.guard.Require() != nil || got != want {
			t.Fatalf("%s: %d, %v, starts: %v, state %+v", what, revision, err, c.guard.Require(), got)
		}
	}
	apply("another MTU", network.BridgeStatus{State: network.BridgeWaiting, Want: 1400})
	if stored, err := db.NodeSettings(ctx); err != nil || stored.GetBridgeMtu() != 1400 || c.applied != mtu.SettingsRevision {
		t.Fatalf("the MTU was not persisted: %v, %v, applied %d", stored, err, c.applied)
	}
	mtu.SettingsRevision++
	mtu.BridgeMtu = 0
	apply("Docker's default", network.BridgeStatus{})
}

// The File API reads the editor limit of the last accepted snapshot, also on a
// node that keeps its own settings; a snapshot without one brings back the
// default.
//
// Task: TASK-0691 AC-01 AC-02
func TestEditorLimitFollowsNodeSettings(t *testing.T) {
	for _, locked := range []bool{false, true} {
		c, _, db := settingsHarness(t)
		c.locked = locked
		limit := editorMaxBytes(t.Context(), db)
		if got := limit(); got != 0 {
			t.Fatalf("a node without settings has the limit %d", got)
		}
		for i, want := range []uint32{8 << 20, 1, 0} {
			s := &daemonv1.NodeSettings{SettingsRevision: uint64(i) + 1, ReservedSharedCores: 1, MemoryReserveMib: 512}
			if want != 0 {
				s.EditorMaxBytes = proto.Uint32(want)
			}
			if err := c.Snapshot(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			if got := limit(); got != want {
				t.Errorf("locked %t: limit %d, want %d", locked, got, want)
			}
		}
	}
}

// Task: TASK-0560 AC-01. Every accepted snapshot reaches the pipelines in use;
// a stale one does not, and zero is the default.
func TestConsoleLimitsFollowNodeSettings(t *testing.T) {
	c, _, _ := settingsHarness(t)
	c.console = &console.Limits{}
	p := console.NewLimitedPipeline(nil, c.console)
	apply := func(revision uint64, backlog uint32) int {
		t.Helper()
		revision++
		s := &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: 512, ConsoleBacklogLines: backlog}
		if _, err := c.Apply(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		for range 1000 {
			p.DaemonLine("line")
		}
		return p.BufferedLines()
	}
	if got := apply(2, 7); got != 7 {
		t.Fatalf("backlog = %d lines, want 7", got)
	}
	if got := apply(1, 9); got != 7 {
		t.Fatalf("a stale snapshot set the backlog to %d lines", got)
	}
	if got := apply(3, 0); got != console.DefaultBacklogLines {
		t.Fatalf("backlog = %d lines, want the default", got)
	}
}

// The limit of the File API is the value of the last applied snapshot, in
// bytes; without one there is no limit, and a store that cannot be read is an
// error, so that the write is refused.
//
// Task: TASK-0578 AC-02
func TestUploadLimitFollowsNodeSettings(t *testing.T) {
	c, _, db := settingsHarness(t)
	limit := uploadLimit(db)
	revision := uint64(0)
	for _, tt := range []struct {
		mib  *uint32
		want int64
	}{{nil, 0}, {new(uint32(1)), 1 << 20}, {new(uint32(1048576)), 1 << 40}, {new(uint32(0)), 0}, {new(uint32(7)), 7 << 20}, {nil, 0}} {
		revision++
		s := &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: 512, UploadLimitMib: tt.mib}
		if err := c.Snapshot(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if got, err := limit(t.Context()); err != nil || got != tt.want {
			t.Fatalf("limit %v: %d %v, want %d", tt.mib, got, err, tt.want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := limit(t.Context()); err == nil {
		t.Fatal("no error from a closed store")
	}
	b, err := os.ReadFile("run.go")
	if err != nil || !strings.Contains(string(b), "files.UploadLimit = uploadLimit(db)") {
		t.Fatal("Run does not install the limit:", err)
	}
}

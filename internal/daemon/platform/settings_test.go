package platform

import (
	"errors"
	"net"
	"net/netip"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/store"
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

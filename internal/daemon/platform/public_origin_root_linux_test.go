//go:build linux && halvo_root

package platform

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/nfttest"
	"github.com/halvo/halvo/internal/daemon/store"
)

// The bridge facts are fixed, while the settings acknowledgement uses the
// real kernel nft apply/read-back path. No Docker networks are mutated.
type originRootDocker struct{ config network.Config }

func (d originRootDocker) Network(context.Context, string) (*network.NetworkInfo, error) {
	return &network.NetworkInfo{Driver: "bridge", BridgeName: d.config.Bridge, IPv4: d.config.IPv4, IPv6: d.config.IPv6, GatewayIPv4: d.config.IPv4.Addr().Next(), IPv6Enabled: true, ICC: true, IPMasquerade: true}, nil
}
func (originRootDocker) CreateNetwork(context.Context, string, network.Config) error { return nil }
func (originRootDocker) RemoveNetwork(context.Context, string) error                 { return nil }
func (originRootDocker) Subnets(context.Context, string) ([]netip.Prefix, error)     { return nil, nil }
func (originRootDocker) LocalNetworks(context.Context) ([]network.LocalNetwork, error) {
	return nil, nil
}
func (originRootDocker) Disconnect(context.Context, string) (int, error) { return 0, nil }

func TestRootPublicOriginSettingsVerifiedAndPersistent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	if _, err := exec.LookPath("nft"); err != nil {
		t.Fatal("nft is required")
	}
	nfttest.LockHostTable(t)
	cfg := network.Config{Bridge: network.BridgeName, IPv4: netip.MustParsePrefix(network.DefaultIPv4), IPv6: netip.MustParsePrefix(network.DefaultIPv6), PanelAddrs: []netip.Addr{netip.MustParseAddr("10.0.0.5")}, PanelPort: 443}
	g := &network.Guard{Docker: originRootDocker{config: cfg}, NFT: network.ExecNFT{}, Config: cfg, RequireSettings: true}
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "nft", "delete", "table", "inet", "halvo").Run() })
	if _, _, err := g.Start(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	origins, err := api.NewOriginSet("https://old.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &nodeSettingsController{db: db, guard: g, origins: origins, locked: true}
	next := &daemonv1.NodeSettings{SettingsRevision: 2, ReservedSharedCores: 1, MemoryReserveMib: 512, ProtectedTuples: []*daemonv1.ProtectedTuple{{Port: 5432}}, PanelOrigins: []string{"https://old.example", "https://new.example"}}
	ack, err := c.Apply(t.Context(), next)
	if err != nil || ack != 2 || !origins.Allows("https://new.example") {
		_ = db.Close()
		t.Fatalf("verified origin acknowledgement: %d %v", ack, err)
	}
	if err := g.Require(); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(t.Context(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	saved, err := db.NodeSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := api.NewOriginSet("https://old.example", saved.GetPanelOrigins())
	if err != nil || !restarted.Allows("https://new.example") || !restarted.Allows("https://old.example") {
		t.Fatal("restart lost authenticated browser origins", err)
	}
}

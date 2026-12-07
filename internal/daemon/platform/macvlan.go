package platform

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/version"
)

// newMacvlan builds the SPEC-0013 macvlan manager. Without
// --macvlan-parent it stays disabled (every macvlan start is
// macvlan_unavailable and a running macvlan server fails its reattach).
func newMacvlan(ctx context.Context, c config.Config, rt *docker.Runtime, guard *network.Guard, db *store.Store, logger *slog.Logger) (*macvlan.Manager, error) {
	var holder struct {
		once   sync.Once
		rootfs []byte
		digest string
		err    error
	}
	m := &macvlan.Manager{Parent: c.MacvlanParent, Docker: rt, NS: macvlan.HostNamespaces{}, NFT: macvlan.ExecNFT{},
		HostAddrs: HostAddrs, Panel: guard.Panel, HolderRef: HolderRef(version.Version),
		UID: uint32(c.UID), GID: uint32(c.GID), StateDir: c.StateDir, Logger: logger, //nolint:gosec // config bounds the IDs to 32 bits
		Holder: func() ([]byte, string, error) {
			holder.once.Do(func() {
				exe, err := os.Executable()
				if err != nil {
					holder.err = err
					return
				}
				holder.rootfs, holder.digest, holder.err = macvlan.HolderRootfs(exe)
			})
			return holder.rootfs, holder.digest, holder.err
		}}
	stored, err := db.NodeSettings(ctx)
	if err != nil {
		return nil, err
	}
	m.SetPool(ctx, stored.GetMacvlan())
	if err = m.Start(ctx); err != nil {
		logger.Error("macvlan mode not verified at start; macvlan starts are refused until it verifies", "error", err.Error())
	}
	return m, nil
}

// HostAddrs lists every address of every host interface (SPEC-0013 D5).
func HostAddrs() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		default:
			continue
		}
		if got, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, got.Unmap())
		}
	}
	return out, nil
}

// HolderRef is the local-only holder image of this daemon version (D4):
// halvo/netns-holder:<version>, with characters a Docker tag cannot hold
// replaced.
func HolderRef(v string) string {
	tag := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, v)
	if tag == "" || tag[0] == '.' || tag[0] == '-' {
		tag = "v" + tag
	}
	if len(tag) > 128 {
		tag = tag[:128]
	}
	return macvlan.HolderRepository + ":" + tag
}

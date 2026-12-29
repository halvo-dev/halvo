package platform

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
)

// AC-31 (D3): SystemInfo.api_port is the --listen port; the API and SFTP
// ports are the daemon's own ports of D12.
// AC: SPEC-0005 AC-31
func TestListenPortAndOwnPorts(t *testing.T) {
	for listen, want := range map[string]uint16{":8443": 8443, "127.0.0.1:2022": 2022, "[::]:9000": 9000, "": 0, "bad": 0, ":70000": 0} {
		if got := listenPort(listen); got != want {
			t.Fatal(listen, got, want)
		}
	}
	for sftp, want := range map[string][]uint16{":2022": {8443, 2022}, "": {8443}} {
		c := config.Config{StateDir: t.TempDir(), Listen: ":8443", SftpListen: sftp}
		if got := newRemoteSettings(c, enroll.ContractVersion, "node", store.Enrollment{Epoch: 1}, slog.New(slog.DiscardHandler)).ownPorts(); !slices.Equal(got, want) {
			t.Fatal(got)
		}
	}
}

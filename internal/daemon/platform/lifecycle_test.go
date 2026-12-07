package platform

import (
	"slices"
	"testing"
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
	if got := ownPorts(8443, 2022); !slices.Equal(got, []uint16{8443, 2022}) {
		t.Fatal(got)
	}
	if got := ownPorts(8443, 0); !slices.Equal(got, []uint16{8443}) {
		t.Fatal(got)
	}
}

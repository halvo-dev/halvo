package hostnet

import (
	"io"
	"net/netip"
	"os"
	"strings"
)

// maxResolvers is what a resolver library reads of a resolv.conf.
const maxResolvers = 3

// UpstreamFiles are where a node keeps the DNS servers it asks itself.
// systemd-resolved writes the ones behind its local stub into the first.
var UpstreamFiles = []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"}

// Upstream returns the DNS servers of the first file that names one which is
// not on this node: the guard blocks a local resolver (T-C07).
func Upstream(files []string, local func(netip.Addr) (bool, error)) ([]netip.Addr, error) {
	for _, path := range files {
		f, err := os.Open(path) //nolint:gosec // fixed system paths
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if err != nil {
			continue
		}
		var out []netip.Addr
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || fields[0] != "nameserver" || len(out) == maxResolvers {
				continue
			}
			a, err := netip.ParseAddr(fields[1])
			if err != nil || a.Zone() != "" || !a.Unmap().IsGlobalUnicast() {
				continue
			}
			a = a.Unmap()
			here, err := local(a)
			if err != nil {
				return nil, err
			}
			if !here {
				out = append(out, a)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, nil
}

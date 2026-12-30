package platform

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// socketTables is where hostNetworkCheck reads the sockets of the node; tests
// replace it.
var socketTables = "/proc/net"

const (
	maxSocketTable = 4 << 20
	maxListed      = 20
)

// hostNetworkCheck shows the operator what --allow-host-network opens (SPEC-0017
// D3): no firewall rule applies to abstract UNIX sockets, so a server in host
// mode reaches them, and only the rules of the daemon keep it from the services
// that listen on every address.
func hostNetworkCheck(c config.Config) doctor.Check {
	check := doctor.Check{ID: "host_network", Status: doctor.OK, Detail: "off; servers cannot use the network of this node (--allow-host-network)"}
	if !c.AllowHostNetwork {
		return check
	}
	sockets, err := abstractSockets()
	if err == nil {
		var listeners []string
		if listeners, err = wildcardListeners(); err == nil {
			check.Detail = terminalSafe("allowed; abstract UNIX sockets that a server in host mode can reach: " + listed(sockets) +
				"; listeners on every address, kept from it by the rules of the daemon only: " + listed(listeners))
			return check
		}
	}
	check.Status, check.Detail = doctor.Warning, "allowed; the sockets of this node cannot be read: "+err.Error()
	check.Fix = "run halvod doctor as root"
	return check
}

func listed(names []string) string {
	switch n := len(names); {
	case n == 0:
		return "none"
	case n > maxListed:
		return strings.Join(names[:maxListed], ", ") + fmt.Sprintf(" and %d more", n-maxListed)
	}
	return strings.Join(names, ", ")
}

// socketTable calls each with the fields of every line but the header.
func socketTable(name string, each func([]string)) error {
	f, err := os.OpenInRoot(socketTables, name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(io.LimitReader(f, maxSocketTable))
	lines.Scan()
	for lines.Scan() {
		each(strings.Fields(lines.Text()))
	}
	return lines.Err()
}

// abstractSockets are the names of the abstract UNIX sockets, with "@" for the
// leading zero byte. Names the kernel chose itself ("@" and five hex digits)
// belong to unnamed clients and are left out.
func abstractSockets() ([]string, error) {
	var out []string
	err := socketTable("unix", func(f []string) {
		if len(f) < 8 || !strings.HasPrefix(f[7], "@") {
			return
		}
		if _, err := strconv.ParseUint(f[7][1:], 16, 32); err == nil && len(f[7]) == 6 {
			return
		}
		out = append(out, strings.Join(f[7:], " "))
	})
	slices.Sort(out)
	return slices.Compact(out), err
}

// wildcardListeners are the ports with a TCP listener or an unconnected UDP
// socket on 0.0.0.0 or [::], such as "tcp 22".
func wildcardListeners() ([]string, error) {
	type port struct {
		proto  string
		number uint64
	}
	var found []port
	for _, table := range []struct{ name, proto, state string }{{"tcp", "tcp", "0A"}, {"tcp6", "tcp", "0A"}, {"udp", "udp", "07"}, {"udp6", "udp", "07"}} {
		err := socketTable(table.name, func(f []string) {
			if len(f) < 4 || f[3] != table.state {
				return
			}
			addr, hex, ok := strings.Cut(f[1], ":")
			n, err := strconv.ParseUint(hex, 16, 16)
			if ok && err == nil && n != 0 && strings.Trim(addr, "0") == "" {
				found = append(found, port{table.proto, n})
			}
		})
		if err != nil && (!os.IsNotExist(err) || !strings.HasSuffix(table.name, "6")) { // no IPv6 on this node
			return nil, err
		}
	}
	slices.SortFunc(found, func(a, b port) int {
		return strings.Compare(fmt.Sprintf("%s%05d", a.proto, a.number), fmt.Sprintf("%s%05d", b.proto, b.number))
	})
	var out []string
	for _, p := range slices.Compact(found) {
		out = append(out, fmt.Sprintf("%s %d", p.proto, p.number))
	}
	return out, nil
}

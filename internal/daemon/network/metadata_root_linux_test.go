//go:build linux && halvo_root

package network_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// TestRootMetadataEgress models tenant, node and provider as isolated network
// namespaces. Real TCP endpoints are reachable before/after each filter, so a
// routing failure cannot masquerade as metadata isolation. No cloud is contacted.
func TestRootMetadataEgress(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("hv190-%d-", os.Getpid())
	tenant, node, provider := prefix+"tenant", prefix+"node", prefix+"provider"
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, args[0], args[1:]...) // #nosec G204 -- Program and argv come only from this test's fixed namespace setup calls.
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	for _, ns := range []string{tenant, node, provider} {
		run("", "ip", "netns", "add", ns)
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanupCancel()
			if out, err := exec.CommandContext(cleanupCtx, "ip", "netns", "delete", ns).CombinedOutput(); err != nil { // #nosec G204 -- Namespace is generated above from the test PID and a fixed suffix.
				t.Errorf("cleanup %s: %v %s", ns, err, out)
			}
		})
		run("", "ip", "-n", ns, "link", "set", "lo", "up")
	}
	ip := func(ns string, args ...string) { t.Helper(); run("", append([]string{"ip", "-n", ns}, args...)...) }
	in := func(ns string, args ...string) {
		t.Helper()
		run("", append([]string{"ip", "netns", "exec", ns}, args...)...)
	}
	ip(node, "link", "add", "halvo0", "type", "bridge")
	ip(node, "link", "set", "halvo0", "address", "02:00:00:19:00:01")
	ip(node, "link", "set", "halvo0", "up")
	ip(node, "link", "add", "ct0", "type", "veth", "peer", "name", "eth0", "netns", tenant)
	ip(node, "link", "set", "ct0", "master", "halvo0")
	ip(node, "link", "set", "ct0", "up")
	ip(tenant, "link", "set", "eth0", "address", "02:00:00:19:00:02")
	ip(tenant, "link", "set", "eth0", "up")
	ip(node, "link", "add", "wan0", "type", "veth", "peer", "name", "eth0", "netns", provider)
	ip(node, "link", "set", "wan0", "address", "02:00:00:19:00:03")
	ip(node, "link", "set", "wan0", "up")
	ip(provider, "link", "set", "eth0", "address", "02:00:00:19:00:04")
	ip(provider, "link", "set", "eth0", "up")
	for _, entry := range []struct{ ns, dev, v4, v6 string }{
		{tenant, "eth0", "192.168.50.130/24", "fd12:190:1::2/64"},
		{node, "halvo0", "192.168.50.1/24", "fd12:190:1::1/64"},
		{node, "wan0", "198.18.0.1/24", "fd12:190:2::1/64"},
		{provider, "eth0", "198.18.0.2/24", "fd12:190:2::2/64"},
	} {
		ip(entry.ns, "addr", "add", entry.v4, "dev", entry.dev)
		ip(entry.ns, "-6", "addr", "add", entry.v6, "dev", entry.dev, "nodad")
	}
	// Static neighbors avoid depending on asynchronous link-local DAD/ND.
	for _, n := range []struct{ ns, dev, address, mac string }{
		{tenant, "eth0", "fd12:190:1::1", "02:00:00:19:00:01"},
		{node, "halvo0", "fd12:190:1::2", "02:00:00:19:00:02"},
		{node, "wan0", "fd12:190:2::2", "02:00:00:19:00:04"},
		{provider, "eth0", "fd12:190:2::1", "02:00:00:19:00:03"},
	} {
		ip(n.ns, "-6", "neigh", "replace", n.address, "lladdr", n.mac, "nud", "permanent", "dev", n.dev)
	}
	in(node, "sysctl", "-qw", "net.ipv4.ip_forward=1", "net.ipv6.conf.all.forwarding=1")
	ip(tenant, "route", "add", "default", "via", "192.168.50.1")
	ip(tenant, "-6", "route", "add", "default", "via", "fd12:190:1::1")
	ip(provider, "route", "add", "default", "via", "198.18.0.1")
	ip(provider, "-6", "route", "add", "default", "via", "fd12:190:2::1")
	var targets []netip.Addr
	for _, d := range servicedestinations.All() {
		targets = append(targets, d.Address)
	}
	// The DNS exception must not open port 53 on the rest of the /16.
	targets = append(targets, netip.MustParseAddr("169.254.42.42"))
	controls := []netip.Addr{netip.MustParseAddr("10.77.0.1"), netip.MustParseAddr("8.8.8.8")}
	for _, a := range append(append([]netip.Addr(nil), targets...), controls...) {
		family, gateway := "-4", "198.18.0.2"
		if a.Is6() {
			family, gateway = "-6", "fd12:190:2::2"
		}
		ip(provider, family, "addr", "add", netip.PrefixFrom(a, a.BitLen()).String(), "dev", "lo", "nodad")
		ip(node, family, "route", "add", netip.PrefixFrom(a, a.BitLen()).String(), "via", gateway)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, "ip", "netns", "exec", provider, exe, "-test.run=^TestMetadataNamespaceHelper$") // #nosec G204 -- Fixed ip command, generated namespace and this test's own executable.
	server.Env = append(os.Environ(), "HALVO_METADATA_HELPER=listen")
	stdout, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	server.Stderr = os.Stderr
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("endpoint readiness: %q %v", line, err)
	}
	probe := func(ns string, a netip.Addr, transport string, port uint16, blocked bool) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "ip", "netns", "exec", ns, exe, "-test.run=^TestMetadataNamespaceHelper$") // #nosec G204 -- Fixed ip command, test-owned namespace and this test's own executable.
		cmd.Env = append(os.Environ(), "HALVO_METADATA_HELPER="+netip.AddrPortFrom(a, port).String(), "HALVO_METADATA_NETWORK="+transport, fmt.Sprintf("HALVO_METADATA_BLOCKED=%t", blocked))
		if out, err := cmd.CombinedOutput(); err != nil {
			for _, ns := range []string{tenant, node, provider} {
				t.Log(ns, run("", "ip", "-n", ns, "-6", "addr"), run("", "ip", "-n", ns, "-6", "route"), run("", "ip", "-n", ns, "-6", "neigh"))
			}
			t.Log(run("", "ip", "netns", "exec", provider, "ss", "-lnpt"))
			t.Fatalf("probe %s -> %s/%s:%d blocked=%t: %v\n%s", ns, a, transport, port, blocked, err, out)
		}
	}
	for _, a := range targets {
		probe(tenant, a, "tcp", 80, false)
		probe(tenant, a, "udp", 80, false)
		probe(tenant, a, "tcp", 53, false)
		probe(tenant, a, "udp", 53, false)
		if servicedestinations.Contains(servicedestinations.DNS53, a) {
			probe(tenant, a, "tcp", 32526, false)
		}
	}
	bridge, err := network.Ruleset(network.Config{Bridge: "halvo0", IPv4: netip.MustParsePrefix("192.168.50.0/24"), IPv6: netip.MustParsePrefix("fd12:190:1::/64")})
	if err != nil {
		t.Fatal(err)
	}
	p := macvlan.Pool{Subnet: netip.MustParsePrefix("192.168.50.0/24"), Gateway: netip.MustParseAddr("192.168.50.1"), Range: netip.MustParsePrefix("192.168.50.128/26")}
	inputs := macvlan.Inputs{Host: []netip.Addr{netip.MustParseAddr("198.18.0.1"), p.Gateway}}
	parent, err := macvlan.ParentRuleset("wan0", p, inputs)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := macvlan.GuardRuleset(netip.MustParseAddr("192.168.50.130"), p, inputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, layer := range []struct{ name, ns, script, family, table string }{
		{"bridge", node, bridge, "inet", "halvo"},
		{"parent", node, parent, "netdev", "halvo_macvlan"},
		{"guard", tenant, guard, "inet", "halvo_guard"},
	} {
		t.Log("independent filter layer:", layer.name)
		run(layer.script, "ip", "netns", "exec", layer.ns, "nft", "-f", "-")
		for _, a := range targets {
			// D32(2): the parent handles IPv4, the netns guard drops all IPv6.
			blocked := layer.name != "parent" || a.Is4()
			probe(tenant, a, "tcp", 80, blocked)
			probe(tenant, a, "udp", 80, blocked)
			dnsBlocked := blocked && (!servicedestinations.Contains(servicedestinations.DNS53, a) || layer.name == "guard" && a.Is6())
			probe(tenant, a, "tcp", 53, dnsBlocked)
			probe(tenant, a, "udp", 53, dnsBlocked)
			if servicedestinations.Contains(servicedestinations.DNS53, a) {
				probe(tenant, a, "tcp", 32526, blocked)
			}
			if layer.name != "guard" {
				probe(node, a, "tcp", 80, false)
				probe(node, a, "tcp", 53, false)
				probe(node, a, "udp", 53, false)
			}
		}
		for _, a := range controls {
			probe(tenant, a, "tcp", 80, false)
		}
		in(layer.ns, "nft", "delete", "table", layer.family, layer.table)
		for _, a := range targets {
			probe(tenant, a, "tcp", 80, false)
			probe(tenant, a, "udp", 80, false)
			probe(tenant, a, "tcp", 53, false)
			probe(tenant, a, "udp", 53, false)
		}
	}
}

// TestMetadataNamespaceHelper runs only when explicitly invoked in a test
// namespace. The listening process is terminated by its owning test.
func TestMetadataNamespaceHelper(t *testing.T) {
	mode := os.Getenv("HALVO_METADATA_HELPER")
	if mode == "" {
		return
	}
	if mode == "listen" {
		lc := net.ListenConfig{}
		var addresses []netip.Addr
		for _, destination := range servicedestinations.All() {
			addresses = append(addresses, destination.Address)
		}
		addresses = append(addresses, netip.MustParseAddr("169.254.42.42"))
		for _, address := range append(append([]netip.Addr(nil), addresses...), netip.MustParseAddr("10.77.0.1"), netip.MustParseAddr("8.8.8.8")) {
			for _, port := range []string{"80", "32526"} {
				ln, err := lc.Listen(t.Context(), "tcp", net.JoinHostPort(address.String(), port))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = ln.Close() }()
				srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "metadata-mock\n") })}
				go func() { _ = srv.Serve(ln) }()
			}
			ln, err := lc.Listen(t.Context(), "tcp", net.JoinHostPort(address.String(), "53"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					_ = conn.SetDeadline(time.Now().Add(time.Second))
					var size [2]byte
					if _, err := io.ReadFull(conn, size[:]); err == nil {
						n := binary.BigEndian.Uint16(size[:])
						if n >= 12 && n <= 512 {
							message := make([]byte, n)
							if _, err := io.ReadFull(conn, message); err == nil {
								message[2] |= 0x80
								_, _ = conn.Write(append(size[:], message...))
							}
						}
					}
					_ = conn.Close()
				}
			}()
		}
		for _, address := range addresses {
			for _, port := range []string{"53", "80"} {
				// Bind each destination so connected UDP probes receive replies
				// from the queried service IP, rather than the primary veth IP.
				pc, err := lc.ListenPacket(t.Context(), "udp", net.JoinHostPort(address.String(), port))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = pc.Close() }()
				go func() {
					var message [512]byte
					for {
						n, addr, err := pc.ReadFrom(message[:])
						if err != nil {
							return
						}
						if n >= 12 {
							message[2] |= 0x80
							_, _ = pc.WriteTo(message[:n], addr)
						}
					}
				}()
			}
		}
		fmt.Println("ready")
		<-t.Context().Done()
		return
	}
	blocked := os.Getenv("HALVO_METADATA_BLOCKED") == "true"
	budget := time.Second
	if blocked {
		budget = 150 * time.Millisecond
	}
	d := net.Dialer{Timeout: budget}
	transport := os.Getenv("HALVO_METADATA_NETWORK")
	conn, err := d.DialContext(t.Context(), transport, mode)
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}
	if err == nil {
		_ = conn.SetDeadline(time.Now().Add(budget))
		ap := netip.MustParseAddrPort(mode)
		if ap.Port() == 53 || transport == "udp" {
			query := [...]byte{0x19, 0, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 4, 't', 'e', 's', 't', 0, 0, 1, 0, 1}
			message := query[:]
			if transport == "tcp" {
				message = append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query[:]...)
			}
			_, err = conn.Write(message)
			if err == nil {
				response := make([]byte, len(message))
				_, err = io.ReadFull(conn, response)
				if err == nil {
					if transport == "tcp" {
						response = response[2:]
					}
					if response[0] != query[0] || response[1] != query[1] || response[2]&0x80 == 0 {
						t.Fatal("invalid mock DNS response")
					}
				}
			}
		} else {
			_, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: metadata.test\r\nConnection: close\r\n\r\n")
			if err == nil {
				var response *http.Response
				response, err = http.ReadResponse(bufio.NewReader(conn), nil)
				if err == nil {
					body, readErr := io.ReadAll(response.Body)
					_ = response.Body.Close()
					err = readErr
					if err == nil && string(body) != "metadata-mock\n" {
						t.Fatal("invalid mock HTTP response")
					}
				}
			}
		}
	}
	if blocked {
		if err == nil {
			t.Fatal("tenant reached metadata mock")
		}
		var timeout net.Error
		// An output-hook DROP can report EPERM synchronously for UDP sends;
		// forwarded drops time out. Other errors must not hide fixture failures.
		if !errors.Is(err, syscall.EPERM) && (!errors.As(err, &timeout) || !timeout.Timeout()) {
			t.Fatalf("unexpected refusal instead of firewall timeout or EPERM: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
}

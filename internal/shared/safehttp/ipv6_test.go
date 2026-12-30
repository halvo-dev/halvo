package safehttp

import (
	"context"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"testing"
)

// notPublicIPv6 are addresses that the public policy refuses: the first ones
// lie outside 2000::/3, the others are ranges in it with another purpose.
var notPublicIPv6 = map[string]string{
	"IPv4-translated, private":    "::ffff:0:10.0.0.60",
	"IPv4-translated, loopback":   "::ffff:0:127.0.0.1",
	"IPv4-translated, metadata":   "::ffff:0:169.254.169.254",
	"IPv4-translated, public":     "::ffff:0:8.8.8.8",
	"NAT64, private":              "64:ff9b::a00:3c",
	"NAT64, public":               "64:ff9b::808:808",
	"NAT64, local prefix":         "64:ff9b:1::a00:3c",
	"discard only":                "100::1",
	"dummy prefix":                "100:0:0:1::1",
	"below the public space":      "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
	"above the public space":      "4000::",
	"unassigned":                  "8000::1",
	"segment routing":             "5f00::1",
	"unique local":                "fd12::1",
	"unique local, not in use":    "fc00::1",
	"next to unique local":        "fe00::1",
	"link-local":                  "fe80::1",
	"site-local":                  "fec0::1",
	"multicast":                   "ff0e::1",
	"IPv4-compatible":             "::8.8.8.8",
	"6to4, private":               "2002:a00:3c::1",
	"6to4, public":                "2002:808:808::1",
	"Teredo":                      "2001:0:a00:3c::1",
	"benchmarking":                "2001:2::1",
	"ORCHIDv2":                    "2001:20::1",
	"documentation":               "2001:db8::1",
	"documentation, second block": "3fff::1",
}

// Only 2000::/3 is public for IPv6, less the ranges in it that have another
// purpose, whoever asks. An address that embeds an IPv4 address is no way
// around the rules for that one.
//
// Task: TASK-0698 AC-05 (T-B12)
func TestAttackIPv6OutsideThePublicSpace(t *testing.T) {
	public := netip.MustParsePrefix("2000::/3")
	check := (policy{public: true}).check
	for name, address := range notPublicIPv6 {
		if err := check(netip.MustParseAddr(address)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s, %s: %v", name, address, err)
		}
	}
	for _, address := range []string{"2000::1", "2606:4700:4700::1111", "2001:4860:4860::8888", "2a01:4f8::1", "2003::1", "3ffe:ffff::1"} {
		if err := check(netip.MustParseAddr(address)); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	random := rand.New(rand.NewPCG(6, 98)) //nolint:gosec // the same addresses in every run
	for range 100_000 {
		var raw [16]byte
		binary.LittleEndian.PutUint64(raw[:8], random.Uint64())
		binary.LittleEndian.PutUint64(raw[8:], random.Uint64())
		if a := netip.AddrFrom16(raw); !public.Contains(a) && check(a) == nil {
			t.Fatalf("%s is public", a)
		}
	}

	// The same through every client that reaches public addresses.
	resolver, dialer := newResolver(), newDialer()
	unary, err := NewPublic(PublicConfig{Resolver: resolver, Dialer: dialer})
	if err != nil {
		t.Fatal(err)
	}
	pull, err := NewPublicPull(PublicConfig{Resolver: resolver, Dialer: dialer})
	if err != nil {
		t.Fatal(err)
	}
	d := policyDialer(t, DialPolicy{})
	d.resolver, d.dialer = resolver, dialer
	for name, address := range notPublicIPv6 {
		resolver.set("name.example", address)
		for _, url := range []string{"https://name.example/", "https://[" + address + "]/"} {
			for client, c := range map[string]doer{"public": unary.Unary(), "pull": pull} {
				if _, err := get(t, c, url); !errors.Is(err, ErrBlockedAddress) {
					t.Errorf("%s client, %s, %s: %v", client, name, url, err)
				}
			}
		}
		for _, target := range []string{"name.example:443", "[" + address + "]:443"} {
			if conn, err := d.DialContext(t.Context(), "tcp", target); !errors.Is(err, ErrBlockedAddress) {
				if err == nil {
					_ = conn.Close()
				}
				t.Errorf("policy dialer, %s, %s: %v", name, target, err)
			}
		}
		if netip.MustParseAddr(address).IsPrivate() {
			continue // a node may have one (SPEC-0011 D45)
		}
		for _, url := range []string{"https://name.example", "https://[" + netip.MustParseAddr(address).String() + "]"} {
			if peer, err := newPinnedPeer(t.Context(), url, make32(), resolver, dialer); !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("pinned peer, %s, %s: %v (%v)", name, url, peer, err)
			}
		}
	}
	if dials := dialer.dials(); len(dials) != 0 {
		t.Errorf("dialed %v", dials)
	}
}

func make32() []byte {
	pin := make([]byte, 32)
	pin[0] = 1
	return pin
}

// The addresses of a private install are no public ones and are reached all
// the same: a node by its pin, a listed target by the exception for it, and
// the panel by its own client.
//
// Task: TASK-0698 AC-05
func TestPrivateIPv6StaysReachable(t *testing.T) {
	const private, loopback = "fd12::5", "::1"
	e := newPeerEnv(t, nil)
	e.dialer.route("["+private+"]:8443", e.server.Listener.Addr().String())
	if body, err := peerSend(e.peer(t, "https://["+private+"]:8443", e.key.pin), http.MethodGet, "https://["+private+"]:8443/", ""); err != nil || body == "" {
		t.Errorf("a node: %q, %v", body, err)
	}
	d := policyDialer(t, DialPolicy{AllowPrivate: []netip.Addr{netip.MustParseAddr(private)}, AllowLoopback: []netip.Addr{netip.MustParseAddr(loopback)}, Ports: []uint16{8443}})
	d.dialer = e.dialer
	e.dialer.route("["+loopback+"]:8443", e.server.Listener.Addr().String())
	for _, address := range []string{private, loopback} {
		conn, err := d.DialContext(context.Background(), "tcp", "["+address+"]:8443")
		if err != nil {
			t.Errorf("an exception for %s: %v", address, err)
			continue
		}
		_ = conn.Close()
	}
	if _, err := New(Config{Authority: "https://[" + private + "]:8443"}); err != nil {
		t.Errorf("the panel: %v", err)
	}
	if err := (policy{public: true}).check(netip.MustParseAddr("::ffff:8.8.8.8")); err != nil {
		t.Errorf("an IPv4-mapped address is the IPv4 address: %v", err)
	}
}

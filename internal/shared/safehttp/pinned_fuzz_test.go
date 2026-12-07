package safehttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// oracleDNSName is the oracle's own host grammar: lowercase ASCII labels of
// 1..63 letters, digits and inner hyphens.
var oracleDNSName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// oraclePeerURL predicts the URL part of parsePinnedPeer without calling it.
func oraclePeerURL(raw string) (host, port string, ok bool) {
	if len(raw) > 2048 {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Path != "" && u.Path != "/" {
		return "", "", false
	}
	host, port = strings.ToLower(u.Hostname()), u.Port()
	if port == "" {
		port = "443"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", "", false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return host, port, ip.Zone() == "" && !ip.Is4In6() && ip.String() == host
	}
	return host, port, len(host) <= 253 && oracleDNSName.MatchString(host) && !oracleNumericTail.MatchString(host)
}

// oracleNumericTail matches names a libc inet_aton could read as a number:
// the last label is all digits or starts with 0x (F5).
var oracleNumericTail = regexp.MustCompile(`(^|\.)([0-9]+|0x[a-z0-9-]*)$`)

// The oracle's own D45 tables; it must not use sharedAddressSpace,
// peerBlocked or alwaysBlocked.
var (
	oracleShared      = netip.MustParsePrefix("100.64.0.0/10")
	oracleNodeLocalTS = []netip.Addr{netip.MustParseAddr("100.100.100.100"), netip.MustParseAddr("fd7a:115c:a1e0::53")}
)

// oraclePeerAllowed is the PinnedPeer address rule: never a hard block or
// Tailscale's node-local resolver; then private, shared address space or
// public unicast. Every answer becomes an exact exception, so a fixed answer
// that passes the class check is dialable.
func oraclePeerAllowed(a netip.Addr) bool {
	if oracleHardBlocked(a) || slices.Contains(oracleNodeLocalTS, a) {
		return false
	}
	if oracleShared.Contains(a) || a.IsPrivate() {
		return !a.IsLoopback()
	}
	return oracleTupleAllowed(DialPolicy{}, netip.AddrPortFrom(a, 1))
}

func oraclePin(pin []byte) bool {
	return len(pin) == 32 && slices.ContainsFunc(pin, func(b byte) bool { return b != 0 })
}

// oraclePeerAddrs predicts the fixed address set and whether the dial policy
// accepts it: every answer private or shared (exact exceptions, D45) or
// public unicast.
func oraclePeerAddrs(host string, answers []netip.Addr, port uint16) ([]netip.Addr, bool) {
	if ip, err := netip.ParseAddr(host); err == nil {
		answers = []netip.Addr{ip}
	} else if len(answers) == 0 || len(answers) > 64 {
		return nil, false
	}
	var fixed []netip.Addr
	for _, a := range answers {
		if a.Zone() != "" {
			return nil, false
		}
		if a = a.Unmap(); !slices.Contains(fixed, a) {
			fixed = append(fixed, a)
		}
	}
	for _, a := range fixed {
		if !oraclePeerAllowed(a) {
			return nil, false
		}
	}
	return fixed, port != 0
}

// FuzzPinnedPeer checks the URL/pin parser and the address binding of
// PinnedPeer against an independent oracle (SPEC-0011 D43). An accepted peer
// dials only its fixed addresses and refuses every other authority before
// dialing. No real network is used.
func FuzzPinnedPeer(f *testing.F) {
	pin := strings.Repeat("\x01", 32)
	for _, raw := range []string{
		"https://node2.example:8443", "https://NODE2.example", "https://10.0.0.5:8443/", "https://[fd12::1]:443",
		"https://8.8.8.8", "http://10.0.0.5:8443", "https://127.0.0.1", "https://[::1]:8443", "https://169.254.169.254",
		"https://[::ffff:10.0.0.5]", "https://[fe80::1%25lo0]", "https://user@10.0.0.5", "https://10.0.0.5/path",
		"https://10.0.0.5?q", "https://10.0.0.5#f", "https://10.0.0.5:08443", "https://10.0.0.5:0", "https://node_2.example",
		"https://node..example", "https://node.example.", "https://xn--bcher-kva.example", "https://bücher.example",
		"https://%6eode.example", "https://100.64.0.1", "https://0.0.0.0", "https:node", "//node.example",
	} {
		f.Add(raw, []byte(pin), "10.0.0.5", "https://node2.example:8443/x")
	}
	f.Add("https://node2.example", []byte(pin), "10.0.0.5,::ffff:192.168.0.7,8.8.8.8", "https://NODE2.example/stream")
	f.Add("https://node2.example", []byte(pin), "10.0.0.5,127.0.0.1", "https://NODE2.example/stream")
	f.Add("https://node2.example", []byte(pin), "::ffff:169.254.169.254", "https://NODE2.example/stream")
	f.Add("https://node2.example", []byte(pin), "fe80::1%lo0", "https://NODE2.example/stream")
	f.Add("https://node2.example", []byte(pin), "", "https://NODE2.example/stream")
	f.Add("https://node2.example", []byte(pin[:31]), "10.0.0.5", "https://NODE2.example/stream")
	f.Add("https://node2.example", make([]byte, 32), "10.0.0.5", "https://NODE2.example/stream")
	f.Add("https://100.64.0.1", []byte(pin), "", "https://100.64.0.1:443/")
	f.Add("https://node2.example", []byte(pin), "100.64.0.1,100.127.255.254,10.0.0.5", "https://node2.example:443/")
	f.Add("https://node2.example", []byte(pin), "100.64.0.1,100.100.100.100", "https://node2.example/")
	f.Add("https://node2.example", []byte(pin), "100.100.100.200", "https://node2.example/")
	f.Add("https://node2.example", []byte(pin), "fd7a:115c:a1e0::53", "https://node2.example/")
	f.Add("https://010.0.0.5", []byte(pin), "10.0.0.5", "https://010.0.0.5/")
	f.Add("https://0x7f.1", []byte(pin), "10.0.0.5", "https://0x7f.1/")
	f.Add("https://2130706433", []byte(pin), "10.0.0.5", "https://2130706433/")
	f.Add("https://[fd12:0::1]", []byte(pin), "", "https://[fd12::1]/")
	f.Add("https://node2.example:8443", []byte(pin), "10.0.0.5", "https://node2.example:08443/")
	f.Add("https://node2.example:8443", []byte(pin), "10.0.0.5", "https://u@node2.example:8443/")
	f.Add("https://node2.example:8443", []byte(pin), "10.0.0.5", "https://node2.example.:8443/")
	f.Fuzz(func(t *testing.T, raw string, pin []byte, answerList, reqURL string) {
		var answers []netip.Addr
		for _, s := range strings.Split(answerList, ",") {
			if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
				answers = append(answers, a)
			}
		}
		lookupCalls := 0
		resolver := policyResolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
			lookupCalls++
			return slices.Clone(answers), nil
		})
		dialer := newDialer() // no routes: every dial fails after being recorded
		peer, err := newPinnedPeer(context.Background(), raw, pin, resolver, dialer)

		host, port, urlOK := oraclePeerURL(raw)
		if !urlOK || !oraclePin(pin) {
			if err == nil {
				t.Fatalf("accepted %q pin %x", raw, pin)
			}
			if lookupCalls != 0 {
				t.Fatalf("invalid input %q was resolved", raw)
			}
			return
		}
		pn, _ := strconv.ParseUint(port, 10, 16)
		fixed, addrOK := oraclePeerAddrs(host, answers, uint16(pn))
		if addrOK != (err == nil) {
			t.Fatalf("%q answers %v: oracle %v, got %v", raw, answers, addrOK, err)
		}
		if err != nil {
			return
		}
		defer peer.CloseIdleConnections()
		if lookupCalls > 1 {
			t.Fatal("more than one lookup at construction")
		}
		base := "https://" + net.JoinHostPort(host, port)
		if peer.BaseURL() != base {
			t.Fatalf("BaseURL %q, want %q", peer.BaseURL(), base)
		}

		// The configured authority dials only the fixed addresses.
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/api/transfers/trf_x/stream", strings.NewReader("tar"))
		if err != nil {
			t.Fatal(err)
		}
		if err := peerDo(peer, req); err == nil {
			t.Fatal("request without a route succeeded")
		}
		if lookupCalls > 1 {
			t.Fatal("a dial resolved the host again")
		}
		dials := dialer.dials()
		for _, d := range dials {
			ap, err := netip.ParseAddrPort(d)
			if err != nil || ap.Port() != uint16(pn) || !slices.Contains(fixed, ap.Addr()) {
				t.Fatalf("dialed %s outside %v:%d", d, fixed, pn)
			}
		}

		// Any other authority fails before dialing.
		other := []string{"http://" + net.JoinHostPort(host, port) + "/", "https://" + net.JoinHostPort(host, strconv.Itoa(int(pn%65535)+1)) + "/", "https://other.invalid:" + port + "/"}
		for _, o := range other {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, o, nil)
			if err != nil || o == base+"/" {
				continue
			}
			if err := peerDo(peer, req); !errors.Is(err, ErrWrongAuthority) {
				t.Fatalf("%s: %v", o, err)
			}
		}
		if len(dialer.dials()) != len(dials) {
			t.Fatal("a refused authority dialed")
		}

		// A fuzzed request URL: anything but exactly the base authority
		// (scheme, lowercase host, port with the https default) without
		// user info fails with ErrWrongAuthority before dialing.
		u, err := url.Parse(reqURL)
		if err != nil || u.Host == "" {
			return
		}
		req, err = http.NewRequestWithContext(context.Background(), http.MethodGet, reqURL, nil)
		if err != nil {
			return
		}
		reqPort := u.Port()
		if reqPort == "" && u.Scheme == "https" {
			reqPort = "443"
		}
		same := u.Scheme == "https" && u.User == nil && strings.ToLower(u.Hostname()) == host && reqPort == port
		before := len(dialer.dials())
		err = peerDo(peer, req)
		if same {
			if errors.Is(err, ErrWrongAuthority) && !strings.Contains(err.Error(), "dial to another address") {
				t.Fatalf("%s refused for the base authority: %v", reqURL, err)
			}
			for _, d := range dialer.dials()[before:] {
				ap, perr := netip.ParseAddrPort(d)
				if perr != nil || ap.Port() != uint16(pn) || !slices.Contains(fixed, ap.Addr()) {
					t.Fatalf("%s dialed %s outside %v:%d", reqURL, d, fixed, pn)
				}
			}
			return
		}
		if !errors.Is(err, ErrWrongAuthority) {
			t.Fatalf("%s for base %s: %v", reqURL, base, err)
		}
		if len(dialer.dials()) != before {
			t.Fatalf("%s dialed although refused", reqURL)
		}
	})
}

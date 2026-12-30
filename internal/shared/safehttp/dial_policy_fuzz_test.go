package safehttp

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This oracle deliberately owns its reference ranges. It must not call policy,
// PolicyDialer.check, inAny, compileDeny or use their production range tables:
// a missing metadata endpoint in those tables must fail this test.
var oracleReserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"), netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

func oracleHardBlocked(a netip.Addr) bool {
	if !a.IsValid() || a.Is4In6() || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return true
	}
	for _, raw := range []string{"fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:a9fe:a9fe::1", "fd00:42::42", "168.63.129.16", "100.100.100.200", "255.255.255.255"} {
		if a == netip.MustParseAddr(raw) {
			return true
		}
	}
	for _, raw := range []string{"0.0.0.0/8", "::/96", "fec0::/10"} {
		if netip.MustParsePrefix(raw).Contains(a) && !a.IsLoopback() {
			return true
		}
	}
	return false
}

func oracleValidPolicy(p DialPolicy) bool {
	if len(p.Ports) == 0 && (len(p.AllowPrivate) != 0 || len(p.AllowLoopback) != 0) || slices.Contains(p.Ports, 0) {
		return false
	}
	for _, a := range p.AllowPrivate {
		if oracleHardBlocked(a) || !a.IsPrivate() {
			return false
		}
	}
	for _, a := range p.AllowLoopback {
		if oracleHardBlocked(a) || !a.IsLoopback() {
			return false
		}
	}
	wildcard := false
	for _, ap := range p.Deny {
		if !ap.IsValid() || ap.Port() == 0 || ap.Addr().Zone() != "" {
			return false
		}
		wildcard = wildcard || ap.Addr().Unmap().IsUnspecified()
	}
	return len(p.ProtectedAddresses) == 0 || wildcard
}

func oracleTupleAllowed(p DialPolicy, ap netip.AddrPort) bool {
	a := ap.Addr()
	if oracleHardBlocked(a) || ap.Port() == 0 || len(p.Ports) != 0 && !slices.Contains(p.Ports, ap.Port()) {
		return false
	}
	for _, denied := range p.Deny {
		ip := denied.Addr().Unmap()
		if ap.Port() != denied.Port() {
			continue
		}
		if ip == a {
			return false
		}
		if ip.IsUnspecified() && (a.IsLoopback() || a.String() == "10.0.0.1" || slices.Contains(p.ProtectedAddresses, a)) {
			return false // whole loopback range + independent interfaces + public URL addresses
		}
	}
	if a.IsPrivate() && slices.Contains(p.AllowPrivate, a) || a.IsLoopback() && slices.Contains(p.AllowLoopback, a) {
		return true
	}
	if !a.IsGlobalUnicast() || a.Is6() && a.As16()[0]>>5 != 1 { // 2000::/3
		return false
	}
	for _, prefix := range oracleReserved {
		if prefix.Contains(a) {
			return false
		}
	}
	return true
}

func FuzzDialPolicy(f *testing.F) {
	// listed address, probe address, allowed port, dialed port, mode flags,
	// DNS answers, peer override, deny tuple. Each dimension mutates separately.
	for _, ip := range []string{"8.8.8.8", "10.0.0.1", "127.0.0.1", "::1", "fd12::1", "169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:a9fe:a9fe::1", "fd00:42::42", "168.63.129.16", "100.100.100.200", "::ffff:127.0.0.1", "fe80::1%lo0", "0.0.0.0", "::ffff:0:10.0.0.1", "2606:4700::1111", "4000::1", "10.0.0.1/8", "invalid"} {
		for _, flags := range []uint8{0, 1, 2, 5, 6} {
			f.Add(ip, ip, uint16(3306), uint16(3306), flags, "", "", "")
		}
	}
	f.Add("10.0.0.1", "10.0.0.2", uint16(3306), uint16(3306), uint8(1), "", "", "")
	f.Add("127.0.0.1", "127.0.0.1", uint16(3306), uint16(15432), uint8(2), "", "", "")
	f.Add("127.0.0.1", "", uint16(3306), uint16(3306), uint8(34), "::ffff:127.0.0.1", "", "")
	f.Add("10.0.0.1", "", uint16(3306), uint16(3306), uint8(33), "::ffff:10.0.0.1", "", "")
	f.Add("", "", uint16(3306), uint16(3306), uint8(32), "8.8.8.8,::ffff:169.254.169.254", "", "")
	f.Add("", "8.8.8.8", uint16(15432), uint16(15432), uint8(8), "", "", "8.8.8.8:15432")
	f.Add("", "", uint16(15432), uint16(15432), uint8(40), "8.8.4.4,8.8.8.8", "", "8.8.8.8:15432")
	f.Add("", "8.8.4.4", uint16(15432), uint16(15432), uint8(8), "", "8.8.8.8:15432", "8.8.8.8:15432")
	f.Add("127.0.0.1", "127.0.0.1", uint16(15432), uint16(15432), uint8(18), "", "", "")
	f.Add("127.0.0.2", "127.0.0.2", uint16(15432), uint16(15432), uint8(18), "", "", "")
	f.Add("127.255.255.254", "127.255.255.254", uint16(15432), uint16(15432), uint8(18), "", "", "")
	f.Add("", "8.8.8.8", uint16(443), uint16(443), uint8(64), "", "", "")
	f.Add("", "8.8.8.8", uint16(15432), uint16(15432), uint8(16), "", "", "")
	f.Add("", "", uint16(443), uint16(443), uint8(96), "8.8.8.8", "", "")
	f.Add("", "8.8.8.8", uint16(443), uint16(443), uint8(0), "", "8.8.4.4:443", "")
	f.Add("", "[8.8.8.8]", uint16(443), uint16(443), uint8(0), "", "", "")
	f.Fuzz(func(t *testing.T, listedRaw, probe string, allowedPort, dialPort uint16, flags uint8, answers, peer, denied string) {
		// Bounded inputs keep coverage-guided minimization (default
		// -fuzzminimizetime=60s per input) from occupying every worker: the
		// longest meaningful input is an answer list of a few dozen addresses.
		if len(answers)+len(listedRaw)+len(probe)+len(peer)+len(denied) > 512 {
			return
		}
		listed, _ := netip.ParseAddr(listedRaw)
		p := DialPolicy{Ports: []uint16{allowedPort}}
		if flags&1 != 0 {
			p.AllowPrivate = []netip.Addr{listed}
		}
		if flags&2 != 0 {
			p.AllowLoopback = []netip.Addr{listed}
		}
		if flags&4 != 0 {
			p.Ports = nil
		}
		if flags&8 != 0 {
			ap, _ := netip.ParseAddrPort(denied)
			p.Deny = append(p.Deny, ap)
		}
		if flags&16 != 0 {
			p.Deny = append(p.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), dialPort))
		}
		// Outside DNS mode the oversize-answer bit instead probes an unused
		// ProtectedAddresses configuration, which must fail construction.
		if flags&16 != 0 || flags&96 == 64 {
			p.ProtectedAddresses = []netip.Addr{netip.MustParseAddr("8.8.8.8")}
		}
		interfaces := func() ([]net.Addr, error) {
			return []net.Addr{remoteAddr("127.0.0.1/8"), remoteAddr("::1/128"), remoteAddr("10.0.0.1/24")}, nil
		}
		d, err := newPolicyDialer(p, interfaces)
		valid := oracleValidPolicy(p)
		// NewPolicyClient (TASK-0175) accepts exactly the policies NewDialer
		// accepts and only options within the safehttp limits.
		opts := PolicyClientOptions{
			MaxRedirects:     int(dialPort%14) - 2,
			Timeout:          time.Duration(int(dialPort)-1<<15) * 10 * time.Millisecond,
			MaxResponseBytes: (int64(allowedPort) - 1<<15) << 6,
		}
		optsValid := opts.MaxRedirects >= 0 && opts.MaxRedirects <= 10 &&
			opts.Timeout >= 0 && opts.Timeout <= time.Minute &&
			opts.MaxResponseBytes >= 0 && opts.MaxResponseBytes <= 1<<20
		pc, perr := NewPolicyClient(p, opts)
		if pc != nil {
			pc.CloseIdleConnections()
		}
		switch {
		case !valid && (pc != nil || !errors.Is(perr, ErrInvalidDialPolicy)),
			valid && !optsValid && (pc != nil || !errors.Is(perr, ErrInvalidPolicyClientOptions)),
			valid && optsValid && (pc == nil || perr != nil):
			t.Fatal("policy client constructor disagrees with independent oracle", p, opts, perr)
		}
		if err != nil {
			if valid || !errors.Is(err, ErrInvalidDialPolicy) {
				t.Fatal("constructor disagrees with independent oracle", p, err)
			}
			return
		}
		if !valid {
			t.Fatal("invalid policy accepted", p)
		}
		raw := &policyRawDialer{remote: peer}
		r := newResolver()
		d.resolver, d.dialer = r, raw
		var candidates []netip.Addr
		host := probe
		if flags&32 != 0 {
			host = "fuzz.example"
			candidates = nil
			for _, value := range strings.SplitN(answers, ",", 66) {
				a, _ := netip.ParseAddr(value)
				candidates = append(candidates, a)
			}
			if flags&64 != 0 {
				candidates = make([]netip.Addr, 65)
				for i := range candidates {
					candidates[i] = netip.MustParseAddr("8.8.8.8")
				}
			}
			r.answers[host] = [][]netip.Addr{slices.Clone(candidates)}
		}
		address := net.JoinHostPort(host, strconv.Itoa(int(dialPort)))
		if flags&32 == 0 {
			// Bracketed IPv4 host syntax is legal in a TCP authority. Model
			// the actual input grammar before classifying the literal address.
			parsedHost, _, _ := net.SplitHostPort(address)
			a, _ := netip.ParseAddr(parsedHost)
			candidates = []netip.Addr{a}
		}
		network := "tcp"
		if flags&128 != 0 {
			network = "tcp4"
		}
		preflight := len(candidates) > 0 && len(candidates) <= 64
		var want netip.AddrPort
		for _, candidate := range candidates {
			if flags&32 != 0 && candidate.Zone() == "" {
				candidate = candidate.Unmap()
			}
			ap := netip.AddrPortFrom(candidate, dialPort)
			if !oracleTupleAllowed(p, ap) {
				preflight = false
			}
			if !want.IsValid() && (network == "tcp" || candidate.Is4()) {
				want = ap
			}
		}
		preflight = preflight && want.IsValid()
		remote := want
		if peer != "" {
			remote, _ = netip.ParseAddrPort(peer)
		}
		expected := preflight && remote == want && oracleTupleAllowed(p, remote)
		conn, err := d.DialContext(t.Context(), network, address)
		if err == nil {
			_ = conn.Close()
		}
		if (err == nil) != expected || !preflight && len(raw.calls) != 0 {
			t.Fatalf("dial disagrees with independent oracle: policy=%+v probe=%q candidates=%v peer=%q calls=%v expected=%v err=%v", p, probe, candidates, peer, raw.calls, expected, err)
		}
		if len(raw.calls) != 0 && (len(raw.calls) != 1 || raw.calls[0] != want.String()) {
			t.Fatal("dial did not use checked literal", raw.calls, want)
		}
		if err != nil && len(raw.conns) != 0 && !raw.conns[0].closed {
			t.Fatal("refused peer connection was not closed")
		}
		if network == "tcp" {
			fuzzPolicyClientDials(t, p, interfaces, r, address, flags&32 != 0 && !preflight)
		}
	})
}

// fuzzPolicyClientDials sends one request through the policy client and
// checks that it only ever dials tuples the independent oracle allows; the
// raw dialer refuses every connection, so each answer may be tried.
func fuzzPolicyClientDials(t *testing.T, p DialPolicy, interfaces func() ([]net.Addr, error), r Resolver, address string, refuse bool) {
	t.Helper()
	d, err := newPolicyDialer(p, interfaces)
	if err != nil {
		t.Fatal(err)
	}
	raw := &policyRawDialer{err: errors.New("refused")}
	d.resolver, d.dialer = r, raw
	c, err := newHTTPSPolicyClient(d, PolicyClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+address+"/", nil)
	if err != nil {
		return // not a URL authority; nothing to send
	}
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("request succeeded through a refusing dialer")
	}
	if refuse && len(raw.calls) != 0 {
		t.Fatal("policy client dialed a refused DNS answer set", raw.calls)
	}
	for _, call := range raw.calls {
		ap, perr := netip.ParseAddrPort(call)
		if perr != nil || !oracleTupleAllowed(p, ap) {
			t.Fatalf("policy client dialed %q outside the oracle: policy=%+v", call, p)
		}
	}
}

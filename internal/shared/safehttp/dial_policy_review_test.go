package safehttp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestAttackDialPolicyMetadataAcrossClients(t *testing.T) {
	for _, raw := range []string{"fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "168.63.129.16", "100.100.100.200"} {
		a := netip.MustParseAddr(raw)
		if _, err := NewDialer(DialPolicy{AllowPrivate: []netip.Addr{a}, Ports: []uint16{80}}); !errors.Is(err, ErrInvalidDialPolicy) {
			t.Fatal("metadata exception accepted", raw, err)
		}
		for _, p := range []policy{{}, {public: true}, {loopback: true}} {
			if !errors.Is(p.check(a), ErrBlockedAddress) {
				t.Fatal("shared metadata list did not protect legacy policy", raw, p)
			}
		}
	}
}

func TestAttackDialPolicyWildcardLoopbackRange(t *testing.T) {
	for _, wildcard := range []string{"0.0.0.0:15432", "[::]:15432"} {
		for _, ip := range []string{"127.0.0.2", "127.255.255.254", "::1"} {
			d := policyDialer(t, DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort(wildcard)}, AllowLoopback: []netip.Addr{netip.MustParseAddr(ip)}, Ports: []uint16{15432, 3306}})
			raw := &policyRawDialer{}
			d.dialer = raw
			if _, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(ip, "15432")); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 0 {
				t.Fatal("wildcard did not protect whole loopback range", wildcard, ip, err, raw.calls)
			}
			conn, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(ip, "3306"))
			if err != nil {
				t.Fatal("wildcard widened to another port", err)
			}
			_ = conn.Close()
		}
	}
}

func TestDialPolicyProtectedAddressesRequireWildcard(t *testing.T) {
	for _, deny := range [][]netip.AddrPort{nil, {netip.MustParseAddrPort("8.8.4.4:15432")}} {
		_, err := NewDialer(DialPolicy{ProtectedAddresses: []netip.Addr{netip.MustParseAddr("8.8.8.8")}, Deny: deny})
		if !errors.Is(err, ErrInvalidDialPolicy) || !strings.Contains(err.Error(), "ProtectedAddresses requires a wildcard deny port") {
			t.Fatal("unused ProtectedAddresses did not produce specific error", err)
		}
	}
}

func TestAttackDialPolicyRefreshesInterfaces(t *testing.T) {
	for _, ip := range []string{"10.0.0.2", "2606:4700:4700::1111"} {
		var local []net.Addr
		calls := 0
		p := DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}, AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.2")}, Ports: []uint16{15432}}
		d, err := newPolicyDialer(p, func() ([]net.Addr, error) { calls++; return local, nil })
		if err != nil {
			t.Fatal(err)
		}
		raw := &policyRawDialer{}
		d.dialer = raw
		conn, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(ip, "15432"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		before := calls
		local = []net.Addr{remoteAddr(ip + "/" + strconv.Itoa(netip.MustParseAddr(ip).BitLen()))}
		if _, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(ip, "15432")); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 1 || calls <= before {
			t.Fatal("address added after construction remained reachable", ip, calls, raw.calls, err)
		}
	}
}

func TestAttackDialPolicyInterfaceFailureAndCancellation(t *testing.T) {
	p := DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}
	d, err := newPolicyDialer(p, func() ([]net.Addr, error) { return nil, errors.New("interface source failed") })
	if err != nil {
		t.Fatal(err)
	}
	raw := &policyRawDialer{}
	d.dialer = raw
	if _, err := d.DialContext(t.Context(), "tcp", "8.8.8.8:15432"); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 0 {
		t.Fatal("failed enumeration did not fail closed", err, raw.calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	finished := make(chan struct{})
	d, err = newPolicyDialer(p, func() ([]net.Addr, error) {
		defer close(finished)
		cancel()
		<-release // model an OS call that cannot itself be canceled
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(release); <-finished })
	d.dialer = raw
	if _, err := d.DialContext(ctx, "tcp", "8.8.8.8:15432"); !errors.Is(err, context.Canceled) || len(raw.calls) != 0 {
		t.Fatal("enumeration ignored dial context", err, raw.calls)
	}
}

func TestAttackDialPolicyExceptionsRequirePorts(t *testing.T) {
	for _, p := range []DialPolicy{
		{AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}},
		{AllowLoopback: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
	} {
		if _, err := NewDialer(p); !errors.Is(err, ErrInvalidDialPolicy) {
			t.Fatal("unscoped exception accepted", err)
		}
		p.Ports = []uint16{3306}
		if _, err := NewDialer(p); err != nil {
			t.Fatal("port-scoped exception refused", err)
		}
	}
	if _, err := NewDialer(DialPolicy{}); err != nil {
		t.Fatal("public-only default refused", err)
	}
}

func TestDialPolicyMappedResolverAnswers(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{"::ffff:127.0.0.1", "127.0.0.1:3306"},
		{"::ffff:10.0.0.1", "10.0.0.1:3306"},
		{"::ffff:8.8.8.8", "8.8.8.8:3306"},
	} {
		d := policyDialer(t, DialPolicy{AllowLoopback: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, AllowPrivate: []netip.Addr{netip.MustParseAddr("10.0.0.1")}, Ports: []uint16{3306}})
		r, raw := newResolver(), &policyRawDialer{}
		r.set("db.example", tc.answer)
		d.resolver, d.dialer = r, raw
		conn, err := d.DialContext(context.Background(), "tcp4", "db.example:3306")
		if err != nil || !slices.Equal(raw.calls, []string{tc.want}) {
			t.Fatal(tc.answer, raw.calls, err)
		}
		_ = conn.Close()
		if !r.answers["db.example"][0][0].Is4In6() {
			t.Fatal("resolver-owned answer was mutated")
		}
		if _, err := d.DialContext(context.Background(), "tcp", "["+tc.answer+"]:3306"); !errors.Is(err, ErrBlockedAddress) {
			t.Fatal("mapped literal accepted", tc.answer, err)
		}
	}
	for _, answer := range []string{"::ffff:169.254.169.254", "8.8.8.8,::ffff:169.254.169.254", "::ffff:10.0.0.2", "::ffff:127.0.0.2"} {
		d := policyDialer(t, DialPolicy{})
		r, raw := newResolver(), &policyRawDialer{}
		r.set("db.example", answer)
		d.resolver, d.dialer = r, raw
		if _, err := d.DialContext(context.Background(), "tcp", "db.example:3306"); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 0 {
			t.Fatal("mapped forbidden DNS answer accepted", answer, raw.calls, err)
		}
	}
}

func TestDialPolicyPureGoLocalhost(t *testing.T) {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	ap := netip.MustParseAddrPort(ln.Addr().String())
	d := policyDialer(t, DialPolicy{AllowLoopback: []netip.Addr{ap.Addr(), netip.MustParseAddr("::1")}, Ports: []uint16{ap.Port()}})
	d.resolver = &net.Resolver{PreferGo: true}
	conn, err := d.DialContext(t.Context(), "tcp4", net.JoinHostPort("localhost", strconv.Itoa(int(ap.Port()))))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

func TestAttackDialPolicyDenyTuples(t *testing.T) {
	denied := netip.MustParseAddrPort("8.8.8.8:15432")
	d := policyDialer(t, DialPolicy{Deny: []netip.AddrPort{denied}})
	r, raw := newResolver(), &policyRawDialer{}
	d.resolver, d.dialer = r, raw
	if _, err := d.DialContext(t.Context(), "tcp", denied.String()); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 0 {
		t.Fatal("panel public PostgreSQL port was reachable", raw.calls, err)
	}
	r.set("db.example", "8.8.4.4", "::ffff:8.8.8.8")
	conn, err := d.DialContext(t.Context(), "tcp", "db.example:15432")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if _, err := d.DialContext(t.Context(), "tcp", "db.example:15432"); !errors.Is(err, ErrBlockedAddress) || len(raw.calls) != 1 {
		t.Fatal("rebind to denied tuple succeeded", raw.calls, err)
	}
	raw.remote = denied.String()
	if _, err := d.DialContext(t.Context(), "tcp", "8.8.4.4:15432"); !errors.Is(err, ErrBlockedAddress) || !raw.conns[1].closed {
		t.Fatal("denied connected peer accepted", err)
	}
	if err := d.checkConnected(&policyConn{remote: remoteAddr(denied.String())}, denied); !errors.Is(err, ErrBlockedAddress) {
		t.Fatal("connected tuple was not checked against Deny", err)
	}
	raw.remote = ""
	conn, err = d.DialContext(t.Context(), "tcp", "8.8.8.8:3306")
	if err != nil {
		t.Fatal("deny widened to another port", err)
	}
	_ = conn.Close()
}

func TestAttackDialPolicyWildcardDeny(t *testing.T) {
	for _, wildcard := range []string{"0.0.0.0:15432", "[::]:15432"} {
		p := DialPolicy{
			Deny:               []netip.AddrPort{netip.MustParseAddrPort(wildcard)},
			ProtectedAddresses: []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("2606:4700:4700::1111")},
			AllowPrivate:       []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")},
			AllowLoopback:      []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")},
			Ports:              []uint16{15432, 3306},
		}
		interfaces := func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.ParseIP("10.0.0.1"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}, &net.IPNet{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)}}, nil
		}
		d, err := newPolicyDialer(p, interfaces)
		if err != nil {
			t.Fatal(err)
		}
		// The address snapshot and tuple list are independent of caller mutation.
		p.ProtectedAddresses[0] = netip.MustParseAddr("8.8.4.4")
		p.Deny[0] = netip.MustParseAddrPort("0.0.0.0:3306")
		d, err = d.withInterfaces(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range []string{"10.0.0.1:15432", "127.0.0.1:15432", "[::1]:15432", "8.8.8.8:15432", "[2606:4700:4700::1111]:15432"} {
			if err := d.checkTuple(netip.MustParseAddrPort(addr)); !errors.Is(err, ErrBlockedAddress) {
				t.Fatal(wildcard, addr, err)
			}
		}
		for _, addr := range []string{"10.0.0.2:15432", "8.8.4.4:15432", "10.0.0.1:3306", "8.8.8.8:3306"} {
			if err := d.checkTuple(netip.MustParseAddrPort(addr)); err != nil {
				t.Fatal("wildcard deny widened beyond captured addresses/port", wildcard, addr, err)
			}
		}
	}
	// The public constructor's dial-time view enumerates real interfaces.
	d := policyDialer(t, DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort("[::]:15432")}, AllowLoopback: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, Ports: []uint16{15432}})
	d, err := d.withInterfaces(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !d.deny[netip.MustParseAddrPort("127.0.0.1:15432")] {
		t.Fatal("real interface snapshot omitted loopback")
	}
}

func TestDialPolicyInvalidDeny(t *testing.T) {
	for _, p := range []DialPolicy{
		{Deny: []netip.AddrPort{{}}},
		{Deny: []netip.AddrPort{netip.MustParseAddrPort("8.8.8.8:0")}},
		{Deny: []netip.AddrPort{netip.MustParseAddrPort("[fe80::1%lo0]:443")}},
		{ProtectedAddresses: []netip.Addr{{}}},
		{ProtectedAddresses: []netip.Addr{netip.MustParseAddr("::")}},
	} {
		if _, err := NewDialer(p); !errors.Is(err, ErrInvalidDialPolicy) {
			t.Fatal("invalid deny configuration accepted", p, err)
		}
	}
}

func TestAttackDialPolicyRefreshesConnectedInterface(t *testing.T) {
	for _, sourceError := range []bool{false, true} {
		connected := false
		d, err := newPolicyDialer(DialPolicy{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, func() ([]net.Addr, error) {
			if connected {
				if sourceError {
					return nil, errors.New("interface enumeration failed after connect")
				}
				return []net.Addr{remoteAddr("8.8.8.8/32")}, nil
			}
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		raw := &policyRawDialer{onDial: func(context.Context) { connected = true }}
		d.dialer = raw
		if _, err := d.DialContext(t.Context(), "tcp", "8.8.8.8:15432"); !errors.Is(err, ErrBlockedAddress) || len(raw.conns) != 1 || !raw.conns[0].closed {
			t.Fatal("post-connect interface change/failure did not close connection", sourceError, err)
		}
	}
}

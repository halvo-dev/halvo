package databases

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

type settingsDB struct {
	db.DBTX
	port, listens string
	err           error
}

func (s settingsDB) QueryRow(_ context.Context, q string, _ ...any) pgx.Row {
	if q != `SELECT current_setting('port'), current_setting('listen_addresses')` {
		panic("unexpected query")
	}
	return settingsRow{s}
}

type settingsRow struct{ s settingsDB }

func (r settingsRow) Scan(v ...any) error {
	if r.s.err != nil {
		return r.s.err
	}
	p, ok := v[0].(*string)
	if !ok {
		return errors.New("bad scan")
	}
	l, ok := v[1].(*string)
	if !ok {
		return errors.New("bad scan")
	}
	*p, *l = r.s.port, r.s.listens
	return nil
}

func TestProtectionFromSettingsNonDefaultPostgresPort(t *testing.T) {
	u, _ := url.Parse("https://panel.test:8443")
	r := resolverFunc(func(_ context.Context, _, host string) ([]netip.Addr, error) {
		switch host {
		case "panel.test":
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("2606:4700:4700::1111")}, nil
		case "pg.test":
			return []netip.Addr{netip.MustParseAddr("10.9.0.4")}, nil
		default:
			return nil, errors.New("unknown")
		}
	})
	p, err := DiscoverProtection(t.Context(), settingsDB{port: "15432", listens: "*"}, ProtectedConfig{Listeners: []string{":8443", "[::1]:9443"}, PublicURL: u, DSNEndpoints: []Endpoint{{Host: "pg.test", Port: 6432}}, Resolver: r})
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []uint16{15432, 8443, 9443, 6432} {
		if !slices.Contains(p.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port)) {
			t.Fatalf("missing wildcard deny %d", port)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2606:4700:4700::1111", "10.9.0.4"} {
		if !slices.Contains(p.Addresses, netip.MustParseAddr(ip)) {
			t.Fatalf("missing protected %s", ip)
		}
	}
	d, err := hostDialer(t.Context(), HostInput{Host: "127.0.0.1", Port: 15432, AllowPrivate: true}, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DialContext(t.Context(), "tcp", "127.0.0.1:15432")
	if !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Fatalf("PostgreSQL was not blocked: %v", err)
	}
	c := Client{Protection: func(context.Context) (Protection, error) { return p, nil }}
	_, err = c.Test(t.Context(), HostInput{Host: "127.0.0.1", Port: 15432, AllowPrivate: true, TLSMode: "required"}, Credential{User: "root", Password: secret.New("private-password")})
	assertCode(t, err, apierrors.DatabaseHostUnreachable)
}

func TestProtectedTupleWireRepresentation(t *testing.T) {
	p := Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("[::]:15432"), netip.MustParseAddrPort("10.1.2.3:9443")}, Addresses: []netip.Addr{netip.MustParseAddr("8.8.8.8")}}
	tuples, err := p.Tuples()
	if err != nil {
		t.Fatal(err)
	}
	wildcard, exact, public := false, false, false
	for _, tuple := range tuples {
		switch tuple.GetAddress() {
		case "":
			wildcard = tuple.GetPort() == 15432
		case "10.1.2.3":
			exact = tuple.GetPort() == 9443
		case "8.8.8.8":
			public = tuple.GetPort() == 15432
		case "0.0.0.0", "::":
			t.Fatal("policy wildcard leaked onto the wire")
		}
	}
	if !wildcard || !exact || !public || len(tuples) != 3 {
		t.Fatalf("wire protection incomplete: %v", tuples)
	}
}

func TestProtectionIncludesPublicProxyAndDSNPorts(t *testing.T) {
	u, _ := url.Parse("https://panel.test")
	r := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	})
	p, err := DiscoverProtection(t.Context(), settingsDB{port: "5432", listens: "*"}, ProtectedConfig{Listeners: []string{"127.0.0.1:8443"}, PublicURL: u, DSNEndpoints: []Endpoint{{Host: "pg.test", Port: 15432}, {Host: "fallback.test", Port: 6432}}, Resolver: r})
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range []uint16{443, 5432, 8443, 15432, 6432} {
		if !slices.Contains(p.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port)) {
			t.Fatalf("reachable service port not denied: %d", port)
		}
	}
	if !slices.Contains(p.Addresses, netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public/DSN addresses not protected")
	}
	for _, port := range []uint16{443, 15432, 6432} {
		dialer, err := hostDialer(t.Context(), HostInput{Host: "8.8.8.8", Port: port}, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort("8.8.8.8", strconv.Itoa(int(port)))); !errors.Is(err, safehttp.ErrBlockedAddress) {
			t.Fatalf("public protected tuple allowed: %d/%v", port, err)
		}
	}
}

func TestProtectionSettingsAndDNSFailClosed(t *testing.T) {
	for _, tc := range []struct {
		db     settingsDB
		config ProtectedConfig
	}{
		{settingsDB{err: errors.New("db failed")}, ProtectedConfig{Listeners: []string{":8443"}}},
		{settingsDB{port: "0", listens: "*"}, ProtectedConfig{Listeners: []string{":8443"}}},
		{settingsDB{port: "15432", listens: "*"}, ProtectedConfig{}},
		{settingsDB{port: "15432", listens: "unknown.test"}, ProtectedConfig{Listeners: []string{":8443"}, Resolver: resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) { return nil, errors.New("dns") })}},
	} {
		if _, err := DiscoverProtection(t.Context(), tc.db, tc.config); err == nil {
			t.Fatal("invalid protection succeeded")
		}
	}
}

func TestDatabaseDialPolicyLocalAndProtectedPorts(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	p := Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("0.0.0.0:8443")}}
	in := HostInput{Host: host, Port: uint16(n), AllowPrivate: true}
	d, err := hostDialer(t.Context(), in, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	in.AllowPrivate = false
	d, err = hostDialer(t.Context(), in, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DialContext(t.Context(), "tcp", ln.Addr().String())
	if !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Fatalf("private exception bypass=%v", err)
	}
	for _, address := range []string{"169.254.169.254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "168.63.129.16", "100.100.100.200"} {
		in.Host = address
		in.AllowPrivate = true
		d, err = hostDialer(t.Context(), in, p, nil)
		if err == nil {
			_, err = d.DialContext(t.Context(), "tcp", net.JoinHostPort(address, port))
		}
		if err == nil {
			t.Fatalf("metadata allowed: %s", address)
		}
	}
}

func TestContainerAccessProtectedAndInvalid(t *testing.T) {
	node := ids.New(ids.Node)
	p := Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("0.0.0.0:8443")}}
	for _, tc := range []struct {
		address string
		port    int64
		code    apierrors.Code
	}{
		{"127.0.0.1", 3306, ""}, {"10.0.0.2", 3306, ""}, {"2001:4860:4860::8888", 3306, ""},
		{"127.0.0.1", 15432, apierrors.ContainerAccessProtected}, {"10.0.0.2", 8443, apierrors.ContainerAccessProtected}, {"8.8.8.8", 2375, apierrors.ContainerAccessProtected},
		{"169.254.169.254", 3306, apierrors.ValidationFailed}, {"fd20:ce::254", 3306, apierrors.ValidationFailed}, {"168.63.129.16", 3306, apierrors.ValidationFailed}, {"100.100.100.200", 3306, apierrors.ValidationFailed}, {"::ffff:127.0.0.1", 3306, apierrors.ValidationFailed}, {"0.0.0.0", 3306, apierrors.ValidationFailed},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.address, tc.port), func(t *testing.T) {
			in := HostInput{NodeIDs: []string{node}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: node, Address: tc.address, Port: tc.port}}}
			err := validateAccess(in, p)
			if tc.code != "" {
				assertCode(t, err, tc.code)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

package safehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func target(t testing.TB, host string, ports ...uint32) PrivateTarget {
	t.Helper()
	out, err := ParsePrivateTarget(host, ports)
	if err != nil {
		t.Fatal(host, err)
	}
	return out
}

// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestAttackPrivateTargetEntries(t *testing.T) {
	good := []string{"10.0.0.5", "10.0.0.0/8", "172.16.0.0/12", "192.168.1.0/24", "192.168.1.7/32", "100.64.0.0/10", "100.64.1.2", "fd12:3456:789a::/48", "fd12::1",
		"fd12::1/128", "nas", "mirror.lan", "Mirror.Example.COM", "xn--bcher-kva.example", "a-1.b2", strings.Repeat("a", 63) + ".lan"}
	for _, host := range good {
		if _, err := ParsePrivateTarget(host, []uint32{443}); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	bad := []string{"", " ", "*", "*.lan", "mirror.lan.", ".lan", "a..b", "-a.lan", "a-.lan", "a_b.lan", "a b", "a/b", "http://a", "a:443", "user@a", "bücher.example",
		strings.Repeat("a", 64) + ".lan", strings.Repeat("a.", 127), "localhost", "x.localhost", "LOCALHOST",
		// Not a name but another spelling of an address.
		"10.1", "2130706433", "0x7f000001", "0x7f.0x1", "010.0.0.1", "10.0.0.256", "99999999999999999999999",
		// Public, loopback, link-local, multicast, unspecified, documentation, reserved.
		"8.8.8.8", "8.8.8.0/24", "2606:4700::1111", "127.0.0.1", "127.0.0.0/8", "::1", "169.254.169.254", "169.254.0.0/16", "fe80::1", "fe80::/64", "224.0.0.1", "ff02::1", "0.0.0.0",
		"0.0.0.0/8", "::", "::/48", "192.0.2.1", "198.18.0.0/15", "203.0.113.0/24", "2001:db8::/48", "240.0.0.1", "255.255.255.255", "64:ff9b::a00:1", "2002:a00:1::1",
		// Too short, partly outside, host bits, zones and mapped addresses.
		"10.0.0.0/7", "0.0.0.0/0", "172.16.0.0/11", "192.168.0.0/15", "100.64.0.0/9", "fc00::/7", "fd00::/47", "::/0", "10.0.0.5/8", "fd12::1/64",
		"10.0.0.0/33", "10.0.0.0/-1", "10.0.0.0/08", "fd12::1%eth0", "fd12::/64%eth0", "::ffff:10.0.0.1", "::ffff:10.0.0.0/104",
		// Metadata and node-local services in private space.
		"100.100.100.200", "100.100.100.100", "fd00:ec2::254", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "168.63.129.16"}
	for _, host := range bad {
		if got, err := ParsePrivateTarget(host, []uint32{443}); !errors.Is(err, ErrInvalidPrivateTarget) || !reflect.DeepEqual(got, PrivateTarget{}) {
			t.Errorf("%q: %+v, %v", host, got, err)
		}
	}
	many := make([]uint32, 17)
	for i := range many {
		many[i] = uint32(i + 1)
	}
	for _, ports := range [][]uint32{nil, {}, {0}, {443, 0}, {65536}, {1 << 20}, many} {
		if _, err := ParsePrivateTarget("10.0.0.5", ports); !errors.Is(err, ErrInvalidPrivateTarget) {
			t.Errorf("ports %v: %v", ports, err)
		}
	}
	if got := target(t, "10.0.0.5", 443, 80, 443); !slices.Equal(got.ports, []uint16{80, 443}) {
		t.Errorf("ports %v", got.ports)
	}
	if _, err := ParsePrivateTarget("10.0.0.5", many[:16]); err != nil {
		t.Error(err)
	}
}

// pullEnv is a node with a public and a private address in front of a pull.
type pullEnv struct {
	resolver *fakeResolver
	dialer   *fakeDialer
	policy   PullPolicy
	networks atomic.Pointer[[]netip.Prefix]
}

func (e *pullEnv) setNetworks(raw ...string) {
	networks := prefixes(raw...)
	e.networks.Store(&networks)
}

func newPullEnv(t *testing.T) *pullEnv {
	e := &pullEnv{resolver: newResolver(), dialer: newDialer()}
	e.policy = PullPolicy{MaxRedirects: DefaultPullRedirects, Resolver: e.resolver, Dialer: e.dialer,
		Allow:     []PrivateTarget{target(t, "10.0.0.0/8", 80, 443), target(t, "fd12::/48", 80, 443), target(t, "100.64.0.0/10", 80, 443), target(t, "mirror.lan", 80, 443)},
		Deny:      []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:8443"), netip.MustParseAddrPort("[::]:8443"), netip.MustParseAddrPort("10.0.0.40:443")},
		Networks:  func(context.Context) ([]netip.Prefix, error) { return *e.networks.Load(), nil },
		Protected: []netip.Addr{netip.MustParseAddr("10.0.0.50"), netip.MustParseAddr("::ffff:10.0.0.51"), netip.MustParseAddr("9.8.8.8")}}
	e.setNetworks("10.77.0.0/16", "fd12:0:0:77::/64", "9.9.0.0/16")
	return e
}

func (e *pullEnv) build(t *testing.T) *PolicyDialer {
	t.Helper()
	d, err := newPullDialer(e.policy)
	if err != nil {
		t.Fatal(err)
	}
	d.interfaces = func() ([]net.Addr, error) {
		var out []net.Addr
		for _, raw := range []string{"127.0.0.1/8", "10.0.0.60/24", "fd12::60/64", "9.7.7.7/24"} {
			ip, n, err := net.ParseCIDR(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, &net.IPNet{IP: ip, Mask: n.Mask})
		}
		return out, nil
	}
	return d
}

// dial says whether a connection to address is opened.
func (e *pullEnv) dial(t *testing.T, d *PolicyDialer, address string) error {
	t.Helper()
	before := len(e.dialer.dials())
	conn, err := d.DialContext(t.Context(), "tcp", address)
	if err == nil {
		_ = conn.Close()
		return nil
	}
	if errors.Is(err, ErrBlockedAddress) && len(e.dialer.dials()) != before {
		t.Errorf("%s was dialed before it was refused", address)
	}
	return err
}

// What is always denied stays unreachable whatever the entries say (S-15).
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestAttackPullTargets(t *testing.T) {
	e := newPullEnv(t)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	allowed := []string{"10.0.0.5:443", "10.0.0.5:80", "10.255.0.1:443", "[fd12::5]:443", "100.64.0.9:80", "8.8.8.8:443", "8.8.8.8:9000", "[2606:4700::1111]:443"}
	for _, address := range allowed {
		e.dialer.route(address, server.Listener.Addr().String())
	}
	d := e.build(t)
	for _, address := range allowed {
		if err := e.dial(t, d, address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	for name, addresses := range map[string][]string{
		"unlisted port":        {"10.0.0.5:22", "10.0.0.5:8080", "[fd12::5]:5432"},
		"outside every entry":  {"192.168.0.5:443", "172.16.0.5:443", "[fd99::1]:443"},
		"loopback":             {"127.0.0.1:443", "127.9.9.9:80", "[::1]:443"},
		"link-local, metadata": {"169.254.169.254:80", "[fe80::1]:443", "[fd00:ec2::254]:80", "[fd20:ce::254]:80", "[fd00:c1::a9fe:a9fe]:80", "168.63.129.16:80", "100.100.100.200:80", "100.100.100.100:80"},
		"mapped and embedded":  {"[::ffff:10.0.0.5]:443", "[::ffff:169.254.169.254]:80", "[::ffff:127.0.0.1]:443", "[::10.0.0.5]:443", "[64:ff9b::a00:5]:443", "[64:ff9b::a9fe:a9fe]:80", "[2002:a00:5::1]:443"},
		"reserved":             {"0.0.0.0:443", "[::]:443", "224.0.0.1:443", "255.255.255.255:443", "192.0.2.1:443", "198.18.0.1:443"},
		"address of the node":  {"10.0.0.60:443", "10.0.0.60:80", "[fd12::60]:443", "9.7.7.7:443", "9.7.7.7:9000"},
		"panel":                {"10.0.0.50:443", "10.0.0.51:80", "9.8.8.8:443", "9.8.8.8:9000"},
		"Docker network":       {"10.77.0.2:443", "[fd12:0:0:77::2]:443", "9.9.1.1:443"},
		"protected tuple":      {"10.0.0.40:443"},
	} {
		for _, address := range addresses {
			if err := e.dial(t, d, address); !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("%s: %s: %v", name, address, err)
			}
		}
	}
	d.interfaces = func() ([]net.Addr, error) { return nil, errors.New("no answer") }
	if err := e.dial(t, d, "8.8.8.8:443"); !errors.Is(err, ErrBlockedAddress) {
		t.Error("without the addresses of the node:", err)
	}
	// The addresses of the node need no tuple in Deny.
	e.policy.Deny = nil
	if err := e.dial(t, e.build(t), "10.0.0.60:443"); !errors.Is(err, ErrBlockedAddress) {
		t.Error("the node without deny tuples:", err)
	}
}

// An entry with a name is for exactly this name, and each of its answers is
// checked, also those of a second lookup and the connected address.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestAttackPullNames(t *testing.T) {
	e := newPullEnv(t)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for _, address := range []string{"10.0.0.5:443", "192.168.0.5:443", "8.8.8.8:443"} {
		e.dialer.route(address, server.Listener.Addr().String())
	}
	d := e.build(t)
	for _, tc := range []struct {
		name, host, answers string
		ok                  bool
	}{
		{"the name", "mirror.lan", "10.0.0.5", true},
		{"in capitals", "MIRROR.lan", "10.0.0.5", true},
		{"another private address", "mirror.lan", "192.168.0.5", true},
		{"public name without an entry", "example.com", "8.8.8.8", true},
		{"a public answer", "mirror.lan", "8.8.8.8", false},
		{"one public answer", "mirror.lan", "10.0.0.5,8.8.8.8", false},
		{"loopback", "mirror.lan", "127.0.0.1", false},
		{"one loopback answer", "mirror.lan", "10.0.0.5,127.0.0.1", false},
		{"metadata", "mirror.lan", "169.254.169.254", false},
		{"mapped metadata", "mirror.lan", "::ffff:169.254.169.254", false},
		{"the node", "mirror.lan", "10.0.0.60", false},
		{"the panel", "mirror.lan", "10.0.0.50", false},
		{"a container", "mirror.lan", "10.77.0.2", false},
		// The prefix 10.0.0.0/8 is only for a URL with the address.
		{"another name in a prefix", "other.lan", "10.0.0.5", false},
		{"a subdomain", "a.mirror.lan", "10.0.0.5", false},
		{"a trailing dot", "mirror.lan.", "10.0.0.5", false},
	} {
		e.resolver.set(strings.ToLower(tc.host), tc.answers)
		if err := e.dial(t, d, tc.host+":443"); tc.ok != (err == nil) || !tc.ok && !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	e.resolver.set("mirror.lan", "10.0.0.5")
	for _, port := range []string{"22", "8080"} {
		if err := e.dial(t, d, "mirror.lan:"+port); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("port %s: %v", port, err)
		}
	}
	// Rebinding: the second connection asks again.
	e.resolver.rebind("mirror.lan", "10.0.0.5", "10.0.0.60")
	if err := e.dial(t, d, "mirror.lan:443"); err != nil {
		t.Error(err)
	}
	if err := e.dial(t, d, "mirror.lan:443"); !errors.Is(err, ErrBlockedAddress) {
		t.Error("after the rebinding:", err)
	}
	// The connection ended somewhere else than it was opened to.
	e.resolver.set("mirror.lan", "10.0.0.5")
	e.dialer.remote["10.0.0.5:443"] = "10.0.0.60:443"
	if conn, err := d.DialContext(t.Context(), "tcp", "mirror.lan:443"); !errors.Is(err, ErrBlockedAddress) {
		if err == nil {
			_ = conn.Close()
		}
		t.Error("another connected address:", err)
	}
}

// pullWeb answers for every origin of the test: /to?url redirects, everything
// else is a body.
func pullWeb(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/to" {
		w.Header().Set("Location", r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
		return
	}
	_, _ = io.WriteString(w, "body")
}

// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
func TestAttackPullPlainHTTPAndRedirects(t *testing.T) {
	certs := newEnv(t) // example.com with a certificate
	certs.server.Config.Handler = http.HandlerFunc(pullWeb)
	plain := httptest.NewServer(http.HandlerFunc(pullWeb))
	defer plain.Close()
	const (
		private, private2, public, unlisted = "http://10.0.0.5", "http://10.0.0.6", "http://8.8.8.8", "http://192.168.0.5"
		secure                              = "https://example.com" // public
	)
	for _, tc := range []struct {
		name, url string
		// ok says whether the modes off, private and all fetch it.
		ok [3]bool
	}{
		{"https", secure + "/x", [3]bool{true, true, true}},
		{"https to https", secure + "/to?" + secure + "/x", [3]bool{true, true, true}},
		{"http to an entry", private + "/x", [3]bool{false, true, true}},
		{"http to a public address", public + "/x", [3]bool{false, false, true}},
		{"http to an unlisted address", unlisted + "/x", [3]bool{}},
		{"http to an unlisted port", private + ":8080/x", [3]bool{}},
		{"http between entries", private + "/to?" + private2 + "/x", [3]bool{false, true, true}},
		{"http entry to public http", private + "/to?" + public + "/x", [3]bool{false, false, true}},
		{"http entry to public https", private + "/to?" + secure + "/x", [3]bool{false, false, true}},
		{"http to an unlisted address by redirect", private + "/to?" + unlisted + "/x", [3]bool{}},
		{"http to loopback by redirect", private + "/to?http://127.0.0.1/x", [3]bool{}},
		{"http to metadata by redirect", private + "/to?http://169.254.169.254/x", [3]bool{}},
		{"http to the node by redirect", private + "/to?http://10.0.0.60/x", [3]bool{}},
		{"public http to a container", public + "/to?http://10.77.0.2/x", [3]bool{}},
		{"https to http", secure + "/to?" + private + "/x", [3]bool{}},
		{"https to the node", secure + "/to?https://10.0.0.60/x", [3]bool{}},
		{"another scheme", private + "/to?ftp://10.0.0.5/x", [3]bool{}},
		{"user info", "http://user:pass@10.0.0.5/x", [3]bool{}},
	} {
		for mode, want := range tc.ok {
			e := newPullEnv(t)
			e.policy.PlainHTTP, e.policy.RootCAs = PlainHTTP(mode), certs.pool
			e.resolver.set("example.com", "8.8.4.4")
			for _, address := range []string{"10.0.0.5:80", "10.0.0.6:80", "10.0.0.5:8080", "8.8.8.8:80", "192.168.0.5:80", "10.0.0.60:80", "10.77.0.2:80", "169.254.169.254:80", "127.0.0.1:80"} {
				e.dialer.route(address, plain.Listener.Addr().String())
			}
			for _, address := range []string{"8.8.4.4:443", "10.0.0.60:443"} {
				e.dialer.route(address, certs.server.Listener.Addr().String())
			}
			body, err := get(t, newPullClient(e.policy, e.build(t)), tc.url)
			switch {
			case want && (err != nil || body != "body"):
				t.Errorf("%s, mode %d: %q, %v", tc.name, mode, body, err)
			case !want && !errors.Is(err, ErrBlockedAddress) && !errors.Is(err, ErrRedirect) && !errors.Is(err, ErrWrongAuthority):
				t.Errorf("%s, mode %d: %q, %v", tc.name, mode, body, err)
			}
		}
	}
}

// Every hop opens a connection of its own, so a name that changes its address
// between two hops is checked again.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
func TestAttackPullRedirectCountAndRebinding(t *testing.T) {
	var web http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		left, _ := strconv.Atoi(r.URL.Query().Get("left"))
		if left == 0 {
			_, _ = io.WriteString(w, "body")
			return
		}
		http.Redirect(w, r, "http://mirror.lan/?left="+strconv.Itoa(left-1), http.StatusFound)
	}
	server := httptest.NewServer(web)
	defer server.Close()
	run := func(limit, hops int, answers ...string) (int, error) {
		e := newPullEnv(t)
		e.policy.PlainHTTP, e.policy.MaxRedirects = PlainHTTPPrivate, limit
		e.resolver.set("mirror.lan", answers...)
		e.dialer.route("10.0.0.5:80", server.Listener.Addr().String())
		e.dialer.route("10.0.0.60:80", server.Listener.Addr().String())
		_, err := get(t, newPullClient(e.policy, e.build(t)), "http://mirror.lan/?left="+strconv.Itoa(hops))
		return len(e.dialer.dials()), err
	}
	for _, limit := range []int{0, 1, 5, 10} {
		if n, err := run(limit, limit, "10.0.0.5"); err != nil || n != limit+1 {
			t.Errorf("%d of %d redirects: %d connections, %v", limit, limit, n, err)
		}
		if n, err := run(limit, limit+1, "10.0.0.5"); !errors.Is(err, ErrRedirect) || n != limit+1 {
			t.Errorf("%d of %d redirects: %d connections, %v", limit+1, limit, n, err)
		}
	}
	if n, err := run(5, 1, "10.0.0.5", "10.0.0.60"); !errors.Is(err, ErrBlockedAddress) || n != 1 {
		t.Errorf("after the rebinding: %d connections, %v", n, err)
	}
}

// Docker is asked for its networks at every connection: one that appears while a
// pull waits is out of reach for the next hop, and for the hop that is just
// connecting. Without an answer the pull ends.
//
// Task: TASK-0579 AC-02
func TestAttackPullIntoANetworkMadeMeanwhile(t *testing.T) {
	const next = "http://10.99.77.5/x"
	noAnswer := errors.New("no answer")
	for _, tc := range []struct {
		name string
		// during runs while the first hop is answered, connecting while the
		// second one connects.
		during, connecting func(*pullEnv, *bool)
		want               error
		dials              int
	}{
		{"no new network", nil, nil, nil, 2},
		{"before the second hop", func(e *pullEnv, _ *bool) { e.setNetworks("10.99.77.0/24") }, nil, ErrBlockedAddress, 1},
		{"during the second hop", nil, func(e *pullEnv, _ *bool) { e.setNetworks("10.99.77.0/24") }, ErrBlockedAddress, 2},
		{"no answer before the second hop", func(_ *pullEnv, down *bool) { *down = true }, nil, noAnswer, 1},
		{"an answer without a subnet", func(e *pullEnv, _ *bool) { e.networks.Store(new(make([]netip.Prefix, 1))) }, nil, ErrInvalidDialPolicy, 1},
	} {
		e, down := newPullEnv(t), false
		e.policy.PlainHTTP = PlainHTTPAll
		e.policy.Networks = func(context.Context) ([]netip.Prefix, error) {
			if down {
				return nil, noAnswer
			}
			return *e.networks.Load(), nil
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/to" && tc.during != nil {
				tc.during(e, &down)
			}
			pullWeb(w, r)
		}))
		e.dialer.route("8.8.8.8:80", server.Listener.Addr().String())
		e.dialer.route("10.99.77.5:80", server.Listener.Addr().String())
		e.dialer.setGate(func(address string) error {
			if address == "10.99.77.5:80" && tc.connecting != nil {
				tc.connecting(e, &down)
			}
			return nil
		})
		_, err := get(t, newPullClient(e.policy, e.build(t)), "http://8.8.8.8/to?"+next)
		if !errors.Is(err, tc.want) || len(e.dialer.dials()) != tc.dials {
			t.Errorf("%s: %v, dialed %v", tc.name, err, e.dialer.dials())
		}
		server.Close()
	}
}

// The next host of a redirect does not learn the URL before it, whose query can
// be a credential. The public client of the other callers is not changed.
//
// Task: TASK-0579 AC-01
func TestPullsSendNoReferer(t *testing.T) {
	certs := newEnv(t)
	seen := make(chan string, 1)
	certs.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/x" {
			seen <- r.Header.Get("Referer")
		}
		pullWeb(w, r)
	})
	resolver, raw := newResolver(), newDialer()
	resolver.set("example.com", "8.8.4.4")
	raw.route("8.8.4.4:443", certs.server.Listener.Addr().String())
	config := PublicConfig{RootCAs: certs.pool, Resolver: resolver, Dialer: raw, MaxRedirects: 5}
	public, err := NewPublic(config)
	if err != nil {
		t.Fatal(err)
	}
	publicPull, err := NewPublicPull(config)
	if err != nil {
		t.Fatal(err)
	}
	e := newPullEnv(t)
	e.policy.RootCAs, e.policy.Resolver, e.policy.Dialer = certs.pool, resolver, raw
	const first = "https://example.com/to?https://example.com/x"
	for _, tc := range []struct {
		name string
		c    doer
		want string
	}{{"public client", public.Stream(), first}, {"public pull", publicPull, ""}, {"pull with settings", newPullClient(e.policy, e.build(t)), ""}} {
		if _, err := get(t, tc.c, first); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := <-seen; got != tc.want {
			t.Errorf("%s: the second hop sees %q", tc.name, got)
		}
	}
}

// Two hops to one host are two connections over HTTP/2 as well, so the address
// of the second one is checked.
//
// Task: TASK-0579 AC-02
func TestAttackPullHTTP2ReusesNoConnection(t *testing.T) {
	certs := newEnv(t)
	certs.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("protocol %s", r.Proto)
		}
		pullWeb(w, r)
	})
	e := newPullEnv(t)
	e.policy.RootCAs = certs.pool
	e.resolver.set("example.com", "8.8.4.4", "8.8.4.4", "8.8.4.4", "10.0.0.60")
	e.dialer.route("8.8.4.4:443", certs.server.Listener.Addr().String())
	c := newPullClient(e.policy, e.build(t))
	const to = "https://example.com/to?https://example.com/x"
	if body, err := get(t, c, to); err != nil || body != "body" || len(e.dialer.dials()) != 2 {
		t.Errorf("%q, %v, dialed %v", body, err, e.dialer.dials())
	}
	if _, err := get(t, c, to); !errors.Is(err, ErrBlockedAddress) || len(e.dialer.dials()) != 3 {
		t.Errorf("after the rebinding: %v, dialed %v", err, e.dialer.dials())
	}
}

// Other spellings of an address, as the resolver of the system reads them, and
// addresses inside other addresses reach nothing, directly and by a redirect.
//
// Task: TASK-0579 AC-02
func TestAttackPullSpellings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(pullWeb))
	defer server.Close()
	e := newPullEnv(t)
	e.policy.PlainHTTP = PlainHTTPAll
	for name, answer := range map[string]string{
		"127.1": "127.0.0.1", "2130706433": "127.0.0.1", "0x7f000001": "127.0.0.1", "0177.0.0.1": "127.0.0.1", "0": "0.0.0.0", "10.60": "10.0.0.60", "10.5": "10.0.0.5",
		"127.0.0.1.": "127.0.0.1", "10.0.0.60.": "10.0.0.60", "10.0.0.5.": "10.0.0.5", "localhost": "127.0.0.1,::1", "localhost.": "::1", "mirror.lan.": "10.0.0.5",
		"a.example": "10.0.0.5", "b.example": "::ffff:10.0.0.60", "c.example": "64:ff9b::a00:3c", "d.example": "2002:a00:3c::1", "e.example": "2001:0:a00:3c::1",
		"f.example": "8.8.8.8,10.0.0.5", "g.example": "8.8.8.8,::1", "h.example": "64:ff9b:1::a00:3c", "i.example": "0.1.2.3", "j.example": "::7f00:1", "k.example": "fd12::5",
		"l.example": "10.77.0.2", "m.example": "192.0.0.192",
	} {
		e.resolver.set(name, answer)
	}
	hosts := []string{"A.EXAMPLE", "LOCALHOST", "127.0.0.1", "[::1]", "[::ffff:127.0.0.1]", "[::ffff:7f00:1]", "[::ffff:a00:3c]", "[::]", "0.0.0.0", "0.1.2.3", "[fe80::1%25lo0]", "[fd12::5%25lo0]",
		"[::1%25lo0]", "[64:ff9b::7f00:1]", "[2002:7f00:1::]", "[2001:0:7f00:1::]", "[::7f00:1]", "[fec0::1]", "１２７.0.0.1", "127。0。0。1", "%31%32%37.0.0.1", "10.0.0.60", "10.77.0.9", "10.0.0.50",
		"100.100.100.200", "[fd00:ec2::254]"}
	e.resolver.mu.Lock()
	for name := range e.resolver.answers {
		hosts = append(hosts, name)
	}
	e.resolver.mu.Unlock()
	e.dialer.route("8.8.8.8:80", server.Listener.Addr().String())
	c := newPullClient(e.policy, e.build(t))
	for _, host := range hosts {
		for _, port := range []string{"", ":80", ":443", ":8443"} {
			for _, scheme := range []string{"http://", "https://"} {
				url := scheme + host + port + "/x"
				if _, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil); err == nil {
					if _, err := get(t, c, url); err == nil {
						t.Errorf("%s is fetched", url)
					}
				}
				if _, err := get(t, c, "http://8.8.8.8/to?"+url); err == nil {
					t.Errorf("%s is fetched after a redirect", url)
				}
			}
		}
	}
	for _, address := range e.dialer.dials() {
		if address != "8.8.8.8:80" {
			t.Errorf("dialed %s", address)
		}
	}
}

func TestPullPolicyIsChecked(t *testing.T) {
	for name, change := range map[string]func(*PullPolicy){
		"redirects below 0": func(p *PullPolicy) { p.MaxRedirects = -1 },
		"redirects above":   func(p *PullPolicy) { p.MaxRedirects = MaxRedirectsLimit + 1 },
		"unknown mode":      func(p *PullPolicy) { p.PlainHTTP = PlainHTTPAll + 1 },
		"too many entries":  func(p *PullPolicy) { p.Allow = make([]PrivateTarget, MaxPrivateTargets+1) },
		"no networks":       func(p *PullPolicy) { p.Networks = nil },
		"protected address": func(p *PullPolicy) { p.Protected = make([]netip.Addr, 1) },
		"deny tuple":        func(p *PullPolicy) { p.Deny = make([]netip.AddrPort, 1) },
	} {
		p := newPullEnv(t).policy
		change(&p)
		if _, err := NewPullClient(p); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	// The zero entry is not one that was checked: it opens nothing.
	e := newPullEnv(t)
	e.policy.Allow = []PrivateTarget{{}}
	e.resolver.set("nas", "10.0.0.5")
	d := e.build(t)
	for _, address := range []string{"10.0.0.5:443", "nas:443"} {
		if err := e.dial(t, d, address); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// No other client of this package reaches a private prefix, uses plain http to
// a public address or can be given an option of the pull. The groups are those
// of its callers: one authority (NodeLink), public (webhooks, eggs, updates), a
// policy (SMTP, databases, webhooks) and a policy client (identity providers).
//
// Task: TASK-0579
func TestAttackPullOptionsReachNoOtherClient(t *testing.T) {
	names := func(v any) (out []string) {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			out = append(out, f.Name)
		}
		return out
	}
	for _, tc := range []struct {
		options any
		want    []string
	}{
		{DialPolicy{}, []string{"AllowPrivate", "AllowLoopback", "Ports", "Deny", "ProtectedAddresses"}},
		{PublicConfig{}, []string{"RootCAs", "Resolver", "Dialer", "MaxRedirects"}},
		{Config{}, []string{"Authority", "Dev", "RootCAs", "Resolver", "Dialer"}},
	} {
		if got := names(tc.options); !slices.Equal(got, tc.want) {
			t.Errorf("%T has the options %v, want %v", tc.options, got, tc.want)
		}
	}
	raw := newDialer()
	server := httptest.NewServer(http.HandlerFunc(pullWeb))
	defer server.Close()
	for _, address := range []string{"10.0.0.5:80", "10.0.0.5:443", "8.8.8.8:80", "100.64.0.9:443"} {
		raw.route(address, server.Listener.Addr().String())
	}
	public, err := NewPublic(PublicConfig{Resolver: newResolver(), Dialer: raw, MaxRedirects: 5})
	if err != nil {
		t.Fatal(err)
	}
	publicPull, err := NewPublicPull(PublicConfig{Resolver: newResolver(), Dialer: raw, MaxRedirects: 5})
	if err != nil {
		t.Fatal(err)
	}
	policyClient, err := NewPolicyClient(DialPolicy{}, PolicyClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]doer{"public unary": public.Unary(), "public stream": public.Stream(), "public pull": publicPull, "policy": NewClientWithPolicy(DialPolicy{}), "policy client": policyClient} {
		for _, url := range []string{"http://8.8.8.8/", "http://10.0.0.5/", "https://10.0.0.5/", "https://100.64.0.9/"} {
			if _, err := get(t, c, url); !errors.Is(err, ErrBlockedAddress) && !errors.Is(err, ErrWrongAuthority) {
				t.Errorf("%s: %s: %v", name, url, err)
			}
		}
	}
	d := policyDialer(t, DialPolicy{})
	d.dialer = raw
	if d.pull != nil {
		t.Error("a policy dialer has the rules of a pull")
	}
	for _, address := range []string{"10.0.0.5:443", "100.64.0.9:443"} {
		if conn, err := d.DialContext(context.Background(), "tcp", address); !errors.Is(err, ErrBlockedAddress) {
			if err == nil {
				_ = conn.Close()
			}
			t.Errorf("%s: %v", address, err)
		}
	}
	if _, err := New(Config{Authority: "http://10.0.0.5"}); err == nil {
		t.Error("the client of one authority takes plain http")
	}
	if n := raw.dials(); len(n) != 0 {
		t.Errorf("dialed %v", n)
	}
}

// FuzzPullTarget checks the parser of an entry and the decision of the dialer
// against rules of its own.
// AC: SPEC-0014 AC-14
func FuzzPullTarget(f *testing.F) {
	for _, seed := range [][3]string{{"10.0.0.0/8", "10.0.0.5", ""}, {"mirror.lan", "10.0.0.5", "mirror.lan"}, {"fd12::/48", "fd12::60", ""}, {"100.64.0.0/10", "100.100.100.200", ""},
		{"mirror.lan", "169.254.169.254", "MIRROR.lan"}, {"::ffff:10.0.0.1", "::ffff:10.0.0.1", ""}, {"10.0.0.0/8", "8.8.8.8", "a.example"}, {"0x7f.1", "127.0.0.1", "0x7f.1"}} {
		f.Add(seed[0], uint16(443), seed[1], uint16(443), seed[2], false)
	}
	node, container := netip.MustParseAddr("10.0.0.60"), netip.MustParsePrefix("10.77.0.0/16")
	f.Fuzz(func(t *testing.T, entry string, listed uint16, address string, port uint16, name string, entriesOnly bool) {
		e, err := ParsePrivateTarget(entry, []uint32{uint32(listed)})
		if err != nil {
			if !reflect.DeepEqual(e, PrivateTarget{}) {
				t.Fatalf("a refused entry %q leaves %+v", entry, e)
			}
			e = PrivateTarget{}
		} else if e.prefix.IsValid() {
			// The ends of an accepted prefix are private.
			first := e.prefix.Addr()
			if e.prefix.IsSingleIP() && oracleHardBlocked(first) || !first.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(first) || e.name != "" {
				t.Fatalf("accepted %q", entry)
			}
		} else if e.name == "" || strings.ContainsAny(e.name, "*/:@% ") {
			t.Fatalf("accepted %q", entry)
		}
		a, err := netip.ParseAddr(address)
		if err != nil {
			return
		}
		rules := pullRules{allow: []PrivateTarget{e}, deny: []netip.Prefix{container}, protected: map[netip.Addr]bool{netip.MustParseAddr("10.0.0.50"): true},
			name: strings.ToLower(name), local: map[netip.Addr]bool{node: true}}
		if rules.check(netip.AddrPortFrom(a, port), entriesOnly) != nil {
			return
		}
		private := a.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(a)
		if oracleHardBlocked(a) || a.IsLoopback() || a == node || container.Contains(a) || a == netip.MustParseAddr("10.0.0.50") {
			t.Fatalf("reached %s", a)
		}
		if !private {
			if entriesOnly || name != "" && e.name == strings.ToLower(name) || slices.ContainsFunc(oracleReserved, func(p netip.Prefix) bool { return p.Contains(a) }) {
				t.Fatalf("reached %s as a public address, entry %q, name %q", a, entry, name)
			}
			return
		}
		if port != listed || name == "" && !e.prefix.Contains(a) || name != "" && !strings.EqualFold(entry, name) {
			t.Fatalf("reached %s:%d with the entry %q port %d, name %q", a, port, entry, listed, name)
		}
	})
}

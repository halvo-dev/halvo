package platform

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

func pullTarget(t *testing.T, host string, ports ...uint32) safehttp.PrivateTarget {
	t.Helper()
	target, err := safehttp.ParsePrivateTarget(host, ports)
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func allowEntry(host string, ports ...uint32) *daemonv1.PullAllowEntry {
	return &daemonv1.PullAllowEntry{Host: host, Ports: ports}
}

// openPulls are settings of the panel that open every rule of a pull.
func openPulls() *daemonv1.NodeSettings {
	return &daemonv1.NodeSettings{PullPrivateAllowlist: []*daemonv1.PullAllowEntry{allowEntry("10.0.0.5", 443)},
		PullPlainHttp: daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_ALL, PullMaxRedirects: new(uint32(9))}
}

// The panel's values count from NodeLink v1.13 on. A flag of the node wins, one
// at a time, and --no-remote-settings leaves the flags and their defaults.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
// Task: TASK-0579 AC-02
func TestPullRulesInForce(t *testing.T) {
	closed := pullRules{redirects: 5}
	panel := pullRules{allow: []safehttp.PrivateTarget{pullTarget(t, "10.0.0.5", 443)}, plain: safehttp.PlainHTTPAll, redirects: 9}
	flags := []string{"--pull-private-allowlist", "mirror.lan 80", "--pull-plain-http", "private", "--pull-max-redirects", "1"}
	local := pullRules{allow: []safehttp.PrivateTarget{pullTarget(t, "mirror.lan", 80)}, plain: safehttp.PlainHTTPPrivate, redirects: 1}
	for _, test := range []struct {
		name, contract string
		args           []string
		settings       *daemonv1.NodeSettings
		want           pullRules
	}{
		{"nothing set", "v1.13", nil, &daemonv1.NodeSettings{}, closed},
		{"no settings yet", "v1.13", nil, nil, closed},
		{"panel", "v1.13", nil, openPulls(), panel},
		{"no redirects", "v1.13", nil, &daemonv1.NodeSettings{PullMaxRedirects: new(uint32(0))}, pullRules{}},
		{"panel of an older contract", "v1.12", nil, openPulls(), closed},
		{"flags on an older contract", "v1.12", flags, openPulls(), local},
		{"flags", "v1.13", flags, openPulls(), local},
		{"flag of the list", "v1.13", flags[:2], openPulls(), pullRules{allow: local.allow, plain: panel.plain, redirects: panel.redirects}},
		{"flag of an empty list", "v1.13", []string{"--pull-private-allowlist", "none"}, openPulls(), pullRules{plain: panel.plain, redirects: panel.redirects}},
		{"flag that closes http", "v1.13", []string{"--pull-plain-http", "off"}, openPulls(), pullRules{allow: panel.allow, redirects: panel.redirects}},
		{"flag of the redirects", "v1.13", flags[4:], openPulls(), pullRules{allow: panel.allow, plain: panel.plain, redirects: 1}},
		{"locked", "v1.13", []string{"--no-remote-settings"}, openPulls(), closed},
		{"locked with flags", "v1.13", append(slices.Clone(flags), "--no-remote-settings"), openPulls(), local},
		{"invalid values open nothing", "v1.13", nil, &daemonv1.NodeSettings{PullPrivateAllowlist: []*daemonv1.PullAllowEntry{allowEntry("10.0.0.5", 443), allowEntry("127.0.0.1", 443)},
			PullPlainHttp: 77, PullMaxRedirects: new(uint32(11))}, closed},
	} {
		h := newRemoteTest(t)
		h.start(daemonConfig(t, h.dir, nil, test.args...), test.contract, "node_a", 1)
		if got := h.pullRules(test.settings); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
	}
}

// The node checks the values of the panel again: an invalid one is refused by
// its name, is not stored and does not hold back the others.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestInvalidPullValuesOfThePanelAreRefused(t *testing.T) {
	const code = "=daemon_setting_out_of_range"
	many := make([]*daemonv1.PullAllowEntry, 33)
	for i := range many {
		many[i] = allowEntry("10.0.0.5", 443)
	}
	c, h, db := remoteController(t)
	for name, entries := range map[string][]*daemonv1.PullAllowEntry{
		"loopback": {allowEntry("10.0.0.5", 443), allowEntry("127.0.0.1", 443)}, "metadata": {allowEntry("169.254.169.254", 80)}, "public": {allowEntry("8.8.8.0/24", 443)},
		"everything": {allowEntry("0.0.0.0/0", 443)}, "mapped": {allowEntry("::ffff:10.0.0.5", 443)}, "wildcard": {allowEntry("*.lan", 443)}, "no port": {allowEntry("10.0.0.5")},
		"empty": {{}}, "too many": many,
	} {
		s := openPulls()
		s.PullPrivateAllowlist, s.Pids = entries, 100
		h.want(name, push(t, c, h, db, s), statusRejected, pullAllowlistField+code)
		stored, err := db.NodeSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(stored.GetPullPrivateAllowlist()) != 0 || stored.GetPids() != 100 || stored.GetPullMaxRedirects() != 9 {
			t.Errorf("%s: stored %v", name, stored)
		}
	}
	h.want("mode and redirects", push(t, c, h, db, &daemonv1.NodeSettings{PullPlainHttp: 3, PullMaxRedirects: new(uint32(11))}), statusRejected, pullPlainHTTPField+code, pullRedirectsField+code)
	h.want("valid", push(t, c, h, db, openPulls()), statusApplied)
	stored, err := db.NodeSettings(t.Context())
	if err != nil || len(h.pullRules(stored).allow) != 1 {
		t.Errorf("stored %v, %v", stored, err)
	}
}

// A flag is reported as locked with its value and its source, and a value of
// the panel that it replaces is named.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestPullFlagsAreReportedAsLocked(t *testing.T) {
	c, h, db := remoteController(t, "--pull-private-allowlist", "10.0.0.5 443,mirror.lan 80", "--pull-max-redirects=2")
	s := openPulls()
	s.PullPrivateAllowlist = []*daemonv1.PullAllowEntry{allowEntry("127.0.0.1", 443)} // not used, so not refused
	h.want("change", push(t, c, h, db, s), statusApplied)
	status, _ := os.ReadFile(filepath.Join(h.dir, remoteSettingsStatus))
	if want := "revision 1: pull_private_allowlist, pull_max_redirects"; string(status) != want {
		t.Errorf("status %q, want %q", status, want)
	}
	report := h.nodeRuntime(db.NodeSettings, func(context.Context) *daemonv1.NodeRuntimeReport { return &daemonv1.NodeRuntimeReport{} })(t.Context())
	rows := map[string]*daemonv1.EffectiveDaemonSetting{}
	for _, r := range report.GetDaemonSettings() {
		if rows[r.GetKey()] != nil {
			t.Errorf("%s is reported twice", r.GetKey())
		}
		rows[r.GetKey()] = r
	}
	const flag, remote = daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG, daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE
	for _, want := range []struct {
		field, value string
		source       daemonv1.DaemonSettingSource
	}{{pullAllowlistField, "10.0.0.5 443,mirror.lan 80", flag}, {pullPlainHTTPField, "all", remote}, {pullRedirectsField, "2", flag}} {
		if got := rows[want.field]; got.GetValue() != want.value || got.GetSource() != want.source {
			t.Errorf("%s: %v, want %q from %v", want.field, got, want.value, want.source)
		}
		if got := slices.Contains(report.GetLockedFields(), want.field); got != (want.source == flag) {
			t.Errorf("%s is locked: %v", want.field, got)
		}
		if rows[pullFlag(want.field)] != nil {
			t.Errorf("%s has a second row", want.field)
		}
	}
}

// pullNet answers for the network of a node: names, and one web server behind
// every address.
type pullNet struct {
	names  map[string]string
	server string

	mu     sync.Mutex
	dialed []string
}

func (n *pullNet) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	a, err := netip.ParseAddr(n.names[host])
	if err != nil {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []netip.Addr{a}, nil
}

func (n *pullNet) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	n.mu.Lock()
	n.dialed = append(n.dialed, address)
	n.mu.Unlock()
	conn, err := new(net.Dialer).DialContext(ctx, network, n.server)
	if err != nil {
		return nil, err
	}
	return addrConn{Conn: conn, from: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(address))}, nil
}

// pullTest is the pull client of a node. The server redirects /to?URL.
type pullTest struct {
	*publicPulls
	net      *pullNet
	node     *daemonv1.NodeSettings
	force    pullRules
	networks []netip.Prefix
	panelAt  []netip.Addr
	netErr   error
	panelErr error
}

func newPullTest(t *testing.T) *pullTest {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/to" {
			w.Header().Set("Location", r.URL.RawQuery)
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "file")
	}))
	t.Cleanup(server.Close)
	p := &pullTest{net: &pullNet{server: server.Listener.Addr().String(), names: map[string]string{"mirror.lan": "10.99.77.6", "example.com": "93.184.215.14"}},
		node:     &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "10.99.77.9", Port: 80}}},
		force:    pullRules{allow: []safehttp.PrivateTarget{pullTarget(t, "10.99.0.0/16", 80), pullTarget(t, "mirror.lan", 80)}, plain: safehttp.PlainHTTPAll, redirects: 5},
		networks: []netip.Prefix{netip.MustParsePrefix("10.99.1.0/24")}, panelAt: []netip.Addr{netip.MustParseAddr("10.99.77.8")}}
	p.publicPulls = &publicPulls{own: func() []uint16 { return []uint16{8443} }, resolver: p.net, dialer: p.net,
		settings: func(context.Context) (*daemonv1.NodeSettings, error) { return p.node, nil },
		rules:    func(*daemonv1.NodeSettings) pullRules { return p.force },
		subnets:  func(context.Context) ([]netip.Prefix, error) { return p.networks, p.netErr },
		panel:    func(context.Context) ([]netip.Addr, error) { return p.panelAt, p.panelErr }}
	return p
}

func (p *pullTest) get(t *testing.T, url string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if body, err := io.ReadAll(res.Body); err != nil || string(body) != "file" {
		t.Errorf("%s: %q, %v", url, body, err)
	}
	return nil
}

// A pull reaches the private targets of the list. The node, the panel, the
// protected addresses and the containers stay out of reach whatever the list
// says, directly and after a redirect.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
// Task: TASK-0579 AC-02
func TestAttackPullOfTheNode(t *testing.T) {
	p := newPullTest(t)
	for _, url := range []string{"http://10.99.77.5/x", "http://mirror.lan/x", "http://example.com/x", "http://example.com/to?http://10.99.77.5/x"} {
		if err := p.get(t, url); err != nil {
			t.Errorf("%s: %v", url, err)
		}
	}
	p.net.dialed = nil
	for name, target := range map[string]string{
		"protected address": "10.99.77.9", "panel": "10.99.77.8", "container": "10.99.1.2",
		"port that is not listed": "10.99.77.5:81", "address that is not listed": "10.98.0.1", "loopback": "127.0.0.1", "metadata": "169.254.169.254", "mapped": "[::ffff:10.99.77.5]",
	} {
		if err := p.get(t, "http://"+target+"/x"); !errors.Is(err, safehttp.ErrBlockedAddress) {
			t.Errorf("%s: %v", name, err)
		}
		if len(p.net.dialed) != 0 {
			t.Errorf("%s: dialed %v", name, p.net.dialed)
		}
		if err := p.get(t, "http://example.com/to?http://"+target+"/x"); !errors.Is(err, safehttp.ErrBlockedAddress) {
			t.Errorf("%s after a redirect: %v", name, err)
		}
		if want := []string{"93.184.215.14:80"}; !slices.Equal(p.net.dialed, want) {
			t.Errorf("%s after a redirect: dialed %v", name, p.net.dialed)
		}
		p.net.dialed = nil
	}
}

// A Docker network that is made while a pull waits is out of reach for its next
// hop, and without an answer of Docker the pull ends there.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-02
func TestAttackPullIntoANewDockerNetwork(t *testing.T) {
	for name, tc := range map[string]struct {
		networks []netip.Prefix
		netErr   error
		want     error
	}{
		"new network": {networks: []netip.Prefix{netip.MustParsePrefix("10.99.77.0/24")}, want: safehttp.ErrBlockedAddress},
		"no answer":   {netErr: errors.New("no answer"), want: fileops.ErrPullUnavailable},
		"no subnet":   {networks: make([]netip.Prefix, 1), want: fileops.ErrPullUnavailable},
	} {
		p := newPullTest(t)
		var waiting atomic.Bool // the first hop is answered
		p.subnets = func(context.Context) ([]netip.Prefix, error) {
			if waiting.Load() {
				return tc.networks, tc.netErr
			}
			return nil, nil
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			waiting.Store(true)
			http.Redirect(w, r, "http://10.99.77.5/x", http.StatusFound)
		}))
		p.net.server = server.Listener.Addr().String()
		err := p.get(t, "http://example.com/to")
		if want := []string{"93.184.215.14:80"}; !errors.Is(err, tc.want) || !slices.Equal(p.net.dialed, want) {
			t.Errorf("%s: %v, dialed %v", name, err, p.net.dialed)
		}
		server.Close()
	}
}

// testNetworks is Docker with one network.
type testNetworks struct{ except []string }

func (n *testNetworks) Subnets(_ context.Context, except string) ([]netip.Prefix, error) {
	n.except = append(n.except, except)
	return []netip.Prefix{netip.MustParsePrefix("10.99.1.0/24")}, nil
}

// The pulls that halvod starts with take their rules, ports, protected
// addresses, Docker networks and the panel from the running node.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
// Task: TASK-0579 AC-02
func TestPullsOfARunningNode(t *testing.T) {
	h, docker := newRemoteTest(t), &testNetworks{}
	settings := &daemonv1.NodeSettings{PullPrivateAllowlist: []*daemonv1.PullAllowEntry{allowEntry("10.99.0.0/16", 80)}, PullPlainHttp: daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_PRIVATE,
		ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "10.99.77.9", Port: 80}}}
	test := newPullTest(t)
	p := newPulls(h.remoteSettings, func(context.Context) (*daemonv1.NodeSettings, error) { return settings, nil }, docker, "10.99.77.8")
	p.resolver, p.dialer, test.publicPulls = test.net, test.net, p
	if err := test.get(t, "http://10.99.77.5/x"); err != nil {
		t.Error("a target of the panel's list:", err)
	}
	test.net.dialed = nil
	for name, target := range map[string]string{"container": "10.99.1.2", "panel": "10.99.77.8", "protected address": "10.99.77.9", "public address": "93.184.215.14"} {
		if err := test.get(t, "http://"+target+"/x"); !errors.Is(err, safehttp.ErrBlockedAddress) || len(test.net.dialed) != 0 {
			t.Errorf("%s: %v, dialed %v", name, err, test.net.dialed)
		}
	}
	if len(docker.except) == 0 || slices.ContainsFunc(docker.except, func(name string) bool { return name != "" }) {
		t.Errorf("networks left out: %q", docker.except)
	}
	if got, want := p.own(), h.ownPorts(); len(got) == 0 || !slices.Equal(got, want) {
		t.Errorf("ports %v, want %v", got, want)
	}
}

// Each pull uses the settings of its moment.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0579 AC-01
func TestPullSettingsWithoutARestart(t *testing.T) {
	p := newPullTest(t)
	const private = "http://10.99.77.5/x"
	if err := p.get(t, private); err != nil || !p.PlainHTTP(t.Context()) {
		t.Fatal(err)
	}
	p.networks = append(p.networks, netip.MustParsePrefix("10.99.77.0/24")) // a new Docker network
	if err := p.get(t, private); !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Errorf("new Docker network: %v", err)
	}
	p.networks, p.force.redirects = nil, 0
	if err := p.get(t, "http://example.com/to?"+private); !errors.Is(err, safehttp.ErrRedirect) {
		t.Errorf("no redirects: %v", err)
	}
	p.force.plain = safehttp.PlainHTTPPrivate
	if err := p.get(t, "http://example.com/x"); !errors.Is(err, safehttp.ErrBlockedAddress) {
		t.Errorf("http to a public address: %v", err)
	}
	p.force.plain = safehttp.PlainHTTPOff
	if err := p.get(t, private); err == nil || p.PlainHTTP(t.Context()) {
		t.Errorf("http is off: %v", err)
	}
	// Without a list the public client of D76 answers, with the redirect limit.
	p.force.allow = nil
	if _, err := p.client(t.Context()); err != nil || !strings.HasSuffix(p.key, "redirects 0") {
		t.Errorf("client %q, %v", p.key, err)
	}
	p.force.redirects = 3
	if _, err := p.client(t.Context()); err != nil || !strings.HasSuffix(p.key, "redirects 3") {
		t.Errorf("client %q, %v", p.key, err)
	}
	p.settings = func(context.Context) (*daemonv1.NodeSettings, error) { return nil, errors.New("database") }
	if p.PlainHTTP(t.Context()) || !errors.Is(p.get(t, private), fileops.ErrPullUnavailable) {
		t.Error("a pull without settings")
	}
}

// A node that does not know its Docker networks or its panel opens no private
// target. A pull without these settings needs neither.
//
// Task: TASK-0579 AC-02
func TestAttackPullWithoutTheAddressesOfTheNode(t *testing.T) {
	fail := errors.New("no answer")
	for name, change := range map[string]func(*pullTest){
		"Docker":                 func(p *pullTest) { p.netErr = fail },
		"panel":                  func(p *pullTest) { p.panelErr = fail },
		"panel without address":  func(p *pullTest) { p.panelAt = nil },
		"no source for networks": func(p *pullTest) { p.subnets = nil },
		"no source for panel":    func(p *pullTest) { p.panel = nil },
		"invalid network":        func(p *pullTest) { p.networks = []netip.Prefix{{}} },
	} {
		p := newPullTest(t)
		change(p)
		if err := p.get(t, "http://10.99.77.5/x"); !errors.Is(err, fileops.ErrPullUnavailable) || len(p.net.dialed) != 0 {
			t.Errorf("%s: %v, dialed %v", name, err, p.net.dialed)
		}
		p.force = pullRules{redirects: 5}
		if _, err := p.client(t.Context()); err != nil {
			t.Errorf("%s: the public client: %v", name, err)
		}
	}
}

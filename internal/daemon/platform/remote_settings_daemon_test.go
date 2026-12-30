package platform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/clientip"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/daemonsettings/daemonsettingstest"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	statusApplied    = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED
	statusRejected   = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED
	statusRolledBack = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK
)

// testNet binds addresses like the kernel does, without a socket.
type testNet struct {
	mu   sync.Mutex
	open map[string]*testListener
	fail map[string]error // address → error of the next binds
}

type testListener struct {
	net     *testNet
	address string
	conns   chan net.Conn
	done    chan struct{}
	once    sync.Once
}

func (n *testNet) listen(_ context.Context, _, address string) (net.Listener, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	refuse := func(err error) (net.Listener, error) {
		return nil, &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", err)}
	}
	if err := n.fail[address]; err != nil {
		return refuse(err)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	for other := range n.open {
		if h, p, _ := net.SplitHostPort(other); p == port && (h == "" || host == "" || h == host) {
			return refuse(syscall.EADDRINUSE)
		}
	}
	l := &testListener{net: n, address: address, conns: make(chan net.Conn), done: make(chan struct{})}
	n.open[address] = l
	return l, nil
}

// refuse lets the next binds of address fail with err.
func (n *testNet) refuse(address string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fail[address] = err
}

// allow ends every refusal.
func (n *testNet) allow() {
	n.mu.Lock()
	defer n.mu.Unlock()
	clear(n.fail)
}

func (n *testNet) addresses() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	open := []string{}
	for a := range n.open {
		open = append(open, a)
	}
	slices.Sort(open)
	return open
}

// dial connects to an address; it fails if nothing listens there.
func (n *testNet) dial(address string) (net.Conn, error) { return n.dialFrom("", address) }

// addrConn is a connection from an address.
type addrConn struct {
	net.Conn
	from net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.from }

func (n *testNet) dialFrom(client, address string) (net.Conn, error) {
	n.mu.Lock()
	l := n.open[address]
	n.mu.Unlock()
	if l == nil {
		return nil, syscall.ECONNREFUSED
	}
	near, far := net.Pipe()
	if client != "" {
		far = addrConn{Conn: far, from: net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(client), 40000))}
	}
	select {
	case l.conns <- far:
		return near, nil
	case <-l.done:
		return nil, syscall.ECONNREFUSED
	}
}

func (l *testListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *testListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		l.net.mu.Lock()
		delete(l.net.open, l.address)
		l.net.mu.Unlock()
	})
	return nil
}

func (l *testListener) Addr() net.Addr {
	host, port, _ := net.SplitHostPort(l.address)
	if host == "" {
		host = "::"
	}
	a, _ := netip.ParseAddrPort(net.JoinHostPort(host, port))
	return net.TCPAddrFromAddrPort(a)
}

// testLog is the log of a daemon whose loop runs.
type testLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *testLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *testLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *testLog) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

// remoteTest is a daemon that got as far as its listeners.
type remoteTest struct {
	*remoteSettings
	t               *testing.T
	net             *testNet
	dir             string
	key             []byte // of the enrollment
	reports, hellos atomic.Int32
	revision        uint64
	logs            testLog
}

func daemonConfig(t *testing.T, dir string, env map[string]string, args ...string) config.Config {
	t.Helper()
	c, err := config.ParseEnv(append([]string{"run", "--state-dir", dir, "--tls-cert", "/cert.pem", "--tls-key", "/key.pem"}, args...), config.Env{Lookup: func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newRemoteTest(t *testing.T, args ...string) *remoteTest {
	t.Helper()
	h := &remoteTest{t: t, net: &testNet{open: map[string]*testListener{}, fail: map[string]error{}}, dir: t.TempDir()}
	h.start(daemonConfig(t, h.dir, nil, args...), "v1.13", "node_a", 1)
	return h
}

// start is a start of the daemon with the state of the previous one.
func (h *remoteTest) start(c config.Config, contract, node string, epoch uint64) {
	h.t.Helper()
	if h.remoteSettings != nil {
		h.close()
	}
	r := newRemoteSettings(c, contract, node, store.Enrollment{Epoch: epoch, Key: h.key}, slog.New(slog.NewTextHandler(&h.logs, nil)))
	r.data.listen, r.sftp.listen = h.net.listen, h.net.listen
	r.host = remoteHost{
		hasAddress: func(netip.Addr) (bool, error) { return true, nil },
		allocated:  func(context.Context) ([]uint16, error) { return nil, nil },
		panel:      func() ([]netip.Addr, uint16) { return nil, 0 },
	}
	r.report, r.hello = func() { h.reports.Add(1) }, func() { h.hellos.Add(1) }
	h.remoteSettings = r
	if err := r.open(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(r.close)
}

// link is the NodeLink that stands after a new Hello.
func (h *remoteTest) link() {
	h.announce(&daemonv1.HelloRequest{})
	h.connected()
}

// blockState lets every store of the state fail until the result is called.
func (h *remoteTest) blockState() (unblock func()) {
	h.t.Helper()
	path := filepath.Join(h.dir, remoteStateFile)
	aside := path + ".aside"
	stored := os.Rename(path, aside)
	if stored != nil && !errors.Is(stored, os.ErrNotExist) {
		h.t.Fatal(stored)
	}
	if err := os.MkdirAll(filepath.Join(path, "in-the-way"), 0o700); err != nil {
		h.t.Fatal(err)
	}
	return func() {
		h.t.Helper()
		err := os.RemoveAll(path)
		if stored == nil {
			err = errors.Join(err, os.Rename(aside, path))
		}
		if err != nil {
			h.t.Fatal(err)
		}
	}
}

// onDisk is the state a restart would find.
func (h *remoteTest) onDisk() remoteState {
	h.t.Helper()
	s, err := readRemoteState(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

// runs starts the loop of the daemon, in a synctest bubble.
func (h *remoteTest) runs() {
	ctx, cancel := context.WithCancel(h.t.Context())
	h.t.Cleanup(cancel)
	go h.run(ctx)
}

func parseSettings(t *testing.T, raw string) daemonsettings.Settings {
	t.Helper()
	var s daemonsettings.Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// block is the message of a panel that checked nothing, as the link passes it on:
// an empty one without a value.
func block(s daemonsettings.Settings) *daemonv1.DaemonSettings {
	p := s.Proto()
	if p == nil {
		return &daemonv1.DaemonSettings{}
	}
	if s.LogLevel != nil && p.LogLevel == 0 {
		p.LogLevel = 99
	}
	if s.Edge != nil && *s.Edge != daemonsettings.EdgeNone && p.Edge == 0 {
		p.Edge = 99
	}
	return p
}

// deliver sends the settings with the next revision.
func (h *remoteTest) deliver(raw string) *daemonv1.NodeSettingsOutcome {
	h.t.Helper()
	h.revision++
	return h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(h.t, raw))})
}

func (h *remoteTest) send(s *daemonv1.NodeSettings) *daemonv1.NodeSettingsOutcome {
	h.t.Helper()
	if err := h.apply(h.t.Context(), s, false); err != nil {
		h.t.Fatal(err)
	}
	return h.answer(s.GetSettingsRevision())
}

// want checks an answer: its status and the refused fields as field=code.
func (h *remoteTest) want(what string, got *daemonv1.NodeSettingsOutcome, status daemonv1.NodeSettingsStatus, refused ...string) {
	h.t.Helper()
	var fields []string
	for _, f := range got.GetRejectedFields() {
		fields = append(fields, f.GetField()+"="+f.GetCode())
	}
	if got.GetStatus() != status || got.GetSettingsRevision() != h.revision || !slices.Equal(fields, refused) {
		h.t.Fatalf("%s: %v %v at revision %d, want %v %v at %d", what, got.GetStatus(), fields, got.GetSettingsRevision(), status, refused, h.revision)
	}
}

func (h *remoteTest) wantOpen(what string, addresses ...string) {
	h.t.Helper()
	if got := h.net.addresses(); !slices.Equal(got, addresses) {
		h.t.Fatalf("%s: open %v, want %v", what, got, addresses)
	}
}

func (h *remoteTest) rows() map[string]*daemonv1.EffectiveDaemonSetting {
	h.t.Helper()
	report := h.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return &daemonv1.NodeSettings{}, nil },
		func(context.Context) *daemonv1.NodeRuntimeReport { return &daemonv1.NodeRuntimeReport{} })(h.t.Context())
	rows := map[string]*daemonv1.EffectiveDaemonSetting{}
	for _, r := range report.GetDaemonSettings() {
		if rows[r.GetKey()] != nil {
			h.t.Fatalf("%s is reported twice", r.GetKey())
		}
		rows[r.GetKey()] = r
	}
	return rows
}

// The daemon refuses what the panel refuses, all or nothing.
//
// Task: TASK-0582 AC-01
func TestRemoteSettingsVectors(t *testing.T) {
	h := newRemoteTest(t)
	for _, v := range daemonsettingstest.Vectors(t) {
		t.Run(v.Name, func(t *testing.T) {
			h.t = t
			h.want("nothing set", h.deliver(`{}`), statusApplied)
			before := h.config()
			got := h.deliver(string(v.Settings))
			refused := map[string]string{}
			for _, f := range got.GetRejectedFields() {
				refused[f.GetField()] = f.GetCode()
			}
			for _, name := range daemonsettings.Fields() {
				want := slices.Contains(v.Invalid, name)
				if outOfRange := refused[name] == "daemon_setting_out_of_range"; outOfRange != want {
					t.Errorf("%s refused as %q, want out of range %t", name, refused[name], want)
				}
			}
			if applied := got.GetStatus() == statusApplied; applied != (len(refused) == 0) {
				t.Errorf("status %v with refused fields %v", got.GetStatus(), refused)
			}
			if got.GetStatus() != statusApplied && !reflect.DeepEqual(h.config(), before) {
				t.Error("a refused block changed the values in force")
			}
		})
	}
}

// settingSamples has one value per setting, the same value set locally and how
// the daemon reads it.
var settingSamples = []struct {
	field, value string
	arg, env     string // env is also the value the node reports
	read         func(liveSettings) any
	want         any
}{
	{daemonsettings.Listen, `":9443"`, "--listen=:9443", ":9443", func(l liveSettings) any { return l.Listen }, ":9443"},
	{daemonsettings.SFTPListen, `":2222"`, "--sftp-listen=:2222", ":2222", func(l liveSettings) any { return l.SftpListen }, ":2222"},
	{daemonsettings.LogLevel, `"debug"`, "--log-level=debug", "debug", func(l liveSettings) any { return l.LogLevel }, slog.LevelDebug},
	{daemonsettings.LogMaxSizeMiB, `20`, "--log-max-size=20m", "20m", func(l liveSettings) any { return l.LogMaxSize }, "20m"},
	{daemonsettings.LogMaxFile, `5`, "--log-max-file=5", "5", func(l liveSettings) any { return l.LogMaxFile }, 5},
	{daemonsettings.InstallerMemoryMiB, `2048`, "--installer-memory=2g", "2048m", func(l liveSettings) any { return l.InstallerMemory }, uint64(2 << 30)},
	{daemonsettings.Timezone, `"America/New_York"`, "--timezone=America/New_York", "America/New_York", func(l liveSettings) any { return l.zone }, "America/New_York"},
	{daemonsettings.CPUBurst, `false`, "--cpu-burst=false", "false", func(l liveSettings) any { return l.CPUBurst }, false},
	{daemonsettings.DiskCheckIntervalSeconds, `120`, "--disk-check-interval=2m0s", "120s", func(l liveSettings) any { return l.DiskCheckInterval }, 2 * time.Minute},
	{daemonsettings.SearchSkip, `["world"]`, "--search-skip=world", "world", func(l liveSettings) any { return l.SearchSkip }, []string{"world"}},
	{daemonsettings.PullTimeoutSeconds, `120`, "--pull-timeout=2m0s", "120s", func(l liveSettings) any { return l.PullTimeout }, 2 * time.Minute},
	{daemonsettings.PullMaxBytes, `1048576`, "--pull-max-bytes=1048576", "1048576", func(l liveSettings) any { return l.PullMaxBytes }, int64(1 << 20)},
}

// Every setting is in force without a restart, and without its value the node
// is back at its own.
//
// Task: TASK-0582 AC-01
func TestEachRemoteSettingAppliesLive(t *testing.T) {
	covered := []string{}
	for _, tc := range settingSamples {
		covered = append(covered, tc.field)
		t.Run(tc.field, func(t *testing.T) {
			h := newRemoteTest(t)
			before := tc.read(h.config())
			if reflect.DeepEqual(before, tc.want) {
				t.Fatal("the sample is the default")
			}
			h.want("change", h.deliver(`{"`+tc.field+`":`+tc.value+`}`), statusApplied)
			if got := tc.read(h.config()); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("in force %v, want %v", got, tc.want)
			}
			reported := h.rows()[tc.field]
			if reported.GetSource() != daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE || reported.GetValue() != tc.env {
				t.Errorf("reported %v, want %q of the panel", reported, tc.env)
			}
			// The value of the row is what the flag takes, with the same result.
			local := newRemoteTest(t, "--"+daemonsettings.Flag(tc.field)+"="+reported.GetValue())
			a, b := h.config(), local.config()
			a.Settings, b.Settings, a.StateDir, b.StateDir = nil, nil, "", ""
			if !reflect.DeepEqual(a, b) {
				t.Errorf("the panel's value and the flag differ:\n%+v\n%+v", a, b)
			}
			// It is in force after a restart, and nil again without a value.
			h.start(h.local, "v1.13", "node_a", 1)
			if got := tc.read(h.config()); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("after a restart %v, want %v", got, tc.want)
			}
			h.want("removed", h.deliver(`{}`), statusApplied)
			if got := tc.read(h.config()); !reflect.DeepEqual(got, before) {
				t.Errorf("without a value %v, want %v", got, before)
			}
			if got := h.rows()[tc.field].GetSource(); got != daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT {
				t.Errorf("reported source %v", got)
			}
		})
	}
	for _, name := range daemonsettings.Fields() {
		if !slices.Contains(covered, name) && !daemonsettings.RootOnly(name) { // TestProxiesAndExtraOriginsApplyLive
			t.Errorf("%s has no sample", name)
		}
	}
}

// The settings that only the panel has reach the data path with the next
// request, stay after a restart and end without a value.
//
// Task: TASK-0583 AC-01, AC-02
func TestProxiesAndExtraOriginsApplyLive(t *testing.T) {
	h := newRemoteTest(t)
	client := func(forwarded, cloudflare string) (got string) {
		handler := api.RealIP(proxyConfig{h.remoteSettings}, slog.New(slog.DiscardHandler), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			c, _ := clientip.FromContext(r.Context())
			got = c.Client.String()
		}))
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.2:4000"
		r.Header.Set(clientip.HeaderForwardedFor, forwarded)
		r.Header.Set(clientip.HeaderCFConnectingIP, cloudflare)
		handler.ServeHTTP(httptest.NewRecorder(), r)
		return got
	}
	origins, err := api.NewOriginSet("https://panel.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	origins.Extra = func() []string { return h.extraOrigins() }
	const edge = "173.245.48.5" // of Cloudflare
	check := func(what, wantClient, wantEdgeClient string, extra bool, rows ...string) {
		t.Helper()
		if a, b := client("198.51.100.7", "192.0.2.1"), client(edge, "192.0.2.1"); a != wantClient || b != wantEdgeClient {
			t.Errorf("%s: clients %s and %s, want %s and %s", what, a, b, wantClient, wantEdgeClient)
		}
		if got := origins.Allows("https://games.example.com"); got != extra || !origins.Allows("https://panel.example") {
			t.Errorf("%s: the extra origin is allowed: %t, want %t", what, got, extra)
		}
		reported := h.rows()
		for i, name := range []string{daemonsettings.TrustedProxies, daemonsettings.Edge, daemonsettings.ExtraOrigins} {
			source := daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT
			if len(rows) > 0 && rows[i] != "" && rows[i] != daemonsettings.EdgeNone {
				source = daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE
			}
			if got := reported[name]; got.GetValue() != rows[i] || got.GetSource() != source {
				t.Errorf("%s: %s is reported as %v, want %q from %v", what, name, got, rows[i], source)
			}
		}
	}
	check("nothing set", "10.0.0.2", "10.0.0.2", false, "", "none", "")
	h.want("proxies and origins", h.deliver(`{"trusted_proxies":["10.0.0.0/8","2001:db8::/32"],"extra_origins":["https://games.example.com","https://a.example.com"]}`), statusApplied)
	check("proxies and origins", "198.51.100.7", edge, true, "10.0.0.0/8,2001:db8::/32", "none", "https://games.example.com,https://a.example.com")
	h.want("Cloudflare", h.deliver(`{"trusted_proxies":["10.0.0.0/8"],"edge":"cloudflare","extra_origins":["https://games.example.com"]}`), statusApplied)
	check("Cloudflare", "198.51.100.7", "192.0.2.1", true, "10.0.0.0/8", "cloudflare", "https://games.example.com")
	h.start(h.local, "v1.13", "node_a", 1)
	check("after a restart", "198.51.100.7", "192.0.2.1", true, "10.0.0.0/8", "cloudflare", "https://games.example.com")
	h.want("invalid", h.deliver(`{"trusted_proxies":["0.0.0.0/0"],"extra_origins":["*"]}`), statusRejected, "trusted_proxies=daemon_setting_out_of_range", "extra_origins=daemon_setting_out_of_range")
	check("after invalid values", "198.51.100.7", "192.0.2.1", true, "10.0.0.0/8", "cloudflare", "https://games.example.com")
	h.want("removed", h.deliver(`{}`), statusApplied)
	check("removed", "10.0.0.2", "10.0.0.2", false, "", "none", "")
}

// What the values are for: containers, installers, pulls, the search, the disk
// check and the log.
//
// Task: TASK-0582 AC-01
func TestRemoteSettingsReachTheirConsumers(t *testing.T) {
	h := newRemoteTest(t)
	var last liveSettings
	h.onChange = func(l liveSettings) { last = l }
	h.want("change", h.deliver(`{"log_level":"error","log_max_size_mib":20,"log_max_file":5,"installer_memory_mib":2048,"timezone":"America/New_York","cpu_burst":false,
"disk_check_interval_seconds":120,"search_skip":[],"pull_timeout_seconds":120,"pull_max_bytes":1048576}`), statusApplied)
	if v := h.containerValues(); v.LogMaxSize != "20m" || v.LogMaxFile != 5 || v.Timezone != "America/New_York" {
		t.Errorf("containers get %+v", v)
	}
	if memory, zone := h.installer(); memory != 2<<30 || zone != "America/New_York" {
		t.Errorf("installers get %d, %s", memory, zone)
	}
	if timeout, size := h.pullLimits(); timeout != 2*time.Minute || size != 1<<20 {
		t.Errorf("pulls get %v, %d", timeout, size)
	}
	if h.cpuBurst() {
		t.Error("CPU burst is still on")
	}
	if skip := h.searchSkip(); skip == nil || len(skip) != 0 {
		t.Errorf("the search skips %v, want nothing", skip)
	}
	select {
	case <-h.interval:
	default:
		t.Error("the disk check keeps its interval")
	}
	if last.LogLevel != slog.LevelError || last.LogBytes != 100<<20 {
		t.Errorf("announced level %v and %d log bytes", last.LogLevel, last.LogBytes)
	}
}

// A setting that is set on the node wins: the panel's value is not applied,
// does not refuse the block and is reported.
//
// Task: TASK-0582 AC-01
func TestLocallySetSettingsAreLocked(t *testing.T) {
	for _, tc := range settingSamples {
		for source, start := range map[string]func(dir string) config.Config{
			"flag": func(dir string) config.Config { return daemonConfig(t, dir, nil, tc.arg) },
			"env": func(dir string) config.Config {
				return daemonConfig(t, dir, map[string]string{"HALVOD_" + strings.ToUpper(strings.ReplaceAll(daemonsettings.Flag(tc.field), "-", "_")): tc.env})
			},
		} {
			t.Run(tc.field+" by "+source, func(t *testing.T) {
				h := newRemoteTest(t)
				h.start(start(h.dir), "v1.13", "node_a", 1)
				s := &daemonv1.NodeSettings{SettingsRevision: 1, Daemon: block(parseSettings(t, otherValues))}
				h.revision = 1
				h.want("a block with every setting", h.send(s), statusApplied)
				if got := tc.read(h.config()); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("in force %v, want the local %v", got, tc.want)
				}
				if got := h.ignored(s.GetDaemon()); !slices.Equal(got, []string{tc.field}) {
					t.Errorf("reported as not applied: %v", got)
				}
				if !slices.Equal(h.locked, []string{tc.field}) {
					t.Errorf("locked %v", h.locked)
				}
				want := map[string]daemonv1.DaemonSettingSource{"flag": daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG, "env": daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV}[source]
				if got := h.rows()[tc.field]; got.GetSource() != want || got.GetValue() != tc.env {
					t.Errorf("reported %v, want %q from %v", got, tc.env, want)
				}
			})
		}
	}
}

// otherValues sets every setting the daemon knows to another value than
// settingSamples.
const otherValues = `{"listen":":9444","sftp_listen":":2223","log_level":"warn","log_max_size_mib":30,"log_max_file":6,"installer_memory_mib":512,"timezone":"UTC",
"cpu_burst":true,"disk_check_interval_seconds":300,"search_skip":["other"],"pull_timeout_seconds":300,"pull_max_bytes":2097152}`

// AC: SPEC-0014 AC-14
// Task: TASK-0582 AC-01
func TestNoRemoteSettingsLocksEverySetting(t *testing.T) {
	h := newRemoteTest(t, "--no-remote-settings")
	before := h.config()
	s := parseSettings(t, otherValues)
	s.TrustedProxies, s.Edge, s.ExtraOrigins = &[]string{"10.0.0.0/8"}, new(daemonsettings.EdgeCloudflare), &[]string{"https://games.example.com"}
	h.revision = 1
	h.want("a block with every setting", h.send(&daemonv1.NodeSettings{SettingsRevision: 1, Daemon: s.Proto()}), statusApplied)
	if !reflect.DeepEqual(h.config(), before) {
		t.Error("the values in force changed")
	}
	if got := h.ignored(s.Proto()); !slices.Equal(got, daemonsettings.Fields()) {
		t.Errorf("reported as not applied: %v", got)
	}
	report := h.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return nil, nil }, func(context.Context) *daemonv1.NodeRuntimeReport { return nodeRuntimeReport(true) })(t.Context())
	want := slices.Concat(lockedNodeSettings("v1.13"), daemonsettings.Fields())
	if !slices.Equal(report.GetLockedFields(), want) || len(want) != 35 {
		t.Errorf("locked %v, want %v", report.GetLockedFields(), want)
	}
}

// The message has no field for a setting that belongs to the node alone, and
// what a newer panel might send is ignored and reported.
//
// Task: TASK-0582
func TestLocalOnlySettingsInAMessage(t *testing.T) {
	h := newRemoteTest(t)
	h.want("a value of the panel", h.deliver(`{"log_max_file":5}`), statusApplied)
	message := (&daemonv1.DaemonSettings{}).ProtoReflect().Descriptor().Fields()
	flags := map[string]bool{}
	for _, name := range daemonsettings.Fields() {
		flags[daemonsettings.Flag(name)] = true
	}
	local := 0
	for number, s := range h.local.Settings {
		if flags[s.Flag] {
			continue
		}
		local++
		name := strings.ReplaceAll(s.Flag, "-", "_")
		t.Run(name, func(t *testing.T) {
			h.t = t
			if message.ByTextName(name) != nil {
				t.Fatal("the message has a field for it")
			}
			before := h.config()
			p := block(parseSettings(t, `{"log_max_file":5}`))
			p.ProtoReflect().SetUnknown(protowire.AppendString(protowire.AppendTag(nil, protowire.Number(100+number), protowire.BytesType), "/etc")) //nolint:gosec // a small number
			// It arrives like from a newer panel.
			raw, err := proto.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var arrived daemonv1.DaemonSettings
			if err := proto.Unmarshal(raw, &arrived); err != nil {
				t.Fatal(err)
			}
			h.revision++
			h.want("the block", h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: &arrived}), statusApplied)
			if !reflect.DeepEqual(h.config(), before) {
				t.Error("the values in force changed")
			}
			if got := h.ignored(&arrived); len(got) != 1 || !strings.HasPrefix(got[0], "unknown_") {
				t.Errorf("reported as not applied: %v", got)
			}
			if got := h.rows()[name]; got.GetSource() == daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE || got == nil {
				t.Errorf("reported %v", got)
			}
		})
	}
	if local < 30 {
		t.Errorf("only %d local settings", local)
	}
}

// What only the host can tell.
//
// Task: TASK-0582 AC-01
func TestRemoteSettingsAreCheckedAgainstTheHost(t *testing.T) {
	const elsewhere = "203.0.113.9"
	acme := func(challenge string) func(h *remoteTest) {
		return func(h *remoteTest) {
			h.local.TLSACMEDomain, h.local.TLSACMEChallenge, h.local.TLSACMEHTTPListen = "node.example.com", challenge, config.DefaultACMEHTTPListen
		}
	}
	for _, tc := range []struct {
		name, settings string
		args           []string
		prepare        func(h *remoteTest)
		access         []*daemonv1.ContainerAccess
		refused        []string
	}{
		{name: "more memory than the host has", settings: `{"installer_memory_mib":2048}`, prepare: func(h *remoteTest) { h.host.memory = 1 << 30 }, refused: []string{"installer_memory_mib=daemon_setting_out_of_range"}},
		{name: "as much memory as the host has", settings: `{"installer_memory_mib":1024}`, prepare: func(h *remoteTest) { h.host.memory = 1 << 30 }},
		{name: "unknown time zone", settings: `{"timezone":"Europe/Atlantis"}`, refused: []string{"timezone=daemon_timezone_unknown"}},
		{name: "address of another host", settings: `{"listen":"` + elsewhere + `:9443","sftp_listen":"` + elsewhere + `:2222"}`, refused: []string{"listen=daemon_address_unavailable", "sftp_listen=daemon_address_unavailable"}},
		{name: "port of an allocation", settings: `{"listen":":25565"}`, refused: []string{"listen=daemon_port_in_use"}},
		{name: "SFTP on the port of an allocation", settings: `{"sftp_listen":":25565"}`, refused: []string{"sftp_listen=daemon_port_in_use"}},
		{name: "both on one port", settings: `{"listen":":9443","sftp_listen":":9443"}`, refused: []string{"listen=daemon_port_in_use", "sftp_listen=daemon_port_in_use"}},
		{name: "port of the other listener", settings: `{"listen":":2022"}`, refused: []string{"listen=daemon_port_in_use"}},
		{name: "ports exchanged", settings: `{"listen":":2022","sftp_listen":":8443"}`, refused: []string{"listen=daemon_port_in_use", "sftp_listen=daemon_port_in_use"}},
		{name: "port of a database host", settings: `{"listen":":3306"}`, access: []*daemonv1.ContainerAccess{{Address: "203.0.113.5", Port: 3306}}, refused: []string{"listen=daemon_port_in_use"}},
		{name: "port of the panel on this host", settings: `{"listen":":443"}`, prepare: func(h *remoteTest) {
			h.host.panel = func() ([]netip.Addr, uint16) { return []netip.Addr{netip.MustParseAddr("203.0.113.5")}, 443 }
		}, refused: []string{"listen=daemon_port_in_use"}},
		{name: "port of a panel elsewhere", settings: `{"listen":":443"}`, prepare: func(h *remoteTest) {
			h.host.panel = func() ([]netip.Addr, uint16) { return []netip.Addr{netip.MustParseAddr(elsewhere)}, 443 }
		}},
		{name: "port of another program", settings: `{"listen":":9443"}`, prepare: func(h *remoteTest) { h.net.refuse(":9443", syscall.EADDRINUSE) }, refused: []string{"listen=daemon_port_in_use"}},
		{name: "address that is gone", settings: `{"sftp_listen":"203.0.113.5:2222"}`, prepare: func(h *remoteTest) { h.net.refuse("203.0.113.5:2222", syscall.EADDRNOTAVAIL) }, refused: []string{"sftp_listen=daemon_address_unavailable"}},
		{name: "another error", settings: `{"listen":":80"}`, prepare: func(h *remoteTest) { h.net.refuse(":80", syscall.EACCES) }, refused: []string{"listen=internal"}},
		{name: "certificate on port 443", settings: `{"listen":":9443"}`, prepare: acme(config.ChallengeTLSALPN01), refused: []string{"listen=daemon_setting_out_of_range"}},
		{name: "certificate over HTTP", settings: `{"listen":":443"}`, prepare: acme(config.ChallengeHTTP01)},
		{name: "port of the certificate order", settings: `{"listen":":80","sftp_listen":":2222"}`, prepare: acme(config.ChallengeHTTP01), refused: []string{"listen=daemon_port_in_use"}},
		{name: "port of the certificate order for SFTP", settings: `{"sftp_listen":":80"}`, prepare: acme(config.ChallengeHTTP01), refused: []string{"sftp_listen=daemon_port_in_use"}},
		{name: "port 80 without an order over HTTP", settings: `{"sftp_listen":":80"}`, prepare: acme(config.ChallengeTLSALPN01)},
		{name: "cleartext outside of loopback", settings: `{"listen":":9443"}`, prepare: func(h *remoteTest) { h.local.Dev = true }, refused: []string{"listen=daemon_address_unavailable"}},
		{name: "one bad value refuses all", settings: `{"listen":":9443","log_max_file":5,"timezone":"Europe/Atlantis"}`, refused: []string{"timezone=daemon_timezone_unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRemoteTest(t, tc.args...)
			h.host.hasAddress = func(a netip.Addr) (bool, error) { return a != netip.MustParseAddr(elsewhere), nil }
			h.host.allocated = func(context.Context) ([]uint16, error) { return []uint16{25565}, nil }
			if tc.prepare != nil {
				tc.prepare(h)
			}
			before := h.config()
			h.revision++
			got := h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(t, tc.settings)), ContainerAccess: tc.access})
			if tc.refused == nil {
				h.want("change", got, statusApplied)
				return
			}
			h.want("change", got, statusRejected, tc.refused...)
			if !reflect.DeepEqual(h.config(), before) {
				t.Error("a refused block changed the values in force")
			}
			h.wantOpen("refused", ":2022", ":8443")
			if got := h.ownPorts(); !slices.Equal(got, []uint16{8443, 2022}) {
				t.Errorf("own ports %v", got)
			}
			if h.reports.Load() == 0 {
				t.Error("the refusal was not reported")
			}
			// The same revision is not tried again, the next one is.
			h.net.allow()
			h.want("again", h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(t, tc.settings)), ContainerAccess: tc.access}), statusRejected, tc.refused...)
			h.want("corrected", h.deliver(`{"log_max_file":4}`), statusApplied)
		})
	}
}

// While a new port is checked, no server gets it.
//
// Task: TASK-0582 AC-02
func TestNewPortsAreReservedDuringTheCheck(t *testing.T) {
	h := newRemoteTest(t)
	h.host.allocated = func(context.Context) ([]uint16, error) {
		if got := h.ownPorts(); !slices.Contains(got, 9443) || !slices.Contains(got, 8443) {
			t.Errorf("own ports %v while the allocations are read", got)
		}
		return nil, nil
	}
	h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
}

// A change of a listener keeps the previous address for 10 minutes and tells
// the panel the new port with a new Hello.
//
// Task: TASK-0582 AC-02
func TestListenerMovesWithAnOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go h.run(ctx)
		h.link()
		console, sftp := h.session(h.data, ":8443"), h.session(h.sftp, ":2022")
		h.want("change", h.deliver(`{"listen":":9443","sftp_listen":""}`), statusApplied)
		h.wantOpen("after the change", ":2022", ":8443", ":9443")
		if got := h.ownPorts(); !slices.Equal(got, []uint16{8443, 9443, 2022}) {
			t.Errorf("own ports %v", got)
		}
		synctest.Wait()
		if h.hellos.Load() != 1 {
			t.Fatalf("%d new Hellos, want 1", h.hellos.Load())
		}
		h.disconnected()
		hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{}, Sftp: &daemonv1.SftpInfo{}}
		h.announce(hello)
		if hello.GetSystem().GetApiPort() != 9443 || hello.Sftp != nil {
			t.Errorf("Hello has %v", hello)
		}
		h.connected()
		// The Hello delivers the same block again.
		h.want("the same block", h.deliver(`{"listen":":9443","sftp_listen":""}`), statusApplied)
		synctest.Sleep(listenerOverlap - time.Second)
		h.wantOpen("before the overlap ends", ":2022", ":8443", ":9443")
		late := h.session(h.sftp, ":2022")
		for name, alive := range map[string]func() bool{"console": console, "SFTP": sftp, "late SFTP": late} {
			if !alive() {
				t.Errorf("the change ended a %s session", name)
			}
		}
		synctest.Sleep(time.Second)
		h.wantOpen("after the overlap", ":9443")
		// A session does not need the address it came in on. SFTP is off now.
		if !console() || sftp() || late() {
			t.Errorf("console %t, SFTP %t and %t", console(), sftp(), late())
		}
		if got := h.ownPorts(); !slices.Equal(got, []uint16{9443}) || h.hellos.Load() != 1 {
			t.Errorf("own ports %v and %d new Hellos", got, h.hellos.Load())
		}
	})
}

// session opens a connection to a service. The result reports whether both ends
// still reach each other.
func (h *remoteTest) session(s *service, address string) (alive func() bool) {
	h.t.Helper()
	client := h.dialTo(s, address)
	return func() bool {
		sent := make(chan error, 1)
		go func() {
			_, err := client.server.Write([]byte("x"))
			sent <- err
		}()
		_, err := io.ReadFull(client, make([]byte, 1))
		return errors.Join(err, <-sent) == nil
	}
}

type testConn struct {
	net.Conn
	server net.Conn
}

// dialTo connects through the listener of a service.
func (h *remoteTest) dialTo(s *service, address string) testConn {
	h.t.Helper()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := s.listener.Accept()
		accepted <- c
	}()
	c, err := h.net.dial(address)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = c.Close() })
	return testConn{Conn: c, server: <-accepted}
}

// SFTP that comes back within the overlap keeps its sessions, and a rollback to
// a node without SFTP ends those of the change.
//
// Task: TASK-0582 AC-02
func TestSessionsWhenSFTPGoesOnAndOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.runs()
		h.link()
		session := h.session(h.sftp, ":2022")
		h.want("off", h.deliver(`{"sftp_listen":""}`), statusApplied)
		h.link()
		synctest.Sleep(time.Minute)
		h.want("on", h.deliver(`{"sftp_listen":":2223"}`), statusApplied)
		h.link()
		synctest.Sleep(listenerOverlap)
		h.wantOpen("on", ":2223", ":8443")
		if !session() {
			t.Error("the session ended while SFTP is on")
		}
		h.want("off again", h.deliver(`{"sftp_listen":""}`), statusApplied)
		h.link()
		synctest.Sleep(listenerOverlap)
		if session() {
			t.Error("the session goes on without SFTP")
		}

		h.want("on for a moment", h.deliver(`{"sftp_listen":":2224"}`), statusApplied)
		session = h.session(h.sftp, ":2224")
		if !session() {
			t.Error("SFTP that is on again takes no session")
		}
		h.disconnected()
		synctest.Sleep(linkReturn)
		h.wantOpen("rolled back", ":8443")
		if session() {
			t.Error("the rollback left a session")
		}
	})
}

// At most 8 previous addresses of both listeners stay open.
//
// Task: TASK-0582 AC-02
func TestPreviousListenersAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		for i := range 6 {
			synctest.Sleep(time.Second)
			port := string(rune('0' + i))
			h.want("change", h.deliver(`{"listen":":944`+port+`","sftp_listen":":222`+port+`"}`), statusApplied)
		}
		// 12 changes: the 4 oldest are closed.
		h.wantOpen("after 6 changes of both", ":2221", ":2222", ":2223", ":2224", ":2225", ":9441", ":9442", ":9443", ":9444", ":9445")
	})
}

// The new address of a port the daemon has itself, and back while it is open.
//
// Task: TASK-0582 AC-02
func TestListenerKeepsItsPort(t *testing.T) {
	h := newRemoteTest(t)
	h.want("one address", h.deliver(`{"listen":"203.0.113.5:8443"}`), statusApplied)
	h.wantOpen("one address", "203.0.113.5:8443", ":2022")
	h.net.refuse(":8443", syscall.EACCES)
	h.want("all addresses", h.deliver(`{}`), statusRejected, "listen=internal")
	h.wantOpen("not all addresses", "203.0.113.5:8443", ":2022")
	if !h.session(h.data, "203.0.113.5:8443")() {
		t.Fatal("the listener takes no connection")
	}
	// Now its own socket has to make way before the bind fails.
	h.net.refuse(":8443", syscall.EADDRINUSE)
	h.want("all addresses, a port in use", h.deliver(`{}`), statusRejected, "listen=daemon_port_in_use")
	h.wantOpen("restored", "203.0.113.5:8443", ":2022")
	if !h.session(h.data, "203.0.113.5:8443")() {
		t.Fatal("the restored listener takes no connection")
	}
	h.net.allow()
	h.want("another port", h.deliver(`{"listen":":9443"}`), statusApplied)
	h.want("back", h.deliver(`{"listen":"203.0.113.5:8443"}`), statusApplied)
	h.wantOpen("back", "203.0.113.5:8443", ":2022", ":9443")
}

// A change that fails halfway leaves both listeners as they were.
//
// Task: TASK-0582 AC-02
func TestAFailedChangeLeavesTheListeners(t *testing.T) {
	const both = `{"listen":":9443","sftp_listen":":2222"}`
	var unblock func()
	failed := func(h *remoteTest, message string) {
		h.revision++
		if err := h.apply(h.t.Context(), &daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(h.t, both))}, false); err == nil {
			h.t.Fatal(message)
		}
		// The panel keeps the change as pending.
		h.want("no answer", h.answer(h.revision), daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED)
	}
	for name, tc := range map[string]struct {
		fail  func(h *remoteTest)
		clear func(h *remoteTest)
		check func(h *remoteTest)
	}{
		"the second bind": {
			fail:  func(h *remoteTest) { h.net.refuse(":2222", syscall.EADDRINUSE) },
			clear: func(h *remoteTest) { h.net.allow() },
			check: func(h *remoteTest) {
				h.want("refused", h.deliver(both), statusRejected, "sftp_listen=daemon_port_in_use")
			},
		},
		"the state file": {
			fail:  func(h *remoteTest) { unblock = h.blockState() },
			clear: func(*remoteTest) { unblock() },
			check: func(h *remoteTest) { failed(h, "a change that is not stored is no change") },
		},
		"the check of the host": {
			fail: func(h *remoteTest) {
				h.host.allocated = func(context.Context) ([]uint16, error) { return nil, errors.New("not readable") }
			},
			clear: func(h *remoteTest) {
				h.host.allocated = func(context.Context) ([]uint16, error) { return nil, nil }
			},
			check: func(h *remoteTest) { failed(h, "a change that is not checked is no change") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRemoteTest(t)
			tc.fail(h)
			tc.check(h)
			h.wantOpen("after the failure", ":2022", ":8443")
			if got := h.ownPorts(); !slices.Equal(got, []uint16{8443, 2022}) || h.config().Listen != ":8443" {
				t.Errorf("own ports %v, in force %s", got, h.config().Listen)
			}
			tc.clear(h)
			h.want("tried again", h.deliver(both), statusApplied)
			h.wantOpen("tried again", ":2022", ":2222", ":8443", ":9443")
		})
	}
}

// A listener that cannot be put back ends the daemon; systemd starts it again.
//
// Task: TASK-0582 AC-02
func TestLostListenerEndsTheDaemon(t *testing.T) {
	for name, tc := range map[string]struct {
		bound  bool // the new address can be bound
		change func(h *remoteTest)
	}{
		"the bind fails": {change: func(h *remoteTest) {
			h.want("change", h.deliver(`{"listen":"203.0.113.5:8443"}`), statusRejected, "listen=daemon_port_in_use")
		}},
		"the change cannot be stored": {bound: true, change: func(h *remoteTest) {
			h.blockState()
			h.revision++
			if err := h.apply(t.Context(), &daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(t, `{"listen":"203.0.113.5:8443"}`))}, false); !errors.Is(err, errListenerLost) {
				t.Errorf("change: %v", err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRemoteTest(t)
			h.data.listen = func(ctx context.Context, network, address string) (net.Listener, error) {
				if address != "203.0.113.5:8443" {
					return h.net.listen(ctx, network, address)
				}
				l, err := h.net.listen(ctx, network, address)
				h.net.refuse(":8443", syscall.EADDRINUSE) // another program was faster
				if err == nil && !tc.bound {
					_ = l.Close()
					_, err = h.net.listen(ctx, network, ":8443")
				}
				return l, err
			}
			tc.change(h)
			select {
			case err := <-h.lost:
				if !errors.Is(err, errListenerLost) {
					t.Fatal(err)
				}
			default:
				t.Fatal("the daemon keeps running without a listener")
			}
		})
	}
}

// When the NodeLink stays away for 5 minutes after a change, the previous
// values are in force again, and the same block is not applied a second time.
//
// Task: TASK-0582 AC-02
func TestChangeWithoutTheLinkIsRolledBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go h.run(ctx)
		h.link()
		const bad = `{"listen":":9443","log_max_file":5}`
		h.want("change", h.deliver(bad), statusApplied)
		synctest.Wait()
		h.disconnected() // for the new Hello, which never succeeds
		synctest.Sleep(linkReturn - time.Second)
		if h.config().LogMaxFile != 5 {
			t.Fatal("rolled back too early")
		}
		synctest.Sleep(time.Second)
		h.want("after 5 minutes", h.answer(h.revision), statusRolledBack)
		h.wantOpen("rolled back", ":2022", ":8443")
		if c := h.config(); c.LogMaxFile != 3 || c.Listen != ":8443" {
			t.Errorf("in force %s and %d files", c.Listen, c.LogMaxFile)
		}
		// The next Hello has the port again and needs no second one.
		hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{}}
		h.announce(hello)
		hellos := h.hellos.Load()
		h.want("the same block with a new revision", h.deliver(bad), statusRolledBack)
		h.connected()
		synctest.Wait()
		if hello.GetSystem().GetApiPort() != 8443 || hello.GetSftp().GetPort() != 2022 || h.hellos.Load() != hellos {
			t.Errorf("Hello %v, %d more", hello, h.hellos.Load()-hellos)
		}
		h.start(h.local, "v1.13", "node_a", 1)
		h.want("the same block after a restart", h.deliver(bad), statusRolledBack)
		h.want("another block", h.deliver(`{"log_max_file":6}`), statusApplied)
		h.want("the earlier block again", h.deliver(bad), statusApplied)
	})
}

// Only a Hello from after a change confirms it. The daemon asks for one with
// every change.
//
// Task: TASK-0582 AC-02
func TestReturningLinkConfirmsAChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.runs()
		h.link()
		h.want("change", h.deliver(`{"log_max_file":5}`), statusApplied)
		synctest.Wait()
		if h.hellos.Load() != 1 {
			t.Fatalf("%d new Hellos, want 1", h.hellos.Load())
		}
		synctest.Sleep(linkReturn - time.Second)
		h.disconnected() // it has 5 minutes from here
		synctest.Sleep(linkReturn - time.Second)
		h.link()
		h.disconnected()
		synctest.Sleep(time.Hour)
		if h.answer(h.revision).GetStatus() != statusApplied || h.config().LogMaxFile != 5 || h.state.Previous != nil {
			t.Fatalf("a confirmed change was taken back: %+v", h.state)
		}
		h.link()
		h.want("the next change", h.deliver(`{"log_max_file":6}`), statusApplied)
		synctest.Sleep(linkReturn)
		h.want("the session from before the change", h.answer(h.revision), statusRolledBack)
		if h.config().LogMaxFile != 5 {
			t.Fatalf("%d files", h.config().LogMaxFile)
		}
	})
}

// A change in the answer to a Hello is not confirmed by the session of that
// Hello: the panel did not hear of the values yet.
//
// Task: TASK-0582 AC-02
func TestAChangeInTheAnswerToAHelloNeedsAnotherOne(t *testing.T) {
	for name, returns := range map[string]bool{"the next Hello succeeds": true, "the next Hello fails": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newRemoteTest(t)
				h.runs()
				h.announce(&daemonv1.HelloRequest{})
				h.want("in the answer", h.deliver(`{"listen":":9443"}`), statusApplied)
				h.connected()
				synctest.Wait()
				if h.hellos.Load() != 1 || h.state.Previous == nil {
					t.Fatalf("%d new Hellos, confirmed %t", h.hellos.Load(), h.state.Previous == nil)
				}
				h.disconnected()
				want := statusRolledBack
				if returns {
					want = statusApplied
					h.link()
					h.want("the same block", h.deliver(`{"listen":":9443"}`), statusApplied)
					h.disconnected()
				}
				synctest.Sleep(time.Hour)
				h.want("an hour later", h.answer(h.revision), want)
				if h.hellos.Load() != 1 {
					t.Errorf("%d new Hellos", h.hellos.Load())
				}
			})
		})
	}
}

// Task: TASK-0582 AC-02
func TestUnconfirmedChangeSurvivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
		h.start(h.local, "v1.13", "node_a", 1)
		h.wantOpen("after the restart", ":2022", ":9443")
		// No server gets the port a rollback needs.
		if got := h.ownPorts(); !slices.Equal(got, []uint16{9443, 2022, 8443}) {
			t.Errorf("own ports %v", got)
		}
		h.runs()
		synctest.Sleep(linkReturn)
		h.want("without a link", h.answer(h.revision), statusRolledBack)
		h.wantOpen("rolled back", ":2022", ":8443")
		if got := h.ownPorts(); !slices.Equal(got, []uint16{8443, 2022}) {
			t.Errorf("own ports %v after the rollback", got)
		}

		h.want("another change", h.deliver(`{"listen":":9444"}`), statusApplied)
		h.start(h.local, "v1.13", "node_a", 1)
		h.link()
		if got := h.ownPorts(); !slices.Equal(got, []uint16{9444, 2022}) {
			t.Errorf("own ports %v with the link", got)
		}
	})
}

// A rollback whose previous address is taken meanwhile keeps the change: the
// NodeLink does not need a listener.
//
// Task: TASK-0582 AC-02
func TestRollbackWithoutThePreviousAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.want("change", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
		h.start(h.local, "v1.13", "node_a", 1)
		h.net.refuse(":8443", syscall.EADDRINUSE)
		h.runs()
		synctest.Sleep(linkReturn)
		h.want("without a link", h.answer(h.revision), statusApplied)
		h.wantOpen("without a link", ":2022", ":9443")
		if h.config().LogMaxFile != 5 || h.state.RolledBack != nil || h.state.Previous != nil {
			t.Errorf("half of a rollback: %+v", h.state)
		}
		h.net.allow()
		h.link()
		h.want("the same block", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
	})
}

// A daemon that cannot open an address at its start runs without it. It opens
// no other one, which could be reachable for more than the admin chose, tells
// the panel and the doctor, and tries again until the address is there.
//
// Task: TASK-0582 AC-02
func TestStartWithoutAnAddress(t *testing.T) {
	const private = `{"listen":"10.0.0.5:8443","sftp_listen":"","log_max_file":5}`
	for name, tc := range map[string]struct {
		settings, field, address string
		code                     string
		err                      error
		open                     []string // the other listener
	}{
		"the only listener":   {private, "listen", "10.0.0.5:8443", "daemon_address_unavailable", syscall.EADDRNOTAVAIL, nil},
		"the data path":       {`{"listen":"10.0.0.5:8443","log_max_file":5}`, "listen", "10.0.0.5:8443", "daemon_port_in_use", syscall.EADDRINUSE, []string{":2022"}},
		"SFTP":                {`{"sftp_listen":"10.0.0.5:2222","log_max_file":5}`, "sftp_listen", "10.0.0.5:2222", "daemon_address_unavailable", syscall.EADDRNOTAVAIL, []string{":8443"}},
		"the default address": {`{"log_max_file":5}`, "listen", ":8443", "internal", syscall.EACCES, []string{":2022"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newRemoteTest(t)
				h.want("change", h.deliver(tc.settings), statusApplied)
				h.link()
				hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{}}
				h.announce(hello)

				h.net.refuse(tc.address, tc.err)
				h.logs.Reset()
				var binds atomic.Int32
				h.start(h.local, "v1.13", "node_a", 1)
				listen := h.data.listen
				h.data.listen = func(ctx context.Context, network, address string) (net.Listener, error) {
					binds.Add(1)
					return listen(ctx, network, address)
				}
				h.sftp.listen = h.data.listen
				h.runs()
				synctest.Sleep(time.Hour)
				h.wantOpen("after an hour", tc.open...)
				h.want("after an hour", h.answer(h.revision), statusRejected, tc.field+"="+tc.code)
				if h.config().LogMaxFile != 5 {
					t.Error("the other settings are not in force")
				}
				if n := binds.Load(); n < 50 || n > 70 {
					t.Errorf("%d more tries in an hour", n)
				}
				if n := strings.Count(h.logs.String(), "cannot be opened"); n != 1 {
					t.Errorf("logged %d times:\n%s", n, h.logs.String())
				}
				if got := remoteSettingsCheck("v1.13", h.local, doctor.Check{Status: doctor.OK}); got.Status != doctor.Failed || !strings.Contains(got.Detail, "not open: "+tc.field+" ("+tc.code+")") {
					t.Errorf("doctor %+v", got)
				}
				// The panel and the servers know the ports as before.
				again := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{}}
				h.announce(again)
				if !proto.Equal(again, hello) {
					t.Errorf("Hello %v, before %v", again, hello)
				}
				if got := h.ownPorts(); !slices.Contains(got, listenPort(tc.address)) || len(got) != len(tc.open)+1 {
					t.Errorf("own ports %v", got)
				}
				h.link()
				reports, hellos := h.reports.Load(), h.hellos.Load()
				h.net.allow()
				synctest.Sleep(retryMost)
				h.want("the address is back", h.answer(h.revision), statusApplied)
				h.wantOpen("the address is back", slices.Sorted(slices.Values(append(slices.Clone(tc.open), tc.address)))...)
				if h.reports.Load() != reports+1 || h.hellos.Load() != hellos {
					t.Errorf("%d reports, %d Hellos", h.reports.Load()-reports, h.hellos.Load()-hellos)
				}
				if got := remoteSettingsCheck("v1.13", h.local, doctor.Check{Status: doctor.OK}); got.Status != doctor.OK {
					t.Errorf("doctor %+v", got)
				}
				tries := binds.Load()
				synctest.Sleep(time.Hour)
				if binds.Load() != tries {
					t.Error("it still tries")
				}
			})
		})
	}
}

// While a listener is not open, the panel can change everything else, move the
// listener and have it tried at once.
//
// Task: TASK-0582 AC-02
func TestChangesWhileAListenerIsNotOpen(t *testing.T) {
	const missing = "listen=daemon_address_unavailable"
	h := newRemoteTest(t)
	h.want("change", h.deliver(`{"listen":"10.0.0.5:8443"}`), statusApplied)
	h.link()
	h.net.refuse("10.0.0.5:8443", syscall.EADDRNOTAVAIL)
	h.start(h.local, "v1.13", "node_a", 1)
	h.host.hasAddress = func(netip.Addr) (bool, error) { return false, nil }
	h.want("the same block", h.deliver(`{"listen":"10.0.0.5:8443"}`), statusRejected, missing)
	h.want("another setting", h.deliver(`{"listen":"10.0.0.5:8443","log_max_file":5}`), statusRejected, missing)
	if h.config().LogMaxFile != 5 {
		t.Error("the other setting is not in force")
	}
	h.want("a bad value", h.deliver(`{"listen":"10.0.0.5:8443","pull_max_bytes":1}`), statusRejected, "pull_max_bytes=daemon_setting_out_of_range", missing)
	h.want("SFTP moves", h.deliver(`{"listen":"10.0.0.5:8443","log_max_file":5,"sftp_listen":":2222"}`), statusRejected, missing)
	h.wantOpen("SFTP moves", ":2022", ":2222")
	h.want("the listener moves", h.deliver(`{"listen":":9443"}`), statusApplied)
	h.wantOpen("the listener moves", ":2022", ":2222", ":9443")
	if h.data.missing != "" || h.onDisk().Failed != nil {
		t.Errorf("still missing %q, %v", h.data.missing, h.onDisk().Failed)
	}

	h.want("the address again", h.deliver(`{"listen":"10.0.0.5:8443"}`), statusRejected, missing)
	h.host.hasAddress = func(netip.Addr) (bool, error) { return true, nil }
	h.net.allow()
	h.want("it is there", h.deliver(`{"listen":"10.0.0.5:8443"}`), statusApplied)
	h.link()
	h.net.refuse("10.0.0.5:8443", syscall.EADDRNOTAVAIL)
	h.start(h.local, "v1.13", "node_a", 1)
	h.net.allow()
	h.want("the panel sends the block again", h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(t, `{"listen":"10.0.0.5:8443"}`))}), statusApplied)
	h.wantOpen("the panel sends the block again", "10.0.0.5:8443", ":2022")
}

// Before the panel set up a node, its operator starts it and has to see that a
// listener fails.
//
// Task: TASK-0582 AC-02
func TestFirstStartNeedsItsListeners(t *testing.T) {
	h := newRemoteTest(t)
	h.net.refuse(":2022", syscall.EADDRINUSE)
	h.close()
	r := newRemoteSettings(h.local, "v1.13", "node_b", store.Enrollment{Epoch: 1}, slog.New(slog.DiscardHandler))
	r.data.listen, r.sftp.listen = h.net.listen, h.net.listen
	if err := r.open(t.Context()); !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "SFTP listener") {
		t.Errorf("a start without a free port: %v", err)
	}
	h.wantOpen("after the failure")
}

// The address of a change nobody confirmed yet is as good as another one: the
// start does not fall back to the one before it, the rollback does.
//
// Task: TASK-0582 AC-02
func TestStartWithoutTheAddressOfAnUnconfirmedChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.want("first change", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
		h.link()
		h.disconnected()
		h.want("second change", h.deliver(`{"listen":":9444","log_max_file":6}`), statusApplied)
		h.net.refuse(":9444", syscall.EADDRINUSE)
		h.start(h.local, "v1.13", "node_a", 1)
		h.wantOpen("after the start", ":2022")
		h.want("after the start", h.answer(h.revision), statusRejected, "listen=daemon_port_in_use")
		h.runs()
		synctest.Sleep(linkReturn)
		h.want("without the link", h.answer(h.revision), statusRolledBack)
		h.wantOpen("without the link", ":2022", ":9443")
		if h.config().LogMaxFile != 5 || h.onDisk().Failed != nil {
			t.Errorf("%d files, failed %v", h.config().LogMaxFile, h.onDisk().Failed)
		}
	})
}

// The answer after a rollback names no field of the block, also when a listener
// that the change did not touch is not open (node_link.proto).
//
// Task: TASK-0582 AC-02
func TestRollbackWhileAListenerIsNotOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.want("first change", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
		h.link()
		h.net.refuse(":9443", syscall.EADDRNOTAVAIL)
		h.start(h.local, "v1.13", "node_a", 1)
		h.want("second change", h.deliver(`{"listen":":9443","log_max_file":6}`), statusRejected, "listen=daemon_address_unavailable")
		if h.config().LogMaxFile != 6 {
			t.Errorf("%d files: the listener held the change back", h.config().LogMaxFile)
		}
		h.runs()
		synctest.Sleep(linkReturn)
		h.want("without the link", h.answer(h.revision), statusRolledBack)
		h.wantOpen("without the link", ":2022")
		if h.config().LogMaxFile != 5 || h.onDisk().Failed == nil {
			t.Errorf("%d files, failed %v", h.config().LogMaxFile, h.onDisk().Failed)
		}
		h.net.allow()
		synctest.Sleep(retryMost)
		h.wantOpen("the address is back", ":2022", ":9443")
		h.want("the address is back", h.answer(h.revision), statusRolledBack)
	})
}

// After a damaged state file nobody knows which addresses the admin chose. The
// daemon opens those that are set on the node and waits with the others until
// the panel sends its settings.
//
// Task: TASK-0582 AC-02
func TestDamagedStateWaitsForThePanel(t *testing.T) {
	const private = `{"listen":"10.0.0.5:8443","sftp_listen":"","log_max_file":5}`
	for name, raw := range map[string]string{"empty": "", "cut off": `{"node":"node_a","epoch":1,"applied":{"listen":"10.0`, "out of bounds": `{"node":"node_a","epoch":1,"applied":{"log_max_file":99}}`} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				damaged := func(args ...string) *remoteTest {
					h := newRemoteTest(t)
					h.want("change", h.deliver(private), statusApplied)
					h.link()
					if err := os.WriteFile(filepath.Join(h.dir, remoteStateFile), []byte(raw), 0o600); err != nil {
						t.Fatal(err)
					}
					h.start(daemonConfig(t, h.dir, nil, args...), "v1.13", "node_a", 1)
					h.hellos.Store(0)
					h.runs()
					synctest.Sleep(time.Hour)
					return h
				}
				h := damaged()
				h.wantOpen("without the panel")
				if h.answer(h.revision).GetStatus() != daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED || h.config().LogMaxFile != 3 {
					t.Errorf("answer %v, %d files", h.answer(h.revision), h.config().LogMaxFile)
				}
				if got := remoteSettingsCheck("v1.13", h.local, doctor.Check{Status: doctor.OK}); got.Status != doctor.Warning || !strings.Contains(got.Detail, "stays closed") {
					t.Errorf("doctor %+v", got)
				}
				hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{}}
				h.announce(hello)
				if hello.GetSystem().GetApiPort() != 8443 { // the panel refuses a Hello without one
					t.Errorf("Hello %v", hello)
				}
				h.want("in the answer to the Hello", h.deliver(private), statusApplied)
				h.connected()
				synctest.Wait()
				h.wantOpen("with the settings", "10.0.0.5:8443")
				if h.config().LogMaxFile != 5 || h.hellos.Load() != 1 || h.onDisk().Waiting {
					t.Errorf("%d files, %d new Hellos, on the disk %+v", h.config().LogMaxFile, h.hellos.Load(), h.onDisk())
				}
				h.disconnected()
				synctest.Sleep(time.Hour)
				h.wantOpen("there is nothing to go back to", "10.0.0.5:8443")

				// A panel that does not know the settings leaves them to the node.
				// Until the first Hello tells that it is such a panel, they can
				// still come.
				h = damaged()
				h.revision++
				noBlock := &daemonv1.NodeSettings{SettingsRevision: h.revision}
				for _, contract := range []string{"", "v1.13"} {
					h.contract = func() string { return contract }
					h.want("no block, version "+contract, h.send(noBlock), daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED)
					h.wantOpen("no block, version " + contract)
				}
				h.contract = func() string { return "v1.12" }
				h.want("no block", h.send(noBlock), statusApplied)
				h.wantOpen("no block", ":2022", ":8443")

				// The address of the panel comes up later than the NodeLink.
				h = damaged()
				h.net.refuse("10.0.0.5:8443", syscall.EADDRNOTAVAIL)
				h.host.hasAddress = func(netip.Addr) (bool, error) { return false, nil }
				h.want("no address yet", h.deliver(private), statusRejected, "listen=daemon_address_unavailable")
				h.wantOpen("no address yet")
				h.net.allow()
				synctest.Sleep(retryMost)
				h.want("the address is there", h.answer(h.revision), statusApplied)
				h.wantOpen("the address is there", "10.0.0.5:8443")

				// Settings this node refuses do not open anything, also after the
				// next start.
				h = damaged()
				h.want("refused", h.deliver(`{"listen":":9443","log_max_file":99}`), statusRejected, "log_max_file=daemon_setting_out_of_range")
				h.wantOpen("refused")
				h.start(h.local, "v1.13", "node_a", 1)
				h.wantOpen("refused, after a restart")
				h.want("the same revision", h.send(&daemonv1.NodeSettings{SettingsRevision: h.revision, Daemon: block(parseSettings(t, private))}), statusApplied)
				h.wantOpen("corrected", "10.0.0.5:8443")

				h = damaged("--sftp-listen=:2222")
				h.wantOpen("SFTP is set on the node", ":2222")
				h.want("the other one from the panel", h.deliver(`{"listen":"10.0.0.5:8443"}`), statusApplied)
				h.wantOpen("the other one from the panel", "10.0.0.5:8443", ":2222")
				h = damaged("--no-remote-settings")
				h.wantOpen("all are set on the node", ":2022", ":8443")
			})
		})
	}
}

// What the daemon did is in force also while it cannot be stored. It tries
// again with a growing wait and warns once.
//
// Task: TASK-0582 AC-02
func TestAStateThatCannotBeStored(t *testing.T) {
	const change = `{"listen":":9443","log_max_file":5}`
	for name, tc := range map[string]struct {
		do     func(h *remoteTest) // after the change, while nothing can be stored
		status daemonv1.NodeSettingsStatus
		open   []string
	}{
		"the confirmation": {func(h *remoteTest) { h.link() }, statusApplied, []string{":2022", ":9443"}},
		"the rollback":     {func(*remoteTest) { synctest.Sleep(linkReturn) }, statusRolledBack, []string{":2022", ":8443"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newRemoteTest(t)
				h.runs()
				h.want("change", h.deliver(change), statusApplied)
				unblock := h.blockState()
				tc.do(h)
				synctest.Sleep(listenerOverlap)
				check := func(what string) {
					t.Helper()
					h.want(what, h.answer(h.revision), tc.status)
					h.wantOpen(what, tc.open...)
					if h.state.Previous != nil {
						t.Errorf("%s: not confirmed", what)
					}
				}
				check("not stored")
				if n := strings.Count(h.logs.String(), "not stored"); n != 1 {
					t.Errorf("%d warnings:\n%s", n, h.logs.String())
				}
				var last time.Duration
				for range 10 {
					next := h.tick(t.Context())
					wait := time.Until(next)
					if wait <= 0 || wait > retryMost {
						t.Fatalf("the next try is in %v", wait)
					}
					last = wait
					synctest.Sleep(wait)
				}
				if last < retryMost/2 {
					t.Errorf("the wait is still %v", last)
				}
				unblock()
				synctest.Sleep(retryMost)
				check("stored")
				if got := h.onDisk(); !reflect.DeepEqual(got, h.state) {
					t.Errorf("on the disk %+v, in force %+v", got, h.state)
				}
				if next := h.tick(t.Context()); !next.IsZero() {
					t.Errorf("something is due in %v", time.Until(next))
				}
			})
		})
	}
}

// A start does not need to write.
//
// Task: TASK-0582 AC-02
func TestStartWithoutStoringItsState(t *testing.T) {
	h := newRemoteTest(t)
	h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
	h.link()
	h.close()
	h.net.refuse(":9443", syscall.EADDRINUSE)
	r := newRemoteSettings(h.local, "v1.13", "node_a", store.Enrollment{Epoch: 1}, h.logger)
	r.data.listen, r.sftp.listen = h.net.listen, h.net.listen
	defer h.blockState()()
	if err := r.open(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer r.close()
	h.wantOpen("after the start", ":2022")
	if got := r.answer(h.revision); got.GetStatus() != statusRejected {
		t.Errorf("answer %v", got)
	}
}

// killedAt are the states of the disk at each step of a change, by its name.
type killedAt struct {
	steps []string
	state [][]byte
}

func (k *killedAt) step(h *remoteTest, name string) {
	raw, err := os.ReadFile(filepath.Join(h.dir, remoteStateFile))
	if err != nil {
		h.t.Fatal(err)
	}
	k.steps, k.state = append(k.steps, name), append(k.state, raw)
}

// halvod is killed or the host restarts at any step between the message of the
// panel and the end of the change. Without the NodeLink the node always comes
// back to the values the panel reached it with last, and with it a repeated
// message brings the new ones into force.
//
// Task: TASK-0582 AC-02
func TestKilledAtEachStepOfAChange(t *testing.T) {
	const good, next = `{"listen":":9443","log_max_file":5}`, `{"listen":":9444","sftp_listen":":2222","log_max_file":6}`
	synctest.Test(t, func(t *testing.T) {
		h, killed := newRemoteTest(t), &killedAt{}
		h.want("good", h.deliver(good), statusApplied)
		h.link()
		stored := func(s *service, name string) {
			listen := s.listen
			s.listen = func(ctx context.Context, network, address string) (net.Listener, error) {
				l, err := listen(ctx, network, address)
				killed.step(h, name)
				return l, err
			}
		}
		stored(h.data, "data path bound")
		stored(h.sftp, "SFTP bound")
		h.host.allocated = func(context.Context) ([]uint16, error) { killed.step(h, "checked"); return nil, nil }
		h.report = func() { killed.step(h, "stored") }
		h.onChange = func(liveSettings) { killed.step(h, "in force") }
		h.hello = func() { killed.step(h, "new Hello") }
		h.runs()
		h.want("next", h.deliver(next), statusApplied)
		synctest.Wait()
		killed.step(h, "waiting for the NodeLink")
		waiting := len(killed.steps)
		h.disconnected()
		synctest.Sleep(linkReturn)
		h.want("rolled back", h.answer(h.revision), statusRolledBack)
		if want := []string{"checked", "checked", "data path bound", "SFTP bound", "stored", "in force", "new Hello", "waiting for the NodeLink", "stored", "in force"}; !slices.Equal(killed.steps, want) {
			t.Fatalf("steps %v, want %v", killed.steps, want)
		}
		for i, step := range killed.steps {
			for _, link := range []bool{false, true} {
				k := &remoteTest{t: t, net: &testNet{open: map[string]*testListener{}, fail: map[string]error{}}, dir: t.TempDir(), revision: h.revision}
				if err := os.WriteFile(filepath.Join(k.dir, remoteStateFile), killed.state[i], 0o600); err != nil {
					t.Fatal(err)
				}
				k.start(daemonConfig(t, k.dir, nil), "v1.13", "node_a", 1)
				k.runs()
				if !link {
					synctest.Sleep(linkReturn + listenerOverlap)
					k.wantOpen(step+" without the link", ":2022", ":9443")
					if k.config().LogMaxFile != 5 {
						t.Errorf("%s without the link: %d files", step, k.config().LogMaxFile)
					}
					continue
				}
				k.link()
				again := k.send(&daemonv1.NodeSettings{SettingsRevision: k.revision, Daemon: block(parseSettings(t, next))})
				if i >= waiting { // the change was taken back
					k.want(step+" with the link", again, statusRolledBack)
					k.wantOpen(step+" with the link", ":2022", ":9443")
					continue
				}
				k.want(step+" with the link", again, statusApplied)
				k.link()
				synctest.Sleep(linkReturn + listenerOverlap)
				k.wantOpen(step+" with the link", ":2222", ":9444")
				if k.state.Previous != nil {
					t.Errorf("%s: the change is not confirmed", step)
				}
			}
		}
	})
}

// Two changes come before the NodeLink returns: both are taken back, to the
// values the panel reached the node with last. One that leads back to them is no
// change the node has to wait for.
//
// Task: TASK-0582 AC-02
func TestTwoChangesShortlyAfterEachOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.runs()
		h.link()
		h.want("first", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
		h.want("second", h.deliver(`{"listen":":9444"}`), statusApplied)
		h.want("refused", h.deliver(`{"listen":":9445","pull_max_bytes":1}`), statusRejected, "pull_max_bytes=daemon_setting_out_of_range")
		synctest.Wait()
		h.disconnected()
		synctest.Sleep(linkReturn)
		h.want("without the link", h.answer(h.revision), statusRolledBack)
		synctest.Sleep(listenerOverlap)
		h.wantOpen("without the link", ":2022", ":8443")
		if h.config().LogMaxFile != 3 {
			t.Errorf("%d files", h.config().LogMaxFile)
		}

		h.link()
		h.want("there", h.deliver(`{"listen":":9446"}`), statusApplied)
		h.want("and back", h.deliver(`{}`), statusApplied)
		synctest.Wait()
		h.disconnected()
		synctest.Sleep(linkReturn + listenerOverlap)
		h.want("and back without the link", h.answer(h.revision), statusApplied)
		h.wantOpen("and back without the link", ":2022", ":8443")
	})
}

// A command that is delivered again changes nothing, and an earlier one that
// arrives late has no answer: the panel knows the one of the newer revision.
//
// Task: TASK-0582 AC-02
func TestRepeatedAndLateSettings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.runs()
		h.link()
		message := func(revision uint64, raw string) *daemonv1.NodeSettings {
			return &daemonv1.NodeSettings{SettingsRevision: revision, Daemon: block(parseSettings(t, raw))}
		}
		h.revision = 5
		h.want("change", h.send(message(5, `{"listen":":9443"}`)), statusApplied)
		h.link()
		synctest.Wait()
		reports, hellos := h.reports.Load(), h.hellos.Load()
		h.want("repeated", h.send(message(5, `{"listen":":9443"}`)), statusApplied)
		if got := h.send(message(4, `{"listen":":9444"}`)); !proto.Equal(got, &daemonv1.NodeSettingsOutcome{SettingsRevision: 4}) {
			t.Errorf("the late change is answered with %v", got)
		}
		synctest.Wait()
		h.wantOpen("after both", ":2022", ":8443", ":9443")
		h.want("the newer revision", h.answer(5), statusApplied)
		if h.reports.Load() != reports || h.hellos.Load() != hellos || h.state.Previous != nil {
			t.Errorf("%d reports, %d Hellos, waiting for the link %t", h.reports.Load()-reports, h.hellos.Load()-hellos, h.state.Previous != nil)
		}
	})
}

// What the operator sets on the node after the panel changed it wins from the
// next start on.
//
// Task: TASK-0582 AC-01
func TestALocalValueWinsOverAStoredOne(t *testing.T) {
	h := newRemoteTest(t)
	h.want("change", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
	h.start(daemonConfig(t, h.dir, nil, "--listen=:7443"), "v1.13", "node_a", 1)
	h.wantOpen("after the restart", ":2022", ":7443")
	if c := h.config(); c.Listen != ":7443" || c.LogMaxFile != 5 {
		t.Errorf("in force %s and %d files", c.Listen, c.LogMaxFile)
	}
	h.want("the same block", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
	h.wantOpen("the same block", ":2022", ":7443")
}

// The block belongs to one enrollment (S-04). A restored panel can give the
// number of one again.
//
// Task: TASK-0582, TASK-0715 AC-03
func TestStoredSettingsOfAnotherNodeAreDropped(t *testing.T) {
	h := newRemoteTest(t)
	for _, tc := range []struct {
		node  string
		epoch uint64
		key   string
	}{{"node_b", 1, "first"}, {"node_a", 2, "first"}, {"node_a", 1, "second"}} {
		h.key = nil // an older halvod stores the block without the key
		h.start(h.local, "v1.13", "node_a", 1)
		h.want("change", h.deliver(`{"listen":":9443","log_max_file":5}`), statusApplied)
		h.key = []byte("first")
		h.start(h.local, "v1.13", "node_a", 1)
		h.wantOpen("the same enrollment", ":2022", ":9443")
		h.want("another change", h.deliver(`{"listen":":9444","log_max_file":5}`), statusApplied)
		h.key = []byte(tc.key)
		h.start(h.local, "v1.13", tc.node, tc.epoch)
		h.wantOpen("another enrollment", ":2022", ":8443")
		if h.config().LogMaxFile != 3 || h.state.outcome() != nil {
			t.Errorf("%+v: %d files, answer %v", tc, h.config().LogMaxFile, h.state.outcome())
		}
	}
}

// Before v1.13 the daemon keeps its behavior: no value, no lock, no answer.
//
// Task: TASK-0582
func TestRemoteSettingsNeedTheirContract(t *testing.T) {
	h := newRemoteTest(t)
	h.start(daemonConfig(t, h.dir, nil, "--log-max-size=20m"), "v1.12", "node_a", 1)
	before := h.config()
	s := &daemonv1.NodeSettings{SettingsRevision: 1, Daemon: block(parseSettings(t, otherValues))}
	if got := h.send(s); !proto.Equal(got, &daemonv1.NodeSettingsOutcome{SettingsRevision: 1}) {
		t.Errorf("answer %v", got)
	}
	if !reflect.DeepEqual(h.config(), before) || h.ignored(s.GetDaemon()) != nil {
		t.Error("the block was processed")
	}
	h.wantOpen("v1.12", ":2022", ":8443")
	report := h.nodeRuntime(func(context.Context) (*daemonv1.NodeSettings, error) { return nil, errors.New("not read") },
		func(context.Context) *daemonv1.NodeRuntimeReport { return nodeRuntimeReport(true) })(t.Context())
	if !proto.Equal(report, nodeRuntimeReport(true)) {
		t.Errorf("report %v", report)
	}
}

// The new port has the limits of the old one, and both share them (S-08): the
// connections of one address count together, and a client that sends its header
// slowly is cut off.
//
// Task: TASK-0582 AC-02
func TestListenerLimitsHoldOnTheNewPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newRemoteTest(t)
		h.start(daemonConfig(t, h.dir, nil, "--dev", "--listen=127.0.0.1:8443"), "v1.13", "node_a", 1)
		h.locked = nil // set on the node only for this test
		server, err := httpserver.New(httpserver.Config{Handler: http.NotFoundHandler(), Dev: true})
		if err != nil {
			t.Fatal(err)
		}
		limited := h.limitedData(2, nil)
		served := make(chan error, 1)
		go func() { served <- server.Serve(limited) }()
		h.want("change", h.deliver(`{"listen":"127.0.0.1:9443"}`), statusApplied)
		slow := func(address string) net.Conn {
			c, err := h.net.dial(address)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = c.Write([]byte("GET / HTTP/1.1\r\n")); err != nil {
				t.Fatal(err)
			}
			return c
		}
		closed := []net.Conn{slow("127.0.0.1:8443"), slow("127.0.0.1:9443")}
		synctest.Wait()
		// The limit of 2 is used up by one connection per port.
		third, err := h.net.dial("127.0.0.1:9443")
		if err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(third).ReadString('\n')
		if err != nil || !strings.Contains(line, "503") {
			t.Fatalf("over the limit: %q, %v", line, err)
		}
		_ = third.Close()
		for i, c := range closed {
			start := time.Now()
			if _, err := io.ReadAll(c); err != nil {
				t.Fatal(err)
			}
			if waited := time.Since(start); waited > time.Minute {
				t.Errorf("connection %d was open for %v", i, waited)
			}
		}
		_ = server.Close()
		_ = limited.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
}

// One client has its share of the connections over both addresses, and the next
// client its own (S-08).
//
// Task: TASK-0582 AC-02
func TestTheShareOfAClientHoldsOnTheNewPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 1000
		share := connlimit.HTTPPerKey(limit)
		h := newRemoteTest(t)
		limited := h.limitedData(limit, nil)
		defer func() { _ = limited.Close() }()
		accepted := 0
		go func() {
			for {
				if _, err := limited.Accept(); err != nil {
					return
				}
				accepted++
			}
		}()
		connect := func(client, address string) net.Conn {
			c, err := h.net.dialFrom(client, address)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			synctest.Wait()
			return c
		}
		for range share - 1 {
			connect("203.0.113.7", ":8443")
		}
		h.want("change", h.deliver(`{"listen":":9443"}`), statusApplied)
		connect("203.0.113.7", ":9443")
		if accepted != share {
			t.Fatalf("%d connections, want %d", accepted, share)
		}
		over := connect("203.0.113.7", ":9443")
		if n, err := over.Read(make([]byte, 1)); !errors.Is(err, io.EOF) || accepted != share {
			t.Fatalf("over the share: %d bytes, %v, %d connections", n, err, accepted)
		}
		connect("203.0.113.8", ":9443")
		if accepted != share+1 {
			t.Error("the next client has no connection")
		}
	})
}

// All visitors behind a trusted proxy come from its address, so it has half of
// the connections, and everyone else keeps the share of a client (S-08). A
// change of the proxies applies to new connections and closes none.
//
// Task: TASK-0583 AC-01
func TestATrustedProxyHasALargerShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 409 // of 1024 descriptors
		share, proxyShare := connlimit.HTTPPerKey(limit), connlimit.HTTPPerProxy(limit)
		h := newRemoteTest(t)
		limited := h.limitedData(limit, nil)
		defer func() { _ = limited.Close() }()
		accepted := 0
		go func() {
			for {
				if _, err := limited.Accept(); err != nil {
					return
				}
				accepted++
			}
		}()
		// connect opens n connections of client and returns how many it got.
		connect := func(client string, n int) int {
			before := accepted
			for range n {
				c, err := h.net.dialFrom(client, ":8443")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
			}
			synctest.Wait()
			return accepted - before
		}
		if got := connect("10.0.0.3", limit/2); got != share {
			t.Errorf("before the setting: %d connections, want %d", got, share)
		}
		h.want("proxies", h.deliver(`{"trusted_proxies":["10.0.0.2/32","2001:db8::2/128"]}`), statusApplied)
		if got := connect("10.0.0.2", limit); got != proxyShare || proxyShare != 204 {
			t.Errorf("the proxy: %d connections, want %d", got, proxyShare)
		}
		if got := connect("203.0.113.7", share+1); got != share {
			t.Errorf("a client next to the proxy: %d connections, want %d", got, share)
		}
		open := limited.Open()
		h.want("no proxies", h.deliver(`{}`), statusApplied)
		if got := connect("2001:db8::2", share+1); got != share {
			t.Errorf("after the setting: %d connections, want %d", got, share)
		}
		if limited.Open() != open+share {
			t.Errorf("%d connections are open, want %d", limited.Open(), open+share)
		}
	})
}

// movingListener on real sockets: the kernel's rules for one port.
//
// Task: TASK-0582 AC-02
func TestMovingListenerOnRealSockets(t *testing.T) {
	ctx := t.Context()
	s := newService(daemonsettings.Listen, new(net.ListenConfig).Listen)
	defer s.close()
	m, err := s.prepare(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m.commit(time.Time{})
	check := func(address string) {
		t.Helper()
		accepted := make(chan error, 1)
		go func() {
			c, err := s.listener.Accept()
			if err == nil {
				err = c.Close()
			}
			accepted <- err
		}()
		c, err := new(net.Dialer).DialContext(ctx, "tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if err := <-accepted; err != nil {
			t.Fatal(err)
		}
	}
	one := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), s.current.port).String()
	check(one)
	s.current.address = one // as if the port was in the setting
	all := one[strings.LastIndexByte(one, ':'):]
	if m, err = s.prepare(ctx, all); err != nil {
		t.Fatal(err)
	}
	if err = m.undo(ctx); err != nil {
		t.Fatal(err)
	}
	check(one)
	if m, err = s.prepare(ctx, all); err != nil {
		t.Fatal(err)
	}
	m.commit(time.Now().Add(time.Hour))
	check(one)
}

// The ports of a server are those of its spec and those its container still has.
//
// Task: TASK-0582 AC-02
func TestAllocatedPorts(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	id := ids.New(ids.Server)
	spec, err := proto.Marshal(&daemonv1.ServerSpec{ServerId: id, Ports: []*daemonv1.PortBinding{{HostPort: 25565}, {HostPort: 25566}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(t.Context(), &store.Server{ID: id, Spec: spec, Ports: []store.Binding{{HostPort: 25570}}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ports, err := allocatedPorts(db)(t.Context()); err != nil || !slices.Equal(ports, []uint16{25565, 25566, 25570}) {
		t.Fatal(ports, err)
	}
}

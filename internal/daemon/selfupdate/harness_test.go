package selfupdate

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const base = "https://releases.test/halvo"

var testPlatform = Platform{OS: "linux", Arch: "amd64", Distro: "noble"}

// clock is a deterministic clock; After advances it and fires at once.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *clock) After(d time.Duration) <-chan time.Time {
	c.Advance(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

// releaseServer serves a signed release tree from memory (the fake
// --release-url).
type releaseServer struct {
	mu     sync.Mutex
	files  map[string][]byte
	fail   map[string]error
	hits   []string
	onGet  func(path string)
	key    *releasetest.Key
	clock  *clock
	debs   map[string][]byte
	man    map[string][]byte
	issued time.Time
}

func newRelease(t *testing.T, c *clock, versions ...string) *releaseServer {
	t.Helper()
	r := &releaseServer{files: map[string][]byte{}, fail: map[string]error{}, key: releasetest.NewKey(t), clock: c, debs: map[string][]byte{}, man: map[string][]byte{}}
	for _, v := range versions {
		r.addVersion(v, nil)
	}
	r.publishIndex(c.Now().Add(-time.Hour), 7*24*time.Hour)
	return r
}

// addVersion publishes version's manifest and .deb; edit may change the
// manifest before it is signed.
func (r *releaseServer) addVersion(v string, edit func(*release.Manifest)) {
	deb := []byte("deb package of halvod " + v + "\n")
	m := releasetest.PackageManifest(release.PackageDaemon, v, release.ChannelStable, deb)
	if edit != nil {
		edit(&m)
	}
	data := releasetest.Marshal(m)
	r.debs[v], r.man[v] = deb, data
	r.files["/halvo/releases/"+v+"/manifest.json"] = data
	r.files["/halvo/releases/"+v+"/manifest.json.sigs"] = r.key.Sign(data)
	for _, a := range m.Artifacts {
		r.files["/halvo/releases/"+v+"/"+a.URL] = deb
	}
}

func (r *releaseServer) publishIndex(issued time.Time, validity time.Duration) {
	r.issued = issued
	latest := ""
	for v := range r.man {
		a, _ := release.ParseVersion(v)
		if b, err := release.ParseVersion(latest); err != nil || a.Compare(b) > 0 {
			latest = v
		}
	}
	idx := releasetest.Index(release.ChannelStable, latest, issued, validity, r.man)
	data := releasetest.Marshal(idx)
	r.files["/halvo/channels/stable.json"] = data
	r.files["/halvo/channels/stable.json.sigs"] = r.key.Sign(data)
}

func (r *releaseServer) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	p := req.URL.Path
	r.hits = append(r.hits, p)
	data, ok := r.files[p]
	ferr := r.fail[p]
	hook := r.onGet
	r.mu.Unlock()
	if hook != nil {
		hook(p)
	}
	if ferr != nil {
		return nil, ferr
	}
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), Request: req}, nil
}

func (r *releaseServer) verifier() (*release.Verifier, error) {
	return release.NewVerifier([]release.PublicKey{r.key.PublicKey()}, release.WithClock(r.clock.Now))
}

// host simulates the node: dpkg installs a package (its bytes name the
// version), systemd-run starts the copied updater (Apply, as the unit
// would), systemctl restart starts a daemon of the installed version.
type host struct {
	t       *testing.T
	mu      sync.Mutex
	dir     *Dir
	clock   *clock
	rel     *releaseServer
	journal *store.Store
	calls   []string
	// installed is the installed package's version.
	installed string
	// daemon is the running daemon side.
	daemon *Service
	// reconnect decides whether a restarted daemon reconnects (writes the
	// marker); doctorExit is the exit code of `halvod doctor --quick`.
	reconnect  func(version string) bool
	doctorExit func(version string) int
	// fail maps a call prefix to an error result.
	fail map[string]error
	// unitActive answers systemctl is-active of the updater unit.
	unitActive bool
	// apply runs the updater on systemd-run (false: only record it).
	apply   bool
	selfExe string
	unitDir string
	// status is the dpkg status of the installed package (default ii).
	status string
	// mainPID is the daemon unit's main process; every restart changes it.
	mainPID int
	// alive decides whether the running daemon of a version is up and
	// connected at a check poll (n counts its polls since the restart);
	// true by default.
	alive func(version string, n int) bool
	polls int
	// dpkgHook runs before a fake dpkg --install of path; a non-nil result
	// is returned instead (output, error).
	dpkgHook func(path string) ([]byte, error)
	// cancelApply cancels the running updater's context (a SIGTERM).
	cancelApply context.CancelFunc
	// doctorOut is the doctor's output (default: a passing JSON report).
	doctorOut func(version string) []byte
}

type exitErr int

func (e exitErr) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

func newHost(t *testing.T, versions ...string) *host {
	t.Helper()
	c := newClock()
	h := &host{t: t, clock: c, installed: "1.0.0", fail: map[string]error{}, apply: true, unitDir: t.TempDir(), mainPID: 100,
		reconnect: func(string) bool { return true }, doctorExit: func(string) int { return 0 },
		alive: func(string, int) bool { return true }}
	if len(versions) == 0 {
		versions = []string{"1.0.0", "1.1.0"}
	}
	h.rel = newRelease(t, c, versions...)
	dir, err := OpenDir(filepath.Join(t.TempDir(), "halvod"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dir.Close)
	h.dir = dir
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h.journal = db
	h.selfExe = filepath.Join(t.TempDir(), "halvod-running")
	if err = os.WriteFile(h.selfExe, []byte("#!known-good halvod 1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.daemon = h.newDaemon("1.0.0")
	return h
}

func (h *host) newDaemon(version string) *Service {
	h.t.Helper()
	s, err := New(Options{Dir: h.dir, Journal: h.journal, Fetcher: &Fetcher{Base: base, Unary: h.rel, Stream: h.rel}, Verifier: h.rel.verifier,
		System: h, Platform: testPlatform, Installed: version, SelfExe: h.selfExe, DaemonArgs: []string{"--state-dir", "/var/lib/halvod"},
		Now: h.clock.Now, UnitDir: h.unitDir})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(s.Close)
	return s
}

func (h *host) applyOptions(runID string) ApplyOptions {
	return ApplyOptions{Dir: h.dir, RunID: runID, Verifier: h.rel.verifier, System: h, Platform: testPlatform, Now: h.clock.Now, After: h.clock.After, UnitDir: h.unitDir}
}

func (h *host) record(call string) {
	h.mu.Lock()
	h.calls = append(h.calls, call)
	h.mu.Unlock()
}

func (h *host) Calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *host) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	h.record(call)
	if err := ctx.Err(); err != nil {
		// exec.CommandContext kills a tool on a canceled context.
		return nil, err
	}
	for prefix, err := range h.fail {
		if strings.HasPrefix(call, prefix) {
			return []byte("simulated failure"), err
		}
	}
	switch {
	case name == "systemd-run":
		if !h.apply {
			return nil, nil
		}
		i := slices.Index(args, "--")
		bin, rest := args[i+1], args[i+2:]
		got, err := os.ReadFile(bin) //nolint:gosec // the path systemd-run was given by the code under test
		if err != nil {
			return nil, err
		}
		want, _ := os.ReadFile(h.selfExe)
		if !bytes.Equal(got, want) {
			h.t.Errorf("the updater unit runs %s, not a copy of the running halvod", bin)
		}
		runID := rest[len(rest)-1]
		// The unit runs the updater; Apply returns when the run is settled.
		actx, cancel := context.WithCancel(ctx)
		defer cancel()
		h.mu.Lock()
		h.cancelApply, h.unitActive = cancel, true
		h.mu.Unlock()
		if err = Apply(actx, h.applyOptions(runID)); err != nil {
			h.t.Errorf("Apply: %v", err)
		}
		h.mu.Lock()
		h.unitActive = false
		h.mu.Unlock()
		return nil, nil
	case name == "dpkg" && args[len(args)-2] == "--install":
		if h.dpkgHook != nil {
			if out, err := h.dpkgHook(args[len(args)-1]); out != nil || err != nil {
				return out, err
			}
		}
		data, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, err
		}
		v := strings.TrimSpace(strings.TrimPrefix(string(data), "deb package of halvod "))
		h.mu.Lock()
		h.installed = v
		h.mu.Unlock()
		return nil, nil
	case name == "systemctl" && args[0] == "restart":
		h.mu.Lock()
		v := h.installed
		h.mu.Unlock()
		h.mainPID++
		h.polls = 0
		h.daemon = h.newDaemon(v)
		if h.reconnect(v) {
			h.daemon.Connected(ctx)
		}
		return nil, nil
	case name == "systemctl" && args[0] == "show":
		h.mu.Lock()
		v := h.installed
		h.mu.Unlock()
		h.polls++
		if !h.reconnect(v) || !h.alive(v, h.polls) {
			return []byte(fmt.Sprintf("ActiveState=active\nMainPID=%d\nNRestarts=0\n", h.mainPID)), nil
		}
		// A live, connected daemon heartbeats on its own tick.
		h.daemon.Poll(ctx)
		return []byte(fmt.Sprintf("ActiveState=active\nMainPID=%d\nNRestarts=0\n", h.mainPID)), nil
	case name == "dpkg-query":
		h.mu.Lock()
		v := h.installed
		h.mu.Unlock()
		status := h.status
		if status == "" {
			status = "ii"
		}
		return []byte(v + " " + status + " "), nil
	case name == "systemctl" && args[0] == "is-active":
		if h.unitActive {
			return nil, nil
		}
		return nil, exitErr(3)
	case name == Halvod && args[0] == "doctor":
		h.mu.Lock()
		v := h.installed
		h.mu.Unlock()
		if h.doctorOut != nil {
			return h.doctorOut(v), nil
		}
		switch code := h.doctorExit(v); code {
		case 0:
		case 1:
			return []byte(`{"checks":[{"id":"cgroup","status":"warning","detail":"burst_unsupported"}]}`), exitErr(1)
		default:
			return []byte(`{"checks":[{"id":"docker","status":"failed","detail":"docker failed"}]}`), exitErr(code)
		}
		return []byte(`{"checks":[{"id":"enrollment","status":"ok"},{"id":"docker","status":"ok"}]}`), nil
	}
	return nil, nil
}

// command is an UpdateDaemon command.
func command(runID, version string, ch daemonv1.ReleaseChannel) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)),
		Action: &daemonv1.Command_UpdateDaemon{UpdateDaemon: &daemonv1.UpdateDaemon{RunId: runID, Version: version, Channel: ch}}}
}

// submit sends an UpdateDaemon for version and waits until the staging
// (and, with h.apply, the simulated updater unit) is done.
func (h *host) submit(version string) (*daemonv1.Command, *daemonv1.ConnectRequest) {
	h.t.Helper()
	c := command(ids.New(ids.UpdateRun), version, daemonv1.ReleaseChannel_RELEASE_CHANNEL_STABLE)
	first := h.daemon
	res, err := first.Submit(h.t.Context(), c)
	if err != nil {
		h.t.Fatal(err)
	}
	first.wg.Wait()
	return c, res
}

// result settles with the current daemon and returns the journaled result.
func (h *host) result(c *daemonv1.Command) *daemonv1.CommandResult {
	h.t.Helper()
	h.daemon.Poll(h.t.Context())
	cmd, err := h.journal.Command(h.t.Context(), c.GetCommandId())
	if err != nil || cmd == nil {
		h.t.Fatalf("journal: %v %v", cmd, err)
	}
	if cmd.Phase != "done" {
		h.t.Fatalf("command %s is still %s", cmd.ID, cmd.Phase)
	}
	return cmd.Result()
}

func (h *host) state() *RunState {
	h.t.Helper()
	s, err := h.dir.Load()
	if err != nil || s == nil {
		h.t.Fatalf("state: %v %v", s, err)
	}
	return s
}

func (h *host) called(prefix string) int {
	n := 0
	for _, c := range h.Calls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

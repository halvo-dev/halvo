//go:build linux && halvo_root

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/layout"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// rootNode is a node with the real storage side of the deletion: an XFS
// data filesystem with project quotas and self bind mounts, the D50 layout,
// the root registry, the revocation authority, file operations, fs.Purge
// and quota.Deprovision, wired as platform.Run wires them. Containers are
// the in-package fake runtime: the halvo_root packages run in parallel and
// the runtime/docker root tests own the shared Docker bridge, firewall
// table and halvo.server_id containers (their cleanup removes all of them),
// so a second package must not use them concurrently.
type rootNode struct {
	t        *testing.T
	rt       *portRuntime
	db       *store.Store
	q        *quota.Manager
	dirs     *datadir.Manager
	layouts  *layout.Manager
	registry *roots.Registry
	auth     *revocation.Authority
	ops      *fileops.Manager
	egress   *egressLog
	o        server.Options
	m        *server.Manager
	servers  string
	mu       sync.Mutex
	spec     *daemonv1.ServerSpec
}

func newRootNode(t *testing.T) *rootNode {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root tests must run as root")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	owner := idmap.IDs{UID: 100988, GID: 100988}
	n := &rootNode{t: t, rt: &portRuntime{fakeRuntime: &fakeRuntime{ready: true}}, egress: &egressLog{}}
	n.servers = filepath.Join(testfs.Filesystem(t, testfs.XFS, 3<<30), "servers")
	if err := os.MkdirAll(n.servers, 0o700); err != nil {
		t.Fatal(err)
	}
	var err error
	n.db, err = store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.db.Close() })
	q, report, err := quota.Detect(ctx, quota.Config{ServersDir: n.servers, FirstID: 1000000, LastID: 1000999, Owner: owner, UsernsRemap: true, Store: n.db, ProjidPath: filepath.Join(t.TempDir(), "projid")})
	if err != nil || report.ProbeError != "" {
		t.Fatal("quota", err, report)
	}
	n.q = q
	t.Cleanup(func() { _ = q.Close() })
	ledger := fs.NewLedger()
	n.dirs = datadir.New(datadir.Config{Quota: q, Ledger: ledger, ServersDir: n.servers, Reserve: 1 << 20, Store: n.db})
	n.layouts = &layout.Manager{Volumes: n.dirs, Journal: n.db, Owner: owner, InUse: func(context.Context, string) (bool, error) { return false, nil }}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(n.servers)
		for _, e := range entries {
			_ = syscall.Unmount(filepath.Join(n.servers, e.Name()), syscall.MNT_DETACH)
		}
	})
	n.auth, err = revocation.New(context.Background(), n.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	n.auth.HelloApplied()
	t.Cleanup(n.auth.Close)
	n.spec = testSpec()
	n.spec.Ports = []*daemonv1.PortBinding{{HostIp: "203.0.113.9", HostPort: 25600, ContainerPort: 25565, Primary: true}}
	n.spec.EgressIp = "203.0.113.9"
	policy := testPolicy(n.spec.GetImage())
	n.o = server.Options{Store: n.db, Runtime: n.rt, Policy: policy, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20),
		GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return proto.Clone(n.spec).(*daemonv1.ServerSpec), nil
		},
		Egg: server.EggOptions{Volumes: n.layouts, Storage: n.dirs, Network: fakeNet{}, StateDir: t.TempDir(), InstallLogDir: t.TempDir()},
		Ports: server.PortOptions{Egress: n.egress, OwnPorts: func() []uint16 { return []uint16{8443, 2022} },
			HostHasAddress: func(a netip.Addr) (bool, error) { return a == netip.MustParseAddr("203.0.113.9"), nil }},
		DeferDelete: true,
	}
	n.open()
	return n
}

// open starts the manager, the registry and file operations and enables
// the deletion as platform.Run does.
func (n *rootNode) open() {
	t := n.t
	var err error
	n.m, err = server.New(context.Background(), n.o)
	if err != nil {
		t.Fatal(err)
	}
	n.registry = roots.New(roots.Config{Servers: n.m, Storage: n.dirs, Layout: n.layouts, Options: fs.Options{Owner: fs.Owner{UID: 1, GID: 1}}, Ledger: fs.NewLedger(), Manifest: n.db.Manifest(), CloseSessions: n.auth.CloseServer, DrainWait: 2 * time.Second})
	n.ops = &fileops.Manager{Store: n.db, Manifest: n.db.Manifest(), Roots: n.registry, Authority: n.auth, Limits: archive.DefaultLimits()}
	if err = n.ops.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	n.ops.Start(context.Background())
	deleted, err := n.m.Deleted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range deleted {
		n.auth.CloseServer(id)
		if err = n.ops.CancelServer(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		if err = n.registry.Retire(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	n.m.EnableDelete(server.DeleteOptions{Workers: n.ops, Sessions: n.auth, Roots: n.registry, Data: n.q, Forget: n.dirs.Forget})
}

func (n *rootNode) close() {
	n.m.Close()
	n.ops.Close()
	n.registry.Close()
}

func (n *rootNode) command(action string) *daemonv1.Command {
	id := n.spec.GetServerId()
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Hour))}
	switch action {
	case "create":
		c.Action = &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: id, Generation: 1}}
	case "start":
		c.Action = &daemonv1.Command_StartServer{StartServer: &daemonv1.StartServer{ServerId: id, Generation: 1}}
	case "delete":
		c.Action = &daemonv1.Command_DeleteServer{DeleteServer: &daemonv1.DeleteServer{ServerId: id}}
	}
	return c
}

// run submits a command and waits (≤ 3 min) for its final result.
func (n *rootNode) run(action string) *store.Command {
	t := n.t
	t.Helper()
	c := n.command(action)
	if _, err := n.m.Submit(context.Background(), c); err != nil {
		t.Fatal(action, err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		r, err := n.db.Command(context.Background(), c.GetCommandId())
		if err != nil {
			t.Fatal(err)
		}
		if r != nil && r.Phase == "done" {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal(action, "did not finish", r)
		}
		select {
		case err = <-n.m.Errors:
			t.Fatal(err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// AC-30, AC-53, AC-58, AC-60 on a real node: a running server with a
// published port, an open file session holding its root and a hostile tree
// (a symlink to a host file, a FIFO) is deleted in the phase order: the
// session ends and its root is drained, the container is gone, the data
// directory is purged through fs and released by quota.Deprovision, the
// host file is untouched, the store rows are gone; nothing is recreated
// afterwards; a second DeleteServer succeeds.
// AC: SPEC-0005 AC-30
// AC: SPEC-0005 AC-53
// AC: SPEC-0005 AC-58
// AC: SPEC-0005 AC-60
func TestRootDeleteRunningServer(t *testing.T) {
	n := newRootNode(t)
	defer n.close()
	if r := n.run("create"); r.ErrorCode != "" {
		t.Fatal("create", r.ErrorCode)
	}
	start := n.run("start")
	if start.ErrorCode != "" {
		t.Fatal("start", start.ErrorCode)
	}
	id := n.spec.GetServerId()
	hello, err := n.m.HelloSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ports := hello.GetAppliedPorts()
	if len(ports) != 1 || ports[0].GetContainerId() == "" || len(ports[0].GetPorts()) != 1 || start.Result().GetStart().GetAppliedPortSet().GetSha256() == server.PortSetHash(nil) {
		t.Fatal("applied ports", ports, start.Result().GetStart())
	}
	host := filepath.Join(t.TempDir(), "host-secret")
	if err = os.WriteFile(host, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := n.layouts.DataPath(id)
	if err = os.Symlink(host, filepath.Join(data, "link-to-host")); err != nil {
		t.Fatal(err)
	}
	if err = syscall.Mkfifo(filepath.Join(data, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(data, "world", "region"), 0o750); err != nil {
		t.Fatal(err)
	}
	// An open file session (as SFTP or a slow download) holds the root.
	_, release, err := n.registry.Acquire(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	sessionClosed := make(chan struct{})
	var once sync.Once
	n.auth.Register(revocation.Session{UserID: ids.New(ids.User), ServerID: id, IgnoreStale: true, Close: func(error) {
		once.Do(func() { close(sessionClosed); release() })
	}})
	del := n.run("delete")
	if del.ErrorCode != "" {
		t.Fatal("delete", del.ErrorCode)
	}
	select {
	case <-sessionClosed:
	default:
		t.Fatal("the file session was not closed")
	}
	if _, _, err = n.registry.Acquire(context.Background(), id); runtime.Code(err) != "server_deleting" {
		t.Fatal("acquisition after the deletion", err)
	}
	n.gone(t, host)
	// Nothing recreates a container or a root (five reconcile cycles).
	for range 5 {
		if r := n.run("start"); r.ErrorCode != "server_deleting" {
			t.Fatal("start after the deletion", r.ErrorCode)
		}
		if c, _ := n.rt.Find(context.Background(), id); c != nil {
			t.Fatal("a container was recreated")
		}
		if _, err = os.Lstat(filepath.Join(n.servers, id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the data directory was recreated")
		}
	}
	if r := n.run("delete"); r.ErrorCode != "" {
		t.Fatal("second delete", r.ErrorCode)
	}
}

// AC-30: a crash injected after drained resumes after a daemon restart to
// the same end state.
// AC: SPEC-0005 AC-30
func TestRootDeleteCrashResumes(t *testing.T) {
	n := newRootNode(t)
	defer func() {
		if n.m != nil {
			n.close()
		}
	}()
	if r := n.run("create"); r.ErrorCode != "" {
		t.Fatal(r.ErrorCode)
	}
	if r := n.run("start"); r.ErrorCode != "" {
		t.Fatal(r.ErrorCode)
	}
	n.close()
	n.o.Hook = func(point string, _ *store.Command) error {
		if point == "after:delete:"+server.PhaseDrained {
			return server.ErrCrash
		}
		return nil
	}
	n.open()
	c := n.command("delete")
	if _, err := n.m.Submit(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := <-n.m.Errors; !errors.Is(err, server.ErrCrash) {
		t.Fatal(err)
	}
	n.close()
	n.o.Hook = nil
	n.open()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		r, err := n.db.Command(context.Background(), c.GetCommandId())
		if err != nil {
			t.Fatal(err)
		}
		if r.Phase == "done" {
			if r.ErrorCode != "" {
				t.Fatal(r.ErrorCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("resumed deletion did not finish", r)
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // waits on the real Docker daemon, kernel or processes (halvo_root VM test)
	}
	n.gone(t, "")
}

func (n *rootNode) gone(t *testing.T, host string) {
	t.Helper()
	id := n.spec.GetServerId()
	if c, err := n.rt.Find(context.Background(), id); err != nil || c != nil {
		t.Fatal("container left", c, err)
	}
	if _, err := os.Lstat(filepath.Join(n.servers, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("data directory left", err)
	}
	if host != "" {
		if b, err := os.ReadFile(host); err != nil || string(b) != "host" { //nolint:gosec // root test fixture path
			t.Fatal("the host file behind the symlink was touched", err)
		}
	}
	if _, ok, err := n.db.Project(context.Background(), id); err != nil || ok {
		t.Fatal("quota project row left", ok, err)
	}
	if rows, err := n.db.ServerRows(context.Background(), id); err != nil || rows {
		t.Fatal("store rows left", err)
	}
	rec, err := n.db.Deletion(context.Background(), id)
	if err != nil || rec == nil || rec.Phase != server.PhaseDone || !rec.ContentsDone {
		t.Fatal("deletion record", rec, err)
	}
	mountinfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mountinfo), filepath.Join(n.servers, id)) {
		t.Fatal("the self bind mount is left")
	}
	n.egress.mu.Lock()
	defer n.egress.mu.Unlock()
	if _, ok := n.egress.set[id]; ok {
		t.Fatal("the egress rule is left")
	}
}

// --- a minimal container runtime (copied from the server package's
// state-machine fake) with the SPEC-0005 bridge addresses and egress log.

type fakeProcess struct {
	container   runtime.Container
	history     []loggedLine
	attachments []*fakeAttachment
	exit        chan struct{}
	ignore      bool
}
type loggedLine struct {
	line string
	at   time.Time
}
type fakeRuntime struct {
	mu                            sync.Mutex
	process                       *fakeProcess
	ready                         bool
	creates, starts, kills, stops int
}
type fakeAttachment struct {
	runtime *fakeRuntime
	process *fakeProcess
	queue   chan string
	done    chan struct{}
	once    sync.Once
	buffer  bytes.Buffer
}

func (f *fakeRuntime) List(context.Context) ([]runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process == nil {
		return nil, nil
	}
	return []runtime.Container{f.process.container}, nil
}
func (f *fakeRuntime) Find(context.Context, string) (*runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process == nil {
		return nil, nil
	}
	c := f.process.container
	return &c, nil
}
func (f *fakeRuntime) Create(_ context.Context, s *daemonv1.ServerSpec, _ runtime.Launch) (*runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process == nil {
		f.creates++
		f.process = &fakeProcess{container: runtime.Container{ID: fmt.Sprint(s.GetServerId(), "/container-", f.creates), ServerID: s.GetServerId(), Generation: s.GetGeneration()}, exit: make(chan struct{})}
	}
	c := f.process.container
	return &c, nil
}
func (f *fakeRuntime) Remove(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.process != nil && f.process.container.Running {
		return runtime.Failure("server_busy")
	}
	f.process = nil
	return nil
}
func (f *fakeRuntime) Start(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.process.container.Running = true
	f.process.container.Pid = 4242
	f.process.container.StartedAt = time.Now()
	if f.ready {
		f.emitLocked("Halvo test server ready")
	}
	return nil
}
func (f *fakeRuntime) Attach(context.Context, string) (runtime.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := &fakeAttachment{runtime: f, process: f.process, queue: make(chan string, 512), done: make(chan struct{})}
	f.process.attachments = append(f.process.attachments, a)
	return a, nil
}
func (f *fakeRuntime) Logs(_ context.Context, _ string, since, until time.Time) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines []string
	for _, entry := range f.process.history {
		if !entry.at.Before(since) && !entry.at.After(until) {
			lines = append(lines, entry.line)
		}
	}
	return io.NopCloser(strings.NewReader(strings.Join(lines, "\n") + "\n")), nil
}
func (f *fakeRuntime) Signal(context.Context, string, daemonv1.StopSignal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	if !f.process.ignore {
		f.exitLocked(0)
	}
	return nil
}
func (f *fakeRuntime) Kill(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills++
	f.exitLocked(137)
	return nil
}
func (f *fakeRuntime) Wait(ctx context.Context, _ string) (int32, error) {
	f.mu.Lock()
	p := f.process
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-p.exit:
		f.mu.Lock()
		defer f.mu.Unlock()
		return p.container.ExitCode, nil
	}
}
func (f *fakeRuntime) emitLocked(line string) {
	f.process.history = append(f.process.history, loggedLine{line: line, at: time.Now()})
	for _, a := range f.process.attachments {
		select {
		case <-a.done:
		default:
			select {
			case a.queue <- line + "\n":
			default:
				panic("fake output overflow")
			}
		}
	}
}
func (f *fakeRuntime) exitLocked(code int32) {
	if f.process.container.Running {
		f.process.container.Running = false
		f.process.container.ExitCode = code
		close(f.process.exit)
	}
}
func (a *fakeAttachment) Read(p []byte) (int, error) {
	if a.buffer.Len() > 0 {
		return a.buffer.Read(p)
	}
	select {
	case <-a.done:
		return 0, io.EOF
	case line := <-a.queue:
		a.buffer.WriteString(line)
		return a.buffer.Read(p)
	}
}
func (a *fakeAttachment) CloseInput() error { return nil }
func (a *fakeAttachment) Close() error      { a.once.Do(func() { close(a.done) }); return nil }
func (a *fakeAttachment) Input(ctx context.Context, line string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f := a.runtime
	f.mu.Lock()
	defer f.mu.Unlock()
	if !a.process.container.Running {
		return runtime.Failure("server_not_running")
	}
	f.emitLocked("echo: " + line)
	switch line {
	case "ignore-stop":
		a.process.ignore = true
	case "stop":
		f.stops++
		if !a.process.ignore {
			f.exitLocked(0)
		}
	case "crash":
		f.exitLocked(3)
	}
	return nil
}

type portRuntime struct{ *fakeRuntime }

func (p *portRuntime) BridgeAddrs(context.Context, string) (netip.Addr, netip.Addr, error) {
	return netip.MustParseAddr("10.42.0.7"), netip.Addr{}, nil
}

type fakeNet struct{}

func (fakeNet) Require() error                             { return nil }
func (fakeNet) Gateway() (netip.Addr, error)               { return netip.MustParseAddr("10.42.0.1"), nil }
func (fakeNet) BeginStart(context.Context) (func(), error) { return func() {}, nil }

type egressLog struct {
	mu  sync.Mutex
	set map[string][2]netip.Addr
}

func (e *egressLog) SetEgress(id string, container, egress netip.Addr) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.set == nil {
		e.set = map[string][2]netip.Addr{}
	}
	e.set[id] = [2]netip.Addr{container, egress}
	return nil
}

func (e *egressLog) ClearEgress(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.set, id)
	return nil
}

func testSpec() *daemonv1.ServerSpec {
	return &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server"}, Environment: map[string]string{"HALVO_TEST_GREETING": "Halvo test server"}, Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30, Started: &daemonv1.StartedDetection{Substrings: []string{"Halvo test server ready"}}, ContainerPort: 25565}
}

func testPolicy(images ...string) runtime.Policy {
	p, err := runtime.NewPolicy(images, nil)
	if err != nil {
		panic(err)
	}
	return p
}

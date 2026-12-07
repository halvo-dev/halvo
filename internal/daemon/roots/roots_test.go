package roots

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/layout"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

func testOwner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

type fakeServers struct {
	mu    sync.Mutex
	info  map[string]server.FileServer
	calls []string
}

func (f *fakeServers) FileServer(_ context.Context, id string) (server.FileServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info[id], nil
}

// fakeStorage is the datadir side: a non-mutating check and one live
// identity per server (SPEC-0004 § 1.9, D56, D76).
type fakeStorage struct {
	record     *fakeServers
	codes      map[string]error
	identities map[string]datadir.Identity
}

func (f *fakeStorage) Check(_ context.Context, id string, _ int64) error {
	f.record.mu.Lock()
	defer f.record.mu.Unlock()
	f.record.calls = append(f.record.calls, "check")
	return f.codes[id]
}

func (f *fakeStorage) Identity(id string, limit int64) datadir.Identity {
	f.record.mu.Lock()
	defer f.record.mu.Unlock()
	if i, ok := f.identities[id]; ok {
		return i
	}
	i := datadir.Identity{Policy: fs.NewQuotaPolicy(limit, false), Gate: fs.NewRepairGate()}
	if limit == datadir.Unlimited {
		i.Policy = fs.NewQuotaPolicy(fs.NoQuota, true)
	}
	f.identities[id] = i
	return i
}

// dirLayout keeps data/ and recovery/ under base/<id>.
type dirLayout struct {
	base   string
	record *fakeServers
}

func (l dirLayout) Ensure(_ context.Context, id string) error {
	l.record.mu.Lock()
	l.record.calls = append(l.record.calls, "layout")
	l.record.mu.Unlock()
	for _, d := range []string{l.DataPath(id), l.RecoveryPath(id)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}
func (l dirLayout) DataPath(id string) string     { return filepath.Join(l.base, id, "data") }
func (l dirLayout) RecoveryPath(id string) string { return filepath.Join(l.base, id, "recovery") }

type fixture struct {
	reg     *Registry
	servers *fakeServers
	storage *fakeStorage
	db      *store.Store
	opened  []fs.Config
	mu      sync.Mutex
	base    string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &fixture{servers: &fakeServers{info: map[string]server.FileServer{}}, db: db, base: t.TempDir()}
	f.storage = &fakeStorage{record: f.servers, codes: map[string]error{}, identities: map[string]datadir.Identity{}}
	f.reg = New(Config{Servers: f.servers, Storage: f.storage, Layout: dirLayout{base: f.base, record: f.servers}, Options: fs.Options{Owner: testOwner(), MinFreeBytes: 1}, Ledger: fs.NewLedger(), Manifest: db.Manifest(),
		Open: func(ctx context.Context, path string, cfg fs.Config) (*fs.Root, error) {
			f.mu.Lock()
			f.opened = append(f.opened, cfg)
			f.servers.calls = append(f.servers.calls, "open")
			f.mu.Unlock()
			return fs.New(ctx, path, cfg)
		}})
	t.Cleanup(f.reg.Close)
	return f
}

func (f *fixture) opens() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.opened) }

// AC-20, SPEC-0004 AC-13: lazy open; the non-mutating storage check
// (datadir, replacing SPEC-0002's ensure) and the layout before fs.New with
// the SPEC-0002 options, the identity's live quota policy and repair gate,
// the ledger and the recovery area; sharing; unknown and unprovisioned
// servers; storage codes pass through.
// AC: SPEC-0004 AC-13
// AC: SPEC-0004 AC-20
func TestAcquireEnsuresOpensLazilyAndShares(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	m1 := ids.New(ids.Server)
	f.servers.info[m1] = server.FileServer{Known: true, Provisioned: true, DiskBytes: 64 << 20, Generation: 1}
	if f.opens() != 0 || f.reg.Open(m1) {
		t.Fatal("opened before the first acquisition")
	}
	root, release, err := f.reg.Acquire(ctx, m1)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.servers.calls, ","); got != "check,layout,open" {
		t.Fatal("order", got)
	}
	cfg := f.opened[0]
	if quota, host := cfg.Policy.Get(); quota != 64<<20 || host || cfg.Gate == nil || cfg.Gate != f.storage.identities[m1].Gate || cfg.RootID != m1 || cfg.RecoveryDir != filepath.Join(f.base, m1, "recovery") || cfg.TempManifest == nil || cfg.Ledger == nil || cfg.Options.Owner != testOwner() {
		t.Fatal("fs config", cfg)
	}
	if !root.RecoveryActive() {
		t.Fatal("root without recovery area")
	}
	root2, release2, err := f.reg.Acquire(ctx, m1)
	if err != nil || root2 != root || f.opens() != 1 {
		t.Fatal("not shared", err, f.opens())
	}
	release()
	release()
	release2()
	if _, _, err = f.reg.Acquire(ctx, ids.New(ids.Server)); !errors.Is(err, ErrNotFound) {
		t.Fatal("unknown server", err)
	}
	if _, _, err = f.reg.Acquire(ctx, "../etc"); !errors.Is(err, ErrNotFound) {
		t.Fatal("invalid ID", err)
	}
	pending := ids.New(ids.Server)
	f.servers.info[pending] = server.FileServer{Known: true, DiskBytes: 64 << 20}
	if _, _, err = f.reg.Acquire(ctx, pending); !errors.Is(err, ErrNotReady) {
		t.Fatal("not provisioned", err)
	}
	failed := ids.New(ids.Server)
	f.servers.info[failed] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, VolumeFailed: true, DiskBytes: 64 << 20}
	if _, _, err = f.reg.Acquire(ctx, failed); !errors.Is(err, ErrNotReady) {
		t.Fatal("failed volume", err)
	}
	for code, want := range map[string]string{"storage_migration_required": "storage_migration_required", "storage_failed": "storage_failed", "server_not_ready": "server_not_ready"} {
		id := ids.New(ids.Server)
		f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 64 << 20}
		f.storage.codes[id] = runtime.Failure(code)
		if _, _, err = f.reg.Acquire(ctx, id); runtime.Code(err) != want {
			t.Fatalf("%s: %v", code, err)
		}
	}
	// Unlimited disk (D40): the root uses NoQuota with the host account.
	unlimited := ids.New(ids.Server)
	f.servers.info[unlimited] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: datadir.Unlimited}
	_, release, err = f.reg.Acquire(ctx, unlimited)
	if err != nil {
		t.Fatal(err)
	}
	if q, host := f.opened[len(f.opened)-1].Policy.Get(); q != fs.NoQuota || !host {
		t.Fatal("unlimited policy", q, host)
	}
	release()
}

// SPEC-0004 D56: a changed limit of the same generation keeps the root; the
// shared policy changes live for every handle.
func TestLiveQuotaPolicyKeepsTheRoot(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id := ids.New(ids.Server)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 64 << 20, Generation: 1}
	root, release, err := f.reg.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	f.storage.identities[id].Policy.Set(32<<20, false)
	f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 32 << 20, Generation: 1}
	again, release2, err := f.reg.Acquire(ctx, id)
	if err != nil || again != root || root.QuotaBytes() != 32<<20 {
		t.Fatal("live policy", err, root.QuotaBytes())
	}
	release2()
}

// AC-20: the owner comes from the central resolver, for a remapped and a
// native node (D32); nothing in the registry computes an ID.
// AC: SPEC-0003 AC-20
func TestOwnerFromResolverRemappedAndNative(t *testing.T) {
	for name, mapping := range map[string]idmap.Mapping{
		"native":   {},
		"remapped": {Remapped: true, UIDBase: 100000, UIDSize: 65536, GIDBase: 100000, GIDSize: 65536},
	} {
		t.Run(name, func(t *testing.T) {
			ids988, err := mapping.HostIDs(idmap.IDs{UID: 988, GID: 988})
			if err != nil {
				t.Fatal(err)
			}
			var got fs.Options
			servers := &fakeServers{info: map[string]server.FileServer{}}
			id := ids.New(ids.Server)
			servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 1 << 30}
			reg := New(Config{Servers: servers, Layout: dirLayout{base: t.TempDir(), record: servers}, Options: fs.Options{Owner: fs.Owner{UID: ids988.UID, GID: ids988.GID}},
				Open: func(_ context.Context, _ string, cfg fs.Config) (*fs.Root, error) {
					got = cfg.Options
					return nil, errors.New("not opened in this test")
				}})
			defer reg.Close()
			_, _, _ = reg.Acquire(context.Background(), id)
			want := fs.Owner{UID: 988, GID: 988}
			if name == "remapped" {
				want = fs.Owner{UID: 100988, GID: 100988}
			}
			if got.Owner != want {
				t.Fatal(got.Owner, want)
			}
		})
	}
}

// AC-20: idle close 10 min after the last release; a new quota (generation)
// gets a new root while the old one serves its holder; reconciliation every
// 5 min ± 30 s while open.
// AC: SPEC-0003 AC-20
func TestIdleCloseGenerationAndReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		id := ids.New(ids.Server)
		f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 64 << 20, Generation: 1}
		root, release, err := f.reg.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, _, first := root.UsageState()
		if err = os.WriteFile(filepath.Join(f.base, id, "data", "external"), make([]byte, 1<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(ReconcileEvery + ReconcileJitter + time.Second)
		used, quota, at, ok := f.reg.Usage(id)
		if !ok || !at.After(first) || used < 1<<20 || quota != 64<<20 {
			t.Fatal("not reconciled", used, at, first)
		}
		// New generation with another quota: a new root; the old stays open
		// for its holder and closes on release.
		// The quota is the identity's live policy (SPEC-0004 D56), set by
		// the next start or a resource update; both roots share it.
		f.storage.identities[id].Policy.Set(128<<20, false)
		f.servers.info[id] = server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 128 << 20, Generation: 2}
		newer, releaseNewer, err := f.reg.Acquire(ctx, id)
		if err != nil || newer == root || newer.QuotaBytes() != 128<<20 || root.QuotaBytes() != 128<<20 {
			t.Fatal("generation change", err)
		}
		if _, err = root.Lstat(ctx, "external"); err != nil {
			t.Fatal("old root closed while held", err)
		}
		release()
		synctest.Wait()
		if _, err = root.Lstat(ctx, "external"); !errors.Is(err, fs.ErrClosed) {
			t.Fatal("old root not closed after its last release", err)
		}
		releaseNewer()
		synctest.Sleep(IdleClose - time.Second)
		if !f.reg.Open(id) {
			t.Fatal("closed before 10 min idle")
		}
		synctest.Sleep(2 * time.Second)
		if f.reg.Open(id) {
			t.Fatal("not closed after 10 min idle")
		}
		if _, _, _, ok = f.reg.Usage(id); ok {
			t.Fatal("usage of a closed root")
		}
		if _, release, err = f.reg.Acquire(ctx, id); err != nil {
			t.Fatal("reopen", err)
		}
		release()
	})
}

// --- AC-21: M1 → M3 upgrade with the real server manager ---

// m1Runtime is the Docker of a node upgraded from M1: one labeled, exited
// container. Every mutating call is recorded (there must be none).
type m1Runtime struct {
	mu        sync.Mutex
	container runtime.Container
	mutations []string
}

func (r *m1Runtime) List(context.Context) ([]runtime.Container, error) {
	return []runtime.Container{r.container}, nil
}
func (r *m1Runtime) Find(context.Context, string) (*runtime.Container, error) {
	c := r.container
	return &c, nil
}
func (r *m1Runtime) mutate(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mutations = append(r.mutations, name)
	return runtime.Failure("runtime_failed")
}
func (r *m1Runtime) Create(context.Context, *daemonv1.ServerSpec, runtime.Launch) (*runtime.Container, error) {
	return nil, r.mutate("create")
}
func (r *m1Runtime) Remove(context.Context, string) error { return r.mutate("remove") }
func (r *m1Runtime) Attach(context.Context, string) (runtime.Attachment, error) {
	return nil, r.mutate("attach")
}
func (r *m1Runtime) Start(context.Context, string) error { return r.mutate("start") }
func (r *m1Runtime) Logs(context.Context, string, time.Time, time.Time) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (r *m1Runtime) Signal(context.Context, string, daemonv1.StopSignal) error {
	return r.mutate("signal")
}
func (r *m1Runtime) Kill(context.Context, string) error                { return r.mutate("kill") }
func (r *m1Runtime) Wait(context.Context, string) (int32, error)       { return 0, r.mutate("wait") }
func (r *m1Runtime) SecurityOptions(context.Context) ([]string, error) { return nil, nil }

type dirVolumes struct {
	base    string
	mu      sync.Mutex
	creates []string
}

func (v *dirVolumes) Create(_ context.Context, id string, _ int64, ready func() error) error {
	v.mu.Lock()
	v.creates = append(v.creates, id)
	v.mu.Unlock()
	if err := os.MkdirAll(v.Mountpoint(id), 0o750); err != nil {
		return err
	}
	return ready()
}
func (v *dirVolumes) Remount(context.Context, string, int64) error { return nil }
func (v *dirVolumes) Mountpoint(id string) string                  { return filepath.Join(v.base, id) }

// AC-21 (S8), replaced for SPEC-0004 § 1.9: a state directory and container
// of an M1 daemon (journal pruned, no data directory) → the daemon starts →
// the root registry never provisions: the first acquisition answers
// server_not_ready (the server's next start repairs and provisions it,
// datadir.Prepare); nothing is created and the container is not touched.
// AC: SPEC-0004 AC-21
func TestM1UpgradeAcquisitionWaitsForTheNextStart(t *testing.T) {
	stateDir := t.TempDir()
	db, err := store.Open(context.Background(), stateDir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	spec := &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: "halvo/test-server:m1", StartupArgv: []string{"/halvo-test-server"},
		Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30, Started: &daemonv1.StartedDetection{Substrings: []string{"ready"}}}
	b, err := proto.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(context.Background(), &store.Server{ID: spec.GetServerId(), Spec: b, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, ContainerID: "m1-container"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	rt := &m1Runtime{container: runtime.Container{ID: "m1-container", ServerID: spec.GetServerId(), Generation: 1}}
	volumes := &dirVolumes{base: t.TempDir()}
	owner := testOwner()
	layouts := &layout.Manager{Volumes: volumes, Journal: db, Owner: idmap.IDs{UID: owner.UID, GID: owner.GID}, InUse: func(context.Context, string) (bool, error) { return false, nil }}
	policy, err := runtime.NewPolicy([]string{"halvo/test-server:m1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := server.New(context.Background(), server.Options{Store: db, Runtime: rt, Policy: policy, Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20),
		GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
			return proto.Clone(spec).(*daemonv1.ServerSpec), nil
		},
		Egg: server.EggOptions{Volumes: layouts}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	servers := &fakeServers{info: map[string]server.FileServer{}}
	storage := &fakeStorage{record: servers, codes: map[string]error{spec.GetServerId(): datadir.ErrNotReady}, identities: map[string]datadir.Identity{}}
	reg := New(Config{Servers: manager, Storage: storage, Layout: layouts, Options: fs.Options{Owner: owner, MinFreeBytes: 1}, Ledger: fs.NewLedger(), Manifest: db.Manifest()})
	defer reg.Close()
	if _, _, err = reg.Acquire(context.Background(), spec.GetServerId()); !errors.Is(err, ErrNotReady) {
		t.Fatal("missing data directory", err)
	}
	if len(volumes.creates) != 0 {
		t.Fatal("the registry provisioned a data directory", volumes.creates)
	}
	if len(rt.mutations) != 0 {
		t.Fatal("the container was touched", rt.mutations)
	}
}

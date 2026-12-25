package platform

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// deleteNode wires the server manager, the root registry, the denylists and
// the file operations as Run does, on plain directories and without
// containers.
type deleteNode struct {
	base string
	// entered, when set, holds the next root acquisition until its command
	// is canceled.
	entered chan struct{}
	mu      sync.Mutex
	order   []string
}

func (n *deleteNode) note(s string) { n.mu.Lock(); n.order = append(n.order, s); n.mu.Unlock() }

// The volume, storage and layout sides.
func (n *deleteNode) Create(_ context.Context, id string, _ int64, ready func() error) error {
	if err := n.Ensure(context.Background(), id); err != nil {
		return err
	}
	return ready()
}
func (*deleteNode) Remount(context.Context, string, int64) error { return nil }
func (n *deleteNode) Mountpoint(id string) string                { return n.DataPath(id) }
func (*deleteNode) Check(context.Context, string, int64) error   { return nil }
func (*deleteNode) Identity(_ string, limit int64) datadir.Identity {
	return datadir.Identity{Policy: fs.NewQuotaPolicy(limit, false), Gate: fs.NewRepairGate()}
}
func (n *deleteNode) Ensure(_ context.Context, id string) error {
	for _, d := range []string{n.DataPath(id), n.RecoveryPath(id)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}
func (n *deleteNode) DataPath(id string) string     { return filepath.Join(n.base, id, "data") }
func (n *deleteNode) RecoveryPath(id string) string { return filepath.Join(n.base, id, "recovery") }

// idleRuntime has at most one container, which never runs.
type idleRuntime struct {
	runtime.Runtime
	mu        sync.Mutex
	container *runtime.Container
}

func (r *idleRuntime) List(context.Context) ([]runtime.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.container == nil {
		return nil, nil
	}
	return []runtime.Container{*r.container}, nil
}

func (r *idleRuntime) Find(context.Context, string) (*runtime.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.container, nil
}

func (r *idleRuntime) Create(_ context.Context, s *daemonv1.ServerSpec, _ runtime.Launch) (*runtime.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.container = &runtime.Container{ID: "container", ServerID: s.GetServerId(), Generation: s.GetGeneration()}
	return r.container, nil
}

func (r *idleRuntime) Remove(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.container = nil
	return nil
}

// watchedRoots is the registry, whose acquisitions a test can hold.
type watchedRoots struct {
	*roots.Registry
	n *deleteNode
}

func (w watchedRoots) Acquire(ctx context.Context, id string) (*fs.Root, func(), error) {
	if w.n.entered != nil {
		close(w.n.entered)
		<-ctx.Done()
		w.n.note("deletion ended")
	}
	return w.Registry.Acquire(ctx, id)
}

// watchedWorkers is the worker fence of the server's deletion.
type watchedWorkers struct {
	*fileops.Manager
	n *deleteNode
}

func (w watchedWorkers) CancelServer(ctx context.Context, id string) error {
	err := w.Manager.CancelServer(ctx, id)
	w.n.note("workers stopped")
	return err
}

// The command runs on the registry's root with the denylist of the server's
// egg, and behind the deletion fence: the server's deletion waits for a
// running one and refuses every later one, also after a restart.
//
// Task: TASK-0622 AC-01 AC-02
func TestAttackDeleteServerFilesWiring(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	authority, err := revocation.New(context.Background(), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer authority.Close()
	authority.HelloApplied()
	n := &deleteNode{base: t.TempDir()}
	id := ids.New(ids.Server)
	const image = "halvo/test-server:m1"
	policy, err := runtime.NewPolicy([]string{image}, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := &daemonv1.ServerSpec{ServerId: id, Generation: 1, Runtime: daemonv1.EggRuntime_EGG_RUNTIME_NONE, Cpu: &daemonv1.CpuPlacement{Mode: daemonv1.CpuMode_CPU_MODE_SHARED}, Image: image, StartupArgv: []string{"/halvo-test-server"},
		Limits: &daemonv1.ServerLimits{MemoryBytes: 128 << 20, CpuPercent: 100, DiskBytes: 256 << 20, Pids: 512}, Stop: &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: "stop"}}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 30,
		Started: &daemonv1.StartedDetection{Substrings: []string{"ready"}}, ContainerPort: 25565, FileDenylist: []string{"secret.yml"}}
	denylists := roots.NewDenylists(nil)
	owner := fs.Owner{UID: unix.Geteuid(), GID: unix.Getegid()}
	if owner.UID == 0 {
		owner = fs.Owner{UID: 1000, GID: 1000}
	}
	containers := &idleRuntime{}
	var manager *server.Manager
	var registry *roots.Registry
	var operations *fileops.Manager
	open := func() {
		manager, err = server.New(context.Background(), server.Options{Denylist: denylists.Set, Store: db, Runtime: containers, Policy: policy, DeferDelete: true, Egg: server.EggOptions{Volumes: n},
			Admission: runtime.NewAdmission(func(context.Context) (uint64, error) { return 1 << 50, nil }, 1<<30, 30<<20),
			GetSpec: func(context.Context, string) (*daemonv1.ServerSpec, error) {
				return proto.Clone(spec).(*daemonv1.ServerSpec), nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		registry = roots.New(roots.Config{Denylists: denylists, Servers: manager, Storage: n, Layout: n, Options: fs.Options{Owner: owner, MinFreeBytes: 1}, Ledger: fs.NewLedger(), Manifest: db.Manifest(), CloseSessions: authority.CloseServer})
		operations = &fileops.Manager{Store: db, Manifest: db.Manifest(), Roots: watchedRoots{Registry: registry, n: n}, Authority: authority, Limits: archive.DefaultLimits(), Fenced: registry.FenceWrites}
		if err = fenceDeleted(ctx, manager, authority, operations, registry); err != nil {
			t.Fatal(err)
		}
		manager.EnableDeleteFiles(operations)
	}
	closeAll := func() { manager.Close(); operations.Close(); registry.Close() }
	submit := func(c *daemonv1.Command) (string, error) {
		c.CommandId, c.ExpiresAt = ids.New(ids.Command), timestamppb.New(time.Now().Add(time.Hour))
		_, err := manager.Submit(ctx, c)
		return c.GetCommandId(), err
	}
	finished := func(command string) *daemonv1.CommandResult {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for tick := time.NewTicker(5 * time.Millisecond); ; {
			c, e := db.Command(wait, command)
			if e != nil {
				t.Fatal(e)
			}
			if c != nil && c.Phase == "done" {
				return c.Result()
			}
			select {
			case e = <-manager.Errors:
				t.Fatal(e)
			case <-wait.Done():
				t.Fatal("the command does not finish")
			case <-tick.C:
			}
		}
	}
	remove := func(paths ...string) *daemonv1.Command {
		return &daemonv1.Command{Action: &daemonv1.Command_DeleteServerFiles{DeleteServerFiles: &daemonv1.DeleteServerFiles{ServerId: id, Paths: paths}}}
	}

	open()
	defer func() { closeAll() }()
	command, err := submit(&daemonv1.Command{Action: &daemonv1.Command_CreateServer{CreateServer: &daemonv1.CreateServer{ServerId: id, Generation: 1}}})
	if err != nil || finished(command).GetErrorCode() != "" {
		t.Fatal("create", err, finished(command))
	}
	for _, name := range []string{"logs/a.log", "secret.yml", "world/secret.yml", "world/level.dat"} {
		p := filepath.Join(n.DataPath(id), name)
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command, err = submit(remove("logs", "secret.yml", "../recovery", "world"))
	if err != nil {
		t.Fatal(err)
	}
	want := &daemonv1.DeleteServerFilesOutcome{Results: []*daemonv1.DeletedServerPath{
		{DeletedEntries: 2}, {ErrorCode: "file_denied"}, {ErrorCode: "validation_failed"}, {ErrorCode: "file_denied", Partial: true, DeletedEntries: 1, KeptEntries: 1}}}
	if r := finished(command); !proto.Equal(r.GetDeleteServerFiles(), want) {
		t.Fatal(r)
	}
	if registry.Acquisitions.Load() != 1 {
		t.Fatal("not one root of the registry", registry.Acquisitions.Load())
	}

	// The server's deletion ends the running file deletion and waits for it.
	n.entered = make(chan struct{})
	manager.EnableDelete(server.DeleteOptions{Workers: watchedWorkers{Manager: operations, n: n}, Sessions: authority, Roots: registry})
	running, err := submit(remove("world"))
	if err != nil {
		t.Fatal(err)
	}
	<-n.entered
	deletion, err := submit(&daemonv1.Command{Action: &daemonv1.Command_DeleteServer{DeleteServer: &daemonv1.DeleteServer{ServerId: id}}})
	if err != nil {
		t.Fatal(err)
	}
	if r := finished(deletion); r.GetErrorCode() != "" {
		t.Fatal(r)
	}
	if r := finished(running); r.GetErrorCode() != "server_deleting" || r.GetDeleteServerFiles() != nil {
		t.Fatal(r)
	}
	n.mu.Lock()
	order := slices.Clone(n.order)
	n.mu.Unlock()
	if !slices.Equal(order, []string{"deletion ended", "workers stopped"}) {
		t.Fatal("the server's deletion did not wait", order)
	}
	n.entered = nil

	for _, restart := range []bool{false, true} {
		if restart {
			closeAll()
			open()
		}
		if _, err = submit(remove("world")); err == nil {
			t.Fatal("a deleted server takes a file deletion")
		}
		if _, err = operations.DeleteFiles(ctx, id, []string{"world"}); runtime.Code(err) != "server_deleting" {
			t.Fatal("not behind the deletion fence", err)
		}
	}
	if _, err = os.Stat(filepath.Join(n.DataPath(id), "world", "secret.yml")); err != nil {
		t.Fatal(err)
	}
}

// Run installs the file operations before the link can deliver a command.
//
// Task: TASK-0622 AC-01
func TestRunEnablesDeleteServerFiles(t *testing.T) {
	b, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, line := range []string{
		"operations := &fileops.Manager{Store: db, Manifest: db.Manifest(), Roots: registry,",
		"operations.Fenced = registry.FenceWrites",
		"fenceDeleted(ctx, manager, authority, operations, registry)",
		"manager.EnableDeleteFiles(operations)",
		"client.Run(",
	} {
		i := strings.Index(string(b), line)
		if i <= last {
			t.Fatalf("%q is missing or in the wrong order", line)
		}
		last = i
	}
}

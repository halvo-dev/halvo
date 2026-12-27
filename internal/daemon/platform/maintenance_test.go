package platform

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/fileops"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

func maintenanceStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type fakePrune struct {
	images  []docker.Image
	used    map[string]bool
	removed []string
}

func (f *fakePrune) Images(context.Context) ([]docker.Image, error)      { return f.images, nil }
func (f *fakePrune) UsedImages(context.Context) (map[string]bool, error) { return f.used, nil }
func (f *fakePrune) RemoveImage(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}

// SPEC-0014 D24: image-prune removes only unused pullable images; exact
// local images, images in use, images a spec names, untagged and foreign
// images stay; --dry-run removes nothing.
func TestImagePruneRemovesOnlyUnusedPulledImages(t *testing.T) {
	set, err := image.NewSet([]string{"halvo/test-server:m1"}, []string{"ghcr.io/pterodactyl/yolks:"})
	if err != nil {
		t.Fatal(err)
	}
	db := maintenanceStore(t)
	server := ids.New(ids.Server)
	spec := &daemonv1.ServerSpec{ServerId: server, Generation: 1, Image: "ghcr.io/pterodactyl/yolks:java_21"}
	b, _ := proto.Marshal(spec)
	if err = db.Commit(context.Background(), &store.Server{ID: server, Spec: b}, nil, nil); err != nil {
		t.Fatal(err)
	}
	rt := &fakePrune{used: map[string]bool{"sha256:used": true}, images: []docker.Image{
		{ID: "sha256:old", Tags: []string{"ghcr.io/pterodactyl/yolks:java_8"}, Size: 100},
		{ID: "sha256:spec", Tags: []string{"ghcr.io/pterodactyl/yolks:java_21"}, Size: 1},
		{ID: "sha256:used", Tags: []string{"ghcr.io/pterodactyl/yolks:java_17"}, Size: 1},
		{ID: "sha256:local", Tags: []string{"halvo/test-server:m1"}, Size: 1},
		{ID: "sha256:foreign", Tags: []string{"postgres:17"}, Size: 1},
		{ID: "sha256:mixed", Tags: []string{"ghcr.io/pterodactyl/yolks:java_11", "postgres:16"}, Size: 1},
		{ID: "sha256:untagged", Size: 1},
	}}
	removed, bytes, _, err := imagePrune(context.Background(), rt, set, db, true)
	if err != nil || removed != 1 || bytes != 100 || len(rt.removed) != 0 {
		t.Fatal("dry run", removed, bytes, rt.removed, err)
	}
	removed, bytes, _, err = imagePrune(context.Background(), rt, set, db, false)
	if err != nil || removed != 1 || bytes != 100 || !slices.Equal(rt.removed, []string{"sha256:old"}) {
		t.Fatal("prune", removed, bytes, rt.removed, err)
	}
}

// pruneSpec stores a server that names img in its spec and, as after a stop
// that removed the container, no container.
func pruneSpec(t *testing.T, db *store.Store, spec *daemonv1.ServerSpec) {
	t.Helper()
	spec.ServerId, spec.Generation = ids.New(ids.Server), 1
	b, err := proto.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(context.Background(), &store.Server{ID: spec.ServerId, Spec: b}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// A server or installer image named by digest is in use under every tag the
// image has, whether or not a container exists.
//
// Task: TASK-0581 (negative case 1)
func TestImagePruneKeepsImagesNamedByDigest(t *testing.T) {
	set, err := image.NewSet(nil, []string{"ghcr.io/pterodactyl/yolks:", "ghcr.io/pterodactyl/installers:"})
	if err != nil {
		t.Fatal(err)
	}
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	db := maintenanceStore(t)
	pruneSpec(t, db, &daemonv1.ServerSpec{Image: "ghcr.io/pterodactyl/yolks@" + digest("a"),
		Install: &daemonv1.InstallSpec{Image: "ghcr.io/pterodactyl/installers:debian@" + digest("b")}})
	rt := &fakePrune{images: []docker.Image{
		{ID: digest("1"), Tags: []string{"ghcr.io/pterodactyl/yolks:java_21"}, Digests: []string{"ghcr.io/pterodactyl/yolks@" + digest("a")}, Size: 1},
		{ID: digest("2"), Tags: []string{"ghcr.io/pterodactyl/installers:alpine"}, Digests: []string{"ghcr.io/pterodactyl/installers@" + digest("b")}, Size: 1},
		{ID: digest("3"), Tags: []string{"ghcr.io/pterodactyl/yolks:java_8"}, Digests: []string{"ghcr.io/pterodactyl/yolks@" + digest("c")}, Size: 1},
	}}
	if _, _, _, err = imagePrune(context.Background(), rt, set, db, false); err != nil || !slices.Equal(rt.removed, []string{digest("3")}) {
		t.Fatalf("removed %v, %v", rt.removed, err)
	}
}

// A stored spec that cannot be read hides which images its server uses, so
// the prune stops before it removes anything.
//
// Task: TASK-0581 (negative case 1)
func TestImagePruneStopsAtAnUnreadableSpec(t *testing.T) {
	set, err := image.NewSet(nil, []string{"ghcr.io/pterodactyl/yolks:"})
	if err != nil {
		t.Fatal(err)
	}
	db := maintenanceStore(t)
	server := ids.New(ids.Server)
	if err = db.Commit(context.Background(), &store.Server{ID: server, Spec: []byte{0xff}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		rt := &fakePrune{images: []docker.Image{{ID: "sha256:old", Tags: []string{"ghcr.io/pterodactyl/yolks:java_8"}, Size: 1}}}
		removed, _, _, err := imagePrune(context.Background(), rt, set, db, dryRun)
		if err == nil || !strings.Contains(err.Error(), server) || removed != 0 || len(rt.removed) != 0 {
			t.Errorf("dry run %v: removed %d %v, error %v", dryRun, removed, rt.removed, err)
		}
	}
}

type fakeTasks struct {
	tasks   []runtime.TaskState
	status  map[string]string
	removed []string
}

func (f *fakeTasks) ListTasks(context.Context) ([]runtime.TaskState, error) { return f.tasks, nil }
func (f *fakeTasks) InspectTask(_ context.Context, name string) (*runtime.TaskState, error) {
	for _, t := range f.tasks {
		if t.Name == name {
			t.Status = f.status[name]
			return &t, nil
		}
	}
	return nil, nil
}
func (f *fakeTasks) RemoveTask(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}

// SPEC-0014 D24: cleanup removes exited installer and fixup containers of
// no open install (never a running one or one of an open install) and the
// final file-operation journals older than 24 h.
func TestCleanupInstallContainersAndJournals(t *testing.T) {
	db := maintenanceStore(t)
	ctx := context.Background()
	server, open, done := ids.New(ids.Server), ids.New(ids.Command), ids.New(ids.Command)
	if _, _, err := db.Accept(ctx, &store.Command{ID: open, ServerID: server, Action: "install", Phase: "accepted"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rt := &fakeTasks{status: map[string]string{}}
	old := time.Now().Add(-time.Hour)
	add := func(name, status string) {
		rt.tasks = append(rt.tasks, runtime.TaskState{ID: "id-" + name, Name: name, Created: old})
		rt.status[name] = status
	}
	add("halvo-"+server+"-install-"+open, runtime.TaskExited)
	add("halvo-"+server+"-install-"+done, runtime.TaskExited)
	add("halvo-"+server+"-fixup-"+done+"-2", runtime.TaskDead)
	add("halvo-"+server+"-install-"+ids.New(ids.Command), runtime.TaskRunning)
	add("halvo-not-a-task", runtime.TaskExited)
	// Review L3: a container just created (before its command is seen)
	// is never removed.
	fresh := "halvo-" + server + "-install-" + ids.New(ids.Command)
	rt.tasks = append(rt.tasks, runtime.TaskState{ID: "id-" + fresh, Name: fresh, Created: time.Now()})
	rt.status[fresh] = runtime.TaskCreated
	now := time.Now()
	oldOp := &store.FileOperation{ID: ids.New(ids.FileOperation), ServerID: server, Kind: "compress", State: store.OpSucceeded, CreatedAt: now.Add(-48 * time.Hour), FinishedAt: now.Add(-47 * time.Hour)}
	freshOp := &store.FileOperation{ID: ids.New(ids.FileOperation), ServerID: server, Kind: "pull", State: store.OpFailed, CreatedAt: now, FinishedAt: now}
	for _, op := range []*store.FileOperation{oldOp, freshOp} {
		if err := db.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	containers, journals, err := cleanup(ctx, rt, db, now)
	if err != nil || containers != 2 || journals != 1 {
		t.Fatal(containers, journals, err)
	}
	if !slices.Equal(rt.removed, []string{"id-halvo-" + server + "-install-" + done, "id-halvo-" + server + "-fixup-" + done + "-2"}) {
		t.Fatal("removed", rt.removed)
	}
	if op, _ := db.FileOperation(ctx, oldOp.ID); op != nil {
		t.Fatal("old journal kept")
	}
	if op, _ := db.FileOperation(ctx, freshOp.ID); op == nil {
		t.Fatal("fresh journal removed")
	}
}

func TestTaskCommand(t *testing.T) {
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	for name, want := range map[string]string{
		"halvo-" + server + "-install-" + command:      command,
		"halvo-" + server + "-fixup-" + command + "-3": command,
		"halvo-" + server + "-install-cmd_x":           "",
		"halvo-" + server:                              "",
		"other":                                        "",
	} {
		if got := taskCommand(name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

type fakeManifest struct{ records []fs.TempRecord }

func (f fakeManifest) StaleOperationTemps(context.Context, time.Time) ([]fs.TempRecord, error) {
	return f.records, nil
}

type failingRoots struct{}

func (failingRoots) Acquire(context.Context, string) (*fs.Root, func(), error) {
	return nil, nil, errors.New("not ready")
}

// The sweep records nothing when it removed nothing; the maintenance
// events carry neither a server nor a user (D64).
func TestSweepAndMaintenanceEvents(t *testing.T) {
	db := maintenanceStore(t)
	recorder := &activity.Recorder{Sink: db}
	s := &tempSweeper{manifest: fakeManifest{records: []fs.TempRecord{{RootID: ids.New(ids.Server), Name: "x"}}}, roots: failingRoots{}, recorder: recorder, logger: slog.Default()}
	if n := s.sweep(context.Background(), time.Now()); n != 0 {
		t.Fatal(n)
	}
	ev, err := activity.Cleanup(time.Now(), 1, 2, 3)
	recorder.Maintenance(context.Background(), ev, err)
	ev, err = activity.ImagePrune(time.Now(), 4, 5, true)
	recorder.Maintenance(context.Background(), ev, err)
	batch, _, err := db.ActivityBatch(context.Background())
	if err != nil || batch == nil || len(batch.GetEvents()) != 2 {
		t.Fatal(batch, err)
	}
	for _, ev := range batch.GetEvents() {
		if ev.GetServerId() != "" || ev.GetUserId() != "" || (ev.GetEvent() != string(gen.NodeMaintenanceCleanup) && ev.GetEvent() != string(gen.NodeMaintenanceImagePrune)) {
			t.Fatalf("event %v", ev)
		}
	}
	// A server event without a server stays refused.
	if _, err = activity.PathEvent(gen.ServerFileDownload, activity.Meta{}, 1, []string{"a"}); err == nil {
		t.Fatal("server event without a server accepted")
	}
}

// SPEC-0014 D76: the pull deny list holds the wildcard daemon and Docker
// ports and the protected tuples.
func TestPullDeny(t *testing.T) {
	settings := &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "203.0.113.7", Port: 5432}, {Port: 8080}, {Address: "::", Port: 1}, {Address: "0.0.0.0", Port: 2}, {Address: "::ffff:198.51.100.9", Port: 3}}}
	deny, err := pullDeny([]uint16{8443, 2022}, settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0.0.0.0:8443", "[::]:8443", "0.0.0.0:2022", "0.0.0.0:2375", "0.0.0.0:2376", "203.0.113.7:5432", "0.0.0.0:8080", "[::]:8080",
		"0.0.0.0:1", "[::]:1", "0.0.0.0:2", "[::]:2", "198.51.100.9:3"} {
		if !slices.Contains(deny, netip.MustParseAddrPort(want)) {
			t.Errorf("missing %s in %v", want, deny)
		}
	}
	// Review L2: an unusable tuple fails closed, never drops its port.
	for _, bad := range []*daemonv1.ProtectedTuple{{Address: "fe80::1%eth0", Port: 5}, {Address: "not-an-ip", Port: 5}, {Address: "10.0.0.1", Port: 0}, {Address: "10.0.0.1", Port: 70000}} {
		if _, err := pullDeny(nil, &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{bad}}); !errors.Is(err, fileops.ErrPullUnavailable) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	p := &publicPulls{own: []uint16{8443}}
	if _, err := p.client(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.settings = func(context.Context) (*daemonv1.NodeSettings, error) {
		return &daemonv1.NodeSettings{ProtectedTuples: []*daemonv1.ProtectedTuple{{Address: "bogus", Port: 1}}}, nil
	}
	res, err := p.Do(httptestRequest(t))
	if res != nil {
		_ = res.Body.Close()
	}
	if !errors.Is(err, fileops.ErrPullUnavailable) {
		t.Fatal("a bad tuple sent the request", err)
	}
}

func httptestRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

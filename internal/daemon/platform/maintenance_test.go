package platform

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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
	refused map[string]bool
	removed []string
	// between runs after the first question and before the second one.
	between func(id string)
}

func (f *fakePrune) Images(context.Context) ([]docker.Image, error) {
	out := slices.Clone(f.images)
	for i := range out {
		out[i].InUse = f.used[out[i].ID]
	}
	return out, nil
}

func (f *fakePrune) RemoveImage(ctx context.Context, id string, unused func(context.Context, docker.Image) (bool, error)) (bool, error) {
	if f.between != nil {
		f.between(id)
	}
	images, _ := f.Images(ctx)
	i := slices.IndexFunc(images, func(img docker.Image) bool { return img.ID == id })
	if ok, err := unused(ctx, images[i]); err != nil || !ok {
		return false, err
	}
	if f.refused[id] {
		return false, errors.New("conflict: image is being used by a container")
	}
	f.removed = append(f.removed, id)
	return true, nil
}

func imagePrune(ctx context.Context, rt pruneRuntime, set *image.Set, db *store.Store, dryRun bool) (pruneResult, error) {
	return imagePruner{rt: rt, set: set, db: db}.run(ctx, dryRun, time.Hour)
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
	res, err := imagePrune(context.Background(), rt, set, db, true)
	if err != nil || res.removed != 1 || res.reclaimed != 100 || len(rt.removed) != 0 {
		t.Fatal("dry run", res, rt.removed, err)
	}
	res, err = imagePrune(context.Background(), rt, set, db, false)
	if err != nil || res.removed != 1 || res.reclaimed != 100 || !slices.Equal(rt.removed, []string{"sha256:old"}) {
		t.Fatal("prune", res, rt.removed, err)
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
	if _, err = imagePrune(context.Background(), rt, set, db, false); err != nil || !slices.Equal(rt.removed, []string{digest("3")}) {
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
		res, err := imagePrune(context.Background(), rt, set, db, dryRun)
		if err == nil || !strings.Contains(err.Error(), server) || runtime.Code(err) != "storage_failed" || res.removed != 0 || len(rt.removed) != 0 {
			t.Errorf("dry run %v: removed %d %v, error %v", dryRun, res.removed, rt.removed, err)
		}
	}
}

const yolks = "ghcr.io/pterodactyl/yolks"

func pullSet(t *testing.T) *image.Set {
	t.Helper()
	set, err := image.NewSet([]string{yolks + ":local"}, []string{yolks + ":"})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// What Docker lists of an image, and what the prune does with it: the tag of
// a removed image, or its ID without one, and never an image that Halvo did
// not pull. A dry run reports exactly what the prune removes.
//
// Task: TASK-0581 AC-01, negative case 1
func TestImagePruneByTheNamesOfAnImage(t *testing.T) {
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	rt := &fakePrune{refused: map[string]bool{digest("9"): true}, images: []docker.Image{
		{ID: digest("1"), Tags: []string{yolks + ":java_8"}, Digests: []string{yolks + "@" + digest("1")}, Size: 1},
		{ID: digest("2"), Digests: []string{yolks + "@" + digest("2")}, Size: 10}, // pulled by a digest, or its tag moved on
		{ID: digest("3"), Size: 100}, // no name: nobody knows who made it
		{ID: digest("4"), Tags: []string{yolks + ":java_4"}, Digests: []string{"docker.io/library/debian@" + digest("4")}, Size: 100}, // another software pulled it, too
		{ID: digest("5"), Tags: []string{yolks + ":local"}, Digests: []string{yolks + "@" + digest("5")}, Size: 100},                  // an exact image of the operator
		{ID: digest("6"), Tags: []string{yolks + ":a", yolks + ":b"}, Digests: []string{yolks + "@" + digest("6")}, Size: 100},        // Docker refuses it
		{ID: digest("7"), Digests: []string{"<none>@<none>"}, Size: 100},
		{ID: digest("8"), Tags: []string{"ghcr.io/pterodactyl/yolks-of-another:1"}, Size: 100},
	}}
	db := maintenanceStore(t)
	want := pruneResult{removed: 2, reclaimed: 11, images: []string{yolks + ":java_8", digest("2")}, kept: []string{yolks + ":a, " + yolks + ":b, " + yolks + "@" + digest("6") + ": the image has several names"}}
	for _, dryRun := range []bool{true, false} {
		if got, err := imagePrune(t.Context(), rt, pullSet(t), db, dryRun); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("dry run %v: %+v, %v, want %+v", dryRun, got, err, want)
		}
	}
	if !slices.Equal(rt.removed, []string{digest("1"), digest("2")}) {
		t.Errorf("removed %v", rt.removed)
	}
	rt.images = []docker.Image{{ID: digest("9"), Tags: []string{yolks + ":java_9"}, Size: 100}}
	got, err := imagePrune(t.Context(), rt, pullSet(t), db, false)
	if want := (pruneResult{kept: []string{yolks + ":java_9: conflict: image is being used by a container"}}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a refused image: %+v, %v, want %+v", got, err, want)
	}
}

// The images of every server on the node stay, whatever its state and with
// or without a container: running, stopped, being installed, being restored
// or on its way here with a transfer.
//
// Task: TASK-0581 negative case 1
func TestImagePruneKeepsTheImagesOfEveryServer(t *testing.T) {
	db := maintenanceStore(t)
	rt := &fakePrune{}
	image := func(name string) string {
		rt.images = append(rt.images, docker.Image{ID: "sha256:" + name, Tags: []string{yolks + ":" + name}, Size: 1})
		return yolks + ":" + name
	}
	for name := range daemonv1.ServerState_value {
		spec := &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Image: image(strings.ToLower(name)), Install: &daemonv1.InstallSpec{Image: image(strings.ToLower(name) + "-installer")}}
		b, err := proto.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err = db.Commit(t.Context(), &store.Server{ID: spec.GetServerId(), Spec: b, State: daemonv1.ServerState(daemonv1.ServerState_value[name])}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	incoming := &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Image: image("transferred")}
	b, err := proto.Marshal(incoming)
	if err != nil {
		t.Fatal(err)
	}
	journal := &store.TransferJournal{TransferID: ids.New(ids.Transfer), ServerID: incoming.GetServerId(), Side: store.TransferTarget, Attempt: 1, Phase: store.TransferClaimed, Spec: b}
	if err = db.SaveTransfer(t.Context(), journal, nil); err != nil {
		t.Fatal(err)
	}
	image("unused")
	res, err := imagePrune(t.Context(), rt, pullSet(t), db, false)
	if err != nil || !slices.Equal(res.images, []string{yolks + ":unused"}) || !slices.Equal(rt.removed, []string{"sha256:unused"}) {
		t.Fatalf("removed %v, %+v, %v", rt.removed, res, err)
	}
	journal.Spec = []byte{0xff}
	if err = db.SaveTransfer(t.Context(), journal, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = imagePrune(t.Context(), rt, pullSet(t), db, true); err == nil || !strings.Contains(err.Error(), journal.ServerID) {
		t.Fatalf("an unreadable spec of a transfer: %v", err)
	}
}

// A server that appears between the look at the images and a removal keeps
// its image: the prune asks again for every image, and an answer that is not
// possible any more ends it with what it removed so far.
//
// Task: TASK-0581 negative case 1
func TestImagePruneAsksAgainBeforeEveryRemoval(t *testing.T) {
	db := maintenanceStore(t)
	images := []docker.Image{{ID: "sha256:1", Tags: []string{yolks + ":1"}, Size: 1}, {ID: "sha256:2", Tags: []string{yolks + ":2"}, Size: 1}, {ID: "sha256:3", Tags: []string{yolks + ":3"}, Size: 1}}
	rt := &fakePrune{images: images, between: func(id string) {
		if id == "sha256:2" {
			pruneSpec(t, db, &daemonv1.ServerSpec{Image: yolks + ":2"})
		}
	}}
	res, err := imagePrune(t.Context(), rt, pullSet(t), db, false)
	if err != nil || !slices.Equal(rt.removed, []string{"sha256:1", "sha256:3"}) || res.removed != 2 || len(res.kept) != 0 {
		t.Fatalf("removed %v, %+v, %v", rt.removed, res, err)
	}
	broken := ids.New(ids.Server)
	rt = &fakePrune{images: images, between: func(id string) {
		if id == "sha256:3" {
			if err := db.Commit(t.Context(), &store.Server{ID: broken, Spec: []byte{0xff}}, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
	}}
	res, err = imagePrune(t.Context(), rt, pullSet(t), db, false)
	if err == nil || !strings.Contains(err.Error(), broken) || !slices.Equal(rt.removed, []string{"sha256:1"}) || res.removed != 1 {
		t.Fatalf("removed %v, %+v, %v", rt.removed, res, err)
	}
}

// Task: TASK-0581 AC-01
func TestImagePruneEndsWithItsBudget(t *testing.T) {
	db := maintenanceStore(t)
	synctest.Test(t, func(t *testing.T) {
		rt := &fakePrune{images: []docker.Image{{ID: "sha256:1", Tags: []string{yolks + ":1"}}, {ID: "sha256:2", Tags: []string{yolks + ":2"}}, {ID: "sha256:3", Tags: []string{yolks + ":3"}}},
			between: func(string) { synctest.Sleep(time.Minute) }}
		res, err := imagePruner{rt: rt, set: pullSet(t), db: db}.run(t.Context(), false, 2*time.Minute)
		if err != nil || res.removed != 2 || len(rt.removed) != 2 {
			t.Fatalf("removed %v, %+v, %v", rt.removed, res, err)
		}
	})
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

// A daemon that was killed while it looked at an image leaves a container that
// never ran. Cleanup removes it, but not the one of a start that is open and not
// one that is new.
// Task: TASK-0558 AC-02
func TestCleanupLookContainers(t *testing.T) {
	db := maintenanceStore(t)
	server, open := ids.New(ids.Server), ids.New(ids.Command)
	if _, _, err := db.Accept(t.Context(), &store.Command{ID: open, ServerID: server, Action: "start", Phase: "accepted"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rt := &fakeTasks{status: map[string]string{}}
	add := func(command string, age time.Duration) string {
		name := "halvo-" + server + "-look-" + command
		rt.tasks = append(rt.tasks, runtime.TaskState{ID: "id-" + name, Name: name, Created: time.Now().Add(-age)})
		rt.status[name] = runtime.TaskCreated
		return "id-" + name
	}
	add(open, time.Hour)
	add(ids.New(ids.Command), time.Minute)
	left := add(ids.New(ids.Command), time.Hour)
	containers, _, err := cleanup(t.Context(), rt, db, time.Now())
	if err != nil || containers != 1 || !slices.Equal(rt.removed, []string{left}) {
		t.Fatalf("removed %d: %v %v", containers, rt.removed, err)
	}
}

func TestTaskCommand(t *testing.T) {
	server, command := ids.New(ids.Server), ids.New(ids.Command)
	for name, want := range map[string]string{
		"halvo-" + server + "-install-" + command:      command,
		"halvo-" + server + "-fixup-" + command + "-3": command,
		"halvo-" + server + "-look-" + command:         command,
		"halvo-" + server + "-install-cmd_x":           "",
		"halvo-" + server + "-look-cmd_x":              "",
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
	p := &publicPulls{own: func() []uint16 { return []uint16{8443} }}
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

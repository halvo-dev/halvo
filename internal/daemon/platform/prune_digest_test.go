package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
)

// indexRegistry is a registry with multi-arch images: it serves manifests by
// digest or tag, in any repository.
type indexRegistry map[string]string

// add publishes an image for two platforms and returns the digest of its
// index, which people copy into a spec, and that of its linux/amd64 image.
func (r indexRegistry) add(name string) (index, platform string) {
	publish := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		digest := "sha256:" + hex.EncodeToString(sum[:])
		r[digest] = body
		return digest
	}
	manifest := func(arch string) string {
		sum := sha256.Sum256([]byte(name + arch))
		return publish(`{"schemaVersion":2,"config":{"digest":"sha256:` + hex.EncodeToString(sum[:]) + `","size":1},"layers":[]}`)
	}
	arm, amd := manifest("arm64"), manifest("amd64")
	entry := func(arch, digest string) string {
		return `{"digest":"` + digest + `","size":100,"platform":{"os":"linux","architecture":"` + arch + `"}}`
	}
	index = publish(`{"schemaVersion":2,"manifests":[` + entry("arm64", arm) + `,` + entry("amd64", amd) + `]}`)
	r[name] = r[index]
	return index, amd
}

func (r indexRegistry) Do(req *http.Request) (*http.Response, error) {
	body, ok := r[path.Base(req.URL.Path)]
	if !ok {
		return nil, errors.New("no manifest " + req.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// pruneEngine is Docker for a puller and for the prune: a pull records only
// the digest it asked for.
type pruneEngine struct{ fakePrune }

func (e *pruneEngine) find(ref string) *docker.Image {
	for i, img := range e.images {
		if slices.Contains(img.Tags, ref) || slices.Contains(img.Digests, ref) {
			return &e.images[i]
		}
	}
	return nil
}

func (e *pruneEngine) Present(_ context.Context, ref string) (bool, error) {
	return e.find(ref) != nil, nil
}

func (e *pruneEngine) Pull(_ context.Context, ref string, _ *image.Credential) error {
	if e.find(ref) == nil {
		_, digest, _ := strings.Cut(ref, "@")
		e.images = append(e.images, docker.Image{ID: digest, Digests: []string{ref}, Size: 1})
	}
	return nil
}

func (e *pruneEngine) Tag(_ context.Context, source, target string) error {
	img := e.find(source)
	img.Tags = append(img.Tags, target)
	return nil
}

type freeDisk struct{}

func (freeDisk) Hold(context.Context, string, uint64) error { return nil }
func (freeDisk) Unhold(string)                              {}

func (e *pruneEngine) puller(t *testing.T, registry indexRegistry) *image.Puller {
	t.Helper()
	return &image.Puller{Set: pullSet(t), Engine: e, Registry: image.Registry{Client: registry, Platform: image.Platform{OS: "linux", Architecture: "amd64"}}, Disk: freeDisk{}}
}

// A spec names the digest of a multi-arch index, the daemon pulls the image of
// its platform, and Docker knows only that one's digest. The image stays: with
// the pair the daemon stored, alone; without it (a daemon that did not store
// it yet or never did) together with everything else that it could be.
//
// Task: TASK-0581 negative case 1
func TestImagePruneKeepsTheImageOfAMultiArchDigest(t *testing.T) {
	registry := indexRegistry{}
	index, platform := registry.add("java_21")
	for name, spec := range map[string]*daemonv1.ServerSpec{
		"digest":         {Image: yolks + "@" + index},
		"tag and digest": {Image: yolks + ":java_21@" + index},
		"installer":      {Image: yolks + ":local", Install: &daemonv1.InstallSpec{Image: yolks + "@" + index}},
	} {
		for _, known := range []bool{false, true} {
			rt := &pruneEngine{fakePrune{images: []docker.Image{
				{ID: "sha256:tagged", Tags: []string{yolks + ":java_8"}, Digests: []string{yolks + "@sha256:" + strings.Repeat("8", 64)}, Size: 1},
				{ID: "sha256:elsewhere", Tags: []string{installers + ":debian"}, Size: 1},
			}}}
			ref := spec.GetImage()
			if spec.GetInstall() != nil {
				ref = spec.GetInstall().GetImage()
			}
			_, digest, err := rt.puller(t, registry).Ensure(t.Context(), "srv", ref)
			if err != nil || digest != platform || rt.find(yolks+"@"+platform) == nil || rt.find(yolks+"@"+index) != nil {
				t.Fatalf("%s: pulled %s, %v, %+v", name, digest, err, rt.images)
			}
			db := maintenanceStore(t)
			server := &store.Server{ID: ids.New(ids.Server)}
			spec.ServerId, spec.Generation = server.ID, 1
			if server.Spec, err = proto.Marshal(spec); err != nil {
				t.Fatal(err)
			}
			want, kept := []string{"sha256:elsewhere"}, 2
			if known {
				server.PulledDigests = map[string]string{index: platform}
				want, kept = []string{"sha256:tagged", "sha256:elsewhere"}, 0
			}
			if err = db.Commit(t.Context(), server, nil, nil); err != nil {
				t.Fatal(err)
			}
			set, err := image.NewSet([]string{yolks + ":local"}, []string{yolks + ":", installers + ":"})
			if err != nil {
				t.Fatal(err)
			}
			for _, dryRun := range []bool{true, false} {
				res, err := imagePrune(t.Context(), rt, set, db, dryRun)
				if err != nil || res.removed != int64(len(want)) || len(res.kept) != kept {
					t.Errorf("%s, known %v, dry run %v: %+v, %v", name, known, dryRun, res, err)
				}
			}
			if !slices.Equal(rt.removed, want) {
				t.Errorf("%s, known %v: removed %v, want %v", name, known, rt.removed, want)
			}
		}
	}
}

const installers = "ghcr.io/pterodactyl/installers"

// Server A pulls, server B pulls, and the prune runs before A has a
// container: neither image goes, whether or not A's pair is stored yet. Once
// both are stored, an image that nobody names goes again.
//
// Task: TASK-0581 negative case 1
func TestImagePruneBetweenTwoPulls(t *testing.T) {
	registry := indexRegistry{}
	db, rt := maintenanceStore(t), &pruneEngine{}
	puller := rt.puller(t, registry)
	servers := map[string]*store.Server{}
	start := func(name string) {
		index, _ := registry.add(name)
		spec := &daemonv1.ServerSpec{ServerId: ids.New(ids.Server), Generation: 1, Image: yolks + "@" + index}
		b, err := proto.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		servers[name] = &store.Server{ID: spec.GetServerId(), Spec: b}
		if err = db.Commit(t.Context(), servers[name], nil, nil); err != nil {
			t.Fatal(err)
		}
		_, digest, err := puller.Ensure(t.Context(), spec.GetServerId(), spec.GetImage())
		if err != nil {
			t.Fatal(err)
		}
		servers[name].PulledDigests = map[string]string{index: digest}
	}
	prune := func(when string, want ...string) {
		t.Helper()
		rt.removed = nil
		if _, err := imagePrune(t.Context(), rt, pullSet(t), db, false); err != nil || !slices.Equal(rt.removed, want) {
			t.Errorf("%s: removed %v, %v, want %v", when, rt.removed, err, want)
		}
	}
	start("a")
	start("b")
	prune("nothing stored")
	if err := db.Commit(t.Context(), servers["b"], nil, nil); err != nil {
		t.Fatal(err)
	}
	prune("only the pair of b stored")
	if err := db.Commit(t.Context(), servers["a"], nil, nil); err != nil {
		t.Fatal(err)
	}
	unused, _ := registry.add("c")
	_, digest, err := puller.Ensure(t.Context(), "", yolks+"@"+unused)
	if err != nil {
		t.Fatal(err)
	}
	prune("both pairs stored", digest)
}

// An open command holds its image also when the spec names another one by
// then, and before a tag is on the image it pulls. It ends with the command.
//
// Task: TASK-0581 negative case 1
func TestImagePruneKeepsTheImageOfAnOpenCommand(t *testing.T) {
	db := maintenanceStore(t)
	images := map[string]docker.Image{
		"old":    {ID: "sha256:old", Tags: []string{yolks + ":java_17"}, Size: 1},
		"pulled": {ID: "sha256:pulled", Digests: []string{yolks + "@sha256:" + strings.Repeat("a", 64)}, Size: 1},
	}
	c := &store.Command{ID: ids.New(ids.Command), ServerID: ids.New(ids.Server), Action: "start", Phase: "pulling", ReceivedAt: time.Now()}
	for _, tc := range []struct {
		name, image, phase string
		want               []string
	}{
		{"the image of the spec before", yolks + ":java_17", "configuring", []string{"sha256:pulled"}},
		{"a tag that no image has yet", yolks + ":java_21", "pulling", nil},
		{"no image", "", "waiting_ready", []string{"sha256:old", "sha256:pulled"}},
		{"done", yolks + ":java_17", "done", []string{"sha256:old", "sha256:pulled"}},
	} {
		c.Image, c.Phase = tc.image, tc.phase
		if tc.phase == "done" {
			c.CompletedAt = time.Now().Add(time.Minute) // the store lists commands of the current second, too
		}
		if err := db.Commit(t.Context(), nil, []*store.Command{c}, nil); err != nil {
			t.Fatal(err)
		}
		rt := &fakePrune{images: []docker.Image{images["old"], images["pulled"]}}
		if _, err := imagePrune(t.Context(), rt, pullSet(t), db, false); err != nil || !slices.Equal(rt.removed, tc.want) {
			t.Errorf("%s: removed %v, %v, want %v", tc.name, rt.removed, err, tc.want)
		}
	}
}

// halvod maintenance image-prune does not see the daemon's pulls, so it leaves
// images without a tag alone and says how many. That also holds for an image
// that loses its tag after the first question.
//
// Task: TASK-0581 AC-01
func TestImagePruneBesideTheDaemonLeavesUntaggedImages(t *testing.T) {
	db := maintenanceStore(t)
	untagged := func(c string) docker.Image {
		return docker.Image{ID: "sha256:" + c, Digests: []string{yolks + "@sha256:" + strings.Repeat(c, 64)}, Size: 1}
	}
	moved := untagged("c")
	moved.Tags = []string{yolks + ":moved"}
	rt := &fakePrune{images: []docker.Image{untagged("a"), {ID: "sha256:old", Tags: []string{yolks + ":java_8"}, Size: 5}, untagged("b"), moved}}
	rt.between = func(id string) {
		if id == moved.ID {
			rt.images[3].Tags = nil
		}
	}
	recorder := &activity.Recorder{Sink: db, Logger: slog.New(slog.DiscardHandler)}
	var out bytes.Buffer
	code := imagePruner{rt: rt, set: pullSet(t), db: db, besideDaemon: true}.cli(t.Context(), &out, false, recorder)
	if code != 0 || !slices.Equal(rt.removed, []string{"sha256:old"}) {
		t.Fatalf("exit %d, removed %v", code, rt.removed)
	}
	for _, line := range []string{yolks + ":java_8\n", "left 2 unused images without a tag alone", "removed 1 images (5 bytes)\n"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("no %q in\n%s", line, out.String())
		}
	}
}

// failingPrune loses Docker or the store after the first removals.
type failingPrune struct {
	*fakePrune
	db     *store.Store
	t      *testing.T
	broken string
}

func (f failingPrune) RemoveImage(ctx context.Context, id string, unused func(context.Context, docker.Image) (bool, error)) (bool, error) {
	if id == f.broken {
		if err := f.db.Commit(ctx, &store.Server{ID: ids.New(ids.Server), Spec: []byte{0xff}}, nil, nil); err != nil {
			f.t.Fatal(err)
		}
	}
	return f.fakePrune.RemoveImage(ctx, id, unused)
}

// A prune that fails midway says what it removed until then: the command in
// its output and its event, the panel's run in the node's log.
//
// Task: TASK-0581 AC-01
func TestImagePruneThatFailsMidwayReportsWhatItRemoved(t *testing.T) {
	images := []docker.Image{{ID: "sha256:2", Tags: []string{yolks + ":2"}, Size: 20}, {ID: "sha256:1", Tags: []string{yolks + ":1"}, Size: 1}, {ID: "sha256:3", Tags: []string{yolks + ":3"}, Size: 300}}
	setup := func() (imagePruner, *store.Store) {
		db := maintenanceStore(t)
		return imagePruner{rt: failingPrune{&fakePrune{images: images}, db, t, "sha256:3"}, set: pullSet(t), db: db}, db
	}

	p, db := setup()
	var out bytes.Buffer
	if code := p.cli(t.Context(), &out, false, &activity.Recorder{Sink: db, Logger: slog.New(slog.DiscardHandler)}); code != 1 {
		t.Errorf("exit %d", code)
	}
	if want := yolks + ":1\n" + yolks + ":2\nremoved 2 images (21 bytes)\nhalvod maintenance image-prune: "; !strings.HasPrefix(out.String(), want) {
		t.Errorf("output\n%s\nwant\n%s", out.String(), want)
	}
	batch, _, err := db.ActivityBatch(t.Context())
	if err != nil || len(batch.GetEvents()) != 1 {
		t.Fatalf("events %v, %v", batch.GetEvents(), err)
	}
	want, err := activity.ImagePrune(time.Now(), 2, 21, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := batch.GetEvents()[0]; got.GetEvent() != want.GetEvent() || !proto.Equal(&daemonv1.ActivityEvent{Properties: got.GetProperties()}, &daemonv1.ActivityEvent{Properties: want.GetProperties()}) {
		t.Errorf("event %v, want %v", got, want)
	}

	p, _ = setup()
	var logged bytes.Buffer
	res, err := nodeOperator{pruner: p, logger: slog.New(slog.NewTextHandler(&logged, nil))}.PruneImages(t.Context(), false)
	if err == nil || res != nil {
		t.Errorf("%v, %v", res, err)
	}
	for _, text := range []string{`msg="image prune failed midway"`, "removed=2", "reclaimed_bytes=21", `removed_images="[` + yolks + ":1 " + yolks + `:2]"`} {
		if !strings.Contains(logged.String(), text) {
			t.Errorf("no %s in the log:\n%s", text, logged.String())
		}
	}
}

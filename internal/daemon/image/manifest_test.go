package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func layerDigest(i int) string {
	s := sha256.Sum256([]byte(fmt.Sprint("layer", i)))
	return "sha256:" + hex.EncodeToString(s[:])
}

func manifestJSON(layers int, size int64) []byte {
	d := map[string]any{"schemaVersion": 2, "mediaType": mediaOCIManifest, "config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": layerDigest(-1), "size": 1000}}
	var ls []any
	for i := 0; i < layers; i++ {
		ls = append(ls, map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": layerDigest(i), "size": size})
	}
	d["layers"] = ls
	b, _ := json.Marshal(d)
	return b
}

func digestOf(b []byte) string { return "sha256:" + sum(b) }

// fakeRegistry serves one repository through the anonymous token flow. Its
// tag can be swapped after the first check.
type fakeRegistry struct {
	mu        sync.Mutex
	manifests map[string][]byte // by digest
	tags      map[string]string // tag → digest
	requests  []string
	server    *httptest.Server
}

func newFakeRegistry(t *testing.T) *fakeRegistry {
	f := &fakeRegistry{manifests: map[string][]byte{}, tags: map[string]string{}}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.URL.Path)
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:eggs/yolk:pull" {
				http.Error(w, "scope", 400)
				return
			}
			_, _ = w.Write([]byte(`{"token":"anon"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer anon" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+r.Host+`/token",service="fake"`)
			w.WriteHeader(401)
			return
		}
		ref := strings.TrimPrefix(r.URL.Path, "/v2/eggs/yolk/manifests/")
		if d, ok := f.tags[ref]; ok {
			ref = d
		}
		b, ok := f.manifests[ref]
		if !ok {
			w.WriteHeader(404)
			return
		}
		var probe document
		_ = json.Unmarshal(b, &probe)
		w.Header().Set("Content-Type", probe.MediaType)
		_, _ = w.Write(b)
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeRegistry) put(tag string, b []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := digestOf(b)
	f.manifests[d] = b
	if tag != "" {
		f.tags[tag] = d
	}
	return d
}

func (f *fakeRegistry) host() string { return strings.TrimPrefix(f.server.URL, "https://") }

func (f *fakeRegistry) registry() Registry {
	return Registry{Client: f.server.Client(), Platform: Platform{OS: "linux", Architecture: "amd64"}}
}

func (f *fakeRegistry) ref(t *testing.T, tag string) Reference {
	r, err := Parse(f.host() + "/eggs/yolk:" + tag)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// AC-27: anonymous token flow, platform selection and size accounting.
// AC: SPEC-0002 AC-27
func TestRegistryCheck(t *testing.T) {
	f := newFakeRegistry(t)
	amd := manifestJSON(3, 10<<20)
	arm := manifestJSON(1, 1)
	amdDigest, armDigest := f.put("", amd), f.put("", arm)
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": mediaOCIIndex, "manifests": []any{
		map[string]any{"mediaType": mediaOCIManifest, "digest": armDigest, "size": len(arm), "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		map[string]any{"mediaType": mediaOCIManifest, "digest": amdDigest, "size": len(amd), "platform": map[string]string{"os": "linux", "architecture": "amd64"}},
	}})
	f.put("multi", index)
	checked, err := f.registry().Check(context.Background(), f.ref(t, "multi"), DefaultMaxCompressed)
	if err != nil || checked.Digest != amdDigest || checked.Compressed != 1000+3*(10<<20) || checked.Layers != 3 {
		t.Fatalf("%+v, %v", checked, err)
	}
	// Single manifest by tag and by digest.
	f.put("single", arm)
	if c, err := f.registry().Check(context.Background(), f.ref(t, "single"), DefaultMaxCompressed); err != nil || c.Digest != armDigest {
		t.Fatalf("%+v %v", c, err)
	}
	byDigest, _ := Parse(f.host() + "/eggs/yolk@" + armDigest)
	if c, err := f.registry().Check(context.Background(), byDigest, DefaultMaxCompressed); err != nil || c.Digest != armDigest {
		t.Fatalf("%+v %v", c, err)
	}
	// A registry serving other bytes for a digest is refused.
	wrong, _ := Parse(f.host() + "/eggs/yolk@" + amdDigest)
	f.mu.Lock()
	f.manifests[amdDigest] = arm
	f.mu.Unlock()
	if _, err := f.registry().Check(context.Background(), wrong, DefaultMaxCompressed); !errors.Is(err, ErrPullFailed) {
		t.Fatal(err)
	}
}

// AC-27, D33: over 4 GiB compressed or over 128 layers → image_too_large.
// AC: SPEC-0002 AC-27
func TestManifestLimits(t *testing.T) {
	f := newFakeRegistry(t)
	f.put("big", manifestJSON(2, 2<<30))
	f.put("layers", manifestJSON(129, 1))
	f.put("edge", manifestJSON(128, (4<<30-1000)/128))
	f.put("negative", manifestJSON(1, -1))
	for tag, want := range map[string]error{"big": ErrTooLarge, "layers": ErrTooLarge, "edge": nil, "negative": ErrPullFailed} {
		_, err := f.registry().Check(context.Background(), f.ref(t, tag), DefaultMaxCompressed)
		if !errors.Is(err, want) && (want != nil || err != nil) {
			t.Errorf("%s: %v, want %v", tag, err, want)
		}
	}
	if _, err := decodeManifest(make([]byte, MaxManifestBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
	// A realm that is not https is refused.
	if _, err := (Registry{Client: http.DefaultClient}).bearerToken(context.Background(), `Bearer realm="http://evil/token"`, Reference{Repository: "a"}, nil); !errors.Is(err, ErrPullFailed) {
		t.Fatal(err)
	}
}

type fakeEngine struct {
	mu      sync.Mutex
	present map[string]bool
	pulls   []string
	logins  []*Credential
	active  int
	maxSeen int
	block   chan struct{}
	failing bool
}

func (e *fakeEngine) Present(_ context.Context, ref string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.present[ref], nil
}
func (e *fakeEngine) Pull(ctx context.Context, ref string, login *Credential) error {
	e.mu.Lock()
	e.logins = append(e.logins, login)
	e.active++
	e.maxSeen = max(e.maxSeen, e.active)
	e.pulls = append(e.pulls, ref)
	block := e.block
	e.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.active--
	if e.failing {
		return errors.New("pull failed")
	}
	e.present[ref] = true
	return nil
}
func (e *fakeEngine) Tag(_ context.Context, src, dst string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.present[dst] = e.present[src]
	return nil
}

type fakeDisk struct {
	mu    sync.Mutex
	holds map[string]uint64
	max   uint64
}

func (d *fakeDisk) Hold(_ context.Context, key string, n uint64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n > d.max {
		return Code("disk_reserve_exceeded")
	}
	d.holds[key] = n
	return nil
}
func (d *fakeDisk) Unhold(key string) { d.mu.Lock(); defer d.mu.Unlock(); delete(d.holds, key) }

func puller(t *testing.T, f *fakeRegistry, e *fakeEngine, d *fakeDisk) *Puller {
	set, err := NewSet([]string{"halvo/test-server:m1"}, []string{f.host() + "/eggs/"})
	if err != nil {
		t.Fatal(err)
	}
	return &Puller{Set: set, Engine: e, Registry: f.registry(), Disk: d}
}

// AC-27: exact images are never pulled; a manipulated image is refused
// before Docker; the pull uses the checked digest so a tag swapped after the
// check does not change the pulled image; the reservation is 3 × the
// compressed size; failure with a local image uses it, without one fails.
// AC: SPEC-0002 AC-27
func TestEnsure(t *testing.T) {
	f := newFakeRegistry(t)
	m := manifestJSON(2, 1<<20)
	d := f.put("v1", m)
	e := &fakeEngine{present: map[string]bool{}}
	disk := &fakeDisk{holds: map[string]uint64{}, max: 1 << 40}
	p := puller(t, f, e, disk)
	if _, _, err := p.Ensure(context.Background(), "k", "halvo/test-server:m1"); !errors.Is(err, ErrUnavailable) || len(e.pulls) != 0 {
		t.Fatalf("exact image: %v, pulls %v", err, e.pulls)
	}
	e.present["halvo/test-server:m1"] = true
	if ref, _, err := p.Ensure(context.Background(), "k", "halvo/test-server:m1"); err != nil || ref != "halvo/test-server:m1" || len(e.pulls) != 0 {
		t.Fatalf("%s %v", ref, err)
	}
	if _, _, err := p.Ensure(context.Background(), "k", "attacker/image:latest"); !errors.Is(err, ErrNotAllowed) {
		t.Fatal(err)
	}
	ref := f.host() + "/eggs/yolk:v1"
	// The registry swaps the tag while the reservation is taken: the pull
	// still uses the checked digest.
	var held uint64
	swap := &swapDisk{fakeDisk: disk, onHold: func(n uint64) { held = n; f.put("v1", manifestJSON(1, 5)) }}
	p.Disk = swap
	got, digest, err := p.Ensure(context.Background(), "k", ref)
	if err != nil || got != ref || digest != d || len(e.pulls) != 1 || e.pulls[0] != f.host()+"/eggs/yolk@"+d {
		t.Fatalf("%s %s %v pulls %v", got, digest, err, e.pulls)
	}
	if held != 3*(1000+2<<20) || len(disk.holds) != 0 {
		t.Fatalf("held %d, holds %v", held, disk.holds)
	}
	// Present now: no second pull.
	if _, _, err = p.Ensure(context.Background(), "k", ref); err != nil || len(e.pulls) != 1 {
		t.Fatal(err)
	}
	// Pull failure without a local image.
	p.Disk = disk
	e.failing = true
	if _, _, err = p.Ensure(context.Background(), "k", f.host()+"/eggs/yolk:v2"); !errors.Is(err, ErrPullFailed) {
		t.Fatal(err)
	}
	// Too large is refused before any pull.
	f.put("huge", manifestJSON(1, 5<<30))
	before := len(e.pulls)
	if _, _, err = p.Ensure(context.Background(), "k", f.host()+"/eggs/yolk:huge"); !errors.Is(err, ErrTooLarge) || len(e.pulls) != before {
		t.Fatal(err)
	}
	// A registry that is down falls back to nothing: image_pull_failed.
	f.server.Close()
	if _, _, err = p.Ensure(context.Background(), "k", f.host()+"/eggs/yolk:v3"); !errors.Is(err, ErrPullFailed) {
		t.Fatal(err)
	}
}

// waitUntil yields until cond holds (no sleeps, AGENTS.md §8).
func waitUntil(cond func() bool) {
	for !cond() {
		goruntime.Gosched()
	}
}

type swapDisk struct {
	*fakeDisk
	onHold func(uint64)
}

func (s *swapDisk) Hold(ctx context.Context, key string, n uint64) error {
	s.onHold(n)
	return s.fakeDisk.Hold(ctx, key, n)
}

// AC-27: two pulls on one node run one after another, in FIFO order, and
// waiting counts against the pull deadline.
// AC: SPEC-0002 AC-27
func TestPullsSerialized(t *testing.T) {
	f := newFakeRegistry(t)
	for _, tag := range []string{"a", "b", "c"} {
		f.put(tag, manifestJSON(1, int64(len(tag))))
	}
	e := &fakeEngine{present: map[string]bool{}, block: make(chan struct{})}
	p := puller(t, f, e, &fakeDisk{holds: map[string]uint64{}, max: 1 << 40})
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	wg.Go(func() { _, _, err := p.Ensure(context.Background(), "a", f.host()+"/eggs/yolk:a"); errs <- err })
	waitUntil(func() bool { e.mu.Lock(); defer e.mu.Unlock(); return len(e.pulls) == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := p.Ensure(ctx, "c", f.host()+"/eggs/yolk:c"); !errors.Is(err, ErrPullTimeout) {
		t.Fatalf("waiting for the slot: %v", err)
	}
	wg.Go(func() { _, _, err := p.Ensure(context.Background(), "b", f.host()+"/eggs/yolk:b"); errs <- err })
	waitUntil(func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.waiters) == 1 })
	close(e.block)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if e.maxSeen != 1 || len(e.pulls) != 2 {
		t.Fatalf("concurrent pulls %d, pulls %v", e.maxSeen, e.pulls)
	}
}

// AC-34: FuzzManifest decodes hostile manifests and checks the size
// accounting: no panic, and an accepted manifest is within both limits.
// AC: SPEC-0002 AC-34
func FuzzManifest(f *testing.F) {
	f.Add(manifestJSON(2, 100))
	f.Add(manifestJSON(129, 1))
	f.Add([]byte(`{"schemaVersion":2,"manifests":[{"digest":"x","platform":{"os":"linux","architecture":"amd64"}}]}`))
	f.Add([]byte(`{"schemaVersion":2,"config":{"digest":"sha256:` + strings.Repeat("0", 64) + `","size":9223372036854775807},"layers":[{"digest":"sha256:` + strings.Repeat("1", 64) + `","size":9223372036854775807}]}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		d, err := decodeManifest(body)
		if err != nil {
			return
		}
		if len(d.Manifests) > 0 {
			_, _ = selectPlatform(d, HostPlatform())
			return
		}
		total, layers, err := Size(d, DefaultMaxCompressed)
		if err != nil {
			return
		}
		if total < 0 || total > DefaultMaxCompressed || layers > MaxLayers {
			t.Fatalf("accepted total %d layers %d", total, layers)
		}
		sum := d.Config.Size
		for _, l := range d.Layers {
			sum += l.Size
		}
		if sum != total {
			t.Fatalf("total %d, sum %d", total, sum)
		}
	})
}

package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/moby/moby/client"

	"github.com/halvo/halvo/internal/daemon/image"
)

const (
	game      = "registry.example/team/game"
	other     = "registry.example/team/other"
	digestA   = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB   = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestC   = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	imageJSON = "application/json"
)

type engineImage struct {
	ID          string `json:"Id"`
	RepoTags    []string
	RepoDigests []string
	Size        int64
}

// fakeEngine is the image side of Docker with the containerd image store,
// whose image ID is the digest and whose tags hold the digests, too.
type fakeEngine struct {
	mu         sync.Mutex
	images     []*engineImage
	containers []string // image IDs
	calls      []string
	// pulling, if set, blocks a pull until it receives or is closed.
	pulling  chan struct{}
	pullBody string
}

func newFakeEngine(t *testing.T, images ...*engineImage) (*fakeEngine, *Runtime) {
	t.Helper()
	e := &fakeEngine{images: images, pullBody: `{"status":"done"}`}
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion("1.56"), client.WithHTTPClient(&http.Client{Transport: dockerTransport(e.serve)}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return e, &Runtime{client: c}
}

func (e *fakeEngine) find(name string) *engineImage {
	for _, i := range e.images {
		if i.ID == name || slices.Contains(i.RepoTags, name) || slices.Contains(i.RepoDigests, name) {
			return i
		}
	}
	return nil
}

func (e *fakeEngine) serve(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, "/v1.56")
	answer := func(status int, body any) (*http.Response, error) {
		b, err := json.Marshal(body)
		if s, ok := body.(string); ok {
			b = []byte(s)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {imageJSON}}, Body: io.NopCloser(bytes.NewReader(b)), Request: r}, err
	}
	missing := func() (*http.Response, error) {
		return answer(http.StatusNotFound, map[string]string{"message": "No such image"})
	}
	if path == "/images/create" {
		if e.pulling != nil {
			select {
			case <-e.pulling:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		repository, digest := r.URL.Query().Get("fromImage"), r.URL.Query().Get("tag")
		ref := repository + "@" + digest
		e.calls = append(e.calls, "pull "+ref)
		if img := e.find(digest); img == nil {
			e.images = append(e.images, &engineImage{ID: digest, RepoTags: []string{ref}, RepoDigests: []string{ref}, Size: 1})
		} else if !slices.Contains(img.RepoDigests, ref) {
			img.RepoTags, img.RepoDigests = append(img.RepoTags, ref), append(img.RepoDigests, ref)
		}
		return answer(http.StatusOK, e.pullBody)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch name, isInspect := strings.CutSuffix(strings.TrimPrefix(path, "/images/"), "/json"); {
	case path == "/images/json":
		return answer(http.StatusOK, e.images)
	case path == "/containers/json":
		list := []map[string]string{}
		for _, id := range e.containers {
			list = append(list, map[string]string{"Id": "c", "ImageID": id})
		}
		return answer(http.StatusOK, list)
	case r.Method == http.MethodDelete:
		e.calls = append(e.calls, "remove "+name)
		img := e.find(name)
		if img == nil {
			return missing()
		}
		e.images = slices.DeleteFunc(e.images, func(i *engineImage) bool { return i == img })
		return answer(http.StatusOK, []any{})
	case strings.HasSuffix(path, "/tag"):
		source, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/tag"))
		img := e.find(source)
		if img == nil {
			return missing()
		}
		img.RepoTags = append(img.RepoTags, r.URL.Query().Get("repo")+":"+r.URL.Query().Get("tag"))
		return answer(http.StatusCreated, "")
	case isInspect:
		e.calls = append(e.calls, "inspect "+name)
		if img := e.find(name); img != nil {
			return answer(http.StatusOK, img)
		}
		return missing()
	}
	return nil, errors.New("unexpected request " + r.Method + " " + path)
}

func (e *fakeEngine) asked(call string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Contains(e.calls, call)
}

func yes(context.Context, Image) (bool, error) { return true, nil }

func pulledImage(repository, digest string, tags ...string) *engineImage {
	ref := repository + "@" + digest
	return &engineImage{ID: digest, RepoTags: append(tags, ref), RepoDigests: []string{ref}, Size: 7}
}

// The names of an image are told apart, and it is in use while a container
// has it.
//
// Task: TASK-0581 AC-01
func TestImagesOfDocker(t *testing.T) {
	e, r := newFakeEngine(t, pulledImage(game, digestA, game+":1"), pulledImage(game, digestB), &engineImage{ID: digestC, RepoTags: []string{game + ":2", game + ":3"}},
		&engineImage{ID: "sha256:d", RepoTags: []string{game + ":4", other + "@" + digestC}, RepoDigests: []string{game + "@" + digestC}})
	e.containers = []string{digestB}
	got, err := r.Images(t.Context())
	if err != nil || len(got) != 4 {
		t.Fatalf("%+v, %v", got, err)
	}
	for i, want := range []struct {
		tags, digests    int
		inUse, removable bool
	}{{1, 1, false, true}, {0, 1, true, true}, {2, 0, false, false}, {1, 2, false, false}} {
		if g := got[i]; len(g.Tags) != want.tags || len(g.Digests) != want.digests || g.InUse != want.inUse || g.RemovableByID() != want.removable {
			t.Errorf("image %d: %+v, want %+v", i, g, want)
		}
	}
}

// RemoveImage asks with the image as Docker has it now, and removes only
// after a yes.
//
// Task: TASK-0581 negative case 1
func TestRemoveImageAsksWithTheImageOfNow(t *testing.T) {
	e, r := newFakeEngine(t, pulledImage(game, digestA, game+":1"))
	e.containers = []string{digestA}
	var asked Image
	answer, failure := false, error(nil)
	ask := func(_ context.Context, img Image) (bool, error) { asked = img; return answer, failure }
	if ok, err := r.RemoveImage(t.Context(), digestA, ask); ok || err != nil || !asked.InUse || !slices.Equal(asked.Tags, []string{game + ":1"}) || !slices.Equal(asked.Digests, []string{game + "@" + digestA}) {
		t.Errorf("no: %v, %v, asked %+v", ok, err, asked)
	}
	e.containers = nil
	failure = errors.New("unreadable")
	if ok, err := r.RemoveImage(t.Context(), digestA, ask); ok || !errors.Is(err, failure) || asked.InUse {
		t.Errorf("no answer: %v, %v, asked %+v", ok, err, asked)
	}
	if len(e.images) != 1 {
		t.Fatal("the image was removed without a yes")
	}
	answer, failure = true, nil
	if ok, err := r.RemoveImage(t.Context(), digestA, ask); !ok || err != nil || len(e.images) != 0 {
		t.Errorf("yes: %v, %v, %d images", ok, err, len(e.images))
	}
	if ok, err := r.RemoveImage(t.Context(), digestA, ask); ok || err != nil {
		t.Errorf("an image that is gone: %v, %v", ok, err)
	}
	// Every end releases the gate.
	if present, err := r.Present(t.Context(), game+":1"); present || err != nil {
		t.Errorf("present after the removal: %v, %v", present, err)
	}
}

// The gap between the question and the removal: a server that looks for the
// image in it waits, does not find the image any more and pulls it again. It
// never hears that an image is there which the prune then removes.
//
// Task: TASK-0581 negative case 1
func TestNoLookupBetweenTheQuestionAndTheRemoval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, r := newFakeEngine(t, pulledImage(game, digestA, game+":1"))
		question, goOn := make(chan struct{}), make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			ok, err := r.RemoveImage(t.Context(), digestA, func(context.Context, Image) (bool, error) {
				close(question)
				<-goOn
				return true, nil
			})
			if !ok || err != nil {
				t.Errorf("removal: %v, %v", ok, err)
			}
		})
		<-question
		wg.Go(func() {
			present, err := r.Present(t.Context(), game+":1")
			if present || err != nil {
				t.Errorf("the lookup in the gap: %v, %v", present, err)
			}
		})
		wg.Go(func() {
			if err := r.Pull(t.Context(), game+"@"+digestA, nil); err != nil {
				t.Errorf("the pull in the gap: %v", err)
			}
		})
		// One that is not willing to wait gets no answer at all.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := r.Present(ctx, game+":1"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a lookup with a deadline: %v", err)
		}
		synctest.Wait()
		if e.asked("inspect "+game+":1") || e.asked("pull "+game+"@"+digestA) {
			t.Error("Docker was asked in the gap")
		}
		close(goOn)
		wg.Wait()
		if e.find(digestA) == nil {
			t.Error("the image was not pulled again")
		}
	})
}

// From the begin of a pull until its image has its tag, the prune keeps what
// the pull may be about to use: the pulled image, which has only its digest
// for a moment, and an older image of the same repository that turns out to
// be the pulled one. Images of other repositories do not wait.
//
// Task: TASK-0581 negative case 1
func TestPrunesKeepWhatAPullIsAboutToUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, r := newFakeEngine(t, pulledImage(game, digestA, game+":old"), pulledImage(other, digestB, other+":1"))
		e.pulling = make(chan struct{})
		inUse := func(when string, want ...string) {
			t.Helper()
			list, err := r.Images(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, i := range list {
				if i.InUse {
					got = append(got, i.ID)
				}
				var asked bool
				if _, err := r.RemoveImage(t.Context(), i.ID, func(_ context.Context, img Image) (bool, error) { asked = img.InUse; return false, nil }); err != nil || asked != i.InUse {
					t.Errorf("%s: the second question about %s says %v, %v", when, i.ID, asked, err)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s: %q in use, want %q", when, got, want)
			}
		}
		pull := func(digest string) chan error {
			done := make(chan error, 1)
			go func() { done <- r.Pull(t.Context(), game+"@"+digest, nil) }()
			synctest.Wait()
			return done
		}
		inUse("before")
		done := pull(digestC)
		inUse("while the pull runs", digestA)
		e.pulling <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		inUse("pulled, without a tag", digestC)
		if err := r.Tag(t.Context(), game+"@"+digestC, game+":new"); err != nil {
			t.Fatal(err)
		}
		inUse("tagged: the spec holds it from here")

		done = pull(digestA) // the image is already here under another tag
		e.pulling <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		inUse("pulled again", digestA)
		// A spec with a digest gets no tag; the next pull ends the hold.
		done = pull(digestC)
		e.pullBody = `{"errorDetail":{"message":"broken"}}`
		e.pulling <- struct{}{}
		if err := <-done; err == nil {
			t.Fatal("the pull did not fail")
		}
		inUse("after a failed pull")
	})
}

// The way a server gets its image runs through the gate as a whole.
//
// Task: TASK-0581 negative case 1
func TestEnsureDuringARemovalPullsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, r := newFakeEngine(t, pulledImage(game, digestA, game+":1"))
		set, err := image.NewSet(nil, []string{game + ":"})
		if err != nil {
			t.Fatal(err)
		}
		puller := &image.Puller{Set: set, Engine: r, Registry: checked(digestA), Disk: noDisk{}}
		question, goOn := make(chan struct{}), make(chan struct{})
		removed := make(chan bool, 1)
		go func() {
			ok, _ := r.RemoveImage(t.Context(), digestA, func(ctx context.Context, img Image) (bool, error) {
				close(question)
				<-goOn
				return yes(ctx, img)
			})
			removed <- ok
		}()
		<-question
		type result struct {
			ref string
			err error
		}
		ensured := make(chan result, 1)
		go func() {
			ref, _, err := puller.Ensure(t.Context(), "srv", game+":1")
			ensured <- result{ref, err}
		}()
		synctest.Wait()
		close(goOn)
		if got := <-ensured; got.err != nil || got.ref != game+":1" || !<-removed {
			t.Fatalf("ensured %+v", got)
		}
		if img := e.find(game + ":1"); img == nil {
			t.Fatal("the server has no image")
		}
	})
}

type checked string

func (c checked) Check(context.Context, image.Reference, int64) (image.Checked, error) {
	return image.Checked{Digest: string(c), Compressed: 1}, nil
}

type noDisk struct{}

func (noDisk) Hold(context.Context, string, uint64) error { return nil }
func (noDisk) Unhold(string)                              {}

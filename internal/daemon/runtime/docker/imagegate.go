package docker

import (
	"context"
	"slices"
	"sync"

	"github.com/halvo/halvo/internal/daemon/image"
)

// imageGate closes the gap between "nothing uses this image" and its removal
// (TASK-0581). The prune claims the gate for one image, asks again and
// removes. Meanwhile no lookup of an image and no pull begins:
//
//   - A server's spec is in the daemon store before its image is looked up,
//     so a lookup that began before the claim is seen by the second question,
//     and one that waited no longer finds the image and pulls it again.
//   - A pull is known from its begin until its image has the tag of the spec;
//     what it may be about to use is held.
//
// It works within one process. halvod maintenance image-prune runs beside
// the daemon: for it Docker's own refusal and a new pull remain.
type imageGate struct {
	mu       sync.Mutex
	removing chan struct{} // closed when the claimed removal ends; nil without one
	// pulls are the references by digest (repo@sha256:…) in the works.
	pulls map[string]pullState
}

type pullState int

const (
	pullRunning pullState = iota + 1
	// pullUntagged is a finished pull whose image has no tag yet. It never
	// gets one when the spec names a digest; the next pull drops it then,
	// and the spec holds the image.
	pullUntagged
)

// open runs step while no removal is claimed.
func (g *imageGate) open(ctx context.Context, step func()) error {
	for {
		g.mu.Lock()
		if g.removing == nil {
			step()
			g.mu.Unlock()
			return nil
		}
		removing := g.removing
		g.mu.Unlock()
		select {
		case <-removing:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// wait returns once no removal is claimed.
func (g *imageGate) wait(ctx context.Context) error { return g.open(ctx, func() {}) }

// claim waits for another removal and keeps lookups and pulls out until
// release.
func (g *imageGate) claim(ctx context.Context) (release func(), err error) {
	done := make(chan struct{})
	if err = g.open(ctx, func() { g.removing = done }); err != nil {
		return nil, err
	}
	return func() {
		g.mu.Lock()
		g.removing = nil
		g.mu.Unlock()
		close(done)
	}, nil
}

// pull announces the pull of ref.
func (g *imageGate) pull(ctx context.Context, ref string) error {
	return g.open(ctx, func() {
		for old, state := range g.pulls {
			if state == pullUntagged {
				delete(g.pulls, old)
			}
		}
		if g.pulls == nil {
			g.pulls = map[string]pullState{}
		}
		g.pulls[ref] = pullRunning
	})
}

// pulled ends the pull of ref; after a success its image is held until
// tagged or the next pull.
func (g *imageGate) pulled(ref string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		delete(g.pulls, ref)
		return
	}
	g.pulls[ref] = pullUntagged
}

// tagged releases the pulled image: its tag is in the spec that asked for it.
func (g *imageGate) tagged(ref string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pulls[ref] == pullUntagged {
		delete(g.pulls, ref)
	}
}

// holds reports whether a pull may be about to use img. Which image a
// running pull brings is known to Docker only at its end, so every image of
// its repository is held until then. An image of another repository is safe:
// should it be the same one, it has two names after the pull, and Docker
// does not remove it by its ID.
func (g *imageGate) holds(img Image) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for pull, state := range g.pulls {
		p, err := image.Parse(pull)
		if err != nil {
			return true // Pull takes references by digest only
		}
		for _, name := range slices.Concat(img.Tags, img.Digests) {
			r, err := image.Parse(name)
			if err != nil || r.Digest == p.Digest || state == pullRunning && r.Name() == p.Name() {
				return true
			}
		}
	}
	return false
}

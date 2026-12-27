package image

import (
	"context"
	"errors"
	"sync"
)

// Engine is the Docker side of images (implemented in runtime/docker).
type Engine interface {
	// Present reports whether ref is available locally.
	Present(ctx context.Context, ref string) (bool, error)
	// Pull pulls ref (always repo@sha256:…) to completion, with the node's
	// registry login for it when login is not nil (SPEC-0014 D53).
	Pull(ctx context.Context, ref string, login *Credential) error
	// Tag tags a local image.
	Tag(ctx context.Context, source, target string) error
}

// Checker checks a reference's manifest (Registry implements it).
type Checker interface {
	Check(ctx context.Context, ref Reference, maxCompressed int64) (Checked, error)
}

// Login is a Checker that holds registry credentials (Registry); the
// Puller pulls with the same login the check used.
type Login interface {
	Login(ref Reference) (Credential, bool)
}

// Reserver holds disk on the filesystems that receive an image, under the
// daemon-wide admission lock: the one of Docker's data-root, or the ones of
// containerd's directories with the containerd image store.
type Reserver interface {
	Hold(ctx context.Context, key string, bytes uint64) error
	Unhold(key string)
}

// Puller obtains images of the trusted set: exact images local-only, prefix
// images pulled by their checked digest, one pull per node in FIFO order
// (D15, D33, D46).
type Puller struct {
	Set           *Set
	Engine        Engine
	Registry      Checker
	Disk          Reserver
	MaxCompressed int64

	mu      sync.Mutex
	busy    bool
	waiters []chan struct{}
}

// acquire takes the node's single pull slot in FIFO order; waiting counts
// against ctx (the pull deadline).
func (p *Puller) acquire(ctx context.Context) error {
	p.mu.Lock()
	if !p.busy && len(p.waiters) == 0 {
		p.busy = true
		p.mu.Unlock()
		return nil
	}
	ready := make(chan struct{})
	p.waiters = append(p.waiters, ready)
	p.mu.Unlock()
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		p.mu.Lock()
		defer p.mu.Unlock()
		for i, w := range p.waiters {
			if w == ready {
				p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
				return ctx.Err()
			}
		}
		// The slot was handed over while the context ended: pass it on.
		p.releaseLocked()
		return ctx.Err()
	}
}

func (p *Puller) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLocked()
}

func (p *Puller) releaseLocked() {
	if len(p.waiters) == 0 {
		p.busy = false
		return
	}
	next := p.waiters[0]
	p.waiters = p.waiters[1:]
	close(next)
}

// Ensure makes ref available locally and returns the reference to run: the
// configured reference for exact images and for images already present,
// otherwise the reference after a pull by its checked digest (tagged with
// the configured tag). A failed pull falls back to a local image.
func (p *Puller) Ensure(ctx context.Context, key, ref string) (string, string, error) {
	parsed, decision := p.Set.Decide(ref)
	if decision == NotAllowed {
		return "", "", ErrNotAllowed
	}
	present, err := p.Engine.Present(ctx, ref)
	if err != nil {
		return "", "", timeoutOr(ctx, ErrPullFailed)
	}
	if present {
		return ref, parsed.Digest, nil
	}
	if decision == LocalOnly {
		return "", "", ErrUnavailable
	}
	if err = p.acquire(ctx); err != nil {
		return "", "", ErrPullTimeout
	}
	defer p.release()
	// Another pull may have brought the image while this one waited.
	if present, err = p.Engine.Present(ctx, ref); err == nil && present {
		return ref, parsed.Digest, nil
	}
	maxCompressed := p.MaxCompressed
	if maxCompressed <= 0 {
		maxCompressed = DefaultMaxCompressed
	}
	checked, err := p.Registry.Check(ctx, parsed, maxCompressed)
	if err != nil {
		return "", "", timeoutOr(ctx, err)
	}
	if err = p.Disk.Hold(ctx, "pull:"+key, 3*uint64(checked.Compressed)); err != nil { //nolint:gosec // Size keeps Compressed in [0, maxCompressed]
		return "", "", err
	}
	defer p.Disk.Unhold("pull:" + key)
	pinned := parsed.Pinned(checked.Digest)
	// SPEC-0014 D53: the checker's login (Registry.Auth) for this prefix
	// pull; local-only and exact images returned above and never use one.
	var login *Credential
	if l, ok := p.Registry.(Login); ok {
		if cred, found := l.Login(parsed); found {
			login = &cred
		}
	}
	if err = p.Engine.Pull(ctx, pinned, login); err != nil {
		return "", "", timeoutOr(ctx, ErrPullFailed)
	}
	if parsed.Tag != "" && parsed.Digest == "" {
		if err = p.Engine.Tag(ctx, pinned, ref); err != nil {
			return "", "", timeoutOr(ctx, ErrPullFailed)
		}
		return ref, checked.Digest, nil
	}
	return pinned, checked.Digest, nil
}

func timeoutOr(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return ErrPullTimeout
	}
	return err
}

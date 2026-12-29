//go:build linux || darwin

// Package helper starts the process that decodes 7z and rar archives
// (SPEC-0003 D60): the running halvod once more, as the archive helper, in the
// sandbox of the package backup. The helper gets a read-only descriptor of the
// archive and a pipe for its answer, and is trusted with neither: the package
// archive treats the answer as any other tar archive.
//
// Nothing in the archive and nothing in a request has a say in how the helper
// is started, and this package never decodes anything itself.
package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/fs"
)

var errMemory = fmt.Errorf("%w: the archive needs more memory to decode than a server may use for it", archive.ErrLimit)

// fenceTimeout bounds the end of a helper that was killed.
const fenceTimeout = 30 * time.Second

// Helper runs the archive helpers of a node.
type Helper struct {
	groups backup.ArchiveGroups
	log    *slog.Logger
	places chan struct{}
}

var _ archive.Helper = (*Helper)(nil)

// New returns the helpers of the node, whose cgroups are in groups. It ends
// every helper that is still there from a daemon which could not end it, so a
// daemon calls it once, at its start.
func New(ctx context.Context, groups backup.ArchiveGroups, log *slog.Logger) *Helper {
	if err := groups.Clear(ctx); err != nil {
		log.Warn("cannot remove the cgroups of earlier archive helpers", "error", err)
	}
	return &Helper{groups: groups, log: log, places: make(chan struct{}, archive.MaxHelpers)}
}

// Decode implements archive.Helper. It waits for a free place; ctx ends that
// wait and the helper.
func (h *Helper) Decode(ctx context.Context, src *fs.Reader) (io.ReadCloser, error) {
	select {
	case h.places <- struct{}{}:
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	s, err := h.start(ctx, src)
	if err != nil {
		<-h.places
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, h.unavailable(err)
	}
	return s, nil
}

// unavailable logs why the node could not run the helper. The reason comes
// from the daemon's own steps, before anybody read the archive, and is logged
// without the name of the file.
func (h *Helper) unavailable(err error) error {
	var named *fs.Error
	if errors.As(err, &named) {
		err = named.Cause
	}
	h.log.Error("the archive helper cannot run on this node, 7z and rar archives are refused", "error", err)
	return archive.ErrUnavailable
}

func (h *Helper) start(ctx context.Context, src *fs.Reader) (_ *stream, err error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &stream{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	var undo []func()
	clean := func() {
		for _, f := range undo {
			f()
		}
	}
	defer func() {
		if err != nil {
			cancel()
			clean()
		}
	}()
	file, err := src.ReadOnlyFile()
	if err != nil {
		return nil, err
	}
	undo = append(undo, func() { _ = file.Close() })
	name, group, err := h.groups.Open(ctx)
	if err != nil {
		return nil, err
	}
	undo = append(undo, func() { h.fence(ctx, name); _ = group.Close() })
	sandbox := backup.NewArchiveSandbox(group)
	undo = append(undo, sandbox.Close)
	var w *os.File
	if s.pipe, w, err = os.Pipe(); err != nil {
		return nil, err
	}
	cmd, err := sandbox.ArchiveHelper(ctx, file, w)
	if err != nil {
		_, _ = s.pipe.Close(), w.Close()
		return nil, err
	}
	started := make(chan error)
	go func() {
		// The helper dies with the thread that started it.
		defer backup.LockHelperThread()()
		err := cmd.Start()
		_ = w.Close()
		started <- err
		if err != nil {
			return
		}
		s.err = h.outcome(ctx, name, cmd.Wait())
		clean()
		<-h.places
		close(s.done)
	}()
	if err = <-started; err != nil {
		_ = s.pipe.Close()
		return nil, err
	}
	return s, nil
}

// outcome is what the end of the helper means; nil only when it ended well.
func (h *Helper) outcome(ctx context.Context, name string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if killed, e := h.groups.OutOfMemory(name); e != nil {
		h.log.Warn("cannot read why the archive helper ended", "error", e)
	} else if killed {
		return errMemory
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return h.unavailable(err)
	}
	if failure := backup.ArchiveFailure(exit.ExitCode()); failure.Known() {
		return h.unavailable(failure)
	}
	return archive.HelperError(exit.ExitCode())
}

// fence removes the cgroup and whatever is left in it, also after ctx ended.
func (h *Helper) fence(ctx context.Context, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fenceTimeout)
	defer cancel()
	if err := h.groups.Fence(ctx, name); err != nil {
		h.log.Warn("cannot remove the cgroup of an archive helper; the next start of the daemon tries again", "error", err)
	}
}

// stream is the answer of one helper.
type stream struct {
	ctx    context.Context
	cancel context.CancelFunc
	pipe   *os.File
	done   chan struct{} // closed when the helper has ended and is cleaned up
	err    error         // its outcome; valid after done
}

// Read returns io.EOF only after the helper ended well.
func (s *stream) Read(p []byte) (int, error) {
	n, err := s.pipe.Read(p)
	if n > 0 || err == nil {
		return n, nil
	}
	if !errors.Is(err, io.EOF) {
		return 0, err
	}
	<-s.done
	if s.err != nil {
		return 0, s.err
	}
	return 0, io.EOF
}

// Close ends the helper, if it still runs, and waits for its clean-up.
func (s *stream) Close() error {
	s.cancel()
	<-s.done
	return s.pipe.Close()
}

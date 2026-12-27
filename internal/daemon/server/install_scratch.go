package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/backoff"
)

// The writable layer of a package-mode installer lies on the filesystem that
// every container of the node shares, so it is bounded (SPEC-0002 D69, S-06).

const (
	// ScratchInterval is the pause between two measurements.
	ScratchInterval = 5 * time.Second
	// scratchUnknown is how long the size of a layer may stay unknown before
	// the installer counts as over its budget.
	scratchUnknown = 30 * time.Second
)

// Scratch is the budget of the writable layers of package-mode installers.
type Scratch struct {
	// Limit is --installer-scratch, the most one installer may write.
	Limit uint64
	// Kernel: Docker enforces Limit on every layer it creates with a size.
	// Without it the daemon measures the layer and kills the installer.
	Kernel bool
	// Reserve is the free space that writes never take (--disk-reserve).
	Reserve uint64
	// Disks are the filesystems that can hold the layers. Each one reserves
	// the whole Limit for as long as an installer's container exists.
	Disks []ScratchDisk
	// LayerBytes is the size of a container's own layer.
	LayerBytes func(ctx context.Context, id string) (uint64, error)

	mu   sync.Mutex
	held map[string]bool
}

// ScratchDisk is one filesystem that container layers are on.
type ScratchDisk struct {
	Admission interface {
		Hold(ctx context.Context, key string, bytes uint64) error
		Unhold(key string)
		Restore(key string, bytes uint64)
	}
	Free func(ctx context.Context) (uint64, error)
}

func scratchKey(commandID string) string { return "scratch:" + commandID }

// hold reserves the budget of one install. A reservation that exists already,
// from before a restart, is kept as it is.
func (s *Scratch) hold(ctx context.Context, commandID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[commandID] {
		return nil
	}
	for i, d := range s.Disks {
		if err := d.Admission.Hold(ctx, scratchKey(commandID), s.Limit); err != nil {
			for _, taken := range s.Disks[:i] {
				taken.Admission.Unhold(scratchKey(commandID))
			}
			return err
		}
	}
	s.mark(commandID)
	return nil
}

// mark records a hold; the caller holds the lock.
func (s *Scratch) mark(commandID string) {
	if s.held == nil {
		s.held = map[string]bool{}
	}
	s.held[commandID] = true
}

func (s *Scratch) release(commandID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.held[commandID] {
		return
	}
	for _, d := range s.Disks {
		d.Admission.Unhold(scratchKey(commandID))
	}
	delete(s.held, commandID)
}

func (s *Scratch) holds(commandID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[commandID]
}

// Restore takes the reservation of every installer container with a writable
// layer that outlived the last daemon, without an admission check: its layer
// can still grow. It runs before anything else reserves space. A container
// whose state cannot be read counts as writable.
func (s *Scratch) Restore(ctx context.Context, tasks runtime.Tasks) error {
	list, err := tasks.ListTasks(ctx)
	if err != nil {
		return err
	}
	for _, t := range list {
		id := t.Labels["halvo.command_id"]
		if t.Labels["halvo.role"] != "installer" || id == "" {
			continue
		}
		st, err := tasks.InspectTask(ctx, t.Name)
		if err == nil && (st == nil || !st.Writable && st.Status != runtime.TaskUnknown) {
			continue
		}
		limit := s.Limit
		if err == nil && st.ScratchBytes != 0 {
			limit = st.ScratchBytes
		}
		s.mu.Lock()
		for _, d := range s.Disks {
			d.Admission.Restore(scratchKey(id), limit)
		}
		s.mark(id)
		s.mu.Unlock()
	}
	return nil
}

// scratch is the budget for a spec whose installer has a writable layer. A
// daemon that has none runs no such installer.
func (a *actor) scratch() (*Scratch, error) {
	s := a.manager.options.Egg.Scratch
	if s == nil || s.Limit == 0 || len(s.Disks) == 0 || s.LayerBytes == nil {
		return nil, errors.New("install: no scratch budget for a writable installer")
	}
	return s, nil
}

// holdScratch reserves the budget at the admission of an install.
func (a *actor) holdScratch(c *store.Command) error {
	if !runtime.WritableInstaller(a.spec.GetInstall()) {
		return nil
	}
	s, err := a.scratch()
	if err != nil {
		return err
	}
	return s.hold(a.ctx(), c.ID)
}

// releaseScratch ends the reservation of an install once its installer is
// gone. Until then the layer still takes space, and an installer that nobody
// could stop may write on, so the removal is tried until it succeeds.
func (a *actor) releaseScratch(c *store.Command, removed bool) {
	s := a.manager.options.Egg.Scratch
	if removed {
		s.release(c.ID)
		return
	}
	if !s.holds(c.ID) {
		return
	}
	tasks, m, name, commandID := a.manager.options.Egg.Tasks, a.manager, InstallerName(a.record.ID, c.ID), c.ID
	m.wg.Go(func() {
		for backoff.Wait(m.ctx, ScratchInterval) {
			ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
			err := tasks.RemoveTask(ctx, name)
			cancel()
			if err == nil {
				s.release(commandID)
				return
			}
		}
	})
}

// scratchWatch measures one running installer.
type scratchWatch struct {
	s    *Scratch
	id   string
	kill func() error
	end  context.CancelFunc
	wg   sync.WaitGroup

	mu     sync.Mutex
	reason string
}

// watch starts to measure an installer whose layer Docker does not bound, and
// returns when it was measured once. Free space and layer size are read
// independently: adding up a large layer takes Docker a while, and the free
// space must not wait for it. Going over the budget kills the installer.
func (s *Scratch) watch(ctx context.Context, id string, kill func() error) *scratchWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &scratchWatch{s: s, id: id, kill: kill, end: cancel}
	var first sync.WaitGroup
	first.Add(2)
	w.wg.Go(func() { w.loop(ctx, first.Done, w.checkFree) })
	started := time.Now()
	w.wg.Go(func() {
		known := started
		w.loop(ctx, first.Done, func(ctx context.Context) string { return w.checkSize(ctx, &known) })
	})
	first.Wait()
	return w
}

// stop ends the measurement and says why the installer was killed, "" if it
// stayed within its budget.
func (w *scratchWatch) stop() string {
	if w == nil {
		return ""
	}
	w.end()
	w.wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reason
}

func (w *scratchWatch) loop(ctx context.Context, first func(), check func(context.Context) string) {
	once := sync.OnceFunc(first)
	defer once()
	for {
		if reason := check(ctx); reason != "" {
			w.exceeded(ctx, reason)
			return
		}
		once()
		if !backoff.Wait(ctx, ScratchInterval) {
			return
		}
	}
}

func (w *scratchWatch) exceeded(ctx context.Context, reason string) {
	w.mu.Lock()
	if w.reason == "" {
		w.reason = reason
	}
	w.mu.Unlock()
	for w.kill() != nil {
		if !backoff.Wait(ctx, time.Second) {
			return
		}
	}
}

func (w *scratchWatch) checkFree(ctx context.Context) string {
	for _, d := range w.s.Disks {
		free, err := d.Free(ctx)
		if ctx.Err() != nil {
			return ""
		}
		if err != nil {
			return "the free space of the Docker storage cannot be read: " + err.Error()
		}
		if free < w.s.Reserve {
			return fmt.Sprintf("%d bytes are free on the Docker storage, below the reserve of %d", free, w.s.Reserve)
		}
	}
	return ""
}

func (w *scratchWatch) checkSize(ctx context.Context, known *time.Time) string {
	call, cancel := context.WithDeadline(ctx, known.Add(scratchUnknown))
	defer cancel()
	size, err := w.s.LayerBytes(call, w.id)
	switch {
	case ctx.Err() != nil:
		return ""
	case err == nil:
		*known = time.Now()
		if size > w.s.Limit {
			return fmt.Sprintf("the installer wrote %d bytes, its budget is %d", size, w.s.Limit)
		}
	case time.Since(*known) >= scratchUnknown:
		return "the size of the installer's layer cannot be read: " + err.Error()
	}
	return ""
}

// watchScratch measures an installer without a limit of its own. The
// container decides, not the mode of this daemon: one from before a restart
// may have been created in the other mode.
func (a *actor) watchScratch(ctx context.Context, tasks runtime.Tasks, id string) (*scratchWatch, error) {
	s, err := a.scratch()
	if err != nil {
		return nil, err
	}
	return s.watch(ctx, id, func() error {
		kill, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return tasks.KillTask(kill, id)
	}), nil
}

// scratchExceeded ends the measurement of an installer that has stopped. If
// the budget was exceeded, it says so in the install log and to the operator.
func (a *actor) scratchExceeded(w *scratchWatch, log *install.Log, serverID, commandID string) bool {
	reason := w.stop()
	if reason == "" {
		return false
	}
	_ = log.ScratchExceeded()
	a.manager.options.Logger.Warn("installer killed: scratch limit exceeded", "server_id", serverID, "command_id", commandID, "reason", reason)
	return true
}

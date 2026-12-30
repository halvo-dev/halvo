package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	// ScratchInterval is the pause between two measurements of a layer.
	ScratchInterval = 5 * time.Second
	// scratchFreeInterval is the pause between two looks at the free space. An
	// installer can still take all of it at once: a host stays full for as
	// long as this and the kill take.
	scratchFreeInterval = 250 * time.Millisecond
	// scratchUnknown is how long the size of a layer may stay unknown before
	// the installer counts as over its budget.
	scratchUnknown = 30 * time.Second
	// scratchBounded is what an installer may take beyond the limit that Docker
	// enforces on its layer: the files that Docker itself keeps for it. At a
	// layer that is full, writes fail; the installer decides what follows.
	scratchBounded = 1 << 20
	// scratchInodes is the share of a filesystem's inodes that installers never
	// take: one in 20.
	scratchInodes = 20
	// scratchAsk bounds the question where Docker keeps layers.
	scratchAsk = 10 * time.Second
)

// Scratch is the budget of the writable layers of package-mode installers.
type Scratch struct {
	// Limit is --installer-scratch, the most one installer may write.
	Limit uint64
	// Reserve is the free space that writes never take (--disk-reserve).
	Reserve uint64
	// Storage is what Docker offers now. An upgrade of Docker can change it
	// while the daemon runs, so every installer asks again.
	Storage func(ctx context.Context) (ScratchStorage, error)
	// LayerBytes is what a container wrote outside its mounts.
	LayerBytes func(ctx context.Context, id string) (uint64, error)

	mu sync.Mutex
	// held are the disks with a reservation, by command.
	held map[string][]ScratchDisk
}

// ScratchStorage is where Docker creates the layers of containers.
type ScratchStorage struct {
	// Kernel: Docker enforces the size that a layer was created with. With and
	// without it the daemon measures and kills the installer: a container also
	// writes to files that are outside its layer.
	//
	// Without it Limit has a gap: the measurement does not see what an
	// installer writes to a file that it has deleted and keeps open. Only
	// Reserve stops that, and it stops every writable installer of the node,
	// whoever's it is, because the daemon cannot tell which one took the space.
	// A node whose tenants do not trust each other needs the kernel's limit:
	// Docker's data-root on xfs with pquota, and userns-remap.
	Kernel bool
	// Disks are the filesystems that can hold the layers. Each one reserves
	// the whole Limit for as long as an installer's container exists.
	Disks []ScratchDisk
}

// ScratchDisk is one filesystem that container layers are on.
type ScratchDisk struct {
	Admission interface {
		Hold(ctx context.Context, key string, bytes uint64) error
		Unhold(key string)
		Restore(key string, bytes uint64)
	}
	Free func(ctx context.Context) (ScratchSpace, error)
}

// ScratchSpace is what is left on a filesystem.
type ScratchSpace struct {
	Bytes uint64
	// Inodes are the free ones of TotalInodes. Both are 0 on a filesystem that
	// has no fixed number of them.
	Inodes, TotalInodes uint64
}

// lowInodes says that fewer inodes are free than installers have to leave, ""
// if there are enough.
func (s ScratchSpace) lowInodes() string {
	if reserve := s.TotalInodes / scratchInodes; s.Inodes < reserve {
		return fmt.Sprintf("%d inodes are free on the Docker storage, below the reserve of %d", s.Inodes, reserve)
	}
	return ""
}

func scratchKey(commandID string) string { return "scratch:" + commandID }

// storage asks Docker where it keeps layers. A budget without a disk is none.
func (s *Scratch) storage(ctx context.Context) (ScratchStorage, error) {
	ctx, cancel := context.WithTimeout(ctx, scratchAsk)
	defer cancel()
	st, err := s.Storage(ctx)
	if err == nil && len(st.Disks) == 0 {
		err = errNoScratch
	}
	return st, err
}

// hold reserves the budget of one install, if there are enough free inodes as
// well. Only the actor of its server does. A reservation that exists already is
// kept as it is, unless Docker stores layers elsewhere by now.
func (s *Scratch) hold(ctx context.Context, log *slog.Logger, commandID string) error {
	st, err := s.storage(ctx)
	if err != nil {
		if s.holds(commandID) {
			log.Warn("Docker does not say where it stores layers, the reservation of the installer stays as it is", "command_id", commandID, "error", err.Error())
			return nil
		}
		return err
	}
	return s.reserve(ctx, commandID, st)
}

// reserve is hold with the answer of Docker.
func (s *Scratch) reserve(ctx context.Context, commandID string, st ScratchStorage) error {
	if held := s.disks(commandID); len(held) != 0 {
		if slices.EqualFunc(held, st.Disks, func(a, b ScratchDisk) bool { return a.Admission == b.Admission }) {
			return nil
		}
		s.release(commandID)
	}
	for i, d := range st.Disks {
		if err := d.hold(ctx, scratchKey(commandID), s.Limit); err != nil {
			for _, taken := range st.Disks[:i] {
				taken.Admission.Unhold(scratchKey(commandID))
			}
			return err
		}
	}
	s.mark(commandID, st.Disks)
	return nil
}

func (d ScratchDisk) hold(ctx context.Context, key string, bytes uint64) error {
	free, err := d.Free(ctx)
	if err != nil {
		return fmt.Errorf("install: the free space of the Docker storage cannot be read: %w", err)
	}
	if reason := free.lowInodes(); reason != "" {
		return fmt.Errorf("%w: %s", runtime.Failure("disk_reserve_exceeded"), reason)
	}
	return d.Admission.Hold(ctx, key, bytes)
}

func (s *Scratch) mark(commandID string, disks []ScratchDisk) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = map[string][]ScratchDisk{}
	}
	s.held[commandID] = disks
}

func (s *Scratch) release(commandID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.held[commandID] {
		d.Admission.Unhold(scratchKey(commandID))
	}
	delete(s.held, commandID)
}

func (s *Scratch) holds(commandID string) bool {
	if s == nil {
		return false
	}
	return len(s.disks(commandID)) != 0
}

// disks are the filesystems that hold the reservation of an install.
func (s *Scratch) disks(commandID string) []ScratchDisk {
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
	storage, err := s.storage(ctx)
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
		for _, d := range storage.Disks {
			d.Admission.Restore(scratchKey(id), limit)
		}
		s.mark(id, storage.Disks)
	}
	return nil
}

var errNoScratch = errors.New("install: no scratch budget for a writable installer")

// scratch is the budget for a spec whose installer has a writable layer. A
// daemon that has none runs no such installer.
func (a *actor) scratch() (*Scratch, error) {
	s := a.manager.options.Egg.Scratch
	if s == nil || s.Limit == 0 || s.Storage == nil || s.LayerBytes == nil {
		return nil, errNoScratch
	}
	return s, nil
}

// holdScratch reserves the budget of an install at its admission.
// reserveScratch does it again before the installer is created, because the spec
// can have become one with a writable installer during the pull. So an install
// goes on if Docker is too slow to say where the layers are. An installer that ran
// before the daemon did has its reservation already (Restore).
func (a *actor) holdScratch(c *store.Command) error {
	spec, err := a.requestSpec(c)
	if err != nil || !runtime.WritableInstaller(spec.GetInstall()) {
		return err
	}
	s, err := a.scratch()
	if err != nil {
		return err
	}
	err = s.hold(a.ctx(), a.manager.options.Logger, c.ID)
	if runtime.Unanswered(err) {
		a.manager.options.Logger.Warn("Docker does not say where it stores layers, the budget of the installer is reserved later", "server_id", a.record.ID, "command_id", c.ID, "error", err.Error())
		return nil
	}
	return a.scratchRefused(c, err)
}

// holdFound reserves the budget of a writable installer that Docker has created
// only after this daemon has restored the reservations (Restore). Without one it
// must not run (S-06).
func (a *actor) holdFound(ctx context.Context, c *store.Command, commandID string, st *runtime.TaskState) error {
	if !st.Writable || st.Status == runtime.TaskExited {
		return nil
	}
	s, err := a.scratch()
	if err != nil || s.holds(commandID) {
		return err
	}
	storage, err := s.storage(ctx)
	if err != nil {
		return err
	}
	return a.build(ctx, func() error { return a.reserveScratch(c, s, storage) })
}

func (a *actor) reserveScratch(c *store.Command, s *Scratch, st ScratchStorage) error {
	return a.scratchRefused(c, s.reserve(a.ctx(), c.ID, st))
}

// scratchRefused tells the operator why there is no room, and returns err.
func (a *actor) scratchRefused(c *store.Command, err error) error {
	if errors.Is(err, runtime.Failure("disk_reserve_exceeded")) { // failInstall logs any other error
		a.manager.options.Logger.Warn("install refused: no room for the scratch limit", "server_id", a.record.ID, "command_id", c.ID, "reason", err.Error())
	}
	return err
}

// budget is what a writable installer may take, given the size that Docker
// bounds its layer to, 0 for none. The container decides, not the mode of this
// daemon: one from before a restart may have been created with another.
func (s *Scratch) budget(bounded uint64) uint64 {
	if bounded == 0 {
		return s.Limit
	}
	return bounded + scratchBounded
}

// scratchWatch measures one running installer.
type scratchWatch struct {
	s      *Scratch
	disks  []ScratchDisk
	id     string
	budget uint64
	kill   func() error
	end    context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	reason string
}

// watch starts to measure an installer, and returns when it was measured once.
// Free space and layer size are read independently: adding up a large layer
// takes a while, and the free space must not wait for it. Going over the
// budget kills the installer.
func (s *Scratch) watch(ctx context.Context, disks []ScratchDisk, id string, budget uint64, kill func() error) *scratchWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &scratchWatch{s: s, disks: disks, id: id, budget: budget, kill: kill, end: cancel}
	var first sync.WaitGroup
	first.Add(2)
	w.wg.Go(func() { w.loop(ctx, scratchFreeInterval, first.Done, w.checkFree) })
	started := time.Now()
	w.wg.Go(func() {
		known := started
		w.loop(ctx, ScratchInterval, first.Done, func(ctx context.Context) string { return w.checkSize(ctx, &known) })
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

func (w *scratchWatch) loop(ctx context.Context, interval time.Duration, first func(), check func(context.Context) string) {
	once := sync.OnceFunc(first)
	defer once()
	for {
		if reason := check(ctx); reason != "" {
			w.exceeded(ctx, reason)
			return
		}
		once()
		if !backoff.Wait(ctx, interval) {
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
	for _, d := range w.disks {
		free, err := d.Free(ctx)
		if ctx.Err() != nil {
			return ""
		}
		if err != nil {
			return "the free space of the Docker storage cannot be read: " + err.Error()
		}
		if free.Bytes < w.s.Reserve {
			return fmt.Sprintf("%d bytes are free on the Docker storage, below the reserve of %d", free.Bytes, w.s.Reserve)
		}
		if reason := free.lowInodes(); reason != "" {
			return reason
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
		if size > w.budget {
			return fmt.Sprintf("the installer wrote %d bytes, its budget is %d", size, w.budget)
		}
	case time.Since(*known) >= scratchUnknown:
		return "the size of the installer's layer cannot be read: " + err.Error()
	}
	return ""
}

// watchScratch measures a writable installer on the filesystems that hold its
// reservation; bounded is the size that Docker limits its layer to.
func (a *actor) watchScratch(ctx context.Context, tasks runtime.Tasks, commandID, id string, bounded uint64) (*scratchWatch, error) {
	s, err := a.scratch()
	if err != nil {
		return nil, err
	}
	return s.watch(ctx, s.disks(commandID), id, s.budget(bounded), func() error {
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

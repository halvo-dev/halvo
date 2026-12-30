package server

import (
	"context"
	"errors"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/mounttarget"
	"golang.org/x/sys/unix"
)

// A start with mounts first finds out where their targets are: the image can
// have a symlink on the way to one (Mounter.Resolve). A mount below the data
// directory also needs a mount point there, and the data directory belongs to
// the server: its users can put a symlink at that path (T-C12). So the start
// creates the directory through internal/daemon/fs and waits until no writer is
// busy. Once it has the placement lock of the node it takes the server's write
// gate, looks at the mount points and keeps the gate until the container has
// started (SPEC-0017 D6). SFTP, the File API and every other writer of the
// daemon wait meanwhile; no process of the server runs then.

// phaseMountPoints is the start phase that finds and creates the mount points.
// It is one of prePhases, so a stop cancels it.
const phaseMountPoints = "mount_points"

const (
	// mountLookWait bounds the look at the image.
	mountLookWait = 15 * time.Second
	// mountGateWait bounds how long a start waits for the writers of the
	// server's files. A start that does not get past them fails: without the
	// mount the server would write to the directory below it.
	mountGateWait = 10 * time.Second
	// mountGateLocked bounds the same wait while the start holds the placement
	// lock, for which the other servers of the node wait.
	mountGateLocked = 100 * time.Millisecond
	// mountPointCheck bounds the look at the mount points under the gate.
	mountPointCheck = 2 * time.Second
	// mountGateKept is how long the gate stays closed after a start call to
	// Docker that ended without an answer, if no observation comes first.
	mountGateKept = time.Minute
)

var (
	// errGateBusy: the server's files were being written during the whole wait.
	errGateBusy = errors.New("the write gate of the server stayed busy")
	// errImageLook: the image could not be looked at.
	errImageLook = errors.New("the mount targets could not be looked up in the image")
)

// mountPoints is what a start knows about the targets of its mounts. While the
// gate is held, no writer of the daemon changes the server's files.
type mountPoints struct {
	at      map[string]string // the place of each target in the container, by mount ID
	imageID string            // the image in which the places were found
	data    []string          // the places below the data directory
	refused map[string]error  // why one of them could not be created
	plain   map[string]bool   // the ones that are a plain directory
	root    *fs.Root          // the server's files; nil without such a place
	gate    *fs.RepairGate
	left    time.Duration // of mountGateWait
	leave   func()        // leaves the write gate, once; nil when it is not held
}

func (p *mountPoints) ready(place string) bool { return p.plain[place] }

// hold takes the gate, waiting for at most limit.
func (p *mountPoints) hold(ctx context.Context, limit time.Duration) error {
	if p.root == nil {
		return nil
	}
	begun := time.Now()
	wait, cancel := context.WithTimeout(ctx, min(limit, p.left))
	defer cancel()
	leave, err := p.gate.Acquire(wait)
	p.left -= time.Since(begun)
	if err != nil {
		return waited(ctx)
	}
	p.leave = leave
	return nil
}

func (p *mountPoints) letGo() {
	if p.leave != nil {
		p.leave()
		p.leave = nil
	}
}

func (p *mountPoints) closeRoot() {
	if p.root != nil {
		_ = p.root.Close(context.Background())
		p.root = nil
	}
}

func (p *mountPoints) release() {
	p.closeRoot()
	p.letGo()
}

// discardResult releases what a phase handed over when nobody takes it: the
// command was canceled meanwhile, or the daemon stops.
func discardResult(value any) {
	if points, ok := value.(*mountPoints); ok && points != nil {
		points.release()
	}
}

// startApply goes on with a start whose files are in place: with the targets of
// its mounts, if it has any, and the container.
func (a *actor) startApply(c *store.Command) error {
	specs := a.spec.GetMounts()
	if a.manager.options.Mounts == nil || len(specs) == 0 {
		return a.startContainer(c, &mountPoints{})
	}
	if err := a.phase(c, phaseMountPoints); err != nil {
		return err
	}
	id, command, image, limit := a.record.ID, c.ID, a.launchImage(), resources.DiskLimit(a.spec)
	a.async(c, capped(c, ConfigBudget), func(ctx context.Context) (any, error) {
		points, err := a.findMountPoints(ctx, id, command, image, specs, limit)
		if err == nil {
			err = a.hook("after:"+phaseMountPoints, c)
		}
		if err != nil {
			discardResult(points)
			return nil, err
		}
		return points, nil
	})
	return nil
}

// mountPointsFound is the end of the phase.
func (a *actor) mountPointsFound(c *store.Command, r workResult) error {
	if r.err != nil {
		return a.failMountPoints(c, r.err)
	}
	return a.startContainer(c, r.value.(*mountPoints))
}

func (a *actor) failMountPoints(c *store.Command, err error) error {
	switch {
	case errors.Is(err, errImageLook):
		a.manager.options.Logger.Warn("image lookup failed", "server_id", a.record.ID, "command_id", c.ID, "error", err.Error())
		a.pipeline.DaemonLine("[halvo] start failed: the image of this server could not be checked for its mounts. Start it again")
		return a.failStart(c, deadlineCode(err, "runtime_failed"))
	case errors.Is(err, errGateBusy):
		a.pipeline.DaemonLine("[halvo] start failed: the files of this server were being written for more than 10 s. Start it again")
		return a.failStart(c, "file_operation_timeout")
	case errors.Is(err, fs.ErrFenced):
		a.pipeline.DaemonLine("[halvo] start failed: a restore or a transfer has locked the files of this server. Start it again when that is done")
		return a.failStart(c, "server_busy")
	}
	return a.failStart(c, deadlineCode(err, "file_operation_timeout"))
}

// findMountPoints looks the targets up in the image and creates the missing
// mount points below the data directory, as a writer like any other. At its end
// no writer was busy, and the gate is open again.
func (a *actor) findMountPoints(ctx context.Context, id, command, image string, specs []*daemonv1.Mount, limit int64) (*mountPoints, error) {
	points := &mountPoints{left: mountGateWait, plain: map[string]bool{}, refused: map[string]error{}}
	m := a.manager.options.Mounts
	look, cancel := context.WithTimeout(ctx, mountLookWait)
	defer cancel()
	var err error
	points.at, err = m.Resolve(look, id, specs, func(ctx context.Context) (runtime.ImageView, error) {
		files, ok := a.manager.options.Runtime.(runtime.ImageFiles)
		if !ok {
			return nil, errors.New("the runtime cannot look at an image")
		}
		view, err := files.OpenImage(ctx, id, command, image)
		if err != nil {
			return nil, err
		}
		points.imageID = view.ID()
		return view, nil
	})
	if err != nil {
		return nil, errors.Join(errImageLook, err)
	}
	egg := a.manager.options.Egg
	points.data = m.DataTargets(specs, points.at)
	if len(points.data) == 0 || egg.Roots == nil || egg.Gate == nil {
		return points, nil // without a gate nobody can vouch for a mount point: none is mounted
	}
	points.gate = egg.Gate(id, limit)
	if points.root, err = egg.Roots(ctx, id, limit); err != nil {
		return nil, err
	}
	begun := time.Now()
	wait, cancel := context.WithTimeout(ctx, points.left)
	defer cancel()
	for _, place := range points.data {
		// A directory that exists stays as it is. Whether the place gets its
		// mount is decided by the look under the gate; an error here only says
		// why not.
		err = points.root.MkdirAll(wait, inDataDir(place), 0)
		if errors.Is(err, fs.ErrFenced) {
			return points, err
		}
		if wait.Err() != nil || errors.Is(err, fs.ErrBusy) {
			return points, waited(ctx)
		}
		points.refused[place] = err
	}
	points.left -= time.Since(begun)
	if err = points.hold(ctx, points.left); err != nil {
		return points, err
	}
	points.letGo()
	return points, nil
}

// lookAhead looks at the image that a phase pulled or found, for the container
// that the command creates of it: the creation has containerWriteTimeout for
// everything, and that of a server holds the placement lock of the node. If it
// fails, the creation looks itself and says what is wrong.
func (a *actor) lookAhead(ctx context.Context, id, command, image string) {
	files, ok := a.manager.options.Runtime.(runtime.ImageFiles)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, mountLookWait)
	defer cancel()
	if err := files.LookAhead(ctx, id, command, image); err != nil {
		a.manager.options.Logger.Warn("image lookup failed", "server_id", id, "command_id", command, "error", err.Error())
	}
}

// lockStart takes the placement lock of the node and then the gate, and looks
// at the mount points. The writers go on while the start waits for the lock,
// and the other servers do not wait for the writers of this one.
func (a *actor) lockStart(points *mountPoints) (unlock func(), err error) {
	for {
		unlock = a.manager.options.Resources.Placement.Lock()
		if err = points.hold(a.ctx(), mountGateLocked); err == nil {
			if err = a.checkMountPoints(points); err == nil {
				return unlock, nil
			}
		}
		unlock()
		if !errors.Is(err, errGateBusy) || points.left <= 0 {
			return nil, err
		}
		// A writer began after the phase. Wait for it without the lock.
		if err = points.hold(a.ctx(), points.left); err != nil {
			return nil, err
		}
		points.letGo()
	}
}

// checkMountPoints notes, under the gate, which places below the data directory
// are a plain directory.
func (a *actor) checkMountPoints(points *mountPoints) error {
	if points.root == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(a.ctx(), mountPointCheck)
	defer cancel()
	for _, place := range points.data {
		entry, err := points.root.Lstat(ctx, inDataDir(place)) // follows no symlink, in no segment
		if ctx.Err() != nil {
			return ctx.Err()
		}
		points.plain[place] = err == nil && entry.Mode&unix.S_IFMT == unix.S_IFDIR
		if err = errors.Join(points.refused[place], err); !points.plain[place] && err != nil {
			a.manager.options.Logger.Warn("mount point refused", "server_id", a.record.ID, "target", place, "error", err.Error())
		}
	}
	points.closeRoot()
	return nil
}

// keepGate keeps the gate closed after a start call to Docker that ended
// without an answer: Docker may still start the container and mount through the
// mount points. The next observation settles it (settleStart), or the time.
func (a *actor) keepGate(points *mountPoints) {
	if points.leave == nil {
		return
	}
	leave := points.leave
	points.leave = nil
	timer := time.AfterFunc(mountGateKept, leave)
	a.unsettled = func() { timer.Stop(); leave() }
}

// settleStart takes the first observation after such a call. A container that
// has not run yet may still be started, so it is removed; Docker does one after
// the other. The gate opens with settled.
func (a *actor) settleStart(observed *runtime.Container) (*runtime.Container, error) {
	if a.unsettled == nil || observed == nil || observed.Running || !observed.StartedAt.IsZero() {
		return observed, nil
	}
	ctx, cancel := context.WithTimeout(a.ctx(), containerWriteTimeout)
	defer cancel()
	if err := a.manager.options.Runtime.Remove(ctx, observed.ID); err != nil {
		return nil, err
	}
	return nil, nil
}

func (a *actor) settled() {
	if a.unsettled != nil {
		a.unsettled()
		a.unsettled = nil
	}
}

// waited is the failure of a wait that ended: errGateBusy, or the end of the
// phase itself.
func waited(phase context.Context) error {
	if err := phase.Err(); err != nil {
		return err
	}
	return errGateBusy
}

func inDataDir(place string) string { return strings.TrimPrefix(place, mounttarget.DataDir+"/") }

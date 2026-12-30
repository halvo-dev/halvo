package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/egg/configfile"
	"github.com/halvo/halvo/internal/daemon/egg/template"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Phase budgets of SPEC-0002 § Deadlines (D40).
const (
	VolumeBudget      = 5 * time.Minute
	PullBudget        = 15 * time.Minute
	ContainerBudget   = 2 * time.Minute
	ConfigBudget      = 2 * time.Minute
	FixupBudget       = 5 * time.Minute
	FixupAttempts     = 3
	ExecutionSlack    = 60 * time.Second
	createExecution   = VolumeBudget + PullBudget + ContainerBudget + ExecutionSlack
	stopGrace         = 30 * time.Second
	logOffsetInterval = 64 << 10
)

// Volumes provisions server volumes (internal/daemon/volume).
type Volumes interface {
	Create(ctx context.Context, id string, size int64, ready func() error) error
	Remount(ctx context.Context, id string, size int64) error
	Mountpoint(id string) string
}

// DataDirs is implemented by Volumes that separate the mounted tenant tree
// from the volume root (SPEC-0003 D50, internal/daemon/layout): DataDir
// completes the layout when no container uses the volume and returns the
// directory a new container mounts.
type DataDirs interface {
	DataDir(ctx context.Context, id string) (string, error)
}

// mountSource is the host directory a new server, installer or fixup
// container mounts at /home/container.
func (a *actor) mountSource() (string, error) {
	volumes := a.manager.options.Egg.Volumes
	if d, ok := volumes.(DataDirs); ok {
		path, err := d.DataDir(a.ctx(), a.record.ID)
		if err != nil {
			a.manager.options.Logger.Error("server data directory layout failed", "server_id", a.record.ID, "error", err.Error())
			return "", runtime.Failure("volume_failed")
		}
		return path, nil
	}
	return volumes.Mountpoint(a.record.ID), nil
}

// Images makes trusted images available (internal/daemon/image).
type Images interface {
	Ensure(ctx context.Context, key, ref string) (string, string, error)
}

// Network gates containers with network on the verified Halvo bridge
// (internal/daemon/network).
type Network interface {
	Require() error
	Gateway() (netip.Addr, error)
	// BeginStart waits for a network that is being recreated and keeps it as it
	// is until end (TASK-0675).
	BeginStart(ctx context.Context) (end func(), err error)
}

// EggOptions are the SPEC-0002 dependencies of the manager. A nil member
// keeps the M1 behavior of that step (used by the M1 state-machine tests).
type EggOptions struct {
	Volumes Volumes
	Images  Images
	Network Network
	Tasks   runtime.Tasks
	// Roots opens a server volume through internal/daemon/fs with the
	// options of D36 (config patching).
	Roots func(ctx context.Context, serverID string, quota int64) (*fs.Root, error)
	// Gate is the write gate that every root of the server shares; nil mounts
	// nothing below a data directory (SPEC-0017 D6).
	Gate func(serverID string, quota int64) *fs.RepairGate
	// StateDir holds config staging and install scripts (outside volumes).
	StateDir string
	// InstallLogDir holds the install logs (0700, files 0600).
	InstallLogDir string
	// InstallStream receives the live install output (SPEC-0014 D60); nil
	// drops it.
	InstallStream *install.Stream
	// ContainerIDs are the container user's IDs (fixup chown target).
	ContainerIDs idmap.IDs
	// Installer returns --installer-memory and the installer's TZ, the
	// validated --timezone or host zone (SPEC-0014 D8, "" is UTC), or the
	// values of the panel (SPEC-0017 D9). It is read for every install.
	Installer func() (memory uint64, timezone string)
	// Scratch bounds the writable layer of package-mode installers (SPEC-0002
	// D69); nil runs none.
	Scratch *Scratch
	// KnownZone reports whether the node knows a server's own time zone; nil is
	// runtime.KnownZone, the zone list of the host.
	KnownZone func(name string) bool
	// StateDisk admits config staging and install logs on the state
	// directory's filesystem (D23, D53); nil admits nothing.
	StateDisk interface {
		Hold(ctx context.Context, key string, bytes uint64) error
		Unhold(key string)
	}
	// LogDisk admits the install log on --install-log-dir's filesystem; the
	// same Admission as StateDisk when both share a filesystem.
	LogDisk interface {
		Hold(ctx context.Context, key string, bytes uint64) error
		Unhold(key string)
	}
	// Facts are the node facts of the JVM planner (SPEC-0004 D21); nil
	// plans without THP and without a pool cap.
	Facts func() resources.Facts
	// Storage is the data-directory start step of SPEC-0004 (`configuring`:
	// Verify, Repair while stopped, the measured check; internal/daemon/
	// datadir). Nil skips it (state-machine tests).
	Storage Storage
}

// Storage is the start part of internal/daemon/datadir.
type Storage interface {
	Prepare(ctx context.Context, id string, limit int64) error
	Blocked(id string) datadir.Failure
}

// Headroom reserved on the state filesystem.
const (
	stagingPerFile  = configfile.MaxFileBytes
	installHeadroom = 256<<10 + 1<<20 // script, slack (state filesystem)
	logHeadroom     = 8 << 20         // install log (log filesystem)
)

func (a *actor) hold(key string, bytes uint64) error {
	if d := a.manager.options.Egg.StateDisk; d != nil {
		return d.Hold(a.ctx(), key, bytes)
	}
	return nil
}

func (a *actor) unhold(key string) {
	if d := a.manager.options.Egg.StateDisk; d != nil {
		d.Unhold(key)
	}
}

func (a *actor) holdLog(key string, bytes uint64) error {
	if d := a.manager.options.Egg.LogDisk; d != nil {
		return d.Hold(a.ctx(), key, bytes)
	}
	return nil
}

func (a *actor) unholdLog(key string) {
	if d := a.manager.options.Egg.LogDisk; d != nil {
		d.Unhold(key)
	}
}

// workResult is the completion of an asynchronous phase.
type workResult struct {
	id, phase string
	value     any
	err       error
}

// syncOp runs fn on the actor goroutine for an asynchronous phase (journal
// writes must stay on the actor).
type syncOp struct {
	fn   func() error
	done chan error
}

// async runs a long phase (volume, pull, config, installer, fixup) outside
// the actor so that stops and other commands are served meanwhile. Its
// context ends at the phase deadline.
func (a *actor) async(c *store.Command, deadline time.Time, fn func(context.Context) (any, error)) {
	ctx, cancel := context.WithDeadline(a.ctx(), deadline)
	if old := a.work[c.ID]; old != nil {
		old()
	}
	a.work[c.ID] = cancel
	id, phase := c.ID, c.Phase
	a.workers.Add(1)
	a.manager.wg.Go(func() {
		defer a.workers.Done()
		defer cancel()
		value, err := fn(ctx)
		select {
		case a.workDone <- workResult{id: id, phase: phase, value: value, err: err}:
		case <-a.ctx().Done():
			discardResult(value)
		}
	})
}

// call runs fn on the actor goroutine and waits for it (from async work).
func (a *actor) call(ctx context.Context, fn func() error) error {
	op := syncOp{fn: fn, done: make(chan error, 1)}
	select {
	case a.ops <- op:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx().Done():
		return a.ctx().Err()
	}
	select {
	case err := <-op.done:
		return err
	case <-a.ctx().Done():
		return a.ctx().Err()
	}
}

func (a *actor) cancelWork(id string) {
	if cancel := a.work[id]; cancel != nil {
		cancel()
		delete(a.work, id)
	}
}

func (a *actor) command(id, phase string) *store.Command {
	for _, c := range a.pending {
		if c.ID == id && c.Phase == phase {
			return c
		}
	}
	return nil
}

// workCompleted continues the command whose asynchronous phase finished. A
// result of a canceled or superseded phase is ignored.
func (a *actor) workCompleted(r workResult) error {
	if errors.Is(r.err, ErrCrash) {
		return r.err
	}
	c := a.command(r.id, r.phase)
	if c == nil {
		discardResult(r.value)
		return nil
	}
	delete(a.work, c.ID)
	if c.Action == "console" {
		return a.consoleFinished(c, r)
	}
	if c.Action == "backup" || c.Action == "restore" || c.Action == "compare-backup" {
		return a.backupFinished(c, r)
	}
	if IsTransfer(c.Action) {
		return a.transferFinished(c, r)
	}
	if c.Action == store.ActionDeleteFiles {
		return a.deleteFilesFinished(c, r)
	}
	action := c.Action
	if action == "restart" {
		// SPEC-0005 D50: a RestartServer's start part runs the start
		// phases; their completions continue it exactly like a start's.
		action = "start"
	}
	switch action + "/" + c.Phase {
	case "create/applying_volume":
		if r.err != nil {
			return a.finish(c, deadlineCode(r.err, "provision_timeout"))
		}
		return a.createPulling(c)
	case "create/pulling":
		if r.err != nil {
			return a.finish(c, deadlineCode(r.err, "image_pull_timeout"))
		}
		a.image = a.pulled(c, r.value.(pulledImage))
		return a.createApply(c)
	case "start/pulling":
		if r.err != nil {
			return a.failStart(c, deadlineCode(r.err, "image_pull_timeout"))
		}
		a.image = a.pulled(c, r.value.(pulledImage))
		return a.startConfigure(c)
	case "start/configuring":
		if r.err != nil {
			return a.failStart(c, configCode(r.err, c.ConfigDeadline))
		}
		if a.manager.options.Egg.Storage != nil && (!a.record.VolumeReady || !a.record.DataDir) {
			// Repair provisioned a data directory that had none (an M1
			// server, or one whose directory was missing); journaled with
			// the next commit.
			a.record.VolumeReady, a.record.DataDir = true, true
		}
		c.ConfigPlan = r.value.([]configfile.Entry)
		if len(c.ConfigPlan) == 0 {
			if err := a.commit([]*store.Command{c}, nil); err != nil {
				return err
			}
			return a.startApply(c)
		}
		if err := a.phase(c, "config_planned"); err != nil {
			return err
		}
		return a.startPublish(c)
	case "start/config_planned":
		if r.err != nil {
			return a.failStart(c, configCode(r.err, c.ConfigDeadline))
		}
		return a.startApply(c)
	case "start/" + phaseMountPoints:
		return a.mountPointsFound(c, r)
	case "install/pulling":
		if r.err != nil {
			return a.failInstall(c, deadlineCode(r.err, "image_pull_timeout"), r.err)
		}
		return a.installPulled(c, a.pulled(c, r.value.(pulledImage)))
	case "install/applying_install":
		return a.installerStarted(c, r)
	case "install/applying_fixup":
		return a.fixupStarted(c, r)
	case "install/installing":
		return a.installerFinished(c, r)
	case "install/fixing":
		return a.fixupFinished(c, r)
	}
	return nil
}

func deadlineCode(err error, timeout string) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return timeout
	}
	code := runtime.Code(err)
	if code == "runtime_failed" && errors.Is(err, context.Canceled) {
		return "runtime_failed"
	}
	return code
}

func configCode(err error, deadline time.Time) string {
	if errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline) {
		return configfile.CodeTimeout
	}
	switch code := runtime.Code(err); code {
	case "network_unavailable", "volume_failed",
		// SPEC-0004 storage step of configuring (§ 1.5, § 2, § 3).
		"storage_failed", "storage_migration_required", "quota_exceeded", "quota_repair_limit_exceeded", "disk_reserve_exceeded":
		return code
	}
	return configfile.CodeFailed
}

// capped returns now+budget capped by the command's execution deadline
// (and a restart's start part by its start deadline, D50/D65).
func capped(c *store.Command, budget time.Duration) time.Time {
	d := time.Now().Add(budget)
	if bound := restartBound(c); c.Action == "restart" && !bound.IsZero() && bound.Before(d) {
		return bound
	}
	if !c.ExecutionDeadline.IsZero() && c.ExecutionDeadline.Before(d) {
		return c.ExecutionDeadline
	}
	return d
}

// restartBound is the absolute bound of a restart's start part: the earlier
// of start_deadline (stopped_at + startup timeout, set once with stopped)
// and execution_deadline (D50, D65); the stop part has only the execution
// deadline (its kill deadline governs the container).
func restartBound(c *store.Command) time.Time {
	bound := c.ExecutionDeadline
	if !c.StoppedAt.IsZero() && !c.StartDeadline.IsZero() && (bound.IsZero() || c.StartDeadline.Before(bound)) {
		bound = c.StartDeadline
	}
	return bound
}

// beginStart lets a container on the bridge start. It can wait, so it comes before
// the placement lock and before the time that Docker has for the start.
func (a *actor) beginStart(ctx context.Context) (end func(), err error) {
	if n := a.manager.options.Egg.Network; n != nil {
		return n.BeginStart(ctx)
	}
	return func() {}, nil
}

// codeZoneUnknown fails a start whose time zone the node does not know.
const codeZoneUnknown = "daemon_timezone_unknown"

// zone is the server's own time zone, "" for the zone of the node. A name that
// the node does not know is reported and never used.
func (a *actor) zone() (name string, known bool) {
	name = a.spec.GetTimezone()
	if name == "" {
		return "", true
	}
	knows := a.manager.options.Egg.KnownZone
	if knows == nil {
		knows = runtime.KnownZone
	}
	if !knows(name) {
		return "", false
	}
	return name, true
}

// launchImage is the image of the next container: the one that the pull phase
// resolved, or the spec's.
func (a *actor) launchImage() string {
	if a.image == "" || a.manager.options.Egg.Images == nil {
		return a.spec.GetImage()
	}
	return a.image
}

// launch builds the container launch: the resolved image, the rendered argv
// (single pass, one element per template, D34), the volume and the bridge.
func (a *actor) launch(command string) (runtime.Launch, error) {
	egg := a.manager.options.Egg
	gateway := ""
	if egg.Network != nil {
		if err := egg.Network.Require(); err != nil {
			return runtime.Launch{}, err
		}
		g, err := egg.Network.Gateway()
		if err != nil {
			return runtime.Launch{}, err
		}
		gateway = g.String()
	}
	// The caller holds the placement lock (D62): the cpuset, the pool size
	// for ActiveProcessorCount and the narrowing of shared containers.
	cpuset, dedicated, pool, err := a.place(a.ctx())
	if err != nil {
		return runtime.Launch{}, err
	}
	facts := a.facts()
	if !dedicated && pool > 0 {
		facts.PoolCPUs = pool
	}
	plan, err := resources.Compute(a.spec, facts)
	if err != nil {
		return runtime.Launch{}, runtime.Failure("validation_failed")
	}
	argv, err := renderStartup(a.spec, gateway, plan)
	if err != nil {
		return runtime.Launch{}, err
	}
	image := a.launchImage()
	// SPEC-0005 D12, D67: the bindings are validated with the daemon's own
	// ports and the node limit is checked before any Docker call.
	ports, _, err := a.bindings()
	if err != nil {
		return runtime.Launch{}, err
	}
	if err = a.checkCapacity(len(ports)); err != nil {
		return runtime.Launch{}, err
	}
	if len(ports) > 0 && egg.Network == nil {
		return runtime.Launch{}, runtime.Failure("validation_failed")
	}
	a.plan, a.argv = &plan, argv
	l := runtime.Launch{Command: command, Image: image, Argv: argv, Network: egg.Network != nil, HeapMiB: plan.HeapMiB, Cpuset: cpuset, Dedicated: dedicated, Ports: ports, IOWeight: a.ioWeight()}
	if runtime.OffBridge(a.spec) {
		// SPEC-0013 D3, D4, SPEC-0017 D3, D4: no bridge and no ports published
		// by this container; a start's container joins the verified sandbox or
		// the guarded host network, CreateServer's container (removed by the
		// first start) has network mode none.
		l.Network, l.Ports, l.NetworkContainer, l.Host = false, nil, a.sandbox, a.hostNetwork
	}
	if egg.Volumes != nil {
		if !a.record.VolumeReady {
			return runtime.Launch{}, runtime.Failure("volume_failed")
		}
		volume, err := a.mountSource()
		if err != nil {
			return runtime.Launch{}, err
		}
		l.Volume = volume
	}
	return l, nil
}

// createVolume is the applying_volume phase of CreateServer.
func (a *actor) createVolume(c *store.Command) error {
	egg := a.manager.options.Egg
	if egg.Network != nil {
		if err := egg.Network.Require(); err != nil {
			return a.fail(c, err)
		}
	}
	if egg.Volumes == nil {
		return a.createPulling(c)
	}
	if c.ProvisionDeadline.IsZero() {
		c.ProvisionDeadline = capped(c, VolumeBudget)
	}
	if c.Phase != "applying_volume" {
		if err := a.phase(c, "applying_volume"); err != nil {
			return err
		}
	}
	if !time.Now().Before(c.ProvisionDeadline) {
		return a.finish(c, "provision_timeout")
	}
	id, size := a.record.ID, resources.DiskLimit(a.spec)
	a.async(c, c.ProvisionDeadline, func(ctx context.Context) (any, error) {
		return nil, egg.Volumes.Create(ctx, id, size, func() error {
			return a.call(ctx, func() error {
				if a.record.VolumeReady && a.record.DataDir {
					return nil
				}
				a.record.VolumeReady, a.record.DataDir = true, true
				return a.commit(nil, nil)
			})
		})
	})
	return nil
}

func (a *actor) createPulling(c *store.Command) error {
	egg := a.manager.options.Egg
	if egg.Images == nil {
		return a.createApply(c)
	}
	return a.pull(c, a.spec.GetImage())
}

// pull is the pulling phase of every command (D33): its deadline is written
// before the phase and includes waiting for the node's pull slot.
func (a *actor) pull(c *store.Command, ref string) error {
	if c.PullDeadline.IsZero() {
		c.PullDeadline = capped(c, PullBudget)
	}
	if c.Phase != "pulling" || c.Image != ref {
		c.Image = ref
		if err := a.phase(c, "pulling"); err != nil {
			return err
		}
	}
	deadline := c.PullDeadline
	if !time.Now().Before(deadline) {
		// Resume after the deadline: only an image already present passes.
		deadline = time.Now().Add(2 * time.Second)
	}
	images, key, command, pullDeadline := a.manager.options.Egg.Images, a.record.ID, c.ID, c.PullDeadline
	output := a.pullOutput(c)
	a.async(c, deadline, func(ctx context.Context) (any, error) {
		ctx, closeOutput := output(ctx)
		defer closeOutput()
		resolved, digest, err := images.Ensure(ctx, key, ref)
		if err != nil {
			if !time.Now().Before(pullDeadline) || runtime.Code(err) == "image_pull_timeout" {
				return nil, context.DeadlineExceeded
			}
			return nil, err
		}
		a.lookAhead(ctx, key, command, resolved)
		return pulledImage{ref: resolved, digest: digest}, nil
	})
	return nil
}

// pulledImage is the result of a pulling phase: the reference to run and the
// digest it was pulled or found by.
type pulledImage struct{ ref, digest string }

// pulled returns the reference to run. If c.Image names the digest of a
// multi-arch index, the image has another one: both are kept with the server,
// while its spec or an open command names the index. The commit of the next
// phase stores them, before the container is created.
func (a *actor) pulled(c *store.Command, p pulledImage) string {
	digests := maps.Clone(a.record.PulledDigests)
	if want := digestOf(c.Image); want != "" && p.digest != "" && p.digest != want {
		if digests == nil {
			digests = map[string]string{}
		}
		digests[want] = p.digest
	}
	named := []string{digestOf(a.spec.GetImage()), digestOf(a.spec.GetInstall().GetImage())}
	for _, open := range a.pending {
		named = append(named, digestOf(open.Image))
	}
	maps.DeleteFunc(digests, func(digest, _ string) bool { return !slices.Contains(named, digest) })
	a.record.PulledDigests = digests
	return p.ref
}

// digestOf returns the digest that an image reference names, or "".
func digestOf(ref string) string {
	r, _ := image.Parse(ref) // empty with an error
	return r.Digest
}

// pullOutput prepares where the pull of c reports its progress (TASK-0560):
// an install writes to its install log and stream, every other command to the
// server's console. Neither waits for a client. The returned function runs on
// the work goroutine; the log is opened with the first line, so an image that
// is already present leaves no trace.
func (a *actor) pullOutput(c *store.Command) func(context.Context) (context.Context, func()) {
	if c.Action != "install" {
		return func(ctx context.Context) (context.Context, func()) {
			write := func(text string) {
				if !errors.Is(ctx.Err(), context.Canceled) {
					a.pipeline.DaemonLine(install.PullPrefix + text)
				}
			}
			return console.WithPullOutput(ctx, console.NewPullOutput(write, nil)), func() {}
		}
	}
	header, redactor := a.logHeader(c), newRedactor(a.spec)
	logDir, stream, logger := a.manager.options.Egg.InstallLogDir, a.manager.options.Egg.InstallStream, a.manager.options.Logger
	serverID, commandID := a.record.ID, c.ID
	return func(ctx context.Context) (context.Context, func()) {
		var log *install.Log
		failed := false
		write := func(text string) {
			// A canceled install has already written its finish marker.
			if failed || errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			var err error
			if log == nil {
				if log, err = install.OpenLog(logDir, header, redactor); err == nil {
					stream.Begin(serverID, commandID)
					log.OnLine = func(line string, end int64) { stream.Line(serverID, commandID, line, end) }
				}
			}
			if err == nil {
				err = log.PullProgress(text)
			}
			if err != nil {
				// The progress is only information; the pull goes on.
				failed = true
				logger.Warn("image pull progress not written", "server_id", serverID, "command_id", commandID, "error", err.Error())
			}
		}
		return console.WithPullOutput(ctx, console.NewPullOutput(write, nil)), func() {
			if log != nil {
				_ = log.Close()
			}
		}
	}
}

// createApply is applying_create: the M1 create rows stay valid.
func (a *actor) createApply(c *store.Command) error {
	if !time.Now().Before(c.ExecutionDeadline) {
		return a.finish(c, "provision_timeout")
	}
	fresh, err := a.manager.options.Admission.Acquire(a.ctx(), a.record.ID)
	if err != nil {
		return a.fail(c, err)
	}
	if err = a.phase(c, "applying_create"); err != nil {
		return err
	}
	if err = a.hook("before:create", c); err != nil {
		return err
	}
	unlock := a.manager.options.Resources.Placement.Lock()
	observed, err := a.createContainer(c.ID, nil)
	unlock()
	if err != nil {
		if fresh {
			a.manager.options.Admission.Release(a.record.ID)
		}
		return a.runtimeFailure(c, err)
	}
	if err = a.hook("after:create", c); err != nil {
		return err
	}
	a.record.ContainerID = observed.ID
	state := a.record.State
	if !observed.Running {
		state = daemonv1.ServerState_SERVER_STATE_OFFLINE
	}
	done(c, "")
	return a.commit([]*store.Command{c}, a.event(state, nil))
}

// prePhases are the start phases before a container exists.
// "stopped" is a RestartServer between its stop and start parts (SPEC-0005
// D50).
var prePhases = map[string]bool{"accepted": true, "stopped": true, "pulling": true, "configuring": true, "config_planned": true, phaseMountPoints: true}

// startLeader reports whether another open start already runs a pre-phase;
// later starts wait in accepted and are kicked when it ends.
func (a *actor) startLeader(c *store.Command) bool {
	for _, o := range a.open("start") {
		if o.ID != c.ID && a.work[o.ID] != nil && prePhases[o.Phase] {
			return false
		}
	}
	return true
}

// kickStarts continues starts that waited for a leader. A crash start whose
// backoff passed goes through runCrashStarts again.
func (a *actor) kickStarts() error {
	for _, c := range a.open("start") {
		if isCrashStart(c) && c.Phase == "accepted" {
			a.crashStartDue = a.crashStartDue || !a.crashStartWaits(c)
			continue
		}
		if (c.Phase == "accepted" || c.Phase == "stopped") && a.work[c.ID] == nil {
			if err := a.start(c, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *actor) failStart(c *store.Command, code string) error {
	// D50, D65: a restart's phase deadlines are capped by its start bound;
	// a phase timeout at or after that bound is the start's timeout.
	if bound := restartBound(c); c.Action == "restart" && !bound.IsZero() && !time.Now().Before(bound) && (code == configfile.CodeTimeout || code == "image_pull_timeout") {
		code = "start_timeout"
	}
	if a.startFresh[c.ID] {
		a.manager.options.Admission.Release(a.record.ID)
	}
	delete(a.startFresh, c.ID)
	if err := a.finishStart(c, code); err != nil {
		return err
	}
	return a.kickStarts()
}

func (a *actor) finishStart(c *store.Command, code string) error {
	_ = configfile.Discard(a.stagingDir(c.ID))
	a.unhold("staging:" + c.ID)
	return a.finish(c, code)
}

func (a *actor) stagingDir(id string) string {
	return configfile.StagingPath(a.manager.options.Egg.StateDir, id)
}

// startPre runs the pre-container phases of an egg start: pulling (only if
// the image is missing), configuring, config_planned (§ Phases).
func (a *actor) startPre(c *store.Command) error {
	egg := a.manager.options.Egg
	if c.Phase == "accepted" || c.Phase == "stopped" {
		if !time.Now().Before(c.ExecutionDeadline) {
			return a.finish(c, "start_timeout")
		}
		if egg.Network != nil {
			if err := egg.Network.Require(); err != nil {
				return a.fail(c, err)
			}
		}
		fresh, err := a.manager.options.Admission.Acquire(a.ctx(), a.record.ID)
		if err != nil {
			return a.fail(c, err)
		}
		a.startFresh[c.ID] = fresh
	}
	switch c.Phase {
	case "accepted", "stopped", "pulling":
		if egg.Images != nil {
			return a.pull(c, a.spec.GetImage())
		}
		return a.startConfigure(c)
	case "configuring":
		return a.startConfigure(c)
	case "config_planned":
		if err := a.hold("staging:"+c.ID, uint64(len(c.ConfigPlan))*stagingPerFile); err != nil {
			return a.failStart(c, runtime.Code(err))
		}
		return a.startPublish(c)
	case phaseMountPoints:
		return a.startApply(c)
	}
	return nil
}

// renderStartup renders the startup argv with the plan (single pass, the
// splice replaced by the planner flags) and runs D59 on the result. In shell
// mode the result is one element, the startup line without a variable value in
// it (SPEC-0002 D65); it goes into the container's STARTUP and to no process
// of the host.
func renderStartup(spec *daemonv1.ServerSpec, gateway string, plan resources.Plan) ([]string, error) {
	c := templateContext(spec, gateway, int64(plan.HeapMiB))
	if runtime.ShellMode(spec) {
		if !runtime.ShellLineAllowed(spec.GetStartupArgv()) || plan.JVM != nil {
			return nil, runtime.Failure("validation_failed")
		}
		line, err := template.RenderShell(spec.GetStartupArgv()[0], c)
		if err != nil {
			return nil, runtime.Failure(template.Code)
		}
		return []string{line}, nil
	}
	if plan.JVM != nil {
		c = c.WithSplice("JVM_OPTS", plan.JVM.Flags)
	}
	templates := spec.GetStartupArgv()
	argv, err := template.RenderArgv(templates, c)
	if err != nil {
		return nil, runtime.Failure(template.Code)
	}
	if plan.JVM != nil {
		// Every element before the splice renders to exactly one element.
		start := slices.Index(templates, "{{JVM_OPTS}}")
		if start < 0 || resources.CheckRenderedArgv(argv, start, len(plan.JVM.Flags)) != nil {
			return nil, runtime.Failure("validation_failed")
		}
	}
	if !runtime.ProgramAllowed(argv) {
		return nil, runtime.Failure("validation_failed")
	}
	return argv, nil
}

// templateContext is what the startup line and the configuration files see.
// server.ip and server.container_port are the endpoint that the game binds
// (SPEC-0017 D3), like SERVER_IP and SERVER_PORT.
func templateContext(spec *daemonv1.ServerSpec, gateway string, heapMiB int64) template.Context {
	c := template.NewContext(spec, gateway, heapMiB)
	ip, port := runtime.Endpoint(spec)
	c.IP, c.ContainerPort = ip, int64(port)
	return c
}

// facts are the node facts of the planner (THP, shared pool size).
func (a *actor) facts() resources.Facts {
	if f := a.manager.options.Egg.Facts; f != nil {
		return f()
	}
	return resources.Facts{}
}

// heap is the planner heap with the current node facts (0 on a planner
// error, which the policy has already refused).
func (a *actor) heap() int64 {
	p, err := resources.Compute(a.spec, a.facts())
	if err != nil {
		return 0
	}
	return int64(p.HeapMiB)
}

// targets renders the config files of the spec (values are templates).
func (a *actor) targets(gateway string) ([]configfile.Target, error) {
	ctx := templateContext(a.spec, gateway, a.heap())
	render := func(text string) (string, error) { return template.Render(text, ctx) }
	denied, err := fs.CompileDenylist(a.spec.GetFileDenylist())
	if err != nil {
		return nil, runtime.Failure("validation_failed")
	}
	var out []configfile.Target
	for _, f := range a.spec.GetConfigFiles() {
		parser, ok := runtime.ConfigParser(f.GetParser())
		if !ok && runtime.UnknownConfigParser(f.GetParser()) {
			// SPEC-0014 D56: a parser of a newer contract is skipped with
			// the warning config_patch_failed; the start goes on.
			a.manager.options.Logger.Warn("config patch failed", "server_id", a.record.ID, "path", f.GetPath(), "error_code", configfile.CodeFailed, "reason", "unknown parser")
			continue
		}
		if !ok {
			return nil, runtime.Failure("validation_failed")
		}
		t := configfile.Target{Path: f.GetPath(), Parser: parser, Create: f.GetCreate()}
		if f.GetPathTemplate() {
			// A refused name is a warning of PlanWarn for this file only.
			if err := t.RenderPath(render); err != nil {
				return nil, runtime.Failure(template.Code)
			}
			t.RefuseDenied(denied)
		}
		for _, e := range f.GetEdits() {
			value, err := render(e.GetValue())
			if err != nil {
				return nil, runtime.Failure(template.Code)
			}
			vt, _ := runtime.ConfigValueType(e.GetType())
			edit := configfile.Edit{Key: e.GetKey(), Value: value, Type: vt, When: e.WhenCurrentEquals, Matches: e.WhenCurrentMatches}
			if e.WhenCurrentMatches != nil {
				// The whole template has passed Render and its limits above.
				edit.Replacement, err = configfile.RenderReplacement(e.GetValue(), render)
				if err != nil {
					return nil, runtime.Failure(template.Code)
				}
			}
			t.Edits = append(t.Edits, edit)
		}
		out = append(out, t)
	}
	return out, nil
}

// root opens the server's files. limit is the disk limit of its spec: a phase in
// the background must not read the spec, which an update replaces.
func (a *actor) root(ctx context.Context, limit int64) (*fs.Root, error) {
	egg := a.manager.options.Egg
	if egg.Roots == nil {
		return nil, runtime.Failure("volume_failed")
	}
	return egg.Roots(ctx, a.id, limit)
}

// startConfigure is the plan pass (D53): render, read every file once,
// evaluate against that snapshot, stage the results and journal the plan.
func (a *actor) startConfigure(c *store.Command) error {
	storage := a.manager.options.Egg.Storage
	chown, err := a.chownOnStart()
	if err != nil {
		return a.fail(c, err)
	}
	if len(a.spec.GetConfigFiles()) == 0 && storage == nil && !chown {
		return a.startApply(c)
	}
	if c.ConfigDeadline.IsZero() {
		c.ConfigDeadline = capped(c, ConfigBudget)
	}
	if c.Phase != "configuring" {
		if err := a.phase(c, "configuring"); err != nil {
			return err
		}
	}
	if !time.Now().Before(c.ConfigDeadline) {
		return a.failStart(c, configfile.CodeTimeout)
	}
	gateway := ""
	if n := a.manager.options.Egg.Network; n != nil {
		g, err := n.Gateway()
		if err != nil {
			return a.failStart(c, "network_unavailable")
		}
		gateway = g.String()
	}
	targets, err := a.targets(gateway)
	if err != nil {
		return a.failStart(c, runtime.Code(err))
	}
	if err = a.hold("staging:"+c.ID, uint64(len(targets))*stagingPerFile); err != nil {
		return a.failStart(c, runtime.Code(err))
	}
	staging := a.stagingDir(c.ID)
	logger := a.manager.options.Logger
	console := a.pipeline
	id := a.record.ID
	limit := resources.DiskLimit(a.spec)
	a.async(c, c.ConfigDeadline, func(ctx context.Context) (any, error) {
		if storage != nil {
			// SPEC-0004 § Command journal: Verify, Repair (the server is
			// stopped) and the measured check, idempotent on resume.
			if err := storage.Prepare(ctx, id, limit); err != nil {
				return nil, err
			}
			if err := a.hook("after:storage", c); err != nil {
				return nil, err
			}
		}
		if len(targets) == 0 && !chown {
			return []configfile.Entry{}, nil
		}
		root, err := a.root(ctx, limit)
		if err != nil && len(targets) == 0 {
			logChown(logger, id, fs.OwnershipReport{}, err) // chown on start never fails the start
			return []configfile.Entry{}, nil
		}
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close(context.Background()) }()
		if chown {
			chownStart(ctx, logger, id, root)
		}
		if len(targets) == 0 {
			return []configfile.Entry{}, nil
		}
		// SPEC-0014 D46, D75: a refused ini/xml/toml patch leaves its file
		// unchanged and is a start warning, never a start failure.
		plan, err := configfile.PlanWarn(ctx, root, staging, targets, func(w configfile.Warning) {
			// Only the validated relative path and the egg key path, never
			// file content (§ Behavior 8).
			logger.Warn("config patch failed", "server_id", id, "path", w.Path, "key", w.Key, "error_code", w.Code)
			if w.Denied {
				// The value of a variable decides this, so its owner sees it too.
				console.DaemonLine(fmt.Sprintf("[halvo] config file %q was not changed: the egg denies access to the file that this name stands for", w.Path))
			}
		})
		if err != nil {
			logConfigFailure(logger, id, err)
			return nil, err
		}
		return plan, nil
	})
	return nil
}

func logConfigFailure(logger interface {
	Warn(string, ...any)
}, id string, err error) {
	var fe *configfile.FileError
	if errors.As(err, &fe) {
		// Only the validated relative path, never file content (§ Behavior 8).
		logger.Warn("config patch failed", "server_id", id, "path", fe.Path)
	}
}

// startPublish writes every planned file exactly from staging; conditions
// are never evaluated again (D53).
func (a *actor) startPublish(c *store.Command) error {
	if !time.Now().Before(c.ConfigDeadline) {
		return a.failStart(c, configfile.CodeTimeout)
	}
	plan := append([]configfile.Entry{}, c.ConfigPlan...)
	staging := a.stagingDir(c.ID)
	logger := a.manager.options.Logger
	id := a.record.ID
	limit := resources.DiskLimit(a.spec)
	a.async(c, c.ConfigDeadline, func(ctx context.Context) (any, error) {
		root, err := a.root(ctx, limit)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close(context.Background()) }()
		err = configfile.Publish(ctx, root, staging, plan, func(i int) error {
			if err := a.hook("after:publish", c); err != nil {
				return err
			}
			return a.call(ctx, func() error {
				for j := range c.ConfigPlan {
					if c.ConfigPlan[j].Index == plan[i].Index {
						c.ConfigPlan[j].State = configfile.StatePublished
					}
				}
				return a.commit([]*store.Command{c}, nil)
			})
		})
		if err != nil {
			if errors.Is(err, ErrCrash) {
				return nil, err
			}
			logConfigFailure(logger, id, err)
		}
		return nil, err
	})
	return nil
}

// quarantine is the actor's part of D42: open starts in their pre-phases and
// installs fail network_unavailable (their containers are killed), and a
// running server is stopped (safetyStop).
func (a *actor) quarantine() error {
	a.quarantined = true
	defer func() { a.quarantined = false }()
	return a.fence("network_unavailable")
}

// fence fails the server closed with code: open starts and installs fail
// (installer and fixup containers are killed) and a running server is
// stopped (safetyStop). Quarantine (D42) and a volume that failed its startup
// check (D51) use it.
func (a *actor) fence(code string) error {
	for _, c := range a.open("start") {
		if prePhases[c.Phase] || code == "volume_failed" {
			a.cancelWork(c.ID)
			if err := a.finishStart(c, code); err != nil {
				return err
			}
		}
	}
	for _, c := range a.open("install") {
		if tasks, err := a.tasks(); err == nil {
			for _, id := range []string{c.InstallerContainerID, c.FixupContainerID} {
				if id != "" {
					ctx, cancel := context.WithTimeout(a.ctx(), 10*time.Second)
					_ = tasks.KillTask(ctx, id)
					cancel()
				}
			}
		}
		if err := a.finishInstall(c, code, nil); err != nil {
			return err
		}
	}
	return a.safetyStop("internal-stop:fence-")
}

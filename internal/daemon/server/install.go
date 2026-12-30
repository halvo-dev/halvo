package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/install"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"google.golang.org/protobuf/proto"
)

// Installer limits of § Container and § Limits.
const (
	installerPids     = 4096
	installerTmpfs    = "size=256m,nosuid,nodev"
	unknownReinspect  = 30
	installScriptPath = "/mnt/install/install.sh"
)

// installExecution is the execution deadline of an InstallServer accepted
// now: the sum of its phase budgets plus 60 s (§ Deadlines).
func installExecution(spec *daemonv1.ServerSpec, reinstall bool) time.Duration {
	d := PullBudget + time.Duration(spec.GetInstall().GetTimeoutSeconds())*time.Second + FixupAttempts*FixupBudget + ExecutionSlack
	if reinstall {
		d += time.Duration(spec.GetStopTimeoutSeconds())*time.Second + stopGrace
	}
	return d
}

// installing reports the actor's operation (§ Behavior 7): an open install.
func (a *actor) installing() bool { return len(a.open("install")) > 0 }

// InstallerName and FixupName are the deterministic container names.
func InstallerName(serverID, commandID string) string {
	return "halvo-" + serverID + "-install-" + commandID
}

func FixupName(serverID, commandID string, attempt int) string {
	return "halvo-" + serverID + "-fixup-" + commandID + "-" + strconv.Itoa(attempt)
}

func (a *actor) scriptDir(commandID string) string {
	return filepath.Join(a.manager.options.Egg.StateDir, "install-scripts", commandID)
}

// baseEnv is the environment of § Container plus the egg variables. tz is
// the node's validated --timezone (SPEC-0014 D8); "" is UTC.
func baseEnv(spec *daemonv1.ServerSpec, tz string) []string {
	if tz == "" {
		tz = "UTC"
	}
	env := []string{
		// SPEC-0004 D18: the heap, as for the server container.
		"SERVER_MEMORY=" + strconv.FormatUint(uint64(resources.HeapMiB(spec)), 10),
		"SERVER_IP=0.0.0.0",
		"SERVER_PORT=" + strconv.FormatUint(uint64(spec.GetContainerPort()), 10),
		"TZ=" + tz,
	}
	keys := make([]string, 0, len(spec.GetEnvironment()))
	for k := range spec.GetEnvironment() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+spec.GetEnvironment()[k])
	}
	return env
}

// InstallerRequest is the installer container of § Container (D12, D32);
// tz is its TZ (SPEC-0014 D8). An installer in package mode differs in exactly
// two points: it has a writable layer of its own instead of a read-only
// rootfs, and SETUID and SETGID, which apt needs to leave root (D68).
func InstallerRequest(spec *daemonv1.ServerSpec, commandID, image, volume, script string, installerMemory uint64, tz string) runtime.TaskRequest {
	memory := max(spec.GetLimits().GetMemoryBytes(), installerMemory)
	cpu := max(spec.GetLimits().GetCpuPercent(), 100)
	capAdd := []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}
	writable := runtime.WritableInstaller(spec.GetInstall())
	if writable {
		capAdd = append(capAdd, "SETUID", "SETGID")
	}
	return runtime.TaskRequest{
		Name:           InstallerName(spec.GetServerId(), commandID),
		Labels:         map[string]string{"halvo.server_id": spec.GetServerId(), "halvo.command_id": commandID, "halvo.role": "installer", "halvo.attempt": "0"},
		Image:          image,
		Cmd:            []string{runtime.ShellPath(spec.GetInstall().GetShell()), installScriptPath},
		Env:            baseEnv(spec, tz),
		User:           "0:0",
		CapAdd:         capAdd,
		Network:        true,
		Mounts:         []runtime.Mount{{Source: volume, Target: "/mnt/server"}, {Source: script, Target: installScriptPath, ReadOnly: true}},
		Tmpfs:          map[string]string{"/tmp": installerTmpfs},
		MemoryBytes:    memory,
		CPUPercent:     cpu,
		Pids:           installerPids,
		ReadonlyRootfs: !writable,
	}
}

// FixupRequest hands the volume to the container user (§ Container).
//
// Deviation from § Container, stated openly: besides CHOWN the fixup gets
// DAC_READ_SEARCH. The volume root is 0750 and owned by the container user
// (mkfs root_owner), so root with only CHOWN cannot even list /mnt/server and
// `chown -R` fails on every node; DAC_READ_SEARCH only allows reading and
// traversing directories, never writing (TASK-0018 report, pending Jonas).
func FixupRequest(spec *daemonv1.ServerSpec, commandID string, attempt int, image, volume string, uid, gid int) runtime.TaskRequest {
	return runtime.TaskRequest{
		Name:           FixupName(spec.GetServerId(), commandID, attempt),
		Labels:         map[string]string{"halvo.server_id": spec.GetServerId(), "halvo.command_id": commandID, "halvo.role": "fixup", "halvo.attempt": strconv.Itoa(attempt)},
		Image:          image,
		Cmd:            []string{"chown", "-R", "--", strconv.Itoa(uid) + ":" + strconv.Itoa(gid), "/mnt/server"},
		User:           "0:0",
		CapAdd:         []string{"CHOWN", "DAC_READ_SEARCH"},
		Network:        false,
		Mounts:         []runtime.Mount{{Source: volume, Target: "/mnt/server"}},
		MemoryBytes:    spec.GetLimits().GetMemoryBytes(),
		CPUPercent:     spec.GetLimits().GetCpuPercent(),
		Pids:           512,
		ReadonlyRootfs: true,
	}
}

// installStart handles InstallServer at accepted and on resume (§ Behavior 7
// table, § Resume tables).
func (a *actor) installStart(c *store.Command) error {
	if a.volumeFailed {
		return a.finishInstall(c, "volume_failed", nil)
	}
	if a.spec.GetInstall() != nil {
		if err := a.hold("install:"+c.ID, installHeadroom); err != nil {
			return a.failInstall(c, runtime.Code(err), err)
		}
		if err := a.holdLog("install-log:"+c.ID, logHeadroom); err != nil {
			return a.failInstall(c, runtime.Code(err), err)
		}
		if err := a.holdScratch(c); err != nil {
			return a.failInstall(c, runtime.Code(err), err)
		}
	}
	switch c.Phase {
	case "accepted":
		if !time.Now().Before(c.ExecutionDeadline) {
			return a.finishInstall(c, "install_timeout", nil)
		}
		for _, o := range a.open("install") {
			if o.ID != c.ID {
				return a.finishInstall(c, "server_installing", nil)
			}
		}
		if a.spec.GetInstall() == nil {
			return a.finishInstall(c, "", nil)
		}
		egg := a.manager.options.Egg
		if egg.Network != nil {
			if err := egg.Network.Require(); err != nil {
				return a.failInstall(c, runtime.Code(err), err)
			}
		}
		if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
			if !c.Reinstall {
				return a.finishInstall(c, "server_busy", nil)
			}
			return a.installStop(c)
		}
		if c.Reinstall {
			// SPEC-0017 D2: a reinstall removes the crash excerpt.
			a.forgetCrashReport()
			if err := a.commit(nil, nil); err != nil {
				return err
			}
			a.pipeline.CrashReport(a.crashReport())
		}
		return a.installPull(c)
	case "applying_stop", "stopping":
		if a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE {
			return a.installPull(c)
		}
		return nil // the journaled internal stop resumes by its own row
	case "pulling":
		return a.installPull(c)
	case "applying_install", "installing":
		return a.installResume(c)
	case "applying_fixup", "fixing":
		return a.fixupResume(c)
	}
	return a.finishInstall(c, "validation_failed", nil)
}

// installStop stops a running server first with the egg's stop method and
// the original kill deadline; a pending start fails start_canceled.
func (a *actor) installStop(c *store.Command) error {
	c.Phase = "applying_stop"
	stop := &store.Command{ID: "internal-stop:" + c.ID, ServerID: a.record.ID, Action: "stop", Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: time.Now().Add(time.Duration(a.spec.GetStopTimeoutSeconds())*time.Second + stopGrace)}
	for _, s := range a.open("start") {
		a.cancelWork(s.ID)
	}
	if err := a.commit([]*store.Command{c, stop}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, stop)
	if err := a.stop(stop, false); err != nil {
		return err
	}
	for _, s := range a.open("start") {
		if err := a.finishStart(s, "start_canceled"); err != nil {
			return err
		}
	}
	if a.record.State == daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return a.installPull(c)
	}
	c.Phase = "stopping"
	return a.commit([]*store.Command{c}, nil)
}

// continueInstalls resumes installs that waited for the server to stop.
func (a *actor) continueInstalls() error {
	if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return nil
	}
	for _, c := range a.open("install") {
		if c.Phase == "applying_stop" || c.Phase == "stopping" {
			return a.installPull(c)
		}
	}
	return nil
}

func (a *actor) installPull(c *store.Command) error {
	if a.manager.options.Egg.Images == nil {
		a.installImage = a.spec.GetInstall().GetImage()
		return a.installApply(c)
	}
	a.installRef = a.spec.GetInstall().GetImage()
	return a.pull(c, a.installRef)
}

// installPulled goes on with the image of the pull. The spec can have changed
// meanwhile (a start brings a newer one), and everything that follows is taken
// from the newest: then its image is pulled, within the same deadline.
func (a *actor) installPulled(c *store.Command, resolved string) error {
	switch in := a.spec.GetInstall(); {
	case in == nil:
		return a.finishInstall(c, "", nil)
	case in.GetImage() != a.installRef:
		return a.installPull(c)
	}
	a.installImage = resolved
	return a.installApply(c)
}

// writeScript writes the literal script (never templated) root-owned into a
// 0700 directory under the state directory, file 0644, LF (§ Container).
func (a *actor) writeScript(c *store.Command, spec *daemonv1.ServerSpec) (string, error) {
	dir := a.scriptDir(c.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0700); err != nil { //nolint:gosec // root-only directory (§ Container)
		return "", err
	}
	path := filepath.Join(dir, "install.sh")
	return path, atomicfile.WriteFile(path, []byte(spec.GetInstall().GetScript()), atomicfile.Options{Perm: 0o644})
}

func (a *actor) tasks() (runtime.Tasks, error) {
	if a.manager.options.Egg.Tasks == nil {
		return nil, runtime.Failure("runtime_failed")
	}
	return a.manager.options.Egg.Tasks, nil
}

func (a *actor) volumePath() (string, error) {
	egg := a.manager.options.Egg
	if egg.Volumes == nil || !a.record.VolumeReady {
		return "", runtime.Failure("volume_failed")
	}
	return a.mountSource()
}

// installApply is applying_install: the deadline is written with the phase;
// then the installer is created and started (idempotently, by name).
func (a *actor) installApply(c *store.Command) error {
	if c.InstallDeadline.IsZero() {
		c.InstallDeadline = capped(c, time.Duration(a.spec.GetInstall().GetTimeoutSeconds())*time.Second)
	}
	if c.Phase != "applying_install" {
		if err := a.phase(c, "applying_install"); err != nil {
			return err
		}
	}
	return a.installResume(c)
}

// inspectTask observes a container that has run already (`installing`, `fixing`).
func (a *actor) inspectTask(name string) (*runtime.TaskState, error) {
	tasks, err := a.tasks()
	if err != nil {
		return nil, err
	}
	for i := 0; ; i++ {
		st, known, err := inspectOnce(a.ctx(), tasks, name)
		if known {
			return st, nil
		}
		if i >= unknownReinspect {
			// Still unknown after 30 s: kill and remove, then the row of dead.
			// Without a container ID (inspect failed) the deterministic name is
			// the Docker target; an empty ID is never acted on. Only a
			// confirmed kill and removal count as dead; otherwise the error
			// isolates the server and the row is retried.
			if st == nil {
				return nil, err
			}
			target := st.ID
			if target == "" {
				target = name
			}
			kctx, kcancel := context.WithTimeout(a.ctx(), 10*time.Second)
			kerr := tasks.KillTask(kctx, target)
			rerr := tasks.RemoveTask(kctx, target)
			kcancel()
			if kerr != nil || rerr != nil {
				return nil, errors.Join(errors.New("install: unknown task state could not be resolved"), kerr, rerr)
			}
			return &runtime.TaskState{ID: target, Name: name, Status: runtime.TaskDead}, nil
		}
		if !backoff.Wait(a.ctx(), inspectInterval) {
			return nil, a.ctx().Err()
		}
	}
}

// installResume observes the installer and applies its rows of § Resume tables.
func (a *actor) installResume(c *store.Command) error {
	if c.Phase == "applying_install" {
		return a.startInstaller(c)
	}
	st, err := a.inspectTask(InstallerName(a.record.ID, c.ID))
	if err != nil {
		return err
	}
	return a.installerFound(c, st)
}

func (a *actor) installerFound(c *store.Command, st *runtime.TaskState) error {
	switch {
	case st == nil:
		return a.finishInstall(c, "install_failed", nil)
	case st.Status == runtime.TaskCreated:
		return a.installApply(c)
	case st.Status == runtime.TaskRunning, st.Status == runtime.TaskExited:
		c.InstallerContainerID = st.ID
		if c.Phase != "installing" {
			if err := a.keepHidden(c); err != nil {
				return a.failInstall(c, runtime.Code(err), err)
			}
			if err := a.phase(c, "installing"); err != nil {
				return err
			}
		}
		a.follow(c, st, st.Status == runtime.TaskExited)
		return nil
	default: // dead
		return a.finishInstall(c, "install_failed", nil)
	}
}

// installerExit is the result of following an installer.
type installerExit struct {
	code     *int32
	timedOut bool
	dead     bool
	// scratch: killed because of what it wrote outside the volume (D69).
	scratch bool
}

func (a *actor) logHeader(c *store.Command) install.Header {
	var vars []string
	for k := range a.spec.GetEnvironment() {
		vars = append(vars, k)
	}
	sort.Strings(vars)
	hidden := append([]string{}, a.spec.GetRedactedVariables()...)
	sort.Strings(hidden)
	return install.Header{ServerID: a.record.ID, CommandID: c.ID, Image: a.spec.GetInstall().GetImage(), Variables: vars, Hidden: hidden}
}

// newRedactor hides the values of the spec's hidden variables.
func newRedactor(spec *daemonv1.ServerSpec) *install.Redactor {
	var values []string
	for _, k := range spec.GetRedactedVariables() {
		values = append(values, spec.GetEnvironment()[k])
	}
	return install.NewRedactor(values)
}

// keepSpec journals the spec that the installer is about to be created from. A
// newer one can arrive as soon as Docker is asked, also while the daemon is down,
// and Docker can create the container of the first request long after it: every
// attempt asks for the same container then, and the log hides the values that the
// container has (D41, S-13). image is the one that the pull resolved.
func (a *actor) keepSpec(c *store.Command, spec *daemonv1.ServerSpec, image string) error {
	spec = proto.CloneOf(spec)
	if spec.GetInstall() != nil {
		spec.Install.Image = image
	}
	b, err := proto.Marshal(spec)
	if err != nil {
		return err
	}
	c.InstallerSpec = b
	return a.commit([]*store.Command{c}, nil)
}

// keepHidden leaves only the hidden variables of the spec in the journal, and the
// image for the fix-up, once the installer runs: there is no further request for
// it. The caller commits.
func (a *actor) keepHidden(c *store.Command) error {
	spec, err := installerSpec(c)
	if err != nil || spec.GetInstall() == nil {
		return err // an older daemon kept no more
	}
	kept := &daemonv1.ServerSpec{ServerId: spec.GetServerId(), Generation: spec.GetGeneration(), RedactedVariables: spec.GetRedactedVariables(), Environment: map[string]string{},
		Install: &daemonv1.InstallSpec{Image: spec.GetInstall().GetImage()}}
	for _, k := range kept.RedactedVariables {
		if v, ok := spec.GetEnvironment()[k]; ok {
			kept.Environment[k] = v
		}
	}
	c.InstallerSpec, err = proto.Marshal(kept)
	return err
}

// installerSpec is what the journal has of the spec of the installer: all of it
// until the installer runs, then what keepHidden leaves. It is nil before the
// first request, and for the installer of an older daemon.
func installerSpec(c *store.Command) (*daemonv1.ServerSpec, error) {
	if len(c.InstallerSpec) == 0 {
		return nil, nil
	}
	spec := &daemonv1.ServerSpec{}
	if err := proto.Unmarshal(c.InstallerSpec, spec); err != nil {
		return nil, fmt.Errorf("install: spec of the installer: %w", err)
	}
	return spec, nil
}

// requestSpec is the spec for the containers of an install: that of the first
// request for the installer, or the newest if there was none. Once the installer
// runs, it has only the image.
func (a *actor) requestSpec(c *store.Command) (*daemonv1.ServerSpec, error) {
	spec, err := installerSpec(c)
	if err != nil || spec.GetInstall() != nil {
		return spec, err
	}
	return a.spec, nil
}

// installerRedactor hides the values that the installer has. If the journal has
// none, those of the newest spec are all that is known.
func (a *actor) installerRedactor(c *store.Command) (*install.Redactor, error) {
	spec, err := installerSpec(c)
	if err != nil {
		return nil, err
	}
	if spec == nil {
		spec = a.spec
	}
	return newRedactor(spec), nil
}

// follow reads the installer's Docker log from log_offset through the
// redactor into the install log and waits for the exit, at the original
// install deadline killing it (§ Resume tables, D41). A writable installer is
// under measurement from before the first wait until it has exited.
func (a *actor) follow(c *store.Command, st *runtime.TaskState, exited bool) {
	tasks, _ := a.tasks()
	id := st.ID
	header := a.logHeader(c)
	hide, hideErr := a.installerRedactor(c)
	logDir := a.manager.options.Egg.InstallLogDir
	offset := c.LogOffset
	stream, serverID := a.manager.options.Egg.InstallStream, a.record.ID
	a.async(c, c.InstallDeadline, func(ctx context.Context) (any, error) {
		if hideErr != nil {
			return nil, hideErr
		}
		var watch *scratchWatch
		if st.Writable && !exited {
			var err error
			if watch, err = a.watchScratch(ctx, tasks, c.ID, id, st.ScratchBytes); err != nil {
				return nil, err
			}
			defer watch.stop()
		}
		log, err := install.OpenLog(logDir, header, hide)
		if err != nil {
			return nil, err
		}
		defer func() { _ = log.Close() }()
		// SPEC-0014 D60: the redacted lines go live to the install stream.
		stream.Begin(serverID, c.ID)
		log.OnLine = func(line string, end int64) { stream.Line(serverID, c.ID, line, end) }
		out, err := tasks.TaskOutput(ctx, id, !exited)
		if err == nil {
			written, gap, cerr := copyFrom(ctx, out, log, offset, func(n int64) error {
				return a.call(ctx, func() error { c.LogOffset = n; return a.commit([]*store.Command{c}, nil) })
			})
			_ = out.Close()
			if gap {
				_ = log.Gap()
			}
			offset = written
			err = cerr
		}
		code, werr := int32(0), ctx.Err()
		if werr == nil {
			code, werr = tasks.WaitTask(ctx, id)
		}
		if a.scratchExceeded(watch, log, serverID, c.ID) {
			return installerExit{scratch: true}, nil
		}
		if werr != nil {
			// Only the phase deadline kills; a daemon shutdown leaves the
			// installer running for the resume (§ Resume tables).
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				killTask(tasks, id)
				return installerExit{timedOut: true}, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return installerExit{dead: true}, nil
		}
		_ = err
		_ = a.call(ctx, func() error { c.LogOffset = offset; return nil })
		return installerExit{code: &code}, nil
	})
}

// copyFrom skips the first offset bytes of the output (already in the log)
// and copies the rest; gap reports fewer bytes than offset (rotated away).
func copyFrom(ctx context.Context, r io.Reader, w io.Writer, offset int64, progress func(int64) error) (int64, bool, error) {
	if _, err := io.CopyN(io.Discard, r, offset); err != nil {
		if errors.Is(err, io.EOF) {
			return offset, true, nil
		}
		return offset, false, err
	}
	total, last := offset, offset
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return total, false, werr
			}
			total += int64(n)
			if total-last >= logOffsetInterval {
				if perr := progress(total); perr != nil {
					return total, false, perr
				}
				last = total
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, false, nil
			}
			return total, false, err
		}
		if ctx.Err() != nil {
			return total, false, ctx.Err()
		}
	}
}

func (a *actor) installerFinished(c *store.Command, r workResult) error {
	if r.err != nil {
		return a.failInstall(c, deadlineCode(r.err, "install_timeout"), r.err)
	}
	exit := r.value.(installerExit)
	switch {
	case a.quarantined:
		return a.finishInstall(c, "network_unavailable", exit.code)
	case exit.timedOut:
		return a.finishInstall(c, "install_timeout", nil)
	case exit.scratch, exit.dead, exit.code == nil:
		return a.finishInstall(c, "install_failed", nil)
	case *exit.code != 0:
		return a.finishInstall(c, "install_failed", exit.code)
	}
	if err := a.hook("before:applying_fixup", c); err != nil {
		return err
	}
	return a.nextFixup(c)
}

// nextFixup is "next attempt or fail" of § Resume tables.
func (a *actor) nextFixup(c *store.Command) error {
	if c.FixupAttempt >= FixupAttempts {
		if c.FixupTimedOut {
			return a.finishInstall(c, "fixup_timeout", nil)
		}
		return a.finishInstall(c, "install_failed", nil)
	}
	c.FixupAttempt++
	c.FixupDeadline = capped(c, FixupBudget)
	c.FixupContainerID = ""
	c.FixupTimedOut = false
	if err := a.phase(c, "applying_fixup"); err != nil {
		return err
	}
	return a.fixupResume(c)
}

// fixupResume observes the fixup and applies its rows of § Resume tables.
func (a *actor) fixupResume(c *store.Command) error {
	if c.Phase == "applying_fixup" {
		return a.startFixup(c)
	}
	st, err := a.inspectTask(FixupName(a.record.ID, c.ID, c.FixupAttempt))
	if err != nil {
		return err
	}
	return a.fixupFound(c, st)
}

func (a *actor) fixupFound(c *store.Command, st *runtime.TaskState) error {
	switch {
	case st == nil:
		return a.nextFixup(c)
	case st.Status == runtime.TaskCreated:
		if err := a.phase(c, "applying_fixup"); err != nil {
			return err
		}
		return a.fixupResume(c)
	case st.Status == runtime.TaskRunning:
		c.FixupContainerID = st.ID
		if c.Phase != "fixing" {
			if err := a.phase(c, "fixing"); err != nil {
				return err
			}
		}
		a.waitFixup(c, st.ID)
		return nil
	case st.Status == runtime.TaskExited && st.ExitCode == 0:
		return a.finishInstall(c, "", installerCode(c))
	default: // exited ≠ 0 or dead
		return a.nextFixup(c)
	}
}

func installerCode(*store.Command) *int32 { zero := int32(0); return &zero }

type fixupExit struct {
	code     int32
	timedOut bool
	failed   bool
}

func (a *actor) waitFixup(c *store.Command, id string) {
	tasks, _ := a.tasks()
	a.async(c, c.FixupDeadline, func(ctx context.Context) (any, error) {
		code, err := tasks.WaitTask(ctx, id)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				killTask(tasks, id)
				return fixupExit{timedOut: true}, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return fixupExit{failed: true}, nil
		}
		return fixupExit{code: code}, nil
	})
}

func (a *actor) fixupFinished(c *store.Command, r workResult) error {
	if r.err != nil {
		return a.failInstall(c, runtime.Code(r.err), r.err)
	}
	exit := r.value.(fixupExit)
	if a.quarantined {
		return a.finishInstall(c, "network_unavailable", nil)
	}
	if exit.timedOut {
		c.FixupTimedOut = true
		return a.nextFixup(c)
	}
	if exit.failed || exit.code != 0 {
		return a.nextFixup(c)
	}
	return a.finishInstall(c, "", installerCode(c))
}

// failInstall finishes an install with the code of err, logging the cause of
// an unexpected error (runtime_failed) like fail does: the panel only sees
// the code, the operator needs the cause.
func (a *actor) failInstall(c *store.Command, code string, err error) error {
	if code == "runtime_failed" && err != nil {
		a.manager.options.Logger.Warn("command failed", "server_id", a.record.ID, "command_id", c.ID, "action", c.Action, "phase", c.Phase, "error_code", code, "error", err.Error())
	}
	return a.finishInstall(c, code, nil)
}

// finishInstall journals done with the outcome (exit code, redacted tail ≤
// 8 KiB) and only then removes the installer and fixup containers, the raw
// Docker logs with them, and the script.
func (a *actor) finishInstall(c *store.Command, code string, exit *int32) error {
	a.cancelWork(c.ID)
	defer a.unhold("install:" + c.ID)
	defer a.unholdLog("install-log:" + c.ID)
	outcome := &store.InstallOutcome{ExitCode: exit}
	if path, err := install.LogPath(a.manager.options.Egg.InstallLogDir, a.record.ID, c.ID); err == nil && a.manager.options.Egg.InstallLogDir != "" {
		tail, truncated, err := install.Tail(path)
		if err == nil {
			outcome.LogTail, outcome.LogTruncated = tail, truncated
			// SPEC-0014 D19, D60: the finish marker keeps the last install's
			// state in its log across daemon restarts (after the owner's
			// tail, so the shortened log is unchanged).
			if merr := install.AppendMarker(path, code == "", code); merr != nil {
				a.manager.options.Logger.Warn("install log marker not written", "server_id", a.record.ID, "command_id", c.ID, "error", merr.Error())
			}
		}
	}
	a.manager.options.Egg.InstallStream.Finish(a.record.ID, c.ID, code == "")
	c.Install = outcome
	if err := a.finish(c, code); err != nil {
		return err
	}
	a.cleanupInstall(c)
	return nil
}

// cleanupInstall removes what an install leaves. Its containers go outside the
// actor: Docker can hold one for a while, mostly one that it did not start in
// time, and starts it then (TASK-0759).
func (a *actor) cleanupInstall(c *store.Command) {
	// The reservation of a writable layer ends with the installer: until then the
	// layer takes space, and an installer that nobody could stop may write on.
	s, commandID := a.manager.options.Egg.Scratch, c.ID
	release := func() { s.release(commandID) }
	if tasks := a.manager.options.Egg.Tasks; tasks == nil {
		release()
	} else {
		a.removeInstallTask(tasks, InstallerName(a.id, c.ID), c.ID, release)
		for i := 1; i <= c.FixupAttempt; i++ {
			a.removeInstallTask(tasks, FixupName(a.id, c.ID, i), c.ID, func() {})
		}
	}
	if a.manager.options.Egg.StateDir != "" {
		_ = os.RemoveAll(a.scriptDir(c.ID))
	}
}

// removeInstallTask removes a container of an install that is done, and tries
// until Docker has done it; after a restart RemoveFinishedTasks goes on. As long
// as Docker creates a container, it says that there is none: if it may still do
// that, the removal goes on for lateCreateLimit. A deletion of the server waits
// for the first try and has its own ones then.
func (a *actor) removeInstallTask(tasks runtime.Tasks, name, commandID string, removed func()) {
	m, log := a.manager, a.manager.options.Logger.With("server_id", a.id, "command_id", commandID, "container", name)
	first := sync.OnceFunc(a.workers.Done)
	a.workers.Add(1)
	m.wg.Go(func() {
		defer first()
		defer a.lateCreates.Delete(name)
		end, pause, failed := time.Now().Add(lateCreateLimit), backoff.New(removeInterval, removeIntervalMax), false
		for {
			err := removeTask(m.ctx, tasks, name)
			switch {
			case err == nil:
				removed()
				if failed {
					log.Info("installer container removed")
				}
				failed = false
				if _, late := a.lateCreates.Load(name); !late || !time.Now().Before(end) {
					return
				}
			case !failed && m.ctx.Err() == nil:
				log.Warn("removing an installer container failed, trying again", "error_code", runtime.Code(err), "error", err.Error())
				failed = true
			}
			first()
			if !backoff.Wait(m.ctx, pause.Next()) {
				return
			}
		}
	})
}

func removeTask(ctx context.Context, tasks runtime.Tasks, id string) error {
	ctx, cancel := context.WithTimeout(ctx, taskRemoveTimeout)
	defer cancel()
	return tasks.RemoveTask(ctx, id)
}

// RemoveFinishedTasks removes installer and fixup containers, and the container
// of an image lookup, whose command is done (daemon start, § Phases). One that
// cannot be removed does not keep the others.
func (m *Manager) RemoveFinishedTasks(ctx context.Context) error {
	tasks := m.options.Egg.Tasks
	if tasks == nil {
		return nil
	}
	listing, cancel := context.WithTimeout(ctx, taskRemoveTimeout)
	list, err := tasks.ListTasks(listing)
	cancel()
	if err != nil {
		return err
	}
	var failed []error
	for _, t := range list {
		c, err := m.options.Store.Command(ctx, t.Labels["halvo.command_id"])
		if err != nil {
			return errors.Join(append(failed, err)...)
		}
		if c == nil || c.Phase == "done" {
			if err = removeTask(ctx, tasks, t.ID); err != nil {
				failed = append(failed, fmt.Errorf("remove finished installer: %w", err))
				continue
			}
			if t.Labels["halvo.role"] == "installer" {
				m.options.Egg.Scratch.release(t.Labels["halvo.command_id"])
			}
		}
	}
	return errors.Join(failed...)
}

// removeFinishedTasks is RemoveFinishedTasks at the start of the daemon. A Docker
// that does not answer holds the start up only for a moment: what is left then
// is removed later, because it may still run and write to a volume.
func (m *Manager) removeFinishedTasks() {
	first, cancel := context.WithTimeout(m.ctx, taskRemoveTimeout)
	err := m.RemoveFinishedTasks(first)
	cancel()
	if err == nil {
		return
	}
	m.options.Logger.Warn("removing finished installer containers failed, trying again", "error", err.Error())
	m.wg.Go(func() {
		for pause := backoff.New(removeInterval, removeIntervalMax); backoff.Wait(m.ctx, pause.Next()); {
			if m.RemoveFinishedTasks(m.ctx) == nil {
				m.options.Logger.Info("finished installer containers removed")
				return
			}
		}
	})
}

func killTask(tasks runtime.Tasks, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = tasks.KillTask(ctx, id)
}

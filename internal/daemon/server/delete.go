package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Deletion phases of SPEC-0005 D47, D62–D64, D69 (§ State machines). The
// record holds the last phase reached; an attempt continues after it and
// never re-enters an earlier one.
const (
	PhaseFenced            = "fenced"
	PhaseWorkersStopped    = "workers_stopped"
	PhaseDrained           = "drained"
	PhaseContainersRemoved = "containers_removed"
	PhaseDataRemoved       = "data_removed"
	PhaseQuotaReleased     = "quota_released"
	PhaseStoreCleared      = "store_cleared"
	PhaseDone              = "done"
)

// deletionPhases in protocol order.
var deletionPhases = []string{PhaseFenced, PhaseWorkersStopped, PhaseDrained, PhaseContainersRemoved, PhaseDataRemoved, PhaseQuotaReleased, PhaseStoreCleared, PhaseDone}

// DeleteAttemptWindow is the minimum execution window of one DeleteServer
// attempt (D62: accepted + max(15 min, estimated purge time)).
const DeleteAttemptWindow = 15 * time.Minute

// DeleteStepRetries bounds the retries of a failing step inside an attempt
// (D62: up to 3, backoff 1 s, 4 s, 16 s).
const DeleteStepRetries = 3

// DeleteOptions are the deletion dependencies. Every member is optional in
// the state-machine tests; the daemon wires all of them.
type DeleteOptions struct {
	// Workers is the file-operation side of the worker fence (D63): new
	// operations are refused and running ones canceled; it returns once
	// each has exited and holds no root.
	Workers interface {
		CancelServer(ctx context.Context, id string) error
	}
	// Sessions closes every console, file and SFTP session of the server,
	// also without a revocation entry (S-03), and fails later checks.
	Sessions interface{ CloseServer(id string) }
	// Roots is roots.Registry.Retire (D47 (2)).
	Roots interface {
		Retire(ctx context.Context, id string) error
	}
	// Migration stops a loop-volume migration at its phase boundary
	// (canceled_for_delete) and removes its leftovers (D47 (1), (4)).
	Migration interface {
		CancelForDelete(ctx context.Context, id string) error
		Leftovers(ctx context.Context, id string, stagingPurge func(context.Context) error) error
	}
	// Data is the data directory (quota.Manager): purge with KeepRoot
	// (D64, D69), the staging purge and Deprovision.
	Data interface {
		Exists(id string) (bool, error)
		Purge(ctx context.Context, id string, cursor fs.PurgeCursor, budget fs.PurgeBudget) (fs.PurgeCursor, bool, error)
		PurgeStaging(ctx context.Context, id string, cursor fs.PurgeCursor, budget fs.PurgeBudget) (fs.PurgeCursor, bool, error)
		Deprovision(ctx context.Context, id string) error
	}
	// Forget drops the in-memory storage state (datadir.Manager.Forget).
	Forget func(id string)
	// Backoff replaces the step backoff 1 s, 4 s, 16 s (tests).
	Backoff func(retry int) time.Duration
	// Budget is the per-step purge budget (zero: fs defaults).
	Budget fs.PurgeBudget
}

func (o DeleteOptions) backoff(retry int) time.Duration {
	if o.Backoff != nil {
		return o.Backoff(retry)
	}
	return time.Second << (2 * (retry - 1)) // 1 s, 4 s, 16 s
}

// EnableDelete installs the deletion dependencies that exist only after
// the manager (the root registry, the revocation authority, file
// operations, the migration job) and releases deletions resumed at start.
func (m *Manager) EnableDelete(o DeleteOptions) {
	m.mu.Lock()
	m.options.Delete = o
	ready := m.deleteReady
	m.mu.Unlock()
	m.deleteOnce.Do(func() { close(ready) })
}

func (m *Manager) deleteOptions() DeleteOptions {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.options.Delete
}

// Deleted lists every server with a deletion record (any phase). The daemon
// fences their sessions, roots and file operations at start (S-03, D63).
func (m *Manager) Deleted(ctx context.Context) ([]string, error) {
	records, err := m.options.Store.Deletions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(records))
	for id := range records {
		out = append(out, id)
	}
	return out, nil
}

// workerCount counts the actor's asynchronous phases (D63 acknowledgements).
type workerCount struct {
	mu   sync.Mutex
	n    int
	idle chan struct{}
}

func (w *workerCount) Add(int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == 0 {
		w.idle = make(chan struct{})
	}
	w.n++
}

func (w *workerCount) Done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n--
	if w.n == 0 {
		close(w.idle)
	}
}

// wait returns once no worker runs.
func (w *workerCount) wait(ctx context.Context) error {
	for {
		w.mu.Lock()
		if w.n == 0 {
			w.mu.Unlock()
			return nil
		}
		idle := w.idle
		w.mu.Unlock()
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// checkDeleting loads the fence from a deletion record once per actor.
func (a *actor) checkDeleting() error {
	if a.deleting || a.deletionChecked {
		return nil
	}
	rec, err := a.manager.options.Store.Deletion(a.ctx(), a.record.ID)
	if err != nil {
		return journalError{err}
	}
	a.deletionChecked = true
	if rec != nil {
		a.deleting = true
	}
	return nil
}

// acceptDelete journals a DeleteServer attempt (D62: one execution window
// per command ID, fixed at acceptance) and runs or resumes the protocol.
func (a *actor) acceptDelete(req request, id string) error {
	now := time.Now()
	c := &store.Command{ID: req.command.GetCommandId(), ServerID: id, Action: "delete", ReceivedAt: now, ExecutionDeadline: now.Add(DeleteAttemptWindow)}
	c, fresh, err := a.manager.options.Store.Accept(a.ctx(), c, req.command.GetExpiresAt().AsTime())
	if err != nil {
		return reject(req, err)
	}
	req.reply <- response{message: report(c)}
	if !fresh {
		return nil
	}
	a.pending = append(a.pending, c)
	a.record.StartAfterBoot = false // as Accept stored it
	if err = a.hook("after:accepted", c); err != nil {
		return err
	}
	rec, err := a.manager.options.Store.Deletion(a.ctx(), id)
	if err != nil {
		return journalError{err}
	}
	if rec == nil {
		unknown, err := a.unknownServer(c)
		if err != nil {
			return err
		}
		if unknown {
			// S-04, D47: a server ID this node holds nothing of succeeds
			// untouched (no record is written).
			return a.finish(c, "")
		}
		rec = &store.Deletion{ServerID: id}
	}
	if rec.Phase == PhaseDone {
		return a.finish(c, "")
	}
	for _, o := range a.open("delete") {
		if o.ID != c.ID {
			// One attempt at a time: the open attempt keeps its window.
			return a.finish(c, "server_busy")
		}
	}
	rec.Attempts++
	if err = a.manager.options.Store.SetDeletion(a.ctx(), rec); err != nil {
		return journalError{err}
	}
	a.deleting, a.deletionChecked = true, true
	a.runDeletion(c)
	return nil
}

// unknownServer reports a server this node holds nothing of: no local
// record, no container, no open command, no data directory.
func (a *actor) unknownServer(c *store.Command) (bool, error) {
	if len(a.record.Spec) > 0 || a.record.ContainerID != "" || a.record.VolumeReady || a.record.ObservationFailed {
		return false, nil
	}
	for _, o := range a.pending {
		if o.ID != c.ID && o.Phase != "done" {
			return false, nil
		}
	}
	observed, err := a.observe()
	if err != nil {
		return false, err
	}
	if observed != nil {
		return false, nil
	}
	if data := a.manager.deleteOptions().Data; data != nil {
		exists, err := data.Exists(a.record.ID)
		if err != nil || exists {
			return false, err
		}
	}
	return true, nil
}

// deleteResume continues an open DeleteServer after a crash with its
// journaled attempt deadline (D62).
func (a *actor) deleteResume(c *store.Command) error {
	a.deleting, a.deletionChecked = true, true
	a.runDeletion(c)
	return nil
}

// runDeletion runs the protocol outside the actor (its waits and the purge
// are long); every actor-side effect goes through a.call.
func (a *actor) runDeletion(c *store.Command) {
	if a.deletionRunning {
		return
	}
	a.deletionRunning = true
	m, id, deadline := a.manager, c.ID, c.ExecutionDeadline
	m.wg.Go(func() {
		select {
		case <-m.deleteReady:
		case <-m.ctx.Done():
			return
		}
		d := &deletion{a: a, c: c, id: id, deadline: deadline, o: m.deleteOptions()}
		d.run()
	})
}

type deletion struct {
	a        *actor
	c        *store.Command // read and written on the actor only
	id       string         // of c
	deadline time.Time      // of c
	o        DeleteOptions
	rec      *store.Deletion
}

// deleteFailure is a failed step with its catalog code.
type deleteFailure struct {
	code string
	err  error
}

func (f deleteFailure) Error() string { return f.code + ": " + f.err.Error() }
func (f deleteFailure) Unwrap() error { return f.err }

func (d *deletion) logger() interface{ Warn(string, ...any) } { return d.a.manager.options.Logger }

func (d *deletion) run() {
	a := d.a
	ctx, cancel := context.WithDeadline(a.ctx(), d.deadline)
	defer cancel()
	err := d.protocol(ctx)
	if a.ctx().Err() != nil {
		return // the daemon stops; the attempt resumes with its deadline
	}
	if isCrash(err) {
		a.manager.fatal(err)
		return
	}
	code := ""
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded) || !time.Now().Before(d.deadline):
		// D62: the attempt window passed; the cursor stays as persisted.
		code = "server_delete_timeout"
	default:
		code = runtime.Code(err)
		var f deleteFailure
		if errors.As(err, &f) {
			code = f.code
		}
		if code == "" || code == "internal" {
			code = "storage_failed"
		}
	}
	if code != "" {
		a.manager.options.Logger.Warn("server deletion attempt failed; the next DeleteServer resumes", "server_id", a.id, "command_id", d.id, "error_code", code, "error", err.Error())
	}
	_ = a.call(context.WithoutCancel(a.ctx()), func() error {
		a.deletionRunning = false
		if d.rec != nil && code != "" {
			d.rec.LastError = code
			if e := a.manager.options.Store.SetDeletion(a.ctx(), d.rec); e != nil {
				return journalError{e}
			}
		}
		if d.c.Phase == "done" {
			return nil
		}
		return a.finish(d.c, code)
	})
}

// protocol walks the phases after the record's cursor.
func (d *deletion) protocol(ctx context.Context) error {
	a := d.a
	rec, err := a.manager.options.Store.Deletion(ctx, a.id)
	if err != nil {
		return err
	}
	if rec == nil {
		rec = &store.Deletion{ServerID: a.id, Attempts: 1}
	}
	d.rec = rec
	next := 0
	for i, p := range deletionPhases {
		if p == rec.Phase {
			next = i + 1
		}
	}
	if next > 2 {
		// Past workers_stopped (a resumed attempt or a restart): the
		// in-memory fences are installed again; they are idempotent and
		// change no phase.
		if err = d.refence(ctx); err != nil {
			return err
		}
	}
	for _, phase := range deletionPhases[next:] {
		if err = d.hook("before:delete:"+phase, d.c); err != nil {
			return err
		}
		if err = d.phase(ctx, phase); err != nil {
			return err
		}
		rec.Phase = phase
		if phase == PhaseDone {
			rec.LastError = ""
		}
		if err = a.manager.options.Store.SetDeletion(ctx, rec); err != nil {
			return err
		}
		if err = d.hook("after:delete:"+phase, d.c); err != nil {
			return err
		}
	}
	return nil
}

func (d *deletion) hook(point string, c *store.Command) error {
	if h := d.a.manager.options.Hook; h != nil {
		return h(point, c)
	}
	return nil
}

// step runs fn and retries a failure up to DeleteStepRetries times with
// the backoff, inside the attempt window (D62).
func (d *deletion) step(ctx context.Context, code string, fn func(context.Context) error) error {
	var err error
	for retry := 0; retry <= DeleteStepRetries; retry++ {
		if retry > 0 {
			timer := time.NewTimer(d.o.backoff(retry))
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if err = d.hook("delete-step:"+code, d.c); err != nil {
			if isCrash(err) {
				return err
			}
		} else if err = fn(ctx); err == nil {
			return nil
		}
		if isCrash(err) || ctx.Err() != nil {
			return err
		}
		d.logger().Warn("server deletion step failed", "server_id", d.a.id, "step", code, "retry", retry, "error", err.Error())
	}
	var f deleteFailure
	if errors.As(err, &f) {
		return err
	}
	return deleteFailure{code: runtime.Code(err), err: err}
}

func (d *deletion) phase(ctx context.Context, phase string) error {
	switch phase {
	case PhaseFenced:
		return d.fenced(ctx)
	case PhaseWorkersStopped:
		return d.workersStopped(ctx)
	case PhaseDrained:
		return d.drained(ctx)
	case PhaseContainersRemoved:
		return d.step(ctx, "runtime_failed", d.removeContainers)
	case PhaseDataRemoved:
		return d.dataRemoved(ctx)
	case PhaseQuotaReleased:
		if d.o.Data == nil {
			return nil
		}
		return d.step(ctx, "storage_failed", func(ctx context.Context) error {
			return storageFailure(d.o.Data.Deprovision(ctx, d.a.id))
		})
	case PhaseStoreCleared:
		return d.step(ctx, "storage_failed", d.clearStore)
	case PhaseDone:
		return nil
	}
	return errors.New("server: unknown deletion phase " + phase)
}

func storageFailure(err error) error {
	if err == nil {
		return nil
	}
	return deleteFailure{code: "storage_failed", err: err}
}

// fenced (1): the actor already refuses every other command; an open
// UpdateResources finishes or rolls back within its own deadline, and a
// loop-volume migration stops at its phase boundary.
func (d *deletion) fenced(ctx context.Context) error {
	a := d.a
	for {
		open := false
		if err := a.call(ctx, func() error { open = len(a.open("update")) > 0; return nil }); err != nil {
			return err
		}
		if !open {
			break
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	if d.o.Migration == nil {
		return nil
	}
	return d.step(ctx, "storage_failed", func(ctx context.Context) error {
		return storageFailure(d.o.Migration.CancelForDelete(ctx, a.id))
	})
}

// workersStopped (D63): the container-create fence, every install, fixup
// and start worker canceled (their containers killed; open starts and
// restarts fail start_canceled, explicitly, D66), the file operations
// canceled, and every worker confirmed gone.
func (d *deletion) workersStopped(ctx context.Context) error {
	a := d.a
	if err := a.call(ctx, a.stopWorkers); err != nil {
		return err
	}
	if err := a.workers.wait(ctx); err != nil {
		return err
	}
	if backups := a.manager.options.Backups; backups != nil {
		if err := backups.CancelDownloads(ctx, a.id); err != nil {
			return err
		}
	}
	if d.o.Workers != nil {
		return d.step(ctx, "runtime_failed", func(ctx context.Context) error { return d.o.Workers.CancelServer(ctx, a.id) })
	}
	return nil
}

// stopWorkers runs on the actor.
func (a *actor) stopWorkers() error {
	a.createFenced = true
	var changed []*store.Command
	for _, c := range a.pending {
		if c.Phase == "done" || c.Action == "delete" || c.Action == actionTransferCancel || c.Action == "stop" || c.Action == "kill" {
			continue
		}
		a.cancelWork(c.ID)
		switch c.Action {
		case "backup", "restore", "compare-backup":
			// The worker journals its terminal receipt only after its cgroup is empty.
			continue
		case "start", "restart":
			_ = a.finishStartCleanup(c)
			done(c, "start_canceled")
			changed = append(changed, c)
		case "install":
			if tasks, err := a.tasks(); err == nil {
				for _, id := range []string{c.InstallerContainerID, c.FixupContainerID} {
					if id != "" {
						killTask(tasks, id)
					}
				}
			}
			if err := a.finishInstall(c, "server_deleting", nil); err != nil {
				return err
			}
		default:
			done(c, "server_deleting")
			changed = append(changed, c)
		}
	}
	for id, cancel := range a.work {
		cancel()
		delete(a.work, id)
	}
	if len(changed) == 0 {
		return nil
	}
	return a.commit(changed, nil)
}

// drained (2): sessions closed, the root registry entry retired and
// drained (new acquisitions fail server_deleting).
func (d *deletion) drained(ctx context.Context) error {
	id := d.a.id
	if d.o.Sessions != nil {
		d.o.Sessions.CloseServer(id)
	}
	if d.o.Roots == nil {
		return nil
	}
	if err := d.step(ctx, "runtime_failed", func(ctx context.Context) error { return d.o.Roots.Retire(ctx, id) }); err != nil {
		return err
	}
	if backups := d.a.manager.options.Backups; backups != nil {
		if err := backups.DeleteRestore(ctx, id); err != nil {
			return err
		}
	}
	// SPEC-0011: a transfer's staging, repository and source fence go
	// before the data directory is purged (D9, D35(5), D37).
	if tr := d.a.manager.options.Transfers; tr != nil {
		return d.step(ctx, "storage_failed", func(ctx context.Context) error { return tr.DeleteServer(ctx, id) })
	}
	return nil
}

// refence installs the in-memory fences again for an attempt that resumes
// after drained (they do not survive a daemon restart).
func (d *deletion) refence(ctx context.Context) error {
	a := d.a
	if err := a.call(ctx, func() error { a.createFenced = true; return nil }); err != nil {
		return err
	}
	if d.o.Migration != nil {
		if err := d.o.Migration.CancelForDelete(ctx, a.id); err != nil {
			return storageFailure(err)
		}
	}
	if d.o.Workers != nil {
		if err := d.o.Workers.CancelServer(ctx, a.id); err != nil {
			return err
		}
	}
	if d.o.Sessions != nil {
		d.o.Sessions.CloseServer(a.id)
	}
	if backups := a.manager.options.Backups; backups != nil {
		if err := backups.CancelDownloads(ctx, a.id); err != nil {
			return err
		}
	}
	if d.o.Roots != nil {
		return d.o.Roots.Retire(ctx, a.id)
	}
	return nil
}

// removeContainers (3): the server container is killed and removed, and
// every installer and fixup container of the server.
func (d *deletion) removeContainers(ctx context.Context) error {
	a := d.a
	rt := a.manager.options.Runtime
	for {
		observed, err := a.observe()
		if err != nil {
			return err
		}
		if observed == nil {
			break
		}
		if observed.Running {
			kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = rt.Kill(kctx, observed.ID)
			cancel()
			if err != nil {
				if o, e := a.observe(); e != nil || o == nil || o.Running {
					return err
				}
			}
			// The actor's monitor journals the exit (offline).
			if err = d.waitStopped(ctx); err != nil {
				return err
			}
		}
		rctx, cancel := context.WithTimeout(ctx, containerWriteTimeout)
		err = rt.Remove(rctx, observed.ID)
		cancel()
		if err != nil {
			return err
		}
	}
	if err := a.call(ctx, func() error {
		a.stopMonitor()
		a.clearEgress()
		a.dropRunning()
		a.record.ContainerID, a.record.Ports = "", nil
		a.manager.options.Admission.Release(a.id)
		event := a.event(daemonv1.ServerState_SERVER_STATE_OFFLINE, nil)
		return a.commit(nil, event)
	}); err != nil {
		return err
	}
	tasks := a.manager.options.Egg.Tasks
	if tasks == nil {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	list, err := tasks.ListTasks(lctx)
	cancel()
	if err != nil {
		return err
	}
	prefix := "halvo-" + a.id + "-"
	for _, t := range list {
		if !strings.HasPrefix(t.Name, prefix+"install-") && !strings.HasPrefix(t.Name, prefix+"fixup-") && !strings.HasPrefix(t.Name, prefix+"look-") {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = tasks.KillTask(tctx, t.ID)
		err = tasks.RemoveTask(tctx, t.ID)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// waitStopped waits until the actor journaled the exit of its container.
func (d *deletion) waitStopped(ctx context.Context) error {
	a := d.a
	for {
		var state daemonv1.ServerState
		if err := a.call(ctx, func() error { state = a.record.State; return nil }); err != nil {
			return err
		}
		observed, err := a.observe()
		if err != nil {
			return err
		}
		if observed == nil || !observed.Running {
			if state != daemonv1.ServerState_SERVER_STATE_STOPPING && state != daemonv1.ServerState_SERVER_STATE_RUNNING && state != daemonv1.ServerState_SERVER_STATE_STARTING {
				return nil
			}
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		if observed == nil || !observed.Running {
			// No monitor delivered the exit (none attached): journal it.
			if err = a.call(ctx, func() error {
				if isUp(a.record.State) {
					return a.exited(0)
				}
				return nil
			}); err != nil {
				return err
			}
		}
	}
}

// dataRemoved (4): migration leftovers, then fs.Purge with KeepRoot until
// contents-done, the cursor persisted after every step and contents_done
// persisted before Deprovision (D64, D69).
func (d *deletion) dataRemoved(ctx context.Context) error {
	a := d.a
	id := a.id
	if d.o.Migration != nil {
		if err := d.step(ctx, "storage_failed", func(ctx context.Context) error {
			return storageFailure(d.o.Migration.Leftovers(ctx, id, d.purgeStaging))
		}); err != nil {
			return err
		}
	}
	if d.o.Data == nil || d.rec.ContentsDone {
		return nil
	}
	if err := d.step(ctx, "storage_failed", func(ctx context.Context) error {
		for {
			var cursor fs.PurgeCursor
			if err := cursor.UnmarshalBinary(d.rec.PurgeCursor); err != nil {
				return storageFailure(err)
			}
			next, done, err := d.o.Data.Purge(ctx, id, cursor, d.o.Budget)
			if b, e := next.MarshalBinary(); e == nil {
				d.rec.PurgeCursor = b
				if e = a.manager.options.Store.SetDeletion(ctx, d.rec); e != nil {
					return e
				}
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return storageFailure(err)
			}
			if e := d.hook("after:purge-step", d.c); e != nil {
				return e
			}
			if done {
				return nil
			}
		}
	}); err != nil {
		return err
	}
	d.rec.ContentsDone = true
	return a.manager.options.Store.SetDeletion(ctx, d.rec)
}

// purgeStaging removes a migration's staging directory through fs.Purge.
func (d *deletion) purgeStaging(ctx context.Context) error {
	if d.o.Data == nil || d.rec.StagingDone {
		return nil
	}
	a := d.a
	for {
		var cursor fs.PurgeCursor
		if err := cursor.UnmarshalBinary(d.rec.StagingCursor); err != nil {
			return err
		}
		next, done, err := d.o.Data.PurgeStaging(ctx, a.id, cursor, d.o.Budget)
		if b, e := next.MarshalBinary(); e == nil {
			d.rec.StagingCursor = b
		}
		if err != nil {
			return err
		}
		if done {
			d.rec.StagingDone = true
		}
		if e := a.manager.options.Store.SetDeletion(ctx, d.rec); e != nil {
			return e
		}
		if done {
			return nil
		}
	}
}

// clearStore (6): every local row except the deletion record, the
// revocation watermark and the journal; the actor forgets the server.
func (d *deletion) clearStore(ctx context.Context) error {
	a := d.a
	if err := a.manager.options.Store.ClearServer(ctx, a.id); err != nil {
		return err
	}
	if d.o.Forget != nil {
		d.o.Forget(a.id)
	}
	return a.call(ctx, func() error {
		a.record = &store.Server{ID: a.id}
		a.spec, a.running, a.plan, a.argv = nil, nil, nil, nil
		a.volumeFailed = false
		return nil
	})
}

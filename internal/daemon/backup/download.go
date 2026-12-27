package backup

import (
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
)

type downloadGrant struct {
	command        *store.Command                  // contains no credentials
	prepare        *daemonv1.PrepareBackupDownload // memory only; never journaled
	ctx            context.Context
	cancel         context.CancelFunc
	claimed        chan struct{}
	ready          chan struct{} // prepared-grant renewer joined before execution
	done           chan struct{}
	active, ending bool // guarded by Service.mu
	expires        time.Time
	// SPEC-0006 D124. exporting: the download waits for its export and its
	// token opens nothing. export: the token opens this export; release ends
	// its use and is nil once the token was exchanged (guarded by Service.mu).
	exporting bool
	export    *Export
	release   func()
}

// PrepareDownload is called by the server actor after node and lifecycle
// checks. The command receipt acknowledges preparation, not stream completion.
func (s *Service) PrepareDownload(ctx context.Context, command *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	s.workersMu.Lock()
	defer s.workersMu.Unlock()
	if s.closed {
		return nil, runtime.Failure("operation_canceled")
	}
	_, action, _, err := Validate(command)
	if err != nil {
		return nil, err
	}
	if action != "download" {
		return nil, invalid()
	}
	b := command.GetPrepareBackupDownload()
	now := time.Now()
	if !now.Before(b.GetExpiresAt().AsTime().Add(5*time.Second)) || b.GetExpiresAt().AsTime().After(now.Add(10*time.Minute+5*time.Second)) {
		return nil, invalid()
	}
	s.mu.Lock()
	fenced := s.downloadFenced[b.GetServerId()]
	s.mu.Unlock()
	if fenced {
		return nil, runtime.Failure("server_deleting")
	}
	if old, e := s.o.Store.Command(ctx, command.GetCommandId()); e != nil || old != nil {
		if e != nil {
			return nil, e
		}
		if old.Phase != "done" {
			// Acceptance can precede a failed STARTED transaction. No
			// credentials or grant survived that failure; settle it explicitly.
			if e = s.fence(old.Backup.ID); e != nil {
				return nil, e
			}
			if e = s.recoverDownload(old); e != nil {
				return nil, e
			}
		}
		return commandReport(old), nil
	}
	s.mu.Lock()
	err = s.checkPreparedGrant(b)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	exporting := false
	if b.GetResumableExport() {
		id, e := s.o.Store.LinkedBackupExport(ctx, b.GetDownloadId())
		if e != nil {
			return nil, e
		}
		if id != "" {
			return s.prepareExportToken(ctx, command, id)
		}
		exporting = s.exportsPossible(ctx, b)
	}
	deadline := now.Add(time.Duration(b.GetLease().GetDurationSeconds()) * time.Second)
	c := &store.Command{ID: command.GetCommandId(), ServerID: b.GetServerId(), Action: "download", ReceivedAt: now, ExecutionDeadline: deadline, Backup: &store.BackupAttempt{ID: b.GetDownloadId(), RepositoryID: b.GetRepository().GetRepositoryId(), LeaseID: b.GetLease().GetLeaseId(), Epoch: s.o.Store.Epoch(), Deadline: deadline, Export: exporting}}
	c, _, err = s.o.Store.Accept(ctx, c, command.GetExpiresAt().AsTime())
	if err != nil {
		return nil, err
	}
	if err = s.hook("download:prepare-accepted"); err != nil {
		return nil, err
	}
	events := []*daemonv1.OperationEvent{s.leaseEvent(c, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_STARTED, false)}
	if exporting {
		// Progress before STARTED tells the panel that this download gets an
		// export; STARTED without it is a stream.
		events = slices.Insert(events, 0, exportProgress(b.GetDownloadId(), 0))
	}
	if err = s.completePrepare(ctx, c, events...); err != nil {
		return nil, err
	}
	g := s.newGrant(c, b)
	g.exporting = exporting
	s.addGrant(g)
	if exporting {
		s.wg.Go(func() { s.runExport(g) })
	} else {
		s.wg.Go(func() { s.waitDownload(g) })
	}
	return commandReport(c), nil
}

// completePrepare journals the receipt of an accepted Prepare with its events.
func (s *Service) completePrepare(ctx context.Context, c *store.Command, events ...*daemonv1.OperationEvent) error {
	result := s.finish(c, nil, nil)
	data, err := proto.Marshal(result)
	if err != nil {
		return err
	}
	c.Backup.Result = data
	c.Phase, c.CompletedAt, c.Outcome = "done", result.GetCompletedAt().AsTime(), result.GetOutcome()
	return s.o.Store.CommitOperations(ctx, c, events...)
}

func (s *Service) newGrant(c *store.Command, b *daemonv1.PrepareBackupDownload) *downloadGrant {
	ctx, cancel := context.WithCancel(s.ctx)
	return &downloadGrant{command: c, prepare: proto.Clone(b).(*daemonv1.PrepareBackupDownload), ctx: ctx, cancel: cancel, claimed: make(chan struct{}), ready: make(chan struct{}), done: make(chan struct{}), expires: b.GetExpiresAt().AsTime().Add(5 * time.Second)}
}

func (s *Service) addGrant(g *downloadGrant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Deletion can win while Prepare writes its receipt. This grant has no
	// process and must settle canceled even if deletion already took its list.
	if s.downloadFenced[g.prepare.GetServerId()] {
		g.cancel()
	}
	s.downloads[g.prepare.GetTokenJti()] = g
}

// checkPreparedGrant runs under mu; workersMu serializes Prepare insertions.
func (s *Service) checkPreparedGrant(b *daemonv1.PrepareBackupDownload) error {
	if len(s.downloads) >= 4096 {
		return runtime.Failure("rate_limited")
	}
	if s.downloads[b.GetTokenJti()] != nil {
		return invalid()
	}
	tokens := 0
	for _, g := range s.downloads {
		if g.prepare.GetDownloadId() == b.GetDownloadId() && (!g.exporting || !g.ending) {
			return invalid()
		}
		if g.export != nil && g.prepare.GetServerId() == b.GetServerId() {
			tokens++
		}
	}
	if b.GetResumableExport() && tokens >= exportTokensPerServer {
		return runtime.Failure("rate_limited")
	}
	return nil
}

func (s *Service) waitDownload(g *downloadGrant) {
	timer := time.NewTimer(time.Until(minTime(g.command.Backup.Deadline, g.expires)))
	defer timer.Stop()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var cause error
	waiting := true
	for waiting {
		select {
		case <-g.claimed:
			close(g.ready)
			<-g.done
			return
		case <-g.ctx.Done():
			cause, waiting = context.Canceled, false
		case <-timer.C:
			cause, waiting = runtime.Failure("token_expired"), false
		case <-tick.C:
			err := s.hook("download:before-renew")
			if err == nil {
				err = s.event(g.ctx, g.command, daemonv1.LeaseEventKind_LEASE_EVENT_KIND_RENEWED, false)
			}
			if err != nil {
				cause, waiting = err, false
			}
		}
	}
	s.mu.Lock()
	if g.active {
		s.mu.Unlock()
		close(g.ready)
		// The timer/cancellation can race the claimed-channel handoff.
		// Token expiry alone never cancels a stream admitted before expiry.
		if errorCode(cause) != "token_expired" || !time.Now().Before(g.command.Backup.Deadline) {
			g.cancel()
		}
		<-g.done
		return
	}
	g.ending = true
	s.mu.Unlock()
	kind, cause := idleDownloadOutcome(g.command, cause)
	s.endDownload(g, 0, cause, kind)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Download consumes exactly one prepared grant matched by the verified token's
// jti and route identities. abort must unblock a stalled HTTP write immediately.
// writeHeader runs on the first byte, after repository and sandbox admission.
func (s *Service) Download(ctx context.Context, server, backup, jti string, out io.Writer, writeHeader func(string), abort func()) error {
	s.mu.Lock()
	g := s.downloads[jti]
	if g == nil || g.ending || g.active || g.exporting || g.export != nil || g.prepare.GetServerId() != server || g.prepare.GetBackupId() != backup || !time.Now().Before(g.prepare.GetExpiresAt().AsTime().Add(5*time.Second)) || s.downloadFenced[server] {
		s.mu.Unlock()
		return runtime.Failure("not_found")
	}
	node, same := 0, 0
	for _, other := range s.downloads {
		if other.active {
			node++
			if other.prepare.GetServerId() == server {
				same++
			}
		}
	}
	if node >= 4 || same >= 2 {
		s.mu.Unlock()
		return runtime.Failure("rate_limited")
	}
	g.active = true
	close(g.claimed)
	s.mu.Unlock()
	<-g.ready
	stream, cancel := context.WithDeadline(ctx, g.command.Backup.Deadline)
	stop := context.AfterFunc(g.ctx, cancel)
	stopAbort := context.AfterFunc(stream, abort)
	defer func() { stopAbort(); stop(); cancel() }()
	// IDs are already validated and contain only ASCII letters/digits. The
	// frozen Prepare contract carries no display names (D37 fallback).
	pace, donePace := s.usePace(server)
	defer donePace()
	limit := s.downloadLimit(stream, g.prepare.GetDownloadLimitKib())
	counter := &downloadWriter{Writer: out, ctx: stream, header: func() { writeHeader(downloadName(server, backup)) }}
	result, err := s.execute(stream, g.command, g.prepare.GetRepository(), Mounts{DownloadLimitKiB: limit}, func(work context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
		stopWrite := context.AfterFunc(work, abort)
		defer stopWrite()
		dump, ok := r.(interface {
			Dump(context.Context, restic.Repo, string, string, io.Writer) error
		})
		if !ok {
			return nil, runtime.Failure("host_requirement_failed")
		}
		gz := gzip.NewWriter(pacedWriter{Writer: counter, ctx: work, pace: pace, limitKiB: limit})
		if e := dump.Dump(work, repo, g.prepare.GetSnapshotId(), "/data", gz); e != nil {
			return nil, e
		}
		if e := work.Err(); e != nil {
			return nil, e
		}
		return nil, gz.Close()
	})
	if err == nil && result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		err = runtime.Failure(result.GetErrorCode())
	}
	// execute proves the cgroup empty before returning a result. A setup
	// refusal may precede it, so fence again before publishing any proof.
	if fenceErr := s.fence(g.command.Backup.ID); fenceErr != nil {
		err = fenceErr
		s.dropDownload(g)
		return err
	}
	s.endDownload(g, counter.bytes, err, g.command.Backup.LeaseEndKind)
	return err
}

func downloadName(server, backup string) string { return server + "-" + backup + ".tar.gz" }

type downloadWriter struct {
	io.Writer
	ctx    context.Context
	bytes  uint64
	header func()
}

func (w *downloadWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > 0 && w.header != nil {
		w.header()
		w.header = nil
	}
	n, err := w.Writer.Write(p)
	if n < 0 || n > len(p) {
		return 0, io.ErrShortWrite
	}
	w.bytes += uint64(n)
	return n, err
}

func idleDownloadOutcome(c *store.Command, cause error) (daemonv1.LeaseEventKind, error) {
	kind := daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
	if !time.Now().Before(c.Backup.Deadline) {
		kind, cause = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_KILLED_AT_DEADLINE, runtime.Failure("backup_timeout")
	}
	return kind, cause
}

func (s *Service) recoverDownload(c *store.Command) error {
	cause := error(runtime.Failure("backup_interrupted"))
	if c.Backup.Export {
		cause = runtime.Failure("operation_interrupted")
	}
	kind, cause := idleDownloadOutcome(c, cause)
	events, err := s.downloadSettlement(c, 0, cause, kind)
	if err != nil {
		return err
	}
	return s.commitDownload(c, events)
}

func (s *Service) downloadSettlement(c *store.Command, bytes uint64, cause error, kind daemonv1.LeaseEventKind) ([]*daemonv1.OperationEvent, error) {
	code := ""
	if cause != nil {
		code = errorCode(cause)
	}
	if c.Phase != "done" {
		r := s.finish(c, nil, cause)
		var err error
		c.Backup.Result, err = proto.Marshal(r)
		if err != nil {
			return nil, err
		}
		c.Phase, c.CompletedAt, c.Outcome, c.ErrorCode = "done", r.GetCompletedAt().AsTime(), r.GetOutcome(), r.GetErrorCode()
	}
	outcome := &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Download{Download: &daemonv1.BackupDownloadOutcome{DownloadId: c.Backup.ID, ServerId: c.ServerID, Bytes: bytes, Completed: cause == nil, ErrorCode: code}}}
	c.Backup.Fenced = true
	c.Backup.LeaseEndKind = kind
	return []*daemonv1.OperationEvent{outcome, s.leaseEvent(c, kind, true)}, nil
}

func (s *Service) commitDownload(c *store.Command, events []*daemonv1.OperationEvent) error {
	write, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.hook("download:before-terminal-commit"); err != nil {
		return err
	}
	return s.o.Store.CommitOperations(write, c, events...)
}

func (s *Service) endDownload(g *downloadGrant, bytes uint64, cause error, kind daemonv1.LeaseEventKind) {
	events, err := s.downloadSettlement(g.command, bytes, cause, kind)
	if err != nil {
		s.dropDownload(g)
		return
	}
	s.settleDownload(g, events)
}

// settleDownload commits the terminal events and drops the grant.
func (s *Service) settleDownload(g *downloadGrant, events []*daemonv1.OperationEvent) {
	defer s.dropDownload(g)
	retry := backoff.New(time.Second, 30*time.Second)
	for {
		err := s.commitDownload(g.command, events)
		if err == nil {
			return
		}
		slog.Error("backup download settlement retrying", "server_id", g.command.ServerID, "error_code", "backup_failed")
		if err = s.hook("download:settlement-failed"); err != nil {
			return
		}
		if !backoff.Wait(s.ctx, retry.Next()) {
			return
		}
	}
}
func (s *Service) dropDownload(g *downloadGrant) {
	s.mu.Lock()
	delete(s.downloads, g.prepare.GetTokenJti())
	g.prepare = nil // release repository credentials
	close(g.done)
	s.mu.Unlock()
	g.cancel()
}

// CancelDownloads joins every stream before deletion may remove its root, and
// removes the server's exports.
// The in-memory fence also refuses a grant racing with server deletion.
func (s *Service) CancelDownloads(ctx context.Context, server string) error {
	s.mu.Lock()
	s.downloadFenced[server] = true
	s.mu.Unlock()
	if err := s.hook("download:deletion-fenced"); err != nil {
		return err
	}
	if err := s.cancelGrants(ctx, func(g *downloadGrant) bool { return g.command.ServerID == server }); err != nil {
		return err
	}
	return s.removeExports(func(e store.BackupExport) bool { return e.ServerID == server })
}

// cancelGrants cancels the matching downloads and joins them. match runs under
// Service.mu.
func (s *Service) cancelGrants(ctx context.Context, match func(*downloadGrant) bool) error {
	s.mu.Lock()
	var grants []*downloadGrant
	for _, g := range s.downloads {
		if match(g) {
			grants = append(grants, g)
		}
	}
	s.mu.Unlock()
	for _, g := range grants {
		g.cancel()
	}
	for _, g := range grants {
		select {
		case <-g.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

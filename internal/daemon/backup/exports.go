package backup

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"log/slog"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/restic"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SPEC-0006 D124: a resumable download is served from an export, the bytes of
// the streamed download written once to <backups-dir>/exports/<id>.tar.gz. The
// area is private to the daemon; a file is only ever found through the journal
// (store.BackupExport), which names the server and backup it belongs to.
const (
	exportsDir = "exports"
	// exportWindow is the step in which a build takes budget and disk.
	exportWindow = 64 << 20
	// exportBuildsPerNode builds run at once, one per server. As many downloads
	// at once, one per server again, measure their snapshot before a build.
	exportBuildsPerNode = 2
	// exportSlotWait is how long a download waits for its slots before it
	// streams. A small backup is built within it. A big one takes hours at the
	// download limit, and its server must not hold up the others: whoever
	// clicked "download" rather gets a stream now than an export later.
	exportSlotWait   = 15 * time.Second
	exportDefaultMax = 100 << 30
	// exportTokensPerServer bounds the prepared export tokens of one server
	// (S-08). They stay until they expire, also after their exchange, so one
	// server could fill the node's table of prepared downloads without it.
	// The panel issues no more either (exportTokensPerServer there).
	exportTokensPerServer = 8
	exportProgressEvery   = 5 * time.Second
	// exportHandover protects a finished export from eviction until the
	// panel's token for it arrives.
	exportHandover = time.Minute
	// exportRetry is how long an export whose file could not be removed is left
	// alone: evictions take the next one meanwhile.
	exportRetry = time.Minute
	// An export no token arrived for (a canceled download) goes after
	// exportUnclaimed, a used one exportIdle after its last use, and every one
	// exportMaxAge after it was built; never while something uses it.
	exportUnclaimed = 10 * time.Minute
	exportIdle      = time.Hour
	exportMaxAge    = 24 * time.Hour
	// exportUseEvery is how often the journal follows the uses of an export: a
	// session may send many small requests.
	exportUseEvery = time.Minute
	// exportDropWindow bounds the expires_at of a DropBackupExport.
	exportDropWindow = 10 * time.Minute
)

// SupportsExports reports whether a daemon with this NodeLink contract offers
// resumable downloads: their messages came with v1.13.
func SupportsExports(contract string) bool {
	major, minor, ok := strings.Cut(strings.TrimPrefix(contract, "v"), ".")
	a, err1 := strconv.Atoi(major)
	b, err2 := strconv.Atoi(minor)
	return ok && err1 == nil && err2 == nil && (a > 1 || a == 1 && b >= 13)
}

// Export describes the export a download token opened.
type Export struct {
	ID, Name, SHA256 string
	Size             int64
	LimitKiB         uint64 // the node's download limit, 0 is unlimited
}

// ExportReader reads one export; reads fail once the export was removed.
type ExportReader interface {
	io.ReaderAt
	io.Closer
	// Pace is shared by all running downloads of the server until Close: a
	// response may outlive the session that started it.
	Pace() *Pace
}

type exportFile struct {
	store.BackupExport
	uses   int       // guarded by exportArea.mu
	pinned time.Time // no eviction before; guarded by exportArea.mu
	stored time.Time // the journaled LastUsedAt; guarded by exportArea.mu
	// removing is set while the file is deleted, without a lock, and closed
	// afterwards; guarded by exportArea.mu. Until then the export counts
	// against the budget, but nothing finds it any more.
	removing chan struct{}
	gone     atomic.Bool // reads fail
	// stuck: the file could not be removed, no eviction tries again before;
	// guarded by exportArea.mu.
	stuck time.Time
	// partial is the name of an unfinished file that could not be removed. It
	// belongs to no server, so nothing finds it, but it takes budget.
	partial string
}

func (e *exportFile) path() string {
	if e.partial != "" {
		return e.partial
	}
	return exportPath(e.ID)
}

// expires is the end of the retention of an unused export.
func (e *exportFile) expires() time.Time {
	if e.LastUsedAt.IsZero() {
		return e.CreatedAt.Add(exportUnclaimed)
	}
	return minTime(e.LastUsedAt.Add(exportIdle), e.CreatedAt.Add(exportMaxAge))
}

type exportArea struct {
	mu       sync.Mutex
	files    map[string]*exportFile
	reserved uint64          // budget taken by running builds
	building map[string]bool // servers with a running build
	sizing   map[string]bool // servers whose snapshot is being measured
	freed    chan struct{}   // closed when a slot of either kind is free again
	timer    *time.Timer
	closed   bool
	// link gives a finished file its name; it never replaces another file.
	link func(from, to string) error
	// off: every download streams until the next start, because the
	// filesystem has no hard links or the area could not be recovered.
	off bool
	// unrecovered: the area holds files that nothing knows, so nobody can say
	// that an export is gone.
	unrecovered bool
}

func exportPath(id string) string { return path.Join(exportsDir, id+".tar.gz") }

// startExports recovers the export area. Exports are a convenience on top of
// the streamed download, so a failure turns them off instead of stopping the
// daemon.
func (s *Service) startExports(ctx context.Context) {
	if err := s.recoverExports(ctx); err != nil {
		s.exports.off, s.exports.unrecovered = true, true
		slog.Error("backup downloads are not resumable until the next start: files in the exports directory may take space that no budget counts",
			"directory", path.Join(s.o.BackupsDir, exportsDir), "error", err.Error())
	} else {
		s.probeExportLinks()
	}
	s.sweepExports()
}

// recoverExports reads the journal and removes every file it does not list,
// so an interrupted build leaves nothing behind. What it cannot handle it
// reports, after everything else.
func (s *Service) recoverExports(ctx context.Context) error {
	a := &s.exports
	a.link = s.root.Link
	a.files, a.building, a.sizing, a.freed = map[string]*exportFile{}, map[string]bool{}, map[string]bool{}, make(chan struct{})
	if err := s.root.Mkdir(exportsDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := s.root.OpenRoot(exportsDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err = dir.Chmod(".", 0700); err != nil {
		return err
	}
	listed, err := s.o.Store.BackupExports(ctx)
	if err != nil {
		return err
	}
	var failed error
	for _, e := range listed {
		st, err := dir.Lstat(e.ID + ".tar.gz")
		if err == nil && st.Mode().IsRegular() && st.Size() == e.Size {
			a.files[e.ID] = &exportFile{BackupExport: e, stored: e.LastUsedAt}
			continue
		}
		if err == nil || errors.Is(err, os.ErrNotExist) {
			err = s.o.Store.RemoveBackupExport(ctx, e.ID)
		}
		failed = errors.Join(failed, err)
	}
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for id := range a.files {
		known[id+".tar.gz"] = true
	}
	for _, entry := range entries {
		if known[entry.Name()] {
			continue
		}
		failed = errors.Join(failed, dir.RemoveAll(entry.Name()))
	}
	return failed
}

// probeExportLinks finds out at start whether a finished build could get its
// name, so a filesystem without hard links costs no download a build.
func (s *Service) probeExportLinks() {
	const from, to = exportsDir + "/probe.partial", exportsDir + "/probe.linked"
	err := s.root.WriteFile(from, nil, 0600)
	if err == nil {
		err = s.exports.link(from, to)
	}
	s.exports.off = err != nil
	if err != nil {
		slog.Warn("backup downloads are not resumable: no hard links in the backups directory", "error", err.Error())
	}
	for _, name := range []string{from, to} {
		if err := s.root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("backup export probe not removed")
		}
	}
}

// closeExports ends the sweeps and joins the deletions that still run.
func (s *Service) closeExports() {
	a := &s.exports
	a.mu.Lock()
	a.closed = true
	if a.timer != nil {
		a.timer.Stop()
	}
	var running []chan struct{}
	for _, e := range a.files {
		if e.removing != nil {
			running = append(running, e.removing)
		}
	}
	a.mu.Unlock()
	for _, done := range running {
		<-done
	}
}

// sweepExports removes the expired exports and arms the timer for the next.
func (s *Service) sweepExports() {
	a := &s.exports
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	now := time.Now()
	var expired []*exportFile
	for _, e := range a.files {
		if e.uses == 0 && e.removing == nil && !now.Before(e.expires()) {
			e.markRemovingLocked()
			expired = append(expired, e)
		}
	}
	s.armExportsLocked()
	a.mu.Unlock()
	for _, e := range expired {
		_ = s.deleteMarkedExport(e)
	}
}

func (s *Service) armExportsLocked() {
	a := &s.exports
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	var next time.Time
	for _, e := range a.files {
		if at := e.expires(); e.uses == 0 && e.removing == nil && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	if a.closed || next.IsZero() {
		return
	}
	// An overdue file could not be removed: try again, but not at once.
	wait := time.Until(next)
	if wait <= 0 {
		wait = time.Minute
	}
	a.timer = time.AfterFunc(wait, s.sweepExports)
}

// markRemovingLocked takes the export for deletion. Whoever marked it calls
// deleteMarkedExport without the lock.
func (e *exportFile) markRemovingLocked() {
	e.removing = make(chan struct{})
	e.gone.Store(true)
}

// deleteMarkedExport deletes the file before the journal entry: an entry
// without a file is dropped at start, a file without an entry too. It holds no
// lock meanwhile: freeing a big file takes a while on some disks. An export
// whose file stays is an ordinary one again, for the next sweep.
func (s *Service) deleteMarkedExport(e *exportFile) error {
	err := s.hook("export:remove")
	if err == nil {
		err = s.root.Remove(e.path())
	}
	removed := err == nil || errors.Is(err, os.ErrNotExist)
	if removed {
		err = s.o.Store.RemoveBackupExport(context.WithoutCancel(s.ctx), e.ID)
	} else {
		slog.Error("backup export not removed", "export_id", e.ID, "error_code", "backup_failed")
	}
	a := &s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	if removed {
		delete(a.files, e.ID)
	} else {
		e.gone.Store(false)
		e.stuck = time.Now().Add(exportRetry)
	}
	close(e.removing)
	e.removing = nil
	s.armExportsLocked()
	return err
}

// removeExports deletes the matching exports, also those in use: whoever
// reads one gets an error at the next read. It waits for a deletion that runs
// already and repeats it when it failed.
func (s *Service) removeExports(match func(store.BackupExport) bool) error {
	a := &s.exports
	var failed error
	tried := map[string]bool{}
	for {
		var next *exportFile
		var running chan struct{}
		a.mu.Lock()
		for _, e := range a.files {
			if !tried[e.ID] && match(e.BackupExport) {
				next, running = e, e.removing
				break
			}
		}
		if next != nil && running == nil {
			next.markRemovingLocked()
		}
		a.mu.Unlock()
		switch {
		case next == nil:
			return failed
		case running != nil:
			<-running
		default:
			tried[next.ID] = true
			failed = errors.Join(failed, s.deleteMarkedExport(next))
		}
	}
}

// dropExport deletes the export of a deleted backup (DropBackupExport): a
// session that reads it ends at the next read, and downloads of the backup
// that are still prepared are canceled first, so none publishes a new export.
// It has no journal because it is idempotent, works in every lifecycle state
// of the server, and refuses a server that is not on this node (S-04). It may
// wait for a canceled build, so Submit calls it without workersMu.
func (s *Service) dropExport(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	d, now, deadline := c.GetDropBackupExport(), time.Now(), c.GetExpiresAt().AsTime()
	if !deadline.After(now) || deadline.After(now.Add(exportDropWindow)) {
		return nil, invalid()
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	server := d.GetServerId()
	record, err := s.o.Store.Server(ctx, server)
	if err != nil {
		return nil, err
	}
	if record == nil || !record.VolumeReady || !record.DataDir {
		return nil, runtime.Failure("backup_wrong_node")
	}
	if err := s.cancelGrants(ctx, func(g *downloadGrant) bool {
		return g.command.ServerID == server && g.prepare.GetBackupId() == d.GetBackupId()
	}); err != nil {
		return nil, runtime.Failure("operation_interrupted")
	}
	if err := s.removeExports(func(e store.BackupExport) bool { return e.ServerID == server && e.BackupID == d.GetBackupId() }); err != nil {
		return nil, runtime.Failure("backup_failed")
	}
	if s.exports.unrecovered {
		return nil, runtime.Failure("backup_failed") // the panel sends it again
	}
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: &daemonv1.CommandResult{
		CommandId: c.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, CompletedAt: timestamppb.Now()}}}, nil
}

// exportBudget is backup_export_max_bytes, or min(100 GiB, 20 % of the
// backups filesystem) while the panel sends none, and never more than that
// filesystem has. 0 turns exports off.
func (s *Service) exportBudget(ctx context.Context) (uint64, error) {
	settings, err := s.o.Store.NodeSettings(ctx)
	if err != nil {
		return 0, err
	}
	f, err := s.root.Open(".")
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	var st unix.Statfs_t
	if err = unix.Fstatfs(int(f.Fd()), &st); err != nil {
		return 0, err
	}
	if st.Bsize < 1 || st.Blocks > math.MaxUint64/uint64(st.Bsize) {
		return 0, invalid()
	}
	total := st.Blocks * uint64(st.Bsize)
	if settings != nil && settings.BackupExportMaxBytes != nil {
		return min(settings.GetBackupExportMaxBytes(), total), nil
	}
	return min(exportDefaultMax, total/5), nil
}

// exportRoom is the budget left when every export that may go is gone.
func (s *Service) exportRoom(ctx context.Context) (uint64, error) {
	budget, err := s.exportBudget(ctx)
	if err != nil {
		return 0, err
	}
	a := &s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	held := a.reserved
	for _, e := range a.files {
		if !e.evictable() && e.removing == nil {
			held += uint64(max(e.Size, 0))
		}
	}
	if held >= budget {
		return 0, nil
	}
	return budget - held, nil
}

func (e *exportFile) evictable() bool {
	now := time.Now()
	return e.uses == 0 && e.removing == nil && !now.Before(e.pinned) && !now.Before(e.stuck)
}

// evictExport removes the export that was unused for the longest time, or
// waits for one that is being removed. It reports whether trying again makes
// sense: also after an export that could not be removed, because the next call
// takes another one.
func (s *Service) evictExport() bool {
	var oldest *exportFile
	var running chan struct{}
	s.exports.mu.Lock()
	for _, e := range s.exports.files {
		switch {
		case e.removing != nil:
			running = e.removing
		case e.evictable() && (oldest == nil || lastUse(e).Before(lastUse(oldest))):
			oldest = e
		}
	}
	if oldest != nil && running == nil {
		oldest.markRemovingLocked()
	}
	s.exports.mu.Unlock()
	if running != nil {
		<-running
		return true
	}
	if oldest == nil {
		return false
	}
	_ = s.deleteMarkedExport(oldest) // logged there
	return true
}

func lastUse(e *exportFile) time.Time {
	if e.LastUsedAt.IsZero() {
		return e.CreatedAt
	}
	return e.LastUsedAt
}

// evictableExports is what evicting every unused export would free, with the
// ones that are being removed.
func (s *Service) evictableExports() uint64 {
	s.exports.mu.Lock()
	defer s.exports.mu.Unlock()
	return s.evictableLocked()
}

func (s *Service) evictableLocked() uint64 {
	var free uint64
	for _, e := range s.exports.files {
		if e.evictable() || e.removing != nil {
			free += uint64(max(e.Size, 0))
		}
	}
	return free
}

// takeBudget reserves n bytes of the export budget, evicting unused exports
// when that makes enough room.
func (s *Service) takeBudget(ctx context.Context, n uint64) error {
	budget, err := s.exportBudget(ctx)
	if err != nil {
		return err
	}
	for {
		taken, possible := s.tryBudget(budget, n)
		if taken {
			return nil
		}
		if !possible || !s.evictExport() {
			return runtime.Failure("backup_storage_limit")
		}
	}
}

// tryBudget reserves n bytes when they fit into budget now; possible reports
// whether they would without the unused exports.
func (s *Service) tryBudget(budget, n uint64) (taken, possible bool) {
	a := &s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	used := a.reserved
	for _, e := range a.files {
		used += uint64(max(e.Size, 0))
	}
	if used <= budget && n <= budget-used {
		a.reserved += n
		return true, true
	}
	kept := used - s.evictableLocked()
	return false, kept <= budget && n <= budget-kept
}

// findExport returns the complete export of exactly this backup and snapshot
// of this server and keeps it for the token that follows. One that would
// expire before the token arrives does not count.
func (s *Service) findExport(server, backup, snapshot string) *exportFile {
	a := &s.exports
	now := time.Now()
	a.mu.Lock()
	var found *exportFile
	for _, e := range a.files {
		if e.removing == nil && e.ServerID == server && e.BackupID == backup && e.SnapshotID == snapshot && now.Add(exportHandover).Before(e.CreatedAt.Add(exportMaxAge)) {
			found = e
			break
		}
	}
	journal := false
	if found != nil {
		found.pinned = now.Add(exportHandover)
		journal = s.touchExportLocked(found, now, false)
	}
	a.mu.Unlock()
	if journal {
		s.journalExportUse(found.ID, now)
	}
	return found
}

// touchExportLocked moves the retention of an export and reports whether the
// caller has to journal it after unlocking: at most once per exportUseEvery,
// and with record at the end of a session. Only the retention after a restart
// depends on it.
func (s *Service) touchExportLocked(e *exportFile, now time.Time, record bool) (journal bool) {
	e.LastUsedAt = now
	if journal = record || now.Sub(e.stored) >= exportUseEvery; journal {
		e.stored = now
	}
	if e.uses == 0 {
		s.armExportsLocked() // an export in use has no end to wait for
	}
	return journal
}

func (s *Service) journalExportUse(id string, at time.Time) {
	if err := s.o.Store.UseBackupExport(context.WithoutCancel(s.ctx), id, at); err != nil {
		slog.Warn("backup export use not recorded", "export_id", id)
	}
}

// useExport takes one use of an export; the returned function ends it. record
// journals that end: it is the one of a download session, not of a response.
func (s *Service) useExport(id string, record bool) (*exportFile, func()) {
	a := &s.exports
	now := time.Now()
	a.mu.Lock()
	e := a.files[id]
	if e == nil || e.removing != nil || a.closed {
		a.mu.Unlock()
		return nil, nil
	}
	e.uses++
	journal := s.touchExportLocked(e, now, false)
	a.mu.Unlock()
	if journal {
		s.journalExportUse(id, now)
	}
	return e, sync.OnceFunc(func() {
		now, journal := time.Now(), false
		a.mu.Lock()
		e.uses--
		if !e.gone.Load() && !a.closed {
			journal = s.touchExportLocked(e, now, record)
		}
		a.mu.Unlock()
		if journal {
			s.journalExportUse(id, now)
		}
	})
}

type exportReader struct {
	file    *os.File
	export  *exportFile
	pace    *Pace
	release func()
}

func (r *exportReader) Pace() *Pace { return r.pace }

func (r *exportReader) ReadAt(p []byte, off int64) (int, error) {
	if r.export.gone.Load() {
		return 0, os.ErrNotExist
	}
	return r.file.ReadAt(p, off)
}

func (r *exportReader) Close() error {
	defer r.release()
	return r.file.Close()
}

// OpenExport opens an export for one response of a download session.
func (s *Service) OpenExport(id string) (ExportReader, error) {
	e, release := s.useExport(id, false)
	if e == nil {
		return nil, runtime.Failure("not_found")
	}
	f, err := s.root.Open(exportPath(id))
	if err != nil {
		release()
		return nil, runtime.Failure("storage_failed")
	}
	pace, donePace := s.usePace(e.ServerID)
	return &exportReader{file: f, export: e, pace: pace, release: func() { donePace(); release() }}, nil
}

// ExchangeExport consumes the download token jti: it returns the export the
// token was prepared for and a function that ends its use. A nil export
// without an error is a token of a streamed download. A second exchange of
// the same token is token_invalid.
func (s *Service) ExchangeExport(server, backup, jti string) (*Export, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.downloads[jti]
	if g == nil || g.ending || g.prepare.GetServerId() != server || g.prepare.GetBackupId() != backup || s.downloadFenced[server] || !time.Now().Before(g.expires) {
		return nil, nil, runtime.Failure("not_found")
	}
	if g.export == nil {
		return nil, nil, nil
	}
	if g.release == nil {
		return nil, nil, runtime.Failure("token_invalid")
	}
	release := g.release
	g.release = nil
	return g.export, release, nil
}

// prepareExportToken registers the token of a finished export. It touches
// neither the repository nor its lease, which ended with the build.
func (s *Service) prepareExportToken(ctx context.Context, command *daemonv1.Command, id string) (*daemonv1.ConnectRequest, error) {
	b := command.GetPrepareBackupDownload()
	e, release := s.useExport(id, true)
	if e == nil || e.ServerID != b.GetServerId() || e.BackupID != b.GetBackupId() || e.SnapshotID != b.GetSnapshotId() {
		if release != nil {
			release()
		}
		return nil, runtime.Failure("operation_interrupted")
	}
	now := time.Now()
	c := &store.Command{ID: command.GetCommandId(), ServerID: b.GetServerId(), Action: "download", ReceivedAt: now, ExecutionDeadline: b.GetExpiresAt().AsTime(), Backup: &store.BackupAttempt{ID: b.GetDownloadId(), RepositoryID: b.GetRepository().GetRepositoryId(), LeaseID: b.GetLease().GetLeaseId(), Epoch: s.o.Store.Epoch(), Deadline: b.GetExpiresAt().AsTime(), Fenced: true, Export: true}}
	c, _, err := s.o.Store.Accept(ctx, c, command.GetExpiresAt().AsTime())
	if err == nil {
		err = s.completePrepare(ctx, c)
	}
	if err != nil {
		release()
		return nil, err
	}
	g := s.newGrant(c, b)
	// The session keeps the pace too: without it every small response would
	// start a new one, and its first bytes are free.
	_, donePace := s.usePace(e.ServerID)
	g.export = &Export{ID: e.ID, Name: downloadName(e.ServerID, e.BackupID), SHA256: e.SHA256, Size: e.Size, LimitKiB: s.downloadLimit(ctx, b.GetDownloadLimitKib())}
	g.release = func() { donePace(); release() }
	s.addGrant(g)
	s.wg.Go(func() { s.waitExportToken(g) })
	return commandReport(c), nil
}

// waitExportToken holds a token until it expires, also after its exchange, so
// a second exchange is told apart from an unknown token.
func (s *Service) waitExportToken(g *downloadGrant) {
	timer := time.NewTimer(time.Until(g.expires))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-g.ctx.Done():
	}
	s.mu.Lock()
	release := g.release
	g.release, g.ending = nil, true
	s.mu.Unlock()
	if release != nil {
		release()
	}
	s.dropDownload(g)
}

// exportsPossible decides at Prepare whether a download gets an export or
// streams as before.
func (s *Service) exportsPossible(ctx context.Context, b *daemonv1.PrepareBackupDownload) bool {
	if s.exports.off {
		return false
	}
	budget, err := s.exportBudget(ctx)
	if err != nil || budget == 0 {
		return false
	}
	if s.findExport(b.GetServerId(), b.GetBackupId(), b.GetSnapshotId()) != nil {
		return true
	}
	room, err := s.exportRoom(ctx)
	return err == nil && room > 0
}

func exportProgress(download string, bytes int64) *daemonv1.OperationEvent {
	return &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportProgress{ExportProgress: &daemonv1.BackupExportProgress{DownloadId: download, Bytes: uint64(max(bytes, 0))}}}
}

// runExport gives a prepared download its export and ends its lease. With
// backup_storage_limit or disk_reserve_exceeded the panel prepares the same
// download again as a stream.
func (s *Service) runExport(g *downloadGrant) {
	c := g.command
	ctx, cancel := context.WithDeadline(g.ctx, c.Backup.Deadline)
	defer cancel()
	e, err := s.exportFor(ctx, g)
	if err == nil {
		err = s.o.Store.LinkBackupExport(context.WithoutCancel(ctx), c.Backup.ID, e.ID, time.Now())
	}
	if err != nil {
		if fenceErr := s.fence(c.Backup.ID); fenceErr != nil || errors.Is(err, ErrCrash) {
			s.dropDownload(g) // no terminal claim without a durable fence
			return
		}
		kind := c.Backup.LeaseEndKind
		if kind == daemonv1.LeaseEventKind_LEASE_EVENT_KIND_UNSPECIFIED {
			kind, err = idleDownloadOutcome(c, err)
		}
		if s.ctx.Err() != nil {
			err = runtime.Failure("operation_interrupted")
		}
		s.finishGrant(g)
		s.endDownload(g, 0, err, kind)
		return
	}
	c.Backup.Fenced = true
	c.Backup.LeaseEndKind = daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED
	s.finishGrant(g)
	s.settleDownload(g, []*daemonv1.OperationEvent{
		{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: c.Backup.ID, ExportId: e.ID, SizeBytes: uint64(max(e.Size, 0)), Sha256: e.SHA256}}},
		s.leaseEvent(c, c.Backup.LeaseEndKind, true),
	})
}

// finishGrant lets the panel's next Prepare of the same download in before
// the events that cause it are sent.
func (s *Service) finishGrant(g *downloadGrant) {
	s.mu.Lock()
	g.ending = true
	s.mu.Unlock()
}

// exportFor reuses the export of the backup or builds it. A download that
// waits for the build of another finds that export afterwards.
func (s *Service) exportFor(ctx context.Context, g *downloadGrant) (*exportFile, error) {
	b := g.prepare
	if e := s.findExport(b.GetServerId(), b.GetBackupId(), b.GetSnapshotId()); e != nil {
		return e, nil
	}
	wait := time.NewTimer(exportSlotWait)
	defer wait.Stop()
	// A backup that never fits streams at once instead of waiting for a build.
	measured, err := s.exportSlot(ctx, s.exports.sizing, b.GetServerId(), wait.C)
	if err != nil {
		return nil, err
	}
	size, err := s.exportSize(ctx, g)
	measured()
	if err != nil {
		return nil, err
	}
	done, err := s.exportSlot(ctx, s.exports.building, b.GetServerId(), wait.C)
	if err != nil {
		return nil, err
	}
	defer done()
	if e := s.findExport(b.GetServerId(), b.GetBackupId(), b.GetSnapshotId()); e != nil {
		return e, nil
	}
	return s.buildExport(ctx, g, size)
}

// exportSize is the restore size of the snapshot, the measure of an export
// before it is compressed, or a failure when it is over the whole budget.
func (s *Service) exportSize(ctx context.Context, g *downloadGrant) (uint64, error) {
	var size uint64
	if err := s.readForExport(ctx, g, func(work context.Context, r Runner, repo restic.Repo) error {
		stats, e := r.Stats(work, repo, g.prepare.GetSnapshotId(), restic.StatsRestoreSize)
		size = stats.TotalBytes
		return e
	}); err != nil {
		return 0, err
	}
	// The journal keeps the exit of the build, not of this step.
	g.command.Backup.ExitCode, g.command.Backup.ExitStatus = nil, nil
	budget, err := s.exportBudget(ctx)
	if err != nil {
		return 0, err
	}
	if size > budget {
		return 0, runtime.Failure("backup_storage_limit")
	}
	return size, nil
}

// readForExport runs one step of a build in the sandbox of its repository.
func (s *Service) readForExport(ctx context.Context, g *downloadGrant, step func(context.Context, Runner, restic.Repo) error) error {
	b := g.prepare
	result, err := s.execute(ctx, g.command, b.GetRepository(), Mounts{DownloadLimitKiB: s.downloadLimit(ctx, b.GetDownloadLimitKib())}, func(work context.Context, r Runner, repo restic.Repo) (*daemonv1.CommandResult, error) {
		return nil, step(work, r, repo)
	})
	if err != nil {
		return err
	}
	if result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		return runtime.Failure(result.GetErrorCode())
	}
	return nil
}

// exportSlot takes a slot in held, the servers that measure or build. Without a
// free one before late the download streams, by the same code as without room
// for its export. That also holds when the slot is taken by a build nobody waits
// for: the panel asks for one after a backup (backup_archive_digest), and a
// download of the same server meanwhile is a stream that cannot be resumed.
func (s *Service) exportSlot(ctx context.Context, held map[string]bool, server string, late <-chan time.Time) (func(), error) {
	a := &s.exports
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a.mu.Lock()
		if !held[server] && len(held) < exportBuildsPerNode {
			held[server] = true
			a.mu.Unlock()
			return func() {
				a.mu.Lock()
				defer a.mu.Unlock()
				delete(held, server)
				close(a.freed)
				a.freed = make(chan struct{})
			}, nil
		}
		freed := a.freed
		a.mu.Unlock()
		select {
		case <-freed:
		case <-late:
			return nil, runtime.Failure("backup_storage_limit")
		case <-ctx.Done():
		}
	}
}

func (s *Service) buildExport(ctx context.Context, g *downloadGrant, size uint64) (*exportFile, error) {
	b := g.prepare
	w, err := s.newExportWriter(ctx, b.GetDownloadId())
	if err != nil {
		return nil, err
	}
	defer w.discard()
	if err = w.admit(ctx, size); err != nil {
		return nil, err
	}
	if err = s.readForExport(ctx, g, func(work context.Context, r Runner, repo restic.Repo) error {
		dump, ok := r.(interface {
			Dump(context.Context, restic.Repo, string, string, io.Writer) error
		})
		if !ok {
			return runtime.Failure("host_requirement_failed")
		}
		gz := gzip.NewWriter(w)
		if e := dump.Dump(work, repo, b.GetSnapshotId(), "/data", gz); e != nil {
			return e
		}
		if e := work.Err(); e != nil {
			return e
		}
		return gz.Close()
	}); err != nil {
		if w.failed != nil && ctx.Err() == nil && !errors.Is(err, ErrCrash) {
			return nil, w.failed // the runner reports only that its output broke
		}
		return nil, err
	}
	return s.publishExport(ctx, w, b)
}

// publishExport makes a finished file an export: durable bytes first, then
// its name, then the journal entry.
func (s *Service) publishExport(ctx context.Context, w *exportWriter, b *daemonv1.PrepareBackupDownload) (*exportFile, error) {
	if err := errors.Join(w.file.Sync(), w.file.Close()); err != nil {
		return nil, err
	}
	// A link never replaces another file; the partial name goes with discard.
	if err := s.exports.link(w.name, exportPath(w.id)); err != nil {
		slog.Error("backup export not published, the download streams", "export_id", w.id, "error", err.Error())
		return nil, runtime.Failure("backup_storage_limit")
	}
	published := false
	defer func() {
		if !published {
			s.unpublishExport(w)
		}
	}()
	if err := s.root.Remove(w.name); err != nil {
		return nil, err
	}
	dir, err := s.root.Open(exportsDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	if err = dir.Sync(); err != nil {
		return nil, err
	}
	if err = s.hook("export:published"); err != nil {
		return nil, err
	}
	now := time.Now()
	e := &exportFile{pinned: now.Add(exportHandover), BackupExport: store.BackupExport{ID: w.id, ServerID: b.GetServerId(), BackupID: b.GetBackupId(), RepositoryID: b.GetRepository().GetRepositoryId(), SnapshotID: b.GetSnapshotId(), Size: w.written, SHA256: hex.EncodeToString(w.sum.Sum(nil)), CreatedAt: now}}
	if err = s.o.Store.AddBackupExport(ctx, e.BackupExport); err != nil {
		return nil, err
	}
	published = true
	a := &s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files[e.ID] = e
	a.reserved -= w.budget
	w.budget = 0
	s.armExportsLocked()
	return e, nil
}

// unpublishExport takes back the name of an export that got no journal entry.
// A file that cannot be removed stays in the budget, and the sweeps try again.
func (s *Service) unpublishExport(w *exportWriter) {
	// The entry may exist although adding it reported an error.
	if err := s.o.Store.RemoveBackupExport(context.WithoutCancel(s.ctx), w.id); err != nil {
		slog.Warn("backup export not forgotten", "export_id", w.id)
	}
	err := s.root.Remove(exportPath(w.id))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return
	}
	slog.Error("backup export not removed", "export_id", w.id, "error_code", "backup_failed")
	a := &s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files[w.id] = &exportFile{BackupExport: store.BackupExport{ID: w.id, Size: w.written}} // of no server: nothing finds it
	s.armExportsLocked()
}

// exportWriter writes a partial export and reserves every byte before it is
// written (S-06): its budget and, through the shared ledger, the disk space
// above the daemon's minimum reserve.
type exportWriter struct {
	s        *Service
	ctx      context.Context
	download string
	id, name string
	file     *os.File
	sum      hash.Hash
	space    *fs.Reservation
	budget   uint64 // budget held
	ahead    int64  // reserved bytes not written yet
	written  int64
	limit    int64 // the most bytes this snapshot may take
	reported time.Time
	failed   error
}

func (s *Service) newExportWriter(ctx context.Context, download string) (*exportWriter, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw[:])
	w := &exportWriter{s: s, ctx: ctx, download: download, id: id, name: path.Join(exportsDir, id+".partial"), sum: sha256.New(), reported: time.Now()}
	var err error
	if w.file, err = s.root.OpenFile(w.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600); err != nil {
		return nil, err
	}
	return w, nil
}

// discard removes what a build left and returns its reservations. A file that
// cannot be removed stays in the budget, and the sweeps try again.
func (w *exportWriter) discard() {
	_ = w.file.Close()
	err := w.s.hook("export:discard")
	if err == nil {
		err = w.s.root.Remove(w.name)
	}
	left := err != nil && !errors.Is(err, os.ErrNotExist)
	if left {
		slog.Error("partial backup export not removed", "export_id", w.id, "error_code", "backup_failed")
	}
	if w.space != nil {
		w.space.Release()
	}
	a := &w.s.exports
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reserved -= w.budget
	w.budget = 0
	if left {
		id := path.Base(w.name)
		a.files[id] = &exportFile{BackupExport: store.BackupExport{ID: id, Size: w.written}, partial: w.name, stuck: time.Now().Add(exportRetry)}
		w.s.armExportsLocked()
	}
}

// admit refuses a snapshot whose size does not fit now, instead of filling
// the disk first. The compressed size is unknown, so the restore size counts.
func (w *exportWriter) admit(ctx context.Context, size uint64) error {
	room, err := w.s.exportRoom(ctx)
	if err != nil {
		return err
	}
	if size > room || size > 1<<50 {
		return runtime.Failure("backup_storage_limit")
	}
	w.limit = int64(size + size/100 + 16<<20)
	if w.space, err = w.s.o.Ledger.Reserve(ctx, w.s.o.BackupsDir, w.s.o.Reserve, 0); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return runtime.Failure("disk_reserve_exceeded")
	}
	if err = w.reserve(ctx, int64(size)); err != nil {
		return err
	}
	return w.space.Resize(ctx, 0)
}

// reserve grows the disk reservation to bytes, evicting unused exports. It
// evicts nothing for a build that the disk could not hold without them either.
func (w *exportWriter) reserve(ctx context.Context, bytes int64) error {
	for {
		err := w.space.Resize(ctx, bytes)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, fs.ErrNoSpace) || !w.fitsAfterEviction(ctx, bytes-w.space.Bytes()) || !w.s.evictExport() {
			return runtime.Failure("disk_reserve_exceeded")
		}
	}
}

// fitsAfterEviction asks the ledger whether grow more bytes would fit once
// every unused export is gone: what they free lowers first the reserve that
// must stay free and then the bytes to admit.
func (w *exportWriter) fitsAfterEviction(ctx context.Context, grow int64) bool {
	free := int64(min(w.s.evictableExports(), math.MaxInt64))
	reserve := max(w.s.o.Reserve-free, 0)
	probe, err := w.s.o.Ledger.Reserve(ctx, w.s.o.BackupsDir, reserve, max(grow-(free-(w.s.o.Reserve-reserve)), 1))
	if err != nil {
		return false
	}
	probe.Release()
	return true
}

func (w *exportWriter) Write(p []byte) (int, error) {
	if err := w.write(p); err != nil {
		w.failed = err
		return 0, err
	}
	return len(p), nil
}

func (w *exportWriter) write(p []byte) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	n := int64(len(p))
	if n > w.limit-w.written {
		return runtime.Failure("backup_storage_limit")
	}
	if n > w.ahead {
		if err := w.s.hook("export:reserve"); err != nil {
			return err
		}
		grow := max(exportWindow, n)
		if err := w.s.takeBudget(w.ctx, uint64(grow)); err != nil {
			return err
		}
		w.budget += uint64(grow)
		// The bytes already written are part of the used space the ledger
		// reads, so only those still to come stay reserved.
		if err := w.space.Resize(w.ctx, w.ahead); err != nil {
			return err
		}
		if err := w.reserve(w.ctx, w.ahead+grow); err != nil {
			return err
		}
		w.ahead += grow
	}
	if _, err := w.file.Write(p); err != nil {
		if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
			return runtime.Failure("disk_reserve_exceeded")
		}
		return err
	}
	_, _ = w.sum.Write(p)
	w.written += n
	w.ahead -= n
	if now := time.Now(); now.Sub(w.reported) >= exportProgressEvery {
		w.reported = now
		if err := w.s.o.Store.CommitOperation(w.ctx, nil, exportProgress(w.download, w.written)); err != nil {
			slog.Warn("backup export progress not recorded", "export_id", w.id)
		}
	}
	return nil
}

package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"mime"
	"net/http"
	"sync"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

const (
	// BackupSessionDownloads bounds the running GETs of one backup download
	// session, which one token opened (S-08); a download manager may use
	// several ranges at once. DownloadsPerServer and DownloadsPerNode apply
	// to them as well.
	BackupSessionDownloads = 4
	// BackupSessionBurst and BackupSessionRate bound the requests of one
	// session, HEAD included: a burst, and then this many per second (S-08).
	BackupSessionBurst = 64
	BackupSessionRate  = 16
	// maxRangeHeader is the contract's bound of the Range header.
	maxRangeHeader = 256
	// backupResponseLimit ends a response that outlives the tail of a
	// download lease (SPEC-0006 D65), however slowly its client reads.
	backupResponseLimit = 6 * time.Hour
)

// downloadBackup is reached only after the common form-token, exact-scope,
// freshness and revocation checks, including the authorization lease. The
// token of a resumable download opens a session, any other one streams.
func (f *Files) downloadBackup(req *request) {
	if f.Backups == nil {
		f.problem(req.w, req.r, apierrors.NotFound, nil, false)
		return
	}
	backupID := req.r.PathValue("backup_id")
	if f.Exports != nil {
		export, release, err := f.Exports.ExchangeExport(req.ctx, req.serverID, backupID, req.claims.ID)
		if err != nil {
			f.backupProblem(req, err)
			return
		}
		if export != nil {
			f.startBackupSession(req, backupID, export, release)
			return
		}
	}
	started := false
	rc := http.NewResponseController(req.w)
	err := f.Backups.Download(req.ctx, req.serverID, backupID, req.claims.ID, req.w, func(filename string) {
		started = true
		backupHeaders(req.w.Header(), filename)
		req.w.WriteHeader(http.StatusOK)
	}, func() { _ = rc.SetWriteDeadline(time.Now()) })
	if err == nil {
		return
	}
	if started {
		// Suppress the normal HTTP chunk terminator after a failed dump or
		// write, so even clients ignoring gzip CRC observe a broken response.
		panic(http.ErrAbortHandler)
	}
	f.backupProblem(req, err)
}

// startBackupSession turns an exchanged token into the session that serves
// its export; every end of the session ends its use of the export.
func (f *Files) startBackupSession(req *request, backupID string, export *backup.Export, release func()) {
	s := &backupSession{id: backupID, export: *export, release: sync.OnceFunc(release)}
	f.startSession(req, &downloadSession{backup: s}, func(id string) string {
		return "/api/servers/" + req.serverID + "/backups/" + backupID + "/download-sessions/" + id
	})
}

func backupHeaders(h http.Header, filename string) {
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
}

func (f *Files) backupProblem(req *request, err error) {
	code := apierrors.NotFound
	switch runtime.Code(err) {
	case "rate_limited":
		code = apierrors.RateLimited
		req.w.Header().Set("Retry-After", "1")
	case "backup_repository_busy":
		code = apierrors.ServerNotReady
	case "host_requirement_failed", "backup_failed":
		code = apierrors.Internal
	case "token_invalid":
		code = apierrors.TokenInvalid
	}
	f.problem(req.w, req.r, code, nil, false)
}

// backupSession is the part of a download session that serves one export of
// one backup (SPEC-0006 D124).
type backupSession struct {
	id      string // the backup
	export  backup.Export
	release func() // ends the session's use of the export
	rate    requestRate
}

// requestRate is a token bucket of BackupSessionBurst requests that refills
// with BackupSessionRate per second.
type requestRate struct {
	mu   sync.Mutex
	free time.Time // the time at which the whole burst is free again
}

func (r *requestRate) allow(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	const each = time.Second / BackupSessionRate
	free := r.free
	if free.Before(now) {
		free = now
	}
	free = free.Add(each)
	if free.Sub(now) > BackupSessionBurst*each {
		return false
	}
	r.free = free
	return true
}

// serveBackupSession answers getBackupDownloadSession and
// headBackupDownloadSession: the export in full or one bytes= range, with its
// SHA-256 as strong ETag. Every refusal of the session, also of an export
// that is gone, is the same 404 download_session_invalid (SPEC-0014 D61).
func (f *Files) serveBackupSession(w http.ResponseWriter, r *http.Request) {
	ctx, s, done := f.openSession(w, r)
	if s == nil {
		return
	}
	defer done()
	limited := func() {
		w.Header().Set("Retry-After", "1")
		f.problem(w, r, apierrors.RateLimited, nil, true)
	}
	if !s.backup.rate.allow(f.now()) {
		limited()
		return
	}
	if len(r.Header.Get("Range")) > maxRangeHeader || len(r.Header.Get("If-Range")) > maxRangeHeader {
		f.problem(w, r, apierrors.BadRequest, nil, true)
		return
	}
	release, ok := f.ipSlot(r)
	if !ok {
		limited()
		return
	}
	defer release()
	if r.Method != http.MethodHead {
		if !s.start(BackupSessionDownloads) {
			limited()
			return
		}
		defer s.stop()
		release, ok := f.slot(f.downs, &f.downsAll, s.serverID, DownloadsPerServer, DownloadsPerNode)
		if !ok {
			limited()
			return
		}
		defer release()
	}
	invalid := func() { f.problem(w, r, apierrors.DownloadSessionInvalid, nil, true) }
	e := &s.backup.export
	file, err := f.Exports.OpenExport(e.ID)
	if err != nil {
		if runtime.Code(err) == "storage_failed" {
			f.problem(w, r, apierrors.StorageFailed, nil, true)
			return
		}
		f.sessions.remove(s.id)
		invalid()
		return
	}
	defer func() { _ = file.Close() }()
	sum, err := hex.DecodeString(e.SHA256)
	if err != nil {
		f.problem(w, r, apierrors.Internal, nil, true)
		return
	}
	h := w.Header()
	backupHeaders(h, e.Name)
	h.Set("Accept-Ranges", "bytes")
	tag := `"sha256-` + e.SHA256 + `"`
	h.Set("ETag", tag)
	h.Set("Repr-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(sum)+":")
	ctx, cancel := context.WithTimeout(ctx, backupResponseLimit)
	defer cancel()
	admit, refuse := f.readBudget(s, e.Size, func() {
		for _, name := range []string{"Accept-Ranges", "ETag", "Repr-Digest", "Content-Disposition"} {
			h.Del(name)
		}
		invalid()
	})
	// The panel recorded the download when it issued the grant.
	writeRanged(ctx, w, r, pacedReader{ctx: ctx, src: file, limitKiB: e.LimitKiB}, e.Size, tag, admit, refuse, func() {})
}

// start takes one of the limit running GETs of the session.
func (s *downloadSession) start(limit int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running >= limit {
		return false
	}
	s.running++
	return true
}

func (s *downloadSession) stop() {
	s.mu.Lock()
	s.running--
	s.mu.Unlock()
}

// ipSlot takes one of the address's concurrent requests (RequestsPerIP).
func (f *Files) ipSlot(r *http.Request) (func(), bool) {
	ip, err := limitKey(requestOrigin(r).Client)
	if err != nil {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ipActive[ip] >= RequestsPerIP {
		return nil, false
	}
	f.ipActive[ip]++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		decrement(f.ipActive, ip)
	}, true
}

// pacedReader reads an export at the pace of its server, which all backup
// downloads of the server share.
type pacedReader struct {
	ctx      context.Context
	src      backup.ExportReader
	limitKiB uint64
}

func (r pacedReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.src.Pace().Wait(r.ctx, len(p), r.limitKiB); err != nil {
		return 0, err
	}
	return r.src.ReadAt(p, off)
}

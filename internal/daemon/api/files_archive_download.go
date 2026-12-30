package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	gen "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/archive"
	"github.com/halvo/halvo/internal/shared/connlimit"
)

// Archive download bounds (SPEC-0014 D47).
const (
	ArchiveDownloadsPerServer = 1
	ArchiveDownloadsPerNode   = 2
	// archiveWriteTimeout bounds one blocked response write: the client must
	// keep reading (StreamEntries cannot interrupt a blocked Write).
	archiveWriteTimeout = 60 * time.Second
)

// downloadArchive streams a tar.gz of the selected entries through
// archive.StreamEntries (D14, D47, D62): no temporary file, links not
// followed, special and denied entries left out and listed in
// HALVO-SKIPPED.txt, a bound ends the stream with HALVO-TRUNCATED.txt. The
// form token's jti was consumed by Files.serve. Records server:file.download
// with file_count and paths at the first byte (D64).
func (f *Files) downloadArchive(req *request) {
	dir := req.form.Get("root")
	if !validPath(dir, true) {
		f.validation(req.w, req.r, "/root")
		return
	}
	selected := req.form["paths"]
	full := make([]string, 0, len(selected))
	names := map[string]bool{}
	for i, p := range selected {
		if !validPath(p, false) {
			f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
			return
		}
		joined := p
		if dir != "." {
			joined = dir + "/" + p
		}
		if !validPath(joined, false) || names[path.Base(joined)] {
			f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
			return
		}
		names[path.Base(joined)] = true
		for _, q := range full {
			if q == joined || strings.HasPrefix(q, joined+"/") || strings.HasPrefix(joined, q+"/") {
				f.validation(req.w, req.r, fmt.Sprintf("/paths/%d", i))
				return
			}
		}
		full = append(full, joined)
	}
	release, ok := f.slot(&f.archives, req.serverID, req.claims.UserID)
	if !ok {
		req.w.Header().Set("Retry-After", "1")
		f.problem(req.w, req.r, apierrors.RateLimited, nil, true)
		return
	}
	defer release()
	root, releaseRoot, ok := f.acquire(req)
	if !ok {
		return
	}
	defer releaseRoot()
	for _, p := range full {
		if _, err := lstat(req.ctx, root, p); err != nil {
			f.fsError(req, err)
			return
		}
	}
	name := "files.tar.gz"
	if dir != "." {
		name = path.Base(dir) + ".tar.gz"
	}
	out := &lazyArchive{w: req.w, rc: http.NewResponseController(req.w), start: func() {
		h := req.w.Header()
		h.Set("Content-Type", "application/gzip")
		h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
		req.w.WriteHeader(http.StatusOK)
	}, sent: func() { f.record(req, gen.ServerFileDownload, full...) }}
	_, err := archive.StreamEntries(req.ctx, root, out, full, f.archiveLimits())
	if err == nil {
		connlimit.Answered(req.ctx, req.w)
		return
	}
	if !out.started {
		switch {
		case f.ended(req):
		case errors.Is(err, archive.ErrInvalid), errors.Is(err, archive.ErrLimit):
			f.validation(req.w, req.r, "/paths")
		default:
			f.fsError(req, err)
		}
		return
	}
	if cause := req.ctx.Err(); cause != nil {
		f.requestLogger(req.r).Info("archive download stopped", "server_id", req.serverID, "reason", cause.Error())
	} else {
		f.requestLogger(req.r).Warn("archive download failed", "server_id", req.serverID, "error", err.Error())
	}
	panic(http.ErrAbortHandler) // reset: never a short "complete" archive
}

func (f *Files) archiveLimits() archive.Limits {
	if f.ArchiveLimits != (archive.Limits{}) {
		return f.ArchiveLimits
	}
	return archive.DefaultLimits()
}

// lazyArchive writes the response headers at the first byte, so a refusal
// before any byte is still a problem answer, and bounds every write.
type lazyArchive struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	start   func()
	sent    func()
	started bool
	fired   bool
}

func (l *lazyArchive) Write(p []byte) (int, error) {
	if !l.started {
		l.started = true
		l.start()
	}
	_ = l.rc.SetWriteDeadline(time.Now().Add(archiveWriteTimeout))
	n, err := l.w.Write(p)
	if n > 0 && !l.fired {
		l.fired = true
		l.sent()
	}
	return n, err
}

package api

import (
	"mime"
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// downloadBackup is reached only after the common form-token, exact-scope,
// freshness and revocation checks, including the authorization lease.
func (f *Files) downloadBackup(req *request) {
	if f.Backups == nil {
		f.problem(req.w, req.r, apierrors.NotFound, nil, false)
		return
	}
	started := false
	rc := http.NewResponseController(req.w)
	err := f.Backups.Download(req.ctx, req.serverID, req.r.PathValue("backup_id"), req.claims.ID, req.w, func(filename string) {
		started = true
		req.w.Header().Set("Content-Type", "application/gzip")
		req.w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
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
	code := apierrors.NotFound
	switch runtime.Code(err) {
	case "rate_limited":
		code = apierrors.RateLimited
		req.w.Header().Set("Retry-After", "1")
	case "backup_repository_busy":
		code = apierrors.ServerNotReady
	case "host_requirement_failed", "backup_failed":
		code = apierrors.Internal
	}
	f.problem(req.w, req.r, code, nil, false)
}

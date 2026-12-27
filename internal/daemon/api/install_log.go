package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/install"
)

// installLogTag is the install log's ETag (SPEC-0014 D60): it identifies
// the install attempt, so a new install or reinstall changes it and a
// resumed Range read never splices two logs.
func installLogTag(serverID, commandID string) string {
	sum := sha256.Sum256([]byte("install-log|" + serverID + "|" + commandID))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// getInstallLog answers the full log of the server's last install with
// hidden variable values redacted (SPEC-0014 D19, D48, D60; the token is
// exactly install.read without perms), at most 16 MiB, Range-capable. No
// log is 404 install_log_missing. Not recorded.
func (f *Files) getInstallLog(req *request) {
	path, commandID, err := install.Latest(f.InstallLogDir, req.serverID)
	if errors.Is(err, install.ErrNoLog) {
		f.problem(req.w, req.r, apierrors.InstallLogMissing, nil, false)
		return
	}
	if err != nil {
		f.requestLogger(req.r).Error("install log not listed", "server_id", req.serverID, "error", err.Error())
		f.problem(req.w, req.r, apierrors.StorageFailed, nil, false)
		return
	}
	file, err := os.Open(path) //nolint:gosec // --install-log-dir and validated IDs (install.Latest)
	if errors.Is(err, os.ErrNotExist) {
		f.problem(req.w, req.r, apierrors.InstallLogMissing, nil, false)
		return
	}
	if err != nil {
		f.problem(req.w, req.r, apierrors.StorageFailed, nil, false)
		return
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.problem(req.w, req.r, apierrors.StorageFailed, nil, false)
		return
	}
	// A running install keeps appending: the answer is the log up to its
	// size now, bounded by D19's 16 MiB.
	size := min(info.Size(), install.MaxFullLogBytes)
	tag := installLogTag(req.serverID, commandID)
	h := req.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", tag)
	writeRanged(req.ctx, req.w, req.r, file, size, tag, nil, nil, func() {})
}

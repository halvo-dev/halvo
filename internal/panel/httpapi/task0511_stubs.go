package httpapi

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// TASK-0511 contract stub: canceling a preparing backup download answers 501
// not_implemented until TASK-0551 implements it (SPEC-0015 D40 precedent).
// Only the router's session and account checks run before this handler; the
// handler TASK-0551 adds checks server.backups.download for the server.

func (s *wowStubs) CancelBackupDownload(w http.ResponseWriter, r *http.Request, _ openapi.ServerID, _ openapi.BackupID, _ openapi.DownloadID) {
	s.notImplemented(w, r)
}

package httpapi

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

type adminExportStub struct {
	logger *slog.Logger
}

// ExportAdminUser fails closed until TASK-0490 implements the export.
func (s *adminExportStub) ExportAdminUser(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	problem.Write(w, r, s.logger, problem.New(apierrors.NotImplemented, "Admin account export is not implemented."))
}

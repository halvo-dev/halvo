package httpapi

import (
	"log/slog"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// wowStubs hosts fail-closed contract routes until their owner tasks implement them.
type wowStubs struct {
	logger *slog.Logger
}

func (s *wowStubs) notImplemented(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, s.logger, problem.New(apierrors.NotImplemented, "This operation is not implemented."))
}

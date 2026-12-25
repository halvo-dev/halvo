package servers

import (
	"context"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// AdminServerByExternalID resolves an exact external ID under the same node
// scope and with the same projection as AdminServer.
func (s *Service) AdminServerByExternalID(ctx context.Context, subj authz.Subject, externalID string) (AdminView, error) {
	if err := nodescope.Held(ctx, s.Authz, subj, permissions.AdminServersRead); err != nil {
		return AdminView{}, adminDecision(err)
	}
	if !ValidExternalID(externalID) || strings.Trim(externalID, ".") == "" {
		return AdminView{}, problem.Validation(problem.Field("/external_id", apierrors.ValidationFailed))
	}
	id, err := store.New(s.Pool).ExternalIDHolder(ctx, &externalID)
	if db.IsNoRows(err) {
		return AdminView{}, errNotFound
	}
	if err != nil {
		return AdminView{}, dbErr("resolve external ID", err)
	}
	view, err := s.AdminServer(ctx, subj, id)
	if err != nil {
		return AdminView{}, err
	}
	if view.Server.ExternalID == nil || *view.Server.ExternalID != externalID {
		return AdminView{}, errNotFound
	}
	// Scope the projected node too, in case the server moved during the read.
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminServersRead, view.Server.NodeID); err != nil {
		return AdminView{}, err
	}
	return view, nil
}

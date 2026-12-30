package servers

import (
	"context"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// ConsoleLogToken is an issued console.read token (TASK-0560).
type ConsoleLogToken struct {
	Token     secret.Secret
	ExpiresAt time.Time
	LogURL    string
}

// IssueConsoleLogToken signs a console.read token without perms
// (createConsoleLogToken): a server the caller cannot see or whose console
// they cannot read is 404 (never 403, as for the console token), suspended 409
// server_suspended, a node in maintenance mode 409 node_maintenance, a node
// below NodeLink v1.11 503 feature_unavailable, an offline node 409
// node_offline. The decision is repeated on the locked rows. Not recorded.
func (s *Service) IssueConsoleLogToken(ctx context.Context, subj authz.Subject, serverID string) (ConsoleLogToken, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return ConsoleLogToken{}, err
	}
	if err := s.consoleVisible(s.requestCheck(ctx), subj, srv.resource()); err != nil {
		return ConsoleLogToken{}, err
	}
	if err := nodemaint.Check(ctx, s.Pool, srv.ID); err != nil {
		return ConsoleLogToken{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return ConsoleLogToken{}, err
	}
	if node.ContractVersion != nil && !node.KnowsContainerSettings() {
		return ConsoleLogToken{}, problem.New(apierrors.FeatureUnavailable, "The node runs an older Halvo version without the console log; update the node.")
	}
	if !node.Online(s.Clock.Now()) {
		return ConsoleLogToken{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	}
	s.Hooks.Run(ctx, hook.TokenChecked)
	tok, claims, err := s.signLocked(ctx, subj, srv.ID, func(row lockedServer, c lockedCheck) (tokens.DataPathRequest, error) {
		if row.NodeID != srv.NodeID {
			// Moved meanwhile: the token would be for another node than log_url.
			return tokens.DataPathRequest{}, errNotFound
		}
		res, err := s.visibleLocked(c, subj, row)
		if err != nil {
			return tokens.DataPathRequest{}, err
		}
		if err := s.consoleVisible(c, subj, res); err != nil {
			return tokens.DataPathRequest{}, err
		}
		if row.Maintenance {
			return tokens.DataPathRequest{}, nodemaint.ErrMaintenance
		}
		return tokens.DataPathRequest{Scope: tokens.ScopeConsoleRead}, nil
	})
	if err != nil {
		return ConsoleLogToken{}, err
	}
	return ConsoleLogToken{Token: tok, ExpiresAt: claims.ExpiresAt,
		LogURL: strings.TrimSuffix(node.PublicURL, "/") + "/api/servers/" + srv.ID + "/console/log"}, nil
}

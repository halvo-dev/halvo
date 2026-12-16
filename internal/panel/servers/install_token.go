package servers

import (
	"context"
	"errors"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// Install-log tokens and the denylist bypass (SPEC-0014 D19, D36, D60, D66;
// TASK-0136).

// InstallLogToken is an issued install.read token.
type InstallLogToken struct {
	Token     secret.Secret
	ExpiresAt time.Time
	LogURL    string
	SocketURL string
}

// adminOnNode decides the node-scoped admin permission p on nodeID with c
// (nil: granted; ErrOtherNode or ErrDenied otherwise).
func (c lockedCheck) adminOnNode(subj authz.Subject, p permissions.Permission, nodeID string) error {
	return c.az.CheckAdminNode(c.ctx, subj, p, nodeID)
}

// humanSession reports whether the request's credential is a browser
// session (never an API key, SPEC-0014 D66).
func humanSession(ctx context.Context) bool {
	if _, ok := auth.APIKeyFrom(ctx); ok {
		return false
	}
	_, ok := auth.SessionFrom(ctx)
	return ok
}

// denylistBypass decides the signed dlb claim of a files token (SPEC-0014
// D36, D66) on the locked row: only a human session that holds
// admin.servers.files on the server's node, never an API key, and only for
// a node on the current contract (a v1.9 node knows no denylist, D56).
func (s *Service) denylistBypass(ctx context.Context, c lockedCheck, subj authz.Subject, nodeID string, current bool) (bool, error) {
	if !current || !humanSession(ctx) {
		return false, nil
	}
	switch err := c.adminOnNode(subj, permissions.AdminServersFiles, nodeID); {
	case err == nil:
		return true, nil
	case errors.Is(err, authz.ErrDenied), errors.Is(err, authz.ErrOtherNode):
		return false, nil
	default:
		return false, err
	}
}

// IssueInstallLogToken signs an install.read token (createInstallLogToken,
// SPEC-0014 D60): a server the caller cannot see is 404 (seeing means
// server.details.read, or admin.servers.read on the server's node for an
// admin without a subuser grant), suspended 409 server_suspended, without
// admin.servers.install_log on the server's node 403, node offline 409
// node_offline, a node too old for install.read 503
// feature_unavailable (D56); the decision is repeated on the locked rows.
// Not recorded (D64).
func (s *Service) IssueInstallLogToken(ctx context.Context, subj authz.Subject, serverID string) (InstallLogToken, error) {
	srv, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return InstallLogToken{}, err
	}
	pre := s.requestCheck(ctx)
	if err := s.installLogAccess(pre, subj, srv.resource(), srv.ID, srv.NodeID, srv.SuspendedAt != nil); err != nil {
		return InstallLogToken{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return InstallLogToken{}, err
	}
	if node.ContractVersion != nil && !node.Supported() {
		return InstallLogToken{}, problem.New(apierrors.FeatureUnavailable, "The node runs an older Halvo version without the full install log; update the node.")
	}
	if !node.Online(s.Clock.Now()) {
		return InstallLogToken{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	}
	s.Hooks.Run(ctx, hook.TokenChecked)
	tok, claims, err := s.signLocked(ctx, subj, srv.ID, func(row lockedServer, c lockedCheck) (tokens.DataPathRequest, error) {
		if row.Deleting || row.NodeID != srv.NodeID {
			return tokens.DataPathRequest{}, errNotFound
		}
		if err := s.installLogAccess(c, subj, row.resource(), row.ID, row.NodeID, row.Suspended); err != nil {
			return tokens.DataPathRequest{}, err
		}
		return tokens.DataPathRequest{Scope: tokens.ScopeInstallRead}, nil
	})
	if err != nil {
		return InstallLogToken{}, err
	}
	base := strings.TrimSuffix(node.PublicURL, "/") + "/api/servers/" + srv.ID + "/install"
	return InstallLogToken{Token: tok, ExpiresAt: claims.ExpiresAt, LogURL: base + "/log",
		SocketURL: strings.TrimSuffix(SocketURL(node.PublicURL, srv.ID), "/console") + "/install/stream"}, nil
}

// installLogAccess decides createInstallLogToken with c: 404 for a server
// the caller cannot see, 409 for a suspended one, 409 node_maintenance for
// one on a node in maintenance mode (SPEC-0014 D70, D73: every caller of a
// client route), 403 without admin.servers.install_log on its node
// (P-PERM-04: a grant on other nodes only is no grant once the caller sees
// the server).
//
// The maintenance mode is read through c.q: under the locks it is the
// signing transaction (fix of the TASK-0136 re-check, N2), which holds the
// server row FOR SHARE; the node row is not locked here (lock order: node
// before server), so the read sees every toggle committed before it.
func (s *Service) installLogAccess(c lockedCheck, subj authz.Subject, res authz.Resource, serverID, nodeID string, suspended bool) error {
	visible := false
	switch err := c.check(subj, permissions.ServerDetailsRead, res); {
	case err == nil:
		visible = true
	case !errors.Is(err, authz.ErrDenied):
		return err
	}
	if !visible {
		switch err := c.adminOnNode(subj, permissions.AdminServersRead, nodeID); {
		case err == nil:
			visible = true
		case !errors.Is(err, authz.ErrDenied) && !errors.Is(err, authz.ErrOtherNode):
			return err
		}
	}
	if !visible || res.Deleting {
		return errNotFound
	}
	if suspended {
		return errSuspended
	}
	if err := nodemaint.Check(c.ctx, c.q, serverID); err != nil {
		return err
	}
	if err := c.adminOnNode(subj, permissions.AdminServersInstallLog, nodeID); err != nil {
		return denied(otherNodeDenied(err))
	}
	return nil
}

// otherNodeDenied maps a grant on other nodes only to ErrDenied: the caller
// sees the server, so a missing admin permission is 403 (P-PERM-04 hides
// only what the caller cannot see).
func otherNodeDenied(err error) error {
	if errors.Is(err, authz.ErrOtherNode) {
		return authz.ErrDenied
	}
	return err
}

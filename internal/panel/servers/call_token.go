package servers

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// CallTokenLifetime is the lifetime of every call token (SPEC-0016 D26).
const CallTokenLifetime = 60 * time.Second

// callScopes are the scopes that a call token can have, each with the token
// permissions that belong to it and the server permission behind each of them.
// The permission of "" is the one of a call that needs no token permission.
var callScopes = map[tokens.Scope]map[string]permissions.Permission{
	tokens.ScopeFilesRead: {
		"":                          permissions.ServerFilesRead,
		tokens.PermFilesReadContent: permissions.ServerFilesReadContent,
	},
	tokens.ScopeFilesWrite: {
		tokens.PermFilesCreate:      permissions.ServerFilesCreate,
		tokens.PermFilesUpdate:      permissions.ServerFilesUpdate,
		tokens.PermFilesDelete:      permissions.ServerFilesDelete,
		tokens.PermFilesArchive:     permissions.ServerFilesArchive,
		tokens.PermFilesReadContent: permissions.ServerFilesReadContent,
	},
}

// CallToken is the credential of one request that the panel itself sends to a
// node for a user. It never leaves the panel in an answer.
type CallToken struct {
	Token     secret.Secret
	ExpiresAt time.Time
	// NodeID is the node of the server while the token was signed, the only
	// one that accepts it.
	NodeID string
}

// IssueCallToken signs a data-path token for one call of the compatible API
// (SPEC-0016 D26). scope is one of the file scopes, and perms are the token
// permissions that the endpoint of the call requires: the token has exactly
// these, and the user must hold the server permission behind each of them, on
// the request and again on the locked rows. Everything else is as for
// IssueFilesToken: a server the caller cannot see is 404, a suspended one 409
// server_suspended, a node in maintenance mode 409 node_maintenance, a
// transfer 409 server_transferring, a write during a restore 409
// server_restoring, an offline node 409 node_offline. An API key never
// bypasses the file denylist (SPEC-0014 D66).
func (s *Service) IssueCallToken(ctx context.Context, subj authz.Subject, serverID string, scope tokens.Scope, perms ...string) (CallToken, error) {
	needed, err := callPermissions(scope, perms)
	if err != nil {
		return CallToken{}, err
	}
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return CallToken{}, err
	}
	if err := holdsAll(s.requestCheck(ctx), subj, srv.resource(), needed); err != nil {
		return CallToken{}, err
	}
	node, err := s.Infra.GetNode(ctx, nil, srv.NodeID)
	if err != nil {
		return CallToken{}, err
	}
	if !node.Online(s.Clock.Now()) {
		return CallToken{}, problem.New(apierrors.NodeOffline, "The node is offline.")
	}
	s.Hooks.Run(ctx, hook.TokenChecked)
	tok, claims, err := s.signLocked(ctx, subj, srv.ID, func(row lockedServer, c lockedCheck) (tokens.DataPathRequest, error) {
		if row.Deleting || row.NodeID != srv.NodeID {
			// Moved meanwhile: whether that node is online was not checked.
			return tokens.DataPathRequest{}, errNotFound
		}
		res, err := s.visibleLocked(c, subj, row)
		if err != nil {
			return tokens.DataPathRequest{}, err
		}
		if err := holdsAll(c, subj, res, needed); err != nil {
			return tokens.DataPathRequest{}, err
		}
		switch {
		case row.Maintenance:
			return tokens.DataPathRequest{}, nodemaint.ErrMaintenance
		case row.Transferring:
			return tokens.DataPathRequest{}, transferstate.ErrTransferring
		case scope == tokens.ScopeFilesWrite && row.Restoring:
			return tokens.DataPathRequest{}, problem.New(apierrors.ServerRestoring, "The server is restoring.")
		case row.Provisioning != ProvisioningReady:
			return tokens.DataPathRequest{}, problem.New(apierrors.ServerNotReady, "The server is not provisioned.")
		}
		return tokens.DataPathRequest{Scope: scope, Perms: perms, Lifetime: CallTokenLifetime}, nil
	})
	if err != nil {
		return CallToken{}, err
	}
	return CallToken{Token: tok, ExpiresAt: claims.ExpiresAt, NodeID: claims.NodeID}, nil
}

// callPermissions returns the server permissions of a call. A scope that is
// not for calls, a permission of another scope and a write without one are
// mistakes of the caller, not of the user.
func callPermissions(scope tokens.Scope, perms []string) ([]permissions.Permission, error) {
	known, ok := callScopes[scope]
	if !ok {
		return nil, fmt.Errorf("servers: no call token has the scope %q", scope)
	}
	if len(perms) == 0 {
		if permission, ok := known[""]; ok {
			return []permissions.Permission{permission}, nil
		}
		return nil, fmt.Errorf("servers: a call token with the scope %q needs a permission", scope)
	}
	needed := make([]permissions.Permission, 0, len(perms))
	for i, p := range perms {
		permission, ok := known[p]
		if !ok || p == "" || slices.Contains(perms[:i], p) {
			return nil, fmt.Errorf("servers: a call token with the scope %q has no permission %q", scope, p)
		}
		needed = append(needed, permission)
	}
	return needed, nil
}

// holdsAll is nil when subj holds each of needed on res.
func holdsAll(c lockedCheck, subj authz.Subject, res authz.Resource, needed []permissions.Permission) error {
	for _, p := range needed {
		if err := c.check(subj, p, res); err != nil {
			return denied(err)
		}
	}
	return nil
}

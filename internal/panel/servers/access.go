package servers

import (
	"context"
	"errors"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Access values of Server.access (SPEC-0005 D22).
const (
	AccessOwner   = "owner"
	AccessSubuser = "subuser"
	AccessAdmin   = "admin"
)

// errSuspended is the 409 of every client operation on a suspended server
// except reading it (SPEC-0005 D30): the handler maps the suspended state
// to 409 before any 403.
var errSuspended = problem.New(apierrors.ServerSuspended, "The server is suspended.")

// serverScopeKeys are the catalog's server.* keys in catalog order (the
// candidates of Server.effective_permissions).
var serverScopeKeys = func() []permissions.Permission {
	var out []permissions.Permission
	for _, p := range permissions.All() {
		if d, ok := permissions.Describe(p); ok && d.Scope == permissions.ServerScope {
			out = append(out, p)
		}
	}
	return out
}()

// resource is the authz resource of srv with the state of the M3 grant
// model (SPEC-0005 D15, D55): every server permission is decided on it.
func (srv Server) resource() authz.Resource {
	return authz.ServerState(srv.ID, srv.OwnerID, srv.SuspendedAt != nil, srv.DeletionState != nil)
}

// resource is the authz resource of a locked row (SPEC-0005 D15).
func (srv lockedServer) resource() authz.Resource {
	return authz.ServerState(srv.ID, srv.OwnerID, srv.Suspended, srv.Deleting)
}

// operable loads a server for a client operation other than reading it:
// invisible is 404 (P-PERM-04), suspended is 409 server_suspended for every
// subject (SPEC-0005 D30), before the operation's own permission (403).
func (s *Service) operable(ctx context.Context, subj authz.Subject, serverID string) (Server, error) {
	srv, err := s.visible(ctx, subj, serverID)
	if err != nil {
		return Server{}, err
	}
	if srv.SuspendedAt != nil {
		return Server{}, errSuspended
	}
	s.Hooks.Run(ctx, HookClientChecked)
	return srv, nil
}

// Admit decides before the body of a client operation is read (S-01, S-07): the
// server is visible and subj holds one of anyOf there. The operation itself
// decides again.
func (s *Service) Admit(ctx context.Context, subj authz.Subject, serverID string, anyOf ...permissions.Permission) error {
	srv, err := s.visible(ctx, subj, serverID)
	if err != nil {
		return err
	}
	if srv.SuspendedAt != nil && !subj.RootAdmin { // who may still stop the server
		return errSuspended
	}
	for _, p := range anyOf {
		if err = s.require(ctx, subj, srv, p); problem.CodeOf(err) != apierrors.Forbidden {
			return err // nil, or the check itself failed
		}
	}
	return err
}

// HookClientChecked runs after a client operation's pre-lock checks, before
// its transaction (the paused-request race tests of the locked re-checks).
const HookClientChecked = "servers.client.checked"

// require checks one server permission on srv: ErrDenied is 403.
func (s *Service) require(ctx context.Context, subj authz.Subject, srv Server, p permissions.Permission) error {
	if err := s.Authz.Check(ctx, subj, p, srv.resource()); err != nil {
		return denied(err)
	}
	return nil
}

// EffectivePermissions is the caller's grant set on srv (SPEC-0005 D43):
// every server.* key authz.Check grants on the server's state, in catalog
// order. It is computed through the authorizer, so it is exactly what the
// handlers decide with; within a request the grant cache reads the set
// once (D20).
func (s *Service) EffectivePermissions(ctx context.Context, subj authz.Subject, srv Server) ([]permissions.Permission, error) {
	ctx = authz.WithGrantCache(ctx)
	res := srv.resource()
	out := []permissions.Permission{}
	for _, p := range serverScopeKeys {
		switch err := s.Authz.Check(ctx, subj, p, res); {
		case err == nil:
			out = append(out, p)
		case !errors.Is(err, authz.ErrDenied):
			return nil, err
		}
	}
	return out, nil
}

// personalize fills the caller's view of every server (SPEC-0005 D22, D43,
// D52): access, the caller's own membership ID and the effective
// permissions.
func (s *Service) personalize(ctx context.Context, dbtx db.DBTX, subj authz.Subject, list []Server) error {
	var members []string
	for i := range list {
		srv := &list[i]
		perms, err := s.EffectivePermissions(ctx, subj, *srv)
		if err != nil {
			return err
		}
		srv.EffectivePermissions = perms
		if srv.OwnerID != subj.UserID {
			members = append(members, srv.ID)
		}
	}
	// One statement for the page's memberships (TASK-0228, PANEL-05).
	memberships := map[string]string{}
	if s.Subusers != nil && len(members) > 0 {
		var err error
		if memberships, err = s.Subusers.MembershipIDs(ctx, dbtx, subj.UserID, members); err != nil {
			return err
		}
	}
	for i := range list {
		srv := &list[i]
		srv.SubuserID = nil
		switch {
		case srv.OwnerID == subj.UserID:
			srv.Access = AccessOwner
		case s.Subusers == nil:
			srv.Access = AccessAdmin
		default:
			if id, ok := memberships[srv.ID]; ok && id != "" {
				srv.Access, srv.SubuserID = AccessSubuser, &id
			} else {
				srv.Access = AccessAdmin
			}
		}
	}
	return nil
}

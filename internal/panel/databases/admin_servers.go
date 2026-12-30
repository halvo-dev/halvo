package databases

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// MaxServersPerRead bounds the servers of one ServerDatabaseIDs.
const MaxServersPerRead = 100

// ServerDatabaseIDs returns the IDs of the databases of each server, oldest
// first, for an answer with many servers (TASK-0528). It reads those of the
// servers on whose nodes sub holds admin.servers.databases; the others, and
// servers that are being deleted, are left out.
func (s *Service) ServerDatabaseIDs(ctx context.Context, sub authz.Subject, serverIDs []string) (map[string][]string, error) {
	a := s.authorizer(s.Pool)
	if a == nil {
		return nil, problem.New(apierrors.Forbidden, "")
	}
	scope, err := nodescope.Scope(uncached{ctx}, a, sub, permissions.AdminServersDatabases)
	if errors.Is(err, nodescope.ErrDenied) {
		return nil, problem.New(apierrors.Forbidden, "")
	}
	if err != nil {
		return nil, err
	}
	if len(serverIDs) > MaxServersPerRead {
		return nil, fmt.Errorf("databases: those of %d servers in one read, at most %d", len(serverIDs), MaxServersPerRead)
	}
	filter, args := authz.NodeFilterSQL(scope, "srv.node_id", 2)
	rows, err := s.Pool.Query(ctx, `SELECT d.id, d.server_id FROM databases.databases d JOIN servers.servers srv ON srv.id=d.server_id
		WHERE d.server_id=ANY($1) AND srv.deletion_state IS NULL AND `+filter+` ORDER BY d.created_at, d.id`, append([]any{serverIDs}, args...)...)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	var id, server string
	if _, err := pgx.ForEachRow(rows, []any{&id, &server}, func() error {
		out[server] = append(out[server], id)
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

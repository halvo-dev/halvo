package databases

import (
	"context"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Started names a database operation that its subject has just started. Only
// StartCreate and StartRotation make one, so nobody can name the operation of
// somebody else. It lives as long as the request that started it.
type Started struct {
	user, server, database, operation string
	permission                        permissions.Permission
}

// Progress is the state of a started operation. It carries no credentials.
type Progress struct {
	// State is that of the operation; ErrorType names the problem of a failed
	// one.
	State     string
	ErrorType *string
	Database  Database
}

// StartCreate is CreateDatabase for a client that waits for the end of the
// operation (SPEC-0016 D30, TASK-0531).
func (s *Service) StartCreate(ctx context.Context, sub authz.Subject, server string, in CreateInput) (Started, error) {
	d, err := s.CreateDatabase(ctx, sub, server, in, false)
	if err != nil {
		return Started{}, err
	}
	return Started{user: sub.UserID, server: server, database: d.ID, operation: *d.CurrentOperationID, permission: permissions.ServerDatabasesCreate}, nil
}

// CheckRotation reports whether sub may start a rotation of the database, for
// a caller that waits for its turn first: a database of another server is
// missing before the wait as well as after it. StartRotation checks again.
func (s *Service) CheckRotation(ctx context.Context, sub authz.Subject, server, id string) error {
	if err := s.checkDatabase(ctx, s.Pool, sub, server, permissions.ServerDatabasesUpdate, false, false); err != nil {
		return err
	}
	var there bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM databases.databases WHERE id = $1 AND server_id = $2)`, id, server).Scan(&there); err != nil {
		return err
	}
	if !there {
		return missing()
	}
	return nil
}

// StartRotation is the rotation of ChangeDatabase for a client that waits for
// the end of the operation.
func (s *Service) StartRotation(ctx context.Context, sub authz.Subject, server, id string) (Started, error) {
	o, err := s.ChangeDatabase(ctx, sub, server, id, "rotate", false)
	if err != nil {
		return Started{}, err
	}
	return Started{user: sub.UserID, server: server, database: id, operation: o.ID, permission: permissions.ServerDatabasesUpdate}, nil
}

// ProgressOf reads the operation that sub has started. It needs the permission
// of the start instead of server.databases.read, which GetOperation asks for:
// a subuser who may only create still learns how the creation ended.
func (s *Service) ProgressOf(ctx context.Context, sub authz.Subject, started Started) (Progress, error) {
	if started.operation == "" || started.user != sub.UserID {
		return Progress{}, problem.New(apierrors.Forbidden, "")
	}
	if err := s.checkDatabase(ctx, s.Pool, sub, started.server, started.permission, false, false); err != nil {
		return Progress{}, err
	}
	var out Progress
	dest := append(out.Database.publicDestinations(), &out.State, &out.ErrorType)
	err := s.Pool.QueryRow(ctx, `SELECT `+databaseColumns+`,o.state,o.error_type`+databaseFrom+`
		JOIN databases.operations o ON o.database_id=d.id WHERE o.id=$1 AND d.id=$2 AND d.server_id=$3`,
		started.operation, started.database, started.server).Scan(dest...)
	return out, domain(err)
}

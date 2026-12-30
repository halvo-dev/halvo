package databases

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Check authorizes a server-bound database route before its body is read:
// client routes answer 404 before 403 (P-PERM-04) and refuse suspended
// servers; admin routes check admin.servers.databases first.
func (s *Service) Check(ctx context.Context, sub authz.Subject, server string, permission permissions.Permission, admin bool) error {
	return s.checkDatabase(ctx, s.Pool, sub, server, permission, admin, false)
}

// CheckHosts authorizes the host and orphan administration routes that
// change something (admin.database_hosts.manage).
func (s *Service) CheckHosts(ctx context.Context, sub authz.Subject) error {
	return s.check(ctx, s.Pool, sub)
}

// CheckHostsRead authorizes the host and orphan reads
// (admin.database_hosts.read, SPEC-0010 D2).
func (s *Service) CheckHostsRead(ctx context.Context, sub authz.Subject) error {
	return s.checkRead(ctx, s.Pool, sub)
}

// ListDatabases returns every database still bound to the server (at most
// the server's database_limit of 100), oldest first. Detached orphans are
// listed only by ListOrphans.
func (s *Service) ListDatabases(ctx context.Context, sub authz.Subject, server string, admin bool) ([]Database, error) {
	if err := s.checkDatabase(ctx, s.Pool, sub, server, permissions.ServerDatabasesRead, admin, false); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM databases.databases WHERE server_id=$1 ORDER BY created_at,id LIMIT 100`, server)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make([]Database, 0, len(list))
	for _, id := range list {
		d, err := readDatabase(ctx, s.Pool, id, false)
		if problem.CodeOf(err) == apierrors.NotFound {
			continue // removed by a delete that finished meanwhile
		}
		if err != nil {
			return nil, err
		}
		if d.ServerID != nil && *d.ServerID == server {
			out = append(out, d)
		}
	}
	return out, nil
}

// MayManageServer decides on the admin routes for the databases of a server
// (admin.servers.databases), for a caller that reads a request before it
// changes one. A server outside the grant is the 404 of one that does not
// exist.
func (s *Service) MayManageServer(ctx context.Context, sub authz.Subject, server string) error {
	return s.checkDatabase(ctx, s.Pool, sub, server, permissions.ServerDatabasesRead, true, false)
}

// HostTakesServer decides like MayManageServer and reports whether the
// databases of the server can be on a host: it exists, and it is for every node
// or for the one of the server.
func (s *Service) HostTakesServer(ctx context.Context, sub authz.Subject, server, host string) (takes bool, err error) {
	if err := s.MayManageServer(ctx, sub, server); err != nil {
		return false, err
	}
	err = s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM databases.hosts h JOIN servers.servers s ON s.id=$2 WHERE h.id=$1
		AND (NOT EXISTS(SELECT 1 FROM databases.host_nodes n WHERE n.host_id=h.id)
			OR EXISTS(SELECT 1 FROM databases.host_nodes n WHERE n.host_id=h.id AND n.node_id=s.node_id)))`, host, server).Scan(&takes)
	return takes, domain(err)
}

// ListHostDatabases returns a stable ID page of the host's visible databases.
// Detached rows have no node, so only an unrestricted server-read scope sees them.
func (s *Service) ListHostDatabases(ctx context.Context, sub authz.Subject, host, after string, limit int) ([]Database, bool, error) {
	a := s.authorizer(s.Pool)
	if a == nil {
		return nil, false, problem.New(apierrors.Forbidden, "")
	}
	grants, err := a.AdminGrants(uncached{ctx}, sub)
	if err != nil {
		return nil, false, err
	}
	if err := authz.CheckAdmin(grants, permissions.AdminDatabaseHostsRead, ""); err != nil {
		return nil, false, problem.New(apierrors.Forbidden, "")
	}
	if limit < 1 || limit > 100 {
		return nil, false, invalid("/limit")
	}
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM databases.hosts WHERE id=$1)`, host).Scan(&exists); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, missing()
	}

	filter, args := authz.NodeFilterSQL(grants.Nodes(permissions.AdminServersRead), "srv.node_id", 4)
	rows, err := s.Pool.Query(ctx, `SELECT `+databaseColumns+databaseFrom+`LEFT JOIN servers.servers srv ON srv.id=d.server_id
		WHERE d.host_id=$1 AND d.id>$2 AND `+filter+` ORDER BY d.id LIMIT $3`, append([]any{host, after, limit + 1}, args...)...)
	if err != nil {
		return nil, false, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Database, error) {
		var d Database
		err := row.Scan(d.publicDestinations()...)
		return d, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// Orphan is the D55 admin view of a database whose server is gone. It holds
// no password, credential version or connection binding.
type Orphan struct {
	ID                 string
	HostID, HostName   string
	Schema, Username   string
	FormerServerID     string
	FormerServerName   string
	OrphanedAt         time.Time
	CleanupAttempts    int64
	LastCleanupAt      *time.Time
	LastErrorType      *string
	CurrentOperationID *string
}

// ListOrphans returns a stable ID page of detached databases (server_id is
// NULL), optionally of one host; more reports a further page.
func (s *Service) ListOrphans(ctx context.Context, sub authz.Subject, host, after string, limit int) (out []Orphan, more bool, err error) {
	if err := s.checkRead(ctx, s.Pool, sub); err != nil {
		return nil, false, err
	}
	if limit < 1 || limit > 100 {
		return nil, false, invalid("/limit")
	}
	rows, err := s.Pool.Query(ctx, `SELECT d.id,d.host_id,h.name,d.schema,d.username,coalesce(d.former_server_id,''),coalesce(d.former_server_name,''),
		coalesce(d.orphaned_at,d.created_at),d.cleanup_attempts,d.last_cleanup_at,d.error_type,d.current_operation_id
		FROM databases.databases d JOIN databases.hosts h ON h.id=d.host_id
		WHERE d.server_id IS NULL AND ($1='' OR d.host_id=$1) AND d.id>$2 ORDER BY d.id LIMIT $3`, host, after, limit+1)
	if err != nil {
		return nil, false, err
	}
	out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Orphan, error) {
		var o Orphan
		err := row.Scan(&o.ID, &o.HostID, &o.HostName, &o.Schema, &o.Username, &o.FormerServerID, &o.FormerServerName, &o.OrphanedAt, &o.CleanupAttempts, &o.LastCleanupAt, &o.LastErrorType, &o.CurrentOperationID)
		return o, err
	})
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// ForgetOrphan removes a detached database's panel row and its encrypted
// cleanup access (stored password and every pending operation secret). The
// schema and user stay on the host (D54, D55). A running operation is busy;
// pending or unknown cleanup operations are canceled first, so neither the
// River job nor the sweep can touch the host afterwards. The returned
// orphan is the forgotten record for the caller's activity entry.
func (s *Service) ForgetOrphan(ctx context.Context, sub authz.Subject, id string) (Orphan, error) {
	var out Orphan
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.check(ctx, tx, sub); err != nil {
			return err
		}
		d, err := readDatabase(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.ServerID != nil {
			return missing()
		}
		var running bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM databases.operations WHERE database_id=$1 AND state='running')`, id).Scan(&running); err != nil {
			return err
		}
		if running {
			return busy()
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(former_server_id,''),coalesce(former_server_name,'') FROM databases.databases WHERE id=$1`, id).Scan(&out.FormerServerID, &out.FormerServerName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE databases.operations SET state=CASE WHEN state IN ('pending','unknown') THEN 'canceled' ELSE state END,
			finished_at=coalesce(finished_at,$2),next_attempt_at=NULL,pending_password=NULL WHERE database_id=$1`, id, s.now()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM databases.databases WHERE id=$1`, id); err != nil {
			return err
		}
		out.ID, out.HostID, out.HostName, out.Schema, out.Username = d.ID, d.HostID, d.HostName, d.Schema, d.Username
		// SPEC-0007 D55, SPEC-0008 D5: the forget is audited in its
		// transaction (an orphan always carries its former server).
		return s.recordAdmin(ctx, tx, sub, genactivity.AdminDatabaseForget, map[string]any{"schema": d.Schema, "former_server_id": out.FormerServerID},
			genactivity.Subject{Type: "database", ID: d.ID}, hostSubject(d.HostID))
	})
	return out, err
}

// QueueServerDropsTx runs inside a server deletion transaction (server row
// held FOR UPDATE, D27 order servers → databases): every database of the
// server gets a pinned delete operation and its River job (D23, D39). It
// performs no external SQL. Idempotent: an active delete is kept; a running
// create or rotate is superseded when it settles (D77).
func (s *Service) QueueServerDropsTx(ctx context.Context, tx pgx.Tx, server string) error {
	list, err := serverDatabases(ctx, tx, server)
	if err != nil {
		return err
	}
	for _, id := range list {
		if err := s.supersedeForDeleteTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// OrphanServerDatabasesTx runs in the transaction that removes a deleted
// server's row, before the row goes (D23, D55, D77). Every database whose
// drop has not been verified yet is detached: server_id NULL with the former
// server's ID and name and orphaned_at, keeping its pinned credential
// version, connection binding and cleanup. An idle or settled create/rotate
// is superseded by a pinned delete now; a running one is superseded when it
// settles. The row stays deleting and becomes orphaned with
// database_cleanup_failed only when a drop attempt has actually failed. The
// deletion itself always completes.
func (s *Service) OrphanServerDatabasesTx(ctx context.Context, tx pgx.Tx, server string) error {
	list, err := serverDatabases(ctx, tx, server)
	if err != nil || len(list) == 0 {
		return err
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM servers.servers WHERE id=$1`, server).Scan(&name); err != nil {
		return domain(err)
	}
	for _, id := range list {
		if err := s.supersedeForDeleteTx(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE databases.databases SET server_id=NULL,former_server_id=$2,former_server_name=$3,orphaned_at=coalesce(orphaned_at,$4) WHERE id=$1`, id, server, name, s.now()); err != nil {
			return err
		}
		// A drop that already failed an attempt is a visible cleanup failure.
		if _, err := tx.Exec(ctx, `UPDATE databases.databases d SET state='orphaned',error_type=$2 FROM databases.operations o
			WHERE d.id=$1 AND o.id=d.current_operation_id AND o.kind='delete' AND o.state='unknown'`, id, problemType(apierrors.DatabaseCleanupFailed)); err != nil {
			return err
		}
	}
	return nil
}

// supersedeForDeleteTx (D77) gives a database whose server is being deleted
// or is gone a pinned delete: a pending or unknown create/rotate is canceled
// first; a settled one is simply followed. A running operation is left to
// its settlement (which calls this again for a detached row), an active
// delete is kept. The caller holds the server row or the database row lock.
func (s *Service) supersedeForDeleteTx(ctx context.Context, tx pgx.Tx, id string) error {
	d, err := readDatabase(ctx, tx, id, true)
	if err != nil {
		return err
	}
	if d.CurrentOperationID != nil {
		o, err := readOperation(ctx, tx, *d.CurrentOperationID)
		if err != nil {
			return err
		}
		if o.State == "running" || o.Kind == "delete" && !terminal(o.State) {
			return nil
		}
	}
	if err := s.cancelForDelete(ctx, tx, d, "delete"); err != nil {
		return err
	}
	h, err := readHost(ctx, tx, d.HostID, false)
	if err != nil {
		return err
	}
	_, err = s.newOperation(ctx, tx, d, h, "delete")
	return err
}

func serverDatabases(ctx context.Context, tx pgx.Tx, server string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM databases.databases WHERE server_id=$1 ORDER BY id`, server)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// adoptDetached (the sweep's safety net, D77) gives at most 100 detached
// databases without a pinned delete a drop: rows without an active operation
// (for example detached by ON DELETE SET NULL) and rows whose idle create or
// rotate was never superseded. Running operations supersede on settlement.
func (s *Service) adoptDetached(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `SELECT d.id FROM databases.databases d WHERE d.server_id IS NULL
		AND NOT EXISTS(SELECT 1 FROM databases.operations o WHERE o.database_id=d.id AND o.state IN ('pending','running','unknown') AND (o.kind='delete' OR o.state='running'))
		ORDER BY d.id LIMIT 100`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range list {
		err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
			d, err := readDatabase(ctx, tx, id, true)
			if problem.CodeOf(err) == apierrors.NotFound {
				return nil // removed meanwhile
			}
			if err != nil || d.ServerID != nil {
				return err
			}
			return s.supersedeForDeleteTx(ctx, tx, id)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

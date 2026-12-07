package databases

import (
	"context"
	"errors"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
)

// Advance reconciles one operation. A session advisory lock serializes effects
// across workers and panel instances without any network-spanning transaction.
// A process crash releases that lock; the next worker reads the durable intent.
func (s *Service) Advance(ctx context.Context, id string) (wait time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	o, err := readOperation(ctx, s.Pool, id)
	if err != nil {
		return 0, err
	}
	if terminal(o.State) {
		return 0, nil
	}
	lock, err := s.Pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		unlockCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		// A session lock must never escape back into the pool. A failed
		// unlock poisons this session: close it before releasing the slot.
		if _, unlockErr := lock.Exec(unlockCtx, `SELECT pg_advisory_unlock_all()`); unlockErr != nil {
			_ = lock.Conn().Close(unlockCtx)
		}
		lock.Release()
	}()
	var held bool
	if err := lock.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,7099))`, o.DatabaseID).Scan(&held); err != nil {
		return 0, err
	}
	if !held {
		return time.Minute, nil
	}
	var d Database
	// Keep every local query on the acquired connection, without holding a
	// transaction during external DDL. Even MaxConns=1 can make progress.
	err = pgx.BeginTxFunc(ctx, lock, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		d, err = readDatabase(ctx, tx, o.DatabaseID, true)
		if err != nil {
			return err
		}
		o, err = readOperation(ctx, tx, id)
		if err != nil {
			return err
		}
		if terminal(o.State) {
			return nil
		}
		if o.Kind != "delete" && d.ServerID == nil {
			// D77: never create or rotate for a deleted server. This worker
			// holds the database's advisory lock, so no other execution of a
			// running operation is in flight; it is canceled and dropped.
			if _, err := tx.Exec(ctx, `UPDATE databases.operations SET state='canceled',finished_at=$2,next_attempt_at=NULL,pending_password=NULL WHERE id=$1`, id, s.now()); err != nil {
				return err
			}
			o.State = "canceled"
			return s.supersedeForDeleteTx(ctx, tx, d.ID)
		}
		if o.NextAttemptAt != nil && o.NextAttemptAt.After(s.now()) {
			wait = o.NextAttemptAt.Sub(s.now())
			return nil
		}
		o.State = "running"
		o.Attempt = min(1000, o.Attempt+1)
		o.lease = ids.New(ids.Command)
		_, err = tx.Exec(ctx, `UPDATE databases.operations SET state='running',attempt=$2,next_attempt_at=NULL,lease_id=$3 WHERE id=$1`, id, o.Attempt, o.lease)
		return err
	})
	if err != nil {
		return 0, err
	}
	if terminal(o.State) || wait > 0 {
		return wait, nil
	}
	r := ddl{s: s, d: &d, o: &o, journalConn: lock.Conn()}
	defer func() {
		if err != nil && lock.Conn().IsClosed() {
			// The session lock died with its backend, so this worker no longer
			// owns the operation and must not journal. Like contention, yield:
			// the next owner reads the durable intent, as after a crash.
			wait, err = time.Minute, nil
			return
		}
		if errors.Is(err, errSuperseded) {
			wait, err = 0, nil
			return
		}
		if err == nil || errors.Is(err, ErrInterrupted) {
			return
		}
		finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		wait, err = s.settleError(finishCtx, &r, err)
	}()
	if o.Kind != "delete" && !o.cleanup {
		r.pending, err = keys.Open(s.Master, "database-operation/"+o.ID, o.pending)
		if err != nil {
			return 0, err
		}
		if !validPassword(r.pending) {
			return 0, errors.New("databases: invalid pending secret")
		}
	}
	h, err := readHost(ctx, lock, d.HostID, false)
	if err != nil {
		return 0, err
	}
	c, err := s.pinnedCredential(ctx, lock, d.HostID, o.credentialVersion)
	if err != nil {
		return 0, err
	}
	r.h = h
	r.h.HostInput, err = bindConnection(h.HostInput, o.connection)
	if err != nil {
		return s.settleError(ctx, &r, err)
	}
	if !identifier(d.Schema, 64) || !identifier(d.Username, 32) || ValidateRemote(d.Remote, Fingerprint{Engine: "mysql", Version: "99.0.0"}) != nil {
		return s.settleError(ctx, &r, problem.New(apierrors.ValidationFailed, ""))
	}
	if s.Client == nil {
		return s.settleError(ctx, &r, unreachable())
	}
	pool, err := s.Client.Open(ctx, r.h.HostInput, c)
	if err != nil {
		return s.settleError(ctx, &r, unreachable())
	}
	defer func() { _ = pool.Close() }()
	r.root, err = pool.Conn(ctx)
	if err != nil {
		return s.settleError(ctx, &r, unreachable())
	}
	defer func() { _ = r.root.Close() }()
	cleanup := o.Kind == "delete" || o.cleanup
	f, err := probeSessionMode(ctx, r.root, cleanup)
	if err != nil {
		return s.settleError(ctx, &r, err)
	}
	if f.Engine != o.fingerprint.Engine {
		return s.settleError(ctx, &r, problem.New(apierrors.DatabaseHostChanged, ""))
	}
	if !cleanup {
		actualVersion := f.Version
		if CheckFingerprint(o.fingerprint, f) != nil {
			// A saved host fingerprint is the administrator's explicit
			// acknowledgement of a compatible new major.minor/grant mode.
			if CheckFingerprint(h.Fingerprint, f) != nil {
				return s.settleError(ctx, &r, problem.New(apierrors.DatabaseHostChanged, ""))
			}
			f.Version = majorMinor(f.Version)
			if err := r.journal(ctx, `UPDATE databases.operations SET version=$2,grant_escape=$3 WHERE id=$1`, o.ID, f.Version, f.GrantEscape); err != nil {
				return 0, err
			}
			r.o.fingerprint = f
		}
		if err := ValidateRemote(d.Remote, Fingerprint{Engine: f.Engine, Version: actualVersion}); err != nil {
			return s.settleError(ctx, &r, err)
		}
	}
	if _, err := r.root.ExecContext(ctx, `SET SESSION lock_wait_timeout=5`); err != nil {
		return s.settleError(ctx, &r, unreachable())
	}
	// Keep the external lock on the very session executing DDL. A broken
	// panel lock connection cannot allow a later delete to overtake SQL
	// still executing on the database host after a response was lost.
	var externalLock int
	if err := r.root.QueryRowContext(ctx, `SELECT GET_LOCK(?,0)`, "halvo-database/"+d.ID).Scan(&externalLock); err != nil || externalLock != 1 {
		return s.settleError(ctx, &r, unreachable())
	}
	r.locked = true
	if o.cleanup {
		err = r.drop(ctx)
	} else {
		switch o.Kind {
		case "create":
			err = r.create(ctx)
		case "rotate":
			err = r.rotate(ctx)
		case "delete":
			err = r.adoptCanceled(ctx)
			if err == nil {
				err = r.drop(ctx)
			}
		}
	}
	if errors.Is(err, ErrInterrupted) {
		return 0, ErrInterrupted
	}
	if errors.Is(err, errSuperseded) {
		return 0, nil
	}
	if err != nil {
		return s.settleError(ctx, &r, err)
	}
	err = s.finish(ctx, &r)
	if errors.Is(err, errSuperseded) {
		err = nil
	}
	return 0, err
}

var errSuperseded = errors.New("databases: execution superseded")

func (r *ddl) current(ctx context.Context, q db.DBTX) error {
	var current bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM databases.operations o JOIN databases.databases d ON d.id=o.database_id WHERE o.id=$1 AND o.state='running' AND o.lease_id=$2 AND d.current_operation_id=o.id)`, r.o.ID, r.o.lease).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return errSuperseded
	}
	return nil
}

func (r *ddl) mutate(ctx context.Context, change func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, r.journalConn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM databases.databases WHERE id=$1 FOR UPDATE`, r.d.ID).Scan(&id); err != nil {
			if db.IsNoRows(err) {
				return errSuperseded
			}
			return err
		}
		if err := r.current(ctx, tx); err != nil {
			return err
		}
		return change(tx)
	})
}

func (r *ddl) journal(ctx context.Context, statement string, args ...any) error {
	return r.mutate(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, statement, args...); return err })
}

func validPassword(v secret.Secret) bool {
	b := v.Reveal()
	if len(b) != 32 {
		return false
	}
	for _, c := range b {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
func terminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "canceled"
}

func (r *ddl) confirm(ctx context.Context, phase string, user, schema bool) error {
	order := map[string]int{"none": 0, "user_created": 1, "schema_created": 2, "granted": 3, "altered": 3, "verified": 4, "revoked": 5, "user_dropped": 6, "schema_dropped": 7}
	if order[phase] < order[r.o.Phase] {
		phase = r.o.Phase
	}
	// Confirmation and ownership are one local commit, never inferred from
	// an operation's ordinal phase after a crash.
	err := r.mutate(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE databases.databases SET user_owned=$2,schema_owned=$3 WHERE id=$1`, r.d.ID, user, schema); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE databases.operations SET phase=$2 WHERE id=$1 AND state='running'`, r.o.ID, phase)
		return err
	})
	if err == nil {
		r.d.userOwned = user
		r.d.schemaOwned = schema
		r.o.Phase = phase
	}
	return err
}

func (s *Service) settleError(ctx context.Context, r *ddl, cause error) (time.Duration, error) {
	if errors.Is(cause, ErrInterrupted) {
		return 0, ErrInterrupted
	}
	code := problem.CodeOf(cause)
	permanent := r.o.Kind != "delete" && !r.o.cleanup && (code == apierrors.DatabaseHostUnsupported || code == apierrors.Conflict || code == apierrors.ValidationFailed)
	if permanent && r.o.Kind == "create" && !r.o.cleanup && code != apierrors.DatabaseHostChanged && r.locked && (r.d.userOwned || r.d.schemaOwned) {
		r.o.cleanup = true
		if err := r.journal(ctx, `UPDATE databases.operations SET cleanup=true,error_type=$2 WHERE id=$1`, r.o.ID, problemType(code)); err != nil {
			if errors.Is(err, errSuperseded) {
				return 0, nil
			}
			return 0, err
		}
		if err := r.drop(ctx); err != nil {
			return s.settleError(ctx, r, err)
		}
	}
	backoff := min(time.Hour, time.Minute*time.Duration(1<<min(r.o.Attempt-1, 6)))
	state := "unknown"
	var next *time.Time
	var finished *time.Time
	if permanent {
		state = "failed"
		now := s.now()
		finished = &now
	} else {
		at := s.now().Add(backoff)
		next = &at
	}
	err := r.mutate(ctx, func(tx pgx.Tx) error {
		d, err := readDatabase(ctx, tx, r.d.ID, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE databases.operations SET state=$2,error_type=$3,next_attempt_at=$4,finished_at=$5,password_confirmed=password_confirmed OR $6,pending_password=CASE WHEN $2='failed' THEN NULL ELSE pending_password END WHERE id=$1`, r.o.ID, state, problemType(code), next, finished, r.o.passwordConfirmed); err != nil {
			return err
		}
		dbstate := d.State
		errorType := problemType(code)
		if r.o.Kind == "create" {
			dbstate = "creating"
			if permanent || r.o.cleanup {
				dbstate = "failed"
			}
		}
		if r.o.Kind == "rotate" {
			if r.o.passwordConfirmed && validPassword(r.pending) {
				sealed, err := keys.Seal(s.Master, "database/"+d.ID, r.pending)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE databases.databases SET password=$2,host_credential_version=$3,connection=$4 WHERE id=$1`, d.ID, sealed, r.o.credentialVersion, r.o.connection); err != nil {
					return err
				}
				dbstate = "ready"
			} else if permanent {
				dbstate = "ready"
			} else if r.o.passwordConfirmed {
				dbstate = "failed"
			}
		}
		if r.o.Kind == "delete" && d.ServerID == nil {
			dbstate = "orphaned"
			errorType = problemType(apierrors.DatabaseCleanupFailed)
		}
		_, err = tx.Exec(ctx, `UPDATE databases.databases SET state=$2,error_type=$3,cleanup_attempts=cleanup_attempts+CASE WHEN $4 THEN 1 ELSE 0 END,last_cleanup_at=CASE WHEN $4 THEN $5 ELSE last_cleanup_at END WHERE id=$1`, d.ID, dbstate, errorType, r.o.Kind == "delete", s.now())
		if err != nil || r.o.Kind == "delete" || d.ServerID != nil {
			return err
		}
		// D77: the server went while this create/rotate ran; it is superseded
		// by a drop at once (also when it settled unknown), never retried.
		return s.supersedeForDeleteTx(ctx, tx, d.ID)
	})
	if err != nil {
		if errors.Is(err, errSuperseded) {
			return 0, nil
		}
		return 0, err
	}
	if permanent {
		return 0, nil
	}
	return backoff, nil
}

func problemType(code apierrors.Code) string { d, _ := apierrors.Describe(code); return d.Type }

func (s *Service) finish(ctx context.Context, r *ddl) error {
	return r.mutate(ctx, func(tx pgx.Tx) error {
		d, err := readDatabase(ctx, tx, r.d.ID, true)
		if err != nil {
			return err
		}
		state := "succeeded"
		if r.o.cleanup {
			state = "failed"
		}
		if _, err := tx.Exec(ctx, `UPDATE databases.operations SET state=$2,finished_at=$3,next_attempt_at=NULL,pending_password=NULL,error_type=CASE WHEN $2='succeeded' THEN NULL ELSE error_type END WHERE id=$1`, r.o.ID, state, s.now()); err != nil {
			return err
		}
		if r.o.Kind == "delete" {
			if _, err := tx.Exec(ctx, `UPDATE databases.operations SET pending_password=NULL WHERE database_id=$1`, d.ID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM databases.databases WHERE id=$1`, d.ID)
			return err
		}
		if r.o.cleanup {
			_, err = tx.Exec(ctx, `UPDATE databases.databases SET state='failed' WHERE id=$1`, d.ID)
		} else {
			var sealed []byte
			if sealed, err = keys.Seal(s.Master, "database/"+d.ID, r.pending); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE databases.databases SET state='ready',password=$2,host_credential_version=$3,connection=$4,error_type=NULL WHERE id=$1`, d.ID, sealed, r.o.credentialVersion, r.o.connection)
		}
		if err != nil || d.ServerID != nil {
			return err
		}
		// D77: a create/rotate that finished after its server was deleted is
		// followed by the drop in the same transaction.
		return s.supersedeForDeleteTx(ctx, tx, d.ID)
	})
}

// adoptCanceled reconciles a superseded create's recorded SQL intents before
// deletion. D73 uses absence plus generated names and recorded intent; no
// password or panel-origin login is needed for restricted remotes.
func (r *ddl) adoptCanceled(ctx context.Context) error {
	var id string
	err := r.journalConn.QueryRow(ctx, `SELECT id FROM databases.operations WHERE database_id=$1 AND kind='create' AND state='canceled' AND preflight ORDER BY created_at DESC LIMIT 1`, r.d.ID).Scan(&id)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	prior, err := readOperation(ctx, r.journalConn, id)
	if err != nil {
		return err
	}
	if !prior.userIntent {
		return nil
	}
	u, _, err := r.user(ctx)
	if err != nil {
		return err
	}
	schema := r.d.schemaOwned
	if prior.schemaIntent {
		schema, err = r.schema(ctx)
		if err != nil {
			return err
		}
	}
	return r.confirm(ctx, r.o.Phase, u, schema)
}

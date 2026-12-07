package databases

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
)

// ErrInterrupted lets a test emulate process loss before any journal update.
// Production does not use this sentinel or install AfterEffect.
var ErrInterrupted = errors.New("databases: interrupted before confirmation")

type ddl struct {
	journalConn *pgx.Conn
	s           *Service
	d           *Database
	o           *Operation
	h           Host
	root        *sql.Conn
	pending     secret.Secret
	locked      bool
}

func (r *ddl) account() string { return "'" + r.d.Username + "'@'" + r.d.Remote + "'" }
func (r *ddl) user(ctx context.Context) (bool, int, error) {
	var count, limit int
	err := r.root.QueryRowContext(ctx, `SELECT count(*),coalesce(max(max_user_connections),0) FROM mysql.user WHERE User=? AND Host=?`, r.d.Username, r.d.Remote).Scan(&count, &limit)
	if err != nil {
		return false, 0, unreachable()
	}
	return count == 1, limit, nil
}
func (r *ddl) schema(ctx context.Context) (bool, error) {
	var count int
	err := r.root.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, r.d.Schema).Scan(&count)
	if err != nil {
		return false, unreachable()
	}
	return count == 1, nil
}
func (r *ddl) grants(ctx context.Context) ([]string, error) {
	rows, err := r.root.QueryContext(ctx, "SHOW GRANTS FOR "+r.account())
	if err != nil {
		return nil, unreachable()
	}
	defer func() { _ = rows.Close() }()
	var result []string
	for rows.Next() {
		var grant string
		if rows.Scan(&grant) != nil {
			return nil, unreachable()
		}
		result = append(result, grant)
	}
	if rows.Err() != nil {
		return nil, unreachable()
	}
	return result, nil
}

func (r *ddl) hasGrant(ctx context.Context) (bool, error) {
	grants, err := r.grants(ctx)
	if err != nil {
		return false, err
	}
	schema, err := r.o.fingerprint.GrantSchema(r.d.Schema)
	if err != nil {
		return false, invalid("/schema")
	}
	found := false
	for _, g := range grants {
		if strings.HasPrefix(g, "GRANT USAGE ON *.* TO ") {
			if strings.Contains(g, "WITH GRANT OPTION") {
				return false, problem.New(apierrors.Conflict, "")
			}
			continue
		}
		if !strings.HasPrefix(g, "GRANT ALL PRIVILEGES ON "+schema+".* TO ") || strings.Contains(g, "WITH GRANT OPTION") {
			return false, problem.New(apierrors.Conflict, "")
		}
		found = true
	}
	return found, nil
}

func (r *ddl) noGrants(ctx context.Context) (bool, error) {
	exists, _, err := r.user(ctx)
	if err != nil || !exists {
		return !exists, err
	}
	grants, err := r.grants(ctx)
	if err != nil {
		return false, err
	}
	for _, g := range grants {
		if !strings.HasPrefix(g, "GRANT USAGE ON *.* TO ") || strings.Contains(g, "WITH GRANT OPTION") {
			return false, nil
		}
	}
	return true, nil
}

// effect never treats a lost response as a failed SQL effect. It verifies
// first; only a definitive statement refusal with a negative read-back fails.
func (r *ddl) effect(ctx context.Context, name, statement string, verify func(context.Context) (bool, error)) error {
	if err := r.current(ctx, r.journalConn); err != nil {
		return err
	}
	_, execErr := r.root.ExecContext(ctx, statement)
	var sqlErr *mysql.MySQLError
	// A definitive CREATE DATABASE collision is never evidence of ownership,
	// even when the colliding schema appeared after our absence preflight.
	if errors.As(execErr, &sqlErr) && sqlErr.Number == 1007 {
		return problem.New(apierrors.Conflict, "")
	}
	if r.s.AfterEffect != nil {
		if err := r.s.AfterEffect(ctx, name); err != nil {
			return err
		}
	}
	ok, err := verify(ctx)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	if errors.As(execErr, &sqlErr) {
		switch sqlErr.Number {
		case 1044, 1045, 1064, 1142, 1143, 1227, 1396, 1819:
			return problem.New(apierrors.Conflict, "")
		}
	}
	return unreachable()
}

func definitiveSQLFailure(err error) bool {
	var sqlErr *mysql.MySQLError
	if !errors.As(err, &sqlErr) {
		return false
	}
	switch sqlErr.Number {
	case 1007, 1044, 1045, 1064, 1142, 1143, 1227, 1396, 1819:
		return true
	}
	return false
}

// D73: only a successful password statement confirms the pending password.
// An unconfirmed statement is retried as ALTER USER with the same secret.
// All read-backs use the existing DDL session, never a second gated login.
func (r *ddl) password(ctx context.Context, stage, statement string) error {
	if err := r.current(ctx, r.journalConn); err != nil {
		return err
	}
	_, err := r.root.ExecContext(ctx, statement)
	if r.s.AfterEffect != nil {
		if hook := r.s.AfterEffect(ctx, stage); hook != nil {
			return hook
		}
	}
	if err != nil {
		if definitiveSQLFailure(err) {
			return problem.New(apierrors.Conflict, "")
		}
		return unreachable()
	}
	r.o.passwordConfirmed = true
	if err := r.journal(ctx, `UPDATE databases.operations SET password_confirmed=true WHERE id=$1`, r.o.ID); err != nil {
		return err
	}
	return nil
}

func (r *ddl) create(ctx context.Context) error {
	if !r.o.preflight {
		u, _, err := r.user(ctx)
		if err != nil {
			return err
		}
		schema, err := r.schema(ctx)
		if err != nil {
			return err
		}
		if u || schema {
			return problem.New(apierrors.Conflict, "")
		}
		if err = r.journal(ctx, `UPDATE databases.operations SET preflight=true WHERE id=$1`, r.o.ID); err != nil {
			return err
		}
		r.o.preflight = true
	}
	if !r.d.userOwned {
		u, _, err := r.user(ctx)
		if err != nil {
			return err
		}
		if u {
			if !r.o.userIntent {
				return problem.New(apierrors.Conflict, "")
			}
		} else {
			if err := r.journal(ctx, `UPDATE databases.operations SET user_intent=true WHERE id=$1`, r.o.ID); err != nil {
				return err
			}
			r.o.userIntent = true
			// D17: account/password DDL does not accept placeholders on every
			// supported engine. Every literal here has a closed ASCII grammar.
			if err := r.password(ctx, "create_user", "CREATE USER "+r.account()+" IDENTIFIED BY '"+r.pending.Reveal()+"'"); err != nil {
				return err
			}
		}
		if err := r.confirm(ctx, "user_created", true, r.d.schemaOwned); err != nil {
			return err
		}
	}
	if !r.o.passwordConfirmed {
		if err := r.password(ctx, "confirm_password", "ALTER USER "+r.account()+" IDENTIFIED BY '"+r.pending.Reveal()+"'"); err != nil {
			return err
		}
	}
	_, limit, err := r.user(ctx)
	if err != nil {
		return err
	}
	if limit != r.d.MaxConnections {
		if err := r.effect(ctx, "connections", "ALTER USER "+r.account()+" WITH MAX_USER_CONNECTIONS "+strconv.Itoa(r.d.MaxConnections), func(ctx context.Context) (bool, error) {
			exists, n, err := r.user(ctx)
			return exists && n == r.d.MaxConnections, err
		}); err != nil {
			return err
		}
	}
	if !r.d.schemaOwned {
		exists, err := r.schema(ctx)
		if err != nil {
			return err
		}
		if exists && !r.o.schemaIntent {
			return problem.New(apierrors.Conflict, "")
		}
		if !exists {
			if err := r.journal(ctx, `UPDATE databases.operations SET schema_intent=true WHERE id=$1`, r.o.ID); err != nil {
				return err
			}
			r.o.schemaIntent = true
			if err := r.effect(ctx, "create_schema", "CREATE DATABASE `"+r.d.Schema+"`", r.schema); err != nil {
				return err
			}
		}
		if err := r.confirm(ctx, "schema_created", true, true); err != nil {
			return err
		}
	}
	granted, err := r.hasGrant(ctx)
	if err != nil {
		return err
	}
	if !granted {
		schema, err := r.o.fingerprint.GrantSchema(r.d.Schema)
		if err != nil {
			return invalid("/schema")
		}
		if err := r.effect(ctx, "grant", "GRANT ALL PRIVILEGES ON "+schema+".* TO "+r.account(), r.hasGrant); err != nil {
			return err
		}
	}
	if err := r.confirm(ctx, "granted", true, true); err != nil {
		return err
	}
	return r.confirm(ctx, "verified", true, true)
}

func (r *ddl) rotate(ctx context.Context) error {
	if !r.o.passwordConfirmed {
		if err := r.password(ctx, "alter", "ALTER USER "+r.account()+" IDENTIFIED BY '"+r.pending.Reveal()+"'"); err != nil {
			return err
		}
	}
	if err := r.confirm(ctx, "altered", r.d.userOwned, r.d.schemaOwned); err != nil {
		return err
	}
	if err := r.killSessions(ctx); err != nil {
		return err
	}
	ok, err := r.hasGrant(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return problem.New(apierrors.Conflict, "")
	}
	return r.confirm(ctx, "verified", r.d.userOwned, r.d.schemaOwned)
}

func (r *ddl) drop(ctx context.Context) error {
	if r.d.userOwned {
		ok, err := r.noGrants(ctx)
		if err != nil {
			return err
		}
		if !ok {
			if err := r.effect(ctx, "revoke", "REVOKE ALL PRIVILEGES, GRANT OPTION FROM "+r.account(), r.noGrants); err != nil {
				return err
			}
		}
	}
	if err := r.confirm(ctx, "revoked", r.d.userOwned, r.d.schemaOwned); err != nil {
		return err
	}
	if r.d.userOwned {
		u, _, err := r.user(ctx)
		if err != nil {
			return err
		}
		if u {
			if err := r.effect(ctx, "drop_user", "DROP USER IF EXISTS "+r.account(), func(ctx context.Context) (bool, error) { u, _, err := r.user(ctx); return !u, err }); err != nil {
				return err
			}
		}
		if err := r.killSessions(ctx); err != nil {
			return err
		}
	}
	if err := r.confirm(ctx, "user_dropped", false, r.d.schemaOwned); err != nil {
		return err
	}
	if r.d.schemaOwned {
		exists, err := r.schema(ctx)
		if err != nil {
			return err
		}
		if exists {
			if err := r.effect(ctx, "drop_schema", "DROP DATABASE IF EXISTS `"+r.d.Schema+"`", func(ctx context.Context) (bool, error) { exists, err := r.schema(ctx); return !exists, err }); err != nil {
				return err
			}
		}
	}
	return r.confirm(ctx, "schema_dropped", false, false)
}

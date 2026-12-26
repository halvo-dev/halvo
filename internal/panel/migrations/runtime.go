package migrations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GrantRuntime gives the runtime login of a two-login install (SPEC-0008
// D62) what the panel needs at runtime, run by the owner login that ran
// Apply (it owns every object and holds ADMIN on the 00066 roles):
//
//   - every module schema: USAGE, DML on all tables, sequences and
//     function execution — never ownership, DDL or TRUNCATE;
//   - river_job: MAINTAIN, so River's nightly reindex can rebuild the
//     indexes of its job table; it gives no ownership and no DDL;
//   - activity: USAGE, INSERT and SELECT on events and event_subjects
//     (append-only, D46 (1)), DML on node_inbox, nothing on partitions or
//     the maintenance functions;
//   - halvo_maintenance with SET and without INHERIT or ADMIN (D55), so
//     the startup ensure and the retention job can call the definer
//     functions; never any membership in halvo_activity_owner.
//
// It is idempotent and runs after every Apply.
func GrantRuntime(ctx context.Context, ownerPool *pgxpool.Pool, runtimeLogin string) (err error) {
	if runtimeLogin == "" {
		return errors.New("migrations: runtime login required")
	}
	tx, err := ownerPool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()
	var owner string
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT current_user, EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = $1)`, runtimeLogin).Scan(&owner, &exists); err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	if !exists {
		return fmt.Errorf("migrations: runtime login %q does not exist", runtimeLogin)
	}
	if owner == runtimeLogin {
		return errors.New("migrations: the owner and runtime logins must differ")
	}
	rows, err := tx.Query(ctx, `SELECT nspname FROM pg_catalog.pg_namespace
		WHERE nspname NOT LIKE 'pg\_%' AND nspname NOT IN ('information_schema', 'activity') ORDER BY nspname`)
	if err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	role := pgx.Identifier{runtimeLogin}.Sanitize()
	var stmts []string
	for _, name := range schemas {
		s := pgx.Identifier{name}.Sanitize()
		stmts = append(stmts,
			"GRANT USAGE ON SCHEMA "+s+" TO "+role,
			"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA "+s+" TO "+role,
			"GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA "+s+" TO "+role,
			"GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA "+s+" TO "+role,
		)
	}
	self := pgx.Identifier{owner}.Sanitize()
	stmts = append(stmts,
		// River's reindexer runs REINDEX INDEX CONCURRENTLY as the runtime
		// login. MAINTAIN needs PostgreSQL 17, the documented minimum (01 §4).
		"GRANT MAINTAIN ON public.river_job TO "+role,
		"GRANT SELECT, INSERT, UPDATE, DELETE ON activity.node_inbox TO "+role,
		"GRANT halvo_maintenance TO "+role+" WITH ADMIN FALSE, INHERIT FALSE, SET TRUE",
		// The activity schema and the two parents belong to
		// halvo_activity_owner (D55); their grants are made as that role,
		// through the same temporary membership as 00066.
		"GRANT halvo_activity_owner TO "+self+" WITH INHERIT FALSE, SET TRUE",
		"SET LOCAL ROLE halvo_activity_owner",
		"GRANT USAGE ON SCHEMA activity TO "+role,
		"GRANT INSERT, SELECT ON activity.events, activity.event_subjects TO "+role,
		"RESET ROLE",
		"REVOKE halvo_activity_owner FROM "+self,
	)
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("migrations: grant runtime: %w", err)
		}
	}
	// Fail closed: the runtime login must not reach the owner role, nor
	// inherit or administer the maintenance role, through any grant,
	// direct or through intermediate roles (TASK-0068 R6, review L1). The
	// runtime login can SET ROLE along every path, and a role it reaches
	// with ADMIN on an edge can grant that edge's role to the runtime login
	// WITH INHERIT (PostgreSQL 16+). So usable is true at an edge with
	// ADMIN, stays true across inheriting edges and turns false at an edge
	// with neither; the maintenance role is refused when its edge is
	// usable. The intended direct grant (SET only) is not. PostgreSQL
	// forbids membership cycles, so the walk ends.
	var bad bool
	if err := tx.QueryRow(ctx, `WITH RECURSIVE reach(roleid, usable) AS (
		SELECT m.roleid, m.admin_option OR m.inherit_option
		FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles r ON r.oid = m.member
		WHERE r.rolname = $1
		UNION
		SELECT m.roleid, m.admin_option OR (reach.usable AND m.inherit_option)
		FROM reach JOIN pg_catalog.pg_auth_members m ON m.member = reach.roleid
	)
	SELECT EXISTS (
		SELECT FROM reach JOIN pg_catalog.pg_roles g ON g.oid = reach.roleid
		WHERE g.rolname = 'halvo_activity_owner' OR (g.rolname = 'halvo_maintenance' AND reach.usable))`, runtimeLogin).Scan(&bad); err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	if bad {
		return fmt.Errorf("migrations: runtime login %q holds halvo_activity_owner or an inherited or ADMIN halvo_maintenance membership, directly or through another role; revoke it", runtimeLogin)
	}
	// A GRANT without the grant option only warns; check the result.
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT has_schema_privilege($1, 'activity', 'USAGE')
		AND has_table_privilege($1, 'activity.events', 'INSERT, SELECT') AND has_table_privilege($1, 'activity.event_subjects', 'INSERT, SELECT')
		AND NOT has_table_privilege($1, 'activity.events', 'UPDATE, DELETE, TRUNCATE')
		AND has_table_privilege($1, 'activity.node_inbox', 'INSERT, UPDATE') AND has_table_privilege($1, 'platform.settings', 'INSERT, UPDATE, DELETE')
		AND pg_has_role($1, 'halvo_maintenance', 'SET')`, runtimeLogin).Scan(&ok); err != nil {
		return fmt.Errorf("migrations: grant runtime: %w", err)
	}
	if !ok {
		return fmt.Errorf("migrations: runtime grants for %q incomplete; the owner login must own the panel schemas", runtimeLogin)
	}
	return tx.Commit(ctx)
}

// AppendOnlyResidual reports, for the login of pool, whether the
// append-only guarantee of D46 (1) is reduced to the residual T-B11
// escalation of D62: a superuser, or a login that is a member of
// halvo_activity_owner or holds its ADMIN option (single-login installs:
// the login that created the role keeps ADMIN), can make itself the owner
// and change or drop activity. Empty means two-login mode holds.
func AppendOnlyResidual(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var super, member, admin bool
	err := pool.QueryRow(ctx, `SELECT r.rolsuper,
		pg_catalog.pg_has_role(current_user, 'halvo_activity_owner', 'MEMBER'),
		pg_catalog.pg_has_role(current_user, 'halvo_activity_owner', 'MEMBER WITH ADMIN OPTION')
		FROM pg_catalog.pg_roles r WHERE r.rolname = current_user`).Scan(&super, &member, &admin)
	if err != nil {
		return "", fmt.Errorf("migrations: append-only check: %w", err)
	}
	switch {
	case super:
		return "the panel login is a superuser", nil
	case admin:
		return "the panel login holds the ADMIN option on halvo_activity_owner", nil
	case member:
		return "the panel login is a member of halvo_activity_owner", nil
	}
	return "", nil
}

// ResidualWarning is the operator message for a residual reported by
// AppendOnlyResidual.
func ResidualWarning(residual string) string {
	return "Activity is append-only only against honest panel code: " + residual +
		"; set HALVO_DATABASE_OWNER_URL to a separate owner login and run halvo migrate (SPEC-0008 D62, T-B11)"
}

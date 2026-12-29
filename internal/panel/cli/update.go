package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/platform/updates/helper"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/version"
)

// VersionInfo is `halvo version --json` (SPEC-0012 D32, D45(3)): the
// built-in release key IDs let release:sign and release:verify refuse a
// binary with test or foreign keys.
type VersionInfo struct {
	Product         string   `json:"product"`
	Version         string   `json:"version"`
	Commit          string   `json:"commit"`
	Built           string   `json:"built"`
	ContractVersion string   `json:"contract_version"`
	ReleaseKeyIDs   []string `json:"release_key_ids"`
	TestKeys        bool     `json:"test_keys"`
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
}

// CurrentVersion is this binary's VersionInfo.
func CurrentVersion() VersionInfo {
	out := VersionInfo{Product: release.Product, Version: updates.Plain(version.Version), Commit: version.Commit, Built: version.Date,
		ContractVersion: infra.ContractVersion, ReleaseKeyIDs: []string{}, TestKeys: release.TestKeyBuild(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	for _, id := range release.BuiltinKeyIDs() {
		if id != "" {
			out.ReleaseKeyIDs = append(out.ReleaseKeyIDs, id)
		}
	}
	return out
}

func runVersion(args []string, std IO) error {
	fs := flagSet("version", std)
	asJSON := fs.Bool("json", false, "machine-readable output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("version: unexpected arguments %q", fs.Args())
	}
	if !*asJSON {
		_, err := fmt.Fprintln(std.Stdout, version.String("halvo"))
		return err
	}
	enc := json.NewEncoder(std.Stdout)
	return enc.Encode(CurrentVersion())
}

// runUpdate runs the root helper (SPEC-0012 D10–D12): `halvo update apply`
// from halvo-update.service, `halvo update rollback` by an operator.
func runUpdate(ctx context.Context, sub string, args []string, std IO) error {
	fs := flagSet("update "+sub, std)
	restoreDB := false
	if sub == "rollback" {
		fs.BoolVar(&restoreDB, "restore-database", false, "restore the run's database dump when the schema changed since (drops every change since)")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("update %s: unexpected arguments %q", sub, fs.Args())
	}
	if os.Geteuid() != 0 {
		return errors.New("update: run as root (halvo-update.service)")
	}
	env := helper.Env{
		Binary: "/usr/bin/halvo", Installed: version.Version, Out: std.Stderr,
		Platform: updates.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH, Distro: osCodename()},
		Statfs: func(path string) (uint64, error) {
			var st unix.Statfs_t
			if err := unix.Statfs(path, &st); err != nil {
				return 0, err
			}
			return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:gosec,unconvert,nolintlint // non-negative; types differ per OS
		},
	}
	switch sub {
	case "rollback":
		return helper.Rollback(ctx, env, helper.RollbackOptions{RestoreDatabase: restoreDB})
	case "resolve":
		return helper.Resolve(ctx, env)
	}
	return helper.Apply(ctx, env)
}

func osCodename() string {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_CODENAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// backupBeforeMigrate writes pg_dump -Fc of the database into a new file
// of cfg.BackupDir before migrating (SPEC-0012 D14, D45(3)). The connection
// reaches pg_dump only through its environment (PG*), never argv (S-12,
// S-13); the owner login is used when configured.
//
// The owner login does not own the activity tables (SPEC-0008 D55), so it
// first gets SELECT on those it cannot read yet (grantActivityRead).
func backupBeforeMigrate(ctx context.Context, pool *pgxpool.Pool, cfg config.Migrate, logger *slog.Logger) error {
	cur, err := migrations.Current(ctx, pool)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.BackupDir, 0o700); err != nil {
		return fmt.Errorf("migrate: backup directory: %w", err)
	}
	name := fmt.Sprintf("halvo-%d-%s.dump", cur, time.Now().UTC().Format("20060102T150405Z"))
	path := filepath.Join(cfg.BackupDir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // operator-configured directory, generated name
	if err != nil {
		return fmt.Errorf("migrate: backup file: %w", err)
	}
	conn := cfg.DatabaseURL
	if !cfg.OwnerURL.IsZero() {
		conn = cfg.OwnerURL
	}
	env, err := pgEnv(conn)
	if err == nil {
		err = grantActivityRead(ctx, conn)
	}
	if err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	cmd := exec.CommandContext(ctx, "pg_dump", "-Fc", "--no-password")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}, env...)
	cmd.Stdout = f
	out := &limitedWriter{max: 8 << 10}
	cmd.Stderr = out
	err = cmd.Run()
	if cerr := f.Sync(); err == nil {
		err = cerr
	}
	_ = f.Close()
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("migrate: pg_dump failed: %w: %s", err, out.String())
	}
	logger.Info("database backed up before migrating", "file", path, "schema_version", cur)
	return nil
}

// migrationLock is the advisory lock of migrations.Apply. Both change the
// login's membership in halvo_activity_owner for one transaction, and
// PostgreSQL refuses two at a time.
const migrationLock int64 = 0x68616c766f6d6967

// grantActivityRead gives the login of conn SELECT on the tables, partitions
// and sequences of halvo_activity_owner that it cannot read yet: the sequence
// and every new month's partitions. It takes the role like the migrations do,
// for this transaction only, so no other session ever sees the membership and
// a killed run leaves none. There is nothing to do for a superuser, a login
// with pg_read_all_data and a database without the activity schema.
func grantActivityRead(ctx context.Context, conn secret.Secret) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("migrate: read access to the activity log for pg_dump: %w", err)
		}
	}()
	pool, err := db.Open(ctx, conn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// The second lock is that of the functions that create and drop
		// partitions (00066).
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('activity.partitions'))"); err != nil {
			return err
		}
		var login string
		var unreadable []string
		if err := tx.QueryRow(ctx, `SELECT current_user, coalesce(array_agg(format('%s activity.%I', CASE c.relkind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, c.relname)), '{}')
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_roles r ON r.oid = c.relowner
			WHERE n.nspname = 'activity' AND r.rolname = 'halvo_activity_owner'
			  AND c.relkind IN ('r', 'p', 'S') AND NOT has_table_privilege(c.oid, 'SELECT')`).Scan(&login, &unreadable); err != nil {
			return err
		}
		if len(unreadable) == 0 {
			return nil
		}
		self := pgx.Identifier{login}.Sanitize()
		stmts := []string{"GRANT halvo_activity_owner TO " + self + " WITH INHERIT FALSE, SET TRUE", "SET LOCAL ROLE halvo_activity_owner"}
		for _, relation := range unreadable {
			stmts = append(stmts, "GRANT SELECT ON "+relation+" TO "+self)
		}
		stmts = append(stmts, "RESET ROLE", "REVOKE halvo_activity_owner FROM "+self)
		for _, stmt := range stmts {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
}

// pgEnv returns libpq's environment for the connection: every host and
// port, user, database and the TLS parameters (TASK-0114 review F11), and
// PGPASSWORD for pg_dump, a child of this process (never an argument).
func pgEnv(conn secret.Secret) ([]string, error) {
	c, err := updates.ParsePGConn(conn)
	if err != nil {
		return nil, errors.New("migrate: invalid database URL")
	}
	env := c.Env
	if !c.Password.IsZero() {
		env = append(env, "PGPASSWORD="+c.Password.Reveal())
	}
	return env, nil
}

type limitedWriter struct {
	buf []byte
	max int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if room := w.max - len(w.buf); room > 0 {
		w.buf = append(w.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (w *limitedWriter) String() string { return string(w.buf) }

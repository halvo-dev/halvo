package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/release"
)

// migrate runs the installed `halvo migrate` as the halvo user (setpriv,
// D29) with the owner and runtime URLs and the master key in a fresh
// credentials directory (D42, D43): never in argv or the environment.
func (h *helper) migrate(ctx context.Context) error {
	dir, cleanup, err := h.credentialDir(h.cfg.User, "halvo-update-"+h.run.RunID, map[string][]byte{
		CredDatabaseURL: []byte(h.creds.runtimeURL.Reveal()), CredOwnerURL: []byte(h.creds.ownerURL.Reveal()), CredMasterKey: h.creds.masterKey.RevealBytes(),
	})
	if err != nil {
		return fail("migrate", apierrors.Internal, err)
	}
	defer cleanup()
	out, err := h.env.Runner.Run(ctx, Command{User: h.cfg.User, Path: h.env.Binary, Args: []string{"migrate"},
		Env: []string{"HOME=/", "CREDENTIALS_DIRECTORY=" + dir}})
	if err != nil {
		return fail("migrate", apierrors.Internal, fmt.Errorf("halvo migrate: %w\n%s", err, out))
	}
	return nil
}

// credentialDir creates <runtime dir>/<name> (0700) while it is root's,
// writes files into it relative to its fd with O_EXCL|O_NOFOLLOW (0400),
// and only then hands directory and files to user. cleanup removes them
// again with unlinkat.
func (h *helper) credentialDir(user, name string, files map[string][]byte) (string, func(), error) {
	uid, gid, err := h.env.Users(user)
	if err != nil {
		return "", nil, err
	}
	parent, err := openDir(h.cfg.RuntimeDir, h.env.RootUID, 0o022)
	if err != nil {
		return "", nil, err
	}
	removeTree(parent, name, files)
	d, err := parent.sub(name, 0o700, h.env.RootUID, 0o077)
	if err != nil {
		_ = parent.Close()
		return "", nil, err
	}
	cleanup := func() {
		for n := range files {
			_ = d.remove(n)
		}
		_ = d.Close()
		_ = unix.Unlinkat(parent.fd, name, unix.AT_REMOVEDIR)
		_ = parent.Close()
	}
	for n, data := range files {
		f, err := d.create(n, 0o400)
		if err != nil {
			cleanup()
			return "", nil, err
		}
		_, werr := f.Write(data)
		cerr := unix.Fchown(int(f.Fd()), uid, gid)
		_ = f.Close()
		if werr != nil || cerr != nil {
			cleanup()
			return "", nil, errors.Join(werr, cerr)
		}
	}
	if err := unix.Fchown(d.fd, uid, gid); err != nil {
		cleanup()
		return "", nil, err
	}
	return filepath.Join(h.cfg.RuntimeDir, name), cleanup, nil
}

// removeTree removes a leftover credentials directory of an interrupted
// run (its known names, then the directory; nothing is followed).
func removeTree(parent *Dir, name string, files map[string][]byte) {
	fd, err := unix.Openat(parent.fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Unlinkat(parent.fd, name, 0)
		return
	}
	d := &Dir{fd: fd, path: name}
	for n := range files {
		_ = d.remove(n)
	}
	_ = d.Close()
	_ = unix.Unlinkat(parent.fd, name, unix.AT_REMOVEDIR)
}

// health waits until /health/live (and, with a configured token, /health)
// answer 200 within HealthTimeout (D11, SPEC-0010 D11).
// healthClient is the loopback health client.
func (h *helper) healthClient() Doer {
	if h.env.Health != nil {
		return h.env.Health
	}
	// A loopback address only (LoadConfig) that must present exactly one
	// of the panel's own certificates (pinnedTLSConfig, TASK-0337 AC-02).
	// No keep-alive: every probe handshakes, so every probe is pinned,
	// even after the port changed hands between two probes.
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   pinnedTLSConfig(h.cfg.HealthCerts),
		Proxy:             nil,
		DisableKeepAlives: true,
	}}
}

func (h *helper) health(ctx context.Context) error {
	client := h.healthClient()
	timeout := h.cfg.HealthTimeout
	if timeout <= 0 {
		timeout = HealthTimeout
	}
	deadline := h.env.Now().Add(timeout)
	base := strings.TrimSuffix(h.cfg.HealthURL, "/")
	var last error
	for {
		last = probe(ctx, client, base+"/health/live", "")
		if last == nil && !h.cfg.HealthToken.IsZero() {
			last = probe(ctx, client, base+"/health", h.cfg.HealthToken.Reveal())
		}
		if last == nil {
			return nil
		}
		if !h.env.Now().Before(deadline) {
			return fmt.Errorf("health within %s: %w", timeout, last)
		}
		if err := h.env.Sleep(ctx, healthPoll); err != nil {
			return err
		}
	}
}

func probe(ctx context.Context, c Doer, u, token string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Halvo-Health-Token", token)
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", strings.TrimPrefix(u, "http"), res.StatusCode)
	}
	return nil
}

// rollbackMode distinguishes the automatic rollback of a failed or
// interrupted run from the operator's `halvo update rollback`.
type rollbackMode int

const (
	rollbackAuto rollbackMode = iota
	rollbackManual
)

// needsRestore is the D38(10) rule with the journaled schema version
// (review F2): restore when the migration step failed (it may have failed
// partway) or the schema version differs from the one before the run (the
// previous binary refuses a newer schema, schema_too_new).
func (h *helper) needsRestore(ctx context.Context, mode rollbackMode) (bool, error) {
	if !h.run.MigrationsRan {
		return false, nil
	}
	if mode == rollbackAuto && h.run.FailedStep == "migrate" {
		return true, nil
	}
	after, err := h.env.DB(ctx, h.creds.ownerURL, h.cfg.Database)
	if err != nil {
		return false, err
	}
	return after.Version != h.run.SchemaBefore, nil
}

// rollback restores the previous release after a failure past the package
// swap (D12, D38(10)): stop the service, restore the run's dump only when
// needsRestore says so, re-verify the cached previous package against its
// stored signed manifest (D29; a refused entry is fetched and verified
// again), dpkg -i it, restart, health, marker off; the run is rolled_back.
// Any failure is rollback_failed: the marker stays on and the manual steps
// are printed.
func (h *helper) rollback(ctx context.Context, mode rollbackMode) error {
	cause := h.run.Detail
	h.run.Step = "rollback"
	_ = h.save()
	restore, steps, err := h.rollbackSteps(ctx, mode)
	if err == nil {
		h.run.State = updates.StateRolledBack
		h.finish()
		return nil
	}
	h.run.State = updates.StateRollbackFailed
	h.run.Detail = strings.TrimSpace(cause + "\nrollback: " + err.Error())
	h.finish()
	h.printManualSteps(err, restore, steps)
	return fmt.Errorf("rollback failed: %w", err)
}

// failedAfterReady handles a failed or interrupted stability watch
// (TASK-0317). Maintenance mode was already off, so admins, users and nodes
// may have written to the database since. A rollback that keeps the
// database (the schema is unchanged, D38(10)) runs as usual. A rollback
// that would restore the pre-update dump would drop those writes, so the
// run is held instead: see hold.
func (h *helper) failedAfterReady(ctx context.Context) error {
	restore, err := h.needsRestore(ctx, rollbackAuto)
	if err == nil && !restore {
		return h.rollback(ctx, rollbackAuto)
	}
	return h.hold(err)
}

// hold ends a run whose watch failed after the panel was in use and whose
// rollback would need the dump (TASK-0317): the new version stays
// installed and running, nothing is restored, maintenance mode goes on
// again (no further writes while the operator decides) and the run is
// rollback_failed at check, which blocks new runs. `halvo doctor` reports
// the held update as Failed (exit 2) while the panel stays in maintenance.
// The operator must either keep the new version (`halvo update
// resolve`) or explicitly drop the writes (`halvo update rollback
// --restore-database`). dbErr is set when the schema version could not be
// read; the run is held then too, because a restore cannot be ruled out.
func (h *helper) hold(dbErr error) error {
	reason := "this update changed the database schema, so a rollback would restore the pre-update dump and drop every change made since maintenance mode went off"
	if dbErr != nil {
		reason = "the database schema version cannot be read (" + dbErr.Error() + "), so a rollback might restore the pre-update dump and drop every change made since maintenance mode went off"
	}
	h.run.Detail = strings.TrimSpace(h.run.Detail + "\nnot rolled back: " + reason + "; " + h.run.ToVersion + " stays installed")
	if _, err := h.maintenanceOn(); err != nil {
		h.run.Detail += "\nmaintenance marker not set: " + err.Error()
	}
	h.run.State = updates.StateRollbackFailed
	h.finish()
	var b strings.Builder
	fmt.Fprintf(&b, "The stability watch of the update from %[1]s to %[2]s failed after the panel was already in use, and the update was not rolled back: %[3]s.\n"+
		"Cause: %[4]s\n%[2]s stays installed; the panel is in maintenance mode again (admins who may manage updates can still sign in).\n"+
		"Decide as root:\n"+
		"  halvo update resolve                      # keep %[2]s: check `journalctl -u %[5]s` first; ends maintenance mode\n"+
		"  halvo update rollback --restore-database  # go back to %[1]s: restores the dump of %[6]s and drops every change made since\n",
		h.run.FromVersion, h.run.ToVersion, reason, h.redact.String(firstLine(h.run.Detail)), h.cfg.Service, h.run.StartedAt.UTC().Format(time.RFC3339))
	_, _ = io.WriteString(h.env.Out, h.redact.String(b.String()))
	return fmt.Errorf("helper: run %s not rolled back after its stability watch failed (%s); maintenance mode is on: run `halvo update resolve` to keep %s or `halvo update rollback --restore-database` to drop every change since the update", h.run.RunID, reason, h.run.ToVersion)
}

// firstLine is s up to its first line break.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// rollbackProgress records how far a rollback got, for the manual steps.
type rollbackProgress struct {
	cacheVerified bool
}

func (h *helper) rollbackSteps(ctx context.Context, mode rollbackMode) (restore bool, p rollbackProgress, err error) {
	if _, err := h.maintenanceOn(); err != nil {
		return false, p, err
	}
	if out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/systemctl", Args: []string{"stop", h.cfg.Service}}); err != nil {
		return false, p, fmt.Errorf("systemctl stop: %w\n%s", err, out)
	}
	if restore, err = h.needsRestore(ctx, mode); err != nil {
		return false, p, err
	}
	if restore {
		if err := h.restore(ctx); err != nil {
			return true, p, err
		}
	}
	f, err := h.cacheVerify(h.run.FromVersion)
	if err != nil {
		// Review F5: a refused cache entry is never installed; the package
		// is fetched and verified again against a fresh index.
		if ferr := h.refetchPrevious(ctx); ferr != nil {
			return restore, p, fmt.Errorf("cached %s does not verify (%w) and cannot be fetched again: %w", h.run.FromVersion, err, ferr)
		}
		if f, err = h.cacheVerify(h.run.FromVersion); err != nil {
			return restore, p, fmt.Errorf("fetched %s does not verify: %w", h.run.FromVersion, err)
		}
	}
	_ = f.Close()
	p.cacheVerified = true
	if out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/dpkg", Args: []string{"-i", "--force-confold", "--", filepath.Join(h.cache.Path(), h.run.FromVersion+".deb")}}); err != nil {
		return restore, p, fmt.Errorf("dpkg -i previous: %w\n%s", err, out)
	}
	if out, err := h.env.Runner.Run(ctx, Command{Path: "/usr/bin/systemctl", Args: []string{"restart", h.cfg.Service}}); err != nil {
		return restore, p, fmt.Errorf("systemctl restart: %w\n%s", err, out)
	}
	if err := h.health(ctx); err != nil {
		return restore, p, err
	}
	return restore, p, h.maintenanceOff()
}

// refetchPrevious fetches and verifies the previous version's manifest and
// package into the cache against a freshly verified index of the run's
// channel (the same checks as ensureCached).
func (h *helper) refetchPrevious(ctx context.Context) error {
	var err error
	if h.verifier == nil {
		if h.verifier, err = h.env.Verifier(h.env.Now); err != nil {
			return err
		}
	}
	if h.unary == nil || h.stream == nil {
		if h.unary, h.stream, err = h.env.Fetch(h.cfg); err != nil {
			return err
		}
	}
	if h.index == nil || h.verifier.CheckIndexFresh(h.index) != nil {
		idx, sigs, err := h.fetchPair(ctx, updates.IndexURL(h.cfg.BaseURL, h.run.Channel))
		if err != nil {
			return err
		}
		if err := h.withIndexState(func(sf *release.StateFile) error {
			st, err := sf.Load()
			if err != nil {
				return err
			}
			if h.index, err = h.verifier.VerifyIndex(idx, sigs, release.IndexCheck{Channel: h.run.Channel, LastIssuedAt: st.LastIssuedAt(h.run.Channel)}); err != nil {
				return err
			}
			return sf.Record(h.index)
		}); err != nil {
			return err
		}
	}
	installed := h.installed
	h.installed = h.run.FromVersion // the manifest check of ensureCached allows the downgrade
	defer func() { h.installed = installed }()
	return h.ensureCached(ctx, h.run.FromVersion)
}

// restore recreates the database from the run's dump (D12, D29, review
// F7): postgres only drops and recreates the empty database, owned by the
// owner login; the dump's content is then restored over a connection of
// the owner login itself (never a superuser session, which DDL or COPY of
// owner-controlled functions could take over). The owner login gets SET
// and INHERIT on halvo_activity_owner for the restore, as migrations do
// (00066), and loses it again afterwards. The dump is opened relative to
// the root-only dumps directory; the owner's password reaches the clients
// only through a password file in a fresh directory of the postgres user.
func (h *helper) restore(ctx context.Context) error {
	if h.run.Dump == "" {
		return errors.New("no dump of this run")
	}
	conn, err := updates.ParsePGConn(h.creds.ownerURL)
	if err != nil {
		return err
	}
	dir, cleanup, err := h.credentialDir(h.cfg.PostgresUser, "halvo-restore-"+h.run.RunID, map[string][]byte{"pgpass": updates.PassFile(conn.User, conn.Password)})
	if err != nil {
		return err
	}
	defer cleanup()
	ownerEnv := append([]string{"PGPASSFILE=" + filepath.Join(dir, "pgpass")}, conn.Env...)
	ownerEnv = append(ownerEnv, "PGDATABASE="+h.cfg.Database)
	psql := func(user string, env []string, sql string, vars ...string) error {
		in, err := h.sqlInput(sql)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		args := []string{"-X", "-q", "-v", "ON_ERROR_STOP=1"}
		for _, v := range vars {
			args = append(args, "-v", v)
		}
		out, err := h.env.Runner.Run(ctx, Command{User: user, Path: "/usr/bin/psql", Args: args, Env: env, Stdin: in})
		if err != nil {
			return fmt.Errorf("psql: %w\n%s", err, out)
		}
		return nil
	}
	// The superuser part: an empty database, nothing of the dump.
	if err := psql(h.cfg.PostgresUser, []string{"PGDATABASE=postgres"}, `DROP DATABASE IF EXISTS :"db" WITH (FORCE);
CREATE DATABASE :"db" OWNER :"owner";
`, "db="+h.cfg.Database, "owner="+conn.User); err != nil {
		return err
	}
	const grant = `DO $$ BEGIN
IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_activity_owner') THEN
  EXECUTE format('GRANT halvo_activity_owner TO %I WITH INHERIT TRUE, SET TRUE', current_user);
END IF; END $$;
`
	const revoke = `DO $$ BEGIN
IF EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'halvo_activity_owner') THEN
  EXECUTE format('REVOKE halvo_activity_owner FROM %I', current_user);
END IF; END $$;
`
	if err := psql(h.cfg.PostgresUser, ownerEnv, grant); err != nil {
		return err
	}
	f, _, err := h.dumps.open(h.run.Dump)
	if err != nil {
		_ = psql(h.cfg.PostgresUser, ownerEnv, revoke)
		return fmt.Errorf("dump: %w", err)
	}
	defer func() { _ = f.Close() }()
	out, rerr := h.env.Runner.Run(ctx, Command{User: h.cfg.PostgresUser, Path: "/usr/bin/pg_restore",
		Args: []string{"--exit-on-error", "--single-transaction", "--no-password", "-d", h.cfg.Database}, Env: ownerEnv, Stdin: f})
	verr := psql(h.cfg.PostgresUser, ownerEnv, revoke)
	if rerr != nil {
		return fmt.Errorf("pg_restore: %w\n%s", rerr, out)
	}
	return verr
}

// sqlInput is an already unlinked file in the root-only staging directory
// with sql for psql's stdin (never a file in a halvo-writable place, D39).
func (h *helper) sqlInput(sql string) (*os.File, error) {
	name := "restore-" + h.run.RunID + ".sql"
	if err := h.staging.remove(name); err != nil {
		return nil, err
	}
	f, err := h.staging.create(name, 0o600)
	if err != nil {
		return nil, err
	}
	_ = h.staging.remove(name)
	if _, err := f.WriteString(sql); err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.Seek(0, 0); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// printManualSteps tells the operator how to finish a failed rollback
// (D12, review F5): the cause, the restore only when it is needed and a dump
// exists, and never the cached package when it did not verify.
func (h *helper) printManualSteps(cause error, restore bool, p rollbackProgress) {
	var b strings.Builder
	fmt.Fprintf(&b, "The update rollback failed; the panel stays in maintenance mode.\nCause: %s\nRestore it by hand in a root shell (sudo -i):\n", h.redact.String(cause.Error()))
	fmt.Fprintf(&b, "  systemctl stop %s\n", h.cfg.Service)
	if restore && h.run.Dump != "" {
		h.writeRestoreSteps(&b)
	}
	if p.cacheVerified {
		fmt.Fprintf(&b, "  dpkg -i %s/private/cache/%s.deb\n", h.env.HelperDir, h.run.FromVersion)
	} else {
		fmt.Fprintf(&b, "  # the cached package of %[1]s did not verify: do not install it. Run `halvo update rollback` once the release host is reachable (it fetches and verifies %[1]s again).\n", h.run.FromVersion)
	}
	fmt.Fprintf(&b, "  systemctl start %s\n  halvo update resolve   # removes the maintenance marker and allows new updates\n", h.cfg.Service)
	_, _ = io.WriteString(h.env.Out, b.String())
}

// installerURL is a database URL like the installer's, whose password needs no
// decoding.
var installerURL = regexp.MustCompile(`^[a-z]+://[^:/@]*:([A-Za-z0-9._~-]+)@`)

// writeRestoreSteps writes the commands of restore for an operator: the same
// statements by the same logins (review F7), so nothing of the dump runs in a
// superuser session. The dump is fed through root's shell, since the dumps
// directory is root-only. The password is never written, only where it is.
func (h *helper) writeRestoreSteps(b *strings.Builder) {
	credential := shellQuote(filepath.Join(h.cfg.CredentialsDir, CredOwnerURL))
	conn, err := updates.ParsePGConn(h.creds.ownerURL)
	if err != nil {
		fmt.Fprintf(b, "  # the database URL in %s cannot be read: repair it, then run `halvo update rollback --restore-database` instead of these steps\n", credential)
		return
	}
	database, owner := pgx.Identifier{h.cfg.Database}.Sanitize(), pgx.Identifier{conn.User}.Sanitize()
	client := func(program string) string { return "  runuser -u " + h.cfg.PostgresUser + " -- " + program }

	fmt.Fprintf(b, "  # an empty database, owned by the owner login\n")
	fmt.Fprintln(b, client("psql -X -d postgres -c "+shellQuote("DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")+" -c "+shellQuote("CREATE DATABASE "+database+" OWNER "+owner)))
	fmt.Fprintf(b, "  # the dump, restored by the owner login (never by %s)\n", h.cfg.PostgresUser)
	var names, env []string
	for _, kv := range conn.Env {
		name, value, _ := strings.Cut(kv, "=")
		if name == "PGDATABASE" {
			value = h.cfg.Database
		}
		names, env = append(names, name), append(env, name+"="+shellQuote(value))
	}
	fmt.Fprintf(b, "  export %s\n", strings.Join(env, " "))
	if m := installerURL.FindStringSubmatch(h.creds.ownerURL.Reveal()); m != nil && m[1] == conn.Password.Reveal() {
		names = append(names, "PGPASSWORD")
		fmt.Fprintf(b, "  export PGPASSWORD=\"$(sed -nE 's|%s.*|\\1|p' %s)\"\n", installerURL, credential)
	} else {
		fmt.Fprintf(b, "  # if the next commands ask for a password: it is in %s\n", credential)
	}
	fmt.Fprintln(b, client("psql -X -c "+shellQuote("GRANT halvo_activity_owner TO "+owner+" WITH INHERIT TRUE, SET TRUE")))
	fmt.Fprintln(b, client("pg_restore --exit-on-error --single-transaction -d "+shellQuote(h.cfg.Database)+" < "+shellQuote(filepath.Join(h.env.HelperDir, "private", "dumps", h.run.Dump))))
	fmt.Fprintf(b, "  # also after a failed pg_restore; then fix the cause and start again with DROP DATABASE\n")
	fmt.Fprintln(b, client("psql -X -c "+shellQuote("REVOKE halvo_activity_owner FROM "+owner)))
	fmt.Fprintf(b, "  unset %s\n", strings.Join(names, " "))
}

var shellWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote writes s as one word of a POSIX shell.
func shellQuote(s string) string {
	if shellWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RollbackOptions are the flags of `halvo update rollback`.
type RollbackOptions struct {
	// RestoreDatabase allows restoring the run's dump when the schema
	// changed since; every change since the dump is lost (review F2).
	RestoreDatabase bool
}

// Rollback is `halvo update rollback` (D12): it rolls the last run back to
// its from_version from the verified cache (downgrade allowed, D3). An
// interrupted run is recovered first. The database is restored only when
// the schema changed since the run, and then only with
// RestoreDatabase (the dump's age is named); otherwise it is kept.
func Rollback(ctx context.Context, env Env, opts RollbackOptions) (err error) {
	env = env.withDefaults()
	h, err := open(env)
	if err != nil {
		return err
	}
	defer h.close()
	defer func() { err = h.redacted(err) }()
	last, err := h.journal()
	if err != nil {
		return err
	}
	if last == nil {
		return errors.New("helper: no update run to roll back")
	}
	if last.State == updates.StateRunning {
		return h.recover(ctx, *last)
	}
	switch last.State {
	case updates.StateSucceeded, updates.StateRollbackFailed:
	default:
		return fmt.Errorf("helper: the last run %s ended %s; there is nothing to roll back", last.RunID, last.State)
	}
	h.run = *last
	h.run.FinishedAt = nil
	h.run.State = updates.StateRunning
	h.run.FailedStep, h.run.ErrorCode = "", ""
	if h.creds, err = h.readCredentials(); err != nil {
		return err
	}
	restore, err := h.needsRestore(ctx, rollbackManual)
	if err != nil {
		return err
	}
	if restore && !opts.RestoreDatabase {
		age := h.env.Now().Sub(last.StartedAt).Round(time.Minute)
		return fmt.Errorf("helper: the database schema changed since run %s; rolling back needs its dump from %s (%s old): pass --restore-database to restore it, which drops every change since", last.RunID, last.StartedAt.UTC().Format(time.RFC3339), age)
	}
	h.run.Detail = "halvo update rollback"
	return h.rollback(ctx, rollbackManual)
}

// Resolve is `halvo update resolve`: after an operator repaired a
// rollback_failed run by hand, it marks the run resolved (new runs may
// follow) and removes the maintenance marker (review F6).
func Resolve(_ context.Context, env Env) error {
	env = env.withDefaults()
	h, err := open(env)
	if err != nil {
		return err
	}
	defer h.close()
	last, err := h.journal()
	if err != nil {
		return err
	}
	if last == nil || last.State != updates.StateRollbackFailed {
		return errors.New("helper: the last run did not end rollback_failed; nothing to resolve")
	}
	h.run = *last
	h.run.Resolved = true
	if err := h.save(); err != nil {
		return err
	}
	return h.maintenanceOff()
}

// renameBetween moves name of a to newName of b (both root-only).
func renameBetween(a *Dir, name string, b *Dir, newName string) error {
	_ = b.remove(newName)
	return unix.Renameat(a.fd, name, b.fd, newName)
}

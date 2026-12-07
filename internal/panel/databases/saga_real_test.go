//go:build halvo_dbhost

package databases_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
)

func sagaSQL(t *testing.T, root *sql.DB, q string) {
	t.Helper()
	if _, err := root.ExecContext(t.Context(), q); err != nil {
		t.Fatalf("fixture SQL failed: %v", err)
	}
}
func sagaCount(t *testing.T, root *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := root.QueryRowContext(t.Context(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func advanceDatabase(t *testing.T, w *databaseWorld, id string) {
	t.Helper()
	wait, err := w.s.Advance(t.Context(), id)
	if err != nil || wait != 0 {
		t.Fatalf("advance: wait=%s error=%v", wait, err)
	}
}
func currentPassword(t *testing.T, w *databaseWorld, id string) secret.Secret {
	t.Helper()
	v, err := w.s.DatabasePassword(t.Context(), w.owner, w.server, id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func pendingPassword(t *testing.T, w *databaseWorld, id string) ([]byte, secret.Secret) {
	t.Helper()
	var envelope []byte
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT pending_password FROM databases.operations WHERE id=$1`, id).Scan(&envelope); err != nil {
		t.Fatal(err)
	}
	v, err := keys.Open(w.s.Master, "database-operation/"+id, envelope)
	if err != nil {
		t.Fatal(err)
	}
	return envelope, v
}
func readyDatabase(t *testing.T, w *databaseWorld, h databases.Host, name string) databases.Database {
	t.Helper()
	d := w.reserve(h, name)
	advanceDatabase(t, w, *d.CurrentOperationID)
	if w.operation(d).State != "succeeded" {
		t.Fatal("create not successful")
	}
	return d
}
func dropDatabase(t *testing.T, w *databaseWorld, d databases.Database) {
	t.Helper()
	o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
	if err != nil {
		t.Fatal(err)
	}
	advanceDatabase(t, w, o.ID)
	if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1`, d.ID) != 0 {
		t.Fatal("delete retained database")
	}
}

// AC: SPEC-0007 AC-22
// AC: SPEC-0007 AC-23
func TestRealDatabaseSaga(t *testing.T) {
	w := databaseSetup(t)
	for _, engine := range []string{"mysql-current", "mysql-legacy", "mariadb"} {
		t.Run(engine, func(t *testing.T) {
			w.t = t
			client, in, credential := databases.FixtureEngineForTest(t, engine)
			w.s.Client = client
			w.s.TestConnection = nil
			in.Name = "Saga " + engine
			in.Password = credential.Password
			in.AdminUser = credential.User
			h, err := w.s.SaveHost(t.Context(), w.admin, "", in)
			if err != nil {
				t.Fatal(err)
			}
			root, err := client.Open(t.Context(), in, credential)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			// Log the actual MariaDB statements, including across client reconnects.
			if engine == "mariadb" {
				sagaSQL(t, root, "SET GLOBAL log_output='TABLE'")
				sagaSQL(t, root, "SET GLOBAL general_log=ON")
			}
			modes := []string{"escaped"}
			if engine == "mysql-current" {
				modes = append(modes, "literal")
			}
			for _, mode := range modes {
				t.Run("grant-isolation-"+mode, func(t *testing.T) {
					w.t = t
					if mode == "literal" {
						sagaSQL(t, root, "SET GLOBAL partial_revokes=ON")
						in.Password = credential.Password
						h, err = w.s.SaveHost(t.Context(), w.admin, h.ID, in)
						if err != nil {
							t.Fatal(err)
						}
					}
					d := readyDatabase(t, w, h, "a")
					prefix := strings.TrimSuffix(d.Schema, "_a")
					neighbors := []string{prefix + "xa", prefix + "_ab"}
					for _, schema := range neighbors {
						sagaSQL(t, root, "CREATE DATABASE `"+schema+"`")
						sagaSQL(t, root, "CREATE TABLE `"+schema+"`.`private_data` (id int)")
					}
					user, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: currentPassword(t, w, d.ID)})
					if err != nil {
						t.Fatal(err)
					}
					sagaSQL(t, user, "CREATE TABLE `"+d.Schema+"`.`allowed` (id int)")
					queries := []string{"CREATE DATABASE `" + prefix + "ya`", "CREATE DATABASE `unrelated_schema`", "SELECT * FROM mysql.user", "GRANT SELECT ON `" + d.Schema + "`.* TO 'root'@'%'"}
					for _, schema := range neighbors {
						queries = append(queries, "SELECT * FROM `"+schema+"`.`private_data`", "CREATE TABLE `"+schema+"`.`denied` (id int)")
					}
					for _, q := range queries {
						if _, err := user.ExecContext(t.Context(), q); err == nil {
							t.Fatal("tenant obtained another schema or global/grant privilege")
						}
					}
					rows, err := user.QueryContext(t.Context(), "SHOW DATABASES")
					if err != nil {
						t.Fatal(err)
					}
					for rows.Next() {
						var schema string
						if err := rows.Scan(&schema); err != nil {
							t.Fatal(err)
						}
						for _, neighbor := range neighbors {
							if schema == neighbor {
								t.Fatal("SHOW DATABASES leaked neighbor")
							}
						}
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					_ = rows.Close()
					_ = user.Close()
					old := currentPassword(t, w, d.ID)
					o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
					if err != nil {
						t.Fatal(err)
					}
					advanceDatabase(t, w, o.ID)
					if old.Equal(currentPassword(t, w, d.ID)) {
						t.Fatal("rotation reused old password")
					}
					oldConn, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: old})
					if err != nil {
						t.Fatal(err)
					}
					if oldConn.PingContext(t.Context()) == nil {
						t.Fatal("old password still accepted")
					}
					_ = oldConn.Close()
					dropDatabase(t, w, d)
					if sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=? AND Host=?`, d.Username, d.Remote) != 0 || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 0 {
						t.Fatal("SQL objects survived delete")
					}
					for _, schema := range neighbors {
						if sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, schema) != 1 {
							t.Fatal("neighbor deleted")
						}
						sagaSQL(t, root, "DROP DATABASE `"+schema+"`")
					}
				})
			}
			if engine == "mysql-current" {
				sagaSQL(t, root, "SET GLOBAL partial_revokes=OFF")
				h, err = w.s.SaveHost(t.Context(), w.admin, h.ID, in)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Run("fingerprint-fence", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "fingerprint")
				w.exec(`UPDATE databases.operations SET engine=CASE WHEN engine='mysql' THEN 'mariadb' ELSE 'mysql' END WHERE id=$1`, *d.CurrentOperationID)
				if wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); err != nil || wait != time.Minute {
					t.Fatalf("changed engine: %s %v", wait, err)
				}
				o := w.operation(d)
				definition, _ := apierrors.Describe(apierrors.DatabaseHostChanged)
				if o.State != "unknown" || o.ErrorType == nil || *o.ErrorType != definition.Type || sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 {
					t.Fatal("changed fingerprint was not fenced before DDL")
				}
				dropDatabase(t, w, d)
			})
			for _, kind := range []string{"create", "rotate", "delete"} {
				stages := map[string][]string{"create": {"create_user", "connections", "create_schema", "grant"}, "rotate": {"alter", "kill_session"}, "delete": {"revoke", "drop_user", "kill_session", "drop_schema"}}[kind]
				for _, stage := range stages {
					for _, failure := range []string{"crash", "lost-response"} {
						t.Run(kind+"-"+stage+"-"+failure, func(t *testing.T) {
							w.t = t
							var d databases.Database
							var operation string
							var livePassword secret.Secret
							if kind == "create" {
								d = w.reserve(h, "resume")
								operation = *d.CurrentOperationID
							} else {
								d = readyDatabase(t, w, h, "resume")
								livePassword = currentPassword(t, w, d.ID)
								o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, kind, true)
								if err != nil {
									t.Fatal(err)
								}
								operation = o.ID
							}
							if stage == "kill_session" {
								user, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: livePassword})
								if err != nil {
									t.Fatal(err)
								}
								defer func() { _ = user.Close() }()
								session, err := user.Conn(t.Context())
								if err != nil {
									t.Fatal(err)
								}
								defer func() { _ = session.Close() }()
							}
							var envelope []byte
							var intended secret.Secret
							if kind != "delete" {
								envelope, intended = pendingPassword(t, w, operation)
							}
							injected := false
							w.s.AfterEffect = func(ctx context.Context, actual string) error {
								// A separate exclusive transaction must remain possible at
								// every SQL boundary: no local DDL transaction spans SQL.
								// The saga is parked in this hook, so a lock it held could
								// never be released while we wait; a bounded wait instead of
								// NOWAIT only lets transient holders outside the panel pass,
								// such as autovacuum, which PostgreSQL cancels for a waiter
								// after deadlock_timeout (1s).
								tx, err := w.p.Pool.Begin(ctx)
								if err != nil {
									return err
								}
								defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
								if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='5s'`); err != nil {
									return err
								}
								if _, err := tx.Exec(ctx, `LOCK TABLE databases.databases IN ACCESS EXCLUSIVE MODE`); err != nil {
									var holders string
									_ = w.p.Pool.QueryRow(context.WithoutCancel(ctx), `SELECT coalesce(string_agg(a.backend_type||' '||l.mode||' '||a.state, ', '),'') FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid WHERE l.relation='databases.databases'::regclass AND l.granted`).Scan(&holders)
									t.Errorf("remote SQL ran under a local transaction: %v (holders: %s)", err, holders)
									return err
								}
								if actual == stage && !injected {
									injected = true
									if failure == "crash" {
										return databases.ErrInterrupted
									}
									return errors.New("response lost before read-back")
								}
								return nil
							}
							wait, err := w.s.Advance(t.Context(), operation)
							if !injected {
								t.Fatal("fault boundary was not reached")
							}
							if failure == "crash" {
								if !errors.Is(err, databases.ErrInterrupted) {
									t.Fatalf("crash result: %v", err)
								}
							} else {
								if err != nil || wait != time.Minute {
									t.Fatalf("lost response: %s %v", wait, err)
								}
								if w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='unknown'`, operation) != 1 {
									t.Fatal("lost result not unknown")
								}
							}
							if kind != "delete" {
								actual, _ := pendingPassword(t, w, operation)
								if !bytes.Equal(actual, envelope) {
									t.Fatal("retry regenerated pending password")
								}
							}
							// Reconstruct the service from persisted dependencies, with no
							// effect state carried over from the previous worker.
							restarted := *w.s
							restarted.AfterEffect = nil
							w.s = &restarted
							if wait > 0 {
								w.p.Clock.Advance(wait)
							}
							advanceDatabase(t, w, operation)
							o, err := w.s.GetOperation(t.Context(), w.admin, w.server, d.ID, operation, true)
							if err != nil || o.State != "succeeded" {
								t.Fatalf("resume state=%s phase=%s error=%v", o.State, o.Phase, err)
							}
							if kind != "delete" {
								if !intended.Equal(currentPassword(t, w, d.ID)) {
									t.Fatal("resume committed another password")
								}
								dropDatabase(t, w, d)
							} else if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1`, d.ID) != 0 {
								t.Fatal("delete resume retained row")
							}
						})
					}
				}
			}
			t.Run("collision-and-proven-cleanup", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "collision")
				sagaSQL(t, root, "CREATE DATABASE `"+d.Schema+"`")
				advanceDatabase(t, w, *d.CurrentOperationID)
				if w.operation(d).State != "failed" || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 1 {
					t.Fatal("pre-existing schema was adopted/deleted")
				}
				dropDatabase(t, w, d)
				sagaSQL(t, root, "DROP DATABASE `"+d.Schema+"`")
				d = w.reserve(h, "collision")
				w.s.AfterEffect = func(_ context.Context, stage string) error {
					if stage == "connections" {
						sagaSQL(t, root, "CREATE DATABASE `"+d.Schema+"`")
					}
					return nil
				}
				advanceDatabase(t, w, *d.CurrentOperationID)
				w.s.AfterEffect = nil
				if w.operation(d).State != "failed" || sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 1 {
					t.Fatal("cleanup did not distinguish recorded user from foreign schema")
				}
				dropDatabase(t, w, d)
				sagaSQL(t, root, "DROP DATABASE `"+d.Schema+"`")
			})
			for _, stage := range []string{"create_user", "create_schema"} {
				t.Run("delete-supersedes-unknown-"+stage, func(t *testing.T) {
					w.t = t
					d := w.reserve(h, "supersede")
					w.s.AfterEffect = func(_ context.Context, actual string) error {
						if actual == stage {
							return errors.New("lost response")
						}
						return nil
					}
					defer func() { w.s.AfterEffect = nil }()
					if wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); err != nil || wait != time.Minute {
						t.Fatalf("create lost result: %s %v", wait, err)
					}
					w.s.AfterEffect = nil
					dropDatabase(t, w, d)
					if sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 0 {
						t.Fatal("superseded unknown create leaked owned SQL objects")
					}
				})
			}
			t.Run("session-lock-fences-concurrent-workers", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "exclusive")
				entered, release := make(chan struct{}), make(chan struct{})
				w.s.AfterEffect = func(ctx context.Context, stage string) error {
					if stage == "create_user" {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
				defer func() { w.s.AfterEffect = nil }()
				done := make(chan error, 1)
				go func() { _, err := w.s.Advance(t.Context(), *d.CurrentOperationID); done <- err }()
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("first worker exited before barrier: %v", err)
				}
				wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID)
				close(release)
				if first := <-done; first != nil {
					t.Fatal(first)
				}
				if err != nil || wait != time.Minute {
					t.Fatal("second worker did not yield to session lock")
				}
				w.s.AfterEffect = nil
				if w.count(`SELECT attempt FROM databases.operations WHERE id=$1`, *d.CurrentOperationID) != 1 {
					t.Fatal("second worker performed an effect")
				}
				dropDatabase(t, w, d)
			})
			t.Run("pinned-admin-pair", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "pinned")
				sagaSQL(t, root, "CREATE USER 'replacement_admin'@'%' IDENTIFIED BY 'Abcd1234Abcd1234Abcd1234Abcd1234'")
				sagaSQL(t, root, "GRANT ALL PRIVILEGES ON *.* TO 'replacement_admin'@'%' WITH GRANT OPTION")
				updated := in
				updated.AdminUser = "replacement_admin"
				updated.Password = secret.New("Abcd1234Abcd1234Abcd1234Abcd1234")
				if _, err := w.s.SaveHost(t.Context(), w.admin, h.ID, updated); err != nil {
					t.Fatal(err)
				}
				sagaSQL(t, root, "DROP USER 'replacement_admin'@'%'")
				advanceDatabase(t, w, *d.CurrentOperationID)
				if w.operation(d).State != "succeeded" {
					t.Fatal("saga used current credentials instead of its pinned pair")
				}
				dropDatabase(t, w, d)
				h, err = w.s.SaveHost(t.Context(), w.admin, h.ID, in)
				if err != nil {
					t.Fatal(err)
				}
			})
			if engine == "mysql-current" {
				t.Run("credentials-keep-admitted-transport", func(t *testing.T) {
					w.t = t
					d := w.reserve(h, "transport")
					plain := in
					plain.TLSMode = "disabled"
					plain.CAPEM = nil
					plain.Password = credential.Password
					if _, err := w.s.SaveHost(t.Context(), w.admin, h.ID, plain); err != nil {
						t.Fatal(err)
					}
					checkTLS := func(expected int) func(context.Context, string) error {
						return func(_ context.Context, _ string) error {
							n := sagaCount(t, root, `SELECT count(*) FROM performance_schema.threads WHERE PROCESSLIST_USER='root' AND PROCESSLIST_ID<>CONNECTION_ID() AND CONNECTION_TYPE='SSL/TLS'`)
							if n != expected {
								t.Errorf("credential used a transport it was not admitted for: TLS sessions=%d want=%d", n, expected)
							}
							return nil
						}
					}
					defer func() { w.s.AfterEffect = nil }()
					// An old operation still uses verified TLS and the original CA,
					// although a newly supplied credential admitted plaintext later.
					w.s.AfterEffect = checkTLS(1)
					advanceDatabase(t, w, *d.CurrentOperationID)
					if w.operation(d).State != "succeeded" {
						t.Fatal("operation lost its pinned TLS/CA binding")
					}
					w.s.AfterEffect = checkTLS(0)
					rotation, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
					if err != nil {
						t.Fatal(err)
					}
					advanceDatabase(t, w, rotation.ID)
					// A successful rotation adopts the new credential's admitted
					// connection for later cleanup; changing the host again cannot
					// repurpose the retained cleanup credential.
					w.s.AfterEffect = nil
					h, err = w.s.SaveHost(t.Context(), w.admin, h.ID, in)
					if err != nil {
						t.Fatal(err)
					}
					w.s.AfterEffect = checkTLS(0)
					dropDatabase(t, w, d)
					w.s.AfterEffect = nil
				})
			}
			t.Run("lost-panel-lock-fences-stale-create-and-delete", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "fenced")
				entered, release := make(chan struct{}), make(chan struct{})
				w.s.AfterEffect = func(ctx context.Context, stage string) error {
					if stage == "create_user" {
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
				defer func() { w.s.AfterEffect = nil }()
				done := make(chan error, 1)
				go func() { _, err := w.s.Advance(t.Context(), *d.CurrentOperationID); done <- err }()
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("worker failed before SQL barrier: %v", err)
				}
				// Capture and terminate the backend holding this database's
				// advisory lock by its exact PID inside our isolated fixture.
				var pid int32
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT pid FROM pg_locks WHERE locktype='advisory' AND granted AND objsubid=1
 AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND ((classid::bigint<<32)|objid::bigint)=hashtextextended($1,7099)`, d.ID).Scan(&pid); err != nil {
					close(release)
					<-done
					t.Fatal(err)
				}
				var stopped bool
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT pg_terminate_backend($1,5000)`, pid).Scan(&stopped); err != nil || !stopped {
					close(release)
					<-done
					t.Fatalf("failed to stop owned lock backend: %v", err)
				}
				// A fresh panel claim succeeds, but the old external SQL session
				// still owns GET_LOCK: the replacement must remain unknown.
				wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID)
				if err != nil || wait != 2*time.Minute {
					close(release)
					<-done
					t.Fatalf("external session was not fenced: %s %v", wait, err)
				}
				deletion, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
				if err != nil {
					close(release)
					<-done
					t.Fatal(err)
				}
				wait, err = w.s.Advance(t.Context(), deletion.ID)
				close(release)
				if first := <-done; first != nil {
					t.Fatal(first)
				}
				w.s.AfterEffect = nil
				if err != nil || wait != time.Minute {
					t.Fatal("delete overtook an external SQL session")
				}
				if w.operation(d).State != "canceled" || w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND current_operation_id=$2 AND state='deleting'`, d.ID, deletion.ID) != 1 {
					t.Fatal("stale worker overwrote a superseding delete")
				}
				w.p.Clock.Advance(wait)
				advanceDatabase(t, w, deletion.ID)
				if sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 0 || w.count(`SELECT count(*) FROM databases.databases WHERE id=$1`, d.ID) != 0 {
					t.Fatal("fenced deletion leaked an SQL object or reservation")
				}
			})
			t.Run("host-down-orphan-recovery", func(t *testing.T) {
				w.t = t
				d := readyDatabase(t, w, h, "orphan")
				old := currentPassword(t, w, d.ID)
				o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
				if err != nil {
					t.Fatal(err)
				}
				protection := client.Protection
				client.Protection = func(context.Context) (databases.Protection, error) {
					return databases.Protection{}, errors.New("host unavailable")
				}
				wait, err := w.s.Advance(t.Context(), o.ID)
				if err != nil || wait != time.Minute {
					t.Fatal("rotation did not retry")
				}
				client.Protection = protection
				oldConn, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: old})
				if err != nil {
					t.Fatal(err)
				}
				if err := oldConn.PingContext(t.Context()); err != nil {
					t.Fatal("failed rotation invalidated old password")
				}
				_ = oldConn.Close()
				client.Protection = func(context.Context) (databases.Protection, error) {
					return databases.Protection{}, errors.New("host unavailable")
				}
				command := beginDatabaseServerDeletion(t, w)
				var drop string
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT current_operation_id FROM databases.databases WHERE id=$1`, d.ID).Scan(&drop); err != nil {
					t.Fatal(err)
				}
				if wait, err := w.s.Advance(t.Context(), drop); err != nil || wait != time.Minute {
					t.Fatalf("unreachable drop: %s %v", wait, err)
				}
				finishDatabaseServerDeletion(t, w, command)
				if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND state='orphaned' AND server_id IS NULL AND cleanup_attempts=1 AND error_type='urn:halvo:problem:database_cleanup_failed'`, d.ID) != 1 {
					t.Fatal("unreachable server deletion lost cleanup state")
				}
				client.Protection = protection
				w.p.Clock.Advance(time.Minute)
				if err := w.s.Sweep(t.Context()); err != nil {
					t.Fatal(err)
				}
				var cleanup string
				if err := w.p.Pool.QueryRow(t.Context(), `SELECT current_operation_id FROM databases.databases WHERE id=$1`, d.ID).Scan(&cleanup); err != nil {
					t.Fatal(err)
				}
				advanceDatabase(t, w, cleanup)
				if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1`, d.ID) != 0 || sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 {
					t.Fatal("orphan retry did not remove owned objects")
				}
			})
			if engine == "mariadb" {
				n := sagaCount(t, root, `SELECT count(*) FROM mysql.general_log WHERE command_type='Query' AND argument LIKE '%partial%revokes%' AND argument NOT LIKE 'SELECT count(*) FROM mysql.general_log%'`)
				if n != 0 {
					t.Fatal("MariaDB received partial_revokes query")
				}
				sagaSQL(t, root, "SET GLOBAL general_log=OFF")
			}
			w.t = t
			if err := w.s.DeleteHost(t.Context(), w.admin, h.ID); err != nil {
				t.Fatal(err)
			}
			// The production deletion removed the server; the next engine's
			// independent scenario receives a fresh server fixture.
			w.server, _ = w.p.CreateServer(w.p.Login(w.adminUser), w.node, w.owner.UserID)
			w.exec(`UPDATE servers.servers SET database_limit=100,provisioning='ready',install_state='skipped' WHERE id=$1`, w.server)
			t.Logf("%s: full saga, grant isolation and all crash/lost-response boundaries verified", engine)
		})
	}
}

func TestRealSagaValidIdentifiers(t *testing.T) {
	// Execute accepted name/remote boundaries against the same real-engine
	// fixtures. This complements the direct fuzz command, not a fake SQL parser.
	w := databaseSetup(t)
	for _, engine := range []string{"mysql-current", "mysql-legacy", "mariadb"} {
		t.Run(engine, func(t *testing.T) {
			w.t = t
			client, in, c := databases.FixtureEngineForTest(t, engine)
			w.s.Client = client
			w.s.TestConnection = nil
			in.Name = "Identifiers " + engine
			in.Password = c.Password
			h, err := w.s.SaveHost(t.Context(), w.admin, "", in)
			if err != nil {
				t.Fatal(err)
			}
			for i, name := range []string{"a", "_", strings.Repeat("a", 48), "0_9_a"} {
				t.Run(fmt.Sprint(i), func(t *testing.T) { w.t = t; d := readyDatabase(t, w, h, name); dropDatabase(t, w, d) })
			}
			if err := w.s.DeleteHost(t.Context(), w.admin, h.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

//go:build halvo_dbhost

package databases_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestRealSagaReviewRegressions(t *testing.T) {
	w := databaseSetup(t)
	for _, engine := range []string{"mysql-current", "mysql-legacy", "mariadb"} {
		t.Run(engine, func(t *testing.T) {
			w.t = t
			client, in, credential := databases.FixtureEngineForTest(t, engine)
			w.s.Client, w.s.TestConnection = client, nil
			in.Name = "Review " + engine
			in.AdminUser, in.Password = credential.User, credential.Password
			h, err := w.s.SaveHost(t.Context(), w.admin, "", in)
			if err != nil {
				t.Fatal(err)
			}
			root, err := client.Open(t.Context(), in, credential)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			remotes := []string{"203.0.113.7", "203.0.113.0/255.255.255.0", "2001:0DB8:0:0::A"}
			if engine == "mysql-current" {
				remotes = append(remotes, "203.0.113.0/24")
			}
			// D76: IPv6 account hosts are stored in RFC 5952 form.
			canonical := map[string]string{"2001:0DB8:0:0::A": "2001:db8::a"}
			for i, remote := range remotes {
				t.Run(fmt.Sprintf("restricted-%d", i), func(t *testing.T) {
					w.t = t
					d, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: "restricted", Remote: remote}, true)
					if err != nil {
						t.Fatal(err)
					}
					_, pending := pendingPassword(t, w, *d.CurrentOperationID)
					w.s.AfterEffect = func(_ context.Context, stage string) error {
						if stage == "create_user" {
							return errors.New("lost password response")
						}
						return nil
					}
					if wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); err != nil || wait != time.Minute {
						t.Fatalf("lost create: %s %v", wait, err)
					}
					confirmed := false
					w.s.AfterEffect = func(_ context.Context, stage string) error {
						confirmed = confirmed || stage == "confirm_password"
						if stage == "confirm_password" {
							if i%2 == 0 {
								return databases.ErrInterrupted
							}
							return errors.New("lost confirmation response")
						}
						return nil
					}
					w.p.Clock.Advance(time.Minute)
					wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID)
					if i%2 == 0 {
						if !errors.Is(err, databases.ErrInterrupted) {
							t.Fatalf("confirmation crash not injected: %v", err)
						}
					} else if err != nil || wait != 2*time.Minute {
						t.Fatalf("lost confirmation: %s %v", wait, err)
					}
					w.s.AfterEffect = nil
					w.p.Clock.Advance(wait)
					advanceDatabase(t, w, *d.CurrentOperationID)
					w.s.AfterEffect = nil
					if !confirmed || !currentPassword(t, w, d.ID).Equal(pending) || d.Remote != cmp.Or(canonical[remote], remote) || sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=? AND Host=?`, d.Username, d.Remote) != 1 {
						t.Fatal("restricted create did not confirm the original password with ALTER")
					}
					o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
					if err != nil {
						t.Fatal(err)
					}
					_, next := pendingPassword(t, w, o.ID)
					advanceDatabase(t, w, o.ID)
					if !currentPassword(t, w, d.ID).Equal(next) {
						t.Fatal("restricted rotation lost password")
					}
					dropDatabase(t, w, d)
					// Superseding delete needs neither pending secret nor tenant login.
					d, err = w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: "restricted", Remote: remote}, true)
					if err != nil {
						t.Fatal(err)
					}
					w.s.AfterEffect = func(_ context.Context, stage string) error {
						if stage == "create_user" {
							return databases.ErrInterrupted
						}
						return nil
					}
					_, err = w.s.Advance(t.Context(), *d.CurrentOperationID)
					w.s.AfterEffect = nil
					if !errors.Is(err, databases.ErrInterrupted) {
						t.Fatal("create cut not reached")
					}
					w.exec(`UPDATE databases.operations SET state='unknown' WHERE id=$1`, *d.CurrentOperationID)
					dropDatabase(t, w, d)
					if sagaCount(t, root, `SELECT count(*) FROM mysql.user WHERE User=?`, d.Username) != 0 {
						t.Fatal("superseded restricted account leaked")
					}
				})
			}
			t.Run("four-concurrent-operations", func(t *testing.T) {
				w.t = t
				var ds []databases.Database
				for i := range 4 {
					ds = append(ds, w.reserve(h, fmt.Sprintf("parallel%d", i)))
				}
				entered, release := make(chan struct{}, 4), make(chan struct{})
				w.s.AfterEffect = func(ctx context.Context, stage string) error {
					if stage == "create_user" {
						entered <- struct{}{}
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
				type result struct {
					wait time.Duration
					err  error
				}
				done := make(chan result, 4)
				for _, d := range ds {
					go func() { wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); done <- result{wait, err} }()
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				arrived := 0
				for arrived < 4 {
					select {
					case <-entered:
						arrived++
					case <-ctx.Done():
						arrived = -1
					}
					if arrived < 0 {
						break
					}
				}
				cancel()
				close(release)
				for range 4 {
					r := <-done
					if r.err != nil || r.wait != 0 {
						t.Errorf("parallel operation: %s %v", r.wait, r.err)
					}
				}
				w.s.AfterEffect = nil
				if arrived != 4 {
					t.Fatal("four root connections did not reach the barrier")
				}
				for _, d := range ds {
					if w.operation(d).State != "succeeded" {
						t.Fatal("parallel create stalled")
					}
					dropDatabase(t, w, d)
				}
			})
			t.Run("rotate-adopts-password-and-kills-sessions", func(t *testing.T) {
				w.t = t
				d := readyDatabase(t, w, h, "live")
				user, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: currentPassword(t, w, d.ID)})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = user.Close() }()
				session, err := user.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = session.Close() }()
				sagaSQL(t, root, "CREATE TABLE `"+d.Schema+"`.`held` (id int)")
				if _, err := session.ExecContext(t.Context(), "START TRANSACTION"); err != nil {
					t.Fatal(err)
				}
				if _, err := session.ExecContext(t.Context(), "SELECT * FROM `"+d.Schema+"`.`held`"); err != nil {
					t.Fatal(err)
				}
				// An unexpected global grant makes verification fail after ALTER.
				sagaSQL(t, root, "GRANT SELECT ON mysql.* TO '"+d.Username+"'@'%'")
				o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
				if err != nil {
					t.Fatal(err)
				}
				_, pending := pendingPassword(t, w, o.ID)
				advanceDatabase(t, w, o.ID)
				if session.PingContext(t.Context()) == nil {
					t.Fatal("rotation left the existing tenant session alive")
				}
				if w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='failed' AND pending_password IS NULL`, o.ID) != 1 || !currentPassword(t, w, d.ID).Equal(pending) {
					t.Fatal("confirmed rotation left a busy database or lost its live password")
				}
				fresh, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: pending})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = fresh.Close() }()
				live, err := fresh.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = live.Close() }()
				if _, err := live.ExecContext(t.Context(), "START TRANSACTION"); err != nil {
					t.Fatal(err)
				}
				if _, err := live.ExecContext(t.Context(), "SELECT * FROM `"+d.Schema+"`.`held`"); err != nil {
					t.Fatal(err)
				}
				dropDatabase(t, w, d)
				if live.PingContext(t.Context()) == nil || sagaCount(t, root, `SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME=?`, d.Schema) != 0 {
					t.Fatal("delete left sessions or schema alive")
				}
			})
			// MariaDB lists a killed session while it rolls back its transaction.
			// A rotation and a deletion wait for it. MySQL takes the session off
			// the list before that, so this cannot hold it there.
			//
			// Task: TASK-0780 AC-01, AC-02
			if engine == "mariadb" {
				t.Run("killed-session-stays-listed", func(t *testing.T) {
					w.t = t
					d := readyDatabase(t, w, h, "rollback")
					sagaSQL(t, root, "CREATE TABLE `"+d.Schema+"`.`big` (id int AUTO_INCREMENT PRIMARY KEY, v char(100))")
					for _, kind := range []string{"rotate", "delete"} {
						user, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: currentPassword(t, w, d.ID)})
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = user.Close() }()
						session, err := user.Conn(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = session.Close() }()
						statements := []string{"START TRANSACTION", "INSERT INTO `" + d.Schema + "`.`big` (v) VALUES ('x')"}
						for range 16 {
							statements = append(statements, "INSERT INTO `"+d.Schema+"`.`big` (v) SELECT v FROM `"+d.Schema+"`.`big`")
						}
						for _, q := range statements {
							if _, err := session.ExecContext(t.Context(), q); err != nil {
								t.Fatal(err)
							}
						}
						o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, kind, true)
						if err != nil {
							t.Fatal(err)
						}
						start := time.Now()
						advanceDatabase(t, w, o.ID)
						t.Logf("%s with a rollback: %s", kind, time.Since(start))
						if session.PingContext(t.Context()) == nil {
							t.Fatalf("%s left the session of the tenant alive", kind)
						}
					}
				})
			}
			w.t = t
			if engine == "mysql-current" {
				// Re-check N1 (D70/D76): with an escaped grant written under
				// partial_revokes=OFF, switching the engine to ON must not be
				// acknowledged by a host re-save; otherwise the tenant loses its
				// own schema and a rotation settles as a permanent conflict.
				t.Run("grant-escape-change-refused-while-in-use", func(t *testing.T) {
					w.t = t
					d := readyDatabase(t, w, h, "escmode")
					tenantCreate := func(password secret.Secret, table string) error {
						user, err := client.Open(t.Context(), in, databases.Credential{User: d.Username, Password: password})
						if err != nil {
							return err
						}
						defer func() { _ = user.Close() }()
						_, err = user.ExecContext(t.Context(), "CREATE TABLE `"+d.Schema+"`.`"+table+"` (id int)")
						return err
					}
					if err := tenantCreate(currentPassword(t, w, d.ID), "before"); err != nil {
						t.Fatal(err)
					}
					sagaSQL(t, root, "SET GLOBAL partial_revokes=ON")
					reverted := false
					defer func() {
						if !reverted {
							sagaSQL(t, root, "SET GLOBAL partial_revokes=OFF")
						}
					}()
					_, err := w.s.SaveHost(t.Context(), w.admin, h.ID, in)
					code(t, err, apierrors.DatabaseHostInUse)
					saved, err := w.s.GetHost(t.Context(), w.admin, h.ID)
					if err != nil || saved.GrantEscape != "escaped" || saved.Revision != h.Revision {
						t.Fatalf("host re-save acknowledged the new grant mode: %+v %v", saved.Fingerprint, err)
					}
					o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "rotate", true)
					if err != nil {
						t.Fatal(err)
					}
					_, next := pendingPassword(t, w, o.ID)
					wait, err := w.s.Advance(t.Context(), o.ID)
					if err != nil || wait != time.Minute {
						t.Fatalf("rotation under a changed grant mode: %s %v", wait, err)
					}
					if w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='unknown' AND error_type='urn:halvo:problem:database_host_changed' AND pending_password IS NOT NULL`, o.ID) != 1 {
						t.Fatal("changed grant mode did not keep the rotation retryable")
					}
					sagaSQL(t, root, "SET GLOBAL partial_revokes=OFF")
					reverted = true
					w.p.Clock.Advance(wait)
					advanceDatabase(t, w, o.ID)
					if w.operation(d).State != "succeeded" || !currentPassword(t, w, d.ID).Equal(next) {
						t.Fatal("rotation did not complete after the grant mode was restored")
					}
					if err := tenantCreate(next, "after"); err != nil {
						t.Fatalf("tenant lost access to its own schema: %v", err)
					}
					dropDatabase(t, w, d)
				})
				w.t = t
			}
			t.Run("compatibility-fence-and-engine-only-cleanup", func(t *testing.T) {
				w.t = t
				d := w.reserve(h, "patch")
				w.exec(`UPDATE databases.operations SET version=$2 WHERE id=$1`, *d.CurrentOperationID, h.Version+"-repack")
				advanceDatabase(t, w, *d.CurrentOperationID)
				dropDatabase(t, w, d)
				if engine == "mysql-current" {
					d = w.reserve(h, "grantmode")
					sagaSQL(t, root, "SET GLOBAL partial_revokes=ON")
					if wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); err != nil || wait != time.Minute {
						t.Fatalf("grant mode fence: %s %v", wait, err)
					}
					// D76: the re-save cannot acknowledge the new mode while the
					// host has databases; the create retries until it reverts.
					_, err := w.s.SaveHost(t.Context(), w.admin, h.ID, in)
					code(t, err, apierrors.DatabaseHostInUse)
					sagaSQL(t, root, "SET GLOBAL partial_revokes=OFF")
					w.p.Clock.Advance(time.Minute)
					advanceDatabase(t, w, *d.CurrentOperationID)
					dropDatabase(t, w, d)
				}
				d = w.reserve(h, "minor")
				w.exec(`UPDATE databases.hosts SET version='99.0.0' WHERE id=$1`, h.ID)
				w.exec(`UPDATE databases.operations SET version='99.0' WHERE id=$1`, *d.CurrentOperationID)
				if wait, err := w.s.Advance(t.Context(), *d.CurrentOperationID); err != nil || wait != time.Minute {
					t.Fatalf("minor fence: %s %v", wait, err)
				}
				if w.count(`SELECT count(*) FROM databases.operations WHERE id=$1 AND state='unknown' AND error_type='urn:halvo:problem:database_host_changed' AND pending_password IS NOT NULL`, *d.CurrentOperationID) != 1 {
					t.Fatal("minor change became terminal")
				}
				var err error
				h, err = w.s.SaveHost(t.Context(), w.admin, h.ID, in)
				if err != nil {
					t.Fatal(err)
				}
				w.p.Clock.Advance(time.Minute)
				advanceDatabase(t, w, *d.CurrentOperationID)
				if engine == "mysql-current" {
					sagaSQL(t, root, "SET GLOBAL partial_revokes=ON")
				}
				o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
				if err != nil {
					t.Fatal(err)
				}
				w.exec(`UPDATE databases.operations SET version='99.0',grant_escape='literal' WHERE id=$1`, o.ID)
				advanceDatabase(t, w, o.ID)
				if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1`, d.ID) != 0 {
					t.Fatal("cleanup was fenced by version/grant mode")
				}
				if engine == "mysql-current" {
					sagaSQL(t, root, "SET GLOBAL partial_revokes=OFF")
				}
			})
			t.Run("bounded-metadata-lock", func(t *testing.T) {
				w.t = t
				d := readyDatabase(t, w, h, "metadata")
				sagaSQL(t, root, "CREATE TABLE `"+d.Schema+"`.`held` (id int)")
				tx, err := root.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				rows, err := tx.QueryContext(t.Context(), "SELECT * FROM `"+d.Schema+"`.`held`")
				if err != nil {
					t.Fatal(err)
				}
				_ = rows.Close()
				o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				wait, err := w.s.Advance(t.Context(), o.ID)
				if err != nil || wait != time.Minute || time.Since(start) > 25*time.Second {
					t.Fatalf("metadata lock was not bounded: wait=%s elapsed=%s err=%v", wait, time.Since(start), err)
				}
				var free int
				if err := tx.QueryRowContext(t.Context(), "SELECT IS_FREE_LOCK(?)", "halvo-database/"+d.ID).Scan(&free); err != nil || free != 1 {
					t.Fatalf("DDL session retained GET_LOCK after timeout: %d %v", free, err)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				w.p.Clock.Advance(wait)
				advanceDatabase(t, w, o.ID)
			})
			if err := w.s.DeleteHost(t.Context(), w.admin, h.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

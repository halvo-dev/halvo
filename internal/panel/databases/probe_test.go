package databases

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

type probeFixture struct {
	version, comment, setting string
	absent                    bool
	fail                      string
	grants                    []string
	queries                   []string
	connections               int
}
type fakeConnector struct{ f *probeFixture }

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) {
	c.f.connections++
	if c.f.fail == "connect" {
		return nil, fmt.Errorf("%w: enumerate local interfaces: private-password", safehttp.ErrBlockedAddress)
	}
	return &fakeConn{c.f}, nil
}
func (c fakeConnector) Driver() driver.Driver { return fakeDriver(c) }

type fakeDriver struct{ f *probeFixture }

func (d fakeDriver) Open(string) (driver.Conn, error) {
	return fakeConnector(d).Connect(context.Background())
}

type fakeConn struct{ f *probeFixture }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected prepare") }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unexpected transaction") }
func (c *fakeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.f.queries = append(c.f.queries, q)
	if c.f.fail == q {
		return nil, errors.New("private-password remote query error")
	}
	switch q {
	case "SELECT VERSION(), @@version_comment":
		return &fakeRows{columns: []string{"version", "comment"}, values: [][]driver.Value{{c.f.version, c.f.comment}}}, nil
	case `SHOW GLOBAL VARIABLES LIKE 'partial\_revokes'`:
		r := &fakeRows{columns: []string{"name", "value"}}
		if !c.f.absent {
			r.values = [][]driver.Value{{"partial_revokes", c.f.setting}}
		}
		return r, nil
	case "SHOW GRANTS":
		r := &fakeRows{columns: []string{"grant"}}
		for _, g := range c.f.grants {
			r.values = append(r.values, []driver.Value{g})
		}
		return r, nil
	default:
		return nil, fmt.Errorf("unexpected query")
	}
}

type fakeRows struct {
	columns []string
	values  [][]driver.Value
}

func (r *fakeRows) Columns() []string { return r.columns }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dst []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	copy(dst, r.values[0])
	r.values = r.values[1:]
	return nil
}

func assertCode(t *testing.T, err error, code apierrors.Code) {
	t.Helper()
	var p *problem.Error
	if !errors.As(err, &p) || p.Code != code {
		t.Fatalf("error=%v, want %s", err, code)
	}
	if strings.Contains(fmt.Sprint(err), "private-password") {
		t.Fatal("remote error leaked")
	}
}

func TestProbeD51(t *testing.T) {
	for _, tc := range []struct {
		name, version, comment, value, fail, want string
		absent                                    bool
		code                                      apierrors.Code
	}{
		{name: "mariadb", version: "10.11.19-MariaDB", want: "escaped"},
		{name: "mariadb-comment", version: "10.6.24", comment: "MariaDB Server", want: "escaped"},
		{name: "mariadb-compatibility-prefix", version: "5.5.5-10.11.19-MariaDB", want: "escaped"},
		{name: "mysql-on", version: "8.0.46", value: "ON", want: "literal"},
		{name: "mysql-off", version: "8.0.46", value: "OFF", want: "escaped"},
		{name: "mysql-absent-legacy", version: "8.0.15", absent: true, want: "escaped"},
		{name: "mysql-absent-8016", version: "8.0.16", absent: true, code: apierrors.DatabaseHostUnsupported},
		{name: "mysql-absent-modern", version: "8.0.36", absent: true, code: apierrors.DatabaseHostUnsupported},
		{name: "mysql-unexpected-value", version: "8.0.46", value: "unknown", code: apierrors.DatabaseHostUnsupported},
		{name: "mysql-old", version: "5.7.44", code: apierrors.DatabaseHostUnsupported},
		{name: "mysql-pre-ga", version: "8.0.10", code: apierrors.DatabaseHostUnsupported},
		{name: "mariadb-old", version: "10.5.30-MariaDB", code: apierrors.DatabaseHostUnsupported},
		{name: "invalid-version", version: "not-a-version", code: apierrors.DatabaseHostUnsupported},
		{name: "version-error", version: "8.0.46", fail: "SELECT VERSION(), @@version_comment", code: apierrors.DatabaseHostUnreachable},
		{name: "query-error", version: "8.0.46", fail: `SHOW GLOBAL VARIABLES LIKE 'partial\_revokes'`, code: apierrors.DatabaseHostUnreachable},
		{name: "grants-error", version: "8.0.46", value: "OFF", fail: "SHOW GRANTS", code: apierrors.DatabaseHostUnreachable},
		{name: "connection-error-including-interface-enumeration", fail: "connect", code: apierrors.DatabaseHostUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &probeFixture{version: tc.version, comment: tc.comment, setting: tc.value, fail: tc.fail, absent: tc.absent, grants: []string{"GRANT ALL PRIVILEGES ON *.* TO `root`@`%` WITH GRANT OPTION"}}
			conn := sql.OpenDB(fakeConnector{f})
			conn.SetMaxIdleConns(0)
			defer func() { _ = conn.Close() }()
			got, err := Probe(t.Context(), conn)
			if tc.code != "" {
				assertCode(t, err, tc.code)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.GrantEscape != tc.want {
				t.Fatalf("fingerprint=%+v", got)
			}
			if f.connections != 1 {
				t.Fatalf("probe switched physical sessions: %d connections", f.connections)
			}
			if strings.Contains(tc.name, "mariadb") {
				for _, q := range f.queries {
					if strings.Contains(q, "partial") {
						t.Fatal("MariaDB queried MySQL variable")
					}
				}
			}
		})
	}
}

func TestProbeRequiresAdminGrantOption(t *testing.T) {
	for _, grant := range []string{"GRANT USAGE ON *.* TO `root`@`%`", "GRANT ALL PRIVILEGES ON *.* TO `root`@`%`", "GRANT ALL PRIVILEGES ON `game`.* TO `root`@`%` WITH GRANT OPTION"} {
		f := &probeFixture{version: "10.11.19-MariaDB", grants: []string{grant}}
		conn := sql.OpenDB(fakeConnector{f})
		_, err := Probe(t.Context(), conn)
		_ = conn.Close()
		assertCode(t, err, apierrors.DatabaseHostUnreachable)
	}
}

func TestMySQLExpandedGlobalPrivileges(t *testing.T) {
	grant := "GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, REFERENCES, INDEX, ALTER, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, ALTER ROUTINE, CREATE USER, EVENT, TRIGGER ON *.* TO `root`@`%` WITH GRANT OPTION"
	if !globalAdminGrant(grant) {
		t.Fatal("MySQL expanded admin privileges refused")
	}
	for _, g := range []string{strings.ReplaceAll(grant, "CREATE USER, ", ""), strings.ReplaceAll(grant, "TRIGGER ", ""), strings.ReplaceAll(grant, "*.*", "`game`.*"), strings.TrimSuffix(grant, " WITH GRANT OPTION")} {
		if globalAdminGrant(g) {
			t.Fatal("incomplete privileges accepted")
		}
	}
}

func TestGrantSchemaAndFingerprint(t *testing.T) {
	f := Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}
	g, err := f.GrantSchema("sabcdefgh_name")
	if err != nil || g != "`sabcdefgh\\_name`" {
		t.Fatalf("grant=%s error=%v", g, err)
	}
	literal := f
	literal.GrantEscape = "literal"
	g, err = literal.GrantSchema("sabcdefgh_name")
	if err != nil || g != "`sabcdefgh_name`" {
		t.Fatalf("grant=%s error=%v", g, err)
	}
	for _, name := range []string{"", "a%", "a`", "a\\", "a-b", strings.Repeat("a", 65)} {
		if _, err := f.GrantSchema(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if err := CheckFingerprint(f, f); err != nil {
		t.Fatal(err)
	}
	assertCode(t, CheckFingerprint(f, literal), apierrors.DatabaseHostChanged)
}

// D76: the admin account must see and kill other sessions. MySQL spells the
// dynamic privilege CONNECTION_ADMIN, MariaDB CONNECTION ADMIN; SUPER works on
// both. A missing privilege is database_host_unsupported, not unreachable.
func TestProbeSessionControlPrivileges(t *testing.T) {
	admin := "GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, REFERENCES, INDEX, ALTER, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, ALTER ROUTINE, CREATE USER, EVENT, TRIGGER ON *.* TO `admin`@`%` WITH GRANT OPTION"
	withGlobal := func(privileges string) string {
		return strings.Replace(admin, " ON *.* ", ", "+privileges+" ON *.* ", 1)
	}
	for _, tc := range []struct {
		name, version string
		grants        []string
		code          apierrors.Code
	}{
		{name: "mysql-connection-admin", version: "8.0.46", grants: []string{withGlobal("PROCESS"), "GRANT CONNECTION_ADMIN ON *.* TO `admin`@`%`"}},
		{name: "mysql-super", version: "8.0.46", grants: []string{withGlobal("PROCESS, SUPER")}},
		{name: "mariadb-connection-admin", version: "10.11.19-MariaDB", grants: []string{withGlobal("PROCESS, CONNECTION ADMIN")}},
		{name: "mariadb-super", version: "10.11.19-MariaDB", grants: []string{withGlobal("PROCESS, SUPER")}},
		{name: "mysql-without-kill", version: "8.0.46", grants: []string{withGlobal("PROCESS")}, code: apierrors.DatabaseHostUnsupported},
		{name: "mariadb-without-kill", version: "10.11.19-MariaDB", grants: []string{withGlobal("PROCESS")}, code: apierrors.DatabaseHostUnsupported},
		{name: "mysql-without-process", version: "8.0.46", grants: []string{admin, "GRANT CONNECTION_ADMIN ON *.* TO `admin`@`%`"}, code: apierrors.DatabaseHostUnsupported},
		{name: "mariadb-without-process", version: "10.11.19-MariaDB", grants: []string{withGlobal("CONNECTION ADMIN")}, code: apierrors.DatabaseHostUnsupported},
		{name: "kill-on-schema-only", version: "10.11.19-MariaDB", grants: []string{withGlobal("PROCESS"), "GRANT ALL PRIVILEGES ON `game`.* TO `admin`@`%`"}, code: apierrors.DatabaseHostUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &probeFixture{version: tc.version, setting: "OFF", grants: tc.grants}
			conn := sql.OpenDB(fakeConnector{f})
			defer func() { _ = conn.Close() }()
			_, err := Probe(t.Context(), conn)
			if tc.code != "" {
				assertCode(t, err, tc.code)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

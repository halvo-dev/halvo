//go:build halvo_dbhost

package databases

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Test-only fixture exception SPEC-0007 D57. Never shipped or redistributed.
// linux/amd64 is explicit because 8.0.15 has no ARM image; the checked package
// license inventories under testdata describe this same platform.
const (
	mysqlCurrent = "mysql:8.0.46@sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b"
	mysqlLegacy  = "mysql:8.0.15@sha256:a7cf659a764732a27963429a87eccc8457e6d4af0ee9d5140a3b56e74986eed7"
	mariaCurrent = "mariadb:10.11.19-ubi9@sha256:172acae684beb30ef49e1f3e3cad6dfe989718791f3f0d8e67acdef1a0635cd1"
)

func fixtureEngine(t testing.TB, image string, tlsEnabled bool) (*Client, HostInput, Credential) {
	t.Helper()
	cert, key := certificate(t)
	req := testcontainers.ContainerRequest{Image: image, ImagePlatform: "linux/amd64", ExposedPorts: []string{"3306/tcp"}, Env: map[string]string{"MYSQL_ROOT_PASSWORD": "HalvoTestRootPassword32Characters", "MYSQL_ROOT_HOST": "%", "MARIADB_ROOT_PASSWORD": "HalvoTestRootPassword32Characters", "MARIADB_ROOT_HOST": "%"}, WaitingFor: wait.ForAll(wait.ForLog("ready for connections").WithOccurrence(2).WithStartupTimeout(3*time.Minute), wait.ForListeningPort("3306/tcp").WithStartupTimeout(3*time.Minute)).WithDeadline(3 * time.Minute)}
	if tlsEnabled {
		req.Files = []testcontainers.ContainerFile{
			{Reader: bytes.NewReader(cert), ContainerFilePath: "/tmp/halvo-ca.pem", FileMode: 0o644},
			{Reader: bytes.NewReader(cert), ContainerFilePath: "/tmp/halvo-cert.pem", FileMode: 0o644},
			{Reader: bytes.NewReader(key), ContainerFilePath: "/tmp/halvo-key.pem", FileMode: 0o644},
		}
		req.Cmd = []string{"--ssl-ca=/tmp/halvo-ca.pem", "--ssl-cert=/tmp/halvo-cert.pem", "--ssl-key=/tmp/halvo-key.pem"}
	} else {
		req.Cmd = []string{"--skip-ssl"}
	}
	// Publish only on loopback: the fixture root password is fixed and the
	// engine must not be reachable from the network (as paneltest PostgreSQL).
	// testcontainers fills in default bindings only for ports that have none.
	req.HostConfigModifier = func(hc *container.HostConfig) {
		if hc.PortBindings == nil {
			hc.PortBindings = network.PortMap{}
		}
		hc.PortBindings[network.MustParsePort("3306/tcp")] = []network.PortBinding{
			{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "0"},
		}
	}
	c, err := testcontainers.GenericContainer(t.Context(), testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	if c != nil {
		t.Cleanup(func() {
			if err := c.Terminate(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	port, err := c.MappedPort(t.Context(), "3306/tcp")
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseUint(port.Port(), 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	// The port is published on IPv4 loopback only. Use that literal rather than
	// c.Host()'s "localhost", which resolves to ::1 first: disabled-TLS mode
	// pins the first resolved address, and nothing listens on [::1].
	host := "127.0.0.1"
	client := &Client{Protection: func(context.Context) (Protection, error) {
		return Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("0.0.0.0:8443")}}, nil
	}}
	ca := string(cert)
	in := HostInput{Host: host, Port: uint16(n), AdminUser: "root", AllowPrivate: true, TLSMode: "verify_identity", CAPEM: &ca}
	credential := Credential{User: "root", Password: secret.New("HalvoTestRootPassword32Characters")}
	return client, in, credential
}

func execSQL(t *testing.T, conn *sql.DB, q string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := conn.ExecContext(ctx, q); err != nil {
		t.Fatalf("fixture statement failed: %v", err)
	}
}

func TestRealDatabaseHostEngines(t *testing.T) {
	for _, fixture := range []struct{ image, version, engine string }{{mysqlCurrent, "8.0.46", "mysql"}, {mysqlLegacy, "8.0.15", "mysql"}, {mariaCurrent, "10.11.19", "mariadb"}} {
		t.Run(fixture.engine+"-"+fixture.version, func(t *testing.T) {
			client, in, credential := fixtureEngine(t, fixture.image, true)
			f, err := client.Test(t.Context(), in, credential)
			if err != nil {
				t.Fatal(err)
			}
			if f.Engine != fixture.engine || !strings.HasPrefix(f.Version, fixture.version) || f.GrantEscape != "escaped" {
				t.Fatalf("fingerprint=%+v", f)
			}
			for _, mode := range []string{"verify_identity", "verify_ca", "required", "disabled"} {
				t.Run("tls-"+mode, func(t *testing.T) {
					h := in
					h.TLSMode = mode
					if mode == "required" || mode == "disabled" {
						h.CAPEM = nil
					}
					if _, err := client.Test(t.Context(), h, credential); err != nil {
						t.Fatal(err)
					}
					conn, err := client.Open(t.Context(), h, credential)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = conn.Close() }()
					var name, cipher string
					if err := conn.QueryRowContext(t.Context(), "SHOW STATUS LIKE 'Ssl_cipher'").Scan(&name, &cipher); err != nil {
						t.Fatal(err)
					}
					if (cipher == "") != (mode == "disabled") {
						t.Fatalf("mode=%s cipher=%s", mode, cipher)
					}
				})
			}
			bad := in
			bad.CAPEM = nil
			_, err = client.Test(t.Context(), bad, credential)
			assertCode(t, err, apierrors.DatabaseHostUnreachable)
			wrong := credential
			wrong.Password = secret.New("WrongPrivatePassword")
			_, err = client.Test(t.Context(), in, wrong)
			assertCode(t, err, apierrors.DatabaseHostUnreachable)
			root, err := client.Open(t.Context(), in, credential)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			isolation := func(t *testing.T, f Fingerprint) {
				execSQL(t, root, "CREATE DATABASE `sabcdefgh_name`")
				execSQL(t, root, "CREATE DATABASE `sabcdefghXname`")
				execSQL(t, root, "CREATE USER 'halvo_grant_probe'@'%' IDENTIFIED BY 'Abcd1234Abcd1234Abcd1234Abcd1234'")
				schema, err := f.GrantSchema("sabcdefgh_name")
				if err != nil {
					t.Fatal(err)
				}
				execSQL(t, root, "GRANT ALL PRIVILEGES ON "+schema+".* TO 'halvo_grant_probe'@'%'")
				user, err := client.Open(t.Context(), in, Credential{User: "halvo_grant_probe", Password: secret.New("Abcd1234Abcd1234Abcd1234Abcd1234")})
				if err != nil {
					t.Fatal(err)
				}
				execSQL(t, user, "CREATE TABLE `sabcdefgh_name`.`allowed` (id int)")
				for _, q := range []string{"CREATE TABLE `sabcdefghXname`.`denied` (id int)", "CREATE DATABASE `sabcdefghYname`", "SELECT * FROM `mysql`.`user`"} {
					if _, err := user.ExecContext(t.Context(), q); err == nil {
						t.Fatalf("neighbor/global privilege leaked: %s", q)
					}
				}
				_ = user.Close()
				execSQL(t, root, "DROP USER 'halvo_grant_probe'@'%'")
				execSQL(t, root, "DROP DATABASE `sabcdefgh_name`")
				execSQL(t, root, "DROP DATABASE `sabcdefghXname`")
			}
			t.Run("grant-isolation-off-or-absent", func(t *testing.T) { isolation(t, f) })
			if fixture.image == mysqlCurrent {
				execSQL(t, root, "SET GLOBAL partial_revokes=ON")
				on, err := client.Test(t.Context(), in, credential)
				if err != nil {
					t.Fatal(err)
				}
				if on.GrantEscape != "literal" {
					t.Fatalf("ON fingerprint=%+v", on)
				}
				t.Run("grant-isolation-on", func(t *testing.T) { isolation(t, on) })
				execSQL(t, root, "SET GLOBAL partial_revokes=OFF")
			}
			t.Run("session-privileges", func(t *testing.T) { sessionPrivileges(t, client, in, root, f.Engine) })
			t.Logf("real engine %s: TLS modes, authentication and grant isolation verified", fmt.Sprint(f))
		})
	}
}

func TestRealDatabaseTLSNeverFallsBack(t *testing.T) {
	client, in, credential := fixtureEngine(t, mysqlCurrent, false)
	for _, mode := range []string{"required", "verify_ca", "verify_identity"} {
		in.TLSMode = mode
		_, err := client.Test(t.Context(), in, credential)
		assertCode(t, err, apierrors.DatabaseHostUnreachable)
	}
	in.TLSMode = "disabled"
	if _, err := client.Test(t.Context(), in, credential); err != nil {
		t.Fatal(err)
	}
}

// D76 on the pinned engines: the probe accepts CONNECTION_ADMIN (MySQL),
// CONNECTION ADMIN (MariaDB) or SUPER together with PROCESS, refuses an admin
// without them as database_host_unsupported, and every accepted grant really
// lets the admin find and kill another account's session.
func sessionPrivileges(t *testing.T, client *Client, in HostInput, root *sql.DB, engine string) {
	const password = "Abcd1234Abcd1234Abcd1234Abcd1234"
	adminPrivileges := "SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, REFERENCES, INDEX, ALTER, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, ALTER ROUTINE, CREATE USER, EVENT, TRIGGER"
	connectionAdmin := "CONNECTION_ADMIN"
	if engine == "mariadb" {
		connectionAdmin = "CONNECTION ADMIN"
	}
	execSQL(t, root, "CREATE USER 'halvo_session_tenant'@'%' IDENTIFIED BY '"+password+"'")
	defer execSQL(t, root, "DROP USER 'halvo_session_tenant'@'%'")
	for _, tc := range []struct {
		user, extra string
		accepted    bool
	}{
		{"halvo_probe_conn", "PROCESS, " + connectionAdmin, true},
		{"halvo_probe_super", "PROCESS, SUPER", true},
		{"halvo_probe_nokill", "PROCESS", false},
		{"halvo_probe_noproc", connectionAdmin, false},
	} {
		t.Run(tc.user, func(t *testing.T) {
			account := "'" + tc.user + "'@'%'"
			execSQL(t, root, "CREATE USER "+account+" IDENTIFIED BY '"+password+"'")
			defer execSQL(t, root, "DROP USER "+account)
			execSQL(t, root, "GRANT "+adminPrivileges+", "+tc.extra+" ON *.* TO "+account+" WITH GRANT OPTION")
			h := in
			h.AdminUser = tc.user
			credential := Credential{User: tc.user, Password: secret.New(password)}
			_, err := client.Test(t.Context(), h, credential)
			if !tc.accepted {
				assertCode(t, err, apierrors.DatabaseHostUnsupported)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tenant, err := client.Open(t.Context(), in, Credential{User: "halvo_session_tenant", Password: secret.New(password)})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tenant.Close() }()
			session, err := tenant.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = session.Close() }()
			var tenantID uint64
			if err := session.QueryRowContext(t.Context(), "SELECT CONNECTION_ID()").Scan(&tenantID); err != nil {
				t.Fatal(err)
			}
			admin, err := client.Open(t.Context(), h, credential)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = admin.Close() }()
			var id uint64
			if err := admin.QueryRowContext(t.Context(), `SELECT ID FROM information_schema.PROCESSLIST WHERE USER=?`, "halvo_session_tenant").Scan(&id); err != nil || id != tenantID {
				t.Fatalf("admin cannot see the tenant session: id=%d want=%d err=%v", id, tenantID, err)
			}
			execSQL(t, admin, "KILL CONNECTION "+strconv.FormatUint(id, 10))
			// The killed thread refuses its next command, whatever the timing of
			// the PROCESSLIST row's removal.
			if _, err := session.ExecContext(t.Context(), "SELECT 1"); err == nil {
				t.Fatal("tenant session survived KILL")
			}
		})
	}
}

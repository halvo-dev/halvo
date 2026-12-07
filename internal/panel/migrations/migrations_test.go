package migrations_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// m1Version is the last migration of M1.
const m1Version = 5

const (
	m1User   = "usr_01m834d12we2e8b2v8d8353hcz"
	m1Node   = "node_01m834d12we2e8b2v8d8353hcz"
	m1Server = "srv_01m834d12we2e8b2v8d8353hcz"
	m1Cmd    = "cmd_01m834d12we2e8b2v8d8353hcz"
	m1Late   = "srv_01m834d12we2e8b2v8d8353hda"
)

// AC-20: a database with M1 halvo-test-server servers migrates to an egg
// row with the test-server definition and egg_id references (expand/
// contract); those servers answer egg: halvo-test-server and still start
// and stop; a row written by M1 code after the migration still works.
// AC: SPEC-0002 AC-20
func TestMigrationFromM1(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, m1Version); err != nil {
		t.Fatal(err)
	}
	// The M1 data (as M1 code wrote it).
	m1 := `
INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
VALUES ('` + m1User + `', 'm1owner', 'm1owner@example.test', '$argon2id$v=19$m=65536,t=3,p=4$x$y', false, now());
INSERT INTO infra.nodes (id, name, public_url, enrollment_epoch, hello_session, created_at)
VALUES ('` + m1Node + `', 'm1node', 'http://127.0.0.1:18100', 0, 0, now());
INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation, provisioning,
                             runtime_state, observed_generation, last_command_id, created_at)
VALUES ('` + m1Server + `', 'm1', '` + m1Node + `', '` + m1User + `', 'halvo-test-server', 1024, 100, 2048, 1, 'ready', 'offline', 1, '` + m1Cmd + `', now());
INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at, completed_at)
VALUES ('` + m1Cmd + `', '` + m1Server + `', '` + m1Node + `', 'create', 1, 'succeeded', now() + interval '72 hours', now(), now());`
	if _, err := pool.Exec(ctx, m1); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	// The egg row holds exactly the test-server definition.
	var def []byte
	var version int64
	if err := pool.QueryRow(ctx, "SELECT definition, version FROM eggs.eggs WHERE id = $1", eggs.TestServerEggID).Scan(&def, &version); err != nil {
		t.Fatal(err)
	}
	stored, err := format.ParseCanonical(def)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := format.Canonical(stored)
	want, _ := format.Canonical(format.TestServer())
	if string(got) != string(want) || version != 1 || len(format.Validate(stored)) > 0 {
		t.Fatalf("migrated definition differs:\n%s\n%s", got, want)
	}
	var eggID, image, startup, state, value string
	var port int
	if err := pool.QueryRow(ctx, `SELECT s.egg_id, s.image_label, s.startup_label, s.container_port, s.install_state, v.value
		FROM servers.servers s JOIN servers.server_variables v ON v.server_id = s.id WHERE s.id = $1`, m1Server).
		Scan(&eggID, &image, &startup, &port, &state, &value); err != nil {
		t.Fatal(err)
	}
	if eggID != eggs.TestServerEggID || image != "Test server" || startup != "Default" || port != 25565 || state != "skipped" || value != "Halvo test server" {
		t.Fatalf("migrated server: %s %s %s %d %s %s", eggID, image, startup, port, state, value)
	}
	// Expand/contract: M1 code still writes servers without egg columns.
	if _, err := pool.Exec(ctx, `INSERT INTO servers.servers (id, name, node_id, owner_id, egg, memory_mib, cpu_percent, disk_mib, generation,
		provisioning, runtime_state, observed_generation, created_at)
		VALUES ('`+m1Late+`', 'late', '`+m1Node+`', '`+m1User+`', 'halvo-test-server', 512, 50, 1024, 1, 'ready', 'offline', 1, now())`); err != nil {
		t.Fatal(err)
	}

	// The migrated servers through the current panel: egg: halvo-test-server,
	// start and stop with the fake daemon, specs from the egg row.
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	admin := p.Login(p.CreateUser("admin", true))
	enr, err := p.App.Infra.IssueEnrollmentToken(ctx, m1Node)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := p.EnrollWith(enr.Token)
	if err != nil {
		t.Fatal(err)
	}
	d.MustHello(t)
	stream := d.Connect(t)
	defer stream.Close()
	if err := stream.Send(paneltest.Heartbeat()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !p.App.Registry.(*nodelink.MemRegistry).Connected(d.NodeID) { //nolint:forcetypeassert // the default registry
		if time.Now().After(deadline) {
			t.Fatal("stream not registered")
		}
		time.Sleep(5 * time.Millisecond) //nolint:forbidigo // waiting for the server goroutine
	}
	for _, id := range []string{m1Server, m1Late} {
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + id, Cookie: admin})
		var v struct {
			Server struct {
				Egg          string `json:"egg"`
				EggID        string `json:"egg_id"`
				InstallState string `json:"install_state"`
			} `json:"server"`
		}
		res.JSON(t, &v)
		if res.Status != http.StatusOK || v.Server.Egg != "halvo-test-server" || v.Server.EggID != eggs.TestServerEggID || v.Server.InstallState != "skipped" {
			t.Fatalf("%s after the migration: %d %s", id, res.Status, res.Body)
		}
		spec, err := d.Client().GetServer(ctx, &daemonv1.GetServerRequest{ServerId: id})
		if err != nil {
			t.Fatal(err)
		}
		s := spec.GetServer()
		if s.GetImage() != "halvo/test-server:m1" || !slices.Equal(s.GetStartupArgv(), []string{"/halvo-test-server"}) ||
			s.GetEnvironment()["HALVO_TEST_GREETING"] != "Halvo test server" || s.GetStarted() == nil || s.GetStop().GetStdinCommand() != "stop" {
			t.Fatalf("%s spec: %v", id, s)
		}
		for _, action := range []string{"start", "stop"} {
			res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + id + "/power", Cookie: admin,
				Body: map[string]string{"action": action}})
			if res.Status != http.StatusAccepted {
				t.Fatalf("%s %s: %d %s", id, action, res.Status, res.Body)
			}
			var q struct {
				CommandID string `json:"command_id"`
			}
			res.JSON(t, &q)
			if _, err := p.App.Servers.Deliver(ctx, q.CommandID); err != nil {
				t.Fatal(err)
			}
			m, err := stream.Next(t)
			if err != nil || m.GetCommand().GetCommandId() != q.CommandID {
				t.Fatalf("%s %s not delivered: %v %v", id, action, m, err)
			}
		}
	}
}

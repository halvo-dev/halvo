// Package paneltest is the integration test harness of the panel: one
// testcontainers PostgreSQL per test binary, a fresh database per test
// (cloned from a migrated template), the wired panel with an injected clock,
// and a fake daemon built on the generated Connect client.
//
// It never skips silently: without Docker the tests fail with a clear
// message (SPEC-0001 § Setup, test tiers).
package paneltest

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/shared/secret"
)

// DefaultImage is the PostgreSQL image of the tests; HALVO_TEST_POSTGRES_IMAGE
// overrides it.
const DefaultImage = "postgres:18.6-alpine"

const templateDB = "halvo_template"

var (
	once     sync.Once
	baseURL  string // URL of the postgres database, without the db name swapped
	setupErr error
	counter  atomic.Int64
)

func start() {
	ctx := context.Background()
	image := os.Getenv("HALVO_TEST_POSTGRES_IMAGE")
	if image == "" {
		image = DefaultImage
	}
	var c *tcpostgres.PostgresContainer
	err := pastDyingReaper(func() (err error) {
		c, err = runPostgres(ctx, image)
		return err
	}, func(id string) {
		if err := removal(ctx, id)(); err != nil {
			slog.Info("paneltest: waited for the cleanup container", "container", id, "error", err)
		}
	})
	if err != nil {
		setupErr = fmt.Errorf("paneltest: cannot start PostgreSQL with testcontainers (is Docker running?): %w", err)
		return
	}
	baseURL, err = c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		setupErr = err
		return
	}
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		setupErr = err
		return
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+templateDB); err != nil {
		setupErr = err
		return
	}
	tpl, err := pgxpool.New(ctx, withDB(baseURL, templateDB))
	if err != nil {
		setupErr = err
		return
	}
	defer tpl.Close()
	if err := migrations.Apply(ctx, tpl, slog.New(slog.DiscardHandler)); err != nil {
		setupErr = fmt.Errorf("paneltest: migrate template: %w", err)
	}
}

func runPostgres(ctx context.Context, image string) (*tcpostgres.PostgresContainer, error) {
	return tcpostgres.Run(ctx, image,
		tcpostgres.WithDatabase("postgres"),
		tcpostgres.WithUsername("halvo"),
		tcpostgres.WithPassword("halvo-test"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(90*time.Second)),
		testcontainers.WithCmd("postgres", "-c", "fsync=off", "-c", "max_connections=500"),
		// Publish only on loopback: the test database has a fixed password and
		// must not be reachable from the network.
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			// testcontainers fills in default bindings only for ports that
			// have none, so an explicit loopback binding is kept.
			if hc.PortBindings == nil {
				hc.PortBindings = network.PortMap{}
			}
			hc.PortBindings[network.MustParsePort("5432/tcp")] = []network.PortBinding{
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "0"},
			}
		}),
	)
}

// dyingReaper finds the ID of testcontainers' shared cleanup container in the
// error of a start that failed because that container is stopping or stopped.
var dyingReaper = regexp.MustCompile(`wait for reaper ([0-9a-f]+): .*(?:unexpected container status|container exited with code)`)

// pastDyingReaper calls run again, at most twice, while it fails because of
// testcontainers' shared cleanup container: a test binary that starts just
// when the last one ended still finds that container, which is on its way out
// ("unexpected container status \"removing\"", TASK-0634). gone waits until
// the container with that ID is removed. Every other error is final.
func pastDyingReaper(run func() error, gone func(id string)) error {
	err := run()
	for range 2 {
		if err == nil {
			return nil
		}
		m := dyingReaper.FindStringSubmatch(err.Error())
		if m == nil {
			return err
		}
		gone(m[1])
		err = run()
	}
	return err
}

// removal starts to watch for the removal of a container and returns a function
// that waits until Docker has removed it. That function returns an error when
// Docker does not know the container or 30 s have passed.
func removal(ctx context.Context, id string) func() error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	docker, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		cancel()
		return func() error { return err }
	}
	removed := docker.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionRemoved})
	return func() error {
		defer cancel()
		defer func() { _ = docker.Close() }()
		select {
		case <-removed.Result:
			return nil
		case err := <-removed.Error:
			return err
		}
	}
}

func withDB(url, name string) string {
	// testcontainers returns postgres://user:pass@host:port/postgres?sslmode=disable
	i := strings.LastIndex(url, "/")
	q := strings.Index(url[i:], "?")
	if q < 0 {
		return url[:i+1] + name
	}
	return url[:i+1] + name + url[i+q:]
}

// DatabaseURL returns the URL of a fresh, migrated database for t.
func DatabaseURL(t testing.TB) secret.Secret {
	t.Helper()
	once.Do(start)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("t_%d_%d", os.Getpid(), counter.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+templateDB); err != nil {
		t.Fatalf("paneltest: create database: %v", err)
	}
	cleanupDatabase(t, name)
	return secret.New(withDB(baseURL, name))
}

// EmptyDatabaseURL returns the URL of a fresh database without migrations.
func EmptyDatabaseURL(t testing.TB) secret.Secret {
	t.Helper()
	once.Do(start)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("e_%d_%d", os.Getpid(), counter.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("paneltest: create database: %v", err)
	}
	cleanupDatabase(t, name)
	return secret.New(withDB(baseURL, name))
}

// cleanupDatabase is registered before pools, so LIFO cleanup closes those
// pools first. Keep the shared templates, but release each test's cloned data
// before the next test allocates another database on disk-limited CI runners.
func cleanupDatabase(t testing.TB, name string) {
	t.Helper()
	t.Cleanup(func() {
		// The test context is already canceled when cleanup runs.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		admin, err := pgxpool.New(ctx, baseURL)
		if err != nil {
			t.Errorf("paneltest: open database cleanup connection: %v", err)
			return
		}
		defer admin.Close()
		// name is generated by the factories above, never supplied by a user.
		// Some tests drop their own database to prove recovery paths.
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("paneltest: drop test database: %v", err)
		}
	})
}

// Pool returns a pool on a fresh, migrated database, closed at cleanup.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	return PoolFor(t, DatabaseURL(t))
}

// PoolFor returns a pool on url, closed at cleanup.
func PoolFor(t testing.TB, url secret.Secret) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(url.Reveal())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 20
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

package paneltest

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"

	"github.com/halvo/halvo/internal/shared/secret"
)

func TestDatabaseFactoriesReleaseTestDatabases(t *testing.T) {
	once.Do(start)
	if setupErr != nil {
		t.Fatal(setupErr)
	}
	admin, err := pgxpool.New(t.Context(), baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, tc := range []struct {
		name   string
		create func(testing.TB) secret.Secret
	}{
		{"migrated", DatabaseURL},
		{"empty", EmptyDatabaseURL},
		{"single-login", AppDatabaseURL},
		{"two-login", func(t testing.TB) secret.Secret { runtime, _ := TwoLoginDatabaseURL(t); return runtime }},
		{"two-login-empty", func(t testing.TB) secret.Secret { runtime, _ := TwoLoginEmptyDatabaseURL(t); return runtime }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var name string
			t.Run("lifetime", func(t *testing.T) {
				dsn := tc.create(t)
				cfg, err := pgxpool.ParseConfig(dsn.Reveal())
				if err != nil {
					t.Fatal(err)
				}
				name = cfg.ConnConfig.Database
				// Pool cleanup must finish before the database is dropped.
				pool := PoolFor(t, dsn)
				if err := pool.Ping(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
			if name == "" {
				t.Fatal("database factory did not complete")
			}
			var exists bool
			if err := admin.QueryRow(t.Context(), "SELECT EXISTS(SELECT FROM pg_database WHERE datname=$1)", name).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists {
				t.Error("test database survived its test lifetime")
			}
		})
	}
	var templates int
	if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM pg_database WHERE datname IN ($1,$2,$3)", "postgres", templateDB, twoLoginTemplate).Scan(&templates); err != nil || templates != 3 {
		t.Fatalf("shared databases must remain available: count=%d err=%v", templates, err)
	}
}

func TestDatabaseCleanupToleratesDroppedDatabase(t *testing.T) {
	t.Run("lifetime", func(t *testing.T) {
		dsn := EmptyDatabaseURL(t)
		cfg, err := pgxpool.ParseConfig(dsn.Reveal())
		if err != nil {
			t.Fatal(err)
		}
		admin, err := pgxpool.New(t.Context(), baseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		// Recovery tests drop their own database; cleanup must still pass.
		if _, err := admin.Exec(t.Context(), "DROP DATABASE "+cfg.ConnConfig.Database+" WITH (FORCE)"); err != nil {
			t.Fatal(err)
		}
	})
}

// Task: TASK-0634 AC-02
func TestPastDyingReaper(t *testing.T) {
	dying := errors.New(`run postgres: generic container: create container: reaper: from container "1f12798d": wait for reaper 1f12798d: unexpected container status "removing"`)
	other := errors.New("Cannot connect to the Docker daemon")
	for name, tc := range map[string]struct {
		results     []error
		want        error
		runs, waits int
	}{
		"starts":               {[]error{nil}, nil, 1, 0},
		"reaper on its way":    {[]error{dying, nil}, nil, 2, 1},
		"reaper twice":         {[]error{dying, dying, nil}, nil, 3, 2},
		"reaper every time":    {[]error{dying, dying, dying}, dying, 3, 2},
		"other error is final": {[]error{other}, other, 1, 0},
		"other error after it": {[]error{dying, other}, other, 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			runs, waits := 0, 0
			err := pastDyingReaper(func() error { runs++; return tc.results[runs-1] }, func(id string) {
				waits++
				if id != "1f12798d" {
					t.Errorf("waited for container %q", id)
				}
			})
			if !errors.Is(err, tc.want) || runs != tc.runs || waits != tc.waits {
				t.Fatalf("err = %v after %d runs and %d waits, want %v, %d, %d", err, runs, waits, tc.want, tc.runs, tc.waits)
			}
		})
	}
}

// A container that goes away ends the wait, and so does one that is gone.
//
// Task: TASK-0634 AC-02
func TestAwaitRemoval(t *testing.T) {
	c, err := testcontainers.Run(t.Context(), DefaultImage, testcontainers.WithEntrypoint("sleep", "300"))
	if err != nil {
		t.Fatal(err)
	}
	id := c.GetContainerID()
	done := make(chan struct{})
	go func() { defer close(done); awaitRemoval(t.Context(), id) }()
	if err := c.Terminate(t.Context(), testcontainers.StopTimeout(0)); err != nil {
		t.Fatal(err)
	}
	<-done
	awaitRemoval(t.Context(), id)
	if t.Context().Err() != nil {
		t.Fatal(t.Context().Err())
	}
}

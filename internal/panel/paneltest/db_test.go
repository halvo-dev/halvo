package paneltest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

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

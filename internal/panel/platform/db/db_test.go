package db

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

func TestPoolConfigSizing(t *testing.T) {
	for _, tt := range []struct {
		name string
		dsn  string
		want int
	}{
		{"url default", "postgres://localhost/halvo", 32},
		{"keyword default", "host=localhost dbname=halvo", 32},
		{"small override", "postgres://localhost/halvo?pool_max_conns=1", 1},
		{"large override", "postgres://localhost/halvo?pool_max_conns=80", 80},
		{"pgx default override", fmt.Sprintf("postgres://localhost/halvo?pool_max_conns=%d", max(4, runtime.NumCPU())), max(4, runtime.NumCPU())},
		{"keyword override", "host=localhost dbname=halvo pool_max_conns=12", 12},
		{"encoded override", "postgres://localhost/halvo?pool_max_conns=%31%32", 12},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := poolConfig(secret.New(tt.dsn))
			if err != nil {
				t.Fatal("poolConfig failed")
			}
			if int(cfg.MaxConns) != tt.want {
				t.Fatalf("MaxConns = %d, want %d", cfg.MaxConns, tt.want)
			}
		})
	}
}

func TestPoolConfigPreservesOptions(t *testing.T) {
	cfg, err := poolConfig(secret.New("postgres://localhost/halvo?sslmode=disable&application_name=halvo-test&pool_min_conns=2&pool_max_conn_lifetime=10m"))
	if err != nil {
		t.Fatal("poolConfig failed")
	}
	if cfg.MinConns != 2 || cfg.MaxConnLifetime != 10*time.Minute || cfg.ConnConfig.TLSConfig != nil || cfg.ConnConfig.RuntimeParams["application_name"] != "halvo-test" {
		t.Fatal("pool configuration options changed")
	}
	if _, ok := cfg.ConnConfig.RuntimeParams["pool_max_conns"]; ok {
		t.Fatal("pool_max_conns must not be sent to PostgreSQL")
	}
}

func TestOpenRejectsInvalidConfig(t *testing.T) {
	for _, dsn := range []string{
		"postgres://user:fixture-password@localhost/halvo?pool_max_conns=0",
		"postgres://user:fixture-password@localhost/halvo?pool_max_conns=-1",
		"postgres://user:fixture-password@localhost/halvo?pool_max_conns=invalid",
		"postgres://user:fixture-password@localhost/halvo?pool_max_conns=2147483648",
		"postgres://user:fixture-password@localhost/halvo?pool_max_conn_lifetime=invalid",
		"postgres://user:fixture-password@localhost:invalid/halvo",
	} {
		pool, err := Open(t.Context(), secret.New(dsn))
		if pool != nil {
			pool.Close()
			t.Fatal("invalid configuration opened a pool")
		}
		if err == nil || err.Error() != "db: invalid database URL" {
			t.Fatal("invalid configuration must return the sanitized error")
		}
	}
}

package updates

import (
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Review F11: libpq gets every host, the TLS files and modes from a URL or
// a keyword/value DSN; the password stays apart and never in Env.
func TestParsePGConn(t *testing.T) {
	for _, dsn := range []string{
		"postgres://halvo_owner:pw@db1:5433,db2:5434/halvo?sslmode=verify-full&sslrootcert=/etc/halvo/ca.pem&target_session_attrs=read-write",
		"host=db1,db2 port=5433,5434 user=halvo_owner password='pw' dbname=halvo sslmode=verify-full sslrootcert=/etc/halvo/ca.pem target_session_attrs=read-write",
	} {
		c, err := ParsePGConn(secret.New(dsn))
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		for _, want := range []string{"PGHOST=db1,db2", "PGPORT=5433,5434", "PGUSER=halvo_owner", "PGDATABASE=halvo", "PGSSLMODE=verify-full", "PGSSLROOTCERT=/etc/halvo/ca.pem", "PGTARGETSESSIONATTRS=read-write"} {
			if !slices.Contains(c.Env, want) {
				t.Errorf("%s: no %s in %v", dsn, want, c.Env)
			}
		}
		if c.Password.Reveal() != "pw" || strings.Contains(strings.Join(c.Env, " "), "pw ") {
			t.Fatalf("password: %v", c.Env)
		}
	}
	if got := string(PassFile(`a:b`, secret.New(`p:w\x`))); got != "*:*:*:a\\:b:p\\:w\\\\x\n" {
		t.Fatalf("pgpass: %q", got)
	}
	if _, err := ParsePGConn(secret.New("host='unterminated")); err == nil {
		t.Fatal("unterminated quote accepted")
	}
}

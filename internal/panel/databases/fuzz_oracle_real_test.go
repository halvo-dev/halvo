//go:build halvo_dbhost

package databases

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// HostInput intentionally omits CA PEM from API JSON; the test worker needs
// this public fixture certificate explicitly to preserve verified TLS.
type databaseFuzzFixture struct {
	Input HostInput `json:"input"`
	CA    string    `json:"ca_pem"`
}

func (f databaseFuzzFixture) hostInput() HostInput {
	in := f.Input
	in.CAPEM = &f.CA
	return in
}

func TestDatabaseFuzzFixtureRoundTrip(t *testing.T) {
	ca := "public fixture CA"
	fixture := databaseFuzzFixture{Input: HostInput{Host: "127.0.0.1", Port: 3306, TLSMode: "verify_identity", AllowPrivate: true, CAPEM: &ca}, CA: ca}
	encoded, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var restored databaseFuzzFixture
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	in := restored.hostInput()
	if in.CAPEM == nil || *in.CAPEM != ca || in.Host != fixture.Input.Host || in.Port != 3306 || in.TLSMode != "verify_identity" || !in.AllowPrivate {
		t.Fatal("worker fixture lost its destination/TLS configuration")
	}
}

func fuzzSQLOracle(f *testing.F) func(*testing.T, string) {
	type engine struct {
		root        *sql.DB
		fingerprint Fingerprint
		partial     *bool
	}
	var engines []engine
	// Fuzz workers inherit the coordinator's ready, isolated test endpoints.
	// Booting three containers per worker can consume the complete 60s fuzz
	// budget without executing any cases. Only public fixture CA/endpoints are
	// serialized; the synthetic fixture password is fixed test data.
	const fixturesEnv = "HALVO_DATABASE_FUZZ_FIXTURES"
	var inputs []databaseFuzzFixture
	if encoded, ok := os.LookupEnv(fixturesEnv); ok {
		if err := json.Unmarshal([]byte(encoded), &inputs); err != nil || len(inputs) != 3 {
			f.Fatal("invalid inherited database fuzz fixtures")
		}
	} else {
		for _, image := range []string{mysqlCurrent, mysqlLegacy, mariaCurrent} {
			_, in, _ := fixtureEngine(f, image, true)
			if in.CAPEM == nil {
				f.Fatal("fixture has no public CA")
			}
			inputs = append(inputs, databaseFuzzFixture{Input: in, CA: *in.CAPEM})
		}
		encoded, err := json.Marshal(inputs)
		if err != nil {
			f.Fatal(err)
		}
		f.Setenv(fixturesEnv, string(encoded))
	}
	for i, fixture := range inputs {
		in := fixture.hostInput()
		client := &Client{Protection: func(context.Context) (Protection, error) {
			return Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("0.0.0.0:8443")}}, nil
		}}
		c := Credential{User: "root", Password: secret.New("HalvoTestRootPassword32Characters")}
		root, err := client.Open(f.Context(), in, c)
		if err != nil {
			f.Fatal(err)
		}
		f.Cleanup(func() { _ = root.Close() })
		root.SetMaxIdleConns(1)
		fingerprint, err := Probe(f.Context(), root)
		if err != nil {
			f.Fatal(err)
		}
		entry := engine{root: root, fingerprint: fingerprint}
		if i == 0 {
			off := false
			entry.partial = &off
			entry.fingerprint.GrantEscape = "escaped"
		}
		engines = append(engines, entry)
	}
	on := true
	literal := engines[0]
	literal.partial = &on
	literal.fingerprint.GrantEscape = "literal"
	engines = append(engines, literal)
	return func(t *testing.T, v string) {
		for _, engine := range engines {
			exec := func(q string) {
				t.Helper()
				if _, err := engine.root.ExecContext(t.Context(), q); err != nil {
					t.Fatalf("accepted SQL token refused by %s: %v", engine.fingerprint.Engine, err)
				}
			}
			if identifier(v, 48) {
				if engine.partial != nil {
					mode := "OFF"
					if *engine.partial {
						mode = "ON"
					}
					exec("SET GLOBAL partial_revokes=" + mode)
				}
				schema := "sabcdefgh_" + v
				grant, err := engine.fingerprint.GrantSchema(schema)
				if err != nil {
					if engine.fingerprint.GrantEscape != "escaped" || len(schema)+strings.Count(schema, "_") <= 64 || problem.CodeOf(err) != apierrors.ValidationFailed {
						t.Fatalf("unexpected grant validation: %v", err)
					}
					continue
				}
				username := "uabcdefgh_" + randomSuffix()
				account := "'" + username + "'@'%'"
				exec("CREATE DATABASE `" + schema + "`")
				exec("CREATE USER " + account + " IDENTIFIED BY 'Abcd1234Abcd1234Abcd1234Abcd1234'")
				exec("GRANT ALL PRIVILEGES ON " + grant + ".* TO " + account)
				var stored string
				if err := engine.root.QueryRowContext(t.Context(), `SELECT Db FROM mysql.db WHERE User=? AND Host='%'`, username).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				want := schema
				if engine.fingerprint.GrantEscape == "escaped" {
					want = strings.ReplaceAll(want, "_", `\_`)
				}
				if stored != want {
					t.Fatalf("stored grant pattern=%q want=%q", stored, want)
				}
				exec("DROP USER " + account)
				exec("DROP DATABASE `" + schema + "`")
			}
			if ValidateRemote(v, engine.fingerprint) == nil {
				// Match the canonical account host persisted by admission.
				remote := canonicalRemote(v)
				username := "uabcdefgh_" + randomSuffix()
				account := "'" + username + "'@'" + remote + "'"
				exec("CREATE USER " + account + " IDENTIFIED BY 'Abcd1234Abcd1234Abcd1234Abcd1234'")
				var host string
				if err := engine.root.QueryRowContext(t.Context(), `SELECT Host FROM mysql.user WHERE User=?`, username).Scan(&host); err != nil {
					t.Fatal(err)
				}
				if host != remote {
					t.Fatalf("stored remote=%q want=%q", host, remote)
				}
				exec("DROP USER " + account)
			}
		}
	}
}

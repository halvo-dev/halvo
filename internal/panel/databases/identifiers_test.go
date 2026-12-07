package databases

import (
	"encoding/json"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func TestBoundConnectionPreservesLiveRevocations(t *testing.T) {
	ca := "original certificate"
	snapshot, err := json.Marshal(connectionSnapshot{Host: "db.example.test", Port: 3306, TLSMode: "verify_identity", CAPEM: &ca})
	if err != nil {
		t.Fatal(err)
	}
	live := HostInput{Host: "redirect.example.test", Port: 3307, TLSMode: "disabled", AllowPrivate: false}
	bound, err := bindConnection(live, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if bound.Host != "db.example.test" || bound.Port != 3306 || bound.TLSMode != "verify_identity" || bound.CAPEM == nil || *bound.CAPEM != ca {
		t.Fatal("credential destination/TLS binding changed")
	}
	if bound.AllowPrivate || len(bound.ContainerAccess) != 0 {
		t.Fatal("old transport binding resurrected revoked network access")
	}
	for _, snapshot := range [][]byte{nil, []byte(`{}`), []byte(`{"host":"redirect","port":0}`), []byte(`broken`)} {
		if _, err := bindConnection(live, snapshot); err == nil {
			t.Fatal("invalid binding was accepted")
		}
	}
}

// AC: SPEC-0007 AC-10
func TestDatabaseIdentifiersAndRemotes(t *testing.T) {
	for _, v := range []string{"a", "0", "a_b", strings.Repeat("x", 48)} {
		if !identifier(v, 48) {
			t.Fatalf("valid name refused: %q", v)
		}
	}
	for _, v := range []string{"", "`", "a'b", "a\"b", "%", "a;b", "a\nb", "Datenbank", "ä", "hello\\world", strings.Repeat("x", 49)} {
		if identifier(v, 48) {
			t.Fatalf("unsafe name accepted: %q", v)
		}
	}
	for _, f := range []Fingerprint{{Engine: "mysql", Version: "8.0.15"}, {Engine: "mysql", Version: "8.0.46"}, {Engine: "mariadb", Version: "10.11.19"}} {
		for _, v := range []string{"%", "127.0.0.1", "::1", "2001:db8::1", "10.2.3.4/255.255.255.0", "0.0.0.0/0.0.0.0"} {
			if err := ValidateRemote(v, f); err != nil {
				t.Fatalf("remote %q refused for %+v", v, f)
			}
		}
		for _, v := range []string{"", "localhost", "evil'@'root", "a%", "10.%.%._", "1.2.3.4;", "::ffff:127.0.0.1", "fe80::1%lo0", "1.2.3.4/255.0.255.0", "1.2.3.4/33", "1.2.3.4/01", "1.2.3.4/-1", "例子", "1.2.3.4\n", "1.2.3.4/24'"} {
			if ValidateRemote(v, f) == nil {
				t.Fatalf("unsafe remote accepted: %q", v)
			}
		}
		for _, v := range []string{"10.2.3.4/0", "10.2.3.4/24", "10.2.3.4/32"} {
			if (ValidateRemote(v, f) == nil) != (f.Engine == "mysql" && f.Version == "8.0.46") {
				t.Fatalf("CIDR capability wrong: %q %+v", v, f)
			}
		}
	}
	for range 100 {
		if !validPassword(newPassword()) || !identifier(randomSuffix(), 10) {
			t.Fatal("generated value violates closed grammar")
		}
	}
}

// FuzzDatabaseIdentifiers proves every accepted SQL token has a closed grammar
// excluding quotes, backslashes, statement separators and wildcard names. The
// halvo_dbhost suite executes these token forms against all pinned engines.
func FuzzDatabaseIdentifiers(f *testing.F) {
	oracle := fuzzSQLOracle(f)
	for _, s := range []string{"test_db", "%", "'; DROP USER root; --", "\x00", "`", "hello_世界", "127.0.0.1", "10.0.0.1/24", "::1", "1.2.3.4/255.255.255.0", "::1.2.3.4", "fe80::1%eth0", "01.2.3.4", "1.2.3.4/024", strings.Repeat("_", 48), strings.Repeat("a", 43) + strings.Repeat("_", 5), strings.Repeat("a", 42) + strings.Repeat("_", 6)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		if oracle != nil {
			oracle(t, v)
		}
		if identifier(v, 48) {
			name := "sabcdefgh_" + v
			for _, mode := range []string{"escaped", "literal"} {
				got, err := (Fingerprint{Engine: "mysql", GrantEscape: mode}).GrantSchema(name)
				want := name
				if mode == "escaped" {
					want = strings.ReplaceAll(want, "_", `\_`)
				}
				if len(want) > 64 {
					if problem.CodeOf(err) != apierrors.ValidationFailed {
						t.Fatal("oversized escaped grant did not fail validation")
					}
					continue
				}
				if err != nil || got != "`"+want+"`" {
					t.Fatal("grant quoting changed the intended schema")
				}
			}
			for _, suffix := range []string{"'", "`", ";", "\x00", "\n"} {
				if identifier(v+suffix, 64) {
					t.Fatal("SQL delimiter suffix was accepted")
				}
			}
		}
		for _, fp := range []Fingerprint{{Engine: "mysql", Version: "8.0.15"}, {Engine: "mysql", Version: "8.0.23"}, {Engine: "mysql", Version: "8.0.46"}, {Engine: "mariadb", Version: "10.11.19"}} {
			if ValidateRemote(v, fp) == nil {
				for _, suffix := range []string{"'", "`", ";", "\x00", "\n", "%"} {
					if ValidateRemote(v+suffix, fp) == nil {
						t.Fatal("remote accepted an SQL delimiter or wildcard suffix")
					}
				}
			}
		}
	})
}

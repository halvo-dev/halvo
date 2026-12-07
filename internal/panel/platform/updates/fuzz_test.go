package updates

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func FuzzPanelUpdateRequest(f *testing.F) {
	good := fmt.Sprintf(`{"run_id":%q,"version":"1.2.0","channel":"stable","requested_by":%q}`, ids.New(ids.UpdateRun), ids.New(ids.User))
	// TestParseRequest's privilege-boundary negative corpus.
	for _, data := range []string{good, good + `{}`, `[]`, strings.Replace(good, `"1.2.0"`, `"v1.2.0"`, 1), strings.Replace(good, `"stable"`, `"nightly"`, 1), strings.Replace(good, `}`, `,"url":"https://evil"}`, 1), good + strings.Repeat(" ", MaxRequestBytes)} {
		f.Add([]byte(data))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := ParseRequest(data)
		if err != nil {
			if r != (Request{}) {
				t.Fatal("refused request returned trusted fields")
			}
			return
		}
		if len(data) > MaxRequestBytes || ValidVersion(r.Version) != nil || !ValidChannel(r.Channel) || !ids.Valid(ids.UpdateRun, r.RunID) || (r.RequestedBy != "" && !ids.Valid(ids.User, r.RequestedBy)) {
			t.Fatal("unvalidated request crossed privilege boundary")
		}
		encoded, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		roundtrip, err := ParseRequest(encoded)
		if err != nil || roundtrip != r {
			t.Fatal("validated request does not round trip")
		}
		if _, err := ParseRequest(append(append([]byte(nil), data...), []byte(`{}`)...)); err == nil {
			t.Fatal("trailing object accepted")
		}
	})
}

func FuzzUpdatePGConn(f *testing.F) {
	// TestParsePGConn's URL, keyword DSN, multi-host, TLS and quote cases.
	for _, dsn := range []string{"postgres://halvo_owner:pw@db1:5433,db2:5434/halvo?sslmode=verify-full&sslrootcert=/etc/halvo/ca.pem&target_session_attrs=read-write", "host=db1,db2 port=5433,5434 user=halvo_owner password='pw' dbname=halvo sslmode=verify-full", "host='unterminated", "", "user=a host=db password='p:w\\x'"} {
		f.Add(dsn)
	}
	f.Fuzz(func(t *testing.T, dsn string) {
		c, err := ParsePGConn(secret.New(dsn))
		if err != nil {
			return
		}
		if c.User == "" || c.Database == "" {
			t.Fatal("accepted DSN lacks required identity")
		}
		seen := map[string]bool{}
		for _, entry := range c.Env {
			key, _, ok := strings.Cut(entry, "=")
			allowed := key == "PGHOST" || key == "PGPORT" || key == "PGUSER" || key == "PGDATABASE"
			for _, name := range libpqParams {
				allowed = allowed || key == name
			}
			if !ok || !allowed || seen[key] {
				t.Fatal("DSN set an unapproved or duplicate environment variable")
			}
			seen[key] = true
		}
		again, err := ParsePGConn(secret.New(dsn))
		if err != nil || c.User != again.User || c.Database != again.Database || !slices.Equal(c.Env, again.Env) || !c.Password.Equal(again.Password) {
			t.Fatal("non-deterministic DSN parsing")
		}
	})
}

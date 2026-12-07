package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type subuserDB struct {
	DBTX
	query string
	args  []any
	calls int
	err   error
}

func (d *subuserDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.query, d.args = query, args
	d.calls++
	return pgconn.NewCommandTag("DELETE 0"), d.err
}

func FuzzSubuserDeleteBindings(f *testing.F) {
	// Missing and cross-server subuser cases plus adversarial identifiers.
	f.Add("sub_missing", "srv_other", false)
	f.Add("' OR true --", "srv_other", true)
	f.Add("", "", false)
	f.Add("sub_\x00", "srv_ä", true)
	f.Fuzz(func(t *testing.T, id, server string, fail bool) {
		baseline := &subuserDB{}
		if _, err := New(baseline).DeleteSubuser(context.Background(), DeleteSubuserParams{ID: "control", ServerID: "server"}); err != nil {
			t.Fatal(err)
		}
		db := &subuserDB{}
		if fail {
			db.err = errors.New("database unavailable")
		}
		rows, err := New(db).DeleteSubuser(context.Background(), DeleteSubuserParams{ID: id, ServerID: server})
		if rows != 0 || (fail && !errors.Is(err, db.err)) || (!fail && err != nil) {
			t.Fatal("missing or failed deletion reported success")
		}
		if db.calls != 1 || db.query != baseline.query || !strings.Contains(db.query, "id = $1 AND server_id = $2") || !reflect.DeepEqual(db.args, []any{id, server}) {
			t.Fatal("subuser input changed SQL or lost its server binding")
		}
	})
}

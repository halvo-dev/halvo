package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Embedding the generated interface makes unexpected DB methods fail rather
// than silently pass; these identity lookups must use exactly one QueryRow.
type identityDB struct {
	DBTX
	query string
	args  []any
	calls int
}

func (d *identityDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.query, d.args = query, args
	d.calls++
	return missingIdentity{}
}

type missingIdentity struct{}

func (missingIdentity) Scan(...any) error { return pgx.ErrNoRows }

func FuzzAuthIdentityBindings(f *testing.F) {
	// Identity lookup cases: email, username, empty, Unicode and SQL metacharacters.
	for _, input := range []string{"alice@example.com", "alice", "", "Änne", "' OR true --", "a\x00b"} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		for _, lookup := range []func(*Queries, string) error{
			func(q *Queries, v string) error { _, err := q.GetUserByIdentifier(context.Background(), v); return err },
			func(q *Queries, v string) error { _, err := q.GetUserByUsername(context.Background(), v); return err },
			func(q *Queries, v string) error {
				_, err := q.FindUserByEmailForKeyShare(context.Background(), v)
				return err
			},
		} {
			baseline := &identityDB{}
			if err := lookup(New(baseline), "control"); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal("no-row lookup did not fail closed")
			}
			db := &identityDB{}
			if err := lookup(New(db), input); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal("missing identity became authenticated")
			}
			if db.calls != 1 || db.query != baseline.query || !strings.Contains(db.query, "$1") || !reflect.DeepEqual(db.args, []any{input}) {
				t.Fatal("identity input changed SQL structure or parameter binding")
			}
		}
	})
}

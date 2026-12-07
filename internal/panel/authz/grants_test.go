package authz

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeDB answers the SubuserGrant query from a map (server, user) → stored
// keys and counts every query (the counting store of AC-08).
type fakeDB struct {
	rows    map[[2]string][]string
	queries atomic.Int64
}

func (f *fakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("fakeDB: no exec")
}

func (f *fakeDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("fakeDB: no query")
}

func (f *fakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	f.queries.Add(1)
	if !strings.Contains(sql, "FROM authz.subusers WHERE server_id = $1 AND user_id = $2") || len(args) != 2 {
		return errRow{errors.New("fakeDB: unexpected query")}
	}
	stored, ok := f.rows[[2]string{args[0].(string), args[1].(string)}]
	if !ok {
		return errRow{pgx.ErrNoRows}
	}
	return keysRow(stored)
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type keysRow []string

func (r keysRow) Scan(dest ...any) error {
	*(dest[0].(*[]string)) = slices.Clone([]string(r))
	return nil
}

type world struct {
	db                       *fakeDB
	g                        *Grants
	logs                     *bytes.Buffer
	serverID, owner, sub, ns string
	root                     string
}

func newWorld(stored ...string) *world {
	w := &world{
		serverID: ids.New(ids.Server), owner: ids.New(ids.User), sub: ids.New(ids.User),
		ns: ids.New(ids.User), root: ids.New(ids.User), logs: &bytes.Buffer{},
	}
	w.db = &fakeDB{rows: map[[2]string][]string{{w.serverID, w.sub}: stored}}
	w.g = NewGrants(w.db).WithLogger(slog.New(slog.NewTextHandler(w.logs, nil)))
	return w
}

// SPEC-0005 AC-03 (D15, D55): the grant model over every server-scope key
// for root, owner, subuser, stranger and anonymous on a normal, a suspended
// and a deleting server. Deleting removes every server.* key, root
// included; suspended leaves non-root subjects only server.details.read.
// AC: SPEC-0005 AC-03
func TestGrantModelTable(t *testing.T) {
	subStored := []string{string(permissions.ServerConsoleRead), string(permissions.ServerFilesRead), string(permissions.ServerPowerStart)}
	w := newWorld(subStored...)
	subjects := map[string]Subject{
		"root":      {UserID: w.root, RootAdmin: true},
		"owner":     {UserID: w.owner},
		"subuser":   {UserID: w.sub},
		"stranger":  {UserID: w.ns},
		"anonymous": {},
	}
	states := map[string][2]bool{"normal": {false, false}, "suspended": {true, false}, "deleting": {false, true}, "suspended+deleting": {true, true}}
	want := func(subject, state string, p permissions.Permission) bool {
		suspended, deleting := states[state][0], states[state][1]
		switch {
		case deleting:
			return false
		case subject == "root":
			return true
		case subject == "owner":
			return !suspended || p == permissions.ServerDetailsRead
		case subject == "subuser":
			if p == permissions.ServerDetailsRead {
				return true
			}
			return !suspended && slices.Contains(subStored, string(p))
		}
		return false
	}
	a := New(w.g)
	for sname, s := range subjects {
		for state, st := range states {
			r := ServerState(w.serverID, w.owner, st[0], st[1])
			for _, p := range serverKeys {
				got := a.Has(context.Background(), s, p, r)
				if got != want(sname, state, p) {
					t.Errorf("%s on %s server, %s: got %v", sname, state, p, got)
				}
			}
			held, err := w.g.Grants(context.Background(), s, r)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range held {
				if d, _ := permissions.Describe(p); d.Scope != permissions.ServerScope {
					t.Errorf("%s on %s server holds a %s key %s", sname, state, d.Scope, p)
				}
			}
		}
	}
	// Admin scope: only root admins (admin roles are M5).
	for sname, s := range subjects {
		for _, p := range adminKeys {
			if got := a.Has(context.Background(), s, p, Admin()); got != (sname == "root") {
				t.Errorf("%s holds %s: %v", sname, p, got)
			}
		}
	}
	// The unchanged constructor is the zero state.
	if Server(w.serverID, w.owner) != ServerState(w.serverID, w.owner, false, false) {
		t.Fatal("authz.Server is not the zero state of ServerState")
	}
}

// SPEC-0005 AC-03: a stored key that is not (or no longer) a grantable
// catalog key is ignored and logged, never granted or silently kept.
// AC: SPEC-0005 AC-03
func TestGrantsIgnoreUnknownStoredKeys(t *testing.T) {
	w := newWorld("server.console.read", "server.gone.away", "admin.users.read", "server.details.read")
	held, err := w.g.Grants(context.Background(), Subject{UserID: w.sub}, Server(w.serverID, w.owner))
	if err != nil {
		t.Fatal(err)
	}
	if want := []permissions.Permission{permissions.ServerConsoleRead, permissions.ServerDetailsRead}; !sameSet(held, want) {
		t.Fatalf("held %v, want %v", held, want)
	}
	logs := w.logs.String()
	for _, k := range []string{"server.gone.away", "admin.users.read"} {
		if !strings.Contains(logs, k) || !strings.Contains(logs, w.serverID) {
			t.Fatalf("ignored key %s not logged with the server: %s", k, logs)
		}
	}
	if strings.Contains(logs, w.sub) {
		t.Fatalf("log names the user: %s", logs)
	}
}

// SPEC-0005 AC-08 (D20): with WithGrantCache one Grants query per
// (subject, resource) per request; another resource or subject reads
// again; a subuser change on the server drops its entries; without the
// cache every check reads; a fresh request reads again.
// AC: SPEC-0005 AC-08
func TestGrantCache(t *testing.T) {
	w := newWorld("server.console.read")
	a := New(w.g)
	sub := Subject{UserID: w.sub}
	r := Server(w.serverID, w.owner)
	ctx := WithGrantCache(context.Background())
	if WithGrantCache(ctx) != ctx {
		t.Fatal("a second WithGrantCache replaced the request's cache")
	}
	for range 5 {
		if !a.Has(ctx, sub, permissions.ServerConsoleRead, r) || a.Has(ctx, sub, permissions.ServerConsoleCommand, r) {
			t.Fatal("wrong decision")
		}
	}
	if n := w.db.queries.Load(); n != 1 {
		t.Fatalf("%d queries for one (subject, resource), want 1", n)
	}
	// Another resource state and another subject are separate entries.
	_ = a.Has(ctx, sub, permissions.ServerConsoleRead, ServerState(w.serverID, w.owner, true, false))
	_ = a.Has(ctx, Subject{UserID: w.ns}, permissions.ServerConsoleRead, r)
	if n := w.db.queries.Load(); n != 3 {
		t.Fatalf("%d queries, want 3", n)
	}
	// A caller mutating the returned slice cannot poison the cache.
	held, _ := w.g.Grants(ctx, sub, r)
	held[0] = permissions.ServerFilesDelete
	if a.Has(ctx, sub, permissions.ServerFilesDelete, r) {
		t.Fatal("cache returned a shared slice")
	}
	// A subuser change (Subusers drops the server's entries) re-reads the
	// new state in the same request.
	w.db.rows[[2]string{w.serverID, w.sub}] = []string{"server.console.command"}
	invalidateServer(ctx, w.serverID)
	if !a.Has(ctx, sub, permissions.ServerConsoleCommand, r) {
		t.Fatal("re-check after a change read the cache")
	}
	if n := w.db.queries.Load(); n != 4 {
		t.Fatalf("%d queries after the change, want 4", n)
	}
	// No cache: every check reads; a new request does not see the old one.
	before := w.db.queries.Load()
	for range 3 {
		_ = a.Has(context.Background(), sub, permissions.ServerConsoleRead, r)
	}
	_ = a.Has(WithGrantCache(context.Background()), sub, permissions.ServerConsoleRead, r)
	if n := w.db.queries.Load() - before; n != 4 {
		t.Fatalf("%d uncached queries, want 4", n)
	}
	// Root and owner decide without a query.
	before = w.db.queries.Load()
	_ = a.Has(context.Background(), Subject{UserID: w.root, RootAdmin: true}, permissions.ServerConsoleRead, r)
	_ = a.Has(context.Background(), Subject{UserID: w.owner}, permissions.ServerConsoleRead, r)
	if w.db.queries.Load() != before {
		t.Fatal("root or owner decision queried the subuser store")
	}
}

func sameSet(a, b []permissions.Permission) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

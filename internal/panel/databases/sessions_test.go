package databases

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
)

type processRow struct {
	id         int64
	user, host string
}

// processlistConnector models information_schema.PROCESSLIST for one admin
// connection (ID 1), including the HOST column a resolver could look at.
type processlistConnector struct{ rows []processRow }

func (c processlistConnector) Connect(context.Context) (driver.Conn, error) {
	return processlistConn(c), nil
}
func (c processlistConnector) Driver() driver.Driver { return nil }

type processlistConn struct{ rows []processRow }

func (c processlistConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c processlistConn) Close() error              { return nil }
func (c processlistConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected transaction") }
func (c processlistConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if q != `SELECT ID FROM information_schema.PROCESSLIST WHERE USER=? AND ID<>CONNECTION_ID() ORDER BY ID` || len(args) != 1 {
		return nil, errors.New("unexpected query")
	}
	r := &fakeRows{columns: []string{"ID"}}
	for _, row := range c.rows {
		if row.user == args[0].Value && row.id != 1 {
			r.values = append(r.values, []driver.Value{row.id})
		}
	}
	return r, nil
}

type failingResolver struct{ t *testing.T }

func (r failingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	r.t.Error("session selection resolved a PROCESSLIST host")
	return nil, errors.New("NXDOMAIN")
}

// D76 / re-check N2: with skip_name_resolve=OFF, PROCESSLIST.HOST holds
// reverse-resolved names. Every session of the account is selected by USER
// alone, whatever its host and whatever the panel's DNS would answer.
func TestSessionsSelectEveryAccountSessionByUserOnly(t *testing.T) {
	conn := sql.OpenDB(processlistConnector{rows: []processRow{
		{1, "uabcdefgh_tenant", "panel.internal:40000"}, // the admin session itself
		{7, "uabcdefgh_tenant", "gs-17.internal:51234"},
		{8, "uabcdefgh_tenant", "outside.example:51235"},
		{9, "uabcdefgh_tenant", "198.51.100.4:3306"},
		{10, "uabcdefgh_other", "203.0.113.7:4000"},
	}})
	defer func() { _ = conn.Close() }()
	root, err := conn.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, remote := range []string{"203.0.113.7", "203.0.113.0/255.255.255.0", "2001:db8::a", "%"} {
		r := ddl{s: &Service{Client: &Client{Resolver: failingResolver{t}}}, d: &Database{Username: "uabcdefgh_tenant", Remote: remote}, root: root}
		ids, err := r.sessions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids, []uint64{7, 8, 9}) {
			t.Fatalf("remote %q selected sessions %v, want [7 8 9]", remote, ids)
		}
	}
}

// killedConnector models a server that lists each killed session until a point
// in time.
type killedConnector struct{ until map[int64]time.Time }

func (c killedConnector) Connect(context.Context) (driver.Conn, error) { return killedConn(c), nil }
func (c killedConnector) Driver() driver.Driver                        { return nil }

type killedConn struct{ until map[int64]time.Time }

func (c killedConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c killedConn) Close() error              { return nil }
func (c killedConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected transaction") }
func (c killedConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if q != `SELECT count(*) FROM information_schema.PROCESSLIST WHERE ID=?` || len(args) != 1 {
		return nil, errors.New("unexpected query")
	}
	id, ok := args[0].Value.(int64)
	if !ok {
		return nil, errors.New("unexpected argument")
	}
	count := int64(0)
	if time.Now().Before(c.until[id]) {
		count = 1
	}
	return &fakeRows{columns: []string{"count"}, values: [][]driver.Value{{count}}}, nil
}

// A killed session that is still listed is not a failure at once. The limit
// counts for all sessions of a step together, and the context ends the wait.
//
// Task: TASK-0780 AC-01, AC-02
func TestKilledSessionStaysListed(t *testing.T) {
	type look struct {
		listed time.Duration // from the start of the look
		gone   bool
		took   time.Duration
	}
	for name, tc := range map[string]struct {
		looks    []look
		deadline time.Duration
	}{
		"gone at once":         {looks: []look{{0, true, 0}}},
		"gone a moment later":  {looks: []look{{5 * time.Millisecond, true, killedPause}}},
		"gone after a while":   {looks: []look{{3 * time.Second, true, 3 * time.Second}}},
		"stays":                {looks: []look{{time.Hour, false, killedLimit}}},
		"one limit for all":    {looks: []look{{3 * time.Second, true, 3 * time.Second}, {3 * time.Second, false, 2 * time.Second}, {0, true, 0}, {time.Hour, false, 0}}},
		"the operation is out": {looks: []look{{time.Hour, false, time.Second}}, deadline: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := killedConnector{until: map[int64]time.Time{}}
				pool := sql.OpenDB(c)
				defer func() { _ = pool.Close() }()
				root, err := pool.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = root.Close() }()
				ctx := t.Context()
				if tc.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.deadline)
					defer cancel()
				}
				r, left := ddl{root: root}, killedLimit
				for i, l := range tc.looks {
					start := time.Now()
					c.until[int64(i)] = start.Add(l.listed)
					gone, err := r.sessionGone(ctx, uint64(i), &left)
					if tc.deadline > 0 {
						assertCode(t, err, apierrors.DatabaseHostUnreachable)
					} else if err != nil {
						t.Fatal(err)
					}
					if took := time.Since(start); gone != l.gone || took != l.took {
						t.Errorf("session %d: gone=%v after %s, want %v after %s", i, gone, took, l.gone, l.took)
					}
				}
			})
		})
	}
}

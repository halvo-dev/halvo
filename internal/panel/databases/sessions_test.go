package databases

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/netip"
	"slices"
	"testing"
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

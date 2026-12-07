package servers_test

import (
	"context"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Review finding 4 (AC-32, D25): overdue commands protected by the online
// node's current Hello do not starve a later command that really is lost;
// the sweep pages past them.
// AC: SPEC-0001 AC-32
func TestLostSweepPagesPastProtectedCommands(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("starve")
	d.MustHello(t)
	admin := p.Login(p.CreateUser("admin", true))
	srv, _ := p.CreateServer(admin, d.NodeID, "")
	ctx := context.Background()
	var session int64
	if err := p.Pool.QueryRow(ctx, "SELECT hello_session FROM infra.nodes WHERE id = $1", d.NodeID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	overdue := p.Clock.Now().Add(-servers.LostGrace - time.Second)
	var last string
	for i := range 1201 {
		id := ids.New(ids.Command)
		protected := &session
		if i == 1200 {
			protected, last = nil, id
		}
		if _, err := tx.Exec(ctx, `INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at,
			execution_deadline, open_hello_session, created_at) VALUES ($1, $2, $3, 'start', 1, 'accepted', $4, $5, $6, $4)`,
			id, srv, d.NodeID, p.Clock.Now(), overdue, protected); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.App.Servers.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, code := p.Command(last); st != "failed" || code == nil || *code != "command_lost" {
		t.Fatalf("command behind 1200 protected ones: %s %v, want failed/command_lost", st, code)
	}
	var stillOpen int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM servers.commands WHERE status = 'accepted'").Scan(&stillOpen)
	if stillOpen != 1200 {
		t.Fatalf("%d protected commands still accepted, want 1200", stillOpen)
	}
}

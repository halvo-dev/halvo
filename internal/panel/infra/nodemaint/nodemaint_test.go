package nodemaint_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// SPEC-0014 D70, D71 (TASK-0183): the column defaults to false; Set reports
// a change once; ServerOn, NodeOn and Check follow the database without a
// cache; PlacementFilterSQL keeps a node in maintenance out of a candidate
// query; unknown servers and nodes are not in maintenance.
func TestNodeMaintenanceState(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	a, b := p.EnrollNode("a"), p.EnrollNode("b")
	srv, _ := p.CreateServer(p.Login(root), a.NodeID, root.ID)

	if on, err := nodemaint.NodeOn(ctx, p.Pool, a.NodeID); err != nil || on {
		t.Fatalf("default = %v %v, want false", on, err)
	}
	set := func(id string, on bool) bool {
		var changed bool
		if err := db.InTx(ctx, p.Pool, func(tx pgx.Tx) error {
			var err error
			changed, err = nodemaint.Set(ctx, tx, id, on)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if !set(a.NodeID, true) || set(a.NodeID, true) {
		t.Fatal("Set must report exactly the first change")
	}
	if on, err := nodemaint.ServerOn(ctx, p.Pool, srv); err != nil || !on {
		t.Fatalf("ServerOn = %v %v", on, err)
	}
	err := nodemaint.Check(ctx, p.Pool, srv)
	if !errors.Is(err, nodemaint.ErrMaintenance) || problem.CodeOf(err) != apierrors.NodeMaintenance {
		t.Fatalf("Check = %v", err)
	}
	if on, _ := nodemaint.NodeOn(ctx, p.Pool, b.NodeID); on {
		t.Fatal("node b is not in maintenance")
	}
	if on, err := nodemaint.ServerOn(ctx, p.Pool, "srv_01m834d12we2e8b2v8d8353hcz"); err != nil || on {
		t.Fatalf("unknown server = %v %v", on, err)
	}
	var candidates []string
	rows, err := p.Pool.Query(ctx, `SELECT n.id FROM infra.nodes n WHERE `+nodemaint.PlacementFilterSQL("n")+` ORDER BY n.id`)
	if err != nil {
		t.Fatal(err)
	}
	if candidates, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0] != b.NodeID {
		t.Fatalf("placement candidates = %v, want only %s", candidates, b.NodeID)
	}
	if !set(a.NodeID, false) {
		t.Fatal("turning it off is a change")
	}
	if err := nodemaint.Check(ctx, p.Pool, srv); err != nil {
		t.Fatalf("Check after maintenance = %v", err)
	}
}

// SPEC-0014 D70, AC-02: the CLI path (infra.SetNodeMaintenance) switches the
// mode under the node lock and records admin:node.update with changed
// [maintenance_mode] and the system actor once per change; an unknown node
// is not found.
// AC: SPEC-0014 AC-02
func TestSetNodeMaintenanceRecordsSystemEvent(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	d := p.EnrollNode("cli")
	for _, step := range []struct {
		on, changed bool
	}{{true, true}, {true, false}, {false, true}} {
		changed, err := p.App.Infra.SetNodeMaintenance(ctx, d.NodeID, step.on)
		if err != nil || changed != step.changed {
			t.Fatalf("SetNodeMaintenance(%v) = %v %v, want changed %v", step.on, changed, err, step.changed)
		}
		if on, _ := nodemaint.NodeOn(ctx, p.Pool, d.NodeID); on != step.on {
			t.Fatalf("mode = %v, want %v", on, step.on)
		}
	}
	var n int
	if err := p.Pool.QueryRow(ctx, `SELECT count(*) FROM activity.events WHERE event = 'admin:node.update' AND actor_kind = 'system'
 AND properties->'changed' = '["maintenance_mode"]'::jsonb`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("system admin:node.update events = %d %v, want 2", n, err)
	}
	if _, err := p.App.Infra.SetNodeMaintenance(ctx, "node_01m834d12we2e8b2v8d8353hcz", true); err == nil {
		t.Fatal("an unknown node was switched")
	}
}

// Review rv0183 N2 (S-12): PlacementFilterSQL accepts only a SQL alias.
func TestPlacementFilterSQLAlias(t *testing.T) {
	if got := nodemaint.PlacementFilterSQL("n"); got != "NOT n.maintenance_mode" {
		t.Fatalf("PlacementFilterSQL(n) = %q", got)
	}
	for _, bad := range []string{"", "n; DROP TABLE infra.nodes", "N", "1n", "n.x", "n -- x"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("PlacementFilterSQL(%q) did not panic", bad)
				}
			}()
			_ = nodemaint.PlacementFilterSQL(bad)
		}()
	}
}

package httpapi_test

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
)

// operationEvents collects the events each operation recorded while the
// permission matrix ran it.
type operationEvents map[string]map[genactivity.Name]bool

func (o operationEvents) add(op string, name genactivity.Name) {
	if o[op] == nil {
		o[op] = map[genactivity.Name]bool{}
	}
	o[op][name] = true
}

// since adds the events recorded after event ID before to op.
func (o operationEvents) since(t *testing.T, pool *pgxpool.Pool, op string, before int64) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT DISTINCT event FROM activity.events WHERE id > $1`, before)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		o.add(op, genactivity.Name(n))
	}
}

// matrixNoOp lists the recorded write operations whose matrix request
// changes nothing or reaches a contract stub, so they record no event
// there (each change records only what changed, D3). The
// list is closed: an entry that records an event in the matrix fails.
var matrixNoOp = map[string]string{
	"setNodeBackupTarget":        "unbinds a node without a binding",
	"setPrimaryServerAllocation": "sets the current primary allocation",
	"setServerSuspension":        "unsuspends a server that is not suspended",
	"updateAdminBackup":          "unlocks an unlocked backup",
	"updateEgg":                  "writes the stored definition",
	"updateNodeSettings":         "writes the stored node settings",
	"updateServerFeatureLimits":  "writes the stored backup limit",
	"updateServerSettings":       "renames to the current name",
	"updateServerStartup":        "changes no variable",
	"updateSubuser":              "writes the stored permissions",
}

// check compares what each operation recorded with
// activitytest.OperationEvents and genactivity.NotRecorded() (SPEC-0008
// D56, D59; cross-review M2): an operation records only events of its
// entry, a not_recorded operation records none, and every mapped operation
// records at least one event unless matrixNoOp explains why it cannot.
func (o operationEvents) check(t *testing.T) {
	t.Helper()
	readEvents := maps.Clone(activitytest.ReadOperationEvents)
	readEvents["exportAdminUser"] = []genactivity.Name{genactivity.AdminUserDataExport}
	notRecorded := map[string]bool{}
	for _, id := range genactivity.NotRecorded() {
		notRecorded[id] = true
	}
	for op, set := range o {
		allowed := append(slices.Clone(activitytest.OperationEvents[op]), readEvents[op]...)
		for name := range set {
			switch {
			case notRecorded[op]:
				t.Errorf("%s is not_recorded but recorded %s", op, name)
			case !slices.Contains(allowed, name):
				t.Errorf("%s recorded %s, which activitytest.OperationEvents does not list for it", op, name)
			}
		}
	}
	for op := range readEvents {
		_, noOp := matrixNoOp[op]
		switch {
		case len(o[op]) == 0 && !noOp && !task0509StubbedOperations[op] && !task0512StubbedOperations[op]:
			t.Errorf("%s recorded no event in the matrix", op)
		case len(o[op]) > 0 && (noOp || task0509StubbedOperations[op] || task0512StubbedOperations[op]):
			t.Errorf("%s was marked as a no-op but recorded %v; remove its exemption", op, o[op])
		}
	}
	for op := range activitytest.OperationEvents {
		_, noOp := matrixNoOp[op]
		switch {
		case len(o[op]) == 0 && !noOp && !task0509StubbedOperations[op] && !task0510StubbedOperations[op] && !task0512StubbedOperations[op] && !task0514StubbedOperations[op]:
			t.Errorf("%s recorded no event in the matrix", op)
		case len(o[op]) > 0 && (noOp || task0509StubbedOperations[op] || task0510StubbedOperations[op] || task0512StubbedOperations[op] || task0514StubbedOperations[op]):
			t.Errorf("%s was marked as a no-op but recorded %v; remove its exemption", op, o[op])
		}
	}
}

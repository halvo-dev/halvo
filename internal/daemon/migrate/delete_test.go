package migrate

import (
	"context"
	"errors"
	"testing"

	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// D47 (1): CancelForDelete journals canceled_for_delete for a migration
// that is not running, refuses every later Migrate of the server and Pass
// skips it; it is idempotent.
func TestCancelForDeleteJournalsAndFences(t *testing.T) {
	db, err := store.Open(context.Background(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	id := ids.New(ids.Server)
	if err = db.SetMigration(context.Background(), id, &store.Migration{Phase: Copying, Image: "/nonexistent.img"}); err != nil {
		t.Fatal(err)
	}
	j := &Job{DB: db}
	for range 2 {
		if err = j.CancelForDelete(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	m, err := db.Migration(context.Background(), id)
	if err != nil || m.Phase != CanceledForDelete || m.ErrorCode != CanceledForDelete {
		t.Fatal(m, err)
	}
	if err = j.Migrate(context.Background(), id, m); !errors.Is(err, ErrCanceledForDelete) {
		t.Fatal(err)
	}
	if err = j.Pass(context.Background(), true); err != nil {
		t.Fatal(err)
	}
}

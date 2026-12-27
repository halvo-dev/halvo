package infra_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// The two exclusive modes of the node row (internal/panel/doc.go). Both keep
// out every other transaction that takes the node row first (S-11); only
// the mode for deleting the node also keeps out a foreign key to it, i.e. a
// stop that holds its server row and inserts its command.
// Task: TASK-0632 AC-02
func TestNodeLockModes(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	node, _ := p.CreateNode("locked")
	s := p.App.Infra
	for _, tc := range []struct {
		name       string
		lock       func(ctx context.Context, tx pgx.Tx) error
		foreignKey bool // a FOR KEY SHARE is granted beside the lock
	}{
		{"LockNode", func(ctx context.Context, tx pgx.Tx) error { return s.LockNode(ctx, tx, node) }, true},
		{"LockNodeExclusive", func(ctx context.Context, tx pgx.Tx) error { return s.LockNodeExclusive(ctx, tx, node) }, false},
		{"LockNodeForDeleteTx", func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.LockNodeForDeleteTx(ctx, tx, node)
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
				if err := tc.lock(t.Context(), tx); err != nil {
					return err
				}
				for mode, granted := range map[string]bool{"KEY SHARE": tc.foreignKey, "SHARE": false, "NO KEY UPDATE": false, "UPDATE": false} {
					// A second connection; NOWAIT answers at once.
					_, err := p.Pool.Exec(t.Context(), `SELECT 1 FROM infra.nodes WHERE id = $1 FOR `+mode+` NOWAIT`, node)
					var pe *pgconn.PgError
					switch {
					case err == nil:
						if !granted {
							t.Errorf("FOR %s is granted beside %s", mode, tc.name)
						}
					case errors.As(err, &pe) && pe.Code == "55P03":
						if granted {
							t.Errorf("FOR %s waits for %s", mode, tc.name)
						}
					default:
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error { return s.LockNodeExclusive(t.Context(), tx, "node_missing") })
	if !errors.Is(err, infra.ErrNodeNotFound) {
		t.Errorf("a missing node: %v, want ErrNodeNotFound", err)
	}
}

// The end of a transfer reads the nodes of the mounts while it holds the node
// with LockNode, so a mount that is being restricted to that node waits for
// it; the FOR KEY SHARE of the foreign key alone would not.
// Task: TASK-0632 AC-02
func TestMountRestrictionWaitsForItsNodes(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	node, _ := p.CreateNode("restricted")
	subj := authz.Subject{UserID: p.CreateUser("root", true).ID, RootAdmin: true}
	s := p.App.Infra
	input := func(name string, nodes ...string) infra.MountInput {
		source, target := "/srv/halvo/mounts/"+name, "/mnt/"+name
		return infra.MountInput{Name: &name, SourcePath: &source, TargetPath: &target, NodeIDs: &nodes}
	}
	open, err := s.CreateMount(t.Context(), subj, input("open"))
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(context.Context) error{
		"create": func(ctx context.Context) error {
			_, err := s.CreateMount(ctx, subj, input("created", node))
			return err
		},
		"update": func(ctx context.Context) error {
			_, err := s.UpdateMount(ctx, subj, open.ID, infra.MountInput{NodeIDs: &[]string{node}}, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed, done := make(chan error, 1), make(chan struct{})
			err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
				if err := s.LockNode(t.Context(), tx, node); err != nil {
					return err
				}
				go func() { changed <- change(context.Background()); close(done) }()
				p.WaitReadyOrBlocked(t, done)
				select {
				case <-done:
					t.Error("the restriction did not wait for the node row")
				default:
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, changed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

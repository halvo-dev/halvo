package backup

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
)

// The result of a backup carries the root tree of its snapshot. A tree the
// contract does not allow is left out and never fails the backup.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestBackupReportsTheSnapshotTree(t *testing.T) {
	tree := strings.Repeat("0123456789abcdef", 4)
	for name, c := range map[string]struct{ tree, want string }{
		"tree":       {tree, tree},
		"none":       {"", ""},
		"upper case": {strings.ToUpper(tree), ""},
		"short":      {tree[:63], ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.r.summary.Tree = c.tree
			cmd, b := f.attempt(t)
			out, err := f.s.Execute(t.Context(), cmd, b, backupRoot(t))
			if err != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(out, err)
			}
			if got := out.GetBackup().GetTreeId(); got != c.want {
				t.Errorf("tree_id %q, want %q", got, c.want)
			}
		})
	}
}

// stoppingRunner stops the daemon as soon as the service reads a snapshot.
type stoppingRunner struct {
	*fakeRunner
	stop func()
}

func (r *stoppingRunner) CatSnapshot(ctx context.Context, _ restic.Repo, _ string) (restic.Snapshot, error) {
	r.stop()
	return restic.Snapshot{}, ctx.Err()
}

// A finished backup starts no further snapshot read for its digest: a deadline
// or a daemon stop during one would fail the backup and lose its snapshot.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestBackupDigestCannotFailAFinishedBackup(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) {
		return &stoppingRunner{fakeRunner: f.r, stop: stop}, func() {}, nil
	}
	cmd, b := f.attempt(t)
	out, err := f.s.Execute(ctx, cmd, b, backupRoot(t))
	if err != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || out.GetBackup().GetSnapshotId() != f.r.summary.SnapshotID {
		t.Fatal(out, err)
	}
	if ctx.Err() != nil {
		t.Error("the service read the new snapshot again")
	}
}

// A listing carries the tree of every snapshot, for backups made before the
// daemon reported it.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestSnapshotListingReportsTrees(t *testing.T) {
	f := newFixture(t)
	if err := f.s.root.Mkdir(f.repo.RepositoryId, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
	tree := strings.Repeat("d", 64)
	f.r.page = restic.SnapshotPage{Snapshots: []restic.Snapshot{
		{ID: strings.Repeat("a", 64), Tree: tree, Time: time.Now()}, {ID: strings.Repeat("b", 64), Tree: "D" + tree[1:], Time: time.Now()}}}
	list := f.run(t, f.command(t, &daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000})).Result().GetSnapshots().GetSnapshots()
	if len(list) != 2 || list[0].GetTreeId() != tree || list[1].GetTreeId() != "" {
		t.Fatalf("listed %v", list)
	}
}

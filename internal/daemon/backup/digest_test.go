package backup

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
)

// treeRunner also reads one snapshot, as the production restic runner does.
type treeRunner struct {
	*fakeRunner
	tree string
	err  error
	read []string
}

func (r *treeRunner) CatSnapshot(_ context.Context, _ restic.Repo, id string) (restic.Snapshot, error) {
	r.read = append(r.read, id)
	return restic.Snapshot{ID: id, Tree: r.tree}, r.err
}

// The result of a backup carries the root tree of its snapshot. A tree that
// cannot be read, or that the contract does not allow, is left out and never
// fails the backup.
//
// Task: TASK-0550 AC-01 (SPEC-0006 AC-72)
func TestBackupReportsTheSnapshotTree(t *testing.T) {
	tree := strings.Repeat("0123456789abcdef", 4)
	for name, c := range map[string]struct {
		tree string
		err  error
		want string
	}{
		"tree":       {tree: tree, want: tree},
		"unreadable": {tree: tree, err: errors.New("repository unavailable")},
		"upper case": {tree: strings.ToUpper(tree)},
		"short":      {tree: tree[:63]},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			r := &treeRunner{fakeRunner: f.r, tree: c.tree, err: c.err}
			f.s.o.Factory = func(Mounts, *os.File) (Runner, func(), error) { return r, func() {}, nil }
			cmd, b := f.attempt(t)
			out, err := f.s.Execute(t.Context(), cmd, b, backupRoot(t))
			if err != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(out, err)
			}
			if got := out.GetBackup().GetTreeId(); got != c.want {
				t.Errorf("tree_id %q, want %q", got, c.want)
			}
			if len(r.read) != 1 || r.read[0] != out.GetBackup().GetSnapshotId() {
				t.Errorf("read snapshots %v, want only the new one", r.read)
			}
		})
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

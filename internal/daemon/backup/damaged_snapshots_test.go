package backup

import (
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/restic"
)

// repository registers the node-local repository of the fixture.
func (f *fixture) repository(t *testing.T) {
	t.Helper()
	if err := f.s.root.MkdirAll(path.Join(f.repo.RepositoryId, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RegisterBackupRepository(t.Context(), f.repo.RepositoryId); err != nil {
		t.Fatal(err)
	}
}

// restic forget skips a snapshot that it cannot read. Its damaged file goes; an
// intact one, one that cannot be read and everything else stays, and then the
// command fails, so that the backup does not count as deleted.
//
// Task: TASK-0663 AC-01
func TestForgetRemovesADamagedSnapshot(t *testing.T) {
	intact, err := restic.SnapshotDigest(strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	damaged, neighbor := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, id string
		file     func(f *fixture, name string) error
		outcome  daemonv1.CommandOutcome
		left     bool
	}{
		{"damaged", damaged, func(f *fixture, name string) error { return f.s.root.WriteFile(name, []byte("content"), 0o600) }, daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, false},
		{"empty", damaged, func(f *fixture, name string) error { return f.s.root.WriteFile(name, nil, 0o600) }, daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, false},
		{"gone", damaged, func(*fixture, string) error { return nil }, daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, false},
		{"intact", intact, func(f *fixture, name string) error { return f.s.root.WriteFile(name, []byte("content"), 0o600) }, daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, true},
		{"intact but no snapshot", intact, func(f *fixture, name string) error {
			f.r.garbage = true
			return f.s.root.WriteFile(name, []byte("content"), 0o600)
		}, daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED, false},
		{"unreadable", damaged, func(f *fixture, name string) error { return f.s.root.Mkdir(name, 0o700) }, daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.repository(t)
			name := path.Join(f.repo.RepositoryId, "snapshots", tc.id)
			other := path.Join(f.repo.RepositoryId, "snapshots", neighbor)
			if err := tc.file(f, name); err != nil {
				t.Fatal(err)
			}
			if err := f.s.root.WriteFile(other, []byte("also damaged"), 0o600); err != nil {
				t.Fatal(err)
			}
			res := f.run(t, f.command(t, &daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{tc.id}})).Result()
			if res.GetOutcome() != tc.outcome {
				t.Errorf("outcome %v", res)
			}
			if _, err := f.s.root.Lstat(name); (err == nil) != tc.left || err != nil && !os.IsNotExist(err) {
				t.Errorf("the snapshot is there: %v (%v)", err == nil, err)
			}
			if _, err := f.s.root.Lstat(other); err != nil {
				t.Errorf("a snapshot nobody asked to delete: %v", err)
			}
		})
	}
}

// The lock of a backup that crashed or was killed is in the way of both.
//
// Task: TASK-0679 AC-01
func TestExclusiveCommandsClearStaleLocksFirst(t *testing.T) {
	f := newFixture(t)
	f.repository(t)
	for _, tc := range []struct {
		action any
		want   []string
	}{
		{&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{strings.Repeat("a", 64)}}, []string{"unlock", "forget"}},
		{&daemonv1.PruneRepository{Repository: f.repo}, []string{"unlock", "prune"}},
	} {
		f.r.exclusive = nil
		if res := f.run(t, f.command(t, tc.action)).Result(); res.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !slices.Equal(f.r.exclusive, tc.want) {
			t.Errorf("ran %v, want %v: %v", f.r.exclusive, tc.want, res)
		}
	}
}

// A damaged snapshot is in the listing by its ID alone and does not end it. A
// readable one with tags that the panel refuses comes without them, but with its
// time and its tree. A listing by tag leaves both out.
//
// Task: TASK-0663 AC-03
func TestListingNamesADamagedSnapshot(t *testing.T) {
	tree, tags := strings.Repeat("d", 64), []string{"nightly"}
	ids := []string{strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("e", 64), strings.Repeat("f", 64)}
	for tag, want := range map[string]int{"": 5, "nightly": 1} {
		f := newFixture(t)
		f.repository(t)
		f.r.page = restic.SnapshotPage{Snapshots: []restic.Snapshot{
			{ID: ids[0]},
			{ID: ids[1], Tree: tree, Time: time.Now(), Tags: []string{strings.Repeat("x", 513)}},
			{ID: ids[2], Tree: tree, Time: time.Now(), Tags: make([]string, 33)},
			{ID: ids[3], Tree: tree, Time: time.Now(), Tags: tags},
			{ID: ids[4], Tree: tree, Time: time.Now(), Tags: []string{"two\nlines"}},
		}}
		res := f.run(t, f.command(t, &daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000, Tag: tag})).Result()
		list := res.GetSnapshots().GetSnapshots()
		if len(list) != want {
			t.Fatalf("tag %q: %v", tag, res)
		}
		for i, info := range list {
			readable, tagged := info.GetId() != ids[0], info.GetId() == ids[3]
			if tag == "" && info.GetId() != ids[i] || readable != (info.GetTime() != nil) || readable != (info.GetTreeId() == tree) || tagged != (len(info.GetTags()) == 1) {
				t.Errorf("tag %q: listed %v", tag, info)
			}
		}
	}
}

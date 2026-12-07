//go:build linux && halvo_root && halvo_restic

package backup

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/proto"
)

// Task: TASK-0453 AC-01
// Task: TASK-0453 AC-03
func TestRootCompareBackupRealResticMetadataAndTypeChanges(t *testing.T) {
	f := newFixture(t)
	s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: filepath.Join(f.dir, "native-compare"), ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f.s = s
	init := f.run(t, f.command(t, &daemonv1.InitRepository{Repository: f.repo}))
	if init.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(init.Result())
	}
	root := backupRoot(t)
	for _, dir := range []string{"folder", "plugins"} {
		if err = root.Mkdir(t.Context(), dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, n := range map[string]int{"link": 7, "dir": 11, "folder/old": 13, "plugins/type.jar": 4, "unchanged": 1} {
		if err = root.WriteFile(t.Context(), name, strings.NewReader(strings.Repeat("x", n)), int64(n), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, b := f.attempt(t)
	result, err := s.Execute(t.Context(), c, b, root)
	if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(result, err)
	}
	for _, name := range []string{"link", "dir", "folder", "plugins/type.jar"} {
		if err = root.RemoveAll(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	if err = root.Mkdir(t.Context(), "dir", 0700); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]int{"dir/new": 17, "folder": 19} {
		if err = root.WriteFile(t.Context(), name, strings.NewReader(strings.Repeat("y", n)), int64(n), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Trusted fixture injection only: the production metadata walk never
	// uses the exported descriptor for I/O and never resolves either target.
	data, err := root.DupDataDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	outside := t.TempDir()
	if err = os.WriteFile(filepath.Join(outside, "never-visit"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "plugins/type.jar"} {
		if err = os.Symlink(outside, filepath.Join("/proc/self/fd", strconv.Itoa(int(data.Fd())), name)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := comparisonCommand(f)
	cmd.GetCompareBackup().ServerId = b.ServerId
	cmd.GetCompareBackup().SnapshotId = result.GetBackup().SnapshotId
	compare, err := s.CompareBackup(t.Context(), comparisonRecord(cmd), cmd.GetCompareBackup(), root)
	out := compare.GetCompareBackup()
	if err != nil || compare.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !out.GetComplete() || out.GetChanged() != 4 || out.GetTypeChanged() != 4 || out.GetOnlyInBackup() != 1 || out.GetOnlyInCurrent() != 1 || out.GetBackupBytes() != 36 || out.GetCurrentBytes() != 37 || !slices.Equal(out.GetJarsChanged(), []string{"type.jar"}) || proto.Size(out) > 64<<10 {
		t.Fatalf("comparison=%v error=%v", compare, err)
	}
}

// Task: TASK-0453 AC-03
func TestRootCompareBackupHostileNamesRemainPartialAndUsable(t *testing.T) {
	f := newFixture(t)
	s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: filepath.Join(f.dir, "native-names"), ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f.s = s
	if result := f.run(t, f.command(t, &daemonv1.InitRepository{Repository: f.repo})).Result(); result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(result)
	}
	root := backupRoot(t)
	data, err := root.DupDataDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	// Trusted fixture injection: public file APIs intentionally refuse some
	// of these Linux names, while a running container can create them.
	for _, name := range []string{"a\\b", "tail", "\U00010000", string([]byte{0xff}), strings.Repeat(string([]byte{0xff}), 255), "\ufffd"} {
		path := filepath.Join("/proc/self/fd", strconv.Itoa(int(data.Fd())), name)
		if err = os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Chown(path, s.o.Owner.UID, s.o.Owner.GID); err != nil {
			t.Fatal(err)
		}
	}
	c, b := f.attempt(t)
	result, err := s.Execute(t.Context(), c, b, root)
	if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || result.GetBackup().GetIncomplete() {
		t.Fatal(result, err)
	}
	// These current-only trees exceed the scan bounds before the later tail.
	// Create them after the backup, so snapshot creation itself is unchanged.
	makeComparisonBoundedTree(t, data, 66, 1)
	makeComparisonBoundedTree(t, data, 17, 255)
	cmd := comparisonCommand(f)
	cmd.GetCompareBackup().SnapshotId = result.GetBackup().SnapshotId
	comparison, err := s.CompareBackup(t.Context(), comparisonRecord(cmd), cmd.GetCompareBackup(), root)
	out := comparison.GetCompareBackup()
	if err != nil || comparison.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || out == nil || out.GetComplete() || out.GetChanged() != 0 || out.GetOnlyInBackup() != 0 || out.GetOnlyInCurrent() != 0 || out.GetBackupBytes() != 3 || out.GetCurrentBytes() != 3 {
		t.Fatalf("comparison=%v error=%v", comparison, err)
	}
}

func makeComparisonBoundedTree(t *testing.T, data *os.File, levels, width int) {
	t.Helper()
	// Trusted fixture setup through the pinned data descriptor only.
	tree, err := os.OpenRoot(filepath.Join("/proc/self/fd", strconv.Itoa(int(data.Fd()))))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tree.Close() }()
	for range levels {
		name := strings.Repeat("d", width)
		if err = tree.Mkdir(name, 0755); err != nil {
			t.Fatal(err)
		}
		next, e := tree.OpenRoot(name)
		if e != nil {
			t.Fatal(e)
		}
		if err = tree.Close(); err != nil {
			t.Fatal(err)
		}
		tree = next
	}
	if err = tree.WriteFile("not-emitted", []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
}

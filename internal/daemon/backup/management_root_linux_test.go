//go:build linux && halvo_root && halvo_restic

package backup

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// resticTrees reads snapshot ID to tree with the pinned restic itself.
func resticTrees(t *testing.T, repository, password string) map[string]string {
	t.Helper()
	t.Setenv("PATH", filepath.Dir(pinnedRestic(t)))
	cmd := exec.CommandContext(t.Context(), "restic", "--no-cache", "--no-lock", "snapshots", "--json")
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repository, "RESTIC_PASSWORD="+password)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var snapshots []struct {
		ID   string `json:"id"`
		Tree string `json:"tree"`
	}
	if err = json.Unmarshal(out, &snapshots); err != nil {
		t.Fatal(err)
	}
	trees := map[string]string{}
	for _, s := range snapshots {
		trees[s.ID] = s.Tree
	}
	return trees
}

// AC: SPEC-0006 AC-14
// AC: SPEC-0006 AC-48
func TestRootNativeManagementLifecycleAndCrashResume(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.dir, "native-backups")
	s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: dir, ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wire := func(action any) *daemonv1.Command {
		c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute))}
		switch x := action.(type) {
		case *daemonv1.InitRepository:
			c.Action = &daemonv1.Command_InitRepository{InitRepository: x}
		case *daemonv1.AddRecoveryKey:
			c.Action = &daemonv1.Command_AddRecoveryKey{AddRecoveryKey: x}
		case *daemonv1.WriteRecoveryFile:
			c.Action = &daemonv1.Command_WriteRecoveryFile{WriteRecoveryFile: x}
		case *daemonv1.RemoveRecoveryFile:
			c.Action = &daemonv1.Command_RemoveRecoveryFile{RemoveRecoveryFile: x}
		case *daemonv1.RemoveKey:
			c.Action = &daemonv1.Command_RemoveKey{RemoveKey: x}
		case *daemonv1.RepositoryStats:
			c.Action = &daemonv1.Command_RepositoryStats{RepositoryStats: x}
		case *daemonv1.SampleRestore:
			c.Action = &daemonv1.Command_SampleRestore{SampleRestore: x}
		case *daemonv1.ListSnapshots:
			c.Action = &daemonv1.Command_ListSnapshots{ListSnapshots: x}
		case *daemonv1.ForgetSnapshots:
			c.Action = &daemonv1.Command_ForgetSnapshots{ForgetSnapshots: x}
		case *daemonv1.PruneRepository:
			c.Action = &daemonv1.Command_PruneRepository{PruneRepository: x}
		case *daemonv1.UnlockRepository:
			c.Action = &daemonv1.Command_UnlockRepository{UnlockRepository: x}
		case *daemonv1.DeleteRepository:
			c.Action = &daemonv1.Command_DeleteRepository{DeleteRepository: x}
		default:
			t.Fatal("unsupported native management fixture")
		}
		return c
	}
	run := func(c *daemonv1.Command) *store.Command {
		t.Helper()
		if _, e := s.Submit(t.Context(), c); e != nil {
			t.Fatal(e)
		}
		s.wg.Wait()
		row, e := f.db.Command(t.Context(), c.CommandId)
		if e != nil || row == nil {
			t.Fatal(e)
		}
		return row
	}
	success := func(action any) *daemonv1.CommandResult {
		t.Helper()
		row := run(wire(action))
		if row.Phase != "done" || row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatalf("management %T: %v", action, row.Result())
		}
		return row.Result()
	}
	wrap := func(discriminator byte) ([]byte, string) {
		t.Helper()
		public := make(recovery.PublicKey, 32)
		public[0] = 9
		public[1] = discriminator
		file, e := recovery.Wrap(public, f.repo.RepositoryId, secret.New("public-native-recovery"))
		if e != nil {
			t.Fatal(e)
		}
		file.OriginServerId = ids.New(ids.Server)
		file.CreatedAt = time.Now().UTC().Format(time.RFC3339)
		b, e := json.Marshal(file)
		if e != nil {
			t.Fatal(e)
		}
		return b, file.RecipientFingerprint
	}
	oldFile, oldFingerprint := wrap(0)
	initialized := success(&daemonv1.InitRepository{Repository: f.repo, RecoveryPassword: "public-native-recovery", RecoveryFile: oldFile}).GetManagement()
	if initialized.GetServerKeyId() == "" || initialized.GetRecoveryKeyId() == "" {
		t.Fatal("init omitted key IDs", initialized)
	}
	root := backupRoot(t)
	if err = root.WriteFile(t.Context(), "world.dat", strings.NewReader("native management"), 17, 0600); err != nil {
		t.Fatal(err)
	}
	reported := map[string]string{}
	for range 2 {
		c, b := f.attempt(t)
		out, e := s.Execute(t.Context(), c, b, root)
		if e != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(out, e)
		}
		reported[out.GetBackup().GetSnapshotId()] = out.GetBackup().GetTreeId()
	}
	// Task: TASK-0550 AC-01 (SPEC-0006 AC-72): the trees the backups and the
	// listing report are those of restic snapshots --json.
	want := resticTrees(t, filepath.Join(dir, f.repo.RepositoryId), f.repo.GetPassword())
	if len(want) != 2 || !maps.Equal(reported, want) {
		t.Fatalf("the backups reported %v, restic has %v", reported, want)
	}
	listed := map[string]string{}
	for _, info := range success(&daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000}).GetSnapshots().GetSnapshots() {
		listed[info.GetId()] = info.GetTreeId()
	}
	if !maps.Equal(listed, want) {
		t.Fatalf("the listing reported %v, restic has %v", listed, want)
	}
	first := success(&daemonv1.ListSnapshots{Repository: f.repo, Limit: 1}).GetSnapshots()
	if len(first.GetSnapshots()) != 1 || !first.GetTruncated() || first.GetNextCursor() == "" {
		t.Fatal(first)
	}
	snapshot := first.GetSnapshots()[0].GetId()
	stats := success(&daemonv1.RepositoryStats{Repository: f.repo, Mode: daemonv1.StatsMode_STATS_MODE_RAW_DATA}).GetManagement()
	if stats.GetRawBytes() == 0 || stats.GetBackendBytes() == 0 || stats.GetSnapshotCount() != 2 {
		t.Fatal(stats)
	}
	restore := success(&daemonv1.RepositoryStats{Repository: f.repo, Mode: daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE, SnapshotId: snapshot}).GetManagement()
	if restore.GetRestoreSizeBytes() < 17 || restore.GetRestoreFileCount() < 2 {
		t.Fatal(restore)
	}
	sample := success(&daemonv1.SampleRestore{Repository: f.repo, SnapshotId: snapshot, MaxFiles: 64, MaxBytes: 256 << 20}).GetManagement()
	if !sample.GetSampleOk() || sample.GetSampleFiles() == 0 {
		t.Fatal(sample)
	}
	newFile, newFingerprint := wrap(1)
	rotation := ids.New(ids.RecoveryRotation)
	add := &daemonv1.AddRecoveryKey{Repository: f.repo, RotationId: rotation, NewPassword: "public-native-recovery", NewFile: newFile}
	s.o.Hook = func(point string) error {
		if point == "after:key-add" {
			return ErrCrash
		}
		return nil
	}
	crashed := run(wire(add))
	if crashed.Phase == "done" {
		t.Fatal("key-add fault was not injected")
	}
	if err = s.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.o.Hook = nil
	newKey := success(add).GetManagement().GetKeyId()
	if newKey == "" {
		t.Fatal("rotation omitted key ID")
	}
	success(add)
	keys, err := os.ReadDir(filepath.Join(dir, f.repo.RepositoryId, "keys"))
	if err != nil || len(keys) != 3 {
		t.Fatal("key-add resume duplicated a key", len(keys), err)
	}
	success(&daemonv1.WriteRecoveryFile{Repository: f.repo, File: newFile, Fingerprint: newFingerprint})
	success(&daemonv1.RemoveKey{Repository: f.repo, KeyId: initialized.GetRecoveryKeyId()})
	success(&daemonv1.RemoveRecoveryFile{Repository: f.repo, Fingerprint: oldFingerprint, RotationId: rotation})
	success(&daemonv1.RemoveRecoveryFile{Repository: f.repo, Fingerprint: oldFingerprint, RotationId: rotation})
	success(&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{snapshot}})
	reset := success(&daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000, Cursor: first.GetNextCursor()}).GetSnapshots()
	if !reset.GetCursorReset() || len(reset.GetSnapshots()) != 1 {
		t.Fatal(reset)
	}
	remaining := reset.GetSnapshots()[0].GetId()
	success(&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{remaining}})
	success(&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{remaining}})
	success(&daemonv1.UnlockRepository{Repository: f.repo})
	success(&daemonv1.PruneRepository{Repository: f.repo})

	// Task: TASK-0663 AC-01, AC-03: a damaged snapshot is in the listing by its
	// ID alone and keeps prune from working until the panel forgets it.
	var pair []string
	for range 2 {
		c, b := f.attempt(t)
		out, e := s.Execute(t.Context(), c, b, root)
		if e != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
			t.Fatal(out, e)
		}
		pair = append(pair, out.GetBackup().GetSnapshotId())
	}
	good, damaged := pair[0], pair[1]
	file := filepath.Join(dir, f.repo.RepositoryId, "snapshots", damaged)
	if err = os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, info := range success(&daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000}).GetSnapshots().GetSnapshots() {
		seen[info.GetId()] = info.GetTime() != nil && info.GetTreeId() != ""
	}
	if !maps.Equal(seen, map[string]bool{good: true, damaged: false}) {
		t.Fatal("listed", seen)
	}
	if row := run(wire(&daemonv1.PruneRepository{Repository: f.repo})); row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		t.Fatal("prune with a damaged snapshot", row.Result())
	}
	success(&daemonv1.UnlockRepository{Repository: f.repo})
	success(&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{damaged}})
	success(&daemonv1.PruneRepository{Repository: f.repo})
	if !success(&daemonv1.SampleRestore{Repository: f.repo, SnapshotId: good, MaxFiles: 64, MaxBytes: 256 << 20}).GetManagement().GetSampleOk() {
		t.Fatal("the good snapshot is not restorable")
	}

	// Task: TASK-0679 AC-01: restic crashes on a file this short, in the sandbox
	// too, and the backup leaves its lock.
	content := "fifteen bytes.."
	short, err := restic.SnapshotDigest(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, f.repo.RepositoryId, "snapshots", short), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := func() daemonv1.CommandOutcome {
		t.Helper()
		c, b := f.attempt(t)
		out, e := s.Execute(t.Context(), c, b, root)
		if e != nil {
			t.Fatal(e)
		}
		return out.GetOutcome()
	}
	if row := run(wire(&daemonv1.PruneRepository{Repository: f.repo})); row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		t.Fatal("prune beside a short snapshot", row.Result())
	}
	if got := backup(); got != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED {
		t.Fatal("backup beside a short snapshot", got)
	}
	clear(seen)
	for _, info := range success(&daemonv1.ListSnapshots{Repository: f.repo, Limit: 1000}).GetSnapshots().GetSnapshots() {
		seen[info.GetId()] = info.GetTime() != nil && info.GetTreeId() != ""
	}
	if !maps.Equal(seen, map[string]bool{good: true, short: false}) {
		t.Fatal("listed", seen)
	}
	success(&daemonv1.ForgetSnapshots{Repository: f.repo, SnapshotIds: []string{short}})
	if got := backup(); got != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal("backup after the deletion", got)
	}

	success(&daemonv1.DeleteRepository{Repository: f.repo})
	success(&daemonv1.DeleteRepository{Repository: f.repo})
	if _, err = os.Stat(filepath.Join(dir, f.repo.RepositoryId)); !os.IsNotExist(err) {
		t.Fatal("repository survived deletion", err)
	}
	if _, err = os.Stat(filepath.Join(dir, ".halvo-recovery", f.repo.RepositoryId+"."+newFingerprint+".json")); !os.IsNotExist(err) {
		t.Fatal("recovery sidecar survived repository deletion", err)
	}
}

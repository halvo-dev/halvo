package backup

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func metadataEntries(entries ...fs.MetadataEntry) metadataSource {
	slices.SortFunc(entries, func(a, b fs.MetadataEntry) int { return comparePath(a.Name, b.Name) })
	return func(_ context.Context, visit func(fs.MetadataEntry) error) error {
		for _, e := range entries {
			if err := visit(e); err != nil {
				return err
			}
		}
		return nil
	}
}

// Task: TASK-0453 AC-01
// Task: TASK-0453 AC-03
func TestCompareTypeChangesAndMetadataSemantics(t *testing.T) {
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	backup := []fs.MetadataEntry{
		{Name: "a", Type: "file", Size: 7},
		{Name: "b", Type: "file", Size: 11},
		{Name: "c", Type: "dir"}, {Name: "c/old", Type: "file", Size: 13},
		{Name: "d", Type: "symlink", ModTime: at},
		{Name: "e", Type: "other", ModTime: at},
		{Name: "f", Type: "file", Size: 5, ModTime: at},
		{Name: "g", Type: "file", Size: 9},
		{Name: "plugins", Type: "dir"}, {Name: "plugins/type.jar", Type: "file", Size: 1},
	}
	current := []fs.MetadataEntry{
		{Name: "a", Type: "symlink"},
		{Name: "b", Type: "dir"}, {Name: "b/new", Type: "file", Size: 17},
		{Name: "c", Type: "file", Size: 19},
		{Name: "d", Type: "symlink"}, {Name: "e", Type: "other"},
		{Name: "f", Type: "file", Size: 5, ModTime: at.Add(time.Nanosecond)},
		{Name: "g", Type: "file", Size: 10},
		{Name: "plugins", Type: "dir"}, {Name: "plugins/type.jar", Type: "dir"},
	}
	out, err := mergeComparison(t.Context(), 100, metadataEntries(backup...), metadataEntries(current...))
	if err != nil || !out.GetComplete() || out.GetChanged() != 6 || out.GetTypeChanged() != 4 || out.GetOnlyInBackup() != 1 || out.GetOnlyInCurrent() != 1 || out.GetBackupBytes() != 46 || out.GetCurrentBytes() != 51 || !slices.Equal(out.GetJarsChanged(), []string{"type.jar"}) {
		t.Fatalf("result=%v error=%v", out, err)
	}
	for _, row := range out.TopLevel {
		if (row.Name == "b" || row.Name == "c") && (!row.Directory || row.TypeChanged != 1 || row.Changed != 1) {
			t.Fatal(row)
		}
	}
}

// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-03
func TestComparisonBoundsHostileNamesAndSortedJars(t *testing.T) {
	var backup, current []fs.MetadataEntry
	for i := 99; i >= 0; i-- {
		name := fmt.Sprintf("%03d%s", i, strings.Repeat("x", 248))
		backup = append(backup, fs.MetadataEntry{Name: name, Type: "file", Size: uint64(i)})
		for _, dir := range []string{"plugins", "mods"} {
			jar := fmt.Sprintf("%03d%s.jar", i, strings.Repeat("j", 248))
			backup = append(backup, fs.MetadataEntry{Name: dir + "/old" + jar[3:], Type: "file"})
			current = append(current, fs.MetadataEntry{Name: dir + "/" + jar, Type: "file"})
		}
	}
	// Unique names at the byte ceiling; control/format names affect counts
	// but are omitted from display lists, without a lossy replacement.
	backup = append(backup, fs.MetadataEntry{Name: "bad\nname", Type: "file"}, fs.MetadataEntry{Name: "plugins/hidden\u202e.jar", Type: "file"}, fs.MetadataEntry{Name: "plugins/.jar", Type: "file"})
	out, err := mergeComparison(t.Context(), 10000, metadataEntries(backup...), metadataEntries(current...))
	// Repeated backup names are deliberately refused by the sorted stream.
	if !errors.Is(err, restic.ErrJSON) {
		t.Fatalf("duplicate listing accepted: %v %v", out, err)
	}
	backup = nil
	current = nil
	for i := 0; i < 100; i++ {
		backup = append(backup, fs.MetadataEntry{Name: fmt.Sprintf("%03d%s", i, strings.Repeat("x", 252)), Type: "file"})
		backup = append(backup, fs.MetadataEntry{Name: fmt.Sprintf("plugins/old%03d%s.jar", i, strings.Repeat("j", 245)), Type: "file"})
		current = append(current, fs.MetadataEntry{Name: fmt.Sprintf("mods/new%03d%s.jar", i, strings.Repeat("j", 245)), Type: "file"})
		backup = append(backup, fs.MetadataEntry{Name: fmt.Sprintf("mods/changed%03d.jar", i), Type: "file", Size: 1})
		current = append(current, fs.MetadataEntry{Name: fmt.Sprintf("mods/changed%03d.jar", i), Type: "symlink"})
	}
	backup = append(backup, fs.MetadataEntry{Name: "bad\nname", Type: "file"}, fs.MetadataEntry{Name: "plugins/hidden\u202e.jar", Type: "file"}, fs.MetadataEntry{Name: "plugins/.jar", Type: "file"})
	out, err = mergeComparison(t.Context(), 10000, metadataEntries(backup...), metadataEntries(current...))
	if err != nil || !out.GetComplete() || len(out.TopLevel) != 32 || len(out.JarsOnlyInBackup) != 32 || len(out.JarsOnlyInCurrent) != 32 || len(out.JarsChanged) != 32 || proto.Size(out) > 64<<10 {
		t.Fatalf("bounded result=%v error=%v size=%d", out, err, proto.Size(out))
	}
	if out.TopLevel[0].Name != "mods" || out.TopLevel[1].Name != "plugins" || !slices.IsSorted(out.JarsChanged) || !slices.IsSorted(out.JarsOnlyInCurrent) || !slices.IsSorted(out.JarsOnlyInBackup) {
		t.Fatal(out)
	}
	if slices.Contains(out.JarsOnlyInBackup, ".jar") {
		t.Fatal("jar name violates the frozen schema's minimum length")
	}
	for _, row := range out.TopLevel {
		if !comparisonName(row.Name) {
			t.Fatal("unsafe name", row.Name)
		}
	}
	for _, limit := range []int{1, 2, 100} {
		out, err = mergeComparison(t.Context(), limit, metadataEntries(backup...), metadataEntries(current...))
		if err != nil || out.GetComplete() {
			t.Fatalf("limit=%d result=%v error=%v", limit, out, err)
		}
	}
	for _, name := range []string{"/escape", "../escape", "a/../escape", "a//b", "a\x00b", strings.Repeat("x", 256), strings.Repeat("d/", 64) + "..", strings.Repeat("d/", 64) + strings.Repeat("x", 256)} {
		if _, err = mergeComparison(t.Context(), 10, metadataEntries(fs.MetadataEntry{Name: name, Type: "file"}), metadataEntries()); !errors.Is(err, restic.ErrJSON) {
			t.Fatalf("unsafe path accepted: %q %v", name, err)
		}
	}
	for _, sizes := range [][2]uint64{{math.MaxUint64, 0}, {math.MaxInt64, 1}} {
		_, err = mergeComparison(t.Context(), 10, metadataEntries(fs.MetadataEntry{Name: "a", Type: "file", Size: sizes[0]}, fs.MetadataEntry{Name: "b", Type: "file", Size: sizes[1]}), metadataEntries())
		if !errors.Is(err, restic.ErrJSON) {
			t.Fatalf("unrepresentable byte total accepted: %v", err)
		}
	}
}

type comparisonRunner struct {
	*fakeRunner
	source metadataSource
}

type legacyComparisonGroups struct{ *fakeGroups }

func (g legacyComparisonGroups) Fence(ctx context.Context, id string) error {
	// Exactly the pre-W3/0.91 prefix gate. A bcm_ attempt would make the
	// previous daemon abort startup instead of fencing its orphaned worker.
	if !ids.Valid(ids.BackupAttempt, id) && !ids.Valid(ids.Command, id) && !ids.Valid(ids.Restore, id) && !ids.Valid(ids.BackupDownload, id) {
		return errors.New("legacy backup: invalid attempt")
	}
	return g.fakeGroups.Fence(ctx, id)
}

// Task: TASK-0453 AC-04
func TestCompareBackupRollbackUsesLegacyRecoveryFence(t *testing.T) {
	f := newFixture(t)
	cmd := comparisonCommand(f)
	c := comparisonRecord(cmd)
	if c.Backup.ID != cmd.CommandId {
		t.Fatal("comparison attempt is not its command ID")
	}
	if _, _, err := f.db.Accept(t.Context(), c, cmd.GetExpiresAt().AsTime()); err != nil {
		t.Fatal(err)
	}
	f.g.left = []string{c.Backup.ID}
	f.s.o.Groups = legacyComparisonGroups{f.g}
	if err := f.s.recover(t.Context()); err != nil {
		t.Fatalf("legacy fence rules blocked daemon recovery: %v", err)
	}
	row, err := f.db.Command(t.Context(), c.ID)
	if err != nil || row == nil || row.Phase != "done" || !row.Backup.Fenced || row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || row.Result().GetErrorCode() != "backup_interrupted" {
		t.Fatalf("interrupted comparison not settled: %v %v", row, err)
	}
	if !slices.Contains(f.g.fenced, cmd.CommandId) || slices.Contains(f.g.fenced, cmd.GetCompareBackup().ComparisonId) {
		t.Fatal("legacy recovery used the public ID for fencing", f.g.fenced)
	}
	events, err := f.db.OperationEvents(t.Context(), 0, 100)
	if err != nil || len(events) != 1 || events[0].GetLease().GetAttemptId() != cmd.CommandId || !events[0].GetLease().GetProcessEnded() {
		t.Fatalf("missing command-bound lease proof: %v %v", events, err)
	}
}

func (r comparisonRunner) Ls(ctx context.Context, _ restic.Repo, _ string, _ int, visit func(restic.ListEntry) error) error {
	return r.source(ctx, func(e fs.MetadataEntry) error {
		return visit(restic.ListEntry{Path: "/data/" + e.Name, Type: e.Type, Size: e.Size, ModTime: e.ModTime})
	})
}

func comparisonCommand(f *fixture) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(time.Minute)), Action: &daemonv1.Command_CompareBackup{CompareBackup: &daemonv1.CompareBackup{ComparisonId: "bcm_" + strings.TrimPrefix(ids.New(ids.Command), "cmd_"), ServerId: ids.New(ids.Server), BackupId: ids.New(ids.Backup), SnapshotId: strings.Repeat("a", 64), Repository: f.repo, Lease: &daemonv1.RepositoryLease{LeaseId: ids.New(ids.RepositoryLease), DurationSeconds: 60}, MaxEntries: 1_000_000}}}
}

func comparisonRecord(command *daemonv1.Command) *store.Command {
	b := command.GetCompareBackup()
	return &store.Command{ID: command.CommandId, ServerID: b.ServerId, Action: "compare-backup", Phase: "accepted", ReceivedAt: time.Now(), ExecutionDeadline: command.GetExpiresAt().AsTime(), Backup: &store.BackupAttempt{ID: command.CommandId, RepositoryID: b.Repository.RepositoryId, LeaseID: b.Lease.LeaseId, Epoch: 1, Deadline: time.Now().Add(time.Duration(b.Lease.DurationSeconds) * time.Second)}}
}

func comparisonRoot(t *testing.T, f *fixture) *fs.Root {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.r.configPath), 0700); err != nil {
		t.Fatal(err)
	}
	return backupRoot(t)
}

// Task: TASK-0453 AC-01
// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-04
func TestCompareBackupReadLeaseJournalAndLocalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		root := comparisonRoot(t, f)
		cmd := comparisonCommand(f)
		cmd.ExpiresAt = timestamppb.New(time.Now().Add(time.Hour))
		cmd.GetCompareBackup().Lease.DurationSeconds = 3600
		c := comparisonRecord(cmd)
		if _, _, err := f.db.Accept(t.Context(), c, cmd.ExpiresAt.AsTime()); err != nil {
			t.Fatal(err)
		}
		f.s.o.Factory = func(m Mounts, _ *os.File) (Runner, func(), error) {
			if m.Data != nil || m.Meta != nil || m.AdmitGrowth {
				t.Error("comparison mounted live data or admitted writes")
			}
			return comparisonRunner{f.r, func(ctx context.Context, visit func(fs.MetadataEntry) error) error {
				if err := visit(fs.MetadataEntry{Name: "old", Type: "file", Size: 7}); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}}, func() {}, nil
		}
		start := time.Now()
		result, err := f.s.CompareBackup(t.Context(), c, cmd.GetCompareBackup(), root)
		if err != nil || time.Since(start) != 55*time.Second || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || result.GetCompareBackup() == nil || result.GetCompareBackup().GetComplete() || result.GetCompareBackup().GetOnlyInBackup() != 1 || !result.GetCompletedAt().AsTime().Before(c.Backup.Deadline) {
			t.Fatalf("elapsed=%v result=%v error=%v", time.Since(start), result, err)
		}
		row, err := f.db.Command(t.Context(), c.ID)
		if err != nil || !proto.Equal(row.Result(), result) {
			t.Fatalf("receipt not durable: %v %v", row, err)
		}
		events, err := f.db.OperationEvents(t.Context(), 0, 100)
		if err != nil || len(events) < 2 || !events[len(events)-1].GetLease().GetProcessEnded() || events[len(events)-1].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED || !events[len(events)-1].GetLease().GetDeadline().AsTime().Equal(start.Add(time.Minute)) {
			t.Fatalf("lease events=%v error=%v", events, err)
		}
		if f.s.readers[c.Backup.RepositoryID] != 0 || f.s.active[c.Backup.RepositoryID] != "" {
			t.Fatal("comparison leaked a reader or acquired writer state")
		}
	})
}

// Task: TASK-0453 AC-04
func TestCompareBackupFailureAndCrashRecoveryCarryCapability(t *testing.T) {
	f := newFixture(t)
	root := comparisonRoot(t, f)
	cmd := comparisonCommand(f)
	c := comparisonRecord(cmd)
	f.s.exclusive[c.Backup.RepositoryID] = true
	result, err := f.s.CompareBackup(t.Context(), c, cmd.GetCompareBackup(), root)
	if err != nil || result.GetErrorCode() != "backup_repository_busy" || result.GetCompareBackup() == nil {
		t.Fatalf("failure result=%v error=%v", result, err)
	}
	cmd = comparisonCommand(f)
	c = comparisonRecord(cmd)
	if _, _, err = f.db.Accept(t.Context(), c, cmd.ExpiresAt.AsTime()); err != nil {
		t.Fatal(err)
	}
	if err = f.s.recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	row, err := f.db.Command(t.Context(), c.ID)
	if err != nil || row.Phase != "done" || row.Result().GetErrorCode() != "backup_interrupted" || row.Result().GetCompareBackup() == nil {
		t.Fatalf("recovery=%v error=%v", row, err)
	}
}

// Task: TASK-0453 AC-02
func TestCompareBackupValidation(t *testing.T) {
	f := newFixture(t)
	valid := comparisonCommand(f)
	if validAttempt(valid.GetCompareBackup().ComparisonId) || !validAttempt(valid.CommandId) || validAttempt("bcm_../../escape") {
		t.Fatal("comparison cgroup identity validation failed")
	}
	if _, action, _, err := Validate(valid); err != nil || action != "compare-backup" {
		t.Fatal(action, err)
	}
	for _, mutate := range []func(*daemonv1.CompareBackup){
		func(b *daemonv1.CompareBackup) { b.ComparisonId = "bcm_bad" },
		func(b *daemonv1.CompareBackup) { b.ServerId = "wrong" },
		func(b *daemonv1.CompareBackup) { b.BackupId = "wrong" },
		func(b *daemonv1.CompareBackup) { b.SnapshotId = "--option" },
		func(b *daemonv1.CompareBackup) { b.Lease = nil },
		func(b *daemonv1.CompareBackup) { b.Lease.DurationSeconds = 0 },
		func(b *daemonv1.CompareBackup) { b.MaxEntries = 0 },
		func(b *daemonv1.CompareBackup) { b.MaxEntries = 1_000_001 },
		func(b *daemonv1.CompareBackup) { b.Repository.Password = "" },
	} {
		cmd := proto.Clone(valid).(*daemonv1.Command)
		mutate(cmd.GetCompareBackup())
		if _, _, _, err := Validate(cmd); runtime.Code(err) != "validation_failed" {
			t.Fatal(err)
		}
	}
}

// Task: TASK-0453 AC-03
func TestComparisonUnrepresentableNamesContinueBothStreams(t *testing.T) {
	source := func(bad string) metadataSource {
		return func(_ context.Context, visit func(fs.MetadataEntry) error) error {
			// The last name was a raw invalid byte in the snapshot; JSON's
			// replacement sorts before U+10000, unlike the original raw byte.
			for _, name := range []string{"a\\b", "tail", "\U00010000", bad, bad + "/child"} {
				if err := visit(fs.MetadataEntry{Name: name, Type: "file", Size: 1}); err != nil {
					return err
				}
			}
			return nil
		}
	}
	out, err := mergeComparison(t.Context(), 100, source("\ufffd"), source(string([]byte{0xff})))
	if err != nil || out.GetComplete() || out.GetChanged() != 0 || out.GetOnlyInBackup() != 0 || out.GetOnlyInCurrent() != 0 || out.GetBackupBytes() != 3 || out.GetCurrentBytes() != 3 {
		t.Fatalf("result=%v error=%v", out, err)
	}
	for _, row := range out.TopLevel {
		if strings.ContainsAny(row.Name, "\\\ufffd") {
			t.Fatal(row)
		}
	}
	plain, err := mergeComparison(t.Context(), 100, metadataEntries(fs.MetadataEntry{Name: "a\\b", Type: "file", Size: 3}, fs.MetadataEntry{Name: "tail", Type: "file", Size: 2}), metadataEntries(fs.MetadataEntry{Name: "a\\b", Type: "file", Size: 3}))
	if err != nil || !plain.GetComplete() || plain.GetOnlyInBackup() != 1 || plain.GetChanged() != 0 || plain.GetBackupBytes() != 5 || plain.GetCurrentBytes() != 3 {
		t.Fatalf("backslash treated as separator: %v %v", plain, err)
	}
	// Replacement runes can expand a legal raw-byte component past 255 bytes.
	// Omission at EOF must still allow the peer's remaining valid entries.
	for _, bad := range []string{strings.Repeat("\ufffd", 255), strings.Repeat(string([]byte{0xff}), 255)} {
		out, err = mergeComparison(t.Context(), 100, metadataEntries(fs.MetadataEntry{Name: bad, Type: "file", Size: 99}), metadataEntries(fs.MetadataEntry{Name: "tail", Type: "file", Size: 2}))
		if err != nil || out.GetComplete() || out.GetOnlyInBackup() != 0 || out.GetOnlyInCurrent() != 1 || out.GetBackupBytes() != 0 || out.GetCurrentBytes() != 2 {
			t.Fatalf("expanded name stopped the peer: %v %v", out, err)
		}
	}
}

// Task: TASK-0453 AC-02
// Task: TASK-0453 AC-03
func TestComparisonPathBoundsSkipSubtreesOnBothSides(t *testing.T) {
	for _, tc := range []struct {
		name          string
		levels, width int
	}{{"depth", 65, 1}, {"length", 17, 255}} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []fs.MetadataEntry
			path := ""
			for i := range tc.levels {
				if path != "" {
					path += "/"
				}
				width := tc.width
				if tc.name == "length" && i == tc.levels-1 {
					width = 1 // 4097 bytes, one byte beyond the path bound.
				}
				path += strings.Repeat("d", width)
				entries = append(entries, fs.MetadataEntry{Name: path, Type: "dir"})
			}
			entries = append(entries, fs.MetadataEntry{Name: path + "/not-emitted", Type: "file", Size: 99}, fs.MetadataEntry{Name: "z-tail", Type: "file", Size: 2})
			plain := metadataEntries(fs.MetadataEntry{Name: "z-tail", Type: "file", Size: 2})
			bounded := metadataEntries(entries...)
			for _, sources := range [][2]metadataSource{{bounded, plain}, {plain, bounded}, {bounded, bounded}} {
				out, err := mergeComparison(t.Context(), 1000, sources[0], sources[1])
				if err != nil || out.GetComplete() || out.GetOnlyInBackup() != 0 || out.GetOnlyInCurrent() != 0 || out.GetChanged() != 0 || out.GetBackupBytes() != 2 || out.GetCurrentBytes() != 2 {
					t.Fatalf("result=%v error=%v", out, err)
				}
			}
		})
	}
}

// Task: TASK-0453 AC-04
func TestFailedComparisonClearsAllCounts(t *testing.T) {
	f := newFixture(t)
	c := comparisonRecord(comparisonCommand(f))
	r := f.s.finish(c, &daemonv1.CommandResult{CompareBackup: &daemonv1.CompareBackupOutcome{Complete: true, Changed: 99, BackupBytes: 123, TopLevel: []*daemonv1.CompareTopLevel{{Name: "private"}}, JarsChanged: []string{"secret.jar"}}}, runtime.Failure("backup_timeout"))
	if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetCompareBackup() == nil || !proto.Equal(r.GetCompareBackup(), &daemonv1.CompareBackupOutcome{}) {
		t.Fatal(r)
	}
	for _, name := range []string{"x\u2028.jar", "x\u2029.jar"} {
		if comparisonName(name) {
			t.Fatalf("separator accepted: %q", name)
		}
	}
}

// Task: TASK-0453 AC-03
func FuzzComparisonName(f *testing.F) {
	for _, s := range []string{"plugin.jar", "../../etc/passwd", "x\n.jar", "\u202e.jar", "x\u2028.jar", "x\u2029.jar", "ä.jar", strings.Repeat("x", 256), string([]byte{0xff}), "mods/evil.jar"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if !comparisonName(name) {
			return
		}
		if len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00") || name == "" || name == "." || name == ".." {
			t.Fatalf("unsafe name %q", name)
		}
		for _, r := range name {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("unsafe name %q", name)
			}
		}
	})
}

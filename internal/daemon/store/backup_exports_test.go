package store

import (
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// Task: TASK-0551 AC-01 (SPEC-0006 D124)
func TestBackupExportJournal(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	s, err := Open(ctx, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_800_000_000, 5)
	want := BackupExport{ID: "e1", ServerID: "s", BackupID: "b", RepositoryID: "r", SnapshotID: "n", Size: 7, SHA256: strings.Repeat("a", 64), CreatedAt: at}
	if err = s.AddBackupExport(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err = s.AddBackupExport(ctx, want); err == nil {
		t.Fatal("an export was replaced")
	}
	if err = s.LinkBackupExport(ctx, "d1", "e1", at); err != nil {
		t.Fatal(err)
	}
	if list, e := s.BackupExports(ctx); e != nil || len(list) != 1 || list[0] != want {
		t.Fatal(list, e)
	}
	want.LastUsedAt = at.Add(time.Hour)
	if err = s.UseBackupExport(ctx, "e1", want.LastUsedAt); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(ctx, dir, 1); err != nil {
		t.Fatal(err)
	}
	if list, e := s.BackupExports(ctx); e != nil || len(list) != 1 || list[0] != want {
		t.Fatal("after a restart", list, e)
	}

	// The link outlives its export for a day, so a late token is refused.
	if err = s.RemoveBackupExport(ctx, "e1"); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		after time.Duration
		want  string
	}{{23 * time.Hour, "e1"}, {25 * time.Hour, ""}} {
		if err = s.LinkBackupExport(ctx, "d2", "e2", at.Add(step.after)); err != nil {
			t.Fatal(err)
		}
		if id, e := s.LinkedBackupExport(ctx, "d1"); e != nil || id != step.want {
			t.Fatal(step.after, id, e)
		}
	}
	if id, e := s.LinkedBackupExport(ctx, "unknown"); e != nil || id != "" {
		t.Fatal(id, e)
	}

	// Another enrollment never sees the exports of this one.
	want.ID = "e3"
	if err = s.AddBackupExport(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(ctx, dir, 2); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if list, e := s.BackupExports(ctx); e != nil || len(list) != 0 {
		t.Fatal("an export of another enrollment", list, e)
	}
}

// Progress of a build must not fill the buffer every other event needs while
// the panel is away; the first progress of a download is part of its receipt
// and the end of the build is always kept.
//
// Task: TASK-0551 AC-01
func TestExportProgressLeavesRoomForOtherEvents(t *testing.T) {
	s, err := Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	progress := &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportProgress{ExportProgress: &daemonv1.BackupExportProgress{DownloadId: "d", Bytes: 1}}}
	for range progressLimit + 3 {
		if err = s.CommitOperation(t.Context(), nil, progress); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		n := 0
		for after := uint64(0); ; {
			events, e := s.OperationEvents(t.Context(), after, 128)
			if e != nil {
				t.Fatal(e)
			}
			if len(events) == 0 {
				return n
			}
			n += len(events)
			after = events[len(events)-1].GetSeq()
		}
	}
	if n := count(); n != progressLimit {
		t.Fatalf("%d events, want %d", n, progressLimit)
	}
	ready := &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_ExportReady{ExportReady: &daemonv1.BackupExportReady{DownloadId: "d", ExportId: "e"}}}
	if err = s.CommitOperation(t.Context(), &Command{ID: "c", Action: "download", ReceivedAt: time.Now(), Phase: "done"}, progress); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitOperation(t.Context(), nil, ready); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != progressLimit+2 {
		t.Fatalf("%d events, want the receipt's progress and the end", n)
	}
}

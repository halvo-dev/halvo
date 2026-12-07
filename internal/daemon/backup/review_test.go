package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
)

func restoreMultiTar(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for i := -1; i < n; i++ {
		name := fmt.Sprintf("f-%02d", i)
		content := "payload"
		if i < 0 {
			name = "new"
			content = "restored"
		}
		if err := w.WriteHeader(&tar.Header{Name: "data/" + name, Mode: 0600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRestoreWarningSampleBoundsAndSanitization(t *testing.T) {
	f := newRestoreFixture(t)
	j := &store.RestoreJournal{ServerID: "server"}
	names := []string{"/absolute/target", "../escape", "folder/line\nbreak", "folder/\x1bcontrol", "folder/\u202ebidi\u200b", "folder/" + strings.Repeat("ä", 125)}
	for i := 0; i < 30; i++ {
		names = append(names, fmt.Sprintf("relative/%d", i))
	}
	f.s.recordRestoreSkips(j, 99, names)
	out := restoreOutcome(j)
	if out.GetSkippedAbsoluteSymlinks() != 99 || len(out.GetSkippedSample()) != 16 {
		t.Fatal(out)
	}
	for _, name := range out.GetSkippedSample() {
		if len(name) > 256 || !utf8.ValidString(name) || fs.ValidatePath(name) != nil || strings.HasPrefix(name, "/") {
			t.Fatal(name)
		}
		for _, r := range name {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				t.Fatal("unsafe warning", name)
			}
		}
	}
	f.s.recordRestoreSkips(j, 2, names)
	if len(restoreOutcome(j).GetSkippedSample()) > 2 {
		t.Fatal("sample exceeded warning count")
	}
	f.s.recordRestoreSkips(j, 0, names)
	if len(restoreOutcome(j).GetSkippedSample()) != 0 {
		t.Fatal("zero-count sample was not empty")
	}
}

func TestRestoreFundingCheckpointThrottlingAndPhaseFlush(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	j := &store.RestoreJournal{ServerID: b.ServerId, CommandID: c.ID, FenceID: b.RestoreId, Remaining: 64 << 20}
	h := &restoreHandle{journal: j, checkpointAt: time.Now().Add(time.Hour), checkpointRemaining: j.Remaining}
	if err := f.db.SaveRestore(t.Context(), j, c); err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 100; i++ {
		if err := f.s.checkpointRestoreFunding(h, fs.RestoreFundingProgress{DurableRemainingBytes: (64 << 20) - i*4096}); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := f.db.RestoreFence(t.Context(), b.ServerId)
	if err != nil || stored.Remaining != 64<<20 {
		t.Fatal("small materializations each synced", stored, err)
	}
	if err = f.s.checkpointRestoreFunding(h, fs.RestoreFundingProgress{DurableRemainingBytes: 55 << 20}); err != nil {
		t.Fatal(err)
	}
	stored, err = f.db.RestoreFence(t.Context(), b.ServerId)
	if err != nil || stored.Remaining != 55<<20 {
		t.Fatal("byte threshold did not sync", stored, err)
	}
	h.checkpointAt = time.Now().Add(time.Hour)
	if err = f.s.checkpointRestoreFunding(h, fs.RestoreFundingProgress{DurableRemainingBytes: (55 << 20) - 4096}); err != nil {
		t.Fatal(err)
	}
	if err = f.s.saveRestore(t.Context(), j, c, "verified"); err != nil {
		t.Fatal(err)
	}
	stored, err = f.db.RestoreFence(t.Context(), b.ServerId)
	if err != nil || stored.Remaining != j.Remaining {
		t.Fatal("phase boundary lost remainder", stored, err)
	}
}

func TestRestorePartialPublicationRetryAndLostCursor(t *testing.T) {
	for _, lostCursor := range []bool{false, true} {
		t.Run(fmt.Sprint(lostCursor), func(t *testing.T) {
			f := newRestoreFixture(t)
			f.dump.tar = restoreMultiTar(t, 25)
			f.s.o.Restore.PublishBudget = fs.Budget{Entries: 1}
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			f.s.o.Hook = func(p string) error {
				if p == "restore:publish-step" {
					if lostCursor {
						return ErrCrash
					}
					return runtime.Failure("restore_verification_failed")
				}
				return nil
			}
			r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if lostCursor && !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			if !lostCursor && (err != nil || r.GetErrorCode() != "restore_verification_failed") {
				t.Fatal(r, err)
			}
			j, err := f.db.RestoreFence(t.Context(), b.ServerId)
			if err != nil || j == nil || j.Published {
				t.Fatal("not a partial publication", j, err)
			}
			f.s.o.Hook = nil
			if lostCursor {
				j.PublishCursor = nil
				if err = f.db.SaveRestore(t.Context(), j, nil); err != nil {
					t.Fatal(err)
				}
				f.s.Close()
				o := f.s.o
				s, err := New(t.Context(), o)
				if err != nil {
					t.Fatal(err)
				}
				f.s = s
				t.Cleanup(s.Close)
				f.configure(t)
				if err = recoverAndResume(t, s); err != nil {
					t.Fatal(err)
				}
			} else {
				c2, b2 := f.attempt(t, b.Mode)
				c2.ServerID = b.ServerId
				b2.ServerId = b.ServerId
				b2.BackupId = b.BackupId
				r, err = f.s.ExecuteRestore(t.Context(), c2, b2, restoreTestLimit)
				if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
					t.Fatal(r, err)
				}
			}
			assertPublishedTree(t, f, 25)
		})
	}
}

func TestRestoreRefusalReceiptIsImmutableAcrossRecovery(t *testing.T) {
	f := newRestoreFixture(t)
	c, _ := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.RestoreRefused(c, runtime.Failure("server_busy"))
	if err != nil {
		t.Fatal(err)
	}
	before := append([]byte(nil), c.Backup.Result...)
	if err = f.s.RecoverRestores(t.Context()); err != nil {
		t.Fatal(err)
	}
	stored, err := f.db.Command(t.Context(), c.ID)
	if err != nil || !bytes.Equal(stored.Backup.Result, before) || stored.Phase != "done" || stored.Result().GetErrorCode() != r.GetErrorCode() {
		t.Fatal(stored, err)
	}
}

func TestRestorePublicationReleasesRepositorySlots(t *testing.T) {
	f := newRestoreFixture(t)
	checked := false
	f.s.o.Hook = func(point string) error {
		if point != "restore:publishing" {
			return nil
		}
		checked = true
		select {
		case f.s.localWriter <- struct{}{}:
			<-f.s.localWriter
		default:
			t.Error("publication retained global writer slot")
		}
		f.s.mu.Lock()
		active := f.s.active[f.repo.RepositoryId]
		f.s.mu.Unlock()
		if active != "" {
			t.Error("publication retained repository slot")
		}
		return nil
	}
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || !checked {
		t.Fatal(r, err, checked)
	}
}

func TestRestoreRetainsPublishCauseBeforeReceipt(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return runtime.Failure("restore_verification_failed")
		}
		if p == "restore:failure-journaled" {
			return ErrCrash
		}
		return nil
	}
	if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
		t.Fatal(err)
	}
	f.s.Close()
	o := f.s.o
	o.Hook = nil
	s, err := New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	if err = recoverAndResume(t, s); err != nil {
		t.Fatal(err)
	}
	stored, err := f.db.Command(t.Context(), c.ID)
	if err != nil || stored.Result().GetErrorCode() != "restore_verification_failed" {
		t.Fatal(stored.Result(), err)
	}
}

func TestRestoreUnfinishedRecoveryPastDeadline(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.o.Hook = func(p string) error {
		if p == "restore:publishing" {
			return ErrCrash
		}
		return nil
	}
	if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
		t.Fatal(err)
	}
	c.Backup.Deadline = time.Now().Add(-time.Minute)
	if err := f.db.CommitOperation(t.Context(), c, nil); err != nil {
		t.Fatal(err)
	}
	f.s.Close()
	o := f.s.o
	o.Hook = nil
	s, err := New(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	if err = recoverAndResume(t, s); err != nil {
		t.Fatal(err)
	}
	stored, err := f.db.Command(t.Context(), c.ID)
	if err != nil || stored.Result().GetErrorCode() != "restore_timeout" {
		t.Fatal(stored.Result(), err)
	}
	if j, err := f.db.RestoreFence(t.Context(), b.ServerId); err != nil || j == nil || !j.Failed {
		t.Fatal(j, err)
	}
}

func TestRestoreLeftoverFenceFailureDoesNotStopServiceStartup(t *testing.T) {
	f := newRestoreFixture(t)
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	f.s.Close()
	f.g.mu.Lock()
	f.g.left = []string{b.RestoreId}
	f.g.fail = true
	f.g.mu.Unlock()
	s, err := New(t.Context(), f.s.o)
	if err != nil {
		t.Fatal("restore cgroup stopped node startup", err)
	}
	f.s = s
	t.Cleanup(s.Close)
	f.configure(t)
	if err = s.RecoverRestores(t.Context()); err != nil {
		t.Fatal(err)
	}
	j, err := f.db.RestoreFence(t.Context(), b.ServerId)
	if err != nil || j == nil || !j.Blocked {
		t.Fatal("unfenced orphan was not quarantined", j, err)
	}
	stored, err := f.db.Command(t.Context(), c.ID)
	if err != nil || len(stored.Backup.Result) != 0 {
		t.Fatal("unproven process got a terminal receipt", stored, err)
	}
}

func TestRestoreRefusesZeroSizeOrDiskLimit(t *testing.T) {
	for _, kind := range []string{"size", "limit"} {
		t.Run(kind, func(t *testing.T) {
			f := newRestoreFixture(t)
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			limit := restoreTestLimit
			if kind == "size" {
				b.RestoreSize = 0
			} else {
				limit = 0
			}
			r, err := f.s.ExecuteRestore(t.Context(), c, b, limit)
			if err != nil || r.GetErrorCode() != "validation_failed" {
				t.Fatal(r, err)
			}
			if j, err := f.db.RestoreFence(t.Context(), b.ServerId); err != nil || j != nil {
				t.Fatal("refusal left an admission/fence", j, err)
			}
		})
	}
}

func TestRestoreReportsSkippedAbsoluteSymlinks(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	for _, reboot := range []bool{false, true} {
		t.Run(fmt.Sprint(reboot), func(t *testing.T) {
			f := newRestoreFixture(t)
			var data bytes.Buffer
			w := tar.NewWriter(&data)
			if err := w.WriteHeader(&tar.Header{Name: "data/new", Mode: 0600, Size: 8}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte("restored")); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 21; i++ {
				if err := w.WriteHeader(&tar.Header{Name: fmt.Sprintf("data/skip-%02d", i), Typeflag: tar.TypeSymlink, Linkname: "/host/never-leak-target", Mode: 0777}); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			f.dump.tar = data.Bytes()
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			if reboot {
				f.s.o.Hook = func(p string) error {
					if p == "restore:quota-restored" {
						return ErrCrash
					}
					return nil
				}
			}
			r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
			if reboot {
				if !errors.Is(err, ErrCrash) {
					t.Fatal(err)
				}
				f.s.Close()
				o := f.s.o
				o.Hook = nil
				s, e := New(t.Context(), o)
				if e != nil {
					t.Fatal(e)
				}
				f.s = s
				t.Cleanup(s.Close)
				f.configure(t)
				if err = recoverAndResume(t, s); err != nil {
					t.Fatal(err)
				}
				stored, e := f.db.Command(t.Context(), c.ID)
				if e != nil {
					t.Fatal(e)
				}
				r = stored.Result()
			}
			if err != nil && !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			if r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || r.GetRestore().GetSkippedAbsoluteSymlinks() != 21 || len(r.GetRestore().GetSkippedSample()) != 16 {
				t.Fatal(r)
			}
			if got, e := os.ReadFile(filepath.Join(f.data, "new")); e != nil || string(got) != "restored" {
				t.Fatal(string(got), e)
			}
			if _, e := os.Lstat(filepath.Join(f.data, "skip-00")); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("absolute link was published", e)
			}
		})
	}
	if strings.Contains(logs.String(), "never-leak-target") || logs.Len() > 4096 {
		t.Fatal("unbounded warning or leaked absolute target")
	}
}

func TestRestoreCompletedCheckpointIsRecognizedAndMapped(t *testing.T) {
	for _, completed := range []bool{false, true} {
		err := &fs.RestoreCheckpointError{OperationCompleted: completed}
		if restoreEffectCompleted(err) != completed || runtime.Code(restoreExtractionError(err)) != "backup_failed" {
			t.Fatal(err, completed)
		}
	}
}

func assertPublishedTree(t *testing.T, f *restoreFixture, n int) {
	t.Helper()
	if b, err := os.ReadFile(filepath.Join(f.data, "new")); err != nil || string(b) != "restored" {
		t.Fatal(string(b), err)
	}
	if _, err := os.Stat(filepath.Join(f.data, "old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old file survived replace", err)
	}
	for i := 0; i < n; i++ {
		if b, err := os.ReadFile(filepath.Join(f.data, fmt.Sprintf("f-%02d", i))); err != nil || string(b) != "payload" {
			t.Fatal(i, string(b), err)
		}
	}
}

func recoverAndResume(t *testing.T, s *Service) error {
	t.Helper()
	if err := s.RecoverRestores(t.Context()); err != nil {
		return err
	}
	rows, err := s.o.Store.RestoreFences(t.Context())
	if err != nil {
		return err
	}
	for _, j := range rows {
		c, e := s.o.Store.Command(t.Context(), j.CommandID)
		if e != nil {
			return e
		}
		if j.Blocked || (c != nil && len(c.Backup.Result) > 0) {
			continue
		}
		if _, e = s.ResumeRestore(t.Context(), j.ServerID); e != nil {
			return e
		}
	}
	return nil
}

func TestRestoreCleanupIgnoresOwnedSealRecord(t *testing.T) {
	for _, deletion := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "deletion"}[deletion], func(t *testing.T) {
			f, h := verifiedRestoreForPublication(t)
			ctx := store.WithTempOwner(t.Context(), h.journal.FenceID)
			if err := f.db.Manifest().Reserve(ctx, h.journal.ServerID, h.journal.Stage.Name+".restore-seal", fs.TempKind("restore-seal-v1")); err != nil && !errors.Is(err, fs.ErrExists) {
				t.Fatal(err)
			}
			f.s.o.Hook = nil
			var err error
			if deletion {
				err = f.s.DeleteRestore(t.Context(), h.journal.ServerID)
			} else {
				c, e := f.db.Command(t.Context(), h.journal.CommandID)
				if e != nil {
					t.Fatal(e)
				}
				err = f.s.cleanAndLower(t.Context(), h.journal, c, h)
			}
			if err != nil {
				t.Fatal("auxiliary seal was treated as staging", err)
			}
		})
	}
}

func TestRestoreCompletedRecoveryPastDeadline(t *testing.T) {
	for _, point := range []string{"publish-step", "cleanup-done", "released", "quota-restored"} {
		t.Run(point, func(t *testing.T) {
			f := newRestoreFixture(t)
			c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
			f.s.o.Hook = func(p string) error {
				if p == "restore:"+point {
					return ErrCrash
				}
				return nil
			}
			if _, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit); !errors.Is(err, ErrCrash) {
				t.Fatal(err)
			}
			c.Backup.Deadline = time.Now().Add(-time.Minute)
			if err := f.db.CommitOperation(t.Context(), c, nil); err != nil {
				t.Fatal(err)
			}
			f.s.Close()
			o := f.s.o
			o.Hook = nil
			s, err := New(t.Context(), o)
			if err != nil {
				t.Fatal(err)
			}
			f.s = s
			t.Cleanup(s.Close)
			f.configure(t)
			calls := []int64{}
			s.o.Restore.SetLimit = func(_ context.Context, _ string, n int64) error { calls = append(calls, n); f.kernel = n; return nil }
			if err = recoverAndResume(t, s); err != nil {
				t.Fatal(err)
			}
			row, err := f.db.Command(t.Context(), c.ID)
			if err != nil || row.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
				t.Fatal(row.Result(), err)
			}
			if point == "quota-restored" || point == "released" {
				if len(calls) > 0 {
					t.Fatal("completed quota window was reapplied", calls)
				}
			}
			events, e := f.db.OperationEvents(t.Context(), 0, 128)
			if e != nil {
				t.Fatal(e)
			}
			if len(events) == 0 || events[len(events)-1].GetLease().GetKind() != daemonv1.LeaseEventKind_LEASE_EVENT_KIND_ENDED {
				t.Fatal("completed restore was reported killed at deadline", events)
			}
			if got, err := os.ReadFile(filepath.Join(f.data, "new")); err != nil || string(got) != "restored" {
				t.Fatal(string(got), err)
			}
		})
	}
}

func TestRestoreExtractionErrorMapping(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code string
	}{{fs.ErrNoSpace, "restore_space_insufficient"}, {fs.ErrQuotaExceeded, "restore_space_insufficient"}, {fs.ErrLimitExceeded, "restore_verification_failed"}, {restoreCheckpointError{errors.New("journal")}, "backup_failed"}} {
		if got := runtime.Code(restoreExtractionError(tt.err)); got != tt.code {
			t.Fatal(got, tt.code)
		}
	}
	f := newRestoreFixture(t)
	f.dump.err = runtime.Failure("backup_target_unavailable")
	c, b := f.attempt(t, daemonv1.RestoreMode_RESTORE_MODE_REPLACE)
	r, err := f.s.ExecuteRestore(t.Context(), c, b, restoreTestLimit)
	if err != nil || r.GetErrorCode() != "backup_target_unavailable" {
		t.Fatal(r, err)
	}
}

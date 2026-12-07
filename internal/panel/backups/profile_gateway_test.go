package backups_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/recovery"
)

// lossyProfiles publishes like DiskBackend, then loses the outcome: either
// the acknowledgement (an error after the write) or the panel itself (the
// context is canceled after the write, so nothing can be recorded).
type lossyProfiles struct {
	backups.DiskBackend
	loseAck bool
	crash   context.CancelFunc
	names   []string
}

func (l *lossyProfiles) WriteProfile(ctx context.Context, t backups.Target, name string, data []byte) error {
	l.names = append(l.names, name)
	if err := l.DiskBackend.WriteProfile(ctx, t, name, data); err != nil {
		return err
	}
	switch {
	case l.crash != nil:
		l.crash()
		return context.Canceled
	case l.loseAck:
		return errors.New("response lost")
	}
	return nil
}

// restart returns a fresh Service over the same database and backend: the
// writer keeps no profile state in memory.
func restart(t *testing.T, w *world, backend backups.Backend) *backups.Service {
	t.Helper()
	d := w.s.Deps
	d.Backend = backend
	s, err := backups.NewService(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func recordedProfiles(t *testing.T, w *world) []string {
	t.Helper()
	rows, err := w.p.Pool.Query(t.Context(), `SELECT name FROM backups.profile_files WHERE location=$1 ORDER BY name`, w.target)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func pendingProfile(t *testing.T, w *world) *string {
	t.Helper()
	var name *string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT pending_name FROM backups.profile_locations WHERE location=$1`, w.target).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// SPEC-0006 D119 (TASK-0415 review): the identity of a gateway write is
// stored before the external write; a lost acknowledgement is retried with
// the same name and bytes and then recorded, so retention sees the file.
// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-04
func TestProfileGatewayLostAcknowledgementIsReconciled(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	lossy := &lossyProfiles{loseAck: true}
	w.s.Backend = lossy
	writeProfiles(t, w)
	files := profileFiles(t, w.root)
	if len(files) != 1 || len(recordedProfiles(t, w)) != 0 {
		t.Fatalf("after a lost ack: files %v recorded %v", files, recordedProfiles(t, w))
	}
	if p := pendingProfile(t, w); p == nil || *p != files[0] {
		t.Fatalf("pending identity %v, published %v", p, files)
	}
	data, err := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	// The retry, after the backoff and a restart, publishes the same file.
	lossy.loseAck = false
	w.p.Clock.Advance(time.Minute)
	if err := restart(t, w, lossy).WriteProfiles(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := profileFiles(t, w.root); !slices.Equal(got, files) {
		t.Fatalf("retry published %v, want %v", got, files)
	}
	again, _ := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[0]))
	if string(again) != string(data) || lossy.names[0] != lossy.names[1] {
		t.Fatal("retry changed the file's identity")
	}
	if rec := recordedProfiles(t, w); !slices.Equal(rec, files) || pendingProfile(t, w) != nil {
		t.Fatalf("recorded %v pending %v", rec, pendingProfile(t, w))
	}
}

// A crash between the external write and the commit leaves the pending
// identity; the restarted panel records it, and retention over restarts
// keeps exactly the newest 30 plus the oldest of everything published.
// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-04
func TestProfileGatewayCrashBeforeRecordKeepsRetention(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	lossy := &lossyProfiles{}
	s := restart(t, w, lossy)
	var first string
	for day := range backups.ProfileKeep + 6 {
		ctx := t.Context()
		if day%7 == 3 {
			// Crash right after the publish: nothing can be recorded.
			c, cancel := context.WithCancel(ctx)
			lossy.crash = cancel
			ctx = c
		}
		_ = s.WriteProfiles(ctx)
		if lossy.crash != nil {
			lossy.crash = nil
			if pendingProfile(t, w) == nil {
				t.Fatalf("day %d: crash lost the pending identity", day)
			}
			s = restart(t, w, lossy)
			if err := s.WriteProfiles(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if day == 0 {
			first = profileFiles(t, w.root)[0]
		}
		if pendingProfile(t, w) != nil {
			t.Fatalf("day %d: pending left after the retry", day)
		}
		w.p.Clock.Advance(backups.ProfileMaxAge)
	}
	files := profileFiles(t, w.root)
	rec := recordedProfiles(t, w)
	if len(files) != backups.ProfileKeep+1 || !slices.Equal(files, rec) || !slices.Contains(files, first) {
		t.Fatalf("on disk %d %v, recorded %d", len(files), files, len(rec))
	}
}

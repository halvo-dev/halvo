package backups_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/shared/restic"
)

// brokenRunner fails CatSnapshot per snapshot, and every listing after the
// first one with relist.
type brokenRunner struct {
	*runner
	cat    map[string]error
	onCat  func(id string)
	relist error
	lists  int
}

func (r *brokenRunner) ListSnapshotIDs(ctx context.Context, repo backups.Repo, fn func(string) error) error {
	if r.lists++; r.lists > 1 && r.relist != nil {
		return r.relist
	}
	return r.runner.ListSnapshotIDs(ctx, repo, fn)
}

func (r *brokenRunner) CatSnapshot(ctx context.Context, repo backups.Repo, id string) (backups.Snapshot, error) {
	if r.onCat != nil {
		r.onCat(id)
	}
	if err := r.cat[id]; err != nil {
		return backups.Snapshot{}, err
	}
	return r.runner.CatSnapshot(ctx, repo, id)
}

// threeSnapshots is a gateway repository with unknown snapshots b, c and d.
func (w *world) threeSnapshots(t *testing.T) (string, *brokenRunner) {
	t.Helper()
	r := w.repository(t)
	for _, id := range []string{taggedSnapshot, untaggedSnapshot, attemptSnapshot} {
		w.runner.snapshots[id] = backups.Snapshot{ID: id, Tree: digestTree, Time: w.p.Clock.Now(), Tags: []string{"nightly"}}
	}
	broken := &brokenRunner{runner: w.runner, cat: map[string]error{}}
	w.s.Runner = broken
	return r.ID, broken
}

func (w *world) cursors(t *testing.T, repository string) (n int) {
	t.Helper()
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.snapshot_cursors WHERE repository_id=$1`, repository).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// One damaged snapshot between two good ones does not end the scan. It is
// evidence by its ID alone, and a later scan that can read it completes it. One
// that is readable but has too many or too long tags is evidence without them,
// and is not reported as damaged.
//
// Task: TASK-0644 AC-01, TASK-0663 AC-03
func TestGatewayScanGoesOnAfterADamagedSnapshot(t *testing.T) {
	const damaged = "|none|0001-01-01T00:00:00Z"
	for _, tc := range []struct {
		name     string
		readable bool
		damage   func(w *world, r *brokenRunner)
	}{
		{"unreadable", false, func(_ *world, r *brokenRunner) {
			r.cat[untaggedSnapshot] = errors.Join(restic.ErrSnapshot, restic.ErrJSON)
		}},
		{"too-many-tags", true, func(w *world, _ *brokenRunner) {
			w.runner.snapshots[untaggedSnapshot] = backups.Snapshot{ID: untaggedSnapshot, Time: w.p.Clock.Now(), Tags: slices.Repeat([]string{"secret-tag"}, 33)}
		}},
		{"long-tag", true, func(w *world, _ *brokenRunner) {
			w.runner.snapshots[untaggedSnapshot] = backups.Snapshot{ID: untaggedSnapshot, Time: w.p.Clock.Now(), Tags: []string{"secret-tag" + strings.Repeat("x", 512)}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 5)
			id, broken := w.threeSnapshots(t)
			good := "nightly|none|" + w.p.Clock.Now().UTC().Format(time.RFC3339)
			whole := w.runner.snapshots[untaggedSnapshot]
			tc.damage(w, broken)
			log := w.captureLog(t)
			if err := w.s.ScanSnapshots(t.Context(), id); err != nil {
				t.Fatalf("the damaged snapshot failed the scan: %v", err)
			}
			untagged := strings.TrimPrefix(good, "nightly")
			first, reports := damaged, 1
			if tc.readable {
				first, reports = untagged, 0
			}
			w.wantEvidence(t, id, map[string]string{taggedSnapshot: good, untaggedSnapshot: first, attemptSnapshot: good})
			if w.cursors(t, id) != 1 {
				t.Error("the scan stored no cursor")
			}
			if got := log.String(); strings.Count(got, "snapshots that cannot be read") != reports || strings.Count(got, `"count":1`) != reports || strings.Contains(got, "secret-tag") {
				t.Errorf("logged %s", got)
			}
			if tc.readable {
				return
			}

			broken.cat = nil
			w.runner.snapshots[untaggedSnapshot] = whole
			if err := w.s.ScanSnapshots(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			w.wantEvidence(t, id, map[string]string{taggedSnapshot: good, untaggedSnapshot: good, attemptSnapshot: good})
		})
	}
}

// A snapshot that was forgotten between the listing and the read is no evidence.
//
// Task: TASK-0644 AC-01
func TestGatewayScanSkipsASnapshotForgottenMeanwhile(t *testing.T) {
	w := opsWorld(t, 5)
	id, broken := w.threeSnapshots(t)
	broken.cat[untaggedSnapshot] = restic.ErrSnapshot
	broken.onCat = func(snapshot string) {
		if snapshot == untaggedSnapshot {
			delete(w.runner.snapshots, snapshot)
		}
	}
	if err := w.s.ScanSnapshots(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	good := "nightly|none|" + w.p.Clock.Now().UTC().Format(time.RFC3339)
	w.wantEvidence(t, id, map[string]string{taggedSnapshot: good, attemptSnapshot: good})
}

// A fault of the repository still fails the scan: nothing is stored for the
// snapshot and the cursor stays, so the next run starts at the same place.
//
// Task: TASK-0644 AC-02
func TestGatewayScanFailsWithTheRepository(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cat, relist error
		stop        bool
	}{
		{name: "unreachable", cat: restic.ErrSnapshot, relist: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}},
		{name: "wrong-password", cat: &restic.Error{Code: apierrors.BackupFailed, ExitCode: 12}},
		{name: "missing-repository", cat: &restic.Error{Code: apierrors.BackupTargetUnavailable, ExitCode: 10}},
		{name: "timeout", cat: &restic.Error{Code: apierrors.BackupTimeout, ExitCode: -1}},
		{name: "stopped", cat: restic.ErrSnapshot, relist: context.Canceled, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := opsWorld(t, 5)
			id, broken := w.threeSnapshots(t)
			broken.cat[untaggedSnapshot], broken.relist = tc.cat, tc.relist
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.stop {
				broken.onCat = func(snapshot string) {
					if snapshot == untaggedSnapshot {
						cancel()
					}
				}
			}
			if err := w.s.ScanSnapshots(ctx, id); err == nil {
				t.Fatal("the scan finished")
			}
			var stored int
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.suspicious_snapshots WHERE repository_id=$1 AND snapshot_id=$2`, id, untaggedSnapshot).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 || w.cursors(t, id) != 0 {
				t.Errorf("stored %d entries and %d cursors", stored, w.cursors(t, id))
			}
		})
	}
}

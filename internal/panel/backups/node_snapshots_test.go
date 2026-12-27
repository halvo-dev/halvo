package backups_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups"
)

var (
	taggedSnapshot   = strings.Repeat("b", 64)
	untaggedSnapshot = strings.Repeat("c", 64)
	attemptSnapshot  = strings.Repeat("d", 64)
)

// wantEvidence checks the suspicious snapshots of the repository, both the rows
// and what the admin list shows, as "tags|attempt|time" per snapshot.
func (w *world) wantEvidence(t *testing.T, repository string, want map[string]string) {
	t.Helper()
	rows, err := w.p.Pool.Query(t.Context(), `SELECT snapshot_id,array_to_string(tags,','),coalesce(attempt_tag,'none'),time FROM backups.suspicious_snapshots WHERE repository_id=$1`, repository)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, tags, attempt string
		var at time.Time
		if err := rows.Scan(&id, &tags, &attempt, &at); err != nil {
			t.Fatal(err)
		}
		got[id] = tags + "|" + attempt + "|" + at.UTC().Format(time.RFC3339)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("stored %v, want %v", got, want)
	}
	for id, row := range want {
		if got[id] != row {
			t.Errorf("snapshot %s…: stored %q, want %q", id[:4], got[id], row)
		}
	}
	list, err := w.s.ListSuspicious(t.Context(), w.subj, openapi.ListSuspiciousBackupsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Data) != len(want) {
		t.Errorf("the list shows %d entries, want %d", len(list.Data), len(want))
	}
	for _, x := range list.Data {
		// The API promises an array, so an empty list must not become null.
		if x.SnapshotId == nil || x.Tags == nil || strings.Join(x.Tags, ",") != strings.Split(want[*x.SnapshotId], "|")[0] {
			t.Errorf("the list shows %+v", x)
		}
	}
}

// A snapshot without tags is evidence like any other: the scan finishes, it is
// stored with an empty tag list, and the entries around it are stored as before.
//
// Task: TASK-0636 AC-01
func TestScanStoresASnapshotWithoutTags(t *testing.T) {
	const attempt = "halvo:attempt=att_1"
	listed := []struct {
		id   string
		tags []string
	}{{digestSnapshot, []string{"halvo:backup=known"}}, {taggedSnapshot, []string{"nightly", "manual"}}, {untaggedSnapshot, nil}, {attemptSnapshot, []string{"halvo:backup=x", attempt}}}
	want := func(w *world) map[string]string {
		at := w.p.Clock.Now().UTC().Format(time.RFC3339)
		return map[string]string{
			taggedSnapshot: "nightly,manual|none|" + at, untaggedSnapshot: "|none|" + at, attemptSnapshot: "halvo:backup=x," + attempt + "|att_1|" + at,
		}
	}
	t.Run("node", func(t *testing.T) {
		w := opsWorld(t, 5)
		r := nodeRepository(t, w)
		w.oldBackups(t, r.ID, digestSnapshot)
		if err := w.scan(t, r.ID, "run"); err == nil {
			t.Fatal("the scan finished without the node")
		}
		res := w.nodeListing(t, r.ID, nil)
		for _, x := range listed {
			res.Snapshots.Snapshots = append(res.Snapshots.Snapshots, &daemonv1.SnapshotInfo{Id: x.id, Time: timestamppb.New(w.p.Clock.Now()), Tags: x.tags})
		}
		if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
			t.Fatal(found, err)
		}
		if err := w.scan(t, r.ID, "run"); err != nil {
			t.Fatalf("the untagged snapshot failed the scan: %v", err)
		}
		w.wantEvidence(t, r.ID, want(w))
	})
	t.Run("gateway", func(t *testing.T) {
		w := opsWorld(t, 5)
		r := w.repository(t)
		w.oldBackups(t, r.ID, digestSnapshot)
		for _, x := range listed {
			w.runner.snapshots[x.id] = backups.Snapshot{ID: x.id, Tree: digestTree, Time: w.p.Clock.Now(), Tags: slices.Clone(x.tags)}
		}
		if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
			t.Fatalf("the untagged snapshot failed the scan: %v", err)
		}
		w.wantEvidence(t, r.ID, want(w))
	})
}

// A listing entry without a time does not refuse the node's report either. It
// gets the zero time, which is what restic's own output without a time gives
// for a gateway repository. A time that is present but invalid makes the listing
// invalid: its command fails, and nothing of it is stored (TASK-0661).
//
// Task: TASK-0636 AC-01
func TestScanStoresASnapshotWithoutTime(t *testing.T) {
	const zero = "0001-01-01T00:00:00Z"
	t.Run("node", func(t *testing.T) {
		w := opsWorld(t, 5)
		r := nodeRepository(t, w)
		if err := w.scan(t, r.ID, "run"); err == nil {
			t.Fatal("the scan finished without the node")
		}
		res := w.nodeListing(t, r.ID, nil)
		res.Snapshots.Snapshots = []*daemonv1.SnapshotInfo{
			{Id: taggedSnapshot, Time: timestamppb.New(w.p.Clock.Now()), Tags: []string{"nightly"}},
			{Id: untaggedSnapshot, Time: &timestamppb.Timestamp{Nanos: -1}},
		}
		if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
			t.Fatalf("the invalid time refused the report: %v %v", found, err)
		}
		if state := w.str(t, `SELECT state FROM backups.management_commands WHERE command_id=$1`, res.CommandId); state != "failed" {
			t.Fatalf("a listing with an invalid time is %s, want failed", state)
		}
		w.wantEvidence(t, r.ID, nil)
		// The scan asks the node again.
		w.p.Clock.Advance(time.Minute)
		if err := w.scan(t, r.ID, "run"); err == nil {
			t.Fatal("the scan finished with the refused listing")
		}
		listed := res.Snapshots.Snapshots
		res = w.nodeListing(t, r.ID, nil)
		res.Snapshots.Snapshots = listed
		listed[0].Time, listed[1].Time = timestamppb.New(w.p.Clock.Now()), nil
		if found, err := w.applyListing(t, w.node, 1, res); !found || err != nil {
			t.Fatalf("the missing time refused the report: %v %v", found, err)
		}
		if err := w.scan(t, r.ID, "run"); err != nil {
			t.Fatal(err)
		}
		w.wantEvidence(t, r.ID, map[string]string{taggedSnapshot: "nightly|none|" + w.p.Clock.Now().UTC().Format(time.RFC3339), untaggedSnapshot: "|none|" + zero})
	})
	t.Run("gateway", func(t *testing.T) {
		w := opsWorld(t, 5)
		r := w.repository(t)
		w.runner.snapshots[untaggedSnapshot] = backups.Snapshot{ID: untaggedSnapshot, Tree: digestTree}
		if err := w.s.ScanSnapshots(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
		w.wantEvidence(t, r.ID, map[string]string{untaggedSnapshot: "|none|" + zero})
	})
}

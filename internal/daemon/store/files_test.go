package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// D38, D44: the manifest records a name durably before creation, refuses a
// recorded name, confirms identities, tags the owner of the entry (D48) and
// survives a restart.
func TestManifestRecordsConfirmsOwnsAndSurvivesRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	m := s.Manifest()
	ctx := context.Background()
	if err := m.Reserve(WithTempOwner(ctx, "fop_1"), "root", "extract-1", fs.TempStaging); err != nil {
		t.Fatal(err)
	}
	if err := m.Reserve(ctx, "root", "extract-1", fs.TempStaging); !errors.Is(err, fs.ErrExists) {
		t.Fatal("recorded name reserved twice", err)
	}
	if err := m.Reserve(ctx, "root", "upload-1", fs.TempFile); err != nil {
		t.Fatal(err)
	}
	created := time.Now()
	if err := m.Confirm(ctx, "root", "extract-1", "1-2", "1-1", created); err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm(ctx, "root", "missing", "1-2", "1-1", created); err == nil {
		t.Fatal("confirm of an unrecorded name")
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	m = s.Manifest()
	all, err := m.List(ctx, "root")
	if err != nil || len(all) != 2 || !all[0].Confirmed() || all[0].ID != "1-2" || all[0].ParentID != "1-1" || !all[0].Created.Equal(created) || all[1].Confirmed() {
		t.Fatal(all, err)
	}
	owned, err := m.Owned(ctx, "root", "fop_1")
	if err != nil || len(owned) != 1 || owned[0].Name != "extract-1" {
		t.Fatal("owner tag", owned, err)
	}
	if none, _ := m.Owned(ctx, "root", ""); len(none) != 0 {
		t.Fatal("empty owner matched")
	}
	if err = m.Forget(ctx, "root", "extract-1"); err != nil {
		t.Fatal(err)
	}
	if all, _ = m.List(ctx, "root"); len(all) != 1 {
		t.Fatal(all)
	}
}

// A new enrollment epoch starts the revocation state over (the next Hello
// catches up from 0); the same epoch keeps it.
func TestRevocationStateResetsOnANewEpoch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := context.Background()
	if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: "u", AuthVersion: 3}, {Seq: 3, UserID: "u", AuthVersion: 4}}, 0, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	w, err := s.Watermark(ctx)
	if err != nil || w.Cursor != 1 || w.MaxSeen != 3 || len(w.Seen) != 1 || w.Users["u"] != 4 {
		t.Fatal(w, err)
	}
	_ = s.Close()
	s = openTest(t, dir, 2)
	if w, _ = s.Watermark(ctx); w.Cursor != 0 || w.MaxSeen != 0 || len(w.Seen) != 0 || len(w.Users) != 0 || !w.Restarted {
		t.Fatal("not reset", w)
	}
}

// Prune: finished operations after 24 h, revocation commands after 7 days,
// watermark rows 30 days after their last change.
func TestPruneFilesRetention(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	ctx := context.Background()
	now := time.Now()
	old := &FileOperation{ID: "fop_old", ServerID: "s", State: OpSucceeded, CreatedAt: now.Add(-48 * time.Hour), FinishedAt: now.Add(-25 * time.Hour)}
	recent := &FileOperation{ID: "fop_new", ServerID: "s", State: OpFailed, CreatedAt: now, FinishedAt: now}
	for _, op := range []*FileOperation{old, recent} {
		if err := s.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: "u", AuthVersion: 2}}, 0, nil, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	if op, _ := s.FileOperation(ctx, "fop_old"); op != nil {
		t.Fatal("finished operation kept")
	}
	if op, _ := s.FileOperation(ctx, "fop_new"); op == nil {
		t.Fatal("recent operation pruned")
	}
	if w, _ := s.Watermark(ctx); len(w.Users) != 0 {
		t.Fatal("old watermark kept")
	}
}

// Review S3 (D49): a used download jti survives a daemon restart until its
// token can no longer verify; expired entries are pruned.
func TestSingleUseSurvivesRestartUntilExpiry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := context.Background()
	if err := s.SingleUse().Record(ctx, "jti-live", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SingleUse().Record(ctx, "jti-old", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openTest(t, dir, 1)
	if err := s.SingleUse().Record(ctx, "jti-live", time.Now().Add(time.Hour)); !errors.Is(err, tokens.ErrReplay) {
		t.Fatal("replay after a restart accepted", err)
	}
	if err := s.SingleUse().Record(ctx, "jti-old", time.Now().Add(time.Hour)); err != nil {
		t.Fatal("expired entry not pruned", err)
	}
}

// previousFileOperation is FileOperation as the release before TASK-0576
// writes and reads it, member by member.
type previousFileOperation struct {
	ID              string
	ServerID        string
	Kind            string
	State           string
	PendingState    string `json:",omitempty"`
	ErrorType       string `json:",omitempty"`
	Inputs          []string
	Destination     string
	Format          string `json:",omitempty"`
	Target          string `json:",omitempty"`
	DenylistBypass  bool   `json:",omitempty"`
	UserID          string
	AuthVersion     uint64
	GrantGeneration uint64
	JTI             string
	Entries         int64
	ProcessedBytes  int64
	TotalBytes      int64
	Skipped         int64
	CreatedAt       time.Time
	StartedAt       time.Time `json:",omitzero"`
	FinishedAt      time.Time `json:",omitzero"`
	CleanupSteps    int       `json:",omitempty"`
	LastCleanupAt   time.Time `json:",omitzero"`
}

func previousOperation(state string) previousFileOperation {
	at := time.Unix(1_800_000_000, 0).UTC()
	return previousFileOperation{ID: "fop_1", ServerID: "srv_1", Kind: "extract", State: state, PendingState: OpFailed, ErrorType: "operation_canceled",
		Inputs: []string{"in.zip"}, Destination: "plugins", UserID: "usr_1", AuthVersion: 2, GrantGeneration: 3, JTI: "tok_1",
		Entries: 9, ProcessedBytes: 90, TotalBytes: -1, Skipped: 4, CreatedAt: at, StartedAt: at, CleanupSteps: 1, LastCleanupAt: at}
}

// After a rollback the previous release reads the record of a merge: it knows
// the state and what to clean up, and ignores the rest.
//
// Task: TASK-0576 AC-02
func TestPreviousReleaseReadsMergeRecords(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	ctx := context.Background()
	want := previousOperation(OpCleaning)
	op := &FileOperation{ID: want.ID, ServerID: want.ServerID, Kind: want.Kind, State: want.State, PendingState: want.PendingState, ErrorType: want.ErrorType,
		Inputs: want.Inputs, Destination: want.Destination, UserID: want.UserID, AuthVersion: want.AuthVersion, GrantGeneration: want.GrantGeneration, JTI: want.JTI,
		Entries: want.Entries, ProcessedBytes: want.ProcessedBytes, TotalBytes: want.TotalBytes, Skipped: want.Skipped, CreatedAt: want.CreatedAt,
		StartedAt: want.StartedAt, CleanupSteps: want.CleanupSteps, LastCleanupAt: want.LastCleanupAt,
		Mode: ExtractMerge, Phase: PhasePublishing, Published: 3, Partial: true, SkippedBy: &SkippedEntries{Links: 1, Specials: 1, Conflicts: 1, Denied: 1}}
	if err := s.UpdateFileOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	var data []byte
	if err := s.db.QueryRowContext(ctx, "SELECT data FROM file_operations WHERE id=?", op.ID).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Mode", "Phase", "Published", "Partial", "SkippedBy"} {
		if !strings.Contains(string(data), `"`+name+`":`) {
			t.Fatalf("the record has no %s: %s", name, data)
		}
	}
	var got previousFileOperation
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v\n got %+v\nwant %+v", err, got, want)
	}
}

// This release reads the record the previous one wrote: without a mode it is
// an extraction into a new directory, and nothing claims to be partial.
//
// Task: TASK-0576 AC-02
func TestMergeFieldsAreAbsentFromEarlierRecords(t *testing.T) {
	t.Parallel()
	s := openTest(t, t.TempDir(), 1)
	ctx := context.Background()
	old := previousOperation(OpRunning)
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO file_operations VALUES (?,?,?,?,?,?)", old.ID, old.ServerID, old.State, old.CreatedAt.UnixNano(), 0, data); err != nil {
		t.Fatal(err)
	}
	open, err := s.FileOperations(ctx, "", time.Time{}, 10)
	if err != nil || len(open) != 1 {
		t.Fatal(open, err)
	}
	op := open[0]
	if op.Mode != "" || op.Phase != "" || op.Published != 0 || op.Partial || op.SkippedBy != nil {
		t.Fatalf("merge fields out of nowhere: %+v", op)
	}
	// Written again unchanged, the record is the one the previous release wrote.
	if again, err := json.Marshal(op); err != nil || string(again) != string(data) {
		t.Fatalf("%v\n got %s\nwant %s", err, again, data)
	}
}

// S-09, S-11: however many arrive at once, one user gets MaxSlowPerUser slow
// operations and the node MaxSlowOperations. The others are not affected, and
// a restart keeps the count.
// Task: TASK-0576 AC-01
func TestAttackSlowOperationsAtOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openTest(t, dir, 1)
	ctx := context.Background()
	insert := func(s *Store, user string, slow bool) error {
		return s.InsertFileOperation(ctx, &FileOperation{ID: ids.New(ids.FileOperation), ServerID: ids.New(ids.Server), UserID: user, Kind: "compress", State: OpQueued, CreatedAt: time.Now(), Slow: slow}, 32)
	}
	var wg sync.WaitGroup
	var got [6]atomic.Int32
	for user := range got {
		for range 3 * MaxSlowPerUser {
			wg.Go(func() {
				if err := insert(s, strconv.Itoa(user), true); err == nil {
					got[user].Add(1)
				} else if !errors.Is(err, ErrOperationSlot) {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	var node int32
	for user := range got {
		n := got[user].Load()
		if node += n; n > MaxSlowPerUser {
			t.Errorf("user %d has %d", user, n)
		}
	}
	if node != MaxSlowOperations {
		t.Errorf("%d on the node", node)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, dir, 1)
	if err := insert(s, "new", true); !errors.Is(err, ErrOperationSlot) {
		t.Error("the count is lost", err)
	}
	if err := insert(s, "new", false); err != nil {
		t.Error("an operation that is not slow", err)
	}
	// A place is free when its operation is final, not while it cleans up.
	ops, err := s.FileOperations(ctx, "", time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		if !op.Slow {
			continue
		}
		op.State = OpCleaning
		if err = s.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err = insert(s, "new", true); !errors.Is(err, ErrOperationSlot) {
			t.Error("cleaning gives the place back", err)
		}
		op.State, op.FinishedAt = OpFailed, time.Now()
		if err = s.UpdateFileOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err = insert(s, "new", true); err != nil {
			t.Error("the place is not free again", err)
		}
		break
	}
}

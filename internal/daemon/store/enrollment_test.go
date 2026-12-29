package store

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/tokens"
	"golang.org/x/sys/unix"
)

func enrolled(t *testing.T, dir, key string, epoch uint64) *Store {
	t.Helper()
	s, err := OpenEnrolled(t.Context(), dir, Enrollment{Epoch: epoch, Key: []byte(key)}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// use is what a daemon has done when it stops: events with a part confirmed,
// revocations with one behind a gap, an export, and what is not of the
// enrollment.
func use(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	for range 4 {
		if err := errors.Join(s.Commit(ctx, &Server{ID: "server"}, []*Command{{ID: "command", Phase: "done", CompletedAt: time.Now()}}, &daemonv1.ServerStateChanged{ServerId: "server"}),
			s.CommitOperation(ctx, nil, &daemonv1.OperationEvent{})); err != nil {
			t.Fatal(err)
		}
	}
	appendN(t, s, 4)
	batch(t, s)
	_, _, err := s.ApplyRevocations(ctx, []RevocationEntry{{Seq: 1, UserID: "user", AuthVersion: 5}, {Seq: 3, ServerID: "server", GrantGeneration: 4}}, 0, nil, time.Now())
	if err := errors.Join(err, s.FinishRevocationRestart(ctx), s.Ack(ctx, s.Epoch(), 3), s.AckOperation(ctx, s.Epoch(), 3), s.AckActivity(ctx, s.Epoch(), 3, 0),
		s.AddBackupExport(ctx, BackupExport{ID: "export"}), s.SingleUse().Record(ctx, "used", time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
}

// state is what use has left of the enrollment: "used", "new" after a reset.
func state(t *testing.T, s *Store) string {
	t.Helper()
	ctx := t.Context()
	seq, ack, err := s.Cursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := s.OperationEvents(ctx, 0, 128)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Watermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exports, err := s.BackupExports(ctx)
	if err != nil {
		t.Fatal(err)
	}
	servers, commands, _, err := s.Snapshot(ctx)
	if err != nil || len(servers) != 1 || len(commands) != 1 {
		t.Errorf("servers %v, commands %v, %v", servers, commands, err)
	}
	if err := s.SingleUse().Record(ctx, "used", time.Now().Add(time.Hour)); !errors.Is(err, tokens.ErrReplay) {
		t.Error("a used token is accepted again:", err)
	}
	c := cursor(t, s)
	switch {
	case seq == 4 && ack == 3 && len(operations) == 1 && c.Seq == 4 && c.Ack == 3 && c.Buffered == 1 && w.Cursor == 1 && w.MaxSeen == 3 && len(w.Seen) == 1 && w.Users["user"] == 5 && w.Servers["server"] == 4 && !w.Restarted && len(exports) == 1:
		return "used"
	case seq == 0 && ack == 0 && len(operations) == 0 && c == (ActivityCursor{Epoch: s.Epoch()}) && w.Cursor == 0 && w.MaxSeen == 0 && len(w.Seen)+len(w.Users)+len(w.Servers) == 0 && w.Restarted && len(exports) == 0:
		return "new"
	}
	t.Errorf("events %d/%d, operations %v, activity %+v, revocations %+v, exports %v", ack, seq, operations, c, w, exports)
	return "mixed"
}

// A restored panel counts the enrollments from its dump, so the next one has a
// lower number than the store, the same or a higher one. The store starts again
// with every one of them, and with nothing else.
//
// Task: TASK-0715 AC-01, AC-03
func TestTheStoreStartsAgainWithEveryEnrollment(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		key    string
		epoch  uint64
		noFile bool // the first start after an update of halvod
		want   string
	}{
		"a restart":                 {key: "a", epoch: 7, want: "used"},
		"a higher number":           {key: "b", epoch: 8, want: "new"},
		"a lower number":            {key: "b", epoch: 5, want: "new"},
		"the same number":           {key: "b", epoch: 7, want: "new"},
		"update":                    {key: "a", epoch: 7, noFile: true, want: "used"},
		"update, a higher number":   {key: "b", epoch: 8, noFile: true, want: "new"},
		"update, one lower number":  {key: "b", epoch: 6, noFile: true, want: "new"},
		"update, only the number":   {key: "b", epoch: 7, noFile: true, want: "used"},
		"another key and number, 1": {key: "c", epoch: 1, want: "new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := enrolled(t, dir, "a", 7)
			use(t, s)
			_ = s.Close()
			if tc.noFile {
				if err := os.Remove(filepath.Join(dir, EnrollmentFile)); err != nil {
					t.Fatal(err)
				}
			}
			for _, start := range []string{"the first start", "the second start"} { // the second resets nothing
				s = enrolled(t, dir, tc.key, tc.epoch)
				if got := state(t, s); got != tc.want {
					t.Fatalf("%s: the store is %s, want %s", start, got, tc.want)
				}
				_ = s.Close()
			}
			s = enrolled(t, dir, tc.key, tc.epoch)
			event := &daemonv1.ServerStateChanged{ServerId: "server"}
			want := uint64(5)
			if tc.want == "new" {
				want = 1
			}
			if err := s.Commit(t.Context(), nil, nil, event); err != nil || event.GetSeq() != want || event.GetEpoch() != tc.epoch {
				t.Fatalf("the next event is %v, %v, want number %d", event, err, want)
			}
			_ = s.Close()
			s = enrolled(t, dir, tc.key, tc.epoch)
			if seq, _, err := s.Cursor(t.Context()); err != nil || seq != want {
				t.Fatalf("a later start: event %d, %v, want %d", seq, err, want)
			}
		})
	}
}

// A link of an earlier enrollment opens nothing, also if the new one has the
// same number.
//
// Task: TASK-0615, TASK-0715 AC-03
func TestALinkEndsWithItsEnrollment(t *testing.T) {
	t.Parallel()
	for name, epoch := range map[string]uint64{"a lower number": 6, "the same number": 7, "a higher number": 8} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, now := t.TempDir(), time.Now()
			s := enrolled(t, dir, "a", 7)
			link, _ := newLink(t, addServer(t, s), now.Add(time.Hour))
			if err := s.AddLinkToken(t.Context(), link, now); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			s = enrolled(t, dir, "b", epoch)
			if got, err := s.LinkToken(t.Context(), link.Hash, now); err != nil || got != nil {
				t.Errorf("the link is still known: %v, %v", got, err)
			}
			if ok, err := s.RedeemLinkToken(t.Context(), link, now); err != nil || ok {
				t.Errorf("the link was redeemed: %v, %v", ok, err)
			}
		})
	}
}

// node.json and node.key of an earlier enrollment, for example from a backup of
// the node, do not take the store. The present files go on with it as if nothing
// had been, and a new enrollment helps as well.
//
// Task: TASK-0715 AC-03
func TestAnEarlierEnrollmentDoesNotTakeTheStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_ = enrolled(t, dir, "a", 5).Close()
	_ = enrolled(t, dir, "b", 6).Close()
	s := enrolled(t, dir, "c", 7)
	use(t, s)
	_ = s.Close()
	for _, e := range []Enrollment{{5, []byte("a")}, {6, []byte("b")}, {7, []byte("a")}, {8, []byte("b")}} {
		if s, err := OpenEnrolled(t.Context(), dir, e, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrEarlierEnrollment) {
			t.Fatalf("%s %d: %v, %v", e.Key, e.Epoch, s, err)
		}
	}
	s = enrolled(t, dir, "c", 7)
	if got := state(t, s); got != "used" {
		t.Fatal("the store of the present enrollment is", got)
	}
	_ = s.Close()
	if got := state(t, enrolled(t, dir, "d", 6)); got != "new" {
		t.Fatal("after a new enrollment the store is", got)
	}
}

// The enrollments from before the update are in no file, so their node.json and
// node.key look like those of a new one: the store starts again, and the present
// files are then the earlier ones. A new enrollment is the way out, as the error
// and the operator page say.
//
// Task: TASK-0715 AC-03
func TestAnEnrollmentFromBeforeTheUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_ = openTest(t, dir, 5).Close() // the older halvod with enrollment a
	s := openTest(t, dir, 6)        // and with b
	use(t, s)
	_ = s.Close()
	for range 2 {
		s = enrolled(t, dir, "b", 6)
		if got := state(t, s); got != "used" {
			t.Fatal("after the update the store is", got)
		}
		_ = s.Close()
	}
	s = enrolled(t, dir, "a", 5)
	if got := state(t, s); got != "new" {
		t.Fatal("with the files from before the update the store is", got)
	}
	_ = s.Close()
	if _, err := OpenEnrolled(t.Context(), dir, Enrollment{6, []byte("b")}, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrEarlierEnrollment) || !strings.Contains(err.Error(), "halvod enroll --force") {
		t.Fatal("the present files:", err)
	}
	if got := state(t, enrolled(t, dir, "c", 7)); got != "new" {
		t.Fatal("after a new enrollment the store is", got)
	}
}

// An older halvod does not know the file: it goes by the number, and writes the
// store as before. When a newer one runs again, the file speaks of an enrollment
// that the store has left.
//
// Task: TASK-0715 AC-03
func TestAnOlderHalvodInBetween(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_ = enrolled(t, dir, "a", 5).Close()
	s := openTest(t, dir, 5) // as the older one does it
	use(t, s)
	_ = s.Close()
	s = enrolled(t, dir, "a", 5)
	if got := state(t, s); got != "used" {
		t.Fatal("after an older halvod the store is", got)
	}
	_ = s.Close()
	s = openTest(t, dir, 6) // enrolled again
	if got := state(t, s); got != "new" {
		t.Fatal("under an older halvod the store is", got)
	}
	if err := s.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = enrolled(t, dir, "b", 6)
	if seq, _, err := s.Cursor(t.Context()); err != nil || seq != 1 {
		t.Fatal("the events of the present enrollment are gone:", seq, err)
	}
	_ = s.Close()
	if _, err := OpenEnrolled(t.Context(), dir, Enrollment{5, []byte("a")}, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrEarlierEnrollment) {
		t.Fatal("the enrollment before the older halvod:", err)
	}
}

// halvod ends after the reset of the store and before the file is written.
//
// Task: TASK-0715 AC-01
func TestTheResetIsInterrupted(t *testing.T) {
	t.Parallel()
	for _, epoch := range []uint64{5, 7, 8} {
		t.Run(strconv.FormatUint(epoch, 10), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := enrolled(t, dir, "a", 7)
			use(t, s)
			_ = s.Close()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			before, err := root.ReadFile(EnrollmentFile)
			if err != nil {
				t.Fatal(err)
			}
			_ = enrolled(t, dir, "b", epoch).Close()
			if err := root.WriteFile(EnrollmentFile, before, 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				s = enrolled(t, dir, "b", epoch)
				if got := state(t, s); got != "new" || s.Epoch() != epoch {
					t.Fatalf("the store is %s with number %d", got, s.Epoch())
				}
				_ = s.Close()
			}
			if _, err := OpenEnrolled(t.Context(), dir, Enrollment{7, []byte("a")}, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrEarlierEnrollment) {
				t.Fatal("the enrollment before:", err)
			}
		})
	}
}

// daemon.db is lost, for example removed because it was damaged. The versions
// that revoked a credential are gone with it, so the store says so until the
// panel has sent them again, whatever the enrollment is.
//
// Task: TASK-0715 AC-01
func TestALostStoreHasNoVersions(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]Enrollment{
		"the same enrollment": {7, []byte("a")},
		"a higher number":     {8, []byte("b")},
		"a lower number":      {5, []byte("b")},
		"the same number":     {7, []byte("b")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := enrolled(t, dir, "a", 7)
			use(t, s)
			_ = s.Close()
			if err := os.Remove(filepath.Join(dir, "daemon.db")); err != nil {
				t.Fatal(err)
			}
			for _, start := range []string{"the first start", "the second start"} {
				s = enrolled(t, dir, string(e.Key), e.Epoch)
				if w, err := s.Watermark(t.Context()); err != nil || !w.Restarted || len(w.Users)+len(w.Servers) != 0 {
					t.Errorf("%s: %+v, %v", start, w, err)
				}
				_ = s.Close()
			}
		})
	}
}

// The store is from before one of its tables. Whoever adds it, the daemon or a
// command, gives it the number of the store: with another one the next start
// would take the store for that of another enrollment.
//
// Task: TASK-0715 AC-02
func TestAMissingTableGetsTheNumberOfTheStore(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"operation_meta", "activity_state", "revocation_meta"} {
		for _, command := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, command %t", table, command), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				s := enrolled(t, dir, "a", 7)
				use(t, s)
				if _, err := s.db.ExecContext(t.Context(), "DROP TABLE "+table); err != nil {
					t.Fatal(err)
				}
				_ = s.Close()
				if command {
					beside, err := OpenBeside(t.Context(), dir)
					if err != nil {
						t.Fatal(err)
					}
					_ = beside.Close()
				}
				s = enrolled(t, dir, "a", 7)
				numbers, err := s.epochs(t.Context())
				if err != nil || !allEqual(numbers, 7) {
					t.Error("the numbers are", numbers, err)
				}
				seq, _, err := s.Cursor(t.Context())
				if err != nil || seq != 4 {
					t.Error("the store started again: event", seq, err)
				}
				if w, err := s.Watermark(t.Context()); err != nil || w.Restarted {
					t.Errorf("the store started again: %+v, %v", w, err)
				}
			})
		}
	}
}

// The reset is one transaction: an error leaves the store as it was, and halvod
// does not start.
//
// Task: TASK-0715 AC-01
func TestTheResetIsAllOrNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := enrolled(t, dir, "a", 7)
	use(t, s)
	exec := func(q string) {
		t.Helper()
		if _, err := s.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER fail BEFORE UPDATE ON revocation_meta BEGIN SELECT RAISE(ABORT,'no'); END")
	_ = s.Close()
	if _, err := OpenEnrolled(t.Context(), dir, Enrollment{6, []byte("b")}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("no error")
	}
	s = enrolled(t, dir, "a", 7) // and the lock is free again
	if got := state(t, s); got != "used" {
		t.Fatal("the store is", got)
	}
}

// Only one daemon has the store. A second one, started by hand after halvod
// enroll --force, must not reset it under the first.
//
// Task: TASK-0715 AC-02
func TestASecondDaemonDoesNotGetTheStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := enrolled(t, dir, "a", 7)
	use(t, s)
	if _, err := OpenEnrolled(t.Context(), dir, Enrollment{8, []byte("b")}, slog.New(slog.DiscardHandler)); !errors.Is(err, ErrInUse) {
		t.Fatal(err)
	}
	if got := state(t, s); got != "used" {
		t.Fatal("the store is", got)
	}
}

// A command on a node that has no store yet leaves one that belongs to no
// enrollment. Every halvod takes it, also an older one.
//
// Task: TASK-0715 AC-02
func TestACommandBeforeTheFirstStart(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(*testing.T, string) *Store{
		"this halvod":     func(t *testing.T, dir string) *Store { return enrolled(t, dir, "a", 7) },
		"an older halvod": func(t *testing.T, dir string) *Store { return openTest(t, dir, 7) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "state")
			s, err := OpenBeside(t.Context(), dir)
			if err != nil || s.Epoch() != 0 {
				t.Fatal(s, err)
			}
			_ = s.Close()
			s = start(t, dir)
			event := &daemonv1.ServerStateChanged{}
			if err := s.Commit(t.Context(), nil, nil, event); err != nil || event.GetSeq() != 1 || event.GetEpoch() != 7 {
				t.Fatal(event, err)
			}
			beside, err := OpenBeside(t.Context(), dir)
			if err != nil || beside.Epoch() != 7 {
				t.Fatal(beside, err)
			}
			_ = beside.Close()
		})
	}
}

// The daemon writes all the time. A command that wanted to write as well when it
// opens the store would let a transaction of the daemon fail, so with nothing to
// add it only reads.
//
// Task: TASK-0715 AC-02
func TestACommandOpensTheStoreWithoutWriting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := enrolled(t, dir, "a", 7)
	for _, id := range []string{"write", "alias"} { // the second has the key of the first
		c, _, err := s.Accept(t.Context(), &Command{ID: id, ServerID: "server", ReceivedAt: time.Now(), Console: &ConsoleWrite{Key: "key"}}, time.Now().Add(time.Hour))
		if err != nil || (c.Console.AliasOf != "") != (id == "alias") {
			t.Fatal(c, err)
		}
	}
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), "UPDATE meta SET seq=seq"); err != nil { // the only one who may write now
		t.Fatal(err)
	}
	beside, err := OpenBeside(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := beside.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// Close gives the state directory back even while a child process that is just
// being started still has a copy of the lock.
//
// Task: TASK-0715 AC-02
func TestCloseReleasesTheStateDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := enrolled(t, dir, "a", 7)
	child, err := unix.Dup(int(s.lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(child) }()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenEnrolled(t.Context(), dir, Enrollment{7, []byte("a")}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollmentFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, EnrollmentFile)
	_ = enrolled(t, dir, "a", 7).Close()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	for _, damaged := range []string{"", "{", "{}", `{"key":"a"}`} {
		if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenEnrolled(t.Context(), dir, Enrollment{7, []byte("a")}, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), EnrollmentFile) {
			t.Fatalf("%q: %v", damaged, err)
		}
	}
	// The file does not grow without end.
	var o owner
	for i := range uint64(2 * maxEarlier) {
		o = o.next(Enrollment{i + 1, []byte(strconv.FormatUint(i, 10))})
	}
	if last := (Enrollment{Key: []byte(strconv.Itoa(2*maxEarlier - 2))}).Fingerprint(); len(o.Earlier) != maxEarlier || o.Earlier[maxEarlier-1] != last {
		t.Fatalf("%d earlier ones, the last is %s, want %s", len(o.Earlier), o.Earlier[len(o.Earlier)-1], last)
	}
}

package revocation

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newAuthority(t *testing.T, s *store.Store) *Authority {
	t.Helper()
	a, err := New(context.Background(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

type closeRecorder struct {
	mu      sync.Mutex
	reasons []error
	at      []time.Time
}

func (c *closeRecorder) close(reason error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reasons = append(c.reasons, reason)
	c.at = append(c.at, time.Now())
}

func (c *closeRecorder) count() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reasons) }
func (c *closeRecorder) last() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reasons) == 0 {
		return nil
	}
	return c.reasons[len(c.reasons)-1]
}

func userEntry(seq uint64, user string, av uint64) store.RevocationEntry {
	return store.RevocationEntry{Seq: seq, UserID: user, AuthVersion: av}
}

// AC-30 (D42): push 11 before 10 is applied at once; the cursor stays at 9
// until 10 arrives, then advances to 11; the cursor and watermark commit
// together and survive a restart; the next Hello resends nothing below 11.
// AC: SPEC-0003 AC-30
func TestOutOfOrderPushesAdvanceOnlyOverContiguousSeqs(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	a := newAuthority(t, s)
	a.HelloApplied()
	ctx := context.Background()
	alice, bob := ids.New(ids.User), ids.New(ids.User)
	var batch []store.RevocationEntry
	for seq := uint64(1); seq <= 9; seq++ {
		batch = append(batch, userEntry(seq, bob, seq))
	}
	if err := a.Apply(ctx, batch, 9, nil); err != nil {
		t.Fatal(err)
	}
	rec := &closeRecorder{}
	unregister := a.Register(Session{UserID: alice, ServerID: ids.New(ids.Server), AuthVersion: 1, GrantGeneration: 1, Close: rec.close})
	defer unregister()
	if err := a.Apply(ctx, []store.RevocationEntry{userEntry(11, alice, 2)}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if a.Cursor() != 9 || rec.count() != 1 || !errors.Is(rec.last(), ErrRevoked) {
		t.Fatal("seq 11 not applied at once, or the cursor moved over the gap", a.Cursor(), rec.count())
	}
	if err := a.Apply(ctx, []store.RevocationEntry{userEntry(10, bob, 10)}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if a.Cursor() != 11 {
		t.Fatal("cursor did not advance over 10 and 11", a.Cursor())
	}
	// Durable: a restart loads cursor and watermark.
	_ = s.Close()
	s2 := openStore(t, dir)
	b := newAuthority(t, s2)
	if b.Cursor() != 11 {
		t.Fatal("cursor not durable", b.Cursor())
	}
	if av, _ := b.Watermark(alice, ""); av != 2 {
		t.Fatal("watermark not durable", av)
	}
	// Versions only (D47): av equal to the watermark passes, below fails.
	b.HelloApplied()
	if b.Check(Session{UserID: alice, AuthVersion: 2, GrantGeneration: 1}) != nil || !errors.Is(b.Check(Session{UserID: alice, AuthVersion: 1, GrantGeneration: 1}), ErrRevoked) {
		t.Fatal("version comparison")
	}
	// Server-scoped versions.
	srv := ids.New(ids.Server)
	if err := b.Apply(ctx, []store.RevocationEntry{{Seq: 12, ServerID: srv, GrantGeneration: 3}}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(b.Check(Session{UserID: bob, ServerID: srv, AuthVersion: 10, GrantGeneration: 2}), ErrRevoked) || b.Check(Session{UserID: bob, ServerID: srv, AuthVersion: 10, GrantGeneration: 3}) != nil {
		t.Fatal("grant_generation comparison")
	}
}

// AC-30, review S6: a gap below max seen older than 60 s triggers a
// reconnect (catch-up) but closes nothing; server-scoped entries of other
// nodes leave such gaps on purpose. A catch-up closes the gap; only a gap
// that outlives the offline bound makes the state not fresh and closes the
// sessions; an entry that affects a session closes it at once.
// AC: SPEC-0003 AC-30
func TestGapTriggersCatchUpAndClosesOnlyAtTheOfflineBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openStore(t, t.TempDir())
		a := newAuthority(t, s)
		var reconnects atomic.Int32
		a.Reconnect = func() { reconnects.Add(1) }
		a.HelloApplied()
		ctx := context.Background()
		ours, foreign := ids.New(ids.Server), ids.New(ids.Server)
		other, affected := &closeRecorder{}, &closeRecorder{}
		defer a.Register(Session{UserID: ids.New(ids.User), ServerID: ours, AuthVersion: 1, GrantGeneration: 3, Close: other.close})()
		defer a.Register(Session{UserID: ids.New(ids.User), ServerID: ours, AuthVersion: 1, GrantGeneration: 1, Close: affected.close})()
		// seq 4 is a server entry of another node and never reaches this one;
		// seq 5 raises our server to generation 2.
		if err := a.Apply(ctx, []store.RevocationEntry{{Seq: 1, ServerID: ours, GrantGeneration: 1}, {Seq: 2, ServerID: ours, GrantGeneration: 1}, {Seq: 3, ServerID: ours, GrantGeneration: 1}}, 3, nil); err != nil {
			t.Fatal(err)
		}
		if err := a.Apply(ctx, []store.RevocationEntry{{Seq: 5, ServerID: ours, GrantGeneration: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		if affected.count() != 1 || other.count() != 0 {
			t.Fatal("the affecting entry did not close exactly its session", affected.count(), other.count())
		}
		synctest.Sleep(GapTimeout + time.Second)
		if reconnects.Load() != 1 || !a.Fresh() || other.count() != 0 {
			t.Fatal("a gap closed sessions or did not reconnect", reconnects.Load(), a.Fresh(), other.count())
		}
		// The reconnect's Hello catches up: head 5 covers the foreign seq 4.
		if err := a.Apply(ctx, nil, 5, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(Grace)
		if !a.Fresh() || other.count() != 0 || a.Cursor() != 5 {
			t.Fatal("caught-up gap still counted", a.Fresh(), other.count(), a.Cursor())
		}
		// A gap that no catch-up closes: stale at the offline bound.
		if err := a.Apply(ctx, []store.RevocationEntry{{Seq: 8, ServerID: foreign, GrantGeneration: 2}}, 0, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(Grace - time.Second)
		if !a.Fresh() || other.count() != 0 {
			t.Fatal("stale before the offline bound")
		}
		synctest.Sleep(time.Second)
		if a.Fresh() || other.count() != 1 || !errors.Is(other.last(), ErrStale) {
			t.Fatal("gap outlived the offline bound without closing", a.Fresh(), other.count())
		}
	})
}

// AC-31 (D27): 120 s after a disconnect every session closes with
// authorization_unavailable and new checks fail; the console (IgnoreStale)
// stays; the next Hello restores freshness.
// AC: SPEC-0003 AC-31
func TestDisconnectGraceAndStaleness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openStore(t, t.TempDir())
		a := newAuthority(t, s)
		if a.Fresh() {
			t.Fatal("fresh before the first Hello")
		}
		a.HelloApplied()
		transfer, console := &closeRecorder{}, &closeRecorder{}
		defer a.Register(Session{UserID: ids.New(ids.User), AuthVersion: 1, GrantGeneration: 1, Close: transfer.close})()
		defer a.Register(Session{UserID: ids.New(ids.User), AuthVersion: 1, GrantGeneration: 1, IgnoreStale: true, Close: console.close})()
		start := time.Now()
		a.Disconnected(time.Now())
		synctest.Sleep(119 * time.Second)
		if !a.Fresh() || transfer.count() != 0 {
			t.Fatal("closed within the grace")
		}
		synctest.Sleep(time.Second)
		if transfer.count() != 1 || !errors.Is(transfer.last(), ErrStale) || transfer.at[0].Sub(start) != Grace {
			t.Fatal("not closed at 120 s", transfer.count(), transfer.at)
		}
		if console.count() != 0 {
			t.Fatal("the console was closed by staleness")
		}
		if !errors.Is(a.Check(Session{UserID: ids.New(ids.User), AuthVersion: 1, GrantGeneration: 1}), ErrStale) {
			t.Fatal("new work accepted while stale")
		}
		a.HelloApplied()
		if !a.Fresh() {
			t.Fatal("Hello did not restore freshness")
		}
	})
}

// AC-30 (D28): register-then-check and raise-then-scan. A revocation applied
// while a session is paused between Register and Check is caught either by
// the scan (it is registered) or by the check (the watermark is raised).
// AC: SPEC-0003 AC-30
func TestRegisterThenCheckWithPausedHook(t *testing.T) {
	s := openStore(t, t.TempDir())
	a := newAuthority(t, s)
	a.HelloApplied()
	user := ids.New(ids.User)
	paused, resume := make(chan struct{}), make(chan struct{})
	a.Hook = func(point string) {
		if point == "registered" {
			close(paused)
			<-resume
		}
	}
	rec := &closeRecorder{}
	session := Session{UserID: user, AuthVersion: 1, GrantGeneration: 1, Close: rec.close}
	result := make(chan error, 1)
	go func() {
		unregister := a.Register(session)
		defer unregister()
		result <- a.Check(session)
	}()
	<-paused
	a.Hook = nil
	if err := a.Apply(context.Background(), []store.RevocationEntry{userEntry(1, user, 2)}, 0, nil); err != nil {
		t.Fatal(err)
	}
	if rec.count() != 1 {
		t.Fatal("scan missed a registered session")
	}
	close(resume)
	if err := <-result; !errors.Is(err, ErrRevoked) {
		t.Fatal("check after the raise passed", err)
	}
}

// AC-30: within 1 s of the commit every matching session is closed; the
// close is synchronous with the apply.
// AC: SPEC-0003 AC-30
func TestRevocationClosesMatchingSessionsWithinOneSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openStore(t, t.TempDir())
		a := newAuthority(t, s)
		a.HelloApplied()
		user, other := ids.New(ids.User), ids.New(ids.User)
		recs := make([]*closeRecorder, 3)
		for i := range recs {
			recs[i] = &closeRecorder{}
		}
		defer a.Register(Session{UserID: user, AuthVersion: 1, GrantGeneration: 1, Close: recs[0].close})()
		defer a.Register(Session{UserID: user, AuthVersion: 3, GrantGeneration: 1, Close: recs[1].close})()
		defer a.Register(Session{UserID: other, AuthVersion: 1, GrantGeneration: 1, Close: recs[2].close})()
		start := time.Now()
		if err := a.Apply(context.Background(), []store.RevocationEntry{userEntry(1, user, 2)}, 0, nil); err != nil {
			t.Fatal(err)
		}
		if recs[0].count() != 1 || time.Since(start) > time.Second || recs[1].count() != 0 || recs[2].count() != 0 {
			t.Fatal("wrong sessions closed", recs[0].count(), recs[1].count(), recs[2].count())
		}
	})
}

// AC-30: the lease loop re-checks every session at the 60 s interval.
// AC: SPEC-0003 AC-30
func TestLeaseLoopRechecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openStore(t, t.TempDir())
		a := newAuthority(t, s)
		a.HelloApplied()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go a.Run(ctx)
		user := ids.New(ids.User)
		rec := &closeRecorder{}
		defer a.Register(Session{UserID: user, AuthVersion: 1, GrantGeneration: 1, Close: rec.close})()
		// Raise the in-memory watermark without a scan (as a missed close
		// would leave it): the lease loop closes the session within 60 s.
		a.mu.Lock()
		a.users[user] = 2
		a.mu.Unlock()
		synctest.Sleep(LeaseInterval)
		if rec.count() != 1 {
			t.Fatal("lease re-check did not close the session")
		}
		cancel()
	})
}

func revokeCommand(seq uint64, user string, expires time.Time) *daemonv1.Command {
	return &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(expires), Action: &daemonv1.Command_RevokeSessions{RevokeSessions: &daemonv1.RevokeSessions{
		Revocation: &daemonv1.RevocationEntry{Seq: seq, Target: &daemonv1.RevocationEntry_User{User: &daemonv1.UserVersion{UserId: user, AuthVersion: 2}}}}}}
}

// AC-30: RevokeSessions runs journal dedup → expiry → accepted → effect →
// done; a duplicate is answered from the journal; an accepted command whose
// effect did not commit is applied by Resume; malformed entries are refused.
// AC: SPEC-0003 AC-30
func TestRevokeSessionsJournalDedupResumeAndValidation(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	a := newAuthority(t, s)
	a.HelloApplied()
	sub := &Submitter{Authority: a, Journal: s}
	ctx := context.Background()
	user := ids.New(ids.User)
	cmd := revokeCommand(1, user, time.Now().Add(time.Minute))
	first, err := sub.Submit(ctx, cmd)
	if err != nil || first.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(first, err)
	}
	if av, _ := a.Watermark(user, ""); av != 2 || a.Cursor() != 1 {
		t.Fatal("not applied", av, a.Cursor())
	}
	again, err := sub.Submit(ctx, cmd)
	if err != nil || !again.GetCommandResult().GetCompletedAt().AsTime().Equal(first.GetCommandResult().GetCompletedAt().AsTime()) {
		t.Fatal("duplicate not answered from the journal", again, err)
	}
	// A push past its expires_at is still applied (versions only grow).
	late, err := sub.Submit(ctx, revokeCommand(2, user, time.Now().Add(-time.Hour)))
	if err != nil || late.GetCommandResult().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED || a.Cursor() != 2 {
		t.Fatal("expired revocation not applied", late, err, a.Cursor())
	}
	for name, bad := range map[string]*daemonv1.RevocationEntry{
		"no seq":     {Target: &daemonv1.RevocationEntry_User{User: &daemonv1.UserVersion{UserId: user, AuthVersion: 2}}},
		"no target":  {Seq: 3},
		"empty id":   {Seq: 3, Target: &daemonv1.RevocationEntry_User{User: &daemonv1.UserVersion{AuthVersion: 2}}},
		"version 0":  {Seq: 3, Target: &daemonv1.RevocationEntry_Server{Server: &daemonv1.ServerVersion{ServerId: ids.New(ids.Server)}}},
		"foreign id": {Seq: 3, Target: &daemonv1.RevocationEntry_User{User: &daemonv1.UserVersion{UserId: "usr_bad", AuthVersion: 2}}},
	} {
		c := revokeCommand(4, user, time.Now().Add(time.Minute))
		c.GetRevokeSessions().Revocation = bad
		if _, err = sub.Submit(ctx, c); err == nil {
			t.Fatal(name, "accepted")
		}
	}
	// Crash after accept, before the effect: Resume applies it.
	pending := &store.Command{ID: ids.New(ids.Command), Action: Action, ReceivedAt: time.Now(), Revocation: &store.RevocationEntry{Seq: 3, UserID: user, AuthVersion: 5}}
	if _, _, err = s.AcceptRevocation(ctx, pending, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2 := openStore(t, dir)
	b := newAuthority(t, s2)
	if err = (&Submitter{Authority: b, Journal: s2}).Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if av, _ := b.Watermark(user, ""); av != 5 || b.Cursor() != 3 {
		t.Fatal("resume did not apply the journaled command", av, b.Cursor())
	}
	if open, _ := s2.OpenRevocations(ctx); len(open) != 0 {
		t.Fatal("resumed command still open")
	}
}

// SPEC-0005 D47 (2), S-03: CloseServer ends every session of the server
// without a revocation entry, leaves other servers' sessions open and
// fails every later check of a session of that server.
func TestCloseServerEndsSessionsWithoutEntry(t *testing.T) {
	a := newAuthority(t, openStore(t, t.TempDir()))
	a.HelloApplied()
	deleted, other := ids.New(ids.Server), ids.New(ids.Server)
	var closed, kept closeRecorder
	for range 3 {
		a.Register(Session{UserID: ids.New(ids.User), ServerID: deleted, IgnoreStale: true, Close: closed.close})
	}
	a.Register(Session{UserID: ids.New(ids.User), ServerID: other, IgnoreStale: true, Close: kept.close})
	a.CloseServer(deleted)
	closed.mu.Lock()
	n := len(closed.reasons)
	for _, r := range closed.reasons {
		if !errors.Is(r, ErrRevoked) {
			t.Fatal("reason", r)
		}
	}
	closed.mu.Unlock()
	kept.mu.Lock()
	m := len(kept.reasons)
	kept.mu.Unlock()
	if n != 3 || m != 0 {
		t.Fatal("closed", n, "kept closed", m)
	}
	if err := a.Check(Session{UserID: ids.New(ids.User), ServerID: deleted, IgnoreStale: true}); !errors.Is(err, ErrRevoked) {
		t.Fatal("a later session of the deleted server", err)
	}
	if a.ServerSessions(deleted) != 3 {
		t.Fatal("registry count")
	}
}

// Restart, for a panel that was restored from an older dump: every session ends,
// also a console, nothing is fresh until the log of the panel is applied, and
// then its versions and numbers count, also after a restart of halvod. Ahead
// also sees an entry behind a gap (TASK-0713).
func TestRestartTakesTheVersionsOfARestoredPanel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, dir := context.Background(), t.TempDir()
		s := openStore(t, dir)
		a := newAuthority(t, s)
		user, srv := ids.New(ids.User), ids.New(ids.Server)
		if err := errors.Join(a.Apply(ctx, []store.RevocationEntry{userEntry(2, user, 4), {Seq: 3, ServerID: srv, GrantGeneration: 3}}, 3, nil), a.Apply(ctx, []store.RevocationEntry{userEntry(5, user, 5)}, 0, nil)); err != nil {
			t.Fatal(err)
		}
		a.HelloApplied()
		if a.Cursor() != 3 || a.Ahead(5) || !a.Ahead(4) || !a.Ahead(0) {
			t.Fatal("ahead", a.Cursor(), a.Ahead(5), a.Ahead(4), a.Ahead(0))
		}
		var file, console closeRecorder
		defer a.Register(Session{UserID: user, ServerID: srv, AuthVersion: 5, GrantGeneration: 3, Close: file.close})()
		defer a.Register(Session{UserID: user, ServerID: srv, AuthVersion: 5, GrantGeneration: 3, IgnoreStale: true, Close: console.close})()
		if err := a.Restart(ctx); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(file.last(), ErrStale) || !errors.Is(console.last(), ErrStale) || file.count() != 1 || console.count() != 1 {
			t.Fatal("sessions", file.reasons, console.reasons)
		}
		if av, gg := a.Watermark(user, srv); a.Fresh() || a.Cursor() != 0 || a.Ahead(0) || av != 0 || gg != 0 {
			t.Fatal("after the restart of the log", a.Fresh(), a.Cursor(), av, gg)
		}
		now := Session{UserID: user, ServerID: srv, AuthVersion: 2, GrantGeneration: 1}
		if err := a.Check(now); !errors.Is(err, ErrStale) {
			t.Fatal("before the log of the panel is applied:", err)
		}
		if err := errors.Join(a.Apply(ctx, []store.RevocationEntry{{UserID: user, AuthVersion: 2}, {ServerID: srv, GrantGeneration: 1}}, 1, nil), a.CaughtUp(ctx)); err != nil {
			t.Fatal(err)
		}
		a.HelloApplied()
		var next closeRecorder
		now.Close = next.close
		defer a.Register(now)()
		if err := a.Check(now); err != nil {
			t.Fatal("a credential of the restored panel:", err)
		}
		// The panel uses a number and a version again that the node had before.
		if err := a.Apply(ctx, []store.RevocationEntry{userEntry(2, user, 3)}, 0, nil); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(next.last(), ErrRevoked) || a.Cursor() != 2 {
			t.Fatal("the next revocation", next.reasons, a.Cursor())
		}
		again := newAuthority(t, s)
		if av, gg := again.Watermark(user, srv); again.Cursor() != 2 || av != 3 || gg != 1 {
			t.Fatal("after a restart of halvod", again.Cursor(), av, gg)
		}
		synctest.Sleep(2 * Grace) // no timer of the gap before is left
		if !a.Fresh() {
			t.Fatal("a gap of the log before counts")
		}
	})
}

// Between Restart and the versions of the panel the node cannot tell a revoked
// credential from a good one, so it refuses both, also for a console, which
// stays open without a connection otherwise. This outlives a restart of halvod
// (TASK-0713).
func TestNobodyGetsInBeforeTheVersionsOfARestoredPanel(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := openStore(t, dir)
	a := newAuthority(t, s)
	user, srv := ids.New(ids.User), ids.New(ids.Server)
	if err := a.Apply(ctx, []store.RevocationEntry{userEntry(1, user, 4)}, 1, nil); err != nil {
		t.Fatal(err)
	}
	a.HelloApplied()
	revoked := Session{UserID: user, ServerID: srv, AuthVersion: 3, GrantGeneration: 1, IgnoreStale: true}
	good := revoked
	good.AuthVersion = 4
	want := func(when string, a *Authority, ofRevoked, ofGood error) {
		t.Helper()
		if r, g := a.Check(revoked), a.Check(good); !errors.Is(r, ofRevoked) || !errors.Is(g, ofGood) {
			t.Errorf("%s: revoked %v, good %v; want %v and %v", when, r, g, ofRevoked, ofGood)
		}
	}
	want("before", a, ErrRevoked, nil)
	if err := a.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	want("after the restart of the log", a, ErrStale, ErrStale)
	// The first page of a snapshot is not all of it.
	if err := a.Apply(ctx, []store.RevocationEntry{{ServerID: srv, GrantGeneration: 1}}, 0, nil); err != nil {
		t.Fatal(err)
	}
	want("after a page", a, ErrStale, ErrStale)
	a = newAuthority(t, s)
	want("after a restart of halvod", a, ErrStale, ErrStale)
	if err := errors.Join(a.Apply(ctx, []store.RevocationEntry{{UserID: user, AuthVersion: 4}}, 1, nil), a.CaughtUp(ctx)); err != nil {
		t.Fatal(err)
	}
	want("with the versions, before the connection stands", a, ErrRevoked, nil)
	want("after another restart, without the panel", newAuthority(t, s), ErrRevoked, nil)
}

// A panel on which nothing was ever revoked has an empty log. A console goes on
// there after a restart of halvod without the panel, also when that panel was
// restored before (TASK-0713).
func TestConsoleOfAPanelWithoutRevocations(t *testing.T) {
	ctx := context.Background()
	s := openStore(t, t.TempDir())
	console := Session{UserID: ids.New(ids.User), ServerID: ids.New(ids.Server), AuthVersion: 1, GrantGeneration: 1, IgnoreStale: true}
	a := newAuthority(t, s)
	for _, when := range []string{"a new node", "a restored panel"} {
		if err := errors.Join(a.Apply(ctx, nil, 0, nil), a.CaughtUp(ctx)); err != nil {
			t.Fatal(err)
		}
		a.HelloApplied()
		if err := a.Check(console); err != nil {
			t.Errorf("%s: %v", when, err)
		}
		if err := newAuthority(t, s).Check(console); err != nil {
			t.Errorf("%s, after a restart of halvod: %v", when, err)
		}
		if err := a.Restart(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

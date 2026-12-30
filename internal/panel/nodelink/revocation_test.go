package nodelink_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
)

func seqs(entries []*daemonv1.RevocationEntry) []uint64 {
	out := []uint64{}
	for _, e := range entries {
		out = append(out, e.GetSeq())
	}
	return out
}

func equalSeqs(a []uint64, b ...uint64) bool { return slices.Equal(a, b) }

// epoch is the daemon's enrollment epoch as Process takes it.
func epoch(d *paneltest.Daemon) int64 { return int64(d.Epoch) } //nolint:gosec // epochs are small positive counters

type writer struct {
	name string
	run  func(ctx context.Context, tx pgx.Tx) (int64, error)
}

// SPEC-0003 AC-38 (D42): two writers; the first reserves its seq under the
// head lock and pauses, the second waits on the head lock and commits after
// it (both orders of writer kinds): seq order equals commit order, a
// catch-up before the first commit sees nothing, one between the commits
// sees exactly the first entry with head = its seq, and nothing is ever
// skipped.
// AC: SPEC-0003 AC-38
func TestRevocationLogCommitOrder(t *testing.T) {
	for _, order := range []string{"user first", "server first"} {
		t.Run(order, func(t *testing.T) {
			w := newSftpWorld(t)
			ctx := context.Background()
			user := writer{"user", func(ctx context.Context, tx pgx.Tx) (int64, error) {
				return w.p.App.Revoker.RevokeUserSeq(ctx, tx, w.owner.ID, 7)
			}}
			server := writer{"server", func(ctx context.Context, tx pgx.Tx) (int64, error) {
				seq, _, err := w.p.App.Revoker.RevokeServer(ctx, tx, w.srvA)
				return seq, err
			}}
			first, second := user, server
			if order == "server first" {
				first, second = server, user
			}
			aReady, aRelease, bReady, bRelease := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			var reserved, written atomic.Int64
			w.p.App.Revoker.Hooks.Set(func(_ context.Context, point string) {
				switch {
				case point == hook.RevocationReserved && reserved.Add(1) == 1:
					close(aReady)
					<-aRelease
				case point == hook.RevocationWritten && written.Add(1) == 2:
					close(bReady)
					<-bRelease
				}
			})
			t.Cleanup(func() { // never leave a writer paused on failure
				for _, ch := range []chan struct{}{aRelease, bRelease} {
					select {
					case <-ch:
					default:
						close(ch)
					}
				}
			})
			run := func(wr writer, out chan<- int64) {
				var seq int64
				err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
					var err error
					seq, err = wr.run(ctx, tx)
					return err
				})
				if err != nil {
					t.Error(err)
				}
				out <- seq
			}
			aSeq, bSeq := make(chan int64, 1), make(chan int64, 1)
			go run(first, aSeq)
			paneltest.Wait(t, aReady)
			go run(second, bSeq)
			never := make(chan struct{})
			w.p.WaitReadyOrBlocked(t, never) // B waits on the head row lock

			up, err := w.p.App.Revoker.CatchUp(ctx, w.a.NodeID, 0)
			if err != nil || up.Head != 0 || len(up.Entries) != 0 || up.SnapshotRequired {
				t.Fatalf("catch-up before the first commit: %+v %v", up, err)
			}
			close(aRelease)
			paneltest.Wait(t, bReady)
			if got := <-aSeq; got != 1 {
				t.Fatalf("first writer seq %d", got)
			}
			// Between the commits: entries and head from one snapshot. (A
			// Hello would wait here when the paused writer holds the row of a
			// server of the node: Hello writes its runtime state.)
			if up, err := w.p.App.Revoker.CatchUp(ctx, w.a.NodeID, 0); err != nil || up.Head != 1 || !equalSeqs(seqs(up.Entries), 1) {
				t.Fatalf("catch-up between the commits: %+v %v", up, err)
			}
			close(bRelease)
			if got := <-bSeq; got != 2 {
				t.Fatalf("second writer seq %d", got)
			}
			res, err := w.a.HelloWith(nil, 1)
			if err != nil || res.GetRevocationHead() != 2 || !equalSeqs(seqs(res.GetRevocations()), 2) {
				t.Fatalf("Hello after the commits: head %d entries %v %v", res.GetRevocationHead(), seqs(res.GetRevocations()), err)
			}
			if up, _ := w.p.App.Revoker.CatchUp(ctx, w.a.NodeID, 1); up.Head != 2 || !equalSeqs(seqs(up.Entries), 2) {
				t.Fatalf("catch-up after the second commit: %+v", up)
			}
			if up, _ := w.p.App.Revoker.CatchUp(ctx, w.a.NodeID, 0); !equalSeqs(seqs(up.Entries), 1, 2) {
				t.Fatalf("full catch-up: %v", seqs(up.Entries))
			}
			// The entries carry their target and version.
			up, _ = w.p.App.Revoker.CatchUp(ctx, w.a.NodeID, 0)
			for _, e := range up.Entries {
				if u := e.GetUser(); u != nil && (u.GetUserId() != w.owner.ID || u.GetAuthVersion() != 7) {
					t.Fatalf("user entry %v", e)
				}
				if s := e.GetServer(); s != nil && (s.GetServerId() != w.srvA || s.GetGrantGeneration() != 2) {
					t.Fatalf("server entry %v", e)
				}
			}
		})
	}
}

// SPEC-0003 AC-38 (D42): a writer that reserved a seq and rolls back
// consumes none: the writer waiting on the head lock gets the same number,
// and the log has no gap.
// AC: SPEC-0003 AC-38
func TestRevocationRollbackConsumesNoSeq(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	ready, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	w.p.App.Revoker.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.RevocationReserved && n.Add(1) == 1 {
			close(ready)
			<-release
		}
	})
	aborted := make(chan error, 1)
	go func() {
		aborted <- db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			if _, err := w.p.App.Revoker.RevokeUserSeq(ctx, tx, w.owner.ID, 2); err != nil {
				return err
			}
			return errors.New("abort")
		})
	}()
	paneltest.Wait(t, ready)
	bSeq := make(chan int64, 1)
	go func() {
		var seq int64
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			var err error
			seq, err = w.p.App.Revoker.RevokeUserSeq(ctx, tx, w.owner.ID, 3)
			return err
		}); err != nil {
			t.Error(err)
		}
		bSeq <- seq
	}()
	never := make(chan struct{})
	w.p.WaitReadyOrBlocked(t, never)
	close(release)
	if err := <-aborted; err == nil {
		t.Fatal("the aborted writer committed")
	}
	if got := <-bSeq; got != 1 {
		t.Fatalf("seq after a rollback: %d, want 1", got)
	}
	var head, entries, commands int64
	if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT head FROM authz.revocation_log_head), (SELECT count(*) FROM authz.revocation_log),
		(SELECT count(*) FROM authz.revocation_commands)`).Scan(&head, &entries, &commands); err != nil {
		t.Fatal(err)
	}
	if head != 1 || entries != 1 || commands != 2 {
		t.Fatalf("head %d entries %d commands %d", head, entries, commands)
	}
}

// bulkEntries writes user entries from..to (inclusive) and the head
// directly, created at the given time.
func bulkEntries(t *testing.T, p *paneltest.Panel, userID string, from, to int64, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := p.Pool.Exec(ctx, `INSERT INTO authz.revocation_log (seq, kind, user_id, auth_version, created_at)
		SELECT i, 'user', $1, i + 1, $4 FROM generate_series($2::bigint, $3::bigint) AS i`, userID, from, to, at); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, "UPDATE authz.revocation_log_head SET head = $1", to); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0003 AC-38 (§ Behavior 6.4, D42): Hello catch-up returns the entries
// cursor < seq ≤ head that concern the node (every user entry, server entries
// of its own servers only, S-04) with head; more than 10 000, a cursor older
// than the oldest retained seq (7-day retention) or above head set
// snapshot_required.
// AC: SPEC-0003 AC-38
func TestHelloCatchUp(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	now := w.p.Clock.Now()
	bulkEntries(t, w.p, w.owner.ID, 1, authz.MaxCatchUp+1, now)
	check := func(d *paneltest.Daemon, cursor uint64, head uint64, snapshot bool, n int) *daemonv1.HelloResponse {
		t.Helper()
		res, err := d.HelloWith(nil, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if res.GetRevocationHead() != head || res.GetSnapshotRequired() != snapshot || len(res.GetRevocations()) != n {
			t.Fatalf("cursor %d: head %d snapshot %v entries %d, want %d %v %d", cursor, res.GetRevocationHead(), res.GetSnapshotRequired(),
				len(res.GetRevocations()), head, snapshot, n)
		}
		return res
	}
	top := uint64(authz.MaxCatchUp + 1)
	check(w.a, 0, top, true, 0) // 10 001 pending
	res := check(w.a, 1, top, false, authz.MaxCatchUp)
	if rs := res.GetRevocations(); rs[0].GetSeq() != 2 || rs[len(rs)-1].GetSeq() != top {
		t.Fatalf("range %d..%d", rs[0].GetSeq(), rs[len(rs)-1].GetSeq())
	}
	check(w.a, top, top, false, 0)
	check(w.a, top+100, top, true, 0) // the node's cursor is ahead of the panel

	// A server entry of node B's server goes to node B only; head covers it.
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.p.App.Revoker.RevokeServer(ctx, tx, w.srvB)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.p.App.Revoker.RevokeUserSeq(ctx, tx, w.owner.ID, 99)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := seqs(check(w.a, top, top+2, false, 1).GetRevocations()); !equalSeqs(got, top+2) {
		t.Fatalf("node A: %v", got)
	}
	if got := seqs(check(w.b, top, top+2, false, 2).GetRevocations()); !equalSeqs(got, top+1, top+2) {
		t.Fatalf("node B: %v", got)
	}

	// 7-day retention: rows older than 7 days are pruned with their commands.
	if _, err := w.p.Pool.Exec(ctx, "UPDATE authz.revocation_log SET created_at = $1 WHERE seq <= 5000", now.Add(-authz.RevocationRetention-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "UPDATE authz.revocation_log SET created_at = $1 WHERE seq = 5001", now.Add(-authz.RevocationRetention+time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.p.App.Revoker.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	var oldest int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT min(seq) FROM authz.revocation_log").Scan(&oldest); err != nil || oldest != 5001 {
		t.Fatalf("oldest kept seq %d %v", oldest, err)
	}
	check(w.a, 4999, top+2, true, 0) // seq 5000 is gone
	check(w.a, 5000, top+2, false, int(top+2-5000-1))
	// Everything pruned: a cursor below head needs the snapshot.
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM authz.revocation_log"); err != nil {
		t.Fatal(err)
	}
	check(w.a, 5000, top+2, true, 0)
	check(w.a, top+2, top+2, false, 0)
}

// SPEC-0003 AC-38 (§ Behavior 6.4): GetRevocationSnapshot pages at 10 000
// entries; the head of the first page is the cursor of every page, also
// when a revocation commits between the pages; the pages together hold
// every user with access and every server of the node.
// AC: SPEC-0003 AC-38
func TestRevocationSnapshotPages(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	bulkRootAdmins(t, w.p, authz.SnapshotPageSize)
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, err := w.p.App.Revoker.RevokeUserSeq(ctx, tx, w.owner.ID, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := w.a.Client()
	page, err := c.GetRevocationSnapshot(ctx, &daemonv1.GetRevocationSnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.GetUsers())+len(page.GetServers()) != authz.SnapshotPageSize || page.GetHead() != 1 || page.GetNextPageToken() == "" {
		t.Fatalf("page 1: %d users %d servers head %d", len(page.GetUsers()), len(page.GetServers()), page.GetHead())
	}
	users := map[string]bool{}
	for _, u := range page.GetUsers() {
		users[u.GetUserId()] = true
	}
	// A revocation between the pages: the cursor stays the first head; the
	// later page may already show the newer version (versions only grow).
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.p.App.Revoker.RevokeServer(ctx, tx, w.srvA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var servers []*daemonv1.ServerVersion
	for page.GetNextPageToken() != "" {
		if page, err = c.GetRevocationSnapshot(ctx, &daemonv1.GetRevocationSnapshotRequest{PageToken: page.GetNextPageToken()}); err != nil {
			t.Fatal(err)
		}
		if page.GetHead() != 1 {
			t.Fatalf("later page head %d, want the first page's 1", page.GetHead())
		}
		for _, u := range page.GetUsers() {
			if users[u.GetUserId()] {
				t.Fatalf("user %s on two pages", u.GetUserId())
			}
			users[u.GetUserId()] = true
		}
		servers = append(servers, page.GetServers()...)
	}
	// 10 000 bulk admins, the admin of the world and the owner.
	if len(users) != authz.SnapshotPageSize+2 || !users[w.owner.ID] {
		t.Fatalf("%d users in the snapshot", len(users))
	}
	if len(servers) != 1 || servers[0].GetServerId() != w.srvA || servers[0].GetGrantGeneration() != 2 {
		t.Fatalf("servers %v", servers)
	}
}

// SPEC-0003 AC-38, revocation command state machine: RevokeSessions is
// delivered over the node's stream by its job (pending → sent), accepted and
// completed by the node's messages or Hello entries; undelivered past
// expires_at it is expired, accepted without a result 60 s past its
// execution deadline it is command_lost, which a late result replaces. A
// message of another node changes nothing (S-04).
// AC: SPEC-0003 AC-38
func TestRevocationDelivery(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	cookie := w.p.Login(w.owner)
	status := func(id string) (st string, code *string) {
		t.Helper()
		if err := w.p.Pool.QueryRow(ctx, "SELECT status, error_code FROM authz.revocation_commands WHERE id = $1", id).Scan(&st, &code); err != nil {
			t.Fatal(err)
		}
		return st, code
	}
	pass := "a new passphrase number "
	revoke := func(i int) (cmdA, cmdB string) {
		t.Helper()
		next := pass + strconv.Itoa(i)
		// SPEC-0009 D9 (TASK-0081, coordinator-approved): the change needs sudo mode.
		sudoRes := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
			Body: map[string]string{"method": "password", "password": w.owner.Password}})
		if sudoRes.Status != http.StatusOK {
			t.Fatalf("sudo: %d %s", sudoRes.Status, sudoRes.Body)
		}
		for _, c := range (&http.Response{Header: sudoRes.Header}).Cookies() {
			cookie = c.Value
		}
		res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: cookie,
			Body: map[string]string{"current_password": w.owner.Password, "new_password": next}})
		if res.Status != http.StatusNoContent {
			t.Fatalf("change: %d %s", res.Status, res.Body)
		}
		w.owner.Password = next
		for _, c := range (&http.Response{Header: res.Header}).Cookies() {
			cookie = c.Value
		}
		if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT id FROM authz.revocation_commands WHERE node_id = $1 ORDER BY seq DESC LIMIT 1),
			(SELECT id FROM authz.revocation_commands WHERE node_id = $2 ORDER BY seq DESC LIMIT 1)`, w.a.NodeID, w.b.NodeID).Scan(&cmdA, &cmdB); err != nil {
			t.Fatal(err)
		}
		return cmdA, cmdB
	}

	// Not connected: the job retries, the command stays pending.
	cmd, other := revoke(0)
	out, err := w.p.App.Revoker.Deliver(ctx, cmd)
	if err != nil || out.Done || out.Retry <= 0 {
		t.Fatalf("deliver without a stream: %+v %v", out, err)
	}
	if st, _ := status(cmd); st != "pending" {
		t.Fatalf("status %s", st)
	}
	w.a.MustHello(t)
	stream := w.a.Connect(t)
	waitFor(t, func() bool { return w.p.App.Registry.(*nodelink.MemRegistry).Connected(w.a.NodeID) })
	if out, err = w.p.App.Revoker.Deliver(ctx, cmd); err != nil || out.Done || out.Retry != authz.RevocationResendAfter {
		t.Fatalf("deliver: %+v %v", out, err)
	}
	msg, err := stream.Next(t)
	if err != nil {
		t.Fatal(err)
	}
	got := msg.GetCommand()
	entry := got.GetRevokeSessions().GetRevocation()
	if got.GetCommandId() != cmd || entry.GetSeq() != 1 || entry.GetUser().GetUserId() != w.owner.ID || entry.GetUser().GetAuthVersion() != 2 ||
		!got.GetExpiresAt().AsTime().Equal(w.p.Clock.Now().Add(authz.RevocationCommandExpiry)) {
		t.Fatalf("pushed %v", got)
	}
	if st, _ := status(cmd); st != "sent" {
		t.Fatalf("after send: %s", st)
	}
	// Another node's messages about it change nothing (S-04).
	if _, err := w.p.App.NodeLink.Process(ctx, w.b.NodeID, epoch(w.b), paneltest.Accepted(cmd, w.p.Clock.Now())); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "sent" {
		t.Fatalf("node B accepted node A's command: %s", st)
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Accepted(cmd, w.p.Clock.Now().Add(10*time.Second))); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "accepted" {
		t.Fatalf("after accept: %s", st)
	}
	if out, _ := w.p.App.Revoker.Deliver(ctx, cmd); !out.Done {
		t.Fatal("an accepted command is delivered again")
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Result(cmd, "")); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "succeeded" {
		t.Fatalf("after result: %s", st)
	}

	// Expiry: node B's command of the first revocation was never delivered.
	w.p.Clock.Advance(authz.RevocationCommandExpiry)
	if out, err := w.p.App.Revoker.Deliver(ctx, other); err != nil || !out.Done {
		t.Fatalf("deliver at expiry: %+v %v", out, err)
	}
	if st, code := status(other); st != "expired" || code == nil || *code != "command_expired" {
		t.Fatalf("expired: %s %v", st, code)
	}

	// command_lost and a late result.
	cmd, _ = revoke(1)
	w.a.MustHello(t) // keep the node online
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Accepted(cmd, w.p.Clock.Now().Add(10*time.Second))); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(10*time.Second + authz.RevocationLostGrace + time.Second)
	if err := w.p.App.Revoker.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, code := status(cmd); st != "failed" || code == nil || *code != "command_lost" {
		t.Fatalf("lost: %s %v", st, code)
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Accepted(cmd, w.p.Clock.Now())); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "failed" {
		t.Fatalf("a late accept reopened a lost command: %s", st)
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Result(cmd, "")); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "succeeded" {
		t.Fatalf("late result: %s", st)
	}
	if _, err := w.p.App.NodeLink.Process(ctx, w.a.NodeID, epoch(w.a), paneltest.Result(cmd, "internal")); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "succeeded" {
		t.Fatalf("a second result changed a final command: %s", st)
	}

	// Hello command entries: open → accepted, finished → its result.
	cmd, _ = revoke(2)
	open := &daemonv1.CommandStatus{CommandId: cmd, Open: true, ExecutionDeadline: timestamppb.New(w.p.Clock.Now().Add(10 * time.Second))}
	if _, err := w.a.Hello(nil, []*daemonv1.CommandStatus{open}); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(cmd); st != "accepted" {
		t.Fatalf("Hello open entry: %s", st)
	}
	done := &daemonv1.CommandStatus{CommandId: cmd, Result: paneltest.ResultMsg(cmd, "internal")}
	if _, err := w.a.Hello(nil, []*daemonv1.CommandStatus{done}); err != nil {
		t.Fatal(err)
	}
	if st, code := status(cmd); st != "failed" || code == nil || *code != "internal" {
		t.Fatalf("Hello result entry: %s %v", st, code)
	}
	// The sweep also expires undelivered commands.
	_, other = revoke(3)
	w.p.Clock.Advance(authz.RevocationCommandExpiry)
	if err := w.p.App.Revoker.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(other); st != "expired" {
		t.Fatalf("sweep expiry: %s", st)
	}
	// Revocations never touch servers' last_command.
	var cmds int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT count(*) FROM servers.servers s JOIN authz.revocation_commands r ON r.id = s.last_command_id").Scan(&cmds); err != nil || cmds != 0 {
		t.Fatalf("a revocation command is a last_command: %d %v", cmds, err)
	}
}

// SPEC-0003 § Contract delta (NodeLink), D37: Hello validates sftp and
// revocation_cursor and accepts only the current contract version and the
// previous minor (v1.11 and v1.10, TASK-0508, SPEC-0012 D41).
func TestHelloSftpAndContractVersion(t *testing.T) {
	w := newSftpWorld(t)
	for name, s := range map[string]*daemonv1.SftpInfo{
		"port 0":          {Port: 0, HostKeyFingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		"port 65536":      {Port: 65536, HostKeyFingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
		"no fingerprint":  {Port: 2022},
		"md5 fingerprint": {Port: 2022, HostKeyFingerprint: "MD5:aa:bb"},
		"padded":          {Port: 2022, HostKeyFingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="},
	} {
		_, err := w.a.HelloWith(s, 0)
		wantCode(t, name, err, connect.CodeInvalidArgument, "validation_failed")
	}
	_, err := w.a.HelloWith(nil, 1<<62+1)
	wantCode(t, "cursor", err, connect.CodeInvalidArgument, "validation_failed")
	// The own contract and the older minors that TASK-0508 keeps.
	for _, cv := range []string{"v1.13", "v1.12", "v1.11", "v1.10"} {
		if _, err := w.a.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: cv, EnrollmentEpoch: w.a.Epoch, System: paneltest.System()}); err != nil {
			t.Fatalf("%s: %v", cv, err)
		}
	}
	for _, cv := range []string{"v1.0", "v1.1", "v1.2", "v1.3", "v1.4", "v1.5", "v1.6", "v1.7", "v1.8", "v1.9", "v1.14"} {
		_, err := w.a.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: cv, EnrollmentEpoch: w.a.Epoch})
		wantCode(t, cv, err, connect.CodeFailedPrecondition, "conflict")
	}
	for _, cv := range []string{"", "v2.0"} {
		_, err := w.a.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: cv, EnrollmentEpoch: w.a.Epoch})
		wantCode(t, cv, err, connect.CodeInvalidArgument, "validation_failed")
	}
}

// v11Hello is the HelloRequest of a SPEC-0002 daemon (internal/daemon at
// contract v1.1): no sftp, no revocation_cursor.
func v11Hello(d *paneltest.Daemon) *daemonv1.HelloRequest {
	return &daemonv1.HelloRequest{Version: "0.2.0", ContractVersion: "v1.1", EnrollmentEpoch: d.Epoch,
		System: &daemonv1.SystemInfo{Os: "linux", Arch: "amd64", CpuCount: 4, MemoryBytes: 8 << 30}}
}

// Review B1 (S-03, D27; no rolling compatibility as SPEC-0002 Q9): a v1.1
// daemon cannot apply revocations, so its Hello is refused with a clear
// contract_version error and the node never comes online; a node whose
// last Hello was v1.1 (a daemon from before the panel upgrade) is offline
// for credentials and gets no stream, so no console token is issued for it
// and no old stream continues.
func TestHelloRefusesV11(t *testing.T) {
	w := newSftpWorld(t)
	admin := w.p.Login(w.p.CreateUser("root", true))
	ownerCookie := w.p.Login(w.owner)
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", w.srvA); err != nil {
		t.Fatal(err)
	}
	status := func() string {
		var n struct {
			Status string `json:"status"`
		}
		w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.a.NodeID, Cookie: admin}).JSON(t, &n)
		return n.Status
	}
	consoleToken := func() paneltest.Response {
		return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.srvA + "/console-token", Cookie: ownerCookie})
	}

	_, err := w.a.Client().Hello(context.Background(), v11Hello(w.a))
	wantCode(t, "v1.1 Hello", err, connect.CodeFailedPrecondition, "conflict")
	if !strings.Contains(err.Error(), "contract_version "+paneltest.ContractVersion+", v1.12, v1.11 or v1.10 required; update the daemon") {
		t.Fatalf("unclear error: %v", err)
	}
	if st := status(); st == "online" {
		t.Fatal("a refused v1.1 Hello made the node online")
	}
	if res := consoleToken(); res.Code() != "node_offline" {
		t.Fatalf("console token after a v1.1 Hello: %d %s", res.Status, res.Body)
	}

	// A v1.2 node is usable.
	w.a.MustHello(t)
	if st := status(); st != "online" {
		t.Fatalf("v1.2 node: %s", st)
	}
	if res := consoleToken(); res.Status != http.StatusOK {
		t.Fatalf("console token on a v1.2 node: %d %s", res.Status, res.Body)
	}
	// The state a v1.1 daemon left before the panel upgrade: its last
	// Hello was v1.1 and it was seen just now. It is offline for
	// credentials and cannot open a stream.
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE infra.nodes SET contract_version = 'v1.1', last_seen_at = $2 WHERE id = $1",
		w.a.NodeID, w.p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if st := status(); st != "offline" {
		t.Fatalf("pre-upgrade v1.1 node: %s", st)
	}
	if res := consoleToken(); res.Status != http.StatusConflict || res.Code() != "node_offline" {
		t.Fatalf("console token on a pre-upgrade v1.1 node: %d %s", res.Status, res.Body)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := w.a.Client().Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = stream.SendHeaders()
	_, err = stream.Receive()
	wantCode(t, "Connect of a v1.1 node", err, connect.CodeFailedPrecondition, "conflict")
}

// Review S2: the revocation prune follows the lock order of Hello (node
// row, then command rows). A Hello that holds its node row and applies its
// command entries in reverse order (second, then first) while the prune
// deletes both commands must not deadlock: the prune waits for the node.
func TestPruneVersusHelloCommandOrder(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	for _, av := range []int64{2, 3} {
		if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
			return w.p.App.Revoker.RevokeUser(ctx, tx, w.owner.ID, av)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var first, second string
	if err := w.p.Pool.QueryRow(ctx, `SELECT (SELECT id FROM authz.revocation_commands WHERE node_id = $1 AND seq = 1),
		(SELECT id FROM authz.revocation_commands WHERE node_id = $1 AND seq = 2)`, w.a.NodeID).Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	tx, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The Hello: node row, then the second command, then the first.
	if err := w.p.App.Infra.LockNode(ctx, tx, w.a.NodeID); err != nil {
		t.Fatal(err)
	}
	deadline := w.p.Clock.Now().Add(10 * time.Second)
	if _, err := w.p.App.Revoker.ApplyAccepted(ctx, tx, w.a.NodeID, second, &deadline); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(authz.RevocationRetention + time.Second)
	done := make(chan error, 1)
	go func() { done <- w.p.App.Revoker.Prune(ctx) }()
	w.p.WaitReadyOrBlocked(t, make(chan struct{})) // the prune waits on a lock
	_, helloErr := w.p.App.Revoker.ApplyAccepted(ctx, tx, w.a.NodeID, first, &deadline)
	commitErr := tx.Commit(ctx)
	pruneErr := paneltest.Outcome(t, done)
	if helloErr != nil || commitErr != nil || pruneErr != nil {
		t.Fatalf("Hello versus prune: hello=%v commit=%v prune=%v", helloErr, commitErr, pruneErr)
	}
	var left int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM authz.revocation_log) + (SELECT count(*) FROM authz.revocation_commands)").Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows left after the prune (%v)", left, err)
	}
}

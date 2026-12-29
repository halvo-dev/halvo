package store

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func openLinks(t *testing.T, dir string, epoch uint64) *Store {
	t.Helper()
	s, err := Open(t.Context(), dir, epoch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func addServer(t *testing.T, s *Store) string {
	t.Helper()
	id := ids.New(ids.Server)
	if err := s.Commit(t.Context(), &Server{ID: id, Spec: []byte{1}, State: daemonv1.ServerState_SERVER_STATE_OFFLINE}, nil, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

func newLink(t *testing.T, server string, expires time.Time) (LinkToken, string) {
	t.Helper()
	token, hash, err := tokens.GenerateLink()
	if err != nil {
		t.Fatal(err)
	}
	return LinkToken{Hash: hash, NodeID: ids.New(ids.Node), ServerID: server, UserID: ids.New(ids.User), Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD,
		Path: "world", Replace: true, ExpiresAt: expires, AuthVersion: 3, GrantGeneration: 4}, token.Reveal()
}

// A token works once and before it expires; a repeated command does not revive
// it, neither does a restart of the daemon, and an unused one survives it.
//
// Task: TASK-0615 AC-02 AC-04
func TestTASK0615LinkTokenOnce(t *testing.T) {
	ctx, dir, now := t.Context(), t.TempDir(), time.Unix(1_800_000_000, 5)
	s := openLinks(t, dir, 1)
	server := addServer(t, s)
	used, _ := newLink(t, server, now.Add(tokens.LinkLifetime))
	unused, _ := newLink(t, server, now.Add(tokens.LinkLifetime))
	for _, l := range []LinkToken{used, unused} {
		if err := s.AddLinkToken(ctx, l, now); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.LinkToken(ctx, used.Hash, now); err != nil || got == nil || !got.ExpiresAt.Equal(used.ExpiresAt) {
		t.Fatal(got, err)
	} else if got.ExpiresAt = used.ExpiresAt; *got != used {
		t.Fatalf("got %+v, want %+v", *got, used)
	}
	redeem := func(s *Store, l LinkToken, at time.Time) bool {
		t.Helper()
		ok, err := s.RedeemLinkToken(ctx, l, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !redeem(s, used, now) || redeem(s, used, now) {
		t.Fatal("not exactly once")
	}
	if err := s.AddLinkToken(ctx, used, now); err != nil { // the command again
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openLinks(t, dir, 1)
	if got, err := s.LinkToken(ctx, used.Hash, now); err != nil || got != nil || redeem(s, used, now) {
		t.Fatal("a used token works after a restart", got, err)
	}
	if got, err := s.LinkToken(ctx, unused.Hash, now); err != nil || got == nil {
		t.Fatal("an unused token is lost after a restart", err)
	}
	end := now.Add(tokens.LinkLifetime)
	if got, err := s.LinkToken(ctx, unused.Hash, end); err != nil || got != nil || redeem(s, unused, end) {
		t.Fatal("an expired token works", got, err)
	}
	if !redeem(s, unused, end.Add(-1)) {
		t.Fatal("refused before it expires")
	}
}

// Task: TASK-0615 AC-02
func TestTASK0615LinkTokenConcurrentUse(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := openLinks(t, t.TempDir(), 1)
	l, _ := newLink(t, addServer(t, s), now.Add(time.Minute))
	if err := s.AddLinkToken(t.Context(), l, now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	won := make(chan bool, 16)
	for range cap(won) {
		wg.Go(func() {
			ok, err := s.RedeemLinkToken(context.Background(), l, now)
			if err != nil {
				t.Error(err)
			}
			won <- ok
		})
	}
	wg.Wait()
	close(won)
	n := 0
	for ok := range won {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d of 16 uses at once succeeded", n)
	}
}

// Every binding of the row takes part in the update.
//
// Task: TASK-0615 AC-03
func TestTASK0615LinkTokenBindings(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := openLinks(t, t.TempDir(), 1)
	l, _ := newLink(t, addServer(t, s), now.Add(time.Minute))
	if err := s.AddLinkToken(t.Context(), l, now); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*LinkToken){
		"hash":             func(o *LinkToken) { o.Hash[0] ^= 1 },
		"node":             func(o *LinkToken) { o.NodeID = ids.New(ids.Node) },
		"server":           func(o *LinkToken) { o.ServerID = ids.New(ids.Server) },
		"user":             func(o *LinkToken) { o.UserID = ids.New(ids.User) },
		"operation":        func(o *LinkToken) { o.Operation = daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD },
		"path":             func(o *LinkToken) { o.Path = "worlds" },
		"replace":          func(o *LinkToken) { o.Replace = false },
		"backup":           func(o *LinkToken) { o.BackupID = ids.New(ids.Backup) },
		"download":         func(o *LinkToken) { o.DownloadJTI = "x" },
		"auth version":     func(o *LinkToken) { o.AuthVersion++ },
		"grant generation": func(o *LinkToken) { o.GrantGeneration++ },
	} {
		other := l
		change(&other)
		if ok, err := s.RedeemLinkToken(t.Context(), other, now); err != nil || ok {
			t.Errorf("redeemed with another %s (%v)", name, err)
		}
	}
	if ok, err := s.RedeemLinkToken(t.Context(), l, now); err != nil || !ok {
		t.Fatal("the token itself", ok, err)
	}
}

// Task: TASK-0615 AC-03 (S-04)
func TestTASK0615LinkTokenRefusals(t *testing.T) {
	ctx, dir, now := t.Context(), t.TempDir(), time.Unix(1_800_000_000, 0)
	s := openLinks(t, dir, 1)
	full, next := addServer(t, s), addServer(t, s)
	foreign, _ := newLink(t, ids.New(ids.Server), now.Add(time.Minute))
	if err := s.AddLinkToken(ctx, foreign, now); runtime.Code(err) != "not_found" {
		t.Fatal("server of another node", err)
	}
	fill := func(server string, n int) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO link_tokens SELECT CAST(? || i AS BLOB),1,'',?,'',1,'',0,'','',?,1,1,1 FROM n`, n, server, server, nanos(now.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	fill(full, LinkTokensPerServer)
	add := func(server string, at time.Time) string {
		l, _ := newLink(t, server, at.Add(time.Minute))
		if err := s.AddLinkToken(ctx, l, at); err != nil {
			return runtime.Code(err)
		}
		return ""
	}
	if got := add(full, now); got != "rate_limited" {
		t.Fatalf("a full server: %q", got)
	}
	if got := add(next, now); got != "" {
		t.Fatalf("a full server blocks another one: %q", got)
	}
	for i := 1; i*LinkTokensPerServer < LinkTokenLimit; i++ {
		fill(addServer(t, s), LinkTokensPerServer)
	}
	if got := add(next, now); got != "rate_limited" {
		t.Fatalf("a full node: %q", got)
	}
	if got := add(full, now.Add(time.Minute)); got != "" {
		t.Fatalf("expired tokens still count: %q", got)
	}
	// A new enrollment starts without the tokens of the old one.
	l, _ := newLink(t, full, now.Add(time.Minute))
	if err := s.AddLinkToken(ctx, l, now); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openLinks(t, dir, 2)
	if got, err := s.LinkToken(ctx, l.Hash, now); err != nil || got != nil {
		t.Fatal("a token of the earlier enrollment works", err)
	}
	if ok, err := s.RedeemLinkToken(ctx, l, now); err != nil || ok {
		t.Fatal("a token of the earlier enrollment was redeemed", err)
	}
}

// Links that no request can open any more take no place: neither those of a
// revoked user or server nor those of a server that is gone keep a node full
// for the links of other tenants. Links that still open stay, and a removed one
// is not revived by its command.
//
// Task: TASK-0615 AC-04 (S-09)
func TestAttackDeadLinksTakeNoPlaceOnTheNode(t *testing.T) {
	ctx, now := t.Context(), time.Unix(1_800_000_000, 0)
	s := openLinks(t, t.TempDir(), 1)
	var seq uint64
	revoke := func(e RevocationEntry) {
		t.Helper()
		seq++
		e.Seq = seq
		if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{e}, 0, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	fill := func() LinkToken {
		t.Helper()
		l, _ := newLink(t, addServer(t, s), now.Add(tokens.LinkLifetime))
		if err := s.AddLinkToken(ctx, l, now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
INSERT INTO link_tokens SELECT randomblob(32),epoch,node_id,server_id,user_id,operation,path,replace,backup_id,download_jti,expires_at,auth_version,grant_generation,0 FROM link_tokens,n WHERE hash=?`, LinkTokensPerServer-1, l.Hash[:]); err != nil {
			t.Fatal(err)
		}
		return l
	}
	count := func(server string) (n int) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM link_tokens WHERE server_id=?", server).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	live, server, user, gone := fill(), fill(), fill(), fill()
	other, _ := newLink(t, addServer(t, s), now.Add(tokens.LinkLifetime))
	if err := s.AddLinkToken(ctx, other, now); runtime.Code(err) != "rate_limited" {
		t.Fatalf("the node is not full: %v", err)
	}
	// The versions the live links have revoke nothing.
	revoke(RevocationEntry{ServerID: live.ServerID, GrantGeneration: live.GrantGeneration})
	revoke(RevocationEntry{UserID: live.UserID, AuthVersion: live.AuthVersion})
	revoke(RevocationEntry{ServerID: server.ServerID, GrantGeneration: server.GrantGeneration + 1})
	revoke(RevocationEntry{UserID: user.UserID, AuthVersion: user.AuthVersion + 1})
	if _, err := s.db.ExecContext(ctx, "DELETE FROM servers WHERE id=?", gone.ServerID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddLinkToken(ctx, other, now); err != nil {
		t.Fatalf("a link of another tenant: %v", err)
	}
	for name, want := range map[string]struct {
		server string
		n      int
	}{"live": {live.ServerID, LinkTokensPerServer}, "revoked server": {server.ServerID, 0}, "revoked user": {user.ServerID, 0}, "server that is gone": {gone.ServerID, 0}, "new": {other.ServerID, 1}} {
		if n := count(want.server); n != want.n {
			t.Errorf("%s: %d links, want %d", name, n, want.n)
		}
	}
	if err := s.AddLinkToken(ctx, gone, now); runtime.Code(err) != "not_found" {
		t.Errorf("a repeated command of a server that is gone: %v", err)
	}
}

// A link that a revocation has ended opens nothing after a restore of the panel.
// The node forgets the versions of the revocation log then (PanelRestored, or
// RestartRevocations alone), and the ones of the panel's dump are from the time
// before the revocation (TASK-0713, TASK-0717).
//
// Task: TASK-0615 AC-04
func TestALinkEndsWithTheRevocationLog(t *testing.T) {
	for name, restart := range map[string]func(*Store, context.Context) error{"RestartRevocations": (*Store).RestartRevocations, "PanelRestored": (*Store).PanelRestored} {
		t.Run(name, func(t *testing.T) {
			ctx, now := t.Context(), time.Unix(1_800_000_000, 0)
			s := openLinks(t, t.TempDir(), 1)
			server := addServer(t, s)
			revoked, _ := newLink(t, server, now.Add(tokens.LinkLifetime))
			if err := s.AddLinkToken(ctx, revoked, now); err != nil {
				t.Fatal(err)
			}
			apply := func(e RevocationEntry) {
				t.Helper()
				if _, _, err := s.ApplyRevocations(ctx, []RevocationEntry{e}, 1, nil, now); err != nil {
					t.Fatal(err)
				}
			}
			// The subuser of the link is removed.
			apply(RevocationEntry{Seq: 1, ServerID: server, GrantGeneration: revoked.GrantGeneration + 1})
			if err := restart(s, ctx); err != nil {
				t.Fatal(err)
			}
			apply(RevocationEntry{ServerID: server, GrantGeneration: revoked.GrantGeneration})
			if err := s.FinishRevocationRestart(ctx); err != nil {
				t.Fatal(err)
			}
			if w, err := s.Watermark(ctx); err != nil || w.Servers[server] != revoked.GrantGeneration {
				t.Fatalf("%+v, %v: the link would be refused by its version", w, err)
			}
			if got, err := s.LinkToken(ctx, revoked.Hash, now); err != nil || got != nil {
				t.Errorf("the revoked link is still known: %v, %v", got, err)
			}
			if ok, err := s.RedeemLinkToken(ctx, revoked, now); err != nil || ok {
				t.Errorf("the revoked link was redeemed: %v, %v", ok, err)
			}
			// A new link of the restored panel works.
			link, _ := newLink(t, server, now.Add(tokens.LinkLifetime))
			if err := s.AddLinkToken(ctx, link, now); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.RedeemLinkToken(ctx, link, now); err != nil || !ok {
				t.Errorf("a link after the restore: %v, %v", ok, err)
			}
		})
	}
}

// The database files never hold the token, only its hash.
//
// Task: TASK-0615 AC-05
func TestTASK0615LinkTokenStoredAsHash(t *testing.T) {
	now, dir := time.Unix(1_800_000_000, 0), t.TempDir()
	s := openLinks(t, dir, 1)
	l, token := newLink(t, addServer(t, s), now.Add(time.Minute))
	if err := s.AddLinkToken(t.Context(), l, now); err != nil {
		t.Fatal(err)
	}
	root := os.DirFS(dir)
	files, err := fs.Glob(root, "daemon.db*")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	hash := false
	for _, name := range files {
		b, err := fs.ReadFile(root, name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte("halvo_link_")) {
			t.Errorf("%s holds the token", name)
		}
		hash = hash || bytes.Contains(b, l.Hash[:])
	}
	if !hash {
		t.Error("the hash is in no file: the check looks at the wrong place")
	}
}

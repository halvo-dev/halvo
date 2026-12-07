package nodelink_test

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/hook"
	"github.com/halvo/halvo/internal/shared/secret"
)

// fastHasher is a cheap stand-in for Argon2id (fuzzing and the budget
// tests); it counts verifications like the login tests' counting hasher.
type fastHasher struct{ verifies atomic.Int64 }

func (*fastHasher) Hash(p secret.Secret) (string, error) {
	h := sha256.Sum256(p.RevealBytes())
	return "$argon2id$fast$" + hex.EncodeToString(h[:]), nil
}

func (f *fastHasher) Verify(p secret.Secret, phc string) (bool, error) {
	f.verifies.Add(1)
	want, _ := f.Hash(p)
	return subtle.ConstantTimeCompare([]byte(want), []byte(phc)) == 1, nil
}

// grantSet: root admins hold everything; an owner holds the configured
// server permissions (nil: all).
type grantSet struct {
	mu   sync.Mutex
	held []permissions.Permission
}

func (g *grantSet) set(p ...permissions.Permission) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = p
}

// reset restores the full M1 grants.
func (g *grantSet) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = nil
}

func (g *grantSet) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	all, err := authz.M1Grants{}.Grants(ctx, s, r)
	if s.RootAdmin || r.OwnerID != s.UserID {
		return all, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		return all, err
	}
	return slices.Clone(g.held), nil
}

type sftpWorld struct {
	p          *paneltest.Panel
	g          *grantSet
	h          *fastHasher
	a, b       *paneltest.Daemon
	owner      paneltest.User
	srvA, srvB string
}

func newSftpWorld(t testing.TB) *sftpWorld {
	t.Helper()
	w := &sftpWorld{g: &grantSet{}, h: &fastHasher{}}
	w.p = paneltest.New(t, paneltest.Options{Grants: w.g, Hasher: w.h})
	admin := w.p.Login(w.p.CreateUser("admin", true))
	w.owner = w.p.CreateUser("owner", false)
	w.a, w.b = w.p.EnrollNode("node-a"), w.p.EnrollNode("node-b")
	w.srvA, _ = w.p.CreateServer(admin, w.a.NodeID, w.owner.ID)
	w.srvB, _ = w.p.CreateServer(admin, w.b.NodeID, w.owner.ID)
	return w
}

func sftpReq(user, serverID, password string) *daemonv1.AuthenticateSftpRequest {
	return &daemonv1.AuthenticateSftpRequest{Username: user, ServerId: serverID, Password: password, ClientIp: "203.0.113.7"}
}

func (w *sftpWorld) auth(d *paneltest.Daemon, r *daemonv1.AuthenticateSftpRequest) (*daemonv1.AuthenticateSftpResponse, error) {
	return d.Client().AuthenticateSftp(context.Background(), r)
}

// SPEC-0003 AC-37 (§ Behavior 5.3, D33, S-04, S-09, T-B06): AuthenticateSftp
// grants the owner of a server of the calling node its file perms with the
// versions and a 10 min lease; every refusal is unauthenticated +
// invalid_credentials: wrong password, unknown user (after a dummy-hash
// verification), a server of another node (logged), no visibility, no
// server.files.sftp, a second factor. Malformed fields are invalid_argument.
// AC: SPEC-0003 AC-37
func TestAuthenticateSftp(t *testing.T) {
	w := newSftpWorld(t)
	g, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	if err != nil {
		t.Fatal(err)
	}
	now := w.p.Clock.Now()
	wantPerms := []string{"files.read", "files.read_content", "files.create", "files.update", "files.delete"}
	if g.GetUserId() != w.owner.ID || !slices.Equal(g.GetPerms(), wantPerms) || g.GetAuthVersion() != 1 || g.GetGrantGeneration() != 1 ||
		!g.GetAuthenticatedAt().AsTime().Equal(now) || !g.GetLeaseExpiresAt().AsTime().Equal(now.Add(10*time.Minute)) {
		t.Fatalf("grant %v", g)
	}

	before := w.h.verifies.Load()
	_, err = w.auth(w.a, sftpReq("nobody", w.srvA, "whatever password"))
	wantCode(t, "unknown user", err, connect.CodeUnauthenticated, "invalid_credentials")
	if w.h.verifies.Load() != before+1 {
		t.Fatal("an unknown user was answered without a (dummy) verification (T-B06)")
	}
	_, err = w.auth(w.a, sftpReq("owner", w.srvA, "wrong password"))
	wantCode(t, "wrong password", err, connect.CodeUnauthenticated, "invalid_credentials")
	// S-04: the correct password for the owner's server on node B, asked
	// by node A.
	_, err = w.auth(w.a, sftpReq("owner", w.srvB, w.owner.Password))
	wantCode(t, "server of another node", err, connect.CodeUnauthenticated, "invalid_credentials")
	if !strings.Contains(w.p.Logs.String(), "AuthenticateSftp for a server of another node refused") {
		t.Fatal("the foreign-server attempt was not logged")
	}
	_, err = w.auth(w.a, sftpReq("owner", "srv_01m834d12we2e8b2v8d8353hcz", w.owner.Password))
	wantCode(t, "unknown server", err, connect.CodeUnauthenticated, "invalid_credentials")
	stranger := w.p.CreateUser("stranger", false)
	_, err = w.auth(w.a, sftpReq("stranger", w.srvA, stranger.Password))
	wantCode(t, "no visibility", err, connect.CodeUnauthenticated, "invalid_credentials")
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesRead)
	_, err = w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "no files.sftp", err, connect.CodeUnauthenticated, "invalid_credentials")
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesSftp)
	if g, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil || len(g.GetPerms()) != 0 {
		t.Fatalf("sftp without file perms: %v %v", g, err)
	}
	w.g.reset()
	// D33: a second factor refuses password SFTP.
	w.p.App.Auth.SetSecondFactor(func(context.Context, db.DBTX, string) (bool, error) { return true, nil })
	_, err = w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "second factor", err, connect.CodeUnauthenticated, "invalid_credentials")
	w.p.App.Auth.SetSecondFactor(nil)

	for name, r := range map[string]*daemonv1.AuthenticateSftpRequest{
		"long username": sftpReq(strings.Repeat("a", 33), w.srvA, "x"),
		"long password": sftpReq("owner", w.srvA, strings.Repeat("p", 1025)),
		"bad client ip": {Username: "owner", ServerId: w.srvA, Password: "x", ClientIp: "not-an-ip"},
		"no client ip":  {Username: "owner", ServerId: w.srvA, Password: "x"},
	} {
		_, err := w.auth(w.a, r)
		wantCode(t, name, err, connect.CodeInvalidArgument, "validation_failed")
	}
	for name, r := range map[string]*daemonv1.AuthenticateSftpRequest{
		"bad username pattern": sftpReq("Owner!", w.srvA, w.owner.Password),
		"bad server id":        sftpReq("owner", "srv_x", w.owner.Password),
	} {
		before := w.h.verifies.Load()
		_, err := w.auth(w.a, r)
		wantCode(t, name, err, connect.CodeUnauthenticated, "invalid_credentials")
		if w.h.verifies.Load() != before {
			t.Fatalf("%s reached the password check", name)
		}
	}
	if strings.Contains(w.p.Logs.String(), w.owner.Password) {
		t.Fatal("an SFTP password reached the log (S-13)")
	}
	// Without a node assertion the RPC is node_auth_failed.
	noAuth := *w.a
	noAuth.Assertion = func() string { return "" }
	_, err = noAuth.Client().AuthenticateSftp(context.Background(), sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "no assertion", err, connect.CodeUnauthenticated, "node_auth_failed")
}

// SPEC-0003 AC-37, S-09: SFTP failures and login failures share the
// per-identifier counter; a locked account is rate_limited on both paths,
// and the per-IP counter is the daemon-reported client IP.
// AC: SPEC-0003 AC-37
func TestAuthenticateSftpSharedLockout(t *testing.T) {
	w := newSftpWorld(t)
	for i := range auth.IdentifierThreshold {
		_, err := w.auth(w.a, sftpReq("owner", w.srvA, "wrong "+string(rune('a'+i))))
		wantCode(t, "failure", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "locked", err, connect.CodeResourceExhausted, "rate_limited")
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
		Body: map[string]string{"identifier": "owner", "password": w.owner.Password}})
	if res.Status != http.StatusTooManyRequests {
		t.Fatalf("login after SFTP failures: %d", res.Status)
	}
	// The other direction: login failures lock SFTP.
	other := w.p.CreateUser("other", false)
	srv := w.srvA
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET owner_id = $1 WHERE id = $2", other.ID, srv); err != nil {
		t.Fatal(err)
	}
	for i := range auth.IdentifierThreshold {
		w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login",
			Body: map[string]string{"identifier": "other", "password": "wrong " + string(rune('a'+i))}})
	}
	_, err = w.auth(w.a, sftpReq("other", srv, other.Password))
	wantCode(t, "SFTP after login failures", err, connect.CodeResourceExhausted, "rate_limited")
	// After the lock window the correct password works and resets.
	w.p.Clock.Advance(auth.LockoutWindow + time.Second)
	if _, err := w.auth(w.a, sftpReq("other", srv, other.Password)); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0003 AC-37 (§ Limits): AuthenticateSftp has a per-node budget of
// 20/s with a burst of 50; the 51st call at one instant is rate_limited,
// another node's budget is separate, and it refills over time.
// AC: SPEC-0003 AC-37
func TestAuthenticateSftpBudget(t *testing.T) {
	w := newSftpWorld(t)
	// Malformed usernames consume the budget without a password check.
	for i := range nodelink.SftpAuthBurst {
		_, err := w.auth(w.a, sftpReq("X", w.srvA, "p"))
		wantCode(t, "burst "+string(rune('0'+i%10)), err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "over budget", err, connect.CodeResourceExhausted, "rate_limited")
	if _, err := w.auth(w.b, sftpReq("owner", w.srvB, w.owner.Password)); err != nil {
		t.Fatalf("node B's budget: %v", err)
	}
	w.p.Clock.Advance(time.Second / nodelink.SftpAuthRate)
	if _, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil {
		t.Fatalf("after refill: %v", err)
	}
}

func lease(session, user, server string, at time.Time, av, gg uint64) *daemonv1.SftpLease {
	return &daemonv1.SftpLease{SessionId: session, UserId: user, ServerId: server, AuthenticatedAt: timestamppb.New(at), AuthVersion: av, GrantGeneration: gg}
}

func renew(t *testing.T, d *paneltest.Daemon, leases ...*daemonv1.SftpLease) []*daemonv1.SftpLeaseRenewal {
	t.Helper()
	res, err := d.Client().RenewSftpSessions(context.Background(), &daemonv1.RenewSftpSessionsRequest{Leases: leases})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.GetRenewals()) != len(leases) {
		t.Fatalf("%d renewals for %d leases", len(res.GetRenewals()), len(leases))
	}
	var got, want []string
	for _, r := range res.GetRenewals() {
		got = append(got, r.GetSessionId())
	}
	for _, l := range leases {
		want = append(want, l.GetSessionId())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("renewals for %v, want %v (request order)", got, want)
	}
	return res.GetRenewals()
}

// SPEC-0003 AC-37 (§ Behavior 5.8, D47, S-04): RenewSftpSessions answers
// one renewal per lease in order: valid with the current perms and +10 min
// (never past 24 h); invalid for a changed auth_version or grant_generation,
// a session older than 24 h, a server of another node (logged), a user who
// lost server.files.sftp or has a second factor. 0 or 1 001 leases are
// invalid_argument.
// AC: SPEC-0003 AC-37
func TestRenewSftpSessions(t *testing.T) {
	w := newSftpWorld(t)
	g, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	if err != nil {
		t.Fatal(err)
	}
	at := g.GetAuthenticatedAt().AsTime()
	w.p.Clock.Advance(5 * time.Minute)
	now := w.p.Clock.Now()
	r := renew(t, w.a,
		lease("s-ok", w.owner.ID, w.srvA, at, 1, 1),
		lease("s-foreign", w.owner.ID, w.srvB, at, 1, 1),
		lease("s-av", w.owner.ID, w.srvA, at, 2, 1),
		lease("s-gg", w.owner.ID, w.srvA, at, 1, 2),
		lease("s-old", w.owner.ID, w.srvA, now.Add(-24*time.Hour-time.Second), 1, 1),
		lease("s-near", w.owner.ID, w.srvA, now.Add(-24*time.Hour+time.Minute), 1, 1),
		lease("s-future", w.owner.ID, w.srvA, now.Add(time.Hour), 1, 1),
		&daemonv1.SftpLease{SessionId: "s-malformed", UserId: "x", ServerId: w.srvA, AuthVersion: 1, GrantGeneration: 1},
	)
	valid := map[string]bool{}
	for _, x := range r {
		valid[x.GetSessionId()] = x.GetValid()
	}
	if !valid["s-ok"] || !valid["s-near"] || valid["s-foreign"] || valid["s-av"] || valid["s-gg"] || valid["s-old"] || valid["s-future"] || valid["s-malformed"] {
		t.Fatalf("validity %v", valid)
	}
	if !r[0].GetLeaseExpiresAt().AsTime().Equal(now.Add(10*time.Minute)) || len(r[0].GetPerms()) != 5 {
		t.Fatalf("renewal %v", r[0])
	}
	if !r[5].GetLeaseExpiresAt().AsTime().Equal(now.Add(time.Minute)) {
		t.Fatalf("lease past 24 h: %v", r[5].GetLeaseExpiresAt().AsTime())
	}
	if !strings.Contains(w.p.Logs.String(), "RenewSftpSessions lease for a server of another node refused") {
		t.Fatal("the foreign lease was not logged")
	}
	// New perms on renewal, and invalid without server.files.sftp.
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesSftp, permissions.ServerFilesRead)
	if r := renew(t, w.a, lease("s", w.owner.ID, w.srvA, at, 1, 1)); !r[0].GetValid() || !slices.Equal(r[0].GetPerms(), []string{"files.read"}) {
		t.Fatalf("narrowed perms: %v", r[0])
	}
	w.g.set(permissions.ServerDetailsRead, permissions.ServerFilesRead)
	if r := renew(t, w.a, lease("s", w.owner.ID, w.srvA, at, 1, 1)); r[0].GetValid() {
		t.Fatal("valid without server.files.sftp")
	}
	w.g.reset()
	w.p.App.Auth.SetSecondFactor(func(context.Context, db.DBTX, string) (bool, error) { return true, nil })
	if r := renew(t, w.a, lease("s", w.owner.ID, w.srvA, at, 1, 1)); r[0].GetValid() {
		t.Fatal("valid with a second factor")
	}
	w.p.App.Auth.SetSecondFactor(nil)
	// A server revocation changes the generation: the lease becomes invalid.
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		_, _, err := w.p.App.Revoker.RevokeServer(context.Background(), tx, w.srvA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := renew(t, w.a, lease("s", w.owner.ID, w.srvA, at, 1, 1), lease("t", w.owner.ID, w.srvA, at, 1, 2)); r[0].GetValid() || !r[1].GetValid() {
		t.Fatalf("after RevokeServer: %v", r)
	}

	for name, n := range map[string]int{"no leases": 0, "1001 leases": 1001} {
		leases := make([]*daemonv1.SftpLease, n)
		for i := range leases {
			leases[i] = lease("s", w.owner.ID, w.srvA, at, 1, 2)
		}
		_, err := w.a.Client().RenewSftpSessions(context.Background(), &daemonv1.RenewSftpSessionsRequest{Leases: leases})
		wantCode(t, name, err, connect.CodeInvalidArgument, "validation_failed")
	}
	thousand := make([]*daemonv1.SftpLease, 1000)
	for i := range thousand {
		thousand[i] = lease("s", w.owner.ID, w.srvA, at, 1, 2)
	}
	if r := renew(t, w.a, thousand...); !r[999].GetValid() {
		t.Fatal("1000 leases refused")
	}
}

// SPEC-0003 AC-37 (S-04): GetRevocationSnapshot of a node holds only its
// own servers and the users with access to them (their owners and the root
// admins); a page token of another node is invalid_argument.
// AC: SPEC-0003 AC-37
func TestRevocationSnapshotNodeBound(t *testing.T) {
	w := newSftpWorld(t)
	onlyB := w.p.CreateUser("onlyb", false)
	if _, err := w.p.Pool.Exec(context.Background(), "UPDATE servers.servers SET owner_id = $1 WHERE id = $2", onlyB.ID, w.srvB); err != nil {
		t.Fatal(err)
	}
	res, err := w.a.Client().GetRevocationSnapshot(context.Background(), &daemonv1.GetRevocationSnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var users, srvs []string
	for _, u := range res.GetUsers() {
		users = append(users, u.GetUserId())
	}
	for _, s := range res.GetServers() {
		srvs = append(srvs, s.GetServerId())
	}
	if !slices.Contains(users, w.owner.ID) || slices.Contains(users, onlyB.ID) || len(users) != 2 || !slices.Equal(srvs, []string{w.srvA}) || res.GetNextPageToken() != "" {
		t.Fatalf("node A snapshot: users %v servers %v", users, srvs)
	}
	for name, tok := range map[string]string{
		"garbage":  "!!!",
		"too long": strings.Repeat("A", 2000),
		"foreign":  foreignToken(t, w),
	} {
		_, err := w.b.Client().GetRevocationSnapshot(context.Background(), &daemonv1.GetRevocationSnapshotRequest{PageToken: tok})
		wantCode(t, name, err, connect.CodeInvalidArgument, "validation_failed")
	}
}

// foreignToken returns a valid next-page token of node A (a snapshot of
// more than one page).
func foreignToken(t *testing.T, w *sftpWorld) string {
	t.Helper()
	bulkRootAdmins(t, w.p, authz.SnapshotPageSize)
	res, err := w.a.Client().GetRevocationSnapshot(context.Background(), &daemonv1.GetRevocationSnapshotRequest{})
	if err != nil || res.GetNextPageToken() == "" {
		t.Fatalf("no second page: %v", err)
	}
	return res.GetNextPageToken()
}

// bulkRootAdmins inserts n root admins directly (fast, for page limits).
func bulkRootAdmins(t testing.TB, p *paneltest.Panel, n int) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), `INSERT INTO auth.users (id, username, email, password_hash, root_admin, created_at)
		SELECT 'usr_' || lpad(to_hex(i), 26, '0'), 'bulk' || i, 'bulk' || i || '@example.test', '$argon2id$x', true, now()
		FROM generate_series(1, $1) AS i`, n); err != nil {
		t.Fatal(err)
	}
}

// sftpSeeds are the AuthenticateSftp attack corpus.
func sftpSeeds(owner, password, own, foreign string) []*daemonv1.AuthenticateSftpRequest {
	return []*daemonv1.AuthenticateSftpRequest{
		sftpReq("owner", own, password),
		sftpReq("owner", foreign, password),
		sftpReq("owner", own, "wrong"),
		sftpReq("Owner", own, password),
		sftpReq("owner ", own, password),
		sftpReq("owner.srv", own, password),
		sftpReq("", "", ""),
		sftpReq(strings.Repeat("o", 40), own, password),
		sftpReq("owner", strings.Repeat("s", 4096), password),
		sftpReq("owner", own, strings.Repeat("\x00", 1024)),
		sftpReq("owner", own, "pässwörd ✓ with unicode"),
		{Username: "owner", ServerId: own, Password: password, ClientIp: "::ffff:203.0.113.7"},
		{Username: "owner", ServerId: own, Password: password, ClientIp: "fe80::1%eth0"},
		{Username: "owner", ServerId: own, Password: password, ClientIp: ""},
		{Username: owner, ServerId: foreign, Password: password, ClientIp: "2001:db8::1"},
	}
}

// checkSftp runs one AuthenticateSftp request of node A and asserts the
// invariants: never a grant for a server that is not node A's (S-04), only
// the documented error codes, never an internal error, never the password
// in the log.
func checkSftp(t *testing.T, w *sftpWorld, r *daemonv1.AuthenticateSftpRequest) (granted bool) {
	for _, f := range []string{r.GetUsername(), r.GetServerId(), r.GetPassword(), r.GetClientIp()} {
		if !utf8.ValidString(f) {
			return false // proto3 strings are UTF-8: no client can send it
		}
	}
	w.p.Clock.Advance(time.Second) // keep the per-node budget open
	g, err := w.auth(w.a, r)
	if err == nil {
		if r.GetServerId() != w.srvA || g.GetUserId() != w.owner.ID {
			t.Fatalf("grant %v for %v: only the owner on node A's server may pass", g, r)
		}
		return true
	}
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatalf("not a Connect error: %v", err)
	}
	switch code := paneltest.ErrorCode(err); {
	case ce.Code() == connect.CodeUnauthenticated && code == "invalid_credentials":
	case ce.Code() == connect.CodeResourceExhausted && code == "rate_limited":
	case ce.Code() == connect.CodeInvalidArgument && code == "validation_failed":
	default:
		t.Fatalf("AuthenticateSftp(%v) = %v (%s)", r, err, code)
	}
	if r.GetPassword() != "" && len(r.GetPassword()) > 8 && strings.Contains(w.p.Logs.String(), r.GetPassword()) {
		t.Fatalf("password of %v in the log", r)
	}
	return false
}

var (
	fuzzSftp     *sftpWorld
	fuzzSftpOnce sync.Mutex
)

// FuzzAuthenticateSftp is the AC-40 target: arbitrary usernames, server
// IDs, passwords and client IPs from node A, against a panel where the
// owner's correct password is part of the corpus; no grant is ever issued
// for node B's server or to anyone but the owner on node A's server.
// AC: SPEC-0003 AC-40
func FuzzAuthenticateSftp(f *testing.F) {
	fuzzSftpOnce.Lock()
	defer fuzzSftpOnce.Unlock()
	fuzzSftp = newSftpWorld(f)
	f.Cleanup(func() { fuzzSftp = nil })
	for _, r := range sftpSeeds(fuzzSftp.owner.Username, fuzzSftp.owner.Password, fuzzSftp.srvA, fuzzSftp.srvB) {
		f.Add(r.GetUsername(), r.GetServerId(), r.GetPassword(), r.GetClientIp())
	}
	f.Fuzz(func(t *testing.T, user, server, password, ip string) {
		_ = checkSftp(t, fuzzSftp, &daemonv1.AuthenticateSftpRequest{Username: user, ServerId: server, Password: password, ClientIp: ip})
	})
}

// TestAttackAuthenticateSftp runs the AuthenticateSftp corpus (task attack).
func TestAttackAuthenticateSftp(t *testing.T) {
	w := newSftpWorld(t)
	grants := 0
	for _, r := range sftpSeeds(w.owner.Username, w.owner.Password, w.srvA, w.srvB) {
		// Each seed on fresh counters, so earlier failures do not lock it.
		if _, err := w.p.Pool.Exec(context.Background(), "DELETE FROM auth.login_counters"); err != nil {
			t.Fatal(err)
		}
		if checkSftp(t, w, r) {
			grants++
		}
	}
	// The plain valid seed and its IPv4-mapped and zoned client IP variants.
	if grants != 3 {
		t.Fatalf("%d seeds granted, want 3", grants)
	}
}

// SPEC-0003 AC-36: an SFTP authentication paused after the password check
// (Argon2) and before its grant transaction, while the password changes,
// gets no grant: auth_version moved under the user row lock.
// AC: SPEC-0003 AC-36
func TestAuthenticateSftpVersusPasswordChange(t *testing.T) {
	w := newSftpWorld(t)
	cookie := w.p.Login(w.owner)
	ready, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.SftpVerified && n.Add(1) == 1 {
			close(ready)
			<-release
		}
	})
	t.Cleanup(func() { w.p.App.Auth.Hooks.Set(nil) })
	done := make(chan error, 1)
	go func() {
		_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
		done <- err
	}()
	paneltest.Wait(t, ready)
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
		Body: map[string]string{"current_password": w.owner.Password, "new_password": "a completely new sftp passphrase"}})
	if res.Status != http.StatusNoContent {
		close(release)
		t.Fatalf("change: %d %s", res.Status, res.Body)
	}
	close(release)
	wantCode(t, "paused SFTP auth", <-done, connect.CodeUnauthenticated, "invalid_credentials")
	// The new password grants with the new version.
	g, err := w.auth(w.a, sftpReq("owner", w.srvA, "a completely new sftp passphrase"))
	if err != nil || g.GetAuthVersion() != 2 {
		t.Fatalf("after the change: %v %v", g, err)
	}
}

// Review B2 (D19/D27 fencing): an AuthenticateSftp whose password check
// passed under the old key, while the node re-enrolls, must not finish its
// grant: the grant transaction locks the node row first and sees the new
// epoch.
func TestSftpGrantFencedByReenrollment(t *testing.T) {
	w := newSftpWorld(t)
	ready, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int64
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == hook.SftpVerified && n.Add(1) == 1 {
			close(ready)
			<-release
		}
	})
	t.Cleanup(func() { w.p.App.Auth.Hooks.Set(nil) })
	done := make(chan error, 1)
	go func() {
		_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
		done <- err
	}()
	paneltest.Wait(t, ready)
	renewed := reenroll(t, w.p, w.a.NodeID)
	if renewed.Epoch != 2 {
		close(release)
		t.Fatalf("epoch %d", renewed.Epoch)
	}
	close(release)
	wantNodeAuthFailed(t, "old-epoch SFTP grant after re-enrollment", paneltest.Outcome(t, done))
	// The new key gets grants; the fence did not count a failure.
	if _, err := w.auth(renewed, sftpReq("owner", w.srvA, w.owner.Password)); err != nil {
		t.Fatalf("new key: %v", err)
	}
}

// Review B2: RenewSftpSessions and GetRevocationSnapshot of a key that is
// replaced after its assertion was verified are fenced in their
// transaction (no unlocked preflight decides).
func TestSftpRenewalAndSnapshotFenced(t *testing.T) {
	for _, rpc := range []string{"RenewSftpSessions", "GetRevocationSnapshot"} {
		t.Run(rpc, func(t *testing.T) {
			w := newSftpWorld(t)
			g, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
			if err != nil {
				t.Fatal(err)
			}
			ready, release := make(chan struct{}), make(chan struct{})
			tp := tracedLink(t, w.p, pauseAt("RecordJTI", ready, release))
			stale := *w.a
			stale.P = tp
			done := make(chan error, 1)
			go func() {
				var err error
				if rpc == "RenewSftpSessions" {
					_, err = stale.Client().RenewSftpSessions(context.Background(), &daemonv1.RenewSftpSessionsRequest{
						Leases: []*daemonv1.SftpLease{lease("s", w.owner.ID, w.srvA, g.GetAuthenticatedAt().AsTime(), 1, 1)}})
				} else {
					_, err = stale.Client().GetRevocationSnapshot(context.Background(), &daemonv1.GetRevocationSnapshotRequest{})
				}
				done <- err
			}()
			paneltest.Wait(t, ready)
			reenroll(t, w.p, w.a.NodeID)
			close(release)
			wantNodeAuthFailed(t, rpc+" of a replaced key", paneltest.Outcome(t, done))
		})
	}
}

// Review S3 (ADR-0026): the per-node AuthenticateSftp budget lives in
// PostgreSQL; a recreated handler on the same database (a restart, a second
// instance) continues with what is left instead of a fresh burst.
func TestSftpBudgetSurvivesHandlerRestart(t *testing.T) {
	w := newSftpWorld(t)
	for range nodelink.SftpAuthBurst {
		_, err := w.auth(w.a, sftpReq("X", w.srvA, "p"))
		wantCode(t, "burst", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err := w.auth(w.a, sftpReq("X", w.srvA, "p"))
	wantCode(t, "original handler exhausted", err, connect.CodeResourceExhausted, "rate_limited")
	restarted := tracedLink(t, w.p, func(string) {})
	again := *w.a
	again.P = restarted
	_, err = again.Client().AuthenticateSftp(context.Background(), sftpReq("X", w.srvA, "p"))
	wantCode(t, "same database after a handler restart", err, connect.CodeResourceExhausted, "rate_limited")
	w.p.Clock.Advance(time.Second / nodelink.SftpAuthRate)
	_, err = again.Client().AuthenticateSftp(context.Background(), sftpReq("X", w.srvA, "p"))
	wantCode(t, "refilled", err, connect.CodeUnauthenticated, "invalid_credentials")
}

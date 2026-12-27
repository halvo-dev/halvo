package nodelink_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/crypto/ssh"

	genactivity "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/settings"
)

// sshKey is a generated Ed25519 key with its authorized_keys line.
type sshKey struct {
	pub  ssh.PublicKey
	line string
}

func newSSHKey(t *testing.T) sshKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sshKey{pub: k, line: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))}
}

func keyReq(user, serverID string, k sshKey) *daemonv1.AuthenticateSftpKeyRequest {
	return &daemonv1.AuthenticateSftpKeyRequest{Username: user, ServerId: serverID, KeyType: k.pub.Type(), KeyBlob: k.pub.Marshal(), ClientIp: "203.0.113.7"}
}

// sudoCookie logs u in and enters sudo mode by password.
func sudoCookie(t *testing.T, p *paneltest.Panel, u paneltest.User) string {
	t.Helper()
	cookie := p.Login(u)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: cookie,
		Body: map[string]string{"method": "password", "password": u.Password}})
	if res.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", res.Status, res.Body)
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			cookie = c.Value
		}
	}
	return cookie
}

// addKey adds k to the account behind the sudo cookie and returns its ID.
func addKey(t *testing.T, p *paneltest.Panel, cookie string, k sshKey) string {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/ssh-keys", Cookie: cookie,
		Body: map[string]string{"name": "laptop", "public_key": k.line}})
	if res.Status != http.StatusCreated {
		t.Fatalf("add ssh key: %d %s", res.Status, res.Body)
	}
	var out struct {
		ID string `json:"id"`
	}
	res.JSON(t, &out)
	return out.ID
}

// removeKey removes the key and returns the acting session's rotated
// cookie (SPEC-0009 D62, D72).
func removeKey(t *testing.T, p *paneltest.Panel, cookie, id string) string {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodDelete, Path: "/api/client/account/ssh-keys/" + id, Cookie: cookie})
	if res.Status != http.StatusNoContent {
		t.Fatalf("remove ssh key: %d %s", res.Status, res.Body)
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.Name == "__Host-halvo_session" {
			cookie = c.Value
		}
	}
	return cookie
}

func keyLease(session, user, server string, g *daemonv1.AuthenticateSftpResponse) *daemonv1.SftpLease {
	return &daemonv1.SftpLease{SessionId: session, UserId: user, ServerId: server, AuthenticatedAt: g.GetAuthenticatedAt(),
		AuthVersion: g.GetAuthVersion(), GrantGeneration: g.GetGrantGeneration(),
		AuthMethod: g.GetAuthMethod(), SshKeyId: g.GetSshKeyId(), KeyFingerprint: g.GetKeyFingerprint()}
}

func settingsEvent() genactivity.Event {
	return genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
}

func setPolicy(t *testing.T, p *paneltest.Panel, k gensettings.Key, v string) {
	t.Helper()
	if _, err := p.App.Settings.Update(context.Background(), settingsEvent(), map[string]settings.Change{string(k): {Value: v}}); err != nil {
		t.Fatal(err)
	}
}

// SPEC-0009 AC-13 (D22, D42, S-04, S-09, T-A03): AuthenticateSftpKey over
// the real NodeLink server grants the owner's own key for a server of the
// calling node with auth_method PUBLIC_KEY, the key's ID and fingerprint;
// a key the user does not own, an unknown user, a server of another node
// and a malformed or oversized request fail like a wrong key
// (invalid_credentials, after the response floor); a non-compliant user
// (D40) gets no grant; a password grant says PASSWORD.
// AC: SPEC-0009 AC-13
func TestAuthenticateSftpKey(t *testing.T) {
	w := newSftpWorld(t)
	k := newSSHKey(t)
	keyID := addKey(t, w.p, sudoCookie(t, w.p, w.owner), k)
	fp := ssh.FingerprintSHA256(k.pub)
	w.p.Waits.Take()

	res, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	if err != nil {
		t.Fatal(err)
	}
	g := res.GetGrant()
	now := w.p.Clock.Now()
	if g.GetUserId() != w.owner.ID || g.GetAuthMethod() != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY ||
		g.GetSshKeyId() != keyID || g.GetKeyFingerprint() != fp || len(g.GetPerms()) != 5 ||
		!g.GetLeaseExpiresAt().AsTime().Equal(now.Add(10*time.Minute)) {
		t.Fatalf("key grant %v", g)
	}
	if pw, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil ||
		pw.GetAuthMethod() != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD || pw.GetSshKeyId() != "" || pw.GetKeyFingerprint() != "" {
		t.Fatalf("password grant %v %v", pw, err)
	}

	// D40: under auth.mfa_required = all a user without a factor gets no
	// key grant; D42: with a second factor the key login is granted.
	setPolicy(t, w.p, gensettings.AuthMfaRequired, "all")
	_, err = w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	wantCode(t, "non-compliant", err, connect.CodeUnauthenticated, "invalid_credentials")
	w.p.App.Auth.SetSecondFactor(func(context.Context, db.DBTX, string) (bool, error) { return true, nil })
	if _, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k)); err != nil {
		t.Fatalf("MFA user's key login: %v", err)
	}
	w.p.App.Auth.SetSecondFactor(nil)
	setPolicy(t, w.p, gensettings.AuthMfaRequired, "none")

	other := newSSHKey(t)
	stranger := w.p.CreateUser("stranger", false)
	addKey(t, w.p, sudoCookie(t, w.p, stranger), other)
	w.p.Waits.Take()
	big := keyReq("owner", w.srvA, k)
	big.KeyBlob = make([]byte, nodelink.MaxSftpKeyBlobBytes+1)
	longType := keyReq("owner", w.srvA, k)
	longType.KeyType = strings.Repeat("x", nodelink.MaxSftpKeyTypeBytes+1)
	empty := keyReq("owner", w.srvA, k)
	empty.KeyBlob = nil
	for name, r := range map[string]*daemonv1.AuthenticateSftpKeyRequest{
		"key of another user":    keyReq("owner", w.srvA, other),
		"unknown key":            keyReq("owner", w.srvA, newSSHKey(t)),
		"unknown user":           keyReq("nobody", w.srvA, k),
		"server of another node": keyReq("owner", w.srvB, k),
		"unknown server":         keyReq("owner", "srv_01m834d12we2e8b2v8d8353hcz", k),
		"no visibility":          keyReq("stranger", w.srvA, other),
		"oversized key blob":     big,
		"long key type":          longType,
		"empty key blob":         empty,
		"long username":          keyReq(strings.Repeat("a", 33), w.srvA, k),
		"bad server id":          keyReq("owner", "srv_x", k),
	} {
		_, err := w.a.Client().AuthenticateSftpKey(context.Background(), r)
		wantCode(t, name, err, connect.CodeUnauthenticated, "invalid_credentials")
		if waits := w.p.Waits.Take(); len(waits) == 0 || waits[len(waits)-1] <= 0 {
			t.Fatalf("%s answered without the response floor: %v", name, waits)
		}
	}
	if !strings.Contains(w.p.Logs.String(), "AuthenticateSftpKey for a server of another node refused") {
		t.Fatal("the foreign-server key attempt was not logged")
	}
	_, err = w.a.Client().AuthenticateSftpKey(context.Background(), &daemonv1.AuthenticateSftpKeyRequest{Username: "owner", ServerId: w.srvA, KeyType: k.pub.Type(), KeyBlob: k.pub.Marshal(), ClientIp: "nope"})
	wantCode(t, "bad client ip", err, connect.CodeInvalidArgument, "validation_failed")

	// Without a node assertion the RPC is node_auth_failed (S-04).
	noAuth := *w.a
	noAuth.Assertion = func() string { return "" }
	_, err = noAuth.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	wantCode(t, "no assertion", err, connect.CodeUnauthenticated, "node_auth_failed")
}

// SPEC-0009 AC-13 (S-09, D22): key and password failures share one
// lockout bucket: failed key logins lock the password path of the same
// account and failed passwords lock the key path.
// AC: SPEC-0009 AC-13
func TestAuthenticateSftpKeySharedLockout(t *testing.T) {
	w := newSftpWorld(t)
	k := newSSHKey(t)
	addKey(t, w.p, sudoCookie(t, w.p, w.owner), k)
	for range auth.IdentifierThreshold {
		_, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, newSSHKey(t)))
		wantCode(t, "foreign key", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "password after key failures", err, connect.CodeResourceExhausted, "rate_limited")
	_, err = w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	wantCode(t, "own key after key failures", err, connect.CodeResourceExhausted, "rate_limited")

	w2 := newSftpWorld(t)
	k2 := newSSHKey(t)
	addKey(t, w2.p, sudoCookie(t, w2.p, w2.owner), k2)
	for i := range auth.IdentifierThreshold {
		_, err := w2.auth(w2.a, sftpReq("owner", w2.srvA, "wrong "+string(rune('a'+i))))
		wantCode(t, "wrong password", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err = w2.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w2.srvA, k2))
	wantCode(t, "key after password failures", err, connect.CodeResourceExhausted, "rate_limited")
}

// SPEC-0009 AC-23 (D42, D23, D40): key leases carry auth_method, ssh_key_id
// and key_fingerprint through renewal. An MFA user's key session renews
// while a password lease of the same user is refused; a lease whose key
// was removed, or whose ID and fingerprint do not name one key of the user
// (a relabeled password lease), is invalid; a password lease is invalid
// once the user switched password SFTP off; a key lease of a user who no
// longer complies with auth.mfa_required is invalid.
// AC: SPEC-0009 AC-23
func TestRenewSftpKeyLeases(t *testing.T) {
	w := newSftpWorld(t)
	k, k2 := newSSHKey(t), newSSHKey(t)
	cookie := sudoCookie(t, w.p, w.owner)
	addKey(t, w.p, cookie, k)
	id2 := addKey(t, w.p, cookie, k2)
	res, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	if err != nil {
		t.Fatal(err)
	}
	g := res.GetGrant()
	pw, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	if err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(5 * time.Minute)
	valid := func(leases ...*daemonv1.SftpLease) []bool {
		t.Helper()
		var out []bool
		for _, r := range renew(t, w.a, leases...) {
			out = append(out, r.GetValid())
		}
		return out
	}
	relabeled := keyLease("relabeled", w.owner.ID, w.srvA, g)
	relabeled.SshKeyId = id2 // the other key's ID with this key's fingerprint
	noFP := keyLease("no-fp", w.owner.ID, w.srvA, g)
	noFP.KeyFingerprint = ""
	unspecified := keyLease("unspecified", w.owner.ID, w.srvA, pw)
	unspecified.AuthMethod = daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_UNSPECIFIED
	if got := valid(keyLease("key", w.owner.ID, w.srvA, g), keyLease("password", w.owner.ID, w.srvA, pw), relabeled, noFP, unspecified); !slices.Equal(got, []bool{true, true, false, false, true}) {
		t.Fatalf("renewals %v", got)
	}

	// D42: a user with a second factor keeps the key session, the
	// password lease (also UNSPECIFIED) is refused.
	w.p.App.Auth.SetSecondFactor(func(context.Context, db.DBTX, string) (bool, error) { return true, nil })
	if got := valid(keyLease("key", w.owner.ID, w.srvA, g), keyLease("password", w.owner.ID, w.srvA, pw), unspecified); !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("MFA user renewals %v", got)
	}
	w.p.App.Auth.SetSecondFactor(nil)

	// D23: key-only mode ends the password lease at its renewal.
	off := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/account/sftp", Cookie: cookie, Body: map[string]bool{"password_login": false}})
	if off.Status != http.StatusOK {
		t.Fatalf("sftp off: %d %s", off.Status, off.Body)
	}
	if got := valid(keyLease("key", w.owner.ID, w.srvA, g), keyLease("password", w.owner.ID, w.srvA, pw)); !slices.Equal(got, []bool{true, false}) {
		t.Fatalf("key-only renewals %v", got)
	}

	// D40: under mfa_required = all the user without a factor is not
	// compliant; no lease renews.
	setPolicy(t, w.p, gensettings.AuthMfaRequired, "all")
	if got := valid(keyLease("key", w.owner.ID, w.srvA, g)); !slices.Equal(got, []bool{false}) {
		t.Fatalf("non-compliant renewal %v", got)
	}
	setPolicy(t, w.p, gensettings.AuthMfaRequired, "none")

	// Removing the other key bumps auth_version (D42), so even this key's
	// lease of the old version is invalid; a lease of the new version for
	// the removed key is invalid because the key is gone.
	removeKey(t, w.p, cookie, id2)
	if got := valid(keyLease("key", w.owner.ID, w.srvA, g)); !slices.Equal(got, []bool{false}) {
		t.Fatalf("after a key removal %v", got)
	}
	gone := keyLease("gone", w.owner.ID, w.srvA, g)
	gone.SshKeyId, gone.KeyFingerprint = id2, ssh.FingerprintSHA256(k2.pub)
	gone.AuthVersion = g.GetAuthVersion() + 1
	again, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
	if err != nil {
		t.Fatal(err)
	}
	if again.GetGrant().GetAuthVersion() != gone.GetAuthVersion() {
		t.Fatalf("auth_version after removal %d, want %d", again.GetGrant().GetAuthVersion(), gone.GetAuthVersion())
	}
	if got := valid(gone, keyLease("fresh", w.owner.ID, w.srvA, again.GetGrant())); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("removed key lease %v", got)
	}
}

// SPEC-0009 AC-23 (D42, S-03): removing an SSH key writes the user's
// revocation; a daemon that is offline gets it at reconnect (Hello
// catch-up), a connected one as a pushed RevokeSessions command, so every
// SFTP session of the user ends at its next check.
// AC: SPEC-0009 AC-23
func TestSftpKeyRemovalRevokes(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	k := newSSHKey(t)
	cookie := sudoCookie(t, w.p, w.owner)
	id := addKey(t, w.p, cookie, k)
	res, err := w.a.Client().AuthenticateSftpKey(ctx, keyReq("owner", w.srvA, k))
	if err != nil {
		t.Fatal(err)
	}
	head, err := w.a.HelloWith(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cursor := head.GetRevocationHead()

	// Offline: the entry waits in the log for the reconnect.
	cookie = removeKey(t, w.p, cookie, id)
	hello, err := w.a.HelloWith(nil, cursor)
	if err != nil {
		t.Fatal(err)
	}
	rs := hello.GetRevocations()
	if len(rs) != 1 || rs[0].GetUser().GetUserId() != w.owner.ID || rs[0].GetUser().GetAuthVersion() <= res.GetGrant().GetAuthVersion() {
		t.Fatalf("catch-up after removal: %v", rs)
	}

	// Online: a connected daemon gets the command pushed.
	id = addKey(t, w.p, cookie, k)
	w.a.MustHello(t)
	stream := w.a.Connect(t)
	waitFor(t, func() bool { return w.p.App.Registry.(*nodelink.MemRegistry).Connected(w.a.NodeID) })
	removeKey(t, w.p, cookie, id)
	var cmd string
	if err := w.p.Pool.QueryRow(ctx, `SELECT id FROM authz.revocation_commands WHERE node_id = $1 ORDER BY seq DESC LIMIT 1`, w.a.NodeID).Scan(&cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.App.Revoker.Deliver(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Next(t)
	if err != nil {
		t.Fatal(err)
	}
	if e := msg.GetCommand().GetRevokeSessions().GetRevocation(); e.GetUser().GetUserId() != w.owner.ID {
		t.Fatalf("pushed %v", msg)
	}
}

// SPEC-0009 AC-23 (D42): a key login racing the key's removal has one
// serial order: either it is refused, or its grant carries the old
// auth_version, which the removal's revocation ends.
// AC: SPEC-0009 AC-23
func TestSftpKeyLoginRacesRemoval(t *testing.T) {
	w := newSftpWorld(t)
	ctx := context.Background()
	for i := range 5 {
		k := newSSHKey(t)
		cookie := sudoCookie(t, w.p, w.owner)
		id := addKey(t, w.p, cookie, k)
		var before int64
		if err := w.p.Pool.QueryRow(ctx, `SELECT auth_version FROM auth.users WHERE id = $1`, w.owner.ID).Scan(&before); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var res *daemonv1.AuthenticateSftpKeyResponse
		var err error
		go func() {
			defer close(done)
			res, err = w.a.Client().AuthenticateSftpKey(ctx, keyReq("owner", w.srvA, k))
		}()
		removeKey(t, w.p, cookie, id)
		<-done
		switch {
		case err != nil:
			if connect.CodeOf(err) != connect.CodeUnauthenticated {
				t.Fatalf("round %d: %v", i, err)
			}
		case int64(res.GetGrant().GetAuthVersion()) != before: //nolint:gosec // small test versions
			t.Fatalf("round %d: grant at auth_version %d after a removal from %d", i, res.GetGrant().GetAuthVersion(), before)
		default:
			if r := renew(t, w.a, keyLease("s", w.owner.ID, w.srvA, res.GetGrant())); r[0].GetValid() {
				t.Fatalf("round %d: the raced grant still renews", i)
			}
		}
	}
}

// A fingerprint that PostgreSQL would refuse costs its own lease, not the
// renewal of every session of the node.
// Task: TASK-0661 AC-01
func TestRenewSftpKeyLeaseWithAMalformedFingerprintAlone(t *testing.T) {
	w := newSftpWorld(t)
	k := newSSHKey(t)
	addKey(t, w.p, sudoCookie(t, w.p, w.owner), k)
	res, err := w.a.Client().AuthenticateSftpKey(t.Context(), keyReq("owner", w.srvA, k))
	if err != nil {
		t.Fatal(err)
	}
	good := keyLease("good", w.owner.ID, w.srvA, res.GetGrant())
	bad := keyLease("bad", w.owner.ID, w.srvA, res.GetGrant())
	bad.KeyFingerprint += "\x00"
	var valid []bool
	for _, r := range renew(t, w.a, good, bad, good) {
		valid = append(valid, r.GetValid())
	}
	if !slices.Equal(valid, []bool{true, false, true}) {
		t.Fatalf("valid leases %v", valid)
	}
}

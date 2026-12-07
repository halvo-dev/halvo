package auth_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 AC-28 (TASK-0151; D9, D21–D23, D40, D42, D72; T-A02, T-A03,
// S-03, S-09): SSH keys are added and removed in sudo mode, unique by
// fingerprint per user and limited to 50; a removal bumps auth_version and
// writes RevokeUser in its transaction; the SFTP key grant matches the
// fingerprint in the named user's keys under the shared lockout, keeps MFA
// users' key logins and serializes against a concurrent removal; the
// key-only switch refuses passwords.

// newSSHKey is a fresh ed25519 key: its authorized_keys line (with a
// comment) and the public key.
func newSSHKey(t testing.TB) (string, ssh.PublicKey) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k := mustSSHPub(t, pub)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) + " someone@workstation", k
}

func (w *mfaWorld) addSSHKey(sess auth.Session, name string) (auth.SSHKey, ssh.PublicKey) {
	w.t.Helper()
	line, pub := newSSHKey(w.t)
	k, err := w.p.App.Auth.CreateSSHKey(context.Background(), sess, name, line, testClient)
	if err != nil {
		w.t.Fatal(err)
	}
	return k, pub
}

// sshKeyEvent reports whether ev is an SSH-key event of userID about keyID
// with the key's name and fingerprint as properties.
func sshKeyEvent(ev authfake.Event, userID string, k auth.SSHKey) bool {
	return ev.Subject("user") == userID && ev.Subject("ssh_key") == k.ID && ev.Actor.ID != nil && *ev.Actor.ID == userID &&
		ev.Properties["name"] == k.Name && ev.Properties["fingerprint"] == k.Fingerprint
}

func sameSSHKey(a, b auth.SSHKey) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Type == b.Type && a.Fingerprint == b.Fingerprint && a.CreatedAt.Equal(b.CreatedAt)
}

// sftpKey is one SFTP key login of username with pub from ip.
func (w *mfaWorld) sftpKey(username string, pub ssh.PublicKey, ip string) (auth.SftpUser, error) {
	return w.p.App.Auth.AuthenticateSftpKey(context.Background(), auth.SftpKeyInput{
		Username: username, KeyType: pub.Type(), KeyBlob: pub.Marshal(), ClientIP: netip.MustParseAddr(ip),
	}, func(context.Context, pgx.Tx, auth.SftpUser) error { return nil })
}

func (w *mfaWorld) sftpPassword(username, password, ip string) error {
	_, err := w.p.App.Auth.AuthenticateSftp(context.Background(), auth.SftpInput{
		Username: username, Password: secret.New(password), ClientIP: netip.MustParseAddr(ip),
	}, func(context.Context, pgx.Tx, auth.SftpUser) error { return nil })
	return err
}

// AC: SPEC-0009 AC-28
func TestAttackSshKeyCreate(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sshkeyuser", false)
	line, pub := newSSHKey(t)

	plain, _ := w.session(u)
	wantCode(t, func() error { _, err := w.p.App.Auth.CreateSSHKey(ctx, plain, "Laptop", line, testClient); return err }(), apierrors.SudoRequired)
	s := w.sudo(u)
	k, err := w.p.App.Auth.CreateSSHKey(ctx, s, "Laptop", line, testClient)
	if err != nil {
		t.Fatal(err)
	}
	if !ids.Valid(ids.SSHKey, k.ID) || k.Name != "Laptop" || k.Type != ssh.KeyAlgoED25519 || k.Fingerprint != ssh.FingerprintSHA256(pub) {
		t.Fatalf("created %+v", k)
	}
	// Only the wire blob is stored: no comment, no options.
	var blob []byte
	if err := w.p.Pool.QueryRow(ctx, "SELECT public_key FROM auth.ssh_keys WHERE id = $1", k.ID).Scan(&blob); err != nil || string(blob) != string(pub.Marshal()) {
		t.Fatalf("stored blob %x (%v)", blob, err)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.ssh_keys WHERE position('workstation'::bytea IN public_key) > 0"); n != 0 {
		t.Fatal("the comment was stored")
	}
	list, err := w.p.App.Auth.ListSSHKeys(ctx, s)
	if err != nil || len(list) != 1 || !sameSSHKey(list[0], k) {
		t.Fatalf("list %+v %v", list, err)
	}
	evs := w.rec.Events(t, activity.AccountSshKeyCreate)
	if len(evs) != 1 || !sshKeyEvent(evs[0], u.ID, k) {
		t.Fatalf("events %+v", evs)
	}

	// The fingerprint is unique per user: the same key with another
	// comment or name is refused, another user may add it.
	again := strings.TrimSuffix(line, "someone@workstation") + "other comment"
	if _, err := w.p.App.Auth.CreateSSHKey(ctx, s, "Desktop", again, testClient); !errors.Is(err, auth.ErrSSHKeyExists) {
		t.Fatalf("duplicate: %v", err)
	}
	v := w.p.CreateUser("sshkeyother", false)
	if _, err := w.p.App.Auth.CreateSSHKey(ctx, w.sudo(v), "Shared", line, testClient); err != nil {
		t.Fatalf("the same key for another user: %v", err)
	}
	wantCode(t, func() error { _, err := w.p.App.Auth.CreateSSHKey(ctx, s, "", line, testClient); return err }(), apierrors.ValidationFailed)
	wantCode(t, func() error {
		_, err := w.p.App.Auth.CreateSSHKey(ctx, s, strings.Repeat("n", 65), line, testClient)
		return err
	}(), apierrors.ValidationFailed)
	_, err = w.p.App.Auth.CreateSSHKey(ctx, s, "Opts", `command="id" `+line, testClient)
	wantSSHReason(t, "options", err, auth.SSHKeyOptions, line)
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.ssh_keys WHERE user_id = $1", u.ID); n != 1 {
		t.Fatalf("%d keys after refusals", n)
	}

	// The limit: 50 keys per user, counted under the user row lock.
	for i := 1; i < auth.SSHKeysPerUser; i++ {
		w.addSSHKey(s, fmt.Sprintf("key %d", i))
	}
	extra, _ := newSSHKey(t)
	if _, err := w.p.App.Auth.CreateSSHKey(ctx, s, "51st", extra, testClient); !errors.Is(err, auth.ErrSSHKeyLimit) {
		t.Fatalf("51st key: %v", err)
	}
	if list, err := w.p.App.Auth.ListSSHKeys(ctx, s); err != nil || len(list) != auth.SSHKeysPerUser {
		t.Fatalf("%d keys (%v)", len(list), err)
	}
}

// Two concurrent creations at 49 keys: the second waits for the first's
// user row and is refused at the limit (S-11-style exact count).
// AC: SPEC-0009 AC-28
func TestAttackSshKeyLimitRace(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sshkeyrace", false)
	s := w.sudo(u)
	for i := range auth.SSHKeysPerUser - 1 {
		w.addSSHKey(s, fmt.Sprintf("key %d", i))
	}
	first, _ := newSSHKey(t)
	second, _ := newSSHKey(t)
	secondErr := make(chan error, 1)
	var paused atomic.Bool
	w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
		if point == auth.HookSSHKeyCreateLocked && paused.CompareAndSwap(false, true) {
			go func() { _, err := w.p.App.Auth.CreateSSHKey(ctx, s, "second", second, testClient); secondErr <- err }()
			w.p.WaitReadyOrBlocked(t, never) // the second creation waits for this one's user row
		}
	})
	_, err := w.p.App.Auth.CreateSSHKey(ctx, s, "first", first, testClient)
	w.p.App.Auth.Hooks.Set(nil)
	if err != nil || !paused.Load() {
		t.Fatalf("first: %v", err)
	}
	if err := paneltest.Outcome(t, secondErr); !errors.Is(err, auth.ErrSSHKeyLimit) {
		t.Fatalf("second: %v", err)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.ssh_keys WHERE user_id = $1", u.ID); n != auth.SSHKeysPerUser {
		t.Fatalf("%d keys", n)
	}
}

// D42, D72, S-03: a removal bumps auth_version, deletes the other sessions,
// re-stamps the acting one (sudo kept), writes RevokeUser with the new
// auth_version in the same transaction and records account:ssh-key.delete;
// a key grant issued before carries the old auth_version (its renewal is
// invalid) and the key no longer exists for renewals or new logins.
// AC: SPEC-0009 AC-28
func TestAttackSshKeyRemovalRevokes(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sshkeydel", false)
	_, otherTok := w.session(u)
	acting := w.sudo(u)
	k, pub := w.addSSHKey(acting, "Laptop")
	keep, keepPub := w.addSSHKey(acting, "Desktop")
	grant, err := w.sftpKey(u.Username, pub, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	if grant.SSHKeyID != k.ID || grant.KeyFingerprint != k.Fingerprint || grant.User.ID != u.ID {
		t.Fatalf("grant %+v", grant)
	}
	before := stateOf(t, w.p, u.ID)
	res, err := w.p.App.Auth.DeleteSSHKey(ctx, acting, k.ID, testClient)
	if err != nil {
		t.Fatal(err)
	}
	after := stateOf(t, w.p, u.ID)
	if after.authVersion != before.authVersion+1 || after.revocations != before.revocations+1 || after.sessions != 1 {
		t.Fatalf("before %+v, after %+v", before, after)
	}
	var logAV int64
	if err := w.p.Pool.QueryRow(ctx, "SELECT max(auth_version) FROM authz.revocation_log WHERE user_id = $1 AND kind = 'user'", u.ID).Scan(&logAV); err != nil || logAV != after.authVersion {
		t.Fatalf("revocation log av %d (%v), user av %d", logAV, err, after.authVersion)
	}
	if grant.AuthVersion >= after.authVersion {
		t.Fatalf("the live key grant's av %d survives the removal (user av %d)", grant.AuthVersion, after.authVersion)
	}
	if res == nil || res.Session.ID == acting.ID || res.Session.PublicID != acting.PublicID || res.Session.AuthVersion != after.authVersion || !res.Session.Sudo(w.p.Clock.Now()) {
		t.Fatalf("rotated session %+v", res)
	}
	if _, err := authenticate(t, w.p, otherTok); err == nil {
		t.Fatal("another session of the user survived the removal")
	}
	evs := w.rec.Events(t, activity.AccountSshKeyDelete)
	if len(evs) != 1 || !sshKeyEvent(evs[0], u.ID, k) {
		t.Fatalf("events %+v", evs)
	}
	keys := w.p.App.Auth.SSHKeys()
	if ok, err := keys.Exists(ctx, nil, u.ID, k.ID); err != nil || ok {
		t.Fatalf("removed key exists: %v %v", ok, err)
	}
	if ok, err := keys.Exists(ctx, nil, u.ID, keep.ID); err != nil || !ok {
		t.Fatalf("kept key: %v %v", ok, err)
	}
	if _, ok, err := keys.Lookup(ctx, nil, u.ID, k.Fingerprint); err != nil || ok {
		t.Fatalf("lookup of the removed key: %v %v", ok, err)
	}
	if got, ok, err := keys.Lookup(ctx, nil, u.ID, keep.Fingerprint); err != nil || !ok || !sameSSHKey(got, keep) {
		t.Fatalf("lookup of the kept key: %+v %v %v", got, ok, err)
	}
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.30"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("login with the removed key: %v", err)
	}
	if g, err := w.sftpKey(u.Username, keepPub, "192.0.2.30"); err != nil || g.AuthVersion != after.authVersion {
		t.Fatalf("login with the kept key: %+v %v", g, err)
	}

	// Another user's key is not found (no enumeration) and untouched; a
	// removed, unknown or malformed ID neither; without sudo it is refused.
	v := w.p.CreateUser("sshkeyvictim", false)
	vs := w.sudo(v)
	vk, _ := w.addSSHKey(vs, "Victim")
	vBefore := stateOf(t, w.p, v.ID)
	for _, id := range []string{vk.ID, k.ID, ids.New(ids.SSHKey), "sshk_nope", ids.New(ids.Key)} {
		if _, err := w.p.App.Auth.DeleteSSHKey(ctx, res.Session, id, testClient); !errors.Is(err, auth.ErrSSHKeyNotFound) {
			t.Fatalf("delete %s: %v", id, err)
		}
	}
	if ok, _ := keys.Exists(ctx, nil, v.ID, vk.ID); !ok || stateOf(t, w.p, v.ID).authVersion != vBefore.authVersion {
		t.Fatal("the victim's key or auth_version was touched")
	}
	if stateOf(t, w.p, u.ID).authVersion != after.authVersion {
		t.Fatal("a refused removal moved auth_version")
	}
	plain, _ := w.session(v)
	wantCode(t, func() error { _, err := w.p.App.Auth.DeleteSSHKey(ctx, plain, vk.ID, testClient); return err }(), apierrors.SudoRequired)
	if ok, _ := keys.Exists(ctx, nil, v.ID, "sshk_bad"); ok {
		t.Fatal("a malformed ID exists")
	}
}

// D22, D42, T-A03, S-09: an SFTP key login matches the fingerprint in the
// named user's keys only; failures count on the counters shared with
// passwords; an MFA user's key login is granted while the password one is
// refused (the SPEC-0003 second-factor rule is for password grants only);
// a non-compliant user is refused (D40).
// AC: SPEC-0009 AC-28
func TestAttackSftpKeyLogin(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sftpkeyuser", false)
	v := w.p.CreateUser("sftpkeyother", false)
	k, pub := w.addSSHKey(w.sudo(u), "Laptop")
	_, vpub := w.addSSHKey(w.sudo(v), "Other")

	var seen auth.SftpUser
	g, err := w.p.App.Auth.AuthenticateSftpKey(ctx, auth.SftpKeyInput{Username: strings.ToUpper(u.Username), KeyType: pub.Type(), KeyBlob: pub.Marshal(), ClientIP: testClient.IP},
		func(_ context.Context, _ pgx.Tx, su auth.SftpUser) error { seen = su; return nil })
	if err != nil || g != seen || g.SSHKeyID != k.ID || g.KeyFingerprint != k.Fingerprint || g.User.ID != u.ID || g.AuthVersion != stateOf(t, w.p, u.ID).authVersion {
		t.Fatalf("grant %+v (authorize saw %+v): %v", g, seen, err)
	}
	// A password grant carries no key.
	pg, err := w.p.App.Auth.AuthenticateSftp(ctx, auth.SftpInput{Username: u.Username, Password: secret.New(u.Password), ClientIP: testClient.IP},
		func(context.Context, pgx.Tx, auth.SftpUser) error { return nil })
	if err != nil || pg.SSHKeyID != "" || pg.KeyFingerprint != "" {
		t.Fatalf("password grant %+v %v", pg, err)
	}

	// Refusals: another user's key, an unknown user, a malformed or
	// mistyped blob, an authorize refusal. Each is invalid_credentials and
	// counts on the identifier (a throwaway user, so u is not locked out).
	r := w.p.CreateUser("sftpkeyrefused", false)
	_, rpub := w.addSSHKey(w.sudo(r), "Refused")
	refusals := map[string]auth.SftpKeyInput{
		"foreign key":   {Username: r.Username, KeyType: vpub.Type(), KeyBlob: vpub.Marshal()},
		"unknown user":  {Username: "nobody-here", KeyType: rpub.Type(), KeyBlob: rpub.Marshal()},
		"garbage blob":  {Username: r.Username, KeyType: rpub.Type(), KeyBlob: []byte("garbage")},
		"type mismatch": {Username: r.Username, KeyType: ssh.KeyAlgoRSA, KeyBlob: rpub.Marshal()},
		"dsa":           {Username: r.Username, KeyType: "ssh-dss", KeyBlob: dsaBlob()},
	}
	i := 40
	for name, in := range refusals {
		i++
		in.ClientIP = netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))
		if _, err := w.p.App.Auth.AuthenticateSftpKey(ctx, in, func(context.Context, pgx.Tx, auth.SftpUser) error {
			t.Fatalf("%s reached authorize", name)
			return nil
		}); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := w.p.App.Auth.AuthenticateSftpKey(ctx, auth.SftpKeyInput{Username: r.Username, KeyType: rpub.Type(), KeyBlob: rpub.Marshal(), ClientIP: testClient.IP},
		func(context.Context, pgx.Tx, auth.SftpUser) error { return auth.ErrInvalidCredentials }); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("authorize refusal: %v", err)
	}
	var failures int
	if err := w.p.Pool.QueryRow(ctx, "SELECT coalesce(max(failures), 0) FROM auth.login_counters WHERE kind = 'identifier'").Scan(&failures); err != nil || failures < 4 {
		t.Fatalf("the refusals did not count (max %d failures, %v)", failures, err)
	}

	// The lockout is shared with passwords (S-09): failed key logins lock
	// the identifier for the correct password too, and vice versa.
	l := w.p.CreateUser("sftplockout", false)
	_, lpub := w.addSSHKey(w.sudo(l), "Lock")
	for i := range auth.IdentifierThreshold {
		if _, err := w.sftpKey(l.Username, vpub, fmt.Sprintf("198.51.100.%d", i+1)); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("failure %d: %v", i, err)
		}
	}
	wantCode(t, w.sftpPassword(l.Username, l.Password, "198.51.100.99"), apierrors.RateLimited)
	if _, err := w.sftpKey(l.Username, lpub, "198.51.100.98"); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("own key during the lockout: %v", err)
	}
	m := w.p.CreateUser("sftplockout2", false)
	_, mpub := w.addSSHKey(w.sudo(m), "Lock2")
	for i := range auth.IdentifierThreshold {
		if err := w.sftpPassword(m.Username, "a wrong password of length", fmt.Sprintf("203.0.113.%d", i+1)); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("password failure %d: %v", i, err)
		}
	}
	if _, err := w.sftpKey(m.Username, mpub, "203.0.113.99"); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("key after password failures: %v", err)
	}

	// D42: a user with a second factor keeps key logins; password SFTP is
	// refused for them (SPEC-0003 D33).
	w.enrollTotp(u)
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.60"); err != nil {
		t.Fatalf("key login of an MFA user: %v", err)
	}
	if err := w.sftpPassword(u.Username, u.Password, "192.0.2.61"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("password login of an MFA user: %v", err)
	}
	// D40: under auth.mfa_required = all a user without a factor gets no
	// key grant; the MFA user still does.
	w.policy("all")
	if _, err := w.sftpKey(v.Username, vpub, "192.0.2.62"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("non-compliant key login: %v", err)
	}
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.63"); err != nil {
		t.Fatalf("compliant key login: %v", err)
	}
}

// D42 (one serial order): a key login racing the key's removal is either
// granted first and then revoked by the removal (its auth_version is older
// than the revocation's) or finds no key / a moved auth_version and is
// refused.
// AC: SPEC-0009 AC-28
func TestAttackSftpKeyLoginRacesRemoval(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sftpkeyrace", false)

	t.Run("grant first", func(t *testing.T) {
		s := w.sudo(u)
		k, pub := w.addSSHKey(s, "race")
		delErr := make(chan error, 1)
		var paused atomic.Bool
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point == auth.HookSftpKeyLocked && paused.CompareAndSwap(false, true) {
				go func() { _, err := w.p.App.Auth.DeleteSSHKey(ctx, s, k.ID, testClient); delErr <- err }()
				w.p.WaitReadyOrBlocked(t, never) // the removal waits for the grant's user row
			}
		})
		g, err := w.sftpKey(u.Username, pub, "192.0.2.70")
		w.p.App.Auth.Hooks.Set(nil)
		if err != nil || !paused.Load() {
			t.Fatalf("grant: %v", err)
		}
		if err := paneltest.Outcome(t, delErr); err != nil {
			t.Fatal(err)
		}
		var logAV int64
		if err := w.p.Pool.QueryRow(ctx, "SELECT max(auth_version) FROM authz.revocation_log WHERE user_id = $1 AND kind = 'user'", u.ID).Scan(&logAV); err != nil || logAV <= g.AuthVersion {
			t.Fatalf("the grant's av %d is not revoked (log av %d, %v)", g.AuthVersion, logAV, err)
		}
	})
	t.Run("removal first", func(t *testing.T) {
		s := w.sudo(u)
		k, pub := w.addSSHKey(s, "race2")
		granted := make(chan error, 1)
		var paused atomic.Bool
		w.p.App.Auth.Hooks.Set(func(_ context.Context, point string) {
			if point == auth.HookSSHKeyDeleted && paused.CompareAndSwap(false, true) {
				go func() { _, err := w.sftpKey(u.Username, pub, "192.0.2.71"); granted <- err }()
				w.p.WaitReadyOrBlocked(t, never) // the grant waits for the removal's user row
			}
		})
		if _, err := w.p.App.Auth.DeleteSSHKey(ctx, s, k.ID, testClient); err != nil || !paused.Load() {
			t.Fatalf("removal: %v", err)
		}
		w.p.App.Auth.Hooks.Set(nil)
		if err := paneltest.Outcome(t, granted); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("grant after a concurrent removal: %v", err)
		}
	})
}

// D23: the key-only switch is stored per user (default: password SFTP
// allowed), needs no sudo, records account:sftp.update only on a change,
// refuses every password SFTP login while off (key logins stay) and is
// kept by other profile updates.
// AC: SPEC-0009 AC-28
func TestSftpKeyOnlyMode(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sftpkeyonly", false)
	_, pub := w.addSSHKey(w.sudo(u), "Laptop")
	s, _ := w.session(u)
	if a, err := w.p.App.Auth.Account(ctx, u.ID); err != nil || !a.SftpPasswordLogin {
		t.Fatalf("default %+v %v", a, err)
	}
	if err := w.sftpPassword(u.Username, u.Password, "192.0.2.80"); err != nil {
		t.Fatalf("password SFTP by default: %v", err)
	}
	if got, err := w.p.App.Auth.UpdateSftp(ctx, s, false, testClient); err != nil || got {
		t.Fatalf("switch off: %v %v", got, err)
	}
	if got, err := w.p.App.Auth.UpdateSftp(ctx, s, false, testClient); err != nil || got {
		t.Fatalf("switch off again: %v %v", got, err)
	}
	evs := w.rec.Events(t, activity.AccountSftpUpdate)
	if len(evs) != 1 || evs[0].Subject("user") != u.ID || evs[0].Properties["password_login"] != false {
		t.Fatalf("events %+v", evs)
	}
	if ok, err := w.p.App.Auth.SftpPasswordLogin(ctx, nil, u.ID); err != nil || ok {
		t.Fatalf("stored switch %v %v", ok, err)
	}
	if err := w.sftpPassword(u.Username, u.Password, "192.0.2.81"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("password SFTP in key-only mode: %v", err)
	}
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.82"); err != nil {
		t.Fatalf("key SFTP in key-only mode: %v", err)
	}
	// A profile update keeps the switch.
	tz := "Europe/Berlin"
	if a, err := w.p.App.Auth.UpdateAccount(ctx, s, auth.AccountUpdate{Timezone: &tz}, testClient); err != nil || a.SftpPasswordLogin || a.Timezone != tz {
		t.Fatalf("profile update: %+v %v", a, err)
	}
	if got, err := w.p.App.Auth.UpdateSftp(ctx, s, true, testClient); err != nil || !got {
		t.Fatalf("switch on: %v %v", got, err)
	}
	if evs := w.rec.Events(t, activity.AccountSftpUpdate); len(evs) != 2 || evs[1].Properties["password_login"] != true {
		t.Fatalf("events %+v", evs)
	}
	if err := w.sftpPassword(u.Username, u.Password, "192.0.2.83"); err != nil {
		t.Fatalf("password SFTP after switching back: %v", err)
	}
	// A user without a preferences row stores the switch in a new row.
	n := w.p.CreateUser("sftpkeyonlynew", false)
	ns, _ := w.session(n)
	if _, err := w.p.App.Auth.UpdateSftp(ctx, ns, false, testClient); err != nil {
		t.Fatal(err)
	}
	if a, err := w.p.App.Auth.Account(ctx, n.ID); err != nil || a.SftpPasswordLogin || a.Timezone != auth.DefaultTimezone {
		t.Fatalf("new row %+v %v", a, err)
	}
	if _, err := w.p.App.Auth.UpdateSftp(ctx, auth.Session{}, false, testClient); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("no session: %v", err)
	}
}

// D26, D96 with keys present: the account deletion removes the user's SSH
// keys and the switch; the foreign key cascades as well.
func TestAttackAccountDeletionWithSshKeys(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sshkeydeletion", false)
	s := w.sudo(u)
	w.addSSHKey(s, "one")
	_, pub := w.addSSHKey(s, "two")
	if _, err := w.p.App.Auth.UpdateSftp(ctx, s, false, testClient); err != nil {
		t.Fatal(err)
	}
	if err := deleteWith(w, s, u.Password); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, w.p, "SELECT count(*) FROM auth.ssh_keys WHERE user_id = $1", u.ID) +
		countRows(t, w.p, "SELECT count(*) FROM auth.account_preferences WHERE user_id = $1", u.ID); n != 0 {
		t.Fatalf("%d rows left", n)
	}
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.90"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("key login of a deleted user: %v", err)
	}
	var rule string
	if err := w.p.Pool.QueryRow(ctx, `SELECT confdeltype::text FROM pg_constraint WHERE conrelid = 'auth.ssh_keys'::regclass AND contype = 'f'`).Scan(&rule); err != nil || rule != "c" {
		t.Fatalf("ssh_keys user FK delete rule %q (%v)", rule, err)
	}
	// A raw user delete (the admin path of TASK-0155) cascades too.
	v := w.p.CreateUser("sshkeycascade", false)
	w.addSSHKey(w.sudo(v), "cascade")
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.sessions WHERE user_id = $1", v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.users WHERE id = $1", v.ID); err != nil {
		t.Fatalf("delete a user with keys: %v", err)
	}
}

// 00076 goes down (dropping the key table and the switch column) and up
// again with key data present.
func TestSshKeyMigrationRoundtrip(t *testing.T) {
	ctx := context.Background()
	url := paneltest.EmptyDatabaseURL(t)
	pool := paneltest.PoolFor(t, url)
	if err := migrations.Apply(ctx, pool, nil); err != nil {
		t.Fatal(err)
	}
	p := paneltest.New(t, paneltest.Options{DBURL: url})
	u := p.CreateUser("sshk-migrator", false)
	_, pub := newSSHKey(t)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at) VALUES ($1, $2, 'k', $3, $4, $5, now())`,
			[]any{ids.New(ids.SSHKey), u.ID, pub.Type(), pub.Marshal(), ssh.FingerprintSHA256(pub)}},
		{`INSERT INTO auth.account_preferences (user_id, sftp_password_login, updated_at) VALUES ($1, false, now())`, []any{u.ID}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	// The table's checks hold: an unknown type and a bad fingerprint are
	// refused, a duplicate fingerprint of the user too.
	for _, bad := range [][]any{
		{ids.New(ids.SSHKey), u.ID, "ssh-dss", pub.Marshal(), "SHA256:" + strings.Repeat("A", 43)},
		{ids.New(ids.SSHKey), u.ID, pub.Type(), pub.Marshal(), "MD5:aa"},
		{ids.New(ids.SSHKey), u.ID, pub.Type(), pub.Marshal(), ssh.FingerprintSHA256(pub)},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
			VALUES ($1, $2, 'bad', $3, $4, $5, now())`, bad...); err == nil {
			t.Fatalf("stored %v", bad[2:])
		}
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(ctx, 75); err != nil {
		t.Fatalf("down to 00075: %v", err)
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('auth.ssh_keys') IS NULL AND NOT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'auth' AND table_name = 'account_preferences' AND column_name = 'sftp_password_login')`).Scan(&gone); err != nil || !gone {
		t.Fatalf("00076 left state behind (%v)", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if ok, err := p.App.Auth.SftpPasswordLogin(ctx, nil, u.ID); err != nil || !ok {
		t.Fatalf("the switch after a roundtrip is the default: %v %v", ok, err)
	}
}

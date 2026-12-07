package auth_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Cross-review rv0151 (TASK-0151) F1 and F2: SFTP grants (password and
// key) take the target server in their pre-user phase (LockTarget), so a
// grant and the account deletion of the same member serialize in both
// orders instead of deadlocking; every refused SFTP credential answers
// after the response floor, and an unknown user runs the same queries as
// a known one with a foreign key.

// gatedRemoval pauses an account deletion right after it locked the
// membership servers (before the user row).
type gatedRemoval struct {
	auth.AccountRemoval
	locked  chan struct{}
	release chan struct{}
}

func (r gatedRemoval) LockMemberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	got, err := r.AccountRemoval.LockMemberships(ctx, tx, userID)
	close(r.locked)
	if r.release != nil {
		<-r.release
	}
	return got, err
}

// memberWorld is a subuser u of server on a node, with an SSH key, and
// the grant's server lock as the servers module takes it.
type memberWorld struct {
	*mfaWorld
	u      paneltest.User
	server string
	pub    ssh.PublicKey
	sudo   auth.Session
}

func newMemberWorld(t *testing.T, name string) *memberWorld {
	t.Helper()
	w := newMfaWorld(t)
	root := w.p.CreateUser(name+"-root", true)
	owner := w.p.CreateUser(name+"-owner", false)
	u := w.p.CreateUser(name+"-sub", false)
	node := w.p.EnrollNode(name)
	node.MustHello(t)
	server, _ := w.p.CreateServer(w.p.Login(root), node.NodeID, owner.ID)
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, ARRAY['server.files.sftp'], now(), now())`, ids.New(ids.Subuser), server, u.ID); err != nil {
		t.Fatal(err)
	}
	s := w.sudo(u)
	_, pub := w.addSSHKey(s, "member")
	return &memberWorld{mfaWorld: w, u: u, server: server, pub: pub, sudo: s}
}

// lockServer is the pre-user phase of a grant for the member's server.
func (m *memberWorld) lockServer(ctx context.Context, tx pgx.Tx) error {
	var id string
	return tx.QueryRow(ctx, "SELECT id FROM servers.servers WHERE id = $1 FOR SHARE", m.server).Scan(&id)
}

// grant is one SFTP grant of the member (key or password) whose authorize
// callback runs inAuthorize under the grant's locks.
func (m *memberWorld) grant(key bool, inAuthorize func()) (auth.SftpUser, error) {
	ctx := context.Background()
	authorize := func(ctx context.Context, tx pgx.Tx, _ auth.SftpUser) error {
		if inAuthorize != nil {
			inAuthorize()
		}
		// The authorization is revalidated under the held server lock; no
		// new lock to the left of the user row.
		var id string
		return tx.QueryRow(ctx, "SELECT id FROM servers.servers WHERE id = $1", m.server).Scan(&id)
	}
	ip := netip.MustParseAddr("192.0.2.124")
	if key {
		return m.p.App.Auth.AuthenticateSftpKey(ctx, auth.SftpKeyInput{
			Username: m.u.Username, KeyType: m.pub.Type(), KeyBlob: m.pub.Marshal(), ClientIP: ip, LockTarget: m.lockServer,
		}, authorize)
	}
	return m.p.App.Auth.AuthenticateSftp(ctx, auth.SftpInput{
		Username: m.u.Username, Password: secret.New(m.u.Password), ClientIP: ip, LockTarget: m.lockServer,
	}, authorize)
}

func (m *memberWorld) deleteAccount() error {
	return m.p.App.Auth.DeleteAccount(context.Background(), auth.DeleteAccountInput{
		Session: m.sudo, Password: secret.New(m.u.Password), HasPassword: true, Client: testClient,
	})
}

func noDeadlock(t *testing.T, label string, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "40P01" {
		t.Fatalf("%s hit deadlock_detected: %v", label, err)
	}
}

func TestAttackSftpGrantRacesAccountDeletion(t *testing.T) {
	for _, key := range []bool{true, false} {
		kind := map[bool]string{true: "key", false: "password"}[key]
		// The grant holds the server, the user (and the key) when the
		// deletion starts: the deletion waits on the server, the grant
		// commits, then the deletion removes the member and revokes it.
		t.Run(kind+" grant first", func(t *testing.T) {
			m := newMemberWorld(t, "gf"+kind[:1])
			deletion := make(chan error, 1)
			g, err := m.grant(key, func() {
				go func() { deletion <- m.deleteAccount() }()
				m.p.WaitReadyOrBlocked(t, never) // the deletion waits for the grant's server lock
			})
			noDeadlock(t, "grant", err)
			if err != nil {
				t.Fatalf("grant: %v", err)
			}
			derr := paneltest.Outcome(t, deletion)
			noDeadlock(t, "deletion", derr)
			if derr != nil {
				t.Fatalf("deletion: %v", derr)
			}
			if !userRevoked(t, m.p, m.u.ID, g.AuthVersion+1, 0) {
				t.Fatal("the deletion did not revoke the granted user")
			}
		})
		// The deletion holds the membership server when the grant starts:
		// the grant waits in its pre-user phase and then finds no user.
		t.Run("deletion first, "+kind+" grant", func(t *testing.T) {
			m := newMemberWorld(t, "df"+kind[:1])
			locked, release := make(chan struct{}), make(chan struct{})
			m.p.App.Auth.SetAccountRemoval(gatedRemoval{AccountRemoval: m.p.App.Subusers, locked: locked, release: release})
			deletion := make(chan error, 1)
			go func() { deletion <- m.deleteAccount() }()
			paneltest.Wait(t, locked)
			granted := make(chan error, 1)
			go func() { _, err := m.grant(key, nil); granted <- err }()
			m.p.WaitReadyOrBlocked(t, never) // the grant waits for the deletion's server lock
			close(release)
			derr := paneltest.Outcome(t, deletion)
			noDeadlock(t, "deletion", derr)
			if derr != nil {
				t.Fatalf("deletion: %v", derr)
			}
			gerr := paneltest.Outcome(t, granted)
			noDeadlock(t, "grant", gerr)
			if !errors.Is(gerr, auth.ErrInvalidCredentials) {
				t.Fatalf("grant after the deletion: %v", gerr)
			}
		})
	}
}

// F2: every refused key login and password login waits for the response
// floor exactly once (measured from the call's start on the injected
// clock); a grant does not wait. The outward error stays
// invalid_credentials and every refusal counts.
func TestAttackSftpRefusalsWaitForFloor(t *testing.T) {
	w := newMfaWorld(t)
	ctx := context.Background()
	u := w.p.CreateUser("sftpfloor", false)
	v := w.p.CreateUser("sftpfloorother", false)
	c := w.p.CreateUser("sftpfloorcovered", false)
	_, pub := w.addSSHKey(w.sudo(u), "floor")
	_, vpub := w.addSSHKey(w.sudo(v), "other")
	_, cpub := w.addSSHKey(w.sudo(c), "covered")
	allow := func(context.Context, pgx.Tx, auth.SftpUser) error { return nil }
	deny := func(context.Context, pgx.Tx, auth.SftpUser) error { return auth.ErrInvalidCredentials }
	bump := func(userID string) func(context.Context, string) {
		return func(_ context.Context, point string) {
			if point == auth.HookSftpKeyMatched || point == "sftp.verified" {
				if _, err := w.p.Pool.Exec(context.Background(), "UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1", userID); err != nil {
					t.Error(err)
				}
			}
		}
	}
	key := func(user string, k ssh.PublicKey, typ string, blob []byte, authorize auth.SftpAuthorize) func() error {
		return func() error {
			_, err := w.p.App.Auth.AuthenticateSftpKey(ctx, auth.SftpKeyInput{Username: user, KeyType: typ, KeyBlob: blob, ClientIP: testClient.IP}, authorize)
			return err
		}
	}
	password := func(user, pw string, authorize auth.SftpAuthorize) func() error {
		return func() error {
			_, err := w.p.App.Auth.AuthenticateSftp(ctx, auth.SftpInput{Username: user, Password: secret.New(pw), ClientIP: testClient.IP}, authorize)
			return err
		}
	}
	n := 0
	for _, c := range []struct {
		name   string
		hooks  func(context.Context, string)
		policy string
		run    func() error
	}{
		{name: "key: malformed blob", run: key(u.Username, pub, pub.Type(), []byte("garbage"), allow)},
		{name: "key: unsupported type", run: key(u.Username, pub, "ssh-dss", dsaBlob(), allow)},
		{name: "key: unknown user", run: key("nobody-floor", pub, pub.Type(), pub.Marshal(), allow)},
		{name: "key: foreign key", run: key(u.Username, vpub, vpub.Type(), vpub.Marshal(), allow)},
		{name: "key: authorization refused", run: key(u.Username, pub, pub.Type(), pub.Marshal(), deny)},
		{name: "key: version race", hooks: bump(u.ID), run: key(u.Username, pub, pub.Type(), pub.Marshal(), allow)},
		{name: "key: non-compliant", policy: "all", run: key(c.Username, cpub, cpub.Type(), cpub.Marshal(), allow)},
		{name: "password: wrong", run: password(v.Username, "a wrong password of length", allow)},
		{name: "password: unknown user", run: password("nobody-floor", "a wrong password of length", allow)},
		{name: "password: authorization refused", run: password(v.Username, v.Password, deny)},
		{name: "password: version race", hooks: bump(v.ID), run: password(v.Username, v.Password, allow)},
	} {
		// A successful login of each user before every case resets the
		// identifier counters, so no case is decided by a lockout.
		for _, x := range []struct {
			user string
			k    ssh.PublicKey
		}{{u.Username, pub}, {v.Username, vpub}} {
			if _, err := w.sftpKey(x.user, x.k, "192.0.2.200"); err != nil {
				t.Fatalf("%s: reset login: %v", c.name, err)
			}
		}
		if _, err := w.p.Pool.Exec(ctx, "DELETE FROM auth.login_counters"); err != nil {
			t.Fatal(err)
		}
		if c.policy != "" {
			w.policy(c.policy)
		}
		_ = w.p.Waits.Take()
		w.p.App.Auth.Hooks.Set(c.hooks)
		err := c.run()
		w.p.App.Auth.Hooks.Set(nil)
		if c.policy != "" {
			w.policy("none")
		}
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if waits := w.p.Waits.Take(); len(waits) != 1 || waits[0] != auth.ResponseFloor {
			t.Errorf("%s: floor waits %v, want [%v]", c.name, waits, auth.ResponseFloor)
		}
		n++
	}
	if n != 11 {
		t.Fatal(n)
	}
	_ = w.p.Waits.Take()
	if _, err := w.sftpKey(u.Username, pub, "192.0.2.201"); err != nil {
		t.Fatal(err)
	}
	if err := w.sftpPassword(v.Username, v.Password, "192.0.2.202"); err != nil {
		t.Fatal(err)
	}
	if waits := w.p.Waits.Take(); len(waits) != 0 {
		t.Fatalf("grants waited %v", waits)
	}
}

// F2: an unknown user runs the same statements as a known user with a
// foreign key (the fingerprint lookup with an inert ID), and both wait for
// the floor; the matched-key refusal waits for it too (the reviewer's
// traced-pool reproduction).
func TestAttackSftpKeyRefusalWork(t *testing.T) {
	ctx := context.Background()
	p := paneltest.New(t, paneltest.Options{})
	u := p.CreateUser("sftpwork", false)
	_, k := newSSHKey(t)
	if _, err := p.Pool.Exec(ctx, `INSERT INTO auth.ssh_keys (id, user_id, name, key_type, public_key, fingerprint, created_at)
		VALUES ($1, $2, 'work', $3, $4, $5, now())`, ids.New(ids.SSHKey), u.ID, k.Type(), k.Marshal(), ssh.FingerprintSHA256(k)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var queries []string
	pool := p.TracedPool(func(sql string) {
		mu.Lock()
		defer mu.Unlock()
		if name, _, _ := strings.Cut(sql, "\n"); strings.HasPrefix(name, "-- name:") {
			sql = name
		}
		queries = append(queries, sql)
	})
	svc, err := auth.NewService(pool, p.Clock, paneltest.FastHasher{}, p.Logs.Logger())
	if err != nil {
		t.Fatal(err)
	}
	var waits []time.Duration
	svc.SetWait(func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil })
	_, foreign := newSSHKey(t)
	run := func(user string, key ssh.PublicKey) []string {
		mu.Lock()
		queries = nil
		mu.Unlock()
		_, err := svc.AuthenticateSftpKey(ctx, auth.SftpKeyInput{
			Username: user, KeyType: key.Type(), KeyBlob: key.Marshal(), ClientIP: netip.MustParseAddr("192.0.2.123"),
		}, func(context.Context, pgx.Tx, auth.SftpUser) error { return auth.ErrInvalidCredentials })
		if !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("%s: %v", user, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), queries...)
	}
	unknown := run("sftpwork-unknown", k)
	known := run(u.Username, foreign)
	if strings.Join(unknown, "\n") != strings.Join(known, "\n") {
		t.Fatalf("unknown user ran\n%s\nknown user with a foreign key ran\n%s", strings.Join(unknown, "\n"), strings.Join(known, "\n"))
	}
	run(u.Username, k)
	if len(waits) != 3 || waits[0] != auth.ResponseFloor || waits[1] != auth.ResponseFloor || waits[2] != auth.ResponseFloor {
		t.Fatalf("floor waits %v, want 3 × %v", waits, auth.ResponseFloor)
	}
}

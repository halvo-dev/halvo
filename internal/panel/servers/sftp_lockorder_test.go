package servers_test

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 TASK-0151 cross-review rv0151 F1: AuthenticateSftp locks the
// server in the grant's pre-user phase (auth.SftpInput.LockTarget), so a
// member's password SFTP grant and the member's account deletion (servers
// FOR UPDATE, then the user) serialize in both orders instead of
// deadlocking.

// pausingGrants is the M3 grant model with a one-shot callback at the first
// check after it was armed (the grant's authorization runs under its
// server and user locks).
type pausingGrants struct {
	inner authz.GrantSource
	armed atomic.Pointer[func()]
}

func (g *pausingGrants) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	if fn := g.armed.Swap(nil); fn != nil {
		(*fn)()
	}
	return g.inner.Grants(ctx, s, r)
}

// gatedRemoval holds an account deletion right after it locked the
// membership servers, before the user row.
type gatedRemoval struct {
	auth.AccountRemoval
	locked, release chan struct{}
}

func (r gatedRemoval) LockMemberships(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	got, err := r.AccountRemoval.LockMemberships(ctx, tx, userID)
	close(r.locked)
	<-r.release
	return got, err
}

type sftpLockWorld struct {
	p      *paneltest.Panel
	g      *pausingGrants
	nodeID string
	server string
	member paneltest.User
	sudo   auth.Session
}

func newSftpLockWorld(t *testing.T, name string) *sftpLockWorld {
	t.Helper()
	ctx := context.Background()
	g := &pausingGrants{}
	p := paneltest.New(t, paneltest.Options{Grants: g})
	g.inner = authz.NewGrants(p.Pool)
	authfake.Install(p)
	root := p.CreateUser(name+"-root", true)
	owner := p.CreateUser(name+"-owner", false)
	member := p.CreateUser(name+"-member", false)
	node := p.EnrollNode(name)
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, owner.ID)
	if _, err := p.Pool.Exec(ctx, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at)
		VALUES ($1, $2, $3, $4, now(), now())`, ids.New(ids.Subuser), server, member.ID,
		[]string{string(permissions.ServerFilesSftp), string(permissions.ServerFilesRead)}); err != nil {
		t.Fatal(err)
	}
	sess, _, err := p.App.Auth.Authenticate(ctx, secret.New(p.Login(member)))
	if err != nil {
		t.Fatal(err)
	}
	sudo, err := p.App.Auth.EnterSudoPassword(ctx, sess, secret.New(member.Password), auth.Client{IP: netip.MustParseAddr("192.0.2.10")})
	if err != nil {
		t.Fatal(err)
	}
	return &sftpLockWorld{p: p, g: g, nodeID: node.NodeID, server: server, member: member, sudo: sudo.Session}
}

func (w *sftpLockWorld) grant() (servers.SftpGrant, error) {
	return w.p.App.Servers.AuthenticateSftp(context.Background(), w.nodeID, func(context.Context, pgx.Tx) error { return nil },
		servers.SftpGrantInput{Username: w.member.Username, ServerID: w.server, Password: secret.New(w.member.Password), ClientIP: netip.MustParseAddr("192.0.2.124")})
}

func (w *sftpLockWorld) deleteAccount() error {
	return w.p.App.Auth.DeleteAccount(context.Background(), auth.DeleteAccountInput{
		Session: w.sudo, Password: secret.New(w.member.Password), HasPassword: true, Client: auth.Client{IP: netip.MustParseAddr("192.0.2.10")},
	})
}

func notDeadlocked(t *testing.T, what string, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "40P01" {
		t.Fatalf("%s hit deadlock_detected: %v", what, err)
	}
}

func TestAttackSftpGrantAccountDeletionLockOrder(t *testing.T) {
	never := make(chan struct{})
	t.Run("grant first", func(t *testing.T) {
		w := newSftpLockWorld(t, "sftplock-gf")
		deletion := make(chan error, 1)
		pause := func() {
			go func() { deletion <- w.deleteAccount() }()
			w.p.WaitReadyOrBlocked(t, never) // the deletion waits for the grant's server lock
		}
		w.g.armed.Store(&pause)
		g, err := w.grant()
		notDeadlocked(t, "grant", err)
		if err != nil || g.UserID != w.member.ID {
			t.Fatalf("grant: %+v %v", g, err)
		}
		derr := paneltest.Outcome(t, deletion)
		notDeadlocked(t, "deletion", derr)
		if derr != nil {
			t.Fatalf("deletion after the grant: %v", derr)
		}
		var logAV int64
		if err := w.p.Pool.QueryRow(context.Background(), "SELECT max(auth_version) FROM authz.revocation_log WHERE user_id = $1 AND kind = 'user'", w.member.ID).Scan(&logAV); err != nil || logAV <= g.AuthVersion {
			t.Fatalf("the grant's av %d is not revoked (log av %d, %v)", g.AuthVersion, logAV, err)
		}
	})
	t.Run("deletion first", func(t *testing.T) {
		w := newSftpLockWorld(t, "sftplock-df")
		locked, release := make(chan struct{}), make(chan struct{})
		w.p.App.Auth.SetAccountRemoval(gatedRemoval{AccountRemoval: w.p.App.Subusers, locked: locked, release: release})
		deletion := make(chan error, 1)
		go func() { deletion <- w.deleteAccount() }()
		paneltest.Wait(t, locked)
		granted := make(chan error, 1)
		go func() { _, err := w.grant(); granted <- err }()
		w.p.WaitReadyOrBlocked(t, never) // the grant waits in its pre-user phase for the deletion's server lock
		close(release)
		derr := paneltest.Outcome(t, deletion)
		notDeadlocked(t, "deletion", derr)
		if derr != nil {
			t.Fatalf("deletion: %v", derr)
		}
		gerr := paneltest.Outcome(t, granted)
		notDeadlocked(t, "grant", gerr)
		if !errors.Is(gerr, auth.ErrInvalidCredentials) {
			t.Fatalf("grant after the deletion: %v", gerr)
		}
	})
}

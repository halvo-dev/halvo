package nodelink_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/auth"
)

// SPEC-0014 D70, AC-03 (TASK-0183): while a node is in maintenance mode it
// gets no SFTP grant (owner and root admin alike, answered like a refused
// login) and no lease renewal, so its sessions end; the other node is not
// affected (no other node's state leaks into the answer). Turned off, the
// next grant and renewal work again without a restart.
func TestSftpNodeMaintenance(t *testing.T) {
	w := newSftpWorld(t)
	root := w.p.CreateUser("rootsftp", true)
	g, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	if err != nil {
		t.Fatal(err)
	}
	at := g.GetAuthenticatedAt().AsTime()
	set := func(on bool) {
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = $2 WHERE id = $1`, w.a.NodeID, on); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	_, err = w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "owner in maintenance", err, connect.CodeUnauthenticated, "invalid_credentials")
	_, err = w.auth(w.a, sftpReq("rootsftp", w.srvA, root.Password))
	wantCode(t, "root in maintenance", err, connect.CodeUnauthenticated, "invalid_credentials")
	if r := renew(t, w.a, lease("s-a", w.owner.ID, w.srvA, at, 1, 1)); r[0].GetValid() || len(r[0].GetPerms()) != 0 {
		t.Fatalf("renewal in maintenance: %v", r[0])
	}
	// Node B is not in maintenance.
	if _, err := w.auth(w.b, sftpReq("owner", w.srvB, w.owner.Password)); err != nil {
		t.Fatalf("node B grant: %v", err)
	}
	set(false)
	if _, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil {
		t.Fatalf("grant after maintenance: %v", err)
	}
	if r := renew(t, w.a, lease("s-a", w.owner.ID, w.srvA, at, 1, 1)); !r[0].GetValid() {
		t.Fatalf("renewal after maintenance: %v", r[0])
	}
}

// SPEC-0014 D73 (review rv0183 H1): an SFTP grant refused because the node
// is in maintenance mode never counts toward the S-09 lockout. More than
// IdentifierThreshold correct password and key logins during maintenance
// leave the account usable: the web login works, and when maintenance
// ends the next SFTP grants succeed at once.
func TestSftpNodeMaintenanceDoesNotLockOut(t *testing.T) {
	w := newSftpWorld(t)
	k := newSSHKey(t)
	addKey(t, w.p, sudoCookie(t, w.p, w.owner), k)
	set := func(on bool) {
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET maintenance_mode = $2 WHERE id = $1`, w.a.NodeID, on); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	for range auth.IdentifierThreshold + 2 {
		_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
		wantCode(t, "password in maintenance", err, connect.CodeUnauthenticated, "invalid_credentials")
		_, err = w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k))
		wantCode(t, "key in maintenance", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	if !strings.Contains(w.p.Logs.String(), "refused: the node is in maintenance mode") {
		t.Fatal("the maintenance refusal is not logged apart from failed logins")
	}
	w.p.Login(w.owner) // fails the test on rate_limited
	set(false)
	if _, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil {
		t.Fatalf("password grant after maintenance: %v", err)
	}
	if _, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k)); err != nil {
		t.Fatalf("key grant after maintenance: %v", err)
	}
	// A wrong password during maintenance still counts (the refusal is
	// only skipped for a correct credential).
	set(true)
	for range auth.IdentifierThreshold {
		_, err := w.auth(w.a, sftpReq("owner", w.srvA, "wrong password"))
		wantCode(t, "wrong password in maintenance", err, connect.CodeUnauthenticated, "invalid_credentials")
	}
	_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
	wantCode(t, "locked after wrong passwords", err, connect.CodeResourceExhausted, "rate_limited")
}

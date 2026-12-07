package nodelink_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"connectrpc.com/connect/v2"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// subWorld runs the M3 grant model (no fake grant source): an owner with
// one server on node A and one on node B, both nodes online.
type subWorld struct {
	p            *paneltest.Panel
	a, b         *paneltest.Daemon
	owner        paneltest.User
	ownerS       string
	srvA, srvB   string
	adminSession string
}

func newSubWorld(t *testing.T) *subWorld {
	t.Helper()
	w := &subWorld{}
	w.p = paneltest.New(t, paneltest.Options{Hasher: &fastHasher{}})
	w.adminSession = w.p.Login(w.p.CreateUser("admin", true))
	w.owner = w.p.CreateUser("owner", false)
	w.ownerS = w.p.Login(w.owner)
	w.a, w.b = w.p.EnrollNode("node-a"), w.p.EnrollNode("node-b")
	w.a.MustHello(t)
	w.b.MustHello(t)
	w.srvA, _ = w.p.CreateServer(w.adminSession, w.a.NodeID, w.owner.ID)
	w.srvB, _ = w.p.CreateServer(w.adminSession, w.b.NodeID, w.owner.ID)
	return w
}

// invite adds u to server as the owner and returns the membership ID.
func (w *subWorld) invite(t *testing.T, server string, u paneltest.User, perms ...string) string {
	t.Helper()
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + server + "/subusers", Cookie: w.ownerS,
		Body: map[string]any{"email": u.Email, "permissions": perms}})
	if res.Status != http.StatusCreated {
		t.Fatalf("invite: %d %s", res.Status, res.Body)
	}
	var b struct {
		ID string `json:"id"`
	}
	res.JSON(t, &b)
	return b.ID
}

// SPEC-0005 AC-16 (§ Behavior 4.7, S-03): a subuser with server.files.sftp
// gets an SFTP grant with exactly its file permissions; after a permission
// reduction RenewSftpSessions answers invalid for the old lease and a new
// grant carries the reduced set.
// AC: SPEC-0005 AC-16
func TestSubuserSftpGrantAndReduction(t *testing.T) {
	w := newSubWorld(t)
	sub := w.p.CreateUser("sub", false)
	id := w.invite(t, w.srvA, sub, "server.files.sftp", "server.files.read", "server.files.create")
	g, err := w.a.Client().AuthenticateSftp(context.Background(), sftpReq("sub", w.srvA, sub.Password))
	if err != nil {
		t.Fatal(err)
	}
	if g.GetUserId() != sub.ID || !slices.Equal(g.GetPerms(), []string{"files.read", "files.create"}) {
		t.Fatalf("grant %v", g)
	}
	// Not on the other server, not without server.files.sftp.
	_, err = w.b.Client().AuthenticateSftp(context.Background(), sftpReq("sub", w.srvB, sub.Password))
	wantCode(t, "no membership on B", err, connect.CodeUnauthenticated, "invalid_credentials")

	old := lease("s1", sub.ID, w.srvA, g.GetAuthenticatedAt().AsTime(), g.GetAuthVersion(), g.GetGrantGeneration())
	if r := renew(t, w.a, old); !r[0].GetValid() {
		t.Fatalf("renewal before the change: %v", r[0])
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + w.srvA + "/subusers/" + id, Cookie: w.ownerS,
		Body: map[string]any{"permissions": []string{"server.files.sftp", "server.files.read"}}})
	if res.Status != http.StatusOK {
		t.Fatalf("reduce: %d %s", res.Status, res.Body)
	}
	if r := renew(t, w.a, old); r[0].GetValid() {
		t.Fatalf("the old lease survived the reduction: %v", r[0])
	}
	g2, err := w.a.Client().AuthenticateSftp(context.Background(), sftpReq("sub", w.srvA, sub.Password))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g2.GetPerms(), []string{"files.read"}) || g2.GetGrantGeneration() != g.GetGrantGeneration()+1 {
		t.Fatalf("grant after the reduction %v", g2)
	}
	// Without server.files.sftp there is no grant at all.
	res = w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + w.srvA + "/subusers/" + id, Cookie: w.ownerS,
		Body: map[string]any{"permissions": []string{"server.files.read"}}})
	if res.Status != http.StatusOK {
		t.Fatalf("drop sftp: %d %s", res.Status, res.Body)
	}
	_, err = w.a.Client().AuthenticateSftp(context.Background(), sftpReq("sub", w.srvA, sub.Password))
	wantCode(t, "without server.files.sftp", err, connect.CodeUnauthenticated, "invalid_credentials")
}

// SPEC-0005 AC-49 (D54): a pure subuser (no server of its own) changes its
// password: node A gets the user revocation by push, by Hello catch-up when
// the push was dropped, and through GetRevocationSnapshot when the snapshot
// is forced, with the new auth_version above the one of a console token
// issued before (still unexpired, so the daemon's version check is what
// refuses it, SPEC-0003 D43). A membership on another node's server is
// never in node A's snapshot.
// AC: SPEC-0005 AC-49
func TestSubuserRevocationSnapshot(t *testing.T) {
	w := newSubWorld(t)
	ctx := context.Background()
	sub := w.p.CreateUser("sub", false)
	onlyB := w.p.CreateUser("onlyb", false)
	w.invite(t, w.srvA, sub, "server.console.read")
	w.invite(t, w.srvB, onlyB, "server.console.read")
	subS := w.p.Login(sub)

	// A console token issued before the change (av 1).
	if _, err := w.p.Pool.Exec(ctx, "UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", w.srvA); err != nil {
		t.Fatal(err)
	}
	res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + w.srvA + "/console-token", Cookie: subS})
	if res.Status != http.StatusOK {
		t.Fatalf("console token: %d %s", res.Status, res.Body)
	}
	var ct struct {
		Token string `json:"token"`
	}
	res.JSON(t, &ct)

	var head uint64
	if err := w.p.Pool.QueryRow(ctx, "SELECT head FROM authz.revocation_log_head").Scan(&head); err != nil {
		t.Fatal(err)
	}
	// SPEC-0009 D9 (TASK-0081, coordinator-approved): the change needs sudo mode.
	sudoRes := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/sudo", Cookie: subS,
		Body: map[string]string{"method": "password", "password": sub.Password}})
	if sudoRes.Status != http.StatusOK {
		t.Fatalf("sudo: %d %s", sudoRes.Status, sudoRes.Body)
	}
	for _, c := range (&http.Response{Header: sudoRes.Header}).Cookies() {
		subS = c.Value
	}
	res = w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/password", Cookie: subS,
		Body: map[string]string{"current_password": sub.Password, "new_password": sub.Password + " changed"}})
	if res.Status != http.StatusNoContent {
		t.Fatalf("password change: %d %s", res.Status, res.Body)
	}

	// Push: one RevokeSessions command for node A with the user entry.
	var pushed int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM authz.revocation_commands c JOIN authz.revocation_log l ON l.seq = c.seq
		WHERE c.node_id = $1 AND l.user_id = $2 AND l.auth_version = 2`, w.a.NodeID, sub.ID).Scan(&pushed); err != nil || pushed != 1 {
		t.Fatalf("push commands for node A: %d %v", pushed, err)
	}
	// Push dropped: the next Hello catch-up from the old cursor delivers it.
	hello, err := w.a.HelloWith(nil, head)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range hello.GetRevocations() {
		if e.GetUser().GetUserId() == sub.ID && e.GetUser().GetAuthVersion() == 2 {
			found = true
		}
	}
	if !found || hello.GetSnapshotRequired() {
		t.Fatalf("catch-up %v (snapshot required %v)", hello.GetRevocations(), hello.GetSnapshotRequired())
	}

	// Forced snapshot: the log is pruned, the Hello asks for the snapshot.
	if _, err := w.p.Pool.Exec(ctx, "DELETE FROM authz.revocation_log"); err != nil {
		t.Fatal(err)
	}
	if hello, err = w.a.HelloWith(nil, head); err != nil || !hello.GetSnapshotRequired() {
		t.Fatalf("snapshot not required: %v %v", hello, err)
	}
	snap, err := w.a.Client().GetRevocationSnapshot(ctx, &daemonv1.GetRevocationSnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]uint64{}
	for _, u := range snap.GetUsers() {
		versions[u.GetUserId()] = u.GetAuthVersion()
	}
	if versions[sub.ID] != 2 {
		t.Fatalf("snapshot of node A lists the subuser at %d: %v", versions[sub.ID], versions)
	}
	if _, listed := versions[onlyB.ID]; listed {
		t.Fatalf("node A's snapshot lists a membership on node B's server: %v", versions)
	}
	snapB, err := w.b.Client().GetRevocationSnapshot(ctx, &daemonv1.GetRevocationSnapshotRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var onB []string
	for _, u := range snapB.GetUsers() {
		onB = append(onB, u.GetUserId())
	}
	if !slices.Contains(onB, onlyB.ID) || slices.Contains(onB, sub.ID) {
		t.Fatalf("node B's snapshot %v", onB)
	}

	// The old token is still well-signed and unexpired; it carries av 1,
	// below the snapshot's 2, which the daemon refuses (SPEC-0003 D43).
	v, err := tokens.NewDataPathVerifier(w.a.NodeID, tokens.KeySet{w.p.Signing.KID: w.p.Signing.Public}, w.p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := v.Verify(ct.Token, tokens.ScopeConsole, w.srvA)
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != sub.ID || c.AuthVersion != 1 || c.AuthVersion >= versions[sub.ID] {
		t.Fatalf("old token claims %+v vs snapshot %d", c, versions[sub.ID])
	}
}

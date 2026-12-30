package nodelink_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/halvo/halvo/internal/panel/auth"
)

// A node that is set to SSH keys only gets no grant for a password, whatever
// version it speaks: a daemon below v1.12, as after a rollback of the node, does
// not know the setting and asks. The right password is refused like a wrong one
// and does not count toward the lockout, a key works, and the other node is not
// affected.
//
// Task: TASK-0674 AC-04
func TestSftpPasswordOnAKeyOnlyNode(t *testing.T) {
	w := newSftpWorld(t)
	root := w.p.CreateUser("rootsftp", true)
	k := newSSHKey(t)
	addKey(t, w.p, sudoCookie(t, w.p, w.owner), k)
	set := func(on bool) {
		if _, err := w.p.Pool.Exec(context.Background(), `UPDATE infra.nodes SET sftp_key_only = $2 WHERE id = $1`, w.a.NodeID, on); err != nil {
			t.Fatal(err)
		}
	}
	set(true)
	for _, contract := range []string{"v1.10", "v1.11", "v1.12", "v1.13"} {
		w.a.Contract = contract
		if _, err := w.a.Hello(nil, nil); err != nil {
			t.Fatal(err)
		}
		for range auth.IdentifierThreshold/2 + 1 {
			_, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password))
			wantCode(t, contract+", owner", err, connect.CodeUnauthenticated, "invalid_credentials")
		}
		_, err := w.auth(w.a, sftpReq("rootsftp", w.srvA, root.Password))
		wantCode(t, contract+", root", err, connect.CodeUnauthenticated, "invalid_credentials")
		if _, err := w.a.Client().AuthenticateSftpKey(context.Background(), keyReq("owner", w.srvA, k)); err != nil {
			t.Fatalf("%s, key: %v", contract, err)
		}
	}
	if !strings.Contains(w.p.Logs.String(), "refused: the node accepts SSH keys only") {
		t.Error("the refusal is not logged apart from failed logins")
	}
	if _, err := w.auth(w.b, sftpReq("owner", w.srvB, w.owner.Password)); err != nil {
		t.Errorf("the other node: %v", err)
	}
	set(false)
	if _, err := w.auth(w.a, sftpReq("owner", w.srvA, w.owner.Password)); err != nil {
		t.Errorf("after the setting: %v", err)
	}
}

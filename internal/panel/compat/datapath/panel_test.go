package datapath_test

import (
	"context"
	"net/http"
	"net/netip"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// A call with a key of a whole panel: the node accepts the token that the
// panel signs, and the key and the address are those that the node reported.
// Once the key or the permission is gone there is no call.
//
// Task: TASK-0527 AC-05 (D26, S-01, S-03)
func TestCallsOfAPanel(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	d := p.EnrollNode("files")
	server, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := p.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", server)

	w := newWorld(t)
	verifier, err := tokens.NewDataPathVerifier(d.NodeID, tokens.KeySet{p.Signing.KID: p.Signing.Public}, p.Clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	w.serve(func(rw http.ResponseWriter, r *http.Request) {
		requests++
		if _, err := verifier.Verify(r.Header.Get("Authorization")[len("Bearer "):], tokens.ScopeFilesRead, server); err != nil || r.URL.Path != "/api/servers/"+server+"/fs/entries" {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		_, _ = rw.Write([]byte("{}"))
	})
	exec("UPDATE infra.nodes SET public_url = $2 WHERE id = $1", d.NodeID, w.node.PublicURL)

	cookie := p.SudoLogin(owner)
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/account/api-keys", Cookie: cookie, Body: map[string]any{"description": "files", "format": "pelican"}})
	var created struct{ Key string }
	res.JSON(t, &created)
	key, err := p.App.Auth.AuthenticateCompatKey(t.Context(), auth.KeyRequest{Presented: secret.New(created.Key), Client: auth.Client{IP: netip.MustParseAddr("192.0.2.1")}, Class: permissions.ClassClient})
	if err != nil {
		t.Fatalf("%d %s: %v", res.Status, res.Body, err)
	}
	client := datapath.New(p.Logs.Logger(), p.Clock, p.App.Servers, p.App.Infra)
	client.SetDial(dial)
	do := func(want apierrors.Code) {
		t.Helper()
		before := requests
		answer, err := client.Do(auth.WithAPIKey(context.Background(), key), authz.NewKeySubject(key.User.ID, key.ID, authz.AccountKey, key.Scopes, false), server, datapath.Call{Operation: "listEntries"})
		if err == nil {
			_ = answer.Close()
		}
		if want == "" && (err != nil || requests != before+1) || want != "" && (problem.CodeOf(err) != want || requests != before) {
			t.Errorf("%v after %d requests, want %q", err, requests-before, want)
		}
	}
	do(apierrors.NodeOffline) // no Hello yet
	d.SPKI = w.spki
	d.MustHello(t)
	do("")
	exec("UPDATE infra.nodes SET data_tls_spki_sha256 = NULL WHERE id = $1", d.NodeID)
	do(apierrors.NodeOffline) // without a pin there is no connection
	d.MustHello(t)
	do("")
	p.Clock.Advance(infra.OnlineWindow)
	do(apierrors.NodeOffline)
	d.MustHello(t)
	key.Scopes = []string{"server.details.read", "server.files.read_content"}
	do(apierrors.Forbidden)
	key.Scopes = nil
	do("")
	exec("DELETE FROM auth.api_keys WHERE id = $1", key.ID)
	do(apierrors.TokenInvalid)
}

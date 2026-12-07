package enroll

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

type fakePanel struct {
	daemonv1connect.UnimplementedEnrollLinkHandler
	enroll func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error)
}

func (p fakePanel) Enroll(ctx context.Context, r *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
	return p.enroll(ctx, r)
}

func panel(t *testing.T, fn func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error)) *httptest.Server {
	t.Helper()
	server := connect.NewServer()
	daemonv1connect.RegisterEnrollLinkHandler(server, fakePanel{enroll: fn})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	s := httptest.NewUnstartedServer(mux)
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	s.Config.Protocols = protocols
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func TestEnrollmentSuccessForceAndEpoch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	node := ids.New(ids.Node)
	epoch := uint64(1)
	calls := 0
	var origin string
	s := panel(t, func(_ context.Context, r *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
		calls++
		info, err := os.Stat(filepath.Join(dir, "node.key.pending"))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Error("request before durable private pending key", err)
		}
		if r.GetContractVersion() != "v1.10" || len(r.GetNodePublicKey()) != 32 {
			t.Error("invalid enrollment request")
		}
		return &daemonv1.EnrollResponse{NodeId: node, EnrollmentEpoch: epoch, PanelOrigin: origin, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}}, nil
	})
	origin = s.URL
	o := Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Dev: true}
	if err = Enroll(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	state, key, err := Load(dir)
	if err != nil || state.Epoch != 1 || state.NodeID != node || key.Len() != 64 {
		t.Fatal(state, key, err)
	}
	if err = Enroll(t.Context(), o); err == nil || calls != 1 {
		t.Fatal("overwrote complete enrollment")
	}
	epoch = 2
	o.Force = true
	if err = Enroll(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	next, nextKey, err := Load(dir)
	if err != nil || next.Epoch != 2 || key.Equal(nextKey) {
		t.Fatal("force must replace key and epoch", next, err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("state directory permissions", err)
	}
}

func TestEnrollmentRejectionAndLostResponse(t *testing.T) {
	for _, code := range []connect.Code{connect.CodeUnauthenticated, connect.CodeUnavailable} {
		t.Run(code.String(), func(t *testing.T) {
			dir := t.TempDir()
			s := panel(t, func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
				return nil, connect.NewError(code, "test")
			})
			if err := Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Dev: true}); err == nil {
				t.Fatal("accepted failure")
			}
			if _, _, err := Load(dir); err == nil {
				t.Fatal("partial state loaded")
			}
			_, err := os.Stat(filepath.Join(dir, "node.key.pending"))
			if code == connect.CodeUnauthenticated && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected token left pending key", err)
			}
			if code == connect.CodeUnavailable && err != nil {
				t.Fatal("lost response must retain pending key", err)
			}
		})
	}
}

func TestCrashBeforeEveryEnrollmentRename(t *testing.T) {
	for _, crashAt := range []string{"node.key.pending", "node.json", "node.key"} {
		t.Run(crashAt, func(t *testing.T) {
			dir := t.TempDir()
			pub, _, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			var origin string
			s := panel(t, func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
				return &daemonv1.EnrollResponse{NodeId: ids.New(ids.Node), EnrollmentEpoch: 1, PanelOrigin: origin, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}}, nil
			})
			origin = s.URL
			err = Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("token"), Dev: true, BeforeRename: func(name string) error {
				if name == crashAt {
					return errors.New("injected crash")
				}
				return nil
			}})
			if err == nil {
				t.Fatal("crash not injected")
			}
			if _, _, err = Load(dir); err == nil {
				t.Fatal("crashed enrollment appears complete")
			}
		})
	}
}

// SPEC-0012 D53 (TASK-0119 fresh-VM finding): enrollment never narrows an
// existing state directory, such as the panel's 0755 /var/lib/halvo on a host
// that runs panel and node together; the node files themselves stay 0600.
func TestEnrollmentKeepsExistingDirectoryMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // test: the panel's 0755 root
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var origin string
	s := panel(t, func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
		return &daemonv1.EnrollResponse{NodeId: ids.New(ids.Node), EnrollmentEpoch: 1, PanelOrigin: origin, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}}, nil
	})
	origin = s.URL
	if err = Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("token"), Dev: true}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("state directory changed: %v %v", info.Mode(), err)
	}
	for _, name := range []string{"node.json", "node.key"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, info.Mode(), err)
		}
	}
}

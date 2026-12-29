package link

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// tlsLinkPanel is a NodeLink panel behind httptest's self-signed
// certificate; every RPC answers Unimplemented, so an RPC error with that
// code proves the TLS handshake succeeded.
func tlsLinkPanel(t *testing.T) *httptest.Server {
	t.Helper()
	server := connect.NewServer()
	daemonv1connect.RegisterNodeLinkHandler(server, daemonv1connect.UnimplementedNodeLinkHandler{})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	s := httptest.NewUnstartedServer(mux)
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func pinnedState(t *testing.T, panel string, cert *x509.Certificate) (enroll.State, secret.Secret) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return enroll.State{NodeID: ids.New(ids.Node), Epoch: 1, Panel: panel, PanelOrigin: panel, NodePublicKey: pub, PanelCertificate: cert}, secret.FromBytes(key)
}

func otherCertificate(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "old panel"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TASK-0186: the link trusts the pinned panel certificate it loaded from
// panel.pem; without the pin the same panel is not trusted.
func TestLinkTrustsThePinnedPanelCertificate(t *testing.T) {
	s := tlsLinkPanel(t)
	state, key := pinnedState(t, s.URL, s.Certificate())
	c, err := New(state, key, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.GetSpec(t.Context(), ids.New(ids.Server)); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Fatalf("pinned panel not reached: %v", err)
	}

	state.PanelCertificate = nil
	unpinned, err := New(state, key, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unpinned.Close()
	_, err = unpinned.GetSpec(t.Context(), ids.New(ids.Server))
	if enroll.PresentedCertificate(err) == nil {
		t.Fatalf("an unpinned self-signed panel was trusted: %v", err)
	}
	if unpinned.pinChanged(err) != "" {
		t.Fatal("no pin, so nothing changed")
	}
}

// TASK-0186: a panel presenting another certificate than the pinned one
// is refused; the log names the old and new fingerprint and how to re-pin,
// and the node keeps retrying.
func TestLinkReportsAChangedPanelCertificate(t *testing.T) {
	s := tlsLinkPanel(t)
	old := otherCertificate(t)
	state, key := pinnedState(t, s.URL, old)
	c, err := New(state, key, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.GetSpec(t.Context(), ids.New(ids.Server))
	if enroll.PresentedCertificate(err) == nil {
		t.Fatalf("a changed panel certificate was trusted: %v", err)
	}
	if !Transient(err) {
		t.Fatal("a changed certificate must not stop halvod; it retries")
	}
	msg := c.pinChanged(err)
	oldFP := enroll.FormatFingerprint(enroll.CertificateFingerprint(old))
	newFP := enroll.FormatFingerprint(enroll.CertificateFingerprint(s.Certificate()))
	for _, want := range []string{oldFP, newFP, "halvod enroll --force --panel " + s.URL + " --fingerprint " + newFP, "node page"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q lacks %q", msg, want)
		}
	}

	// Run logs it at error level and keeps retrying until stopped.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rec := &recordingHandler{stop: cancel, want: newFP}
	c.Logger = slog.New(rec)
	c.Backend = testBackend{}
	if c.Store, err = store.Open(ctx, t.TempDir(), 1); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Store.Close() }()
	c.Jitter = func(time.Duration) time.Duration { return time.Millisecond }
	_ = c.Run(ctx)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.level != slog.LevelError || !strings.Contains(rec.message, oldFP) {
		t.Fatalf("logged %v %q", rec.level, rec.message)
	}
}

// recordingHandler keeps the first record whose message contains want and
// then stops the link.
type recordingHandler struct {
	mu      sync.Mutex
	stop    context.CancelFunc
	want    string
	level   slog.Level
	message string
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.message == "" && strings.Contains(r.Message, h.want) {
		h.level, h.message = r.Level, r.Message
		h.stop()
	}
	return nil
}
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

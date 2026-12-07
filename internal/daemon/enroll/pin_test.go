package enroll

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// tlsPanel is a panel behind httptest's self-signed certificate (valid for
// 127.0.0.1), the stand-in for the panel's self-signed certificate.
func tlsPanel(t *testing.T, fn func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error)) *httptest.Server {
	t.Helper()
	server := connect.NewServer()
	daemonv1connect.RegisterEnrollLinkHandler(server, fakePanel{enroll: fn})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	s := httptest.NewUnstartedServer(mux)
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// enrolling answers every enrollment with a valid response for origin.
func enrolling(t *testing.T, calls *int, origin *string) func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
		*calls++
		return &daemonv1.EnrollResponse{NodeId: ids.New(ids.Node), EnrollmentEpoch: 1, PanelOrigin: *origin, SigningKeys: []*daemonv1.SigningKey{{Kid: "current", PublicKey: pub}}}, nil
	}
}

// otherCertificate is a fresh self-signed certificate (DER).
func otherCertificate(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func leafOf(t *testing.T, s *httptest.Server) *x509.Certificate {
	t.Helper()
	return s.Certificate()
}

// TASK-0186 AC-03: an untrusted panel certificate is its own error class
// (exit 3), not a token problem; the token never reaches the panel.
func TestEnrollUntrustedCertificateIsNotATokenError(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	var origin string
	s := tlsPanel(t, enrolling(t, &calls, &origin))
	origin = s.URL
	err := Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Dev: true})
	if !errors.Is(err, ErrPanelUntrusted) || ExitCode(err) != ExitUntrusted {
		t.Fatalf("err = %v (exit %d), want ErrPanelUntrusted", err, ExitCode(err))
	}
	if !strings.Contains(err.Error(), "the panel certificate is not trusted; pass --fingerprint (shown on the node page)") {
		t.Fatalf("message %q", err)
	}
	if strings.Contains(err.Error(), "token") {
		t.Fatalf("an untrusted certificate must not blame the token: %q", err)
	}
	if calls != 0 {
		t.Fatal("the enrollment reached the panel over an untrusted connection")
	}
	if _, err := os.Stat(filepath.Join(dir, "node.key.pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("untrusted panel left a pending key", err)
	}
}

// TASK-0186 AC-01: with the right fingerprint the node enrolls, stores the
// pinned certificate (panel.pem, 0644) and Load returns it.
func TestEnrollPinnedFingerprint(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	var origin string
	s := tlsPanel(t, enrolling(t, &calls, &origin))
	origin = s.URL
	leaf := leafOf(t, s)
	fp := CertificateFingerprint(leaf)
	if err := Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Fingerprint: fp, Dev: true}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d", calls)
	}
	info, err := os.Stat(filepath.Join(dir, PanelCertFile))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("panel.pem: %v %v", info, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, PanelCertFile)) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	if block, _ := pem.Decode(b); block == nil || !bytes.Equal(block.Bytes, leaf.Raw) {
		t.Fatal("panel.pem is not the presented certificate")
	}
	state, _, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.PanelFingerprint != FormatFingerprint(fp) || state.PanelCertificate == nil || !state.PanelCertificate.Equal(leaf) {
		t.Fatalf("state pin %q %v", state.PanelFingerprint, state.PanelCertificate)
	}
}

// Even a certificate signed by the pinned certificate must not replace the
// pinned leaf between the probe and the token-bearing RPC.
func TestEnrollRejectsCertificateSwitchAfterProbe(t *testing.T) {
	fixture := tlsPanel(t, nil)
	pinned := fixture.Certificate()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := *pinned
	template.SerialNumber = big.NewInt(42)
	der, err := x509.CreateCertificate(rand.Reader, &template, pinned, &key.PublicKey, fixture.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	replacement := tls.Certificate{Certificate: [][]byte{der, pinned.Raw}, PrivateKey: key}
	var calls, handshakes atomic.Int32
	server := connect.NewServer()
	daemonv1connect.RegisterEnrollLinkHandler(server, fakePanel{enroll: func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
		calls.Add(1)
		return nil, connect.NewError(connect.CodeUnauthenticated, "must not receive the token")
	}})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	s := httptest.NewUnstartedServer(mux)
	s.EnableHTTP2 = true
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		cert := replacement
		if handshakes.Add(1) == 1 {
			cert = fixture.TLS.Certificates[0]
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}}, nil
	}}
	s.StartTLS()
	t.Cleanup(s.Close)
	dir := t.TempDir()
	err = Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Fingerprint: CertificateFingerprint(pinned), Dev: true})
	if !errors.Is(err, ErrFingerprintMismatch) || ExitCode(err) != ExitUntrusted {
		t.Fatalf("certificate switch: %v", err)
	}
	if handshakes.Load() < 2 || calls.Load() != 0 {
		t.Fatalf("handshakes=%d, token-bearing RPC calls=%d", handshakes.Load(), calls.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "node.key.pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("certificate switch left a pending key", err)
	}
}

// TASK-0186 AC-01: a wrong pin fails before any key is written or any
// token is sent, naming both fingerprints.
func TestEnrollFingerprintMismatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	calls := 0
	var origin string
	s := tlsPanel(t, enrolling(t, &calls, &origin))
	origin = s.URL
	wrong := bytes.Repeat([]byte{0xAB}, 32)
	err := Enroll(t.Context(), Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Fingerprint: wrong, Dev: true})
	if !errors.Is(err, ErrFingerprintMismatch) || ExitCode(err) != ExitUntrusted {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), FormatFingerprint(wrong)) || !strings.Contains(err.Error(), FormatFingerprint(CertificateFingerprint(leafOf(t, s)))) {
		t.Fatalf("message must name both fingerprints: %q", err)
	}
	if calls != 0 {
		t.Fatal("token sent despite the mismatch")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("state directory touched before the pin check", err)
	}
	// A pin needs TLS.
	plain := panel(t, enrolling(t, &calls, &origin))
	if err := Enroll(t.Context(), Options{Dir: dir, Panel: plain.URL, Token: secret.New("one-time-token"), Fingerprint: wrong, Dev: true}); err == nil || calls != 0 {
		t.Fatal("pinned a plain http panel")
	}
}

// TASK-0186 AC-03: the token and transport classes stay apart.
func TestEnrollErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		code connect.Code
		exit int
	}{{connect.CodeUnauthenticated, ExitTokenRejected}, {connect.CodeInvalidArgument, ExitTokenRejected}, {connect.CodeUnavailable, ExitFailed}} {
		t.Run(tc.code.String(), func(t *testing.T) {
			s := panel(t, func(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
				return nil, connect.NewError(tc.code, "test")
			})
			err := Enroll(t.Context(), Options{Dir: t.TempDir(), Panel: s.URL, Token: secret.New("one-time-token"), Dev: true})
			if err == nil || ExitCode(err) != tc.exit {
				t.Fatalf("err = %v (exit %d), want exit %d", err, ExitCode(err), tc.exit)
			}
			if errors.Is(err, ErrPanelUntrusted) {
				t.Fatal("a panel answer is not a certificate problem")
			}
		})
	}
	if ExitCode(errors.New("other")) != ExitFailed {
		t.Fatal("unknown errors exit 1")
	}
}

// A re-enrollment without a pin removes the old pin; Load refuses a
// missing or replaced pinned certificate; a crash before panel.pem's
// rename leaves a state Load refuses.
func TestPinnedCertificateLifecycle(t *testing.T) {
	dir := t.TempDir()
	calls := 0
	var origin string
	s := tlsPanel(t, enrolling(t, &calls, &origin))
	origin = s.URL
	fp := CertificateFingerprint(leafOf(t, s))
	pinned := Options{Dir: dir, Panel: s.URL, Token: secret.New("one-time-token"), Fingerprint: fp, Dev: true}
	if err := Enroll(t.Context(), pinned); err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(dir, PanelCertFile)
	good, err := os.ReadFile(pemPath) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}

	// Replaced by another certificate: refused.
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: otherCertificate(t)}), 0o644); err != nil { //nolint:gosec // test: a public certificate
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Fatal("loaded a pinned certificate that does not match node.json")
	}
	for _, bad := range [][]byte{[]byte("not pem"), append(append([]byte{}, good...), good...)} {
		if err := os.WriteFile(pemPath, bad, 0o644); err != nil { //nolint:gosec // test
			t.Fatal(err)
		}
		if _, _, err := Load(dir); err == nil {
			t.Fatal("loaded a malformed panel.pem")
		}
	}
	if err := os.Remove(pemPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir); err == nil {
		t.Fatal("loaded a pin without its certificate")
	}

	// Crash injected before panel.pem is renamed into place.
	crashDir := t.TempDir()
	crash := pinned
	crash.Dir = crashDir
	crash.BeforeRename = func(name string) error {
		if name == PanelCertFile {
			return errors.New("injected crash")
		}
		return nil
	}
	if err := Enroll(t.Context(), crash); err == nil {
		t.Fatal("crash not injected")
	}
	if _, _, err := Load(crashDir); err == nil {
		t.Fatal("crashed pinned enrollment appears complete")
	}

	// --force without a pin (a publicly trusted panel; here plain dev
	// http) removes the stale pin.
	if err := os.WriteFile(pemPath, good, 0o644); err != nil { //nolint:gosec // test
		t.Fatal(err)
	}
	plain := panel(t, enrolling(t, &calls, &origin))
	origin = plain.URL
	if err := Enroll(t.Context(), Options{Dir: dir, Panel: plain.URL, Token: secret.New("one-time-token"), Dev: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pemPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale pin kept", err)
	}
	state, _, err := Load(dir)
	if err != nil || state.PanelFingerprint != "" || state.PanelCertificate != nil {
		t.Fatalf("unpinned state %+v %v", state, err)
	}
}

func TestParseFingerprint(t *testing.T) {
	sum := bytes.Repeat([]byte{0x0F}, 32)
	for _, in := range []string{FormatFingerprint(sum), strings.ToLower(FormatFingerprint(sum)), strings.ReplaceAll(FormatFingerprint(sum), ":", "")} {
		got, err := ParseFingerprint(in)
		if err != nil || !bytes.Equal(got, sum) {
			t.Fatalf("%q: %x %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0F", strings.Repeat("0F", 31), strings.Repeat("0F", 33), strings.Repeat("ZZ", 32)} {
		if _, err := ParseFingerprint(in); err == nil {
			t.Fatalf("accepted %q", in)
		}
	}
	if FormatFingerprint(sum)[:6] != "0F:0F:" {
		t.Fatal(FormatFingerprint(sum))
	}
}

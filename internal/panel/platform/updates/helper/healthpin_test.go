package helper

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// selfSigned returns a fresh self-signed certificate (as the panel's
// tlsacme writes them) and its PEM.
func selfSigned(t *testing.T, name string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{name},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// serveHealth answers /health/live on addr ("127.0.0.1:0" or a fixed
// port) with cert and returns its address and a stop function.
func serveHealth(t *testing.T, addr string, cert tls.Certificate) (string, func()) {
	t.Helper()
	ln, err := tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health/live" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})}
	go func() { _ = srv.Serve(ln) }()
	stop := func() { _ = srv.Close() }
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

func writePin(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Task: TASK-0337 AC-02
// The health probe accepts the panel's own certificate (self-signed
// directory or ACME cache with its chain) and refuses a foreign listener
// that took over the panel's port.
func TestHealthProbePinsThePanelCertificate(t *testing.T) {
	panelCert, panelPEM := selfSigned(t, "panel.example")
	foreignCert, _ := selfSigned(t, "panel.example")
	_, otherPEM := selfSigned(t, "intermediate.example")
	tlsDir, acmeDir := t.TempDir(), t.TempDir()
	h := &helper{cfg: Config{HealthCerts: []string{tlsDir, acmeDir}}}
	client := h.healthClient()

	addr, stopPanel := serveHealth(t, "127.0.0.1:0", panelCert)
	base := "https://" + addr

	// No certificate to pin: fail closed.
	if err := probe(t.Context(), client, base+"/health/live", ""); err == nil || !strings.Contains(err.Error(), "no panel certificate") || !strings.Contains(err.Error(), KeyHealthCerts+" in /etc/halvo/update.env") {
		t.Fatalf("probe without any pin: %v", err)
	}
	// The self-signed directory holds the panel's certificate.
	writePin(t, filepath.Join(tlsDir, "self-signed.crt"), panelPEM)
	writePin(t, filepath.Join(tlsDir, "self-signed.key"), []byte("not a certificate"))
	if err := probe(t.Context(), client, base+"/health/live", ""); err != nil {
		t.Fatalf("the panel's own certificate was refused: %v", err)
	}
	// The ACME cache: the leaf first, then the chain.
	if err := os.Remove(filepath.Join(tlsDir, "self-signed.crt")); err != nil {
		t.Fatal(err)
	}
	writePin(t, filepath.Join(acmeDir, "panel.example.crt"), append(append([]byte{}, panelPEM...), otherPEM...))
	if err := probe(t.Context(), client, base+"/health/live", ""); err != nil {
		t.Fatalf("the panel's ACME certificate was refused: %v", err)
	}
	// Only the leaf counts: a pinned intermediate does not admit it.
	writePin(t, filepath.Join(acmeDir, "panel.example.crt"), append(append([]byte{}, otherPEM...), panelPEM...))
	if err := probe(t.Context(), client, base+"/health/live", ""); err == nil {
		t.Fatal("a certificate that is not the first block was pinned")
	}
	writePin(t, filepath.Join(acmeDir, "panel.example.crt"), panelPEM)

	// The panel stops; a foreign listener binds the same port with its own
	// certificate (same name) and answers 200.
	// http.Server.Close closes the listener before it returns, and Go
	// listens with SO_REUSEADDR, so the port is free at once.
	stopPanel()
	if foreignAddr, _ := serveHealth(t, addr, foreignCert); foreignAddr != addr {
		t.Fatalf("the foreign listener got %s, not %s", foreignAddr, addr)
	}
	err := probe(t.Context(), client, base+"/health/live", "")
	if err == nil || !strings.Contains(err.Error(), "none of the panel's certificates") || !strings.Contains(err.Error(), KeyHealthCerts) {
		t.Fatalf("a foreign listener on the panel's port passed the probe: %v", err)
	}
	// The health token is never sent to it: the handshake fails first.
	if err := probe(t.Context(), client, base+"/health", "token"); err == nil {
		t.Fatal("the token probe reached the foreign listener")
	}
}

// Task: TASK-0337 AC-02
// A symlinked certificate inside a pinned directory is not followed (the
// panel's directories hold regular files); a path root named in
// update.env is (certbot's live/fullchain.pem is a symlink).
func TestHealthPinsSkipSymlinks(t *testing.T) {
	_, panelPEM := selfSigned(t, "panel.example")
	elsewhere := filepath.Join(t.TempDir(), "x.crt")
	writePin(t, elsewhere, panelPEM)
	dir := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(dir, "self-signed.crt")); err != nil {
		t.Fatal(err)
	}
	if _, err := panelCertPins([]string{dir}); err == nil {
		t.Fatal("a symlinked certificate was pinned")
	}
	if _, err := panelCertPins([]string{filepath.Join(dir, "self-signed.crt")}); err != nil {
		t.Fatalf("a named symlinked certificate file was refused: %v", err)
	}
	linkedDir := filepath.Join(t.TempDir(), "live")
	if err := os.Symlink(filepath.Dir(elsewhere), linkedDir); err != nil {
		t.Fatal(err)
	}
	if _, err := panelCertPins([]string{linkedDir}); err != nil {
		t.Fatalf("a named symlinked directory was refused: %v", err)
	}
	if _, err := panelCertPins([]string{elsewhere}); err != nil {
		t.Fatalf("a certificate file was refused: %v", err)
	}
}

// Task: TASK-0337 AC-02
// HALVO_UPDATE_HEALTH_CERTS: default, custom absolute paths, refusals.
func TestHealthCertsConfig(t *testing.T) {
	base := map[string]string{KeyBaseURL: "https://get.halvo.dev"}
	c, err := configFrom(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.HealthCerts, ",") != "/var/lib/halvo/tls,/var/lib/halvo/acme" {
		t.Fatalf("default HealthCerts %v", c.HealthCerts)
	}
	base[KeyHealthCerts] = "/etc/ssl/halvo/panel.crt,/srv/tls"
	if c, err = configFrom(base); err != nil || len(c.HealthCerts) != 2 || c.HealthCerts[0] != "/etc/ssl/halvo/panel.crt" {
		t.Fatalf("custom HealthCerts %v, %v", c.HealthCerts, err)
	}
	for _, bad := range []string{"relative/tls", "/var/lib/halvo/../tls", "/a,,/b", strings.Repeat("/a,", 8) + "/a"} {
		base[KeyHealthCerts] = bad
		if _, err := configFrom(base); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Task: TASK-0337 AC-02
// Plain http health URLs only with test origins (like the base URL): an
// http probe could not be pinned.
func TestHealthURLSchemes(t *testing.T) {
	kv := map[string]string{KeyBaseURL: "https://get.halvo.dev", KeyHealthURL: "http://127.0.0.1:8080"}
	if _, err := configFrom(kv); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("an http health URL without test origins was accepted: %v", err)
	}
	kv[KeyTestOrigins] = "http://127.0.0.1:8099"
	if _, err := configFrom(kv); testOriginsBuild && err != nil {
		t.Fatalf("an http health URL with test origins was refused: %v", err)
	}
	delete(kv, KeyTestOrigins)
	for _, u := range []string{"https://127.0.0.1:8443", "https://[::1]:443"} {
		kv[KeyHealthURL] = u
		if _, err := configFrom(kv); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	kv[KeyHealthURL] = "ftp://127.0.0.1:21"
	if _, err := configFrom(kv); err == nil {
		t.Error("an ftp health URL was accepted")
	}
}

// Task: TASK-0337 AC-02
// A FIFO planted as a certificate neither blocks the probe nor is pinned.
func TestHealthPinsRefuseFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(dir, "self-signed.crt"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := panelCertPins([]string{filepath.Join(dir, "self-signed.crt")})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO was pinned")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reading a FIFO blocked")
	}
	if _, ok := leafSHA256(filepath.Join(dir, "self-signed.crt")); ok {
		t.Fatal("leafSHA256 accepted a FIFO")
	}
}

// Task: TASK-0341 AC-03
// A release build refuses HALVO_UPDATE_TEST_ORIGINS in update.env itself,
// so the key cannot relax the https checks of the base or health URL.
func TestTestOriginsOnlyInTestBuilds(t *testing.T) {
	kv := map[string]string{KeyBaseURL: "http://127.0.0.1:8099", KeyHealthURL: "http://127.0.0.1:8080", KeyTestOrigins: "http://127.0.0.1:8099"}
	_, err := configFrom(kv)
	if testOriginsBuild {
		if err != nil {
			t.Fatalf("a halvo_e2e build refused test origins: %v", err)
		}
		return
	}
	if !errors.Is(err, ErrEnvFile) || !strings.Contains(err.Error(), KeyTestOrigins) {
		t.Fatalf("a release build accepted %s: %v", KeyTestOrigins, err)
	}
}

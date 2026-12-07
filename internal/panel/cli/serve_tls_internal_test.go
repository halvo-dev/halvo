package cli

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0014 D3 (TASK-0135 review M1): the ACME/redirect listener of the
// automatic TLS is capped like the HTTPS listener; a source over its share
// of it is answered 503 in plain text.
func TestAutoTLSListenerCapped(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	env := map[string]string{envTLSAuto: "true", envTLSDir: t.TempDir(), envACMEDir: t.TempDir(), envHTTPListen: "127.0.0.1:0"}
	_, stop, err := autoTLS(t.Context(), p.App, IO{Env: mapEnv(env), Clock: p.Clock}, logger, nil, "127.0.0.1:8443", minCap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	var addr string
	for _, line := range strings.Split(logs.String(), "\n") {
		var rec struct {
			Msg  string `json:"msg"`
			HTTP string `json:"http_listen"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "automatic TLS on" {
			addr = rec.HTTP
		}
	}
	if addr == "" {
		t.Fatalf("no listen address in %s", logs.String())
	}
	var d net.Dialer
	share := max(minPerSource, minCap*perSourcePercent/100)
	for range share {
		c, err := d.DialContext(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	refused(t, c)
}

// TASK-0119 fresh-VM finding (SPEC-0012 D21, D22): serve's self-signed
// certificate is valid for the host of HALVO_PUBLIC_URL, which halvod
// verifies with the pinned certificate as its only root.
func TestAutoTLSSelfSignedHasThePublicHost(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	for _, raw := range []string{"https://10.0.2.15", "https://panel.example.net:8443"} {
		t.Run(raw, func(t *testing.T) {
			public, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			tlsDir := t.TempDir()
			env := map[string]string{envTLSAuto: "true", envTLSDir: tlsDir, envACMEDir: t.TempDir(), envHTTPListen: "127.0.0.1:0"}
			_, stop, err := autoTLS(t.Context(), p.App, IO{Env: mapEnv(env), Clock: p.Clock}, slog.New(slog.DiscardHandler), public, "127.0.0.1:8443", minCap)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			root, err := os.OpenRoot(tlsDir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			data, err := root.ReadFile("self-signed.crt")
			if err != nil {
				t.Fatal(err)
			}
			block, _ := pem.Decode(data)
			if block == nil {
				t.Fatal("no PEM block")
			}
			leaf, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			roots := x509.NewCertPool()
			roots.AddCert(leaf)
			if _, err := leaf.Verify(x509.VerifyOptions{DNSName: public.Hostname(), Roots: roots}); err != nil {
				t.Fatalf("%s: %v (DNS %v, IP %v)", public.Hostname(), err, leaf.DNSNames, leaf.IPAddresses)
			}
		})
	}
}

func TestSelfSignedHosts(t *testing.T) {
	for raw, want := range map[string]string{"https://10.0.2.15": "10.0.2.15", "https://[2001:db8::7]:8443": "2001:db8::7", "https://Panel.example.net:443": "Panel.example.net"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := selfSignedHosts(u); len(got) != 1 || got[0] != want {
			t.Fatalf("%s: %v", raw, got)
		}
	}
	if got := selfSignedHosts(nil); got != nil {
		t.Fatalf("nil URL: %v", got)
	}
}

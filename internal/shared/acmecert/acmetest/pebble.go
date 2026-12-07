//go:build halvo_acme

// Package acmetest runs Let's Encrypt's Pebble test CA for the ACME suites
// of internal/shared/acmecert and the daemon's data path (SPEC-0012 D36,
// D52). Built only with the halvo_acme tag; a missing Docker fails the
// test, nothing skips.
package acmetest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image is Pebble (MPL-2.0, test-only fixture, never distributed;
// docs/licenses.md), pinned by digest like the panel's suite.
const Image = "ghcr.io/letsencrypt/pebble:2.8.0@sha256:d9080f68f6cb6af8d82134ab26de0aaaf312ac9cba42aecc6d3aede6cb63007b"

// Pebble is a running test CA.
type Pebble struct {
	// Directory is the ACME directory URL for Client.
	Directory string
	// Client reaches the directory (it trusts Pebble's WFE certificate).
	Client *http.Client
	// Roots verify the certificates Pebble issues.
	Roots *x509.CertPool
}

// Start runs Pebble validating TLS-ALPN-01 on tlsPort and HTTP-01 on
// httpPort of the Docker host, where domain resolves inside the container:
// the real challenge listeners, never PEBBLE_VA_ALWAYS_VALID.
func Start(t *testing.T, domain string, tlsPort, httpPort int) *Pebble {
	t.Helper()
	ctx := context.Background()
	cfg, _ := json.Marshal(map[string]any{"pebble": map[string]any{
		"listenAddress": "0.0.0.0:14000", "managementListenAddress": "0.0.0.0:15000",
		"certificate": "test/certs/localhost/cert.pem", "privateKey": "test/certs/localhost/key.pem",
		"httpPort": httpPort, "tlsPort": tlsPort, "ocspResponderURL": "", "externalAccountBindingRequired": false,
		"retryAfter": map[string]int{"authz": 1, "order": 1},
	}})
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        Image,
			ExposedPorts: []string{"14000/tcp", "15000/tcp"},
			Env:          map[string]string{"PEBBLE_VA_NOSLEEP": "1", "PEBBLE_WFE_NONCEREJECT": "0"},
			Files:        []testcontainers.ContainerFile{{Reader: strings.NewReader(string(cfg)), ContainerFilePath: "/test/config/halvo.json", FileMode: 0o644}},
			Cmd:          []string{"-config", "/test/config/halvo.json"},
			HostConfigModifier: func(h *container.HostConfig) {
				h.ExtraHosts = append(h.ExtraHosts, domain+":host-gateway")
			},
			WaitingFor: wait.ForLog("Listening on: 0.0.0.0:14000").WithStartupTimeout(2 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("pebble: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if host == "localhost" || host == "" {
		host = "127.0.0.1"
	}
	dirPort, err := c.MappedPort(ctx, "14000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	mgmtPort, err := c.MappedPort(ctx, "15000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	rd, err := c.CopyFileFromContainer(ctx, "/test/certs/pebble.minica.pem")
	if err != nil {
		t.Fatal(err)
	}
	minica, _ := io.ReadAll(rd)
	_ = rd.Close()
	wfeRoots := x509.NewCertPool()
	if !wfeRoots.AppendCertsFromPEM(minica) {
		t.Fatal("pebble minica")
	}
	// The WFE certificate names localhost; dial the mapped address.
	addr := net.JoinHostPort(host, dirPort.Port())
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: wfeRoots, ServerName: "localhost", MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	p := &Pebble{Directory: "https://localhost:14000/dir", Client: client}
	mgmt := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: wfeRoots, ServerName: "localhost", MinVersion: tls.VersionTLS12}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort(host, mgmtPort.Port())+"/roots/0", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgmt.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	pemRoot, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	p.Roots = x509.NewCertPool()
	if !p.Roots.AppendCertsFromPEM(pemRoot) {
		t.Fatalf("pebble root: %s", pemRoot)
	}
	return p
}

// Listen binds every interface on a free port, so the container reaches it
// through host-gateway.
func Listen(t *testing.T) (net.Listener, int) {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	return l, n
}

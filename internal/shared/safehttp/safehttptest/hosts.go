// Package safehttptest serves fake public HTTPS hosts from local handlers,
// so tests can run a real safehttp public or release client (every hop
// through the public dial policy) against get.halvo.dev, github.com or any
// other name without network access (ADR-0041, TASK-0326). Only tests
// import it.
package safehttptest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Hosts is one local TLS server that answers for every configured host
// name. Each name resolves to its own public address (140.82.121.x), which
// the dialer routes to the local listener.
type Hosts struct {
	server *httptest.Server
	pool   *x509.CertPool
	addrs  map[string]netip.Addr
	mu     sync.Mutex
	seen   []string
}

// New serves handlers, keyed by host name (lowercase, no port). A request
// for another host answers 421.
func New(t testing.TB, handlers map[string]http.Handler) *Hosts {
	t.Helper()
	names := make([]string, 0, len(handlers))
	for n := range handlers {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 200 {
		t.Fatal("safehttptest: too many hosts")
	}
	h := &Hosts{addrs: map[string]netip.Addr{}}
	for i, n := range names {
		h.addrs[n] = netip.AddrFrom4([4]byte{140, 82, 121, byte(10 + i)})
	}
	cert, pool := selfSigned(t, names)
	h.pool = pool
	h.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		h.mu.Lock()
		h.seen = append(h.seen, "https://"+host+r.URL.RequestURI())
		h.mu.Unlock()
		next, ok := handlers[host]
		if !ok {
			http.Error(w, "unknown host", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	}))
	h.server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	h.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	h.server.EnableHTTP2 = true
	h.server.StartTLS()
	t.Cleanup(h.server.Close)
	return h
}

// Config returns a safehttp.PublicConfig that trusts the hosts' certificate
// and resolves and dials the configured names to the local server.
func (h *Hosts) Config() safehttp.PublicConfig {
	return safehttp.PublicConfig{RootCAs: h.pool, Resolver: resolver{h.addrs}, Dialer: dialer{h}}
}

// Release returns a safehttp.NewRelease client over Config.
func (h *Hosts) Release(t testing.TB) *safehttp.Client {
	t.Helper()
	c, err := safehttp.NewRelease(h.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// Requests returns every URL the server answered, in order.
func (h *Hosts) Requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

// Redirect answers every request with status and the same path below to
// (for example "https://github.com/halvo-dev/halvo/releases/download/v1.2.3").
// mapPath may rewrite the path; nil keeps it.
func Redirect(to string, status int, mapPath func(string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if mapPath != nil {
			p = mapPath(p)
		}
		w.Header().Set("Location", strings.TrimSuffix(to, "/")+p)
		w.WriteHeader(status)
	})
}

type resolver struct{ addrs map[string]netip.Addr }

func (r resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := r.addrs[strings.ToLower(host)]; ok {
		return []netip.Addr{a}, nil
	}
	return nil, fmt.Errorf("safehttptest: no such host %q", host)
}

type dialer struct{ h *Hosts }

func (d dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Port() != 443 {
		return nil, fmt.Errorf("safehttptest: no route to %s", address)
	}
	for _, a := range d.h.addrs {
		if a == ap.Addr() {
			var nd net.Dialer
			c, err := nd.DialContext(ctx, network, d.h.server.Listener.Addr().String())
			if err != nil {
				return nil, err
			}
			// safehttp checks that the connection reached the dialed address.
			return virtualConn{Conn: c, remote: net.TCPAddrFromAddrPort(ap)}, nil
		}
	}
	return nil, fmt.Errorf("safehttptest: no route to %s", address)
}

func selfSigned(t testing.TB, names []string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "safehttptest"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		DNSNames:              names,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

type virtualConn struct {
	net.Conn
	remote net.Addr
}

func (c virtualConn) RemoteAddr() net.Addr { return c.remote }

// Addr is the local listener address ("127.0.0.1:port") every host name is
// served on, for clients that map names themselves (curl --connect-to).
func (h *Hosts) Addr() string { return h.server.Listener.Addr().String() }

// CAFile writes the certificate the hosts present as a PEM file below dir
// and returns its path.
func (h *Hosts) CAFile(t testing.TB, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "safehttptest-ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.server.TLS.Certificates[0].Certificate[0]})
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

package paneltest

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// FakeWeb is a TLS test server behind a fake resolver and dialer, so URL
// imports go through safehttp.NewPublic against "public" addresses
// (SPEC-0002 AC-13). Every dial is recorded.
type FakeWeb struct {
	Server *httptest.Server
	Config safehttp.PublicConfig

	mu      sync.Mutex
	answers map[string][]netip.Addr
	routes  map[string]string // virtual ip:port → real listener
	dialed  []string
}

// NewFakeWeb starts a TLS server with h and a client configuration that
// trusts it. Map names with Resolve and route addresses with Route.
func NewFakeWeb(t testing.TB, h http.Handler) *FakeWeb {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	w := &FakeWeb{Server: s, answers: map[string][]netip.Addr{}, routes: map[string]string{}}
	w.Config = safehttp.PublicConfig{RootCAs: pool, Resolver: (*fakeResolver)(w), Dialer: (*fakeDialer)(w)}
	return w
}

// Resolve makes host resolve to addrs.
func (w *FakeWeb) Resolve(host string, addrs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	w.answers[host] = out
}

// Route connects dials of the virtual ip:port to the TLS server.
func (w *FakeWeb) Route(virtual string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[virtual] = w.Server.Listener.Addr().String()
}

// Dials returns every address the client dialed.
func (w *FakeWeb) Dials() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.dialed...)
}

// PublicHost is a name that resolves to a public address routed to the
// TLS server (the certificate is for example.com).
func (w *FakeWeb) PublicHost() string {
	w.Resolve("example.com", "93.184.215.14")
	w.Route("93.184.215.14:443")
	return "example.com"
}

type fakeResolver FakeWeb

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.answers[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return a, nil
}

type fakeDialer FakeWeb

func (d *fakeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, address)
	real, ok := d.routes[address]
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("fake dialer: no route to %s", address)
	}
	var nd net.Dialer
	c, err := nd.DialContext(ctx, network, real)
	if err != nil {
		return nil, err
	}
	return &virtualConn{Conn: c, remote: virtualAddr(address)}, nil
}

type virtualAddr string

func (a virtualAddr) Network() string { return "tcp" }
func (a virtualAddr) String() string  { return string(a) }

type virtualConn struct {
	net.Conn
	remote net.Addr
}

func (c *virtualConn) RemoteAddr() net.Addr { return c.remote }

// Subject is the authz subject of u.
func Subject(u User) authz.Subject { return authz.Subject{UserID: u.ID, RootAdmin: u.Root} }

// CreateEgg stores def through the eggs service as root.
func (p *Panel) CreateEgg(root User, def format.Definition) eggs.Egg {
	p.T.Helper()
	e, err := p.App.Eggs.Create(context.Background(), Subject(root), def)
	if err != nil {
		p.T.Fatalf("create egg: %v", err)
	}
	return e
}

// EggDefinition is a valid definition with an install script and two
// variables (one hidden), for server and egg tests.
func EggDefinition() format.Definition {
	d := format.TestServer()
	d.Name = "Test egg"
	d.Install = &format.Install{Image: "halvo/test-installer:m2", Shell: "sh", Script: "echo install\n", TimeoutSeconds: 600}
	d.Variables = append(d.Variables, format.Variable{
		EnvName: "SECRET_TOKEN", Name: "Secret token", Default: "", UserAccess: "hidden",
		Rules: format.Rules{Type: "string", Patterns: []string{}, Values: []string{}},
	})
	d.Startup[0].Argv = append(d.Startup[0].Argv, "--port", "{{server.container_port}}", "--greeting", "{{var.HALVO_TEST_GREETING}}")
	return d
}

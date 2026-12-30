package infra_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// loopbackPeer is the stand-in for safehttp.PinnedPeer, which refuses loopback:
// it trusts no CA, accepts exactly the pinned key before it sends a request, and
// follows no redirect. The rules of the real one have their tests in safehttp.
func loopbackPeer(_ context.Context, _ string, spki []byte) (infra.NodePeer, error) {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return safehttp.ErrRedirect },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error { //nolint:gosec // the pin is the identity
			if !bytes.Equal(spkiOf(cs.PeerCertificates[0]), spki) {
				return safehttp.ErrPeerKeyMismatch
			}
			return nil
		}}},
	}, nil
}

func spkiOf(c *x509.Certificate) []byte {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return sum[:]
}

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// newAuthority is a private authority that is valid for two days until notAfter.
func newAuthority(t *testing.T, notAfter time.Time) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "ca"}, NotBefore: notAfter.Add(-48 * time.Hour), NotAfter: notAfter,
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if ca, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return &authority{cert: ca, key: key}
}

// tlsServer answers with a new certificate for host that is valid for a day,
// self-signed or, with ca, by that authority.
func tlsServer(t *testing.T, host string, ca *authority, notAfter time.Time, answer http.HandlerFunc) (address string, spki []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "node"}, NotBefore: notAfter.Add(-24 * time.Hour), NotAfter: notAfter}
	if ip := net.ParseIP(host); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{host}
	}
	parent, signer := leaf, key
	if ca != nil {
		parent, signer = ca.cert, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(answer)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return srv.URL, spkiOf(parsed)
}

// The check tells the node by the key of its certificate from anything else that
// answers, whatever the node answers, and says whether browsers would accept the
// certificate for the address. The address is never logged.
//
// Task: TASK-0704 AC-03
func TestCheckNodeAddress(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("node")
	admin := p.CreateUser("admin", true)
	var logs bytes.Buffer
	notAfter := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ca := newAuthority(t, notAfter)
	known := x509.NewCertPool()
	known.AddCert(ca.cert)
	service := func(peer func(context.Context, string, []byte) (infra.NodePeer, error), roots *x509.CertPool) *infra.Service {
		t.Helper()
		svc, err := infra.NewService(p.Pool, p.Clock, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			infra.Config{PanelURL: &url.URL{Scheme: "https", Host: "panel.example.test"}, NodePeer: peer, AddressRoots: roots})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := service(loopbackPeer, known)
	report := func(spki []byte) {
		t.Helper()
		d.SPKI = spki
		d.MustHello(t)
	}
	check := func(svc *infra.Service, address string) infra.AddressCheck {
		t.Helper()
		p.Clock.Advance(time.Minute) // a new window of the limit
		got, err := svc.CheckNodeAddress(t.Context(), admin.ID, d.NodeID, address)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	paths := make(chan string, 8)
	answers := map[string]http.HandlerFunc{
		"ok": func(w http.ResponseWriter, r *http.Request) {
			paths <- r.Method + " " + r.URL.Path
			w.WriteHeader(http.StatusOK)
		},
		"an error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example.test/", http.StatusFound)
		},
		"nothing":    func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"many bytes": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20)) },
	}
	for name, answer := range answers {
		address, spki := tlsServer(t, "127.0.0.1", nil, notAfter, answer)
		report(spki)
		got := check(svc, address)
		if got.Result != infra.AddressNode || got.Certificate == nil || *got.Certificate != (infra.AddressCertificate{NamesHost: true, SelfSigned: true, ValidFrom: notAfter.Add(-24 * time.Hour), ExpiresAt: notAfter}) {
			t.Errorf("the node answers %s: %+v %+v", name, got, got.Certificate)
		}
	}
	if got := <-paths; got != "GET /health/live" {
		t.Errorf("asked %s", got)
	}

	// The certificate is not valid yet for the clock of the panel. Whether its
	// authority is known is a question of its own, also when nothing answers.
	address, spki := tlsServer(t, "old.example.test", ca, notAfter, answers["nothing"])
	report(spki)
	for name, c := range map[string]struct {
		svc  *infra.Service
		want infra.AddressCertificate
	}{
		"a known authority":    {svc, infra.AddressCertificate{Trusted: true, ValidFrom: notAfter.Add(-24 * time.Hour), ExpiresAt: notAfter}},
		"an unknown authority": {service(loopbackPeer, x509.NewCertPool()), infra.AddressCertificate{ValidFrom: notAfter.Add(-24 * time.Hour), ExpiresAt: notAfter}},
	} {
		if got := check(c.svc, address); got.Result != infra.AddressNode || got.Certificate == nil || *got.Certificate != c.want {
			t.Errorf("a certificate for another host by %s: %+v %+v", name, got, got.Certificate)
		}
	}

	asked := false
	other, _ := tlsServer(t, "127.0.0.1", nil, notAfter, func(http.ResponseWriter, *http.Request) { asked = true })
	if got := check(svc, other); got != (infra.AddressCheck{Result: infra.AddressOtherCertificate}) || asked {
		t.Errorf("another certificate: %+v, request sent: %t", got, asked)
	}

	// The time is over after the handshake: the node is known already.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	slow, spki := tlsServer(t, "127.0.0.1", nil, notAfter, func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	report(spki)
	p.Clock.Advance(time.Minute)
	if got, err := svc.CheckNodeAddress(ctx, admin.ID, d.NodeID, slow); err != nil || got.Result != infra.AddressNode || got.Certificate == nil {
		t.Errorf("no answer in time: %+v, %v", got, err)
	}

	plain := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(plain.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, base := range map[string]string{"plain HTTP": plain.URL, "nothing": closed.URL} {
		if got := check(svc, "https://"+strings.TrimPrefix(base, "http://")); got != (infra.AddressCheck{Result: infra.AddressUnreachable}) {
			t.Errorf("%s: %+v", name, got)
		}
	}

	// Without a stand-in the client of safehttp decides, and it refuses loopback.
	if got := check(service(nil, known), address); got != (infra.AddressCheck{Result: infra.AddressBlocked}) {
		t.Errorf("a loopback address: %+v", got)
	}
	report(nil)
	if got := check(svc, address); got != (infra.AddressCheck{Result: infra.AddressUnknownKey}) {
		t.Errorf("no certificate reported: %+v", got)
	}
	if strings.Contains(logs.String(), "127.0.0.1") {
		t.Errorf("the log has the address: %s", logs.String())
	}
}

// An address that a browser or the policy of the panel's pages reads in another
// way is refused: a host that ends in a number is an IPv4 address for a browser,
// and a source with an empty port is invalid. The client of the check refuses the
// same hosts (safehttp).
//
// Task: TASK-0704 AC-01
func TestPublicURLsThatCannotWork(t *testing.T) {
	pin := bytes.Repeat([]byte{1}, infra.DataTLSSPKISize)
	for _, host := range []string{"3221225985", "0xc0000201", "0XC0.0.2.1", "192.0.513", "192.0.2.1.5", "192.0.2.01", "node.0xab", "node.example.5"} {
		address := "https://" + host + ":8443"
		if got, err := infra.NormalizePublicURL(address, false); err == nil {
			t.Errorf("%s accepted as %s", address, got)
		}
		if _, err := safehttp.PinnedPeer(t.Context(), address, pin); !errors.Is(err, safehttp.ErrInvalidPeer) {
			t.Errorf("%s: safehttp says %v", address, err)
		}
	}
	for _, address := range []string{"https://node.example.test:", "https://node.example.test:/", "https://192.0.2.1:", "https://[2001:db8::1]:"} {
		if got, err := infra.NormalizePublicURL(address, false); err == nil {
			t.Errorf("%s accepted as %s", address, got)
		}
	}
	for _, address := range []string{"https://192.0.2.1:8443", "https://[2001:db8::1]", "https://5.example.test", "https://0x1.example.test", "https://node5", "https://node-5.example.x5"} {
		if got, err := infra.NormalizePublicURL(address, false); err != nil || got != address {
			t.Errorf("%s: %s, %v", address, got, err)
		}
	}
}

package databases

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql/driver"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/secret"
)

func certificate(t testing.TB) ([]byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "db.test"}, DNSNames: []string{"db.test", "localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func TestTLSModes(t *testing.T) {
	certPEM, keyPEM := certificate(t)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ca := string(certPEM)
	for _, tc := range []struct {
		mode, host string
		ca         *string
		ok         bool
	}{
		{"verify_identity", "db.test", &ca, true}, {"verify_identity", "wrong.test", &ca, false}, {"verify_identity", "db.test", nil, false},
		{"verify_ca", "wrong.test", &ca, true}, {"verify_ca", "db.test", nil, false}, {"required", "wrong.test", nil, true},
	} {
		t.Run(tc.mode+"/"+tc.host+"/custom="+map[bool]string{true: "yes", false: "no"}[tc.ca != nil], func(t *testing.T) {
			cfg, err := tlsConfig(HostInput{Host: tc.host, TLSMode: tc.mode, CAPEM: tc.ca})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ServerName != tc.host || cfg.MinVersion != tls.VersionTLS12 {
				t.Fatal("missing server name or TLS floor")
			}
			clientSide, serverSide := net.Pipe()
			defer func() { _ = clientSide.Close(); _ = serverSide.Close() }()
			serverDone := make(chan struct{})
			go func() {
				_ = tls.Server(serverSide, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}).HandshakeContext(t.Context())
				close(serverDone)
			}()
			err = tls.Client(clientSide, cfg).HandshakeContext(t.Context())
			_ = clientSide.Close()
			_ = serverSide.Close()
			<-serverDone
			if (err == nil) != tc.ok {
				t.Fatalf("handshake error=%v, want ok=%v", err, tc.ok)
			}
		})
	}
	for _, mode := range []string{"preferred", "verify", "garbage"} {
		_, err := tlsConfig(HostInput{TLSMode: mode})
		assertCode(t, err, apierrors.ValidationFailed)
	}
	bad := "not a certificate"
	_, err = tlsConfig(HostInput{TLSMode: "verify_identity", CAPEM: &bad})
	assertCode(t, err, apierrors.ValidationFailed)
}

func TestClientFailsClosedAndPlaintextEligibility(t *testing.T) {
	in := HostInput{Host: "8.8.8.8", Port: 3306, TLSMode: "disabled"}
	credential := Credential{User: "root", Password: secret.New("private-password")}
	c := &Client{}
	_, err := c.Open(t.Context(), in, credential)
	assertCode(t, err, apierrors.DatabaseHostUnreachable)
	c.Protection = func(context.Context) (Protection, error) { return Protection{}, errors.New("private-password") }
	_, err = c.Open(t.Context(), in, credential)
	assertCode(t, err, apierrors.DatabaseHostUnreachable)
	c.Protection = func(context.Context) (Protection, error) {
		return Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}
	_, err = c.Open(t.Context(), in, credential)
	assertCode(t, err, apierrors.ValidationFailed)
	in.Host = "127.0.0.1"
	in.AllowPrivate = true
	conn, err := c.Open(t.Context(), in, credential)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}

type hangingConnector struct{}

func (hangingConnector) Driver() driver.Driver { return fakeDriver{} }
func (hangingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestConnectDeadlineAndSafeError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := (boundedConnector{hangingConnector{}}).Connect(t.Context())
		assertCode(t, err, apierrors.DatabaseHostUnreachable)
		if time.Since(start) != 5*time.Second {
			t.Fatalf("connect deadline=%s", time.Since(start))
		}
	})
}
